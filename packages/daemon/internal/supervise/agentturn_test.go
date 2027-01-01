package supervise

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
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

func TestOnlyAnAgentRunReportsIdleWithoutATaskAndOnlyWhenItsTurnEnds(t *testing.T) {
	t.Parallel()
	for _, agentRun := range []bool{false, true} {
		h := newHarness(t)
		h.readyWithoutAShim()
		h.m.deps.AgentRun = func(_ claim.Token, _ uint64) bool { return agentRun }
		var idle int
		h.m.OnDurableState(func(_ Claim, state ClaimState) {
			if state == StateIdle {
				idle++
			}
		})
		h.must(StreamTurnStart{Claim: testToken})
		h.must(StreamTurnEnd{Claim: testToken})
		for range 3 {
			h.must(StreamTurnEnd{Claim: testToken})
		}
		want := 0
		if agentRun {
			want = 1
		}
		if idle != want {
			t.Fatalf("agent run=%t reported idle %d times, want %d", agentRun, idle, want)
		}
	}
}
