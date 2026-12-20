//go:build unix

// packages/envoy/cmd/cipher/gh_lock_unix.go
//
// The lock agent-secrets gh holds over one held release (gh_held.go) while it releases, reads or
// renews the session's grant, so calls that start together release it once. The lock is released
// by the process ending too, so a call killed while it holds one leaves none.
package main

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/redact"
)

// lockGhHeld takes an exclusive flock on path, made 0600 where it is not there, waiting for whoever
// holds it, and answers the release. Its errors name the held directory by the key dir's name,
// never its path.
func lockGhHeld(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open the held release's lock in %s: %w", ghDirName(ghHeldDir), redact.File(err))
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		f.Close()
		return nil, fmt.Errorf("lock the held release in %s: %w", ghDirName(ghHeldDir), err)
	}
	return func() {
		_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
		f.Close()
	}, nil
}
