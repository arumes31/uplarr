package sftpclient

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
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

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"golang.org/x/time/rate"
)

// DefaultMaxConcurrentRequestsPerFile controls the maximum number of concurrent
// outstanding requests per file during SFTP transfers. Some SFTP servers with
// strict request/connection limits (e.g., certain ProFTPD mod_sftp or
// FileZilla Server configurations) may need a lower value. If you experience
// transfer failures or server disconnects, try reducing this to 64.
const DefaultMaxConcurrentRequestsPerFile = 128

// defaultMaxPacket is the SFTP payload size per request. 32 KiB is the only
// size the specification requires every server to accept, so it stays the
// default. Servers built on OpenSSH or pkg/sftp handle far more, and raising
// this is the single biggest throughput lever available: measured against an
// in-memory server, 32K -> 128K roughly doubled single-file throughput.
// Override with UPLARR_SFTP_MAX_PACKET once you know your server tolerates it.
const defaultMaxPacket = 32768

// maxPacketCeiling keeps the payload below pkg/sftp's 256 KiB message limit,
// which the packet header shares. Asking for exactly 256 KiB overflows it and
// the server drops the connection.
const maxPacketCeiling = 128 * 1024

// PartialSuffix names the partial file an upload writes before renaming it to
// the final name; the partial's checkpoint file adds checkpointSuffix and is
// written before the partial, so it also marks the partial as Uplarr's. Local
// files whose names contain PartialSuffix are never queued (IsReservedName),
// so neither can ever be the finished upload of another file.
const PartialSuffix = ".uplarr-part"

const checkpointSuffix = ".ok"

// checkpointEvery is how much data is sent between resume checkpoints. Each
// segment is fully acknowledged before its end is recorded, so a resume never
// relies on bytes that concurrent writes may have left as a gap.
var checkpointEvery int64 = 64 * 1024 * 1024

// IsReservedName reports whether a local file name collides with the names
// used for partial uploads and their checkpoints.
func IsReservedName(name string) bool {
	// Case-insensitive: on such servers clip.UPLARR-PART.ok is the same file
	// as clip's checkpoint.
	return strings.Contains(strings.ToLower(path.Base(filepath.ToSlash(name))), PartialSuffix)
}

// tunable returns an env-provided int within [lo,hi], or fallback. An invalid
// value warns and falls back rather than failing the connection, so a typo in a
// compose file cannot take transfers down.
func tunable(env string, fallback, lo, hi int) int {
	raw, ok := os.LookupEnv(env)
	if !ok {
		return fallback
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		logger.Warn(fmt.Sprintf("%s=%q is not a number, using %d", env, raw, fallback))
		return fallback
	}
	if v < lo || v > hi {
		logger.Warn(fmt.Sprintf("%s=%d is outside [%d,%d], using %d", env, v, lo, hi, fallback))
		return fallback
	}
	return v
}

type Limiter struct {
	rateLimiter    *rate.Limiter
	MaxLimit       rate.Limit
	MinLimit       rate.Limit
	MaxLatency     time.Duration
	lastLatency    time.Duration
	consecutiveLow int
	mu             sync.Mutex
}

func NewLimiter(limit, burst rate.Limit, minLimit rate.Limit, maxLatency time.Duration) *Limiter {
	return &Limiter{
		rateLimiter: rate.NewLimiter(limit, int(burst)),
		MaxLimit:    limit,
		MinLimit:    minLimit,
		MaxLatency:  maxLatency,
	}
}

func (l *Limiter) UpdateConfig(newLimit, newMinLimit rate.Limit, newMaxLatency time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	// The UI uses 0 to mean "unlimited". Map that to rate.Inf so we don't
	// accidentally block all traffic (rate.Limit(0) = 0 events/sec).
	effective := newLimit
	if effective == 0 {
		effective = rate.Inf
	}

	l.MaxLimit = effective
	l.MinLimit = newMinLimit
	l.MaxLatency = newMaxLatency

	// When manually updating, we reset the current limit to the new MaxLimit.
	// This ensures that "Update Throttling" immediately takes effect even if previously throttled.
	l.rateLimiter.SetLimit(effective)
	l.consecutiveLow = 0
	if effective == rate.Inf {
		logger.Info(fmt.Sprintf("Throttling configuration updated: Speed unlimited, Min Speed %v KB/s, Max Latency %v", int(newMinLimit/1024), newMaxLatency))
	} else {
		logger.Info(fmt.Sprintf("Throttling configuration updated: Max Speed %v KB/s, Min Speed %v KB/s, Max Latency %v", int(effective/1024), int(newMinLimit/1024), newMaxLatency))
	}
}

