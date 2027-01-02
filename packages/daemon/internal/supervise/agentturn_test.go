package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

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

func TestATurnWithoutATaskReportsItsEndForAnAgentRunOrWhereItIsAskedFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		agentRun, asked bool
		want            int
	}{
		{},
		{agentRun: true, want: 1},
		{asked: true, want: 1},
		{agentRun: true, asked: true, want: 1},
	} {
		h := newHarness(t)
		h.readyWithoutAShim()
		h.m.deps.AgentRun = func(_ claim.Token, _ uint64) bool { return tc.agentRun }
		var idle int
		h.m.OnDurableState(func(_ Claim, state ClaimState) {
			if state == StateIdle {
				idle++
			}
		})
		if h.m.ReportTurnEnd() {
			t.Fatal("an agent at rest takes the request to report the end of its turn")
		}
		h.must(StreamTurnStart{Claim: testToken})
		if tc.asked && !h.m.ReportTurnEnd() {
			t.Fatal("an agent in its turn refuses the request to report its end")
		}
		for range 4 {
			h.must(StreamTurnEnd{Claim: testToken})
		}
		h.must(StreamTurnStart{Claim: testToken})
		h.must(StreamTurnEnd{Claim: testToken})
		want := tc.want
		if tc.agentRun {
			want++
		}
		if idle != want {
			t.Fatalf("agent run=%t, asked=%t: reported idle %d times after two turns, want %d", tc.agentRun, tc.asked, idle, want)
		}
	}
}
