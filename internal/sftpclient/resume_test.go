package sftpclient

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const mib = 1024 * 1024

// resumeCase writes a random local file plus an optional remote partial
// (derived from the payload) and checkpoint, uploads through the real
// in-process SFTP server, and checks the result byte for byte.
func resumeCase(t *testing.T, size int, partial func(payload []byte) []byte, checkpoint string) {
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
	if info, err := os.Stat(src); err == nil {
		// %SRC% stands for the identity of the source just written.
		checkpoint = strings.ReplaceAll(checkpoint, "%SRC%", fmt.Sprintf("%d %d", info.Size(), info.ModTime().UnixNano()))
	}
	if partial != nil {
		if err := os.WriteFile(dst+PartialSuffix, partial(payload), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if checkpoint != "" {
		if err := os.WriteFile(dst+PartialSuffix+checkpointSuffix, []byte(checkpoint), 0600); err != nil {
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
	resumeCase(t, 12*mib+77, withGap(10*mib, 3*mib, 4*mib), "2097152 %SRC%")
}

// An unreadable checkpoint means nothing in the partial is trusted, even if
// its prefix matches.
func TestResumeWithUnusableCheckpointRestarts(t *testing.T) {
	resumeCase(t, 12*mib+77, withGap(10*mib, 7*mib, 8*mib), "garbage")
}

// A partial larger than the (since shrunk) source cannot be resumed: its old
// tail would never be overwritten.
func TestResumeRestartsWhenPartialExceedsSource(t *testing.T) {
	longer := func(p []byte) []byte { return append(append([]byte(nil), p...), make([]byte, mib)...) }
	resumeCase(t, 3*mib, longer, "2097152 %SRC%")
}

// A file under the partial name without a checkpoint was not created by an
// upload (e.g. a finished file from an older version). It must be left alone.
func TestForeignPartialIsNotTruncated(t *testing.T) {
	localDir, remoteDir := t.TempDir(), t.TempDir()
	src := filepath.Join(localDir, "clip")
	if err := os.WriteFile(src, []byte("new data"), 0600); err != nil {
		t.Fatal(err)
	}
	const foreignContent = "a finished file from an older version"
	foreign := filepath.Join(remoteDir, "clip"+PartialSuffix)
	if err := os.WriteFile(foreign, []byte(foreignContent), 0600); err != nil {
		t.Fatal(err)
	}
	port, cleanup := startMockSFTPServer(t, "user1", "pass1", remoteDir)
	defer cleanup()
	client := SFTPClient{Host: "127.0.0.1", Port: port, User: "user1", Password: "pass1", SkipHostKeyVerification: true, RemoteDir: "."}
	if err := client.Connect(); err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.UploadFile(context.Background(), src); err == nil {
		t.Fatal("upload overwrote a file it does not own")
	}
	if got, _ := os.ReadFile(foreign); string(got) != foreignContent {
		t.Fatalf("foreign file was changed: %q", got)
	}
}

// A partial from another file is detected by its prefix; the restart must
// rewind the local file the prefix check has read from.
func TestResumeMismatchRestartsFromZero(t *testing.T) {
	other := func(payload []byte) []byte {
		p := make([]byte, 3*mib)
		_, _ = rand.Read(p)
		return p
	}
	resumeCase(t, 5*mib+3, other, "2097152 %SRC%")
}

// A checkpoint beyond the partial's size is not trusted.
func TestResumeIgnoresCheckpointPastPartial(t *testing.T) {
	resumeCase(t, 5*mib, withGap(2*mib, 0, 0), "4194304 %SRC%")
}

// A checkpoint written for a different version of the source (same length,
// different modification time) is not trusted.
func TestResumeRestartsWhenSourceChanged(t *testing.T) {
	// Bytes 1.5-2 MiB differ: past the compared prefix, before the checkpoint.
	resumeCase(t, 5*mib, withGap(4*mib, mib+mib/2, 2*mib), fmt.Sprintf("%d %d 1", 2*mib, 5*mib))
}

// Multi-segment uploads write checkpoints along the way and clean them up.
func TestSegmentedUploadIsExact(t *testing.T) {
	old := checkpointEvery
	checkpointEvery = 1 * mib
	t.Cleanup(func() { checkpointEvery = old })
	resumeCase(t, 5*mib+123, nil, "")
}

func TestIsReservedName(t *testing.T) {
	for name, want := range map[string]bool{
		"clip.mp4":                     false,
		"clip" + PartialSuffix:         true,
		"clip" + PartialSuffix + ".ok": true,
		"dir/clip" + PartialSuffix:     true,
		"dir" + PartialSuffix + "/a":   false,
		"clip.UPLARR-PART.ok":          true,
	} {
		if got := IsReservedName(name); got != want {
			t.Errorf("IsReservedName(%q) = %v, want %v", name, got, want)
		}
	}
}
