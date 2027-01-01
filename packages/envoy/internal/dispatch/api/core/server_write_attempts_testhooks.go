//go:build testhooks

package core

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type writeAttemptsTestHooks struct {
	// WriteAttemptWait gives the wait before the next attempt of a write, in place of the random one.
	WriteAttemptWait func() time.Duration `json:"-" dispatch:"private"`
	// WriteConflicted hears of each attempt that Postgres ended for a conflict, except one that an armed
	// fault ended.
	WriteConflicted func(route string, err error) `json:"-" dispatch:"private"`
}

func (h *writeAttemptsTestHooks) attemptWait(wait time.Duration) time.Duration {
	if h.WriteAttemptWait != nil {
		return h.WriteAttemptWait()
	}
	return wait
}

func (h *writeAttemptsTestHooks) AfterWriteConflict(route string, attempt *store.Attempt, err error) {
	if h.WriteConflicted != nil && !attempt.ConflictFired() {
		h.WriteConflicted(route, err)
	}
}
