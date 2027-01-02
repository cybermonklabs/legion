package supervise

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestAnAgentRunRelaunchLeavesTheInterruptionToItsRunner(t *testing.T) {
	t.Parallel()
	for _, ofLauncher := range []bool{false, true} {
		t.Run(fmt.Sprintf("agent run=%t", ofLauncher), func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.m.deps.AgentRun = func(token claim.Token, generation uint64) bool {
				return ofLauncher && token == testToken && generation == h.m.claim.Generation
			}
			h.must(StreamTurnStart{Claim: testToken})
			h.observe(runtime.Gone)
			h.relaunched()
			for where, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(testToken)} {
				if e := c.EndedWork; !e.Turn || e.Tells() == ofLauncher {
					t.Errorf("%s records %+v, want the cut turn, told by the agent's runner: %t", where, e, ofLauncher)
				}
			}
		})
	}
}

func TestALegacyProcessInterruptionIsNotToldByANewAgentRun(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: testToken})
	h.observe(runtime.Gone)
	h.m.deps.AgentRun = func(token claim.Token, generation uint64) bool {
		return token == testToken && generation == h.m.claim.Generation
	}
	h.relaunched()
	if got := h.claim().EndedWork; got.Told {
		t.Fatalf("the agent runner never saw the legacy process's work, but it was marked told: %+v", got)
	}
}

func TestAnUntoldLegacyInterruptionStaysUntoldWhenAnAgentRunAlsoEnds(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.m.claim.EndedWork = EndedWork{Cause: "legacy work was interrupted", Generation: 1, Turn: true}
	h.m.deps.AgentRun = func(claim.Token, uint64) bool { return true }
	h.must(StreamTurnStart{Claim: testToken})
	h.observe(runtime.Gone)
	h.relaunched()
	if got := h.claim().EndedWork; got.Told {
		t.Fatalf("the newer agent interruption hid untold legacy work: %+v", got)
	}
}
