package api

import (
	"mime"
	"net/http"
	"strings"
	"time"

	"uplarr/internal/sftpclient"
)

const (
	// maxJSONBodyBytes bounds every JSON request body.
	maxJSONBodyBytes = 1 << 20
	// maxUploadBodyBytes is larger because /api/upload carries the file list.
	maxUploadBodyBytes = 16 << 20
)

const contentSecurityPolicy = "default-src 'self'; " +
	"style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data:; " +
	"object-src 'none'; " +
	"base-uri 'self'; " +
	"form-action 'self'; " +
	"frame-ancestors 'none'"

// requestIsSecure reports whether the client reached us over HTTPS, either
// directly or through the trusted reverse proxy.
func requestIsSecure(r *http.Request, trustProxy bool) bool {
	return r.TLS != nil || (trustProxy && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https"))
}

// securityHeaders adds browser hardening headers to every response.
func securityHeaders(next http.Handler, trustProxy bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=()")
		if requestIsSecure(r, trustProxy) {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		// File listings, queue state and downloads must not land in a shared
		// or disk cache.
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

// isSafeMethod reports whether a request method cannot change server state.
func isSafeMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
}

// requireJSONBody rejects state-changing API requests that are not
// application/json, so cross-site "simple" form or text/plain POSTs never
// reach a handler, and caps the request body size.
func requireJSONBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isSafeMethod(r.Method) || !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}

		limit := int64(maxJSONBodyBytes)
		if r.URL.Path == "/api/upload" {
			limit = maxUploadBodyBytes
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)

		// Logout carries no body; cross-origin protection still applies to it.
		if r.URL.Path == "/api/logout" {
			next.ServeHTTP(w, r)
			return
		}

		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" {
			http.Error(w, "Content-Type must be application/json", http.StatusUnsupportedMediaType)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// secureHandler wraps the application mux with CSRF defences and security
// headers. Cross-origin protection checks Sec-Fetch-Site and Origin on every
// non-safe request, whether or not authentication is enabled.
func secureHandler(next http.Handler, trustProxy bool) http.Handler {
	cop := http.NewCrossOriginProtection()
	return securityHeaders(cop.Handler(requireJSONBody(next)), trustProxy)
}

// streamWriteTimeout bounds each single write of a long response (log stream,
// download), replacing the server-wide WriteTimeout that bounds the whole
// response.
const streamWriteTimeout = 30 * time.Second

// deadlineWriter renews the connection's write deadline before every write.
type deadlineWriter struct {
	http.ResponseWriter
	rc *http.ResponseController
}

func renewingWriter(w http.ResponseWriter) http.ResponseWriter {
	return deadlineWriter{ResponseWriter: w, rc: http.NewResponseController(w)}
}

func (d deadlineWriter) Write(p []byte) (int, error) {
	_ = d.rc.SetWriteDeadline(time.Now().Add(streamWriteTimeout))
	return d.ResponseWriter.Write(p)
}

// Flush keeps http.Flusher working through the wrapper.
func (d deadlineWriter) Flush() { _ = d.rc.Flush() }

// Unwrap lets http.ResponseController reach the underlying writer.
func (d deadlineWriter) Unwrap() http.ResponseWriter { return d.ResponseWriter }

// connectErrorMessage maps an SFTP connection error to a message that is safe
// to return to the client.
func connectErrorMessage(err error) string {
	return sftpclient.PublicConnectError(err)
}
