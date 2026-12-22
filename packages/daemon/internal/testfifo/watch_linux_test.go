//go:build linux

package testfifo

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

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
	opened, ended := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(ended)
		file, err := os.Open(path)
		if err == nil {
			err = file.Close()
		}
		opened <- err
	}()
	// Registered before anything below can fail the test, the cleanup lets the opener go and waits
	// for it on every path: an end of the fifo opened for reading and writing, which never waits,
	// lets a waiting open go on, and the wait for the opener fails nothing, so a test that fails
	// before the watch answers leaves no open asleep behind it.
	t.Cleanup(func() {
		select {
		case <-ended:
			return
		default:
		}
		if release, err := os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK, 0); err == nil {
			defer release.Close()
		}
		select {
		case <-ended:
		case <-time.After(testwait.Bounded(t, testwait.DefaultSpan, 10*time.Second)):
			t.Error("the plain open of the fifo still waits after the test let it go")
		}
	})
	watch := &Watch{Path: path}
	bound := testwait.Remaining(t)
	giveUp := time.After(bound)
	poll := time.NewTicker(testwait.Poll)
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
	case <-time.After(testwait.Bounded(t, testwait.DefaultSpan, 10*time.Second)):
		t.Fatal("the plain open the watch answered still waits: the watch's own open for writing did not let it go on")
	}
}