func (l *Limiter) SetLimit(newLimit rate.Limit) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if newLimit > l.MaxLimit {
		newLimit = l.MaxLimit
	}
	l.rateLimiter.SetLimit(newLimit)
	l.consecutiveLow = 0
}

func (l *Limiter) Limit() rate.Limit {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.rateLimiter.Limit()
}

func (l *Limiter) RecordLatency(latency time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.lastLatency = latency
	currentLimit := l.rateLimiter.Limit()

	// Use our internal MaxLatency which is kept up-to-date by UpdateConfig
	maxLatency := l.MaxLatency
	if maxLatency <= 0 {
		return // Throttling disabled
	}

	if latency > maxLatency {
		newLimit := currentLimit * 0.8 // Less aggressive throttle down
		if newLimit < l.MinLimit {     // Use configurable floor
			newLimit = l.MinLimit
		}
		if newLimit < 1024 { // Absolute minimum floor (1 KB/s) to prevent stall
			newLimit = 1024
		}
		l.rateLimiter.SetLimit(newLimit)
		l.consecutiveLow = 0
		logger.Info(fmt.Sprintf("Latency high (%v > %v), throttling down to %v KB/s", latency, maxLatency, int(newLimit/1024)))
	} else if currentLimit < l.MaxLimit {
		l.consecutiveLow++
		if l.consecutiveLow >= 5 { // Faster recovery (5 instead of 10)
			multiplier := 1.2
			// If we are deeply throttled (< 10% of max), ramp up faster
			if currentLimit < l.MaxLimit*0.1 {
				multiplier = 1.5
			}
			newLimit := currentLimit * rate.Limit(multiplier)
			if newLimit > l.MaxLimit {
				newLimit = l.MaxLimit
			}
			l.rateLimiter.SetLimit(newLimit)
			l.consecutiveLow = 0
			logger.Info(fmt.Sprintf("Latency stable, increasing speed to %v KB/s", int(newLimit/1024)))
		}
	}
}

func (l *Limiter) WaitN(ctx context.Context, n int) error {
	return l.rateLimiter.WaitN(ctx, n)
}

func (l *Limiter) GetStats() (currentKB, maxKB int, lastLat time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return int(l.rateLimiter.Limit() / 1024), int(l.MaxLimit / 1024), l.lastLatency
}

func (l *Limiter) GetMaxLatency() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.MaxLatency
}

func (l *Limiter) Burst() int {
	return l.rateLimiter.Burst()
}

type SFTPFile interface {
	io.ReadWriteCloser
	io.Seeker
	Stat() (os.FileInfo, error)
}

type SFTPClientInterface interface {
	Create(path string) (SFTPFile, error)
	OpenFile(path string, flags int) (SFTPFile, error)
	Stat(path string) (os.FileInfo, error)
	ReadDir(p string) ([]os.FileInfo, error)
	Remove(path string) error
	Rename(oldpath, newpath string) error
	Mkdir(path string) error
	Close() error
}

type realSFTPClient struct {
	*sftp.Client
}

func (c *realSFTPClient) Create(path string) (SFTPFile, error) {
	return c.Client.Create(path)
}

func (c *realSFTPClient) OpenFile(path string, flags int) (SFTPFile, error) {
	return c.Client.OpenFile(path, flags)
}

func (c *realSFTPClient) Stat(path string) (os.FileInfo, error) {
	return c.Client.Stat(path)
}

func (c *realSFTPClient) ReadDir(p string) ([]os.FileInfo, error) {
	return c.Client.ReadDir(p)
}

func (c *realSFTPClient) Remove(path string) error {
	return c.Client.Remove(path)
}

func (c *realSFTPClient) Rename(oldpath, newpath string) error {
	return c.Client.Rename(oldpath, newpath)
}

func (c *realSFTPClient) Mkdir(path string) error {
	return c.Client.Mkdir(path)
}

