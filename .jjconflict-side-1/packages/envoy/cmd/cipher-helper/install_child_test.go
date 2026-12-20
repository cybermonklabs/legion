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

// systemctlSleep execs the silent sleeper so it alone holds the command's stdout and stderr,
// ensuring install's bound kills that process rather than a shell with a descendant still holding
// the output.
const systemctlSleep = `exec "$` + systemctlChildBinary + `" ` + systemctlChildArg

func startedAsSystemctlSleeper() bool {
	return len(os.Args) > 1 && os.Args[1] == systemctlChildArg
}

// sleepAsSystemctlChild reads until its owner closes the connection. It has no timer and never
// finishes on its own, so it cannot exit early before install's timeout and only install's
// timeout ends the command. The kernel closes the owner end when the test binary exits, so a
// sleeper cannot outlive that binary.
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
	// The stand-in shell has only the rig's bin on PATH, so a relative binary name cannot work.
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
	// Also close the lifetime if setup fails before start registers the call's join.
	t.Cleanup(child.closeLifetime)
	t.Setenv(systemctlChildSocket, listener.Addr().String())
	t.Setenv(systemctlChildBinary, binary)
	return child
}

// closeLifetime ends an accepted sleeper and cancels queued or future connections. Closing the
// listener releases its backlog and joins Accept before the accepted connection is closed.
// The socket lives in a 0700 directory of this test's own; no process lookup or signal is needed.
func (c *systemctlChild) closeLifetime() {
	c.closeOnce.Do(func() {
		_ = c.listener.Close()
		<-c.accepting
		if c.accepted != nil {
			_ = c.accepted.Close()
		}
	})
}

// start registers cleanup before launching call. The plain join keeps PATH and the timeout
// variables in place until call ends: a bounded join could restore the machine's PATH while
// install can still build another systemctl command. If call never returns, the join waits until
// the test binary's timeout; the test's own testwait.Receive has already failed naming what it
// waited for.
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
