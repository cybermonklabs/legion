//go:build testhooks

package core

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type writesTestHooks struct {
	WriteAttemptWait func() time.Duration          `json:"-" dispatch:"private"`
	WriteConflicted  func(route string, err error) `json:"-" dispatch:"private"`
}

func (h *writesTestHooks) WaitOfNextAttempt(drawn time.Duration) time.Duration {
	if h.WriteAttemptWait == nil {
		return drawn
	}
	return h.WriteAttemptWait()
}

func (h *writesTestHooks) RunAfterWriteConflict(route string, attempt *store.Attempt, err error) {
	if h.WriteConflicted != nil && !attempt.ConflictFired() {
		h.WriteConflicted(route, err)
	}
}
