package agentrun

import (
	"context"
	"testing"
	"time"
)

func TestNoOrderIsTakenWhileTheRunnersLockIsHeld(t *testing.T) {
	t.Parallel()
	r := &runner{}
	r.mu.Lock()
	held, done := context.WithTimeout(t.Context(), 3*lockAgain)
	defer done()
	if r.Taken(held) {
		t.Error("the runner takes an order although its lock is held")
	}
	time.AfterFunc(2*lockAgain, r.mu.Unlock)
	if !r.Taken(t.Context()) {
		t.Error("the runner takes no order although its lock came free")
	}
	if !r.mu.TryLock() {
		t.Error("the question for an order left the lock taken")
	}
}
