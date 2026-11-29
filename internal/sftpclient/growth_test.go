package sftpclient

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// growingFile reports a larger size from its growAt-th Stat on, like a source
// that is still being written while it uploads.
type growingFile struct {
	*os.File
	stats  int
	growAt int // the first Stat call (1-based) that sees the larger size
}

type grownInfo struct{ os.FileInfo }

func (g grownInfo) Size() int64 { return g.FileInfo.Size() + 1 }

func (g *growingFile) Stat() (os.FileInfo, error) {
	g.stats++
	fi, err := g.File.Stat()
	if err != nil || g.stats < g.growAt {
		return fi, err
	}
	return grownInfo{fi}, nil
}

// A source that changes during the upload must not be published or deleted:
// only the bytes present at the start were sent.
func TestUploadRejectsSourceChangedDuringTransfer(t *testing.T) {
	src := filepath.Join(t.TempDir(), "growing.log")
	if err := os.WriteFile(src, []byte("first part"), 0600); err != nil {
		t.Fatal(err)
	}
	oldOpen := osOpen
	osOpen = func(name string) (File, error) {
		f, err := os.Open(filepath.Clean(name))
		if err != nil {
			return nil, err
		}
		return &growingFile{File: f, growAt: 2}, nil
	}
	t.Cleanup(func() { osOpen = oldOpen })

	client := &SFTPClient{
		RemoteDir: "/upload", Overwrite: true, DeleteAfterVerify: true,
		sftpClient: &mockSFTPClient{
			statFunc:   func(string) (os.FileInfo, error) { return nil, os.ErrNotExist },
			createFunc: func(string) (SFTPFile, error) { return &mockSFTPFile{}, nil },
		},
	}
	err := client.UploadFile(context.Background(), src)
	if err == nil || !strings.Contains(err.Error(), "changed during upload") {
		t.Fatalf("upload of a changing source = %v, want a 'changed during upload' error", err)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("source was deleted: %v", err)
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

// A source that changes after the pre-publish check but before deletion is
// published (the server has a complete copy of what was read) but kept.
func TestDeleteAfterVerifyKeepsSourceChangedAfterPublish(t *testing.T) {
	src := filepath.Join(t.TempDir(), "late.log")
	if err := os.WriteFile(src, []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	oldOpen := osOpen
	osOpen = func(name string) (File, error) {
		f, err := os.Open(filepath.Clean(name))
		if err != nil {
			return nil, err
		}
		return &growingFile{File: f, growAt: 3}, nil // start, pre-publish: unchanged; pre-delete: grown
	}
	t.Cleanup(func() { osOpen = oldOpen })

	client := &SFTPClient{
		RemoteDir: "/upload", Overwrite: true, DeleteAfterVerify: true,
		sftpClient: &mockSFTPClient{
			statFunc:   func(string) (os.FileInfo, error) { return &mockFileInfo{size: 3}, nil },
			createFunc: func(string) (SFTPFile, error) { return &mockSFTPFile{}, nil },
		},
	}
	if err := client.UploadFile(context.Background(), src); err != nil {
		t.Fatalf("upload: %v", err)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("source changed after publish was deleted: %v", err)
	}
}
