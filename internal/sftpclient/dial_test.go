package sftpclient

import (
	"net"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// A server that accepts TCP but never speaks SSH must not block Connect (and
// with it a queue worker) forever.
func TestDialSSHTimesOutOnSilentServer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	held := make(chan net.Conn, 1)
	go func() {
		if c, err := ln.Accept(); err == nil {
			held <- c // keep it open and silent
		}
	}()

	done := make(chan error, 1)
	go func() {
		_, err := dialSSH(ln.Addr().String(), &ssh.ClientConfig{
			User:            "u",
			HostKeyCallback: ssh.InsecureIgnoreHostKey(), // #nosec G106 -- test server
			Timeout:         300 * time.Millisecond,
		})
		done <- err
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("dialSSH succeeded against a silent server")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("dialSSH did not time out during the SSH handshake")
	}
	select {
	case c := <-held:
		_ = c.Close()
	default:
	}
}
