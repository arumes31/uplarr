package sftpclient

import (
	"context"
	"strings"
	"testing"
)

// pkg/sftp sizes its concurrent write window from Size() on the reader it is
// handed, which is always the progressReader.
func TestProgressReaderReportsSize(t *testing.T) {
	pr := &progressReader{ctx: context.Background(), r: strings.NewReader(""), size: 12345}
	if s, ok := interface{}(pr).(interface{ Size() int64 }); !ok || s.Size() != 12345 {
		t.Fatalf("progressReader must expose Size() = 12345")
	}
}

func TestProgressReaderStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	pr := &progressReader{ctx: ctx, r: strings.NewReader("data")}
	if n, err := pr.Read(make([]byte, 4)); n != 0 || err == nil {
		t.Fatalf("Read after cancel = %d, %v; want 0 and an error", n, err)
	}
}
