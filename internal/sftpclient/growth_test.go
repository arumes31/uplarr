package sftpclient

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type grownInfo struct{ os.FileInfo }

func (g grownInfo) Size() int64 { return g.FileInfo.Size() + 1 }

// growOnStat makes the by-name lookup of the source report a larger file from
// its n-th call on, like a source that is still being written.
func growOnStat(t *testing.T, n int) {
	t.Helper()
	calls := 0
	old := osStat
	osStat = func(name string) (os.FileInfo, error) {
		calls++
		fi, err := old(name)
		if err != nil || calls < n {
			return fi, err
		}
		return grownInfo{fi}, nil
	}
	t.Cleanup(func() { osStat = old })
}

func newMockUploader(statSize int64) *SFTPClient {
	return &SFTPClient{
		RemoteDir: "/upload", Overwrite: true, DeleteAfterVerify: true,
		sftpClient: &mockSFTPClient{
			statFunc: func(p string) (os.FileInfo, error) {
				if statSize < 0 {
					return nil, os.ErrNotExist
				}
				return &mockFileInfo{size: statSize}, nil
			},
			createFunc: func(string) (SFTPFile, error) { return &mockSFTPFile{}, nil },
		},
	}
}

// A source that changes during the upload must not be published or deleted:
// only the bytes present at the start were sent.
func TestUploadRejectsSourceChangedDuringTransfer(t *testing.T) {
	src := filepath.Join(t.TempDir(), "growing.log")
	if err := os.WriteFile(src, []byte("first part"), 0600); err != nil {
		t.Fatal(err)
	}
	growOnStat(t, 1) // the post-copy check sees the larger file
	err := newMockUploader(-1).UploadFile(context.Background(), src)
	if err == nil || !strings.Contains(err.Error(), "changed during upload") {
		t.Fatalf("upload of a changing source = %v, want a 'changed during upload' error", err)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("source was deleted: %v", err)
	}
}

// A source that changes after the pre-publish check but before deletion is
// published (the server has a complete copy of what was read) but kept.
func TestDeleteAfterVerifyKeepsSourceChangedAfterPublish(t *testing.T) {
	src := filepath.Join(t.TempDir(), "late.log")
	if err := os.WriteFile(src, []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	growOnStat(t, 2) // post-copy check: unchanged; pre-delete check: grown
	if err := newMockUploader(3).UploadFile(context.Background(), src); err != nil {
		t.Fatalf("upload: %v", err)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("source changed after publish was deleted: %v", err)
	}
}

// Replacing the source by rename (how rsync and most editors write) while it
// uploads leaves the old file open: its handle looks unchanged, but the new
// version under the name was never sent and must survive.
func TestUploadRejectsSourceReplacedByRename(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "clip")
	if err := os.WriteFile(src, []byte("old version"), 0600); err != nil {
		t.Fatal(err)
	}
	client := newMockUploader(-1)
	replaced := false
	client.ProgressCallback = func(int64) {
		if replaced {
			return
		}
		replaced = true
		tmp := filepath.Join(dir, "clip.new")
		if err := os.WriteFile(tmp, []byte("new version"), 0600); err != nil {
			t.Error(err)
		}
		if err := os.Rename(tmp, src); err != nil {
			t.Skipf("cannot rename over an open file on this platform: %v", err)
		}
	}
	err := client.UploadFile(context.Background(), src)
	if err == nil || !strings.Contains(err.Error(), "changed during upload") {
		t.Fatalf("upload of a replaced source = %v, want a 'changed during upload' error", err)
	}
	if got, _ := os.ReadFile(src); string(got) != "new version" {
		t.Fatalf("replacement was lost: %q", got)
	}
}

// If the checkpoint cannot be read (a transient error, not "missing"), the
// partial might belong to someone else, so it must not be truncated.
func TestUnknownCheckpointDoesNotTruncatePartial(t *testing.T) {
	src := filepath.Join(t.TempDir(), "clip")
	if err := os.WriteFile(src, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	created := false
	client := &SFTPClient{
		RemoteDir: "/upload", Overwrite: true,
		sftpClient: &mockSFTPClient{
			partialPresent: true,
			statFunc: func(p string) (os.FileInfo, error) {
				if strings.HasSuffix(p, PartialSuffix) {
					return &mockFileInfo{size: 2}, nil
				}
				return nil, os.ErrNotExist
			},
			openFileFunc: func(string, int) (SFTPFile, error) { return nil, errors.New("connection timed out") },
			createFunc: func(p string) (SFTPFile, error) {
				if strings.HasSuffix(p, PartialSuffix) {
					created = true
				}
				return &mockSFTPFile{}, nil
			},
		},
	}
	if err := client.UploadFile(context.Background(), src); err == nil {
		t.Fatal("upload went ahead without knowing whether the partial is its own")
	}
	if created {
		t.Fatal("partial was truncated")
	}
}
