package api

import (
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	pathpkg "path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"sync"
	"uplarr/internal/logger"
	"uplarr/internal/models"
	"uplarr/internal/queue"
	"uplarr/internal/sftpclient"
	"uplarr/ui"
)

const (
	// sessionTTL mirrors the uplarr_session cookie MaxAge so that a token can
	// never outlive its cookie on the server side.
	sessionTTL = 7 * 24 * time.Hour
	// maxSessions bounds the session map so it cannot grow without limit.
	maxSessions = 1000
)

// sessions maps a session token to the instant it expires.
var (
	sessions   = make(map[string]time.Time)
	sessionsMu sync.RWMutex
)

// validSession reports whether token names a live session, dropping the entry
// if it has expired. Callers must not hold sessionsMu.
func validSession(token string) bool {
	sessionsMu.RLock()
	expiry, ok := sessions[token]
	sessionsMu.RUnlock()

	if !ok {
		return false
	}
	if time.Now().Before(expiry) {
		return true
	}

	sessionsMu.Lock()
	// Re-read under the write lock: another request may have replaced the entry.
	if expiry, ok := sessions[token]; ok && !time.Now().Before(expiry) {
		delete(sessions, token)
	}
	sessionsMu.Unlock()
	return false
}

// addSession registers a new token. It first prunes expired entries and, if the
// map is still at capacity, evicts the entry closest to expiring so that memory
// stays bounded rather than failing the login. Callers must not hold sessionsMu.
func addSession(token string) {
	sessionsMu.Lock()
	defer sessionsMu.Unlock()

	now := time.Now()
	if len(sessions) >= maxSessions {
		for t, expiry := range sessions {
			if !now.Before(expiry) {
				delete(sessions, t)
			}
		}
	}
	if len(sessions) >= maxSessions {
		var oldest string
		var oldestExpiry time.Time
		for t, expiry := range sessions {
			if oldest == "" || expiry.Before(oldestExpiry) {
				oldest, oldestExpiry = t, expiry
			}
		}
		delete(sessions, oldest)
	}

	sessions[token] = now.Add(sessionTTL)
}

type loginAttempt struct {
	count        int
	blockedUntil time.Time
	lastAttempt  time.Time
}

var (
	loginAttempts      = make(map[string]*loginAttempt)
	loginAttemptsMu    sync.Mutex
	maxLoginAttempts   = 5
	loginBlockDuration = 15 * time.Minute
	maxLimiterEntries  = 1000
	// limiterIdleTimeout is how long an unblocked entry must sit untouched
	// before it is safe to forget. Tracking it for longer serves no purpose,
	// since the attempt count only matters within the blocking window.
	limiterIdleTimeout = 15 * time.Minute

	// The per-IP limiter alone cannot stop a distributed guessing attack, so
	// failures are also counted globally. Once the budget is spent, logins
	// are refused for the rest of the window; existing sessions keep working.
	globalLoginFailures      int
	globalLoginWindowStart   time.Time
	maxGlobalLoginFailures   = 100
	globalLoginFailureWindow = 15 * time.Minute
)

// globalLoginBlockedLocked reports whether the global failure budget is spent.
// Callers must hold loginAttemptsMu.
func globalLoginBlockedLocked(now time.Time) bool {
	if now.Sub(globalLoginWindowStart) > globalLoginFailureWindow {
		globalLoginFailures = 0
		globalLoginWindowStart = now
	}
	return globalLoginFailures >= maxGlobalLoginFailures
}

// clientIP returns the address used to rate-limit logins. Behind a trusted
// proxy it takes the rightmost X-Forwarded-For entry, which is the one the
// proxy appended itself; entries further left are client-controlled.
func clientIP(r *http.Request, trustProxy bool) string {
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		ip = r.RemoteAddr
	}
	if !trustProxy {
		return ip
	}
	values := r.Header.Values("X-Forwarded-For")
	if len(values) == 0 {
		return ip
	}
	parts := strings.Split(values[len(values)-1], ",")
	if last := strings.TrimSpace(parts[len(parts)-1]); last != "" {
		return last
	}
	return ip
}

