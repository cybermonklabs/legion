//go:build linux

package main

import (
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

const (
	systemctlChildSocket = "AGENT_SECRETS_TEST_SYSTEMCTL_OWNER"
	systemctlChildBinary = "AGENT_SECRETS_TEST_SYSTEMCTL_BINARY"
	systemctlChildArg    = "--envoy-test-systemctl-sleeper"
)

const systemctlSleep = `exec "$` + systemctlChildBinary + `" ` + systemctlChildArg

func startedAsSystemctlSleeper() bool {
	return len(os.Args) > 1 && os.Args[1] == systemctlChildArg
}

func sleepAsSystemctlChild() error {
	owner, err := net.Dial("unix", os.Getenv(systemctlChildSocket))
	if err != nil {
		return fmt.Errorf("systemctl stand-in startup cancelled: %w", err)
	}
	defer owner.Close()
	if _, err := io.Copy(io.Discard, owner); err != nil {
		return fmt.Errorf("systemctl stand-in owner connection: %w", err)
	}
	return nil
}

type systemctlChild struct {
	listener  net.Listener
	accepted  net.Conn
	accepting chan struct{}
	closeOnce sync.Once
}

func newSystemctlChild(t *testing.T) *systemctlChild {
	t.Helper()
	if err := copyRefusal(); err != nil {
		t.Fatal(err)
	}
	binary, err := filepath.Abs(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", filepath.Join(shortTempDir(t), "child.sock"))
	if err != nil {
		t.Fatal(err)
	}
	child := &systemctlChild{listener: listener, accepting: make(chan struct{})}
	go func() {
		defer close(child.accepting)
		child.accepted, _ = listener.Accept()
	}()
	t.Cleanup(child.closeLifetime)
	t.Setenv(systemctlChildSocket, listener.Addr().String())
	t.Setenv(systemctlChildBinary, binary)
	return child
}

func (c *systemctlChild) closeLifetime() {
	c.closeOnce.Do(func() {
		_ = c.listener.Close()
		<-c.accepting
		if c.accepted != nil {
			_ = c.accepted.Close()
		}
	})
}

func (c *systemctlChild) start(t *testing.T, call func() error) <-chan error {
	t.Helper()
	answer, finished := make(chan error, 1), make(chan struct{})
	t.Cleanup(func() {
		c.closeLifetime()
		<-finished
	})
	go func() {
		defer close(finished)
		answer <- call()
	}()
	return answer
}

func (c *systemctlChild) waitRunning(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case <-c.accepting:
	case err := <-done:
		t.Fatalf("the call returned before its systemctl was running: %v", err)
	}
}
