package supervise

import (
	"errors"
	"testing"
	"time"
)

// A fresh session asked in the window after a refused claim write is done when asked: the agent is
// stopped, its session left behind, and the claim admitted and written launching with no process,
// all at once, so a restart would relaunch it. The new agent's launch is made at the window's end,
// once, when the machine makes claim writes again.
func TestAFreshSessionInTheWindowLaunchesAtItsEnd(t *testing.T) {
	t.Parallel()
	h, s := refusingHarness(t, queuedClaim())
	h.reach(StateReady)
	until := h.clock.Now().Add(testProbe)
	s.refuseCalls("PutClaim")
	c := h.claim()
	if err := h.m.EntryGiven(h.ctx, c.Role, c.GivenEntry+1); !errors.Is(err, s.err) {
		t.Fatalf("the write that opens the window answered %v, want the store's refusal", err)
	}
	h.settle(h.m)
	s.refuseWhere(nil)
	stops, starts := len(h.calls("Stop")), h.starts(testToken)

	if err := h.handle(RequestFreshSession{Claim: testToken, By: AskedByOperator}); err != nil {
		t.Fatalf("the fresh session inside the window answered %v, want it taken", err)
	}
	got, stored := h.claim(), h.store.load(testToken)
	if got.State != StateLaunching || got.Locator != nil || got.Session != "" || len(h.calls("Stop")) != stops+1 {
		t.Fatalf("after the fresh session inside the window the claim is %s with process %+v and session %q, %d stops; want it launching with no process and no session, its agent stopped once",
			got.State, got.Locator, got.Session, len(h.calls("Stop"))-stops)
	}
	if stored.State != StateLaunching || stored.Locator != nil || stored.Session != "" {
		t.Fatalf("after the fresh session inside the window the row is %s with process %+v and session %q; want it written launching with no process and no session",
			stored.State, stored.Locator, stored.Session)
	}
	h.advance(until.Sub(h.clock.Now()) - time.Second)
	if n := h.starts(testToken) - starts; n != 0 {
		t.Fatalf("%d processes started inside the window, want none", n)
	}
	h.advance(time.Second)
	if n := h.starts(testToken) - starts; n != 1 {
		t.Fatalf("at the window's end the fresh session started %d processes, want its one launch", n)
	}
	h.advance(testProbe)
	if n := h.starts(testToken) - starts; n != 1 {
		t.Fatalf("a probe interval after the window %d processes started, want the one launch alone", n)
	}
}