// evictLoginAttemptsLocked bounds the rate-limiter map, preferring to drop
// entries that are neither blocked nor recently active. Callers must hold
// loginAttemptsMu.
func evictLoginAttemptsLocked() {
	if len(loginAttempts) < maxLimiterEntries {
		return
	}

	now := time.Now()
	for k, v := range loginAttempts {
		if now.After(v.blockedUntil) && now.Sub(v.lastAttempt) > limiterIdleTimeout {
			delete(loginAttempts, k)
		}
	}
	// Every entry is still live; drop an arbitrary one so the bound holds.
	if len(loginAttempts) >= maxLimiterEntries {
		for k := range loginAttempts {
			delete(loginAttempts, k)
			break
		}
	}
}

func generateToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("failed to generate secure token: %w", err)
	}
	return base64.StdEncoding.EncodeToString(b), nil
}

// FileSystem interface for easier mocking of Go 1.24+ os.Root features
type FileSystem interface {
	MkdirAll(path string, perm os.FileMode) error
	OpenRoot(name string) (Root, error)
	ReadFile(name string) ([]byte, error)
}

type Root interface {
	io.Closer
	Open(name string) (File, error)
	RemoveAll(path string) error
	Rename(oldpath, newpath string) error
	MkdirAll(path string, perm os.FileMode) error
}

type File interface {
	io.Closer
	ReadDir(n int) ([]os.DirEntry, error)
}

type realFileSystem struct{}

func (f realFileSystem) MkdirAll(path string, perm os.FileMode) error { return os.MkdirAll(path, perm) }
func (f realFileSystem) OpenRoot(name string) (Root, error) {
	r, err := os.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	return realRoot{r}, nil
}
func (f realFileSystem) ReadFile(name string) ([]byte, error) { return ui.StaticAssets.ReadFile(name) }

type realRoot struct{ *os.Root }

func (r realRoot) Open(name string) (File, error) {
	f, err := r.Root.Open(name)
	if err != nil {
		return nil, err
	}
	return f, nil
}

var DefaultFS FileSystem = realFileSystem{}

var (
	OsMkdirAll           = DefaultFS.MkdirAll
	OsOpenRoot           = DefaultFS.OpenRoot
	StaticAssetsReadFile = DefaultFS.ReadFile
)

type SFTPClient interface {
	Connect() error
	Close()
	ReadRemoteDir(p string) ([]models.FileInfo, error)
	Remove(path string) error
	Rename(oldpath, newpath string) error
	Mkdir(path string) error
}

var NewSFTPClient = func(req models.UploadRequest) SFTPClient {
	return &sftpclient.SFTPClient{
		Host: req.Host, Port: strconv.Itoa(req.Port), User: req.User, Password: req.Password, KeyPath: req.KeyPath,
		SkipHostKeyVerification: req.SkipHostKeyVerification,
		RemoteDir:               req.RemoteDir,
	}
}

