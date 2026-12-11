package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"uplarr/internal/logger"
	"uplarr/internal/models"
	"uplarr/internal/sftpclient"

	"golang.org/x/time/rate"
)

var OsOpenRoot = os.OpenRoot

// saveDelay batches queue-state writes: every status change marks the state
// dirty and at most one write happens per delay, instead of rewriting the
// whole file for every task start and finish.
var saveDelay = 2 * time.Second

// shutdownGrace is how long Shutdown lets interrupted uploads clean up (trim a
// partial file back to its last contiguous byte) over a still-open connection
// before it force-closes them.
var shutdownGrace = 3 * time.Second

// existsRefresh bounds how often GetTasks re-checks whether the local files of
// finished tasks still exist, so a restored file shows Retry again without a
// stat of the whole queue on every poll.
const existsRefresh = 30 * time.Second

const stateFile = ".queue_state.json"

// LocalRel turns a client-supplied path into a path relative to LOCAL_DIR.
// Leading slashes are ignored and anything that would leave the directory is
// rejected. os.Root enforces the same boundary, symlinks included, at open
// time, so callers must still go through a root.
func LocalRel(p string) (string, bool) {
	// Only this platform's separator is stripped: on Linux a backslash is a
	// valid file name character.
	rel := filepath.Clean(strings.TrimLeft(filepath.FromSlash(p), string(filepath.Separator)))
	return rel, filepath.IsLocal(rel)
}

// limiterSettings maps the UI's KB/s and ms values to limiter settings. A zero
// rate means unlimited, except under latency control, which needs a ceiling to
// throttle down from.
func limiterSettings(rateKBps, minKBps, maxLatencyMs int) (limit, minLimit rate.Limit, maxLat time.Duration) {
	limit = rate.Limit(rateKBps * 1024)
	if limit == 0 && maxLatencyMs > 0 {
		limit = rate.Limit(100 * 1024 * 1024)
	}
	minLimit = rate.Limit(minKBps * 1024)
	if minLimit == 0 {
		minLimit = 10240 // 10 KB/s floor
	}
	return limit, minLimit, time.Duration(maxLatencyMs) * time.Millisecond
}

type ClientInterface interface {
	Connect() error
	Close()
	UploadRootFileWithRetry(ctx context.Context, root *os.Root, name string, maxRetries int) error
	ReadRemoteDir(p string) ([]models.FileInfo, error)
	Remove(path string) error
	Rename(oldpath, newpath string) error
	Mkdir(path string) error
	SetLimiter(l *sftpclient.Limiter)
}

var NewClient = func(req models.UploadRequest) ClientInterface {
	return &sftpclient.SFTPClient{
		Host:                    req.Host,
		Port:                    strconv.Itoa(req.Port),
		User:                    req.User,
		Password:                req.Password,
		KeyPath:                 req.KeyPath,
		RemoteDir:               req.RemoteDir,
		DeleteAfterVerify:       req.DeleteAfterVerify,
		Overwrite:               req.Overwrite,
		SkipHostKeyVerification: req.SkipHostKeyVerification,
		MaxLatencyMs:            req.MaxLatencyMs,
	}
}

type QueueManager struct {
	tasks         []*models.Task
	mu            sync.RWMutex
	worker        chan struct{}
	localDir      string
	configDir     string
	nextID        uint64
	wg            sync.WaitGroup
	taskWG        sync.WaitGroup
	ctx           context.Context
	cancel        context.CancelFunc
	activeCancels map[string]context.CancelFunc
	activeClosers map[string]func()
	limiters      map[string]*sftpclient.Limiter
	maxConcurrent int
	runningTasks  int
	// secretKey encrypts SFTP passwords in the queue state file. When it is
	// nil, passwords are not persisted at all.
	secretKey []byte
	// retained keeps persisted credentials this process cannot re-encrypt
	// (wrong or missing key), keyed by task ID, so saving the queue never
	// silently discards them. Written only by loadState.
	retained map[string]retainedSecret
	// encCache holds each task's encrypted password so a save does not
	// re-encrypt every queued password again.
	encCache map[string]string
	dirty    bool
	saveCh   chan struct{}
	// activeTargets reserves the remote file of every upload whose worker is
	// still running, even after its row was removed from the queue.
	activeTargets   map[string]activeTarget
	existsCheckedAt time.Time
}

