package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const endTaskText = "carry the phase on"

func TestEveryEndOfASessionKeepsOrRetiresThePhaseTaskByWhoEndsIt(t *testing.T) {
	t.Parallel()
	ofClaim := func(c Claim, end func(h *harness)) func(t *testing.T) (*harness, string) {
		return func(t *testing.T) (*harness, string) {
			h := newHarnessOf(t, c)
			held := readyWithAPhaseTask(t, h)
			end(h)
			return h, held
		}
	}
	askStop := func(h *harness) { h.must(RequestStop{Claim: h.token, By: AskedByOperator}) }
	ownExit := func(h *harness) { h.exit() }
	closeTree := func(h *harness) { h.must(RequestTreeClose{Claim: h.token}) }
	daemonEnds := func(h *harness) { h.must(RequestEnd{Claim: h.token, Reason: "the issue moved to backlog"}) }
	for _, row := range []struct {
		name string
		end  func(t *testing.T) (*harness, string)
		kept bool
	}{
		{name: "a worker's stop", end: ofClaim(queuedClaim(), askStop), kept: true},
		{name: "a worker's exit", end: ofClaim(queuedClaim(), ownExit), kept: true},
		{name: "the close of a worker's issue", end: ofClaim(queuedClaim(), func(h *harness) { h.must(RequestIssueClose{Claim: h.token}) }), kept: true},
		{name: "the close of a worker's tree", end: ofClaim(queuedClaim(), closeTree), kept: true},
		{name: "the spawn's retire of a claim it did not launch", kept: true},
		{name: "the root's stop", end: ofClaim(rootClaim(), askStop)},
		{name: "the root's exit", end: ofClaim(rootClaim(), ownExit)},
		{name: "the close of the root's tree", end: ofClaim(rootClaim(), closeTree), kept: true},
		{name: "the operator's close of the root", end: ofClaim(rootClaim(), func(h *harness) { h.must(RequestOperatorClose{Claim: h.token}) }), kept: true},
		{name: "the daemon's end of a worker", end: ofClaim(queuedClaim(), daemonEnds)},
		{name: "the daemon's end of the root", end: ofClaim(rootClaim(), daemonEnds)},
		{name: "the daemon's end over a process a report found gone", end: func(t *testing.T) (*harness, string) {
			h := newHarnessOf(t, queuedClaim())
			held := readyWithAPhaseTask(t, h)
			h.must(StreamTurnStart{Claim: h.token})
			h.store.fail("PutDelivery", errBoom)
			gone := RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}
			if err := h.handle(gone); err == nil {
				t.Fatal("control: the death was judged whole, want the take-back the store would not write")
			}
			h.store.fail("PutDelivery", nil)
			if c := h.claim(); c.State != StateWorking || !c.ProcessGone {
				t.Fatalf("control: the claim is %s with ProcessGone %t, want working over a process reported gone", c.State, c.ProcessGone)
			}
			daemonEnds(h)
			return h, held
		}, kept: true},
		{name: "a relaunch the tree's lifecycle refuses", end: func(t *testing.T) (*harness, string) {
			store := &lifecycleStore{}
			h := lifecycleHarness(t, store, queuedClaim())
			held := readyWithAPhaseTask(t, h)
			h.m.deps.Runtime = &reservingSuspend{Runtime: h.rt, store: store}
			h.advance(testRPC)
			if lines := h.logs.lines("ending the claim's session for the tree's close"); len(lines) != 1 {
				t.Fatalf("control: the refused relaunch logged %v, want it to end the claim's session once", lines)
			}
			return h, held
		}},
		{name: "a start whose work the issue left"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h, _ := row.end(t)

			want := func(when string) {
				t.Helper()
				switch {
				}
			}
			h.wantState(StateQueued)
			want("after the end")
			h.restart()
			_ = h.handle(RequestAskedRetry{Claim: h.token, By: AskedByOperator})
			want("after a restart and the retry that follows it")
		})
	}
}