func SetupApp(config models.Config, qm *queue.QueueManager) (*http.ServeMux, error) {
	if err := OsMkdirAll(config.LocalDir, 0750); err != nil {
		return nil, err
	}

	// Every route is registered on mux and served through secureHandler, which
	// adds CSRF checks, body limits and security headers.
	mux := http.NewServeMux()
	outer := http.NewServeMux()
	remote := newRemotePool(30 * time.Second)
	outer.Handle("/", secureHandler(mux, config.TrustProxy))

	// post keeps state-changing handlers off GET: safe methods skip the
	// cross-origin and content-type checks in secureHandler.
	post := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", http.MethodPost)
				http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
				return
			}
			next(w, r)
		}
	}

	withAuth := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if config.AuthPassword == "" {
				next(w, r)
				return
			}
			cookie, err := r.Cookie("uplarr_session")
			if err != nil {
				logger.Warn(fmt.Sprintf("Auth failure: missing uplarr_session cookie for %s", r.URL.Path))
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
			if !validSession(cookie.Value) {
				logger.Warn(fmt.Sprintf("Auth failure: invalid or expired session token for %s", r.URL.Path))
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
			next(w, r)
		}
	}

	mux.Handle("/static/", http.FileServer(http.FS(ui.StaticAssets)))

	isSecureRequest := func(r *http.Request) bool { return requestIsSecure(r, config.TrustProxy) }

	mux.HandleFunc("/api/login", post(func(w http.ResponseWriter, r *http.Request) {
		if config.AuthPassword == "" {
			w.WriteHeader(http.StatusOK)
			return
		}
		var loginReq struct {
			Password string `json:"password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&loginReq); err != nil {
			http.Error(w, "Bad request", http.StatusBadRequest)
			return
		}

		ip := clientIP(r, config.TrustProxy)

		loginAttemptsMu.Lock()
		attempt, exists := loginAttempts[ip]
		if !exists {
			evictLoginAttemptsLocked()
			attempt = &loginAttempt{}
			loginAttempts[ip] = attempt
		}
		now := time.Now()
		attempt.lastAttempt = now

		if now.Before(attempt.blockedUntil) || globalLoginBlockedLocked(now) {
			loginAttemptsMu.Unlock()
			http.Error(w, "Too many login attempts. Please try again later.", http.StatusTooManyRequests)
			return
		}
		// Count the attempt before the password is checked, in the same
		// critical section as the block check: counting only after a failure
		// let a burst of parallel requests all pass the check above.
		if attempt.count >= maxLoginAttempts {
			attempt.count = 0 // the previous ban expired
		}
		attempt.count++
		if attempt.count >= maxLoginAttempts {
			attempt.blockedUntil = now.Add(loginBlockDuration)
		}
		globalLoginFailures++
		chargedWindow := globalLoginWindowStart
		loginAttemptsMu.Unlock()

		if subtle.ConstantTimeCompare([]byte(loginReq.Password), []byte(config.AuthPassword)) != 1 {
			http.Error(w, "Invalid password", http.StatusUnauthorized)
			return
		}

		// A successful login gives its attempt back.
		loginAttemptsMu.Lock()
		delete(loginAttempts, ip)
		// Only within the window it was charged to: a later window's count
		// holds other clients' failures.
		if globalLoginFailures > 0 && globalLoginWindowStart.Equal(chargedWindow) {
			globalLoginFailures--
		}
		loginAttemptsMu.Unlock()

		token, err := generateToken()
		if err != nil {
			http.Error(w, "Internal server error", http.StatusInternalServerError)
			return
		}
		addSession(token)

		// #nosec G124 -- Secure is set from isSecureRequest rather than a literal,
		// so gosec cannot prove it statically; HttpOnly and SameSite are set below.
		http.SetCookie(w, &http.Cookie{
			Name:     "uplarr_session",
			Value:    token,
			Path:     "/",
			HttpOnly: true,
			Secure:   isSecureRequest(r),
			SameSite: http.SameSiteLaxMode,
			MaxAge:   3600 * 24 * 7, // 1 week
		})

		logger.Info(fmt.Sprintf("Login successful. Secure cookie: %v, X-Forwarded-Proto: %s", isSecureRequest(r), r.Header.Get("X-Forwarded-Proto")))
		w.WriteHeader(http.StatusOK)
	}))

	mux.HandleFunc("/api/auth/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]bool{"auth_required": config.AuthPassword != ""})
	})

	mux.HandleFunc("/api/logout", func(w http.ResponseWriter, r *http.Request) {
		// Only POST is covered by the cross-origin check, so a cross-site GET
		// navigation must not be able to end the session.
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		cookie, err := r.Cookie("uplarr_session")
		if err == nil {
			sessionsMu.Lock()
			delete(sessions, cookie.Value)
			sessionsMu.Unlock()
		}
		// #nosec G124
		http.SetCookie(w, &http.Cookie{
			Name:     "uplarr_session",
			Value:    "",
			Path:     "/",
			HttpOnly: true,
			MaxAge:   -1,
			Secure:   isSecureRequest(r),
			SameSite: http.SameSiteLaxMode,
		})
		w.WriteHeader(http.StatusOK)
	})

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}

		// Check auth
		authenticated := true
		if config.AuthPassword != "" {
			cookie, err := r.Cookie("uplarr_session")
			if err != nil {
				authenticated = false
			} else {
				authenticated = validSession(cookie.Value)
			}
		}

		var page string
		if authenticated {
			page = "static/index.html"
		} else {
			page = "static/login.html"
		}

		index, err := StaticAssetsReadFile(page)
		if err != nil {
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write(index)
	})

	mux.HandleFunc("/api/logs", withAuth(func(w http.ResponseWriter, r *http.Request) {
		// The stream never ends: renew the write deadline on every write
		// instead of the server-wide WriteTimeout, so only a stalled client
		// is cut off.
		w = renewingWriter(w)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")

		logger.Info(fmt.Sprintf("SSE Client connected to /api/logs from %s", r.RemoteAddr))

		// Send an initial SSE comment so proxies forward the response immediately.
		_, _ = fmt.Fprint(w, ": connected\n\n")
		// Send some padding to ensure small buffers are flushed by proxies
		_, _ = fmt.Fprint(w, ": "+strings.Repeat(" ", 512)+"\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}

		c := logger.Subscribe()
		defer func() {
			logger.Unsubscribe(c)
			logger.Info(fmt.Sprintf("SSE Client disconnected from /api/logs: %s", r.RemoteAddr))
		}()

		// Heartbeat ticker prevents reverse proxies from killing idle connections.
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-r.Context().Done():
				return
			case msg := <-c:
				_, _ = fmt.Fprintf(w, "data: %s\n\n", msg)
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
			case <-ticker.C:
				_, _ = fmt.Fprint(w, ": keepalive\n\n")
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
			}
		}
	}))

	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	})

	mux.HandleFunc("/api/files", withAuth(func(w http.ResponseWriter, r *http.Request) {
		rel, ok := queue.LocalRel(r.URL.Query().Get("path"))
		if !ok {
			rel = "."
		}

		files, err := func() ([]os.DirEntry, error) {
			root, err := OsOpenRoot(config.LocalDir)
			if err != nil {
				return nil, err
			}
			defer func() { _ = root.Close() }()

			f, err := root.Open(rel)
			if err != nil {
				return nil, err
			}
			defer func() { _ = f.Close() }()

			return f.ReadDir(-1)
		}()

		if err != nil {
			logger.Error(fmt.Sprintf("Failed to read directory: %v", err))
			http.Error(w, "Internal server error", http.StatusInternalServerError)
			return
		}

		var fileInfos []models.FileInfo
		for _, f := range files {
			info, err := f.Info()
			if err != nil {
				continue
			}
			fileInfos = append(fileInfos, models.FileInfo{
				Name:  f.Name(),
				Size:  info.Size(),
				IsDir: f.IsDir(),
			})
		}
		if fileInfos == nil {
			fileInfos = []models.FileInfo{}
		}

		w.Header().Set("Content-Type", "application/json")
		currentPath := ""
		if rel != "." {
			currentPath = filepath.ToSlash(rel)
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"current_path": currentPath,
			"files":        fileInfos,
		})
	}))

	mux.HandleFunc("/api/files/action", post(withAuth(func(w http.ResponseWriter, r *http.Request) {
		var req models.FileActionRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Bad request: "+err.Error(), http.StatusBadRequest)
			return
		}

		// The target itself is not resolved: deleting or renaming a symlink
		// must act on the link, never on what it points to. os.Root keeps
		// every operation inside LocalDir.
		rel, ok := queue.LocalRel(req.Path)
		if !ok {
			http.Error(w, "Unauthorized path", http.StatusUnauthorized)
			return
		}

		if rel == "." {
			if req.Action == "delete" || req.Action == "rename" {
				http.Error(w, "Cannot perform action on root directory", http.StatusForbidden)
				return
			}
		}

		// Security check: use OsOpenRoot for hardware-level containment
		root, err := OsOpenRoot(config.LocalDir)
		if err != nil {
			logger.Error(fmt.Sprintf("OsOpenRoot error: %v", err))
			http.Error(w, "Internal server error", http.StatusInternalServerError)
			return
		}
		defer func() { _ = root.Close() }()

		var errAct error
		switch req.Action {
		case "delete":
			errAct = root.RemoveAll(rel)
		case "rename":
			if req.NewName == "" || req.NewName == "." || req.NewName == ".." || filepath.Base(req.NewName) != req.NewName {
				http.Error(w, "Invalid new name", http.StatusBadRequest)
				return
			}
			newRel := filepath.Join(filepath.Dir(rel), req.NewName)
			errAct = root.Rename(rel, newRel)
		case "mkdir":
			errAct = root.MkdirAll(rel, 0750)
		default:
			http.Error(w, "Invalid action", http.StatusBadRequest)
			return
		}

		if errAct != nil {
			logger.Error(fmt.Sprintf("Action '%s' failed: %v", req.Action, errAct))
			http.Error(w, "Internal server error", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	})))

	mux.HandleFunc("/api/files/download", withAuth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		// Downloads can outlast the server-wide WriteTimeout; renew the
		// deadline per write so only a stalled client is cut off.
		w = renewingWriter(w)

		rel, ok := queue.LocalRel(r.URL.Query().Get("path"))
		if !ok {
			http.Error(w, "Unauthorized path", http.StatusUnauthorized)
			return
		}
		if rel == "." {
			http.Error(w, "Bad request", http.StatusBadRequest)
			return
		}

		// Serve through os.Root so a symlink cannot reach outside LocalDir.
		root, err := OsOpenRoot(config.LocalDir)
		if err != nil {
			logger.Error(fmt.Sprintf("OsOpenRoot error: %v", err))
			http.Error(w, "Internal server error", http.StatusInternalServerError)
			return
		}
		defer func() { _ = root.Close() }()

		f, err := root.Open(rel)
		if err != nil {
			http.Error(w, "Not found", http.StatusNotFound)
			return
		}
		defer func() { _ = f.Close() }()

		content, ok := f.(interface {
			io.ReadSeeker
			Stat() (os.FileInfo, error)
		})
		if !ok {
			http.Error(w, "Internal server error", http.StatusInternalServerError)
			return
		}
		info, err := content.Stat()
		if err != nil || info.IsDir() {
			http.Error(w, "Bad request", http.StatusBadRequest)
			return
		}

		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": info.Name()}))
		http.ServeContent(w, r, info.Name(), info.ModTime(), content)
	}))

	mux.HandleFunc("/api/test-connection", post(withAuth(func(w http.ResponseWriter, r *http.Request) {
		var req models.UploadRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Bad request", http.StatusBadRequest)
			return
		}

		client := NewSFTPClient(req)

		if err := client.Connect(); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": connectErrorMessage(err)})
			return
		}
		defer client.Close()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Connection successful"})
	})))

	mux.HandleFunc("/api/remote/files", post(withAuth(func(w http.ResponseWriter, r *http.Request) {
		var req models.UploadRequest
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "Bad request: " + err.Error()})
			return
		}

		client, release, err := remote.get(req)
		if err != nil {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": connectErrorMessage(err)})
			return
		}

		remotePath := r.URL.Query().Get("path")
		if remotePath == "" {
			remotePath = req.RemoteDir
		}

		files, err := client.ReadRemoteDir(remotePath)
		release(err)
		if err != nil {
			logger.Error(fmt.Sprintf("ReadRemoteDir error: %v", err))
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "Internal server error"})
			return
		}

		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"current_path": remotePath,
			"files":        files,
		})
	})))

	mux.HandleFunc("/api/remote/files/action", post(withAuth(func(w http.ResponseWriter, r *http.Request) {
		var req models.FileActionRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Bad request", http.StatusBadRequest)
			return
		}

		if req.Action == "rename" && (req.NewName == "" || req.NewName == "." || req.NewName == ".." || strings.ContainsAny(req.NewName, "/\\")) {
			http.Error(w, "Invalid new name", http.StatusBadRequest)
			return
		}
		if req.Action != "delete" && req.Action != "rename" && req.Action != "mkdir" {
			http.Error(w, "Invalid action", http.StatusBadRequest)
			return
		}

		// The SFTP account's own permissions bound what can be changed; the
		// remote dir in the request is not a security boundary.
		client, release, err := remote.get(req.Config)
		if err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": connectErrorMessage(err)})
			return
		}

		var errAct error
		switch req.Action {
		case "delete":
			errAct = client.Remove(req.Path)
		case "rename":
			// SFTP paths are POSIX; keep source and target in one form.
			errAct = client.Rename(req.Path, pathpkg.Join(pathpkg.Dir(req.Path), req.NewName))
		case "mkdir":
			errAct = client.Mkdir(req.Path)
		}
		release(errAct)

		if errAct != nil {
			logger.Error(fmt.Sprintf("Remote action '%s' failed: %v", req.Action, errAct))
			http.Error(w, "Internal server error", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	})))

	mux.HandleFunc("/api/upload", post(withAuth(func(w http.ResponseWriter, r *http.Request) {
		var req models.UploadRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Bad request", http.StatusBadRequest)
			return
		}
		if req.MaxRetries < 0 || req.MaxRetries > models.MaxRetriesLimit {
			// JSON so the upload UI can show the allowed range.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error": fmt.Sprintf("Retries must be between 0 and %d", models.MaxRetriesLimit),
			})
			return
		}

		// Validate that every file exists inside LocalDir before enqueuing.
		// Stat goes through os.Root so symlinks pointing outside are rejected
		// here as well as in the upload worker.
		localRoot, err := os.OpenRoot(config.LocalDir)
		if err != nil {
			logger.Error(fmt.Sprintf("os.OpenRoot error for config.LocalDir: %v", err))
			http.Error(w, "Server configuration error", http.StatusInternalServerError)
			return
		}
		defer func() { _ = localRoot.Close() }()

		var invalidFiles []string
		var validFiles []string
		for _, file := range req.Files {
			rel, ok := queue.LocalRel(file)
			if !ok || rel == "." {
				invalidFiles = append(invalidFiles, file)
				continue
			}
			if _, err := localRoot.Stat(rel); err != nil {
				invalidFiles = append(invalidFiles, file)
				continue
			}
			// Queue the normalised path, so admission checks and the
			// worker see the same file name.
			validFiles = append(validFiles, filepath.ToSlash(rel))
		}
		if len(invalidFiles) > 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"error":         "Some files are invalid or do not exist",
				"invalid_files": invalidFiles,
			})
			return
		}

		w.Header().Set("Content-Type", "application/json")
		if len(validFiles) > 0 {
			// Apply the requested limits before the batch can start.
			qm.UpdateHostLimiter(req.Host, req.RateLimitKBps, req.MinLimitKBps, req.MaxLatencyMs, req.ConcurrentFiles)
			if err := qm.AddTasks(validFiles, req); err != nil {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
				return
			}
		}

		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Tasks added to queue"})
	})))

	mux.HandleFunc("/api/throttle/update", post(withAuth(func(w http.ResponseWriter, r *http.Request) {
		var req models.UploadRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Bad request", http.StatusBadRequest)
			return
		}

		qm.UpdateHostLimiter(req.Host, req.RateLimitKBps, req.MinLimitKBps, req.MaxLatencyMs, req.ConcurrentFiles)
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Throttling updated"})
	})))

	mux.HandleFunc("/api/queue", withAuth(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(qm.GetTasks())
		case http.MethodPost:
			var req struct {
				ID     string `json:"id"`
				Action string `json:"action"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "Bad request: "+err.Error(), http.StatusBadRequest)
				return
			}
			success, err := qm.ControlTask(req.ID, req.Action)
			if err != nil {
				if !success && strings.Contains(err.Error(), "not found") {
					http.Error(w, err.Error(), http.StatusNotFound)
				} else {
					http.Error(w, err.Error(), http.StatusBadRequest)
				}
				return
			}
			w.WriteHeader(http.StatusOK)
		default:
			w.Header().Set("Allow", "GET, POST")
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	}))

	mux.HandleFunc("/api/stats", withAuth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(qm.GetHostStats())
	}))
	return outer, nil
}