type SFTPClient struct {
	Host                    string
	Port                    string
	User                    string
	Password                string
	KeyPath                 string
	RemoteDir               string
	DeleteAfterVerify       bool
	Overwrite               bool
	SkipHostKeyVerification bool
	// MaxLatencyMs > 0 turns on the latency sampler that drives Limiter.
	MaxLatencyMs     int
	ProgressCallback func(bytesWritten int64)
	FileSizeCallback func(totalBytes int64)
	Limiter          *Limiter
	sshClient        *ssh.Client
	sftpClient       SFTPClientInterface
}

// progressReader is the outermost reader handed to pkg/sftp. It stops the
// transfer once ctx is cancelled, reports progress, and exposes Size so
// pkg/sftp can size its concurrent write window.
type progressReader struct {
	ctx      context.Context
	r        io.Reader
	callback func(bytesWritten int64)
	total    int64
	size     int64
}

func (pr *progressReader) Read(p []byte) (int, error) {
	if err := pr.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := pr.r.Read(p)
	if n > 0 {
		pr.total += int64(n)
		if pr.callback != nil {
			pr.callback(pr.total)
		}
	}
	return n, err
}

func (pr *progressReader) Size() int64 { return pr.size }

type throttledReader struct {
	ctx     context.Context
	r       io.Reader
	limiter *Limiter
}

func (tr *throttledReader) Read(p []byte) (n int, err error) {
	n, err = tr.r.Read(p)
	if n > 0 && tr.limiter != nil {
		// Apply byte-level rate limiting here.
		// Reading from local disk is extremely fast, so this WaitN
		// is decoupled from network RTT.
		burst := tr.limiter.Burst()
		remaining := n
		for remaining > 0 {
			waitN := remaining
			if waitN > burst {
				waitN = burst
			}
			if err := tr.limiter.WaitN(tr.ctx, waitN); err != nil {
				return n, err
			}
			remaining -= waitN
		}
	}
	return n, err
}

var sshParsePrivateKey = ssh.ParsePrivateKey

func (s *SFTPClient) SetLimiter(l *Limiter) {
	s.Limiter = l
}

func (s *SFTPClient) Connect() error {
	var authMethods []ssh.AuthMethod

	if s.KeyPath != "" {
		key, err := loadPrivateKey(s.KeyPath)
		if err != nil {
			return err
		}
		signer, err := sshParsePrivateKey(key)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrPrivateKey, err)
		}
		authMethods = append(authMethods, ssh.PublicKeys(signer))
	}

	if s.Password != "" {
		authMethods = append(authMethods, ssh.Password(s.Password))
	}

	if len(authMethods) == 0 {
		return ErrNoAuthMethods
	}

	var hostKeyCallback ssh.HostKeyCallback
	if s.SkipHostKeyVerification {
		hostKeyCallback = ssh.InsecureIgnoreHostKey() // #nosec G106
	} else if path, tofu, _ := hostSecuritySettings(); path != "" {
		hostKeyCallback = tofuHostKeyCallback(path, tofu)
	} else {
		return fmt.Errorf("%w (configure SSH_KNOWN_HOSTS or enable SkipHostKeyVerification)", ErrHostKeyRequired)
	}

	config := &ssh.ClientConfig{
		User:            s.User,
		Auth:            authMethods,
		HostKeyCallback: hostKeyCallback,
		Timeout:         10 * time.Second,
	}

	addr := net.JoinHostPort(s.Host, s.Port)
	client, err := dialSSH(addr, config)
	if err != nil {
		return fmt.Errorf("failed to dial: %w", err)
	}
	s.sshClient = client

	maxPacket := tunable("UPLARR_SFTP_MAX_PACKET", defaultMaxPacket, 1024, maxPacketCeiling)
	maxRequests := tunable("UPLARR_SFTP_MAX_REQUESTS", DefaultMaxConcurrentRequestsPerFile, 1, 1024)
	logger.Info(fmt.Sprintf("SFTP transport: maxPacket=%d bytes, maxRequests=%d, concurrentWrites=true", maxPacket, maxRequests))

	sftpClient, err := sftp.NewClient(client,
		sftp.MaxConcurrentRequestsPerFile(maxRequests),
		// Unchecked because the checked variant refuses anything over 32 KiB;
		// the ceiling above keeps us inside what the protocol can frame.
		sftp.MaxPacketUnchecked(maxPacket),
		// Without this, File.ReadFrom writes one packet per round trip, so a
		// single file's throughput is capped at maxPacket/RTT no matter how
		// fast the link is. The reader wrappers below all expose Size/Stat so
		// pkg/sftp can size the request window.
		sftp.UseConcurrentWrites(true),
	)
	if err != nil {
		_ = client.Close() // #nosec G104
		return fmt.Errorf("failed to create sftp client: %v", err)
	}
	s.sftpClient = &realSFTPClient{sftpClient}

	return nil
}

