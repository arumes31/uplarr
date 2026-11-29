package sftpclient

import (
	"context"
	"os"
	"path/filepath"
)

// Path-based upload entry points used only by tests. Production uploads go
// through UploadRootFileWithRetry so every open stays inside an os.Root.

var osOpen = func(name string) (File, error) {
	return os.Open(filepath.Clean(name))
}

var osRemove = os.Remove

var osStat = os.Stat

func pathSource(localPath string) localSource {
	return localSource{
		path:   localPath,
		open:   func() (File, error) { return osOpen(localPath) },
		remove: func() error { return osRemove(localPath) },
		stat:   func() (os.FileInfo, error) { return osStat(localPath) },
	}
}

func (s *SFTPClient) UploadFile(ctx context.Context, localPath string) error {
	return s.upload(ctx, pathSource(localPath))
}

func (s *SFTPClient) UploadFileWithRetry(ctx context.Context, localPath string, maxRetries int) error {
	return s.uploadWithRetry(ctx, pathSource(localPath), maxRetries)
}
