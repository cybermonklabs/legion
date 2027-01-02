//go:build testhooks

package core

import "time"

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

func (h *writesTestHooks) RunAfterWriteConflict(route string, err error) {
	if h.WriteConflicted != nil {
		h.WriteConflicted(route, err)
	}
}
