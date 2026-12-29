package supervise

import (
	"context"
	"testing"
	"time"
)

// relaunchWaitingOnAnUnwrittenLaunch arms the relaunch timer of a claim whose launch the store did not write, and
// answers the Timer its expiry would fire. The store still refuses the claim's writes.
func relaunchWaitingOnAnUnwrittenLaunch(t *testing.T) (*harness, Timer) {
	t.Helper()
	h := newHarness(t)
	h.reach(StateRegistered)
	h.must(RequestDeliver{Claim: h.token, Task: "the task"})
	h.m.deps.Runtime = &failingWritesSuspend{Runtime: h.rt, store: h.store}
	h.advance(deadline)
	a, ok := h.m.timers[TimerRelaunch]
	if !ok || h.m.relaunch == nil {
		t.Fatalf("setup: the unwritten launch armed %v with relaunch %t, want its retry waiting", h.m.timers, h.m.relaunch != nil)
	}
	return h, Timer{Claim: h.token, Kind: TimerRelaunch, Generation: h.claim().Generation, Seq: a.seq, DeliveryID: a.deliveryID}
}

// holdFires makes each timer's fire wait until the returned release is called.
func holdFires(h *harness) (release func()) {
	gate := make(chan struct{})
	h.m.deps.Worker = func(ctx context.Context) context.Context { <-gate; return ctx }
	return func() { close(gate) }
}

func waitForLines(t *testing.T, h *harness, done func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !done(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the fires did not end: logged %v", h.logs.lines(""))
		}
	}
}

func TestARetryOfAWaitingLaunchAfterAPersonsStopStartsNothing(t *testing.T) {
	t.Parallel()
	h, expiry := relaunchWaitingOnAnUnwrittenLaunch(t)
	h.store.fail("PutClaim", nil)
	h.must(RequestStop{Claim: h.token, By: AskedByOperator})
	h.wantState(StateQueued)
	if c := h.claim(); !c.StopHolds() {
		t.Fatalf("setup: after the stop the claim holds stop mark %d at last start row %d, want the mark holding", c.StoppedStartRow, c.LastStartRow)
	}

	launches := len(h.calls("Resume")) + len(h.calls("Spawn"))

	retried := h.m.RetryWaitingLaunch()
	h.mustQuiet(expiry)
	h.advance(10 * testProbe)

	if c, after := h.claim(), len(h.calls("Resume"))+len(h.calls("Spawn")); retried || c.State != StateQueued || !c.StopHolds() || after != launches {
		t.Fatalf("the slot's retry of the stopped claim answered %t and left it %s with stop mark %t after %d new launches, want no retry, no launch and the claim stopped (R36)",
			retried, c.State, c.StopHolds(), after-launches)
	}
}

func TestARetryOfAWaitingLaunchThatRacesItsTimerOrItselfLaunchesOnce(t *testing.T) {
	t.Parallel()
	for _, second := range []string{"the timer's expiry", "a second retry"} {
		t.Run(second, func(t *testing.T) {
			t.Parallel()
			store := &epochStore{epoch: 1}
			h := lifecycleHarness(t, store, queuedClaim())
			h.reach(StateRegistered)
			h.m.deps.Runtime = &unansweredSuspend{Runtime: h.rt, store: store, checks: 1}
			h.advance(deadline)
			a, ok := h.m.timers[TimerRelaunch]
			if !ok || h.m.relaunch == nil {
				t.Fatalf("setup: the unchecked relaunch armed %v with relaunch %t, want its retry waiting", h.m.timers, h.m.relaunch != nil)
			}
			expiry := Timer{Claim: h.token, Kind: TimerRelaunch, Generation: h.claim().Generation, Seq: a.seq, DeliveryID: a.deliveryID}
			launches := len(h.calls("Resume")) + len(h.calls("Spawn"))
			stale := len(h.logs.lines("supervise: dropped a stale event"))
			release := holdFires(h)
			expired := make(chan error, 1)
			if !h.m.RetryWaitingLaunch() {
				t.Fatal("the slot's retry of the waiting launch answered no launch waited")
			}
			switch second {
			case "the timer's expiry":
				go func() { expired <- h.m.Handle(h.ctx, expiry) }()
			case "a second retry":
				if !h.m.RetryWaitingLaunch() {
					t.Fatal("the second retry of the waiting launch answered no launch waited")
				}
				expired <- nil
			}
			release()
			<-expired
			waitForLines(t, h, func() bool {
				return len(h.logs.lines("supervise: dropped a stale event")) > stale || len(h.calls("Resume"))+len(h.calls("Spawn")) > launches+1
			})
			h.settle(h.m)

			if after := len(h.calls("Resume")) + len(h.calls("Spawn")); after != launches+1 {
				t.Fatalf("the two fires of one relaunch timer launched %d times, want once: the second fire is stale", after-launches)
			}
		})
	}
}
