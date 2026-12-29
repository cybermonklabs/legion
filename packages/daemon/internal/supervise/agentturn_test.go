package supervise

import "testing"

func (h *harness) readyWithoutAShim() {
	h.t.Helper()
	h.launch()
	h.register()
	h.ready()
	h.wantState(StateReady)
}

func TestATurnOfAnAgentWithoutAShimConnectionMovesTheClaimWorkingAndIdle(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.readyWithoutAShim()

	h.must(StreamTurnStart{Claim: testToken})
	h.wantState(StateWorking)
	h.must(StreamTurnEnd{Claim: testToken})
	h.wantState(StateIdle)
}

func TestATurnOfAnAgentWithoutAShimConnectionSendsNothingAndHoldsNoDelivery(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.readyWithoutAShim()

	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})

	if p := h.claim().Pending; p != nil {
		t.Fatalf("the claim holds the delivery %+v, want none: the new way gives the agent no task over this connection", p)
	}
	h.wantPrompts(0)
}
