package sftpclient

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// growingFile reports a larger size from its second Stat on, like a source
// that is still being written while it uploads.
type growingFile struct {
	*os.File
	stats int
}

type grownInfo struct{ os.FileInfo }

func (g grownInfo) Size() int64 { return g.FileInfo.Size() + 1 }

func (g *growingFile) Stat() (os.FileInfo, error) {
	g.stats++
	fi, err := g.File.Stat()
	if err != nil || g.stats == 1 {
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
		return &growingFile{File: f}, nil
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
