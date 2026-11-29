package sftpclient

import (
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

const mib = 1024 * 1024

// resumeCase writes a random local file plus an optional remote partial
// (derived from the payload) and checkpoint, uploads through the real
// in-process SFTP server, and checks the result byte for byte.
func resumeCase(t *testing.T, size int, partial func(payload []byte) []byte, checkpoint int64) {
	t.Helper()
	localDir, remoteDir := t.TempDir(), t.TempDir()
	payload := make([]byte, size)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(localDir, "payload.bin")
	if err := os.WriteFile(src, payload, 0600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(remoteDir, "payload.bin")
	if partial != nil {
		if err := os.WriteFile(dst+PartialSuffix, partial(payload), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if checkpoint > 0 {
		if err := os.WriteFile(dst+PartialSuffix+checkpointSuffix, []byte(strconv.FormatInt(checkpoint, 10)), 0600); err != nil {
			t.Fatal(err)
		}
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
	if err := client.UploadFile(context.Background(), src); err != nil {
		t.Fatalf("upload: %v", err)
	}
	if got, want := sha256File(t, dst), sha256File(t, src); got != want {
		t.Fatalf("uploaded file is corrupt:\n got %s\nwant %s", got, want)
	}
	for _, leftover := range []string{dst + PartialSuffix, dst + PartialSuffix + checkpointSuffix} {
		if _, err := os.Stat(leftover); err == nil {
			t.Errorf("%s left behind", filepath.Base(leftover))
		}
	}
}

// withGap returns the first n bytes of payload with [from, to) zeroed, like a
// partial file whose concurrent writes were cut off with one write lost.
func withGap(n, from, to int) func([]byte) []byte {
	return func(payload []byte) []byte {
		p := append([]byte(nil), payload[:n]...)
		clear(p[from:to])
		return p
	}
}

// A gap past the checkpoint (where unacknowledged writes were in flight) must
// be rewritten, however far from the end it is.
func TestResumeRewritesPastCheckpoint(t *testing.T) {
	resumeCase(t, 12*mib+77, withGap(10*mib, 3*mib, 4*mib), 2*mib)
}

// Without a checkpoint nothing in the partial is trusted, even if its prefix
// matches.
func TestResumeWithoutCheckpointRestarts(t *testing.T) {
	resumeCase(t, 12*mib+77, withGap(10*mib, 7*mib, 8*mib), 0)
}

// A partial from another file is detected by its prefix; the restart must
// rewind the local file the prefix check has read from.
func TestResumeMismatchRestartsFromZero(t *testing.T) {
	other := func(payload []byte) []byte {
		p := make([]byte, 3*mib)
		_, _ = rand.Read(p)
		return p
	}
	resumeCase(t, 5*mib+3, other, 2*mib)
}

// A checkpoint beyond the partial's size is not trusted.
func TestResumeIgnoresCheckpointPastPartial(t *testing.T) {
	resumeCase(t, 5*mib, withGap(2*mib, 0, 0), 4*mib)
}

// Multi-segment uploads write checkpoints along the way and clean them up.
func TestSegmentedUploadIsExact(t *testing.T) {
	old := checkpointEvery
	checkpointEvery = 1 * mib
	t.Cleanup(func() { checkpointEvery = old })
	resumeCase(t, 5*mib+123, nil, 0)
}

func TestIsReservedName(t *testing.T) {
	for name, want := range map[string]bool{
		"clip.mp4":                     false,
		"clip" + PartialSuffix:         true,
		"clip" + PartialSuffix + ".ok": true,
		"dir/clip" + PartialSuffix:     true,
		"dir" + PartialSuffix + "/a":   false,
	} {
		if got := IsReservedName(name); got != want {
			t.Errorf("IsReservedName(%q) = %v, want %v", name, got, want)
		}
	}
}
