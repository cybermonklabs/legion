//go:build unix

package cipherclient

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/redact"
)

// LockPodFile takes the enrollment lock in path, which serializes the enrolments of one
// directory: one that waits out a lost key's enrollment holds it for up to PodLostKeyWait. held is
// called when another holds it, before the wait for it. named names the directory in an error.
func LockPodFile(path, named string, held func()) (func(), error) {
	f, err := openPodLock(path, named)
	if err != nil {
		return nil, err
	}
	err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		if held != nil {
			held()
		}
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX)
	}
	return podLockTaken(f, named, err)
}

// podLockPoll is how often LockPodFileContext tries again for a lock another holds. A try is one
// system call, so a short poll costs little and the wait ends soon after the holder lets go.
const podLockPoll = time.Second

// LockPodFileContext is LockPodFile for a process that must stop when ctx ends: nothing ends a
// flock that waits, so while another holds the lock it tries again every podLockPoll on clk, and
// answers ctx's error once ctx ends. A ctx that has ended takes no lock, also a free one: the
// enrolment it would serve does not run, and the lock would only keep another from its own.
func LockPodFileContext(ctx context.Context, clk clock.Clock, path, named string, held func()) (func(), error) {
	f, err := openPodLock(path, named)
	if err != nil {
		return nil, err
	}
	for first := true; ; first = false {
		if err := ctx.Err(); err != nil {
			f.Close()
			return nil, err
		}
		err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if !errors.Is(err, unix.EWOULDBLOCK) {
			return podLockTaken(f, named, err)
		}
		if first && held != nil {
			held()
		}
		if err := clk.Sleep(ctx, podLockPoll); err != nil {
			f.Close()
			return nil, err
		}
	}
}

func openPodLock(path, named string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open the enrollment lock in %s: %w", named, redact.File(err))
	}
	return f, nil
}

func podLockTaken(f *os.File, named string, err error) (func(), error) {
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("lock the enrollment lock in %s: %w", named, err)
	}
	return func() {
		_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
		f.Close()
	}, nil
}
