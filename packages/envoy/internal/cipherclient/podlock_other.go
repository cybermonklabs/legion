//go:build !unix

package cipherclient

import (
	"context"

	"github.com/sjawhar/envoy/clock"
)

// LockPodFile refuses: this platform has no flock.
func LockPodFile(string, string, func()) (func(), error) {
	return nil, ErrNoPodLock
}

// LockPodFileContext refuses: this platform has no flock.
func LockPodFileContext(context.Context, clock.Clock, string, string, func()) (func(), error) {
	return nil, ErrNoPodLock
}
