package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"uplarr/internal/models"
	"uplarr/internal/queue"
)

// Deleting a symlink in LOCAL_DIR must remove the link, never the folder it
// points to.
func TestLocalDeleteRemovesSymlinkNotTarget(t *testing.T) {
	localDir := t.TempDir()
	target := filepath.Join(localDir, "Photos")
	if err := os.MkdirAll(target, 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "keep.jpg"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(localDir, "latest")); err != nil {
		t.Skipf("symlinks not available: %v", err)
	}

	qm := queue.NewQueueManager(localDir, t.TempDir())
	defer qm.Shutdown()
	mux, err := SetupApp(models.Config{LocalDir: localDir}, qm)
	if err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, newJSONRequest("POST", "/api/files/action", strings.NewReader(`{"action":"delete","path":"latest"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("delete returned %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(target, "keep.jpg")); err != nil {
		t.Fatalf("deleting the symlink removed its target: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(localDir, "latest")); !os.IsNotExist(err) {
		t.Fatalf("symlink still exists: %v", err)
	}
}

func TestRemotePoolReusesAndDropsConnections(t *testing.T) {
	oldNewSFTP := NewSFTPClient
	t.Cleanup(func() { NewSFTPClient = oldNewSFTP })
	connects, closes := 0, 0
	NewSFTPClient = func(models.UploadRequest) SFTPClient {
		return &MockSFTPClient{
			ConnectFunc: func() error { connects++; return nil },
			CloseFunc:   func() { closes++ },
		}
	}

	p := newRemotePool(0)
	req := models.UploadRequest{Host: "h", User: "u", Password: "p"}

	_, release, err := p.get(req)
	if err != nil {
		t.Fatal(err)
	}
	// While in use, a second request shares the connection.
	_, release2, _ := p.get(req)
	release2(nil)
	release(nil)
	if connects != 1 {
		t.Fatalf("connects = %d, want 1 shared connection", connects)
	}

	// Idle connections are closed on the next request (idle timeout is 0 here).
	_, release, _ = p.get(models.UploadRequest{Host: "other"})
	release(nil)
	if len(p.clients) != 1 || closes != 1 {
		t.Fatalf("idle connection was not pruned: %d cached, %d closed", len(p.clients), closes)
	}

	// A failed operation drops the connection even when it is not idle; the
	// next request with the same config reconnects.
	p = newRemotePool(time.Hour)
	connects, closes = 0, 0
	_, release, _ = p.get(req)
	release(errors.New("connection lost"))
	if closes != 1 {
		t.Fatalf("failed connection was not closed (closes = %d)", closes)
	}
	_, release, _ = p.get(req)
	release(nil)
	if connects != 2 {
		t.Fatalf("connects = %d, want a reconnect after the failure", connects)
	}
}
