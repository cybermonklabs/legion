//go:build !linux

package daemon

import (
	"sync/atomic"
	"testing"
)

type stoppedHelperChild struct {
	exited, reaped atomic.Bool
}

func watchStoppedHelperChild(t *testing.T, _, name string, pid int) *stoppedHelperChild {
	t.Helper()
	t.Fatalf("watch %s, pid %d: this test reads a child's stop, exit and reap from a pidfd, which only Linux has", name, pid)
	return nil
}
