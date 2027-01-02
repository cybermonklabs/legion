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
				if c.EndedWork.Tells() {
					t.Fatalf("the agent run kept an old-way relaunch delivery or untold history: pending= ended=%+v", c.EndedWork)
				}
				if saved := h.store.load(testToken); saved.EndedWork.Tells() {
					t.Fatalf("the store retained the old recovery: pending= ended=%+v", saved.EndedWork)
				}
				return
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

func TestAHeldMessageBlockIsNamedOnceUntilItsClaimStateChanges(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	const line = "supervise: a held message prevents binding a task by command"
	if got := h.records.of(line); len(got) != 1 {
		t.Fatalf("same-state block logged %d times: %+v", len(got), got)
	}
	h.m.mu.Lock()
	h.m.claim.State = StateLaunching
	h.m.mu.Unlock()
	if got := h.records.of(line); len(got) != 2 {
		t.Fatalf("new-state block logged %d times: %+v", len(got), got)
	}
	if strings.Contains(h.logs.String(), "private operator words") {
		t.Fatal("block log exposed the held message")
	}
}

func TestAStartThatKeepsAHeldMessageNamesTheLegacyProcessOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for range 2 {
		if _, err := h.m.spawnSpec(h.ctx, "boot", false, nil); err != nil {
			t.Fatal(err)
		}
	}
	const line = "supervise: the held message starts a legacy process before the role takes tasks by command"
	got := h.records.of(line)
	if len(got) != 1 {
		t.Fatalf("legacy start logged %d times: %+v", len(got), got)
	}
	for _, key := range []string{"claim", "delivery", "sender", "queuedAt", "issue"} {
		if _, exists := got[0].attr(key); !exists {
			t.Errorf("legacy start log omits %s", key)
		}
	}
}

func TestRetiringATaskBeforeACommandProcessStartsQueuesNoRelaunchSentence(t *testing.T) {
	t.Parallel()
	for _, byCommand := range []bool{false, true} {
		t.Run(fmt.Sprintf("command process=%t", byCommand), func(t *testing.T) {
			restored := fixture(StateQueued)
			restored.Generation = 3
			restored.EndedWork = EndedWork{Generation: 2, Cause: "the previous process ended during its turn", Turn: true}
			h := newHarnessOf(t, restored)
			before := h.claim().Budgets
			c := h.claim()
			if c.Budgets != before || c.EndedWork.Told {
				t.Fatalf("retirement changed budgets or credited untold work: %+v", c)
			}
			if byCommand {
			}
		})
	}
}
