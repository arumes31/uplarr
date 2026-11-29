package sftpclient

import (
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"
)

// A transfer killed mid-way (crash, or a trim that never ran) can leave a gap
// in the partial file: with concurrent writes a later write lands after an
// earlier one is lost. Such a gap lies within the last write window, past the
// 1 MiB prefix that resume compares. Resuming must still produce exact bytes.
func TestResumeRewritesGapInPartialFile(t *testing.T) {
	localDir := t.TempDir()
	remoteDir := t.TempDir()

	const mib = 1024 * 1024
	payload := make([]byte, 12*mib+77)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	srcPath := filepath.Join(localDir, "payload.bin")
	if err := os.WriteFile(srcPath, payload, 0600); err != nil {
		t.Fatal(err)
	}

	// 10 MiB partial whose bytes 7-8 MiB were never written. The default
	// write window is 4 MiB, so the gap sits inside it.
	partial := append([]byte(nil), payload[:10*mib]...)
	clear(partial[7*mib : 8*mib])
	if err := os.WriteFile(filepath.Join(remoteDir, "payload.bin"+PartialSuffix), partial, 0600); err != nil {
		t.Fatal(err)
	}

	port, cleanup := startMockSFTPServer(t, "user1", "pass1", remoteDir)
	defer cleanup()
	client := SFTPClient{
		Host: "127.0.0.1", Port: port, User: "user1", Password: "pass1",
		SkipHostKeyVerification: true, RemoteDir: ".", Overwrite: true,
	}
	if err := client.Connect(); err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()

	if err := client.UploadFile(context.Background(), srcPath); err != nil {
		t.Fatalf("upload: %v", err)
	}
	if got, want := sha256File(t, filepath.Join(remoteDir, "payload.bin")), sha256File(t, srcPath); got != want {
		t.Fatalf("resumed upload is corrupt:\n got %s\nwant %s", got, want)
	}
}
