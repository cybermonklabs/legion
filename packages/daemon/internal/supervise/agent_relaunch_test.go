package supervise

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestAnAgentRunRelaunchLeavesTheInterruptionToItsRunner(t *testing.T) {
	t.Parallel()
	for _, byCommand := range []bool{false, true} {
		t.Run(fmt.Sprintf("agent run=%t", byCommand), func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.m.deps.AgentRun = func(token claim.Token, generation uint64) bool {
				return byCommand && token == testToken && generation == h.m.claim.Generation
			}
			h.must(StreamTurnStart{Claim: testToken})
			h.observe(runtime.Gone)
			h.relaunched()
			c := h.claim()
			if byCommand {
				if c.Pending != nil || c.EndedWork.Tells() {
					t.Fatalf("the agent run kept an old-way relaunch delivery or untold history: pending=%+v ended=%+v", c.Pending, c.EndedWork)
				}
				if saved := h.store.load(testToken); saved.Pending != nil || saved.EndedWork.Tells() {
					t.Fatalf("the store retained the old recovery: pending=%+v ended=%+v", saved.Pending, saved.EndedWork)
				}
				return
			}
			if c.Pending == nil || !c.Pending.Relaunch() || !strings.Contains(h.wantPrompts(1)[0].Message, "interrupted") {
				t.Fatalf("the process of today's way lost its recovery sentence: %+v", c.Pending)
			}
		})
	}
}
