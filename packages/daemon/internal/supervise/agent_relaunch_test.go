package supervise

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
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

func TestOnlyAStartAfterACutOffTurnSaysThatATurnWasCutOff(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.m.deps.AgentRun = func(claim.Token, uint64) bool { return true }
	wants := func(when string, want bool) {
		t.Helper()
		spec, err := h.m.spawnSpec(h.ctx, "boot", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if spec.CutTurn != want {
			t.Errorf("%s the start says that a turn was cut off: %t, want %t", when, spec.CutTurn, want)
		}
	}
	wants("before any turn", false)
	h.must(StreamTurnStart{Claim: testToken})
	h.clock.Advance(time.Minute)
	h.observe(runtime.Gone)
	wants("after the end of the process during a turn", true)
	h.relaunched()
	wants("while the new process has begun no turn", true)
	h.reach(StateReady)
	h.clock.Advance(time.Minute)
	h.must(StreamTurnStart{Claim: testToken})
	wants("once a turn began again", false)
}

func TestAStartDoesNotAskForATurnThatNobodyOwes(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		said    []StreamTurnStart
		restart bool
		want    bool
	}{
		"a turn that a person stopped":      {said: []StreamTurnStart{{}, {Again: true, Stopped: true}}},
		"a compaction":                      {said: []StreamTurnStart{{NoWork: true}}},
		"a turn that asked the model later": {said: []StreamTurnStart{{NoWork: true}, {Again: true}}, want: true},
		"a compaction that a daemon which started again has not heard of": {said: []StreamTurnStart{{NoWork: true}}, restart: true},
		"a turn that a daemon which started again has not heard of":       {said: []StreamTurnStart{{}}, restart: true, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateReady)
			h.clock.Advance(time.Minute)
			for _, said := range tc.said {
				said.Claim = testToken
				h.must(said)
			}
			if tc.restart {
				h.restart()
			}
			h.m.deps.AgentRun = func(claim.Token, uint64) bool { return true }
			h.clock.Advance(time.Minute)
			h.observe(runtime.Gone)
			spec, err := h.m.spawnSpec(h.ctx, "boot", false, nil)
			if err != nil {
				t.Fatal(err)
			}
			if spec.CutTurn != tc.want {
				t.Errorf("the start says that a turn was cut off: %t, want %t; the ended work is %+v", spec.CutTurn, tc.want, h.claim().EndedWork)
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
	h.must(RequestDeliver{Claim: testToken, ID: "held-message", Task: "private operator words"})
	h.m.TaskMessageBlocked("the held message names another launch")
	h.m.TaskMessageBlocked("the held message names another launch")
	const line = "supervise: a held message prevents binding a task by command"
	if got := h.records.of(line); len(got) != 1 {
		t.Fatalf("same-state block logged %d times: %+v", len(got), got)
	}
	h.m.mu.Lock()
	h.m.claim.State = StateLaunching
	h.m.mu.Unlock()
	h.m.TaskMessageBlocked("the held message names another launch")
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
	h.must(RequestDeliver{Claim: testToken, ID: "held-message", Task: "private operator words", Reason: "the operator supplied this task"})
	h.m.deps.TaskByCommand = func(c Claim) bool { return TaskByCommand(c, true, false) }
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
			restored.Pending.Phase, restored.Pending.Generation, restored.Pending.Entry = phase.Implementing, 3, 7
			restored.EndedWork = EndedWork{Generation: 2, Cause: "the previous process ended during its turn", Turn: true}
			h := newHarnessOf(t, restored)
			h.m.deps.TaskByCommand = func(Claim) bool { return byCommand }
			if err := h.store.PutDelivery(h.ctx, testToken, *restored.Pending); err != nil {
				t.Fatal(err)
			}
			before := h.claim().Budgets
			retired, err := h.m.RetireStoppedTask(h.ctx, phase.Implementing, 3, 7)
			if err != nil || !retired {
				t.Fatalf("retirement=%t err=%v, want retired with no retry error", retired, err)
			}
			c := h.claim()
			if c.Budgets != before || c.EndedWork.Told {
				t.Fatalf("retirement changed budgets or credited untold work: %+v", c)
			}
			if byCommand {
				if c.Pending != nil {
					t.Fatalf("command process kept a recovery delivery: %+v", c.Pending)
				}
			} else if c.Pending == nil || !c.Pending.Relaunch() {
				t.Fatalf("legacy control lost its recovery sentence: %+v", c.Pending)
			}
		})
	}
}
