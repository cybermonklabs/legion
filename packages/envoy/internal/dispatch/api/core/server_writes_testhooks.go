//go:build testhooks

package core

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type writesTestHooks struct {
	writeAttemptWait atomic.Pointer[func() time.Duration]
	goingObserved    atomic.Pointer[func(ctx context.Context, key string)]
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

// SetAfterGoingObserve runs observe after an approved command-bar row was read again and found as it
// was shown, before its write starts, also while the server serves. A nil observe runs nothing.
func (h *writesTestHooks) SetAfterGoingObserve(observe func(ctx context.Context, key string)) {
	if observe == nil {
		h.goingObserved.Store(nil)
		return
	}
	h.goingObserved.Store(&observe)
}

func (h *writesTestHooks) RunAfterGoingObserve(ctx context.Context, key string) {
	if observe := h.goingObserved.Load(); observe != nil {
		(*observe)(ctx, key)
	}
}