func (s *SFTPClient) Close() {
	// Close the underlying transport first so blocked SFTP requests are
	// interrupted before the SFTP session waits for its workers to exit.
	if s.sshClient != nil {
		_ = s.sshClient.Close() // #nosec G104
	}
	if s.sftpClient != nil {
		_ = s.sftpClient.Close() // #nosec G104
	}
}

// retryDelay returns the exponential backoff with ±25% jitter after the given
// failed attempt. The base delay is doubled step by step and stops at the cap,
// so large attempt counts cannot overflow the duration.
func retryDelay(attempt int) time.Duration {
	const baseDelay = 100 * time.Millisecond
	const maxDelay = 5 * time.Second
	delay := baseDelay
	for i := 1; i < attempt && delay < maxDelay; i++ {
		delay *= 2
	}
	if delay > maxDelay {
		delay = maxDelay
	}
	jitter := time.Duration(rand.Int63n(int64(delay)/2)) - delay/4 // #nosec G404
	return delay + jitter
}

// UploadRootFileWithRetry uploads name, resolved inside root, with retries.
// Every open and the optional delete-after-verify go through root, so the
// file cannot be swapped for a symlink that escapes root between the caller's
// validation and the bytes being read.
func (s *SFTPClient) UploadRootFileWithRetry(ctx context.Context, root *os.Root, name string, maxRetries int) error {
	return s.uploadWithRetry(ctx, rootSource(root, name), maxRetries)
}

func (s *SFTPClient) uploadWithRetry(ctx context.Context, src localSource, maxRetries int) error {
	localPath := src.path
	if maxRetries <= 0 {
		maxRetries = 1
	}
	var lastErr error
	for attempt := 1; attempt <= maxRetries; attempt++ {
		err := s.upload(ctx, src)
		if err == nil {
			return nil
		}
		lastErr = err
		logger.Error(fmt.Sprintf("Upload attempt %d failed for %s: %v", attempt, filepath.Base(localPath), err))
		if attempt < maxRetries {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(retryDelay(attempt)):
			}
		}
	}
	return fmt.Errorf("upload failed after %d attempts: %w", maxRetries, lastErr)
}

func (s *SFTPClient) validateRemotePath(p string) (string, error) {
	if s.sftpClient == nil {
		return "", fmt.Errorf("SFTP client not connected")
	}
	// SFTP paths use forward slashes. Normalize and clean.
	p = path.Clean(filepath.ToSlash(p))

	// Determine the security base.
	// If the path is absolute, we allow navigation anywhere in the SFTP account (base = /).
	// If the path is relative, we jail it to the configured RemoteDir.
	base := "/"
	if !path.IsAbs(p) {
		base = path.Clean(filepath.ToSlash(s.RemoteDir))
		// Join joining the relative path with the base allows filepath.Rel
		// to correctly detect upward traversal on all platforms.
		p = path.Join(base, p)
	}

	rel, err := filepath.Rel(base, p)
	if err != nil {
		return "", fmt.Errorf("invalid remote path")
	}
	// Normalize to POSIX slashes since SFTP uses forward slashes
	rel = filepath.ToSlash(rel)

	// Precise escape check: rel == ".." or rel starts with "../"
	if rel == ".." || strings.HasPrefix(rel, "../") {
		return "", fmt.Errorf("unauthorized remote path access: traversal detected")
	}

	return p, nil
}

func (s *SFTPClient) Remove(path string) error {
	p, err := s.validateRemotePath(path)
	if err != nil {
		return err
	}
	return s.sftpClient.Remove(p)
}

func (s *SFTPClient) Rename(oldpath, newpath string) error {
	op, err := s.validateRemotePath(oldpath)
	if err != nil {
		return err
	}
	np, err := s.validateRemotePath(newpath)
	if err != nil {
		return err
	}
	return s.sftpClient.Rename(op, np)
}

func (s *SFTPClient) Mkdir(path string) error {
	p, err := s.validateRemotePath(path)
	if err != nil {
		return err
	}
	return s.sftpClient.Mkdir(p)
}