type activeTarget struct {
	target string
	name   string
	// run identifies the worker that owns the entry, so a finishing worker
	// never removes the entries of a retry that already started.
	run *struct{}
}

type retainedSecret struct {
	enc   string
	plain string
}

func NewQueueManager(localDir, configDir string) *QueueManager {
	// Ensure config directory exists
	if err := os.MkdirAll(configDir, 0750); err != nil {
		logger.Error(fmt.Sprintf("failed to create config directory %q: %v — queue persistence will be unavailable", configDir, err))
	}

	secretKey, err := loadSecretKey(configDir)
	if err != nil {
		logger.Error(fmt.Sprintf("failed to load queue encryption key: %v — SFTP passwords will not be persisted", err))
		secretKey = nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	qm := &QueueManager{
		tasks:         []*models.Task{},
		worker:        make(chan struct{}, 1),
		localDir:      localDir,
		configDir:     configDir,
		ctx:           ctx,
		cancel:        cancel,
		activeCancels: make(map[string]context.CancelFunc),
		activeClosers: make(map[string]func()),
		limiters:      make(map[string]*sftpclient.Limiter),
		maxConcurrent: 1,
		secretKey:     secretKey,
		retained:      make(map[string]retainedSecret),
		encCache:      make(map[string]string),
		saveCh:        make(chan struct{}, 1),
		activeTargets: make(map[string]activeTarget),
	}
	qm.loadState()
	qm.wg.Add(2)
	go qm.processLoop()
	go qm.saveLoop()
	return qm
}

type diskState struct {
	Tasks         []diskTask `json:"tasks"`
	MaxConcurrent int        `json:"max_concurrent"`
}

type diskTask struct {
	Task   *models.Task         `json:"task"`
	Config models.UploadRequest `json:"config"`
	// PasswordEnc holds Config.Password encrypted with the queue secret key;
	// Config.Password itself is never written to disk.
	PasswordEnc string `json:"password_enc,omitempty"`
}

// sealConfig returns a copy of the task's config that is safe to persist, with
// the password moved into its encrypted form.
func (qm *QueueManager) sealConfig(t *models.Task) (models.UploadRequest, string) {
	cfg := t.Config
	if r, ok := qm.retained[t.ID]; ok && (cfg.Password == "" || qm.secretKey == nil) {
		cfg.Password = r.plain
		return cfg, r.enc
	}
	if cfg.Password == "" {
		return cfg, ""
	}
	password := cfg.Password
	cfg.Password = ""
	if qm.secretKey == nil {
		return cfg, ""
	}
	if enc, ok := qm.encCache[t.ID]; ok {
		return cfg, enc
	}
	enc, err := encryptSecret(qm.secretKey, password)
	if err != nil {
		logger.Error(fmt.Sprintf("failed to encrypt queued credentials: %v", err))
		return cfg, ""
	}
	return cfg, enc
}

// openConfig restores the password of a persisted task. Plaintext passwords
// written by older versions are accepted and re-encrypted on the next save.
// Credentials that cannot be decrypted or re-encrypted are retained as stored.
func (qm *QueueManager) openConfig(d diskTask) models.UploadRequest {
	cfg := d.Config
	// State written by older versions stored the whole batch list per task.
	cfg.Files = nil
	if d.PasswordEnc == "" {
		if cfg.Password != "" && qm.secretKey == nil {
			qm.retained[d.Task.ID] = retainedSecret{plain: cfg.Password}
		}
		return cfg
	}
	if qm.secretKey == nil {
		logger.Error("cannot decrypt queued credentials: no encryption key available")
		qm.retained[d.Task.ID] = retainedSecret{enc: d.PasswordEnc}
		return cfg
	}
	password, err := decryptSecret(qm.secretKey, d.PasswordEnc)
	if err != nil {
		logger.Error(fmt.Sprintf("cannot decrypt queued credentials (was UPLARR_SECRET_KEY changed?): %v", err))
		qm.retained[d.Task.ID] = retainedSecret{enc: d.PasswordEnc}
		return cfg
	}
	cfg.Password = password
	return cfg
}

// saveStateLocked writes the queue state now. Callers must hold qm.mu for
// writing; everything else should call markDirty.
func (qm *QueueManager) saveStateLocked() {
	dt := make([]diskTask, 0, len(qm.tasks))
	cache := make(map[string]string, len(qm.tasks))
	for _, t := range qm.tasks {
		cfg, enc := qm.sealConfig(t)
		if enc != "" {
			cache[t.ID] = enc
		}
		dt = append(dt, diskTask{Task: t, Config: cfg, PasswordEnc: enc})
	}
	qm.encCache = cache
	data, err := json.Marshal(diskState{Tasks: dt, MaxConcurrent: qm.maxConcurrent})
	if err != nil {
		logger.Error(fmt.Sprintf("failed to encode queue state: %v", err))
		return
	}
	root, err := OsOpenRoot(qm.configDir)
	if err != nil {
		logger.Error(fmt.Sprintf("failed to open config root for saving state: %v", err))
		return
	}
	defer func() { _ = root.Close() }()
	// Write a temp file and rename it over the old state, so a crash mid-write
	// leaves the previous state intact instead of a truncated file.
	if err := root.WriteFile(stateFile+".tmp", data, 0600); err != nil {
		logger.Error(fmt.Sprintf("failed to save queue state: %v", err))
		return
	}
	if err := root.Rename(stateFile+".tmp", stateFile); err != nil {
		logger.Error(fmt.Sprintf("failed to save queue state: %v", err))
		return
	}
	// Only a completed write clears dirty, so a failed save is retried on the
	// next change or at shutdown.
	qm.dirty = false
}

// markDirty schedules a state save. Callers must hold qm.mu for writing.
func (qm *QueueManager) markDirty() {
	qm.dirty = true
	select {
	case qm.saveCh <- struct{}{}:
	default:
	}
}

// flushState writes pending state changes, if any.
func (qm *QueueManager) flushState() {
	qm.mu.Lock()
	defer qm.mu.Unlock()
	if qm.dirty {
		qm.saveStateLocked()
	}
}

func (qm *QueueManager) saveLoop() {
	defer qm.wg.Done()
	for {
		select {
		case <-qm.ctx.Done():
			return
		case <-qm.saveCh:
		}
		select {
		case <-qm.ctx.Done():
			return
		case <-time.After(saveDelay):
		}
		qm.flushState()
	}
}

func (qm *QueueManager) loadState() {
	root, err := OsOpenRoot(qm.configDir)
	if err != nil {
		return
	}
	defer func() { _ = root.Close() }()

	data, err := root.ReadFile(stateFile)
	if err != nil {
		return
	}
	var state diskState
	if err := json.Unmarshal(data, &state); err != nil {
		// Fallback for the old state format (just a slice of diskTask).
		state = diskState{}
		if err := json.Unmarshal(data, &state.Tasks); err != nil {
			logger.Error(fmt.Sprintf("queue state %s is unreadable, starting with an empty queue: %v", stateFile, err))
			return
		}
	}

	legacyPlaintext := false
	for _, d := range state.Tasks {
		if d.Task == nil {
			continue
		}
		d.Task.Config = qm.openConfig(d)
		legacyPlaintext = legacyPlaintext || (d.PasswordEnc == "" && d.Config.Password != "")
		if sftpclient.IsReservedName(d.Task.FileName) && d.Task.Status != models.TaskCompleted {
			// Queued by an older version before the name was reserved.
			d.Task.Status = models.TaskFailed
			d.Task.Error = fmt.Sprintf("file name contains %s, which is reserved for partial uploads; rename the file and queue it again", sftpclient.PartialSuffix)
		}
		switch d.Task.Status {
		case models.TaskRunning:
			d.Task.Status = models.TaskPending
		case models.TaskCompleted, models.TaskFailed:
			d.Task.LocalFileExists = qm.localFileExists(d.Task.FileName)
		}
		if idVal, _ := strconv.ParseUint(d.Task.ID, 10, 64); idVal > qm.nextID {
			qm.nextID = idVal
		}
		qm.tasks = append(qm.tasks, d.Task)
	}
	if state.MaxConcurrent > 0 {
		qm.maxConcurrent = min(state.MaxConcurrent, models.MaxConcurrentFiles)
		// Save the capped value, or an unchanged later request leaves the
		// old one on disk.
		qm.dirty = qm.dirty || qm.maxConcurrent != state.MaxConcurrent
	}
	// Rewrite state files from older versions straight away so plaintext
	// passwords do not linger on disk until the queue next changes.
	if legacyPlaintext && qm.secretKey != nil {
		qm.saveStateLocked()
	}
	if len(qm.tasks) > 0 {
		go qm.trigger()
	}
}

func (qm *QueueManager) localFileExists(name string) bool {
	_, err := os.Stat(filepath.Join(qm.localDir, name))
	return err == nil
}

func (qm *QueueManager) Shutdown() {
	qm.cancel()
	qm.trigger()
	qm.wg.Wait()

	// Cancelling stops the transfers; give them a moment to trim their
	// partial files over the open connection, then force-close stragglers.
	done := make(chan struct{})
	go func() {
		qm.taskWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(shutdownGrace):
		qm.mu.RLock()
		closers := make([]func(), 0, len(qm.activeClosers))
		for _, closeClient := range qm.activeClosers {
			closers = append(closers, closeClient)
		}
		qm.mu.RUnlock()
		for _, closeClient := range closers {
			closeClient()
		}
		<-done
	}
	qm.flushState()
}

func (qm *QueueManager) getOrCreateLimiter(config models.UploadRequest) *sftpclient.Limiter {
	if config.RateLimitKBps <= 0 && config.MaxLatencyMs <= 0 {
		return nil
	}

	qm.mu.Lock()
	defer qm.mu.Unlock()

	limit, minLimit, maxLat := limiterSettings(config.RateLimitKBps, config.MinLimitKBps, config.MaxLatencyMs)
	host := config.Host

	limiter, exists := qm.limiters[host]
	if !exists {
		// Bounded map to prevent DoS memory exhaustion
		if len(qm.limiters) >= 100 {
			activeHosts := make(map[string]bool)
			for _, t := range qm.tasks {
				if t.Status == models.TaskPending || t.Status == models.TaskRunning || t.Status == models.TaskPaused {
					activeHosts[t.Config.Host] = true
				}
			}

			evicted := false
			for h := range qm.limiters {
				if !activeHosts[h] {
					delete(qm.limiters, h)
					evicted = true
					break
				}
			}

			// Forcefully evict if limit reached and all are active
			if !evicted {
				for h := range qm.limiters {
					delete(qm.limiters, h)
					break
				}
			}
		}

		burst := 16 * 1024
		if int(limit)/10 > burst {
			burst = int(limit) / 10
		}
		limiter = sftpclient.NewLimiter(limit, rate.Limit(burst), minLimit, maxLat)
		qm.limiters[host] = limiter
		return limiter
	}

	// Update existing limiter settings thread-safely
	limiter.UpdateConfig(limit, minLimit, maxLat)
	return limiter
}

func (qm *QueueManager) UpdateHostLimiter(host string, rateLimitKBps, minLimitKBps, maxLatencyMs, concurrentFiles int) {
	qm.mu.Lock()
	limiter, exists := qm.limiters[host]
	qm.mu.Unlock()

	if exists {
		limiter.UpdateConfig(limiterSettings(rateLimitKBps, minLimitKBps, maxLatencyMs))
		logger.Info(fmt.Sprintf("Live-updated throttling for host %s: %v KB/s, %v KB/s min, %v ms latency", host, rateLimitKBps, minLimitKBps, maxLatencyMs))
	}

	concurrentFiles = min(concurrentFiles, models.MaxConcurrentFiles)
	// Update concurrency if specified
	if concurrentFiles > 0 {
		qm.mu.Lock()
		if qm.maxConcurrent != concurrentFiles {
			qm.maxConcurrent = concurrentFiles
			qm.markDirty()
			logger.Info(fmt.Sprintf("Live-updated concurrency: %d simultaneous transfers", qm.maxConcurrent))
		}
		qm.mu.Unlock()
		qm.trigger() // Immediately trigger if limit was increased
	}
}

// remoteTarget is the remote file a task writes, scoped to its server.
// Uploads are flattened into the remote directory, so two tasks with the same
// target would overwrite each other and share one partial file.
func remoteTarget(cfg models.UploadRequest, remoteDir, fileName string) string {
	name := path.Base(filepath.ToSlash(filepath.Clean(fileName)))
	// Host names are case-insensitive: NAS.local and nas.local are one server.
	return net.JoinHostPort(strings.ToLower(cfg.Host), strconv.Itoa(cfg.Port)) + path.Join(path.Clean(filepath.ToSlash(remoteDir)), name)
}

// reservedLocked maps every remote file that a queued, running or
// still-finishing upload may write to that upload's file name.
// skipID leaves one task out. Callers must hold qm.mu.
func (qm *QueueManager) reservedLocked(skipID string) map[string]string {
	taken := make(map[string]string)
	for _, t := range qm.tasks {
		if t.ID != skipID && (t.Status == models.TaskPending || t.Status == models.TaskRunning || t.Status == models.TaskPaused) {
			target := remoteTarget(t.Config, t.RemoteDir, t.FileName)
			taken[target] = t.FileName
		}
	}
	for id, a := range qm.activeTargets {
		if id != skipID {
			taken[a.target] = a.name
		}
	}
	return taken
}

// claimTarget reserves target in taken, or explains the clash.
func claimTarget(taken map[string]string, target, name string) error {
	if other, ok := taken[target]; ok {
		return fmt.Errorf("%s and %s would both write %s on the server", other, name, target)
	}
	taken[target] = name
	return nil
}

// AddTasks queues one task per file. It refuses the whole batch if two files
// would land on the same remote file, within the batch or against a task that
// is still queued or running.
func (qm *QueueManager) AddTasks(fileNames []string, config models.UploadRequest) error {
	// Each task carries its own FileName; keeping the whole batch list on every
	// task would make state files and snapshots grow quadratically.
	config.Files = nil
	qm.mu.Lock()
	defer qm.mu.Unlock()

	taken := qm.reservedLocked("")
	for _, fileName := range fileNames {
		// Reserved for partial uploads, so a partial file is never also the
		// finished upload of another file.
		if sftpclient.IsReservedName(fileName) {
			return fmt.Errorf("%s: file names containing %s are reserved for partial uploads", fileName, sftpclient.PartialSuffix)
		}
		if err := claimTarget(taken, remoteTarget(config, config.RemoteDir, fileName), fileName); err != nil {
			return err
		}
	}

	for _, fileName := range fileNames {
		qm.nextID++
		qm.tasks = append(qm.tasks, &models.Task{
			ID:        strconv.FormatUint(qm.nextID, 10),
			FileName:  fileName,
			RemoteDir: config.RemoteDir,
			Status:    models.TaskPending,
			CreatedAt: time.Now(),
			Config:    config,
		})
	}
	if len(fileNames) > 0 {
		qm.markDirty()
		qm.trigger()
	}
	return nil
}

func (qm *QueueManager) trigger() {
	select {
	case qm.worker <- struct{}{}:
	default:
	}
}

func (qm *QueueManager) processLoop() {
	defer qm.wg.Done()
	for {
		select {
		case <-qm.ctx.Done():
			return
		case <-qm.worker:
			qm.mu.Lock()
			// Spawn workers until limit reached or no more pending tasks
			for qm.runningTasks < qm.maxConcurrent {
				var nextTask *models.Task
				for _, t := range qm.tasks {
					if t.Status == models.TaskPending {
						nextTask = t
						break
					}
				}

				if nextTask == nil {
					break
				}

				// Mark as running atomically while under lock to prevent duplicate acquisition
				nextTask.Status = models.TaskRunning
				now := time.Now()
				nextTask.StartedAt = &now
				nextTask.BytesUploaded = 0
				nextTask.TotalBytes = 0
				nextTask.Progress = 0

				qm.runningTasks++
				qm.taskWG.Add(1)
				go qm.runTask(nextTask)
			}
			qm.mu.Unlock()
		}
	}
}

func (qm *QueueManager) runTask(task *models.Task) {
	defer qm.taskWG.Done()
	defer func() {
		qm.mu.Lock()
		qm.runningTasks--
		qm.mu.Unlock()
		qm.trigger() // Check if another task can start
	}()

	qm.processTask(task)
}

func (qm *QueueManager) processTask(nextTask *models.Task) {
	qm.mu.Lock()
	// Task status/timestamps are already initialized by processLoop

	taskCtx, taskCancel := context.WithCancel(qm.ctx)
	qm.activeCancels[nextTask.ID] = taskCancel
	run := new(struct{})
	qm.activeTargets[nextTask.ID] = activeTarget{
		target: remoteTarget(nextTask.Config, nextTask.RemoteDir, nextTask.FileName),
		name:   nextTask.FileName,
		run:    run,
	}
	qm.mu.Unlock()

	defer taskCancel()
	defer func() {
		qm.mu.Lock()
		if a, ok := qm.activeTargets[nextTask.ID]; ok && a.run == run {
			delete(qm.activeCancels, nextTask.ID)
			delete(qm.activeTargets, nextTask.ID)
		}
		qm.mu.Unlock()
	}()

	logger.Info(fmt.Sprintf("Starting task: %s", nextTask.FileName))

	client := NewClient(nextTask.Config)

	// Setup persistent host-wide dynamic throttling
	limiter := qm.getOrCreateLimiter(nextTask.Config)
	if limiter != nil {
		client.SetLimiter(limiter)
	}

	// Wire progress callbacks if this is a real SFTPClient
	if sc, ok := client.(*sftpclient.SFTPClient); ok {
		sc.FileSizeCallback = func(totalBytes int64) {
			qm.mu.Lock()
			nextTask.TotalBytes = totalBytes
			qm.mu.Unlock()
		}
		sc.ProgressCallback = func(bytesWritten int64) {
			qm.mu.Lock()
			nextTask.BytesUploaded = bytesWritten
			if nextTask.TotalBytes > 0 {
				nextTask.Progress = int(bytesWritten * 100 / nextTask.TotalBytes)
			}
			qm.mu.Unlock()
		}
	}

	err := func() error {
		rel, ok := LocalRel(nextTask.FileName)
		if !ok || rel == "." {
			return fmt.Errorf("invalid file path: traversal detected")
		}

		// Open and verify the file through an os.Root scoped to LOCAL_DIR before
		// connecting. The upload itself reopens (and optionally deletes) the
		// file through the same root, so an entry swapped for an escaping
		// symlink after this check is still rejected instead of being read.
		root, err := OsOpenRoot(qm.localDir)
		if err != nil {
			return fmt.Errorf("failed to open root for validation: %v", err)
		}
		defer func() { _ = root.Close() }()

		f, err := root.Open(rel)
		if err != nil {
			return fmt.Errorf("failed to open file for validation: %v", err)
		}
		_ = f.Close()

		if err := client.Connect(); err != nil {
			// The task error is visible through /api/queue, so only a generic
			// reason is kept; details go to the server log.
			return errors.New(sftpclient.PublicConnectError(err))
		}

		closeClient := sync.OnceFunc(client.Close)
		qm.mu.Lock()
		if err := taskCtx.Err(); err != nil {
			qm.mu.Unlock()
			closeClient()
			return err
		}
		qm.activeClosers[nextTask.ID] = closeClient
		qm.mu.Unlock()
		defer func() {
			qm.mu.Lock()
			delete(qm.activeClosers, nextTask.ID)
			qm.mu.Unlock()
		}()
		defer closeClient()

		retries := 3
		if nextTask.Config.MaxRetries > 0 {
			retries = min(nextTask.Config.MaxRetries, models.MaxRetriesLimit)
		}

		return client.UploadRootFileWithRetry(taskCtx, root, rel, retries)
	}()

	exists := qm.localFileExists(nextTask.FileName)
	qm.mu.Lock()
	switch {
	case err != nil && qm.ctx.Err() != nil:
		// Shutting down: the transfer was interrupted, not failed. Keep it
		// queued so it resumes after the restart.
		nextTask.Status = models.TaskPending
		logger.Info(fmt.Sprintf("Task interrupted by shutdown, will resume: %s", nextTask.FileName))
	case err != nil:
		nextTask.Status = models.TaskFailed
		nextTask.Error = err.Error()
		logger.Error(fmt.Sprintf("Task failed: %s - %v", nextTask.FileName, err))
	default:
		nextTask.Status = models.TaskCompleted
		nextTask.Progress = 100
		if nextTask.TotalBytes > 0 {
			nextTask.BytesUploaded = nextTask.TotalBytes
		}
		logger.Info(fmt.Sprintf("Task completed: %s", nextTask.FileName))
	}
	nextTask.LocalFileExists = exists
	qm.markDirty()
	qm.mu.Unlock()

	qm.trigger()
}

func (qm *QueueManager) GetTasks() []*models.Task {
	qm.mu.RLock()
	snapshot := make([]*models.Task, len(qm.tasks))
	for i, t := range qm.tasks {
		copyTask := *t
		snapshot[i] = &copyTask
	}
	refresh := time.Since(qm.existsCheckedAt) > existsRefresh
	qm.mu.RUnlock()

	finished := func(t *models.Task) bool {
		return t.Status == models.TaskFailed || t.Status == models.TaskCompleted
	}
	// Finished tasks carry LocalFileExists, re-checked at most every
	// existsRefresh, so polling does not stat the whole queue every second.
	if refresh {
		exists := make(map[string]bool)
		for _, c := range snapshot {
			if finished(c) {
				c.LocalFileExists = qm.localFileExists(c.FileName)
				exists[c.ID] = c.LocalFileExists
			}
		}
		qm.mu.Lock()
		qm.existsCheckedAt = time.Now()
		for _, t := range qm.tasks {
			if v, ok := exists[t.ID]; ok && finished(t) {
				t.LocalFileExists = v
			}
		}
		qm.mu.Unlock()
	}
	for _, c := range snapshot {
		if !finished(c) {
			c.LocalFileExists = true
		}
	}
	return snapshot
}

func (qm *QueueManager) GetHostStats() []models.HostStats {
	qm.mu.RLock()
	defer qm.mu.RUnlock()

	// Pre-aggregate task stats to avoid O(T*H) nested loop contention
	type hostAgg struct {
		activeCount  int
		hostSpeedBps float64
	}
	aggs := make(map[string]*hostAgg)

	for _, t := range qm.tasks {
		if t.Status == models.TaskRunning || t.Status == models.TaskPending {
			agg, exists := aggs[t.Config.Host]
			if !exists {
				agg = &hostAgg{}
				aggs[t.Config.Host] = agg
			}
			if t.Status == models.TaskRunning {
				agg.activeCount++
				if t.StartedAt != nil && t.BytesUploaded > 0 {
					elapsed := time.Since(*t.StartedAt).Seconds()
					if elapsed > 0 {
						agg.hostSpeedBps += float64(t.BytesUploaded) / elapsed
					}
				}
			}
		}
	}

	var stats []models.HostStats
	for host, limiter := range qm.limiters {
		agg, hasActiveTasks := aggs[host]
		if hasActiveTasks {
			curr, max, lat := limiter.GetStats()
			stats = append(stats, models.HostStats{
				Host:           host,
				LastLatencyMs:  lat.Milliseconds(),
				CurrentLimitKB: curr,
				MaxLimitKB:     max,
				ActiveTasks:    agg.activeCount,
				TotalSpeedKBps: agg.hostSpeedBps / 1024,
			})
		}
	}
	return stats
}

func (qm *QueueManager) ControlTask(id string, action string) (bool, error) {
	qm.mu.Lock()
	defer qm.mu.Unlock()
	for i, t := range qm.tasks {
		if t.ID == id {
			switch action {
			case "pause":
				if t.Status == models.TaskPending {
					t.Status = models.TaskPaused
					qm.markDirty()
					return true, nil
				}
				return false, fmt.Errorf("task is not pending")
			case "resume":
				if t.Status == models.TaskPaused {
					t.Status = models.TaskPending
					qm.markDirty()
					qm.trigger()
					return true, nil
				}
				return false, fmt.Errorf("task is not paused")
			case "remove":
				if t.Status == models.TaskRunning {
					if cancel, ok := qm.activeCancels[t.ID]; ok {
						cancel()
					}
					// Note: the task will find its way out of the list when it finishes with error,
					// but we also remove it immediately so it disappears from UI.
				}
				qm.tasks = append(qm.tasks[:i], qm.tasks[i+1:]...)
				qm.markDirty()
				qm.trigger()
				return true, nil
			case "retry":
				if t.Status == models.TaskFailed || t.Status == models.TaskCompleted {
					fullPath := filepath.Join(qm.localDir, t.FileName)
					if _, err := os.Stat(fullPath); err != nil {
						return false, fmt.Errorf("local file no longer exists: %s", t.FileName)
					}
					if sftpclient.IsReservedName(t.FileName) {
						return false, fmt.Errorf("%s: file name is reserved for partial uploads", t.FileName)
					}
					if err := claimTarget(qm.reservedLocked(t.ID), remoteTarget(t.Config, t.RemoteDir, t.FileName), t.FileName); err != nil {
						return false, err
					}

					t.Status = models.TaskPending
					t.Error = ""
					t.Progress = 0
					t.BytesUploaded = 0
					t.StartedAt = nil
					qm.markDirty()
					qm.trigger()
					return true, nil
				}
				return false, fmt.Errorf("task is not in a retryable state")
			default:
				return false, fmt.Errorf("unknown action: %s", action)
			}
		}
	}

	if action == "retry_all_failed" {
		found := false
		taken := qm.reservedLocked("")
		for _, t := range qm.tasks {
			if t.Status == models.TaskFailed {
				fullPath := filepath.Join(qm.localDir, t.FileName)
				if _, err := os.Stat(fullPath); err != nil {
					continue // file missing, skip
				}
				if sftpclient.IsReservedName(t.FileName) || claimTarget(taken, remoteTarget(t.Config, t.RemoteDir, t.FileName), t.FileName) != nil {
					continue // another upload writes the same remote file
				}
				t.Status = models.TaskPending
				t.Error = ""
				t.Progress = 0
				t.BytesUploaded = 0
				t.StartedAt = nil
				found = true
			}
		}
		if found {
			qm.markDirty()
			qm.trigger()
		}
		return true, nil
	}

	if action == "clear_finished" {
		var active []*models.Task
		for _, t := range qm.tasks {
			if t.Status != models.TaskCompleted && t.Status != models.TaskFailed {
				active = append(active, t)
			}
		}
		qm.tasks = active
		qm.markDirty()
		qm.trigger()
		return true, nil
	}
	return false, fmt.Errorf("task not found")
}
