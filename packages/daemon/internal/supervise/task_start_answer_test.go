package supervise

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// askingHarness is a queued exact task claim whose asks of the task roster (Deps.TaskStartDue) are counted.
func askingHarness(t *testing.T) (*harness, *atomic.Int32) {
	t.Helper()
	asks := &atomic.Int32{}
	h, _ := refusingHarness(t, queuedClaim(), func(h *harness) {
		h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) { return token == testToken, nil }
		h.deps.TaskStartDue = func(Claim) { asks.Add(1) }
	})
	return h, asks
}

// A launch of an exact task claim that nobody asked for (a relaunch the machine makes itself) asks the task roster
// for nothing and offers no read of the claim's issue, as main did: the roster's own passes start a task worker's
// process. A start the machine was asked for (a start row's retry) asks the roster, and the machine keeps it until
// the roster's pass answers. The test fails while an unrequested launch also offers the read (askTaskStart).
func TestAnUnrequestedLaunchOfATaskClaimAsksTheRosterForNothing(t *testing.T) {
	t.Parallel()
	h, asks := askingHarness(t)

	h.m.mu.Lock()
	err := h.m.launchGated(h.ctx, false, false, false, nil, "a relaunch of the machine's own", false)
	asked := h.m.taskStartAsked
	h.m.mu.Unlock()
	if err != nil || asks.Load() != 0 || asked != nil {
		t.Fatalf("the unrequested launch returned %v, asked the roster %d times and keeps the ask %+v; want no error, no ask and nothing kept",
			err, asks.Load(), asked)
	}
	h.wantCalls("Spawn", 0)

	h.m.mu.Lock()
	err = h.m.launchGated(h.ctx, false, false, true, nil, "a start row's retry", false)
	asked = h.m.taskStartAsked
	h.m.mu.Unlock()
	if err != nil || asks.Load() != 1 || asked == nil {
		t.Fatalf("the requested start returned %v, asked the roster %d times and keeps the ask %+v; want no error, one ask and the ask kept",
			err, asks.Load(), asked)
	}
	h.wantCalls("Spawn", 0)
}

// The roster's answer to a machine that holds no ask is no answer at all, so it reads nothing first: in the window
// after a refused claim write it returns that the machine asks for nothing, with no error. A machine that holds an
// ask still waits out that window and keeps the ask. The test fails while AnswerTaskStart reads the window before it
// checks for an ask.
func TestTheRostersAnswerToAMachineWithNoAskWaitsForNothing(t *testing.T) {
	t.Parallel()
	h, _ := askingHarness(t)
	h.m.mu.Lock()
	h.m.writesWaitUntil = h.clock.Now().Add(testProbe)
	h.m.mu.Unlock()

	still, err := h.m.AnswerTaskStart(h.ctx, false)
	if still || err != nil {
		t.Fatalf("the answer to a machine with no ask, in the writes window, = (%t, %v); want (false, nil)", still, err)
	}

	h.m.mu.Lock()
	h.m.taskStartAsked = &askedTaskStart{requested: true, cause: "a start row's retry"}
	h.m.mu.Unlock()
	still, err = h.m.AnswerTaskStart(h.ctx, false)
	h.m.mu.Lock()
	kept := h.m.taskStartAsked
	h.m.mu.Unlock()
	if err == nil || kept == nil {
		t.Fatalf("the answer to a machine with an ask, in the writes window, = (%t, %v) and the ask kept is %+v; want the window's wait and the ask kept",
			still, err, kept)
	}
	h.wantCalls("Spawn", 0)
	h.wantCalls("Resume", 0)
}