func (s *SFTPClient) ReadRemoteDir(p string) ([]models.FileInfo, error) {
	cleanP, err := s.validateRemotePath(p)
	if err != nil {
		return nil, err
	}

	entries, err := s.sftpClient.ReadDir(cleanP)
	if err != nil {
		return nil, err
	}

	var fileInfos []models.FileInfo
	for _, entry := range entries {
		fileInfos = append(fileInfos, models.FileInfo{
			Name:  entry.Name(),
			Size:  entry.Size(),
			IsDir: entry.IsDir(),
		})
	}
	return fileInfos, nil
}

type File interface {
	io.ReadCloser
	io.Seeker
	Stat() (os.FileInfo, error)
}

// localSource describes how an upload opens, and optionally deletes, the
// local file. path is used for logging and to derive the remote file name.
type localSource struct {
	path   string
	open   func() (File, error)
	remove func() error
	// stat looks the file up by name, so a file replaced by rename (as rsync
	// does) is noticed even while the old one is still open.
	stat func() (os.FileInfo, error)
}

func rootSource(root *os.Root, name string) localSource {
	return localSource{
		path: filepath.Join(root.Name(), name),
		open: func() (File, error) {
			f, err := root.Open(name)
			if err != nil {
				return nil, err
			}
			return f, nil
		},
		remove: func() error { return root.Remove(name) },
		stat:   func() (os.FileInfo, error) { return root.Stat(name) },
	}
}

// sameSource reports whether the file now under the source's name is the
// file that was read, unchanged.
func sameSource(src localSource, read os.FileInfo) bool {
	cur, err := src.stat()
	return err == nil && os.SameFile(read, cur) && cur.Size() == read.Size() && cur.ModTime().Equal(read.ModTime())
}

