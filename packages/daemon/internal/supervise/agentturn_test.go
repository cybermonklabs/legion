package supervise

import (
	"context"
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

// Envoy carries the message, so it needs no shim, and no plugin of this process.
func TestAHeldMessageOfAnAgentByCommandWaitsForNoShimAndNoPlugin(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		floor        int
		relaunchable bool
	}{
		"no shim":                                    {},
		"the message asks for a newer plugin":        {floor: floorContract},
		"the process speaks another plugin contract": {relaunchable: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := updateHarness(t, olderContract)
			h.launch()
			h.must(RequestDeliver{Claim: h.token, Task: markedTask, MinPluginContract: tc.floor})
			h.register()
			var told []string
			h.m.deps.PluginContract, h.m.deps.PluginRelaunchable = floorContract, tc.relaunchable
			h.m.deps.TaskByCommand = func(Claim) bool { return true }
			h.m.deps.TellHeld = func(_ context.Context, _ Claim, _ Delivery, words string) error {
				told = append(told, words)
				return nil
			}
			h.ready()
			if p := h.claim().Pending; len(told) != 1 || p != nil {
				t.Errorf("Envoy got %q, and the claim still holds %+v; want the message once, and nothing held", told, p)
			}
		})
	}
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
