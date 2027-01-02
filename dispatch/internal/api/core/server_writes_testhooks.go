//go:build testhooks

package core

import (
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

type writesTestHooks struct {
	writeAttemptWait atomic.Pointer[func() time.Duration]
	WriteConflicted  func(route string, err error) `json:"-" dispatch:"private"`
}

// SetWriteAttemptWait replaces the drawn wait before a write's next attempt, also while the server
// serves. A nil wait brings the drawn one back.
func (h *writesTestHooks) SetWriteAttemptWait(wait func() time.Duration) {
	if wait == nil {
		h.writeAttemptWait.Store(nil)
		return
	}
	h.writeAttemptWait.Store(&wait)
}

func (h *writesTestHooks) WaitOfNextAttempt(drawn time.Duration) time.Duration {
	if wait := h.writeAttemptWait.Load(); wait != nil {
		return (*wait)()
	}
	return drawn
}

func (h *writesTestHooks) RunAfterWriteConflict(route string, attempt *store.Attempt, err error) {
	if h.WriteConflicted != nil && !attempt.ConflictFired() {
		h.WriteConflicted(route, err)
	}
}