func (s *SFTPClient) upload(ctx context.Context, src localSource) (err error) {
	localPath := src.path
	fileName := filepath.Base(localPath)
	// Ensure remote directory is normalized
	remoteDir := path.Clean(filepath.ToSlash(s.RemoteDir))
	remotePath := path.Join(remoteDir, fileName)

	// Remote security check
	if _, err := s.validateRemotePath(remotePath); err != nil {
		return err
	}

	tempRemotePath := remotePath + PartialSuffix
	logger.Info(fmt.Sprintf("Copying file from %s -> %s", localPath, remotePath))

	// Check if file exists and handle overwrite
	if !s.Overwrite {
		_, err := s.sftpClient.Stat(remotePath)
		if err == nil {
			return fmt.Errorf("remote file %s already exists and overwrite is disabled", fileName)
		} else if !isNotExist(err) {
			// If it's a real error (not just missing), return it
			return fmt.Errorf("failed to check remote file existence: %v", err)
		}
	}

	localFile, err := src.open()
	if err != nil {
		return fmt.Errorf("failed to open local file: %v", err)
	}

	closed := false
	defer func() {
		if !closed {
			_ = localFile.Close()
		}
	}()

	localStat, err := localFile.Stat()
	if err != nil {
		return fmt.Errorf("failed to stat local file: %v", err)
	}

	var remoteFile SFTPFile
	var startOffset int64

	// The checkpoint file marks a partial as Uplarr's and records the offset
	// up to which an earlier attempt had every write acknowledged. Past it,
	// concurrent writes may have left a gap, so those bytes are sent again.
	source := sourceID{size: localStat.Size(), mtime: localStat.ModTime().UnixNano()}
	checkpoint, cpState := s.readCheckpoint(tempRemotePath)
	remoteStat, statErr := s.sftpClient.Stat(tempRemotePath)
	if statErr != nil && !isNotExist(statErr) {
		// Without knowing whether a partial exists, its ownership cannot be
		// checked; a retry will look again.
		return fmt.Errorf("failed to check partial file %s: %v", path.Base(tempRemotePath), statErr)
	}
	if statErr == nil {
		switch {
		case cpState == checkpointUnknown:
			// Could not tell whether a checkpoint exists, so ownership of
			// the partial is unknown; a retry will look again.
			return fmt.Errorf("could not read the checkpoint of %s; will retry", path.Base(tempRemotePath))
		case cpState == checkpointMissing:
			// Not a partial this app created (it always writes the checkpoint
			// first), e.g. a finished file uploaded under that name by an
			// older version. Never truncate it.
			return fmt.Errorf("remote file %s exists and is not an Uplarr partial upload; move or delete it", path.Base(tempRemotePath))
		case cpState == checkpointValid && checkpoint.source == source && checkpoint.offset > 0 &&
			checkpoint.offset <= remoteStat.Size() && remoteStat.Size() <= localStat.Size() && checkpoint.offset < localStat.Size():
			logger.Info(fmt.Sprintf("Partial file found (%d bytes, %d confirmed). Attempting to resume...", remoteStat.Size(), checkpoint.offset))
			if rf, errOpen := s.sftpClient.OpenFile(tempRemotePath, os.O_RDWR); errOpen != nil {
				logger.Error(fmt.Sprintf("Failed to open remote file for resume: %v", errOpen))
			} else if !prefixMatches(rf, localFile, checkpoint.offset) {
				logger.Warn(fmt.Sprintf("Partial file content mismatch for %s, restarting from zero.", tempRemotePath))
				_ = rf.Close()
			} else if _, errSeek := rf.Seek(checkpoint.offset, io.SeekStart); errSeek != nil {
				logger.Error(fmt.Sprintf("Failed to seek remote file: %v", errSeek))
				_ = rf.Close()
			} else if _, errLSeek := localFile.Seek(checkpoint.offset, io.SeekStart); errLSeek != nil {
				logger.Error(fmt.Sprintf("Failed to seek local file: %v", errLSeek))
				_ = rf.Close()
			} else {
				remoteFile = rf
				startOffset = checkpoint.offset
				logger.Info(fmt.Sprintf("Verified prefix matches. Resuming from checkpoint %d", startOffset))
			}
		default:
			logger.Info(fmt.Sprintf("Partial file %s has no usable checkpoint (or the source changed), restarting from zero.", tempRemotePath))
		}
	}

	if remoteFile == nil {
		// The prefix check may have moved the local cursor.
		if _, err := localFile.Seek(0, io.SeekStart); err != nil {
			return fmt.Errorf("failed to rewind local file: %v", err)
		}
		// Claim the partial and invalidate any earlier checkpoint before a
		// single byte is rewritten; if that fails, do not touch the partial.
		if err := s.writeCheckpoint(tempRemotePath, checkpointInfo{source: source}); err != nil {
			return fmt.Errorf("failed to reset resume checkpoint: %v", err)
		}
		remoteFile, err = s.sftpClient.Create(tempRemotePath)
		if err != nil {
			return fmt.Errorf("failed to create temp remote file: %v", err)
		}
	}

	cleanupRemote := true
	var verificationErr error

	// closeRemote is idempotent so the transfer can close the handle early —
	// before verifying and renaming — while the deferred call still covers
	// every error path that returns before then.
	remoteClosed := false
	closeRemote := func() error {
		if remoteFile == nil || remoteClosed {
			return nil
		}
		remoteClosed = true
		return remoteFile.Close()
	}

	defer func() {
		if closeErr := closeRemote(); err == nil && closeErr != nil {
			err = fmt.Errorf("failed to close remote file: %v", closeErr)
		}
		if cleanupRemote {
			if verificationErr != nil {
				logger.Error(fmt.Sprintf("Verification failed for %s: %v. Partial file retained.", tempRemotePath, verificationErr))
			} else if ctx.Err() != nil {
				logger.Info(fmt.Sprintf("Transfer interrupted. Partial file retained at %s", tempRemotePath))
			} else if err != nil {
				logger.Error(fmt.Sprintf("Transfer failed for %s: %v. Partial file retained.", tempRemotePath, err))
			}
		}
	}()

	var targetWriter io.Writer = remoteFile
	var targetReader io.Reader = localFile

	// Byte-level throttling happens on the Reader side to avoid RTT interference
	if s.Limiter != nil {
		targetReader = &throttledReader{
			ctx:     ctx,
			r:       localFile,
			limiter: s.Limiter,
		}
	}

	// Report total file size before upload begins
	if s.FileSizeCallback != nil {
		s.FileSizeCallback(localStat.Size())
	}

	if s.ProgressCallback != nil && startOffset > 0 {
		s.ProgressCallback(startOffset)
	}

	startTime := time.Now()

	// Start background latency sampler if dynamic throttling is enabled
	samplerCtx, samplerCancel := context.WithCancel(ctx)
	defer samplerCancel()
	if s.Limiter != nil && s.MaxLatencyMs > 0 {
		go s.startLatencySampler(samplerCtx)
	}

	// Send in segments. ReadFrom returns only once every write of a segment
	// is acknowledged, so the segment end is a safe resume checkpoint.
	for offset := startOffset; offset < localStat.Size(); {
		n := min(checkpointEvery, localStat.Size()-offset)
		segment := &progressReader{ctx: ctx, r: io.LimitReader(targetReader, n), callback: s.ProgressCallback, total: offset, size: n}
		var written int64
		// ReadFrom (pkg/sftp.File) pipelines the segment's writes concurrently.
		if rf, ok := targetWriter.(io.ReaderFrom); ok {
			written, err = rf.ReadFrom(segment)
		} else {
			written, err = io.Copy(targetWriter, segment)
		}
		if err == nil && written != n {
			err = fmt.Errorf("local file changed during upload: wrote %d of %d bytes", written, n)
		}
		if err != nil {
			return fmt.Errorf("failed to copy file: %v", err)
		}
		offset += n
		if offset < localStat.Size() {
			// Acknowledged is not durable: flush the segment to the server's
			// disk first (fsync@openssh.com), so a server crash cannot keep a
			// checkpoint whose data was lost. Servers without the extension
			// still get checkpoints; that limit is documented.
			if syncer, ok := remoteFile.(interface{ Sync() error }); ok {
				if serr := syncer.Sync(); serr != nil && !isUnsupported(serr) {
					logger.Warn(fmt.Sprintf("Could not flush %s, not recording a checkpoint: %v", tempRemotePath, serr))
					continue
				}
			}
			if cerr := s.writeCheckpoint(tempRemotePath, checkpointInfo{offset: offset, source: source}); cerr != nil {
				// Only resume suffers: it restarts from the last good checkpoint.
				logger.Warn(fmt.Sprintf("Could not record resume checkpoint for %s: %v", tempRemotePath, cerr))
			}
		}
	}

	duration := time.Since(startTime)
	logger.Info(fmt.Sprintf("Uploaded %s -> %s (%d bytes) in %s", localPath, remotePath, localStat.Size(), duration))

	// The copy sent exactly the size seen at the start. A source that grew,
	// was rewritten or was replaced meanwhile must not be published, let
	// alone deleted.
	if !sameSource(src, localStat) {
		return fmt.Errorf("local file changed during upload; it will be uploaded again")
	}

	// Close the remote handle before verifying and renaming. A Windows-hosted
	// SFTP server refuses to rename a file that still has an open handle, and
	// closing first also means the size check below sees fully flushed data
	// rather than whatever the server has committed so far.
	if closeErr := closeRemote(); closeErr != nil {
		return fmt.Errorf("failed to close remote file: %v", closeErr)
	}

	// Verify the temp file
	remoteStat, err = s.sftpClient.Stat(tempRemotePath)
	if err != nil {
		return fmt.Errorf("failed to stat temp remote file for verification: %v", err)
	}

	if remoteStat.Size() != localStat.Size() {
		verificationErr = fmt.Errorf("size mismatch (local: %d, remote: %d)", localStat.Size(), remoteStat.Size())
		return fmt.Errorf("verification failed: %v", verificationErr)
	}

	// Success! Disable cleanup
	cleanupRemote = false
	logger.Info(fmt.Sprintf("Verification passed for %s", fileName+PartialSuffix))

	// Rename temp file to final file
	if s.Overwrite {
		_ = s.sftpClient.Remove(remotePath) // Best effort delete before rename to handle SFTP v3 rename restrictions
	}
	if err := s.sftpClient.Rename(tempRemotePath, remotePath); err != nil {
		return fmt.Errorf("failed to rename temp file to final destination: %v", err)
	}
	logger.Info(fmt.Sprintf("Successfully moved temp file to final destination: %s", fileName))
	_ = s.sftpClient.Remove(tempRemotePath + checkpointSuffix) // best effort; absent for one-segment files

	// Re-check right before deleting: a source written to after the copy
	// has bytes the server does not, so it is kept.
	// shortcut: a write in the instant between this check and the delete is
	// not caught; closing that needs a portable exclusive file lock.
	unchanged := sameSource(src, localStat)

	// Windows requires file to be closed before deletion
	_ = localFile.Close()
	closed = true

	if s.DeleteAfterVerify && !unchanged {
		logger.Warn(fmt.Sprintf("Local file %s changed after upload; not deleting it", localPath))
	} else if s.DeleteAfterVerify {
		if err := src.remove(); err != nil {
			logger.Error(fmt.Sprintf("Failed to delete local file %s: %v", localPath, err))
		} else {
			logger.Info(fmt.Sprintf("Deleted local file %s", fileName))
		}
	}

	return nil
}

