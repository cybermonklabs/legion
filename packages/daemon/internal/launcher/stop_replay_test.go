package launcher

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A stop whose handler returned a failure after sending SIGTERM can be sent again with the same
// ID and bytes against the same generation. A completed success stays cached, so replaying that
// stop after a newer generation starts signals nothing.
func TestAFailedStopCanRetryTheSamePayloadButASuccessCannotStopANewerGeneration(t *testing.T) {
	t.Parallel()
	c := newCredentialCase(t, Config{})
	marker := filepath.Join(t.TempDir(), "ignores-sigterm")
	start := shimwire.LauncherStart{ID: "start-1", Generation: 1,
		Argv: []string{"/bin/sh", "-c", "trap '' TERM; touch " + marker + "; exec sleep 600"}}
	if result := c.m.start(context.Background(), start, startMark{received: time.Now()}); !result.OK {
		t.Fatal(result.Error)
	}
	testwait.Eventually(t, "the generation to install its SIGTERM disposition", func() bool {
		_, err := os.Stat(marker)
		return err == nil
	})
	faulted := false
	c.m.signalFault = func(sig syscall.Signal) error {
		if sig == syscall.SIGKILL && !faulted {
			faulted = true
			return errors.New("injected SIGKILL failure")
		}
		return nil
	}
	command := shimwire.LauncherStop{ID: "reach-attempt", Generation: 1, GraceMs: 50}
	if first := c.m.stop(command); first.OK {
		t.Fatal("the stop with an injected SIGKILL failure succeeded")
	}
	if retry := c.m.stop(command); !retry.OK {
		t.Fatalf("identical stop retry: %s", retry.Error)
	}
	testwait.Eventually(t, "the original generation to end", func() bool {
		c.m.mu.Lock()
		defer c.m.mu.Unlock()
		return c.m.child == nil && c.m.lastExit != nil && c.m.lastExit.Generation == 1
	})
	if result := c.start(context.Background(), 2, t.TempDir(), nil, startMark{received: time.Now()}); !result.OK {
		t.Fatal(result.Error)
	}
	if replay := c.m.stop(command); !replay.OK {
		t.Fatalf("successful stop replay: %s", replay.Error)
	}
	c.m.mu.Lock()
	newer := c.m.child
	c.m.mu.Unlock()
	if newer == nil || newer.generation != 2 {
		t.Fatal("replaying the completed stop ended the newer generation")
	}
	command.GraceMs++
	if changed := c.m.stop(command); changed.OK {
		t.Fatal("a stop ID accepted a changed payload")
	}
}
