//go:build testhooks

package core

import (
	"sync/atomic"
	"time"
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

func (h *writesTestHooks) RunAfterWriteConflict(route string, err error) {
	if h.WriteConflicted != nil {
		h.WriteConflicted(route, err)
	}
}
