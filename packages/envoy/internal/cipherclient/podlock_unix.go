//go:build unix

package cipherclient

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/redact"
)

// LockPodFile takes the enrollment lock in path, which serializes the enrolments of one
// directory: one that waits out a lost key's enrollment holds it for up to PodLostKeyWait. held is
// called when another holds it, before the wait for it. named names the directory in an error.
func LockPodFile(path, named string, held func()) (func(), error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open the enrollment lock in %s: %w", named, redact.File(err))
	}
	err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		if held != nil {
			held()
		}
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX)
	}
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("lock the enrollment lock in %s: %w", named, err)
	}
	return func() {
		_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
		f.Close()
	}, nil
}