// prefixMatches compares the first MiB (or less) of the remote partial with
// the local file, guarding against resuming onto a different file's partial.
func prefixMatches(remote io.Reader, local io.ReadSeeker, n int64) bool {
	n = min(n, 1024*1024)
	remotePrefix := make([]byte, n)
	if _, err := io.ReadFull(remote, remotePrefix); err != nil {
		return false
	}
	if _, err := local.Seek(0, io.SeekStart); err != nil {
		return false
	}
	localPrefix := make([]byte, n)
	if _, err := io.ReadFull(local, localPrefix); err != nil {
		return false
	}
	return bytes.Equal(remotePrefix, localPrefix)
}

// writeCheckpoint records that every byte of partial below n is written.
// sourceID identifies the local file a checkpoint was written for, so a
// changed source (even one of the same length) is never resumed.
type sourceID struct {
	size  int64
	mtime int64
}

type checkpointInfo struct {
	offset int64
	source sourceID
}

// writeCheckpoint records that every byte of partial below cp.offset is
// written, for the source cp.source.
func (s *SFTPClient) writeCheckpoint(partial string, cp checkpointInfo) error {
	f, err := s.sftpClient.Create(partial + checkpointSuffix)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(f, "%d %d %d", cp.offset, cp.source.size, cp.source.mtime)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

type checkpointState int

const (
	checkpointMissing    checkpointState = iota // confirmed absent
	checkpointUnknown                           // could not be opened or read
	checkpointCorrupt                           // exists (so the partial is ours) but unparsable
	checkpointValid
)

// readCheckpoint returns the recorded safe resume offset and whether it could
// be used. Only a confirmed "does not exist" counts as missing.
func (s *SFTPClient) readCheckpoint(partial string) (checkpointInfo, checkpointState) {
	var cp checkpointInfo
	f, err := s.sftpClient.OpenFile(partial+checkpointSuffix, os.O_RDONLY)
	if err != nil {
		if isNotExist(err) {
			return cp, checkpointMissing
		}
		return cp, checkpointUnknown
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, 96))
	if err != nil {
		return cp, checkpointUnknown
	}
	if _, err := fmt.Sscan(string(b), &cp.offset, &cp.source.size, &cp.source.mtime); err != nil || cp.offset < 0 {
		return checkpointInfo{}, checkpointCorrupt
	}
	return cp, checkpointValid
}

