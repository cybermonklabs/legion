//go:build linux

package testfifo

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	envoytestwait "github.com/sjawhar/envoy/testwait"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A plain open of a fifo waits for a writer; the watch reads that wait from the kernel, answers it,
// and its own open for writing lets the waiting open go on. The verdict waits for the watch with
// testwait.Remaining, not a short span of its own: a loaded machine only makes the open slower to
// start.
func TestAWatchSeesAPlainOpenOfItsFifoAndLetsItGoOn(t *testing.T) {
	RequireWatch(t)
	path := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	opened := make(chan error, 1)
	go func() {
		file, err := os.Open(path)
		if err == nil {
			err = file.Close()
		}
		opened <- err
	}()
	watch := &Watch{Path: path}
	bound := testwait.Remaining(t)
	giveUp := time.After(bound)
	poll := time.NewTicker(envoytestwait.Poll)
	defer poll.Stop()
	for seen := false; !seen; {
		select {
		case <-poll.C:
			var err error
			if seen, err = watch.Opened(); err != nil {
				t.Fatalf("Opened: %v", err)
			}
		case <-giveUp:
			t.Fatalf("the watch never answered the plain open of %s within %s", path, bound)
		}
	}
	select {
	case err := <-opened:
		if err != nil {
			t.Fatalf("the plain open the watch answered ended with %v, want it to go on and close", err)
		}
	case <-time.After(envoytestwait.Bounded(t, testwait.DefaultSpan, 10*time.Second)):
		t.Fatal("the plain open the watch answered still waits: the watch's own open for writing did not let it go on")
	}
}