// isUnsupported reports an SFTP "operation unsupported" status.
func isUnsupported(err error) bool {
	var se *sftp.StatusError
	return errors.As(err, &se) && se.FxCode() == sftp.ErrSSHFxOpUnsupported
}

// isNotExist reports a missing remote file across SFTP server dialects.
func isNotExist(err error) bool {
	return os.IsNotExist(err) || strings.Contains(err.Error(), "file does not exist")
}

func (s *SFTPClient) startLatencySampler(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if s.sshClient == nil {
				continue
			}

			start := time.Now()
			// Use an in-channel SSH Global Request to measure RTT.
			// This avoids server-side DNS lookups and new TCP handshakes that often
			// add artificial latency (e.g., DNS timeouts) on the server side.
			// Standard OpenSSH will respond with a failure packet if this specific
			// request type is unknown, but since wantReply is true, it still
			// provides an accurate RTT measurement.
			_, _, err := s.sshClient.SendRequest("keepalive@openssh.com", true, nil)
			latency := time.Since(start)

			if err == nil {
				s.Limiter.RecordLatency(latency)
			} else {
				// Handle actual connection/network errors. If the connection is closed,
				// the sampler should stop.
				if strings.Contains(err.Error(), "use of closed network connection") ||
					strings.Contains(err.Error(), "EOF") ||
					strings.Contains(err.Error(), "connection reset") {
					return
				}

				// For other transient errors, record a value that triggers throttling
				exceed := s.Limiter.GetMaxLatency() + time.Millisecond
				s.Limiter.RecordLatency(exceed)
				logger.Warn(fmt.Sprintf("Latency sampler error for %s: %v", s.Host, err))
			}
		}
	}
}
