package supervise

import (
	"context"
	"errors"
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

func owesTurnHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.deps.AgentRun = func(claim.Token, uint64) bool { return true }
	h.m.deps.AgentRun = h.deps.AgentRun
	h.reach(StateReady)
	h.clock.Advance(time.Minute)
	return h
}

func (h *harness) wantsCutTurn(when string, want bool) {
	h.t.Helper()
	spec, err := h.m.spawnSpec(h.ctx, "boot", false, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	if spec.CutTurn != want {
		h.t.Errorf("%s the start says that a turn was cut off: %t, want %t; the ended work is %+v", when, spec.CutTurn, want, h.claim().EndedWork)
	}
	if stored := h.store.load(h.token).SessionRun.OwesTurn(); stored != want {
		h.t.Errorf("%s the store says that the agent owes a turn: %t, want %t", when, stored, want)
	}
}

func (h *harness) wantsStoppedWork(when string, want uint64) {
	h.t.Helper()
	spec, err := h.m.spawnSpec(h.ctx, "boot", false, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	if stored := h.store.load(h.token).SessionRun.StoppedGeneration; spec.StoppedGeneration != want || stored != want {
		h.t.Errorf("%s the start says that the work up to process %d was stopped, and the store up to process %d, want %d",
			when, spec.StoppedGeneration, stored, want)
	}
}

func (h *harness) stopsWork(generation uint64) {
	h.t.Helper()
	if err := h.m.DropEndedTurn(h.ctx, generation); err != nil {
		h.t.Fatalf("stop the work of process %d: %v", generation, err)
	}
}

func (h *harness) loses(when string) {
	h.t.Helper()
	h.clock.Advance(time.Minute)
	h.observe(runtime.Gone)
	h.wantsCutTurn(when, true)
	h.relaunched()
	h.clock.Advance(time.Minute)
}

func (h *harness) holdsATask() {
	h.m.deps.TaskClaim = func(context.Context, claim.Token) (bool, error) { return true, nil }
}

func TestAnAgentOwesItsTurnFromTheFirstRequestToTheModelUntilThatTurnEnds(t *testing.T) {
	t.Parallel()
	h := owesTurnHarness(t)
	h.wantsCutTurn("before any turn", false)
	h.must(StreamTurnStart{Claim: testToken})
	h.wantsCutTurn("in a turn that asked the model", true)
	h.loses("after the end of the process during that turn")
	h.wantsCutTurn("while the new process has begun no turn", true)
	h.loses("after a second process ended before it began a turn")
	h.must(StreamTurnStart{Claim: testToken, NoWork: true})
	h.wantsCutTurn("in a turn that has not asked the model yet", true)
	h.loses("after a third process ended in a turn that had not asked the model")
	h.must(StreamTurnStart{Claim: testToken, NoWork: true})
	h.must(StreamTurnEnd{Claim: testToken})
	h.wantsCutTurn("after a turn that asked the model nothing", true)
	h.must(StreamTurnStart{Claim: testToken, Turn: "turn-1"})
	h.wantsCutTurn("in the turn that goes on", true)
	h.must(StreamTurnEnd{Claim: testToken})
	h.wantsCutTurn("after the end of the turn that went on, and before anybody said why it ended", true)
	h.mustQuiet(StreamTurnEnd{Claim: testToken, Generation: h.generation(), Saved: "turn-1"})
	h.wantsCutTurn("after the saved end of the turn that went on", false)
	h.clock.Advance(time.Minute)
	h.observe(runtime.Gone)
	h.wantsCutTurn("after the end of a process that ran no turn", false)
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
		"a compaction that a daemon which started again has not heard of":          {said: []StreamTurnStart{{NoWork: true}}, restart: true},
		"a turn that a daemon which started again has not heard of":                {said: []StreamTurnStart{{}}, restart: true, want: true},
		"a turn that asked the model later, and the daemon started again":          {said: []StreamTurnStart{{NoWork: true}, {Again: true}}, restart: true, want: true},
		"a turn that a person stopped before the daemon started again":             {said: []StreamTurnStart{{}, {Again: true, Stopped: true}}, restart: true},
		"a turn that a person stopped before it asked the model, and a new daemon": {said: []StreamTurnStart{{NoWork: true}, {Again: true, NoWork: true, Stopped: true}}, restart: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := owesTurnHarness(t)
			for _, said := range tc.said {
				said.Claim = testToken
				h.must(said)
			}
			if tc.restart {
				h.restart()
			}
			h.clock.Advance(time.Minute)
			h.observe(runtime.Gone)
			h.wantsCutTurn("after the end of the process", tc.want)
		})
	}
}

func TestAStopOfTheClaimOrOfItsWorkEndsTheTurnThatTheAgentOwes(t *testing.T) {
	t.Parallel()
	gone := func(h *harness) {
		h.clock.Advance(time.Minute)
		h.observe(runtime.Gone)
		h.wantsCutTurn("after the end of the process during the turn", true)
	}
	cancelled := func(h *harness, ends int) {
		before := len(h.calls("Stop"))
		if err := h.m.StopTaskProcess(h.ctx, h.generation(), true); err != nil {
			h.t.Fatalf("stop the process of the cancelled task: %v", err)
		}
		h.stopsWork(h.generation())
		if stops := len(h.calls("Stop")) - before; stops != ends {
			h.t.Fatalf("the cancel of the task stopped %d processes, want %d", stops, ends)
		}
	}
	for name, stop := range map[string]func(h *harness){
		"a person stops the claim in its turn": func(h *harness) {
			h.must(RequestStop{Claim: testToken, By: AskedByOperator})
		},
		"the controller stops the claim in its turn": func(h *harness) {
			h.must(RequestStop{Claim: testToken, By: AskedByController})
		},
		"the pod ends in the turn, and a person's stop reaches the claim after it": func(h *harness) {
			gone(h)
			h.must(RequestStop{Claim: testToken, By: AskedByOperator})
		},
		"the issue leaves the workflow in the turn": func(h *harness) {
			h.must(RequestEnd{Claim: testToken, Reason: "the issue moved to backlog", CutsTurn: true})
		},
		"the pod ends in the turn, and the end for an issue that left the workflow comes after it": func(h *harness) {
			gone(h)
			h.must(RequestEnd{Claim: testToken, Reason: "the issue moved to backlog", CutsTurn: true})
		},
		"the task is stopped in the turn, and the pod ends before the stop ends the session": func(h *harness) {
			stopped := RequestEnd{Claim: testToken, Reason: "the task was stopped", TaskStopped: true}
			if err := h.handle(stopped); !errors.Is(err, ErrInTurn) {
				h.t.Fatalf("the stop of the task of a claim in a turn = %v, want ErrInTurn", err)
			}
			h.wantsCutTurn("while the turn of the stopped task still runs", true)
			gone(h)
			h.must(stopped)
		},
		"the plan cancels the task in its turn": func(h *harness) {
			cancelled(h, 1)
		},
		"the pod ends in the turn, and the plan cancels the task after it": func(h *harness) {
			h.holdsATask()
			gone(h)
			h.wantState(StateQueued)
			cancelled(h, 0)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := owesTurnHarness(t)
			h.must(StreamTurnStart{Claim: testToken})
			h.wantsCutTurn("in a turn that asked the model", true)
			stop(h)
			h.wantState(StateQueued)
			h.wantsCutTurn("after the stop", false)
			h.wantsStoppedWork("after the stop", h.generation())
		})
	}
}

func TestAnEndThatStopsNoWorkKeepsTheTurnThatTheAgentOwes(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		gone bool
		end  Event
		then func(h *harness)
	}{
		"a project release": {end: RequestEnd{Claim: testToken, Reason: "the project release ends it", ProjectRelease: true, CutsTurn: true},
			then: func(h *harness) {
				h.must(RequestStop{Claim: testToken, By: AskedByOperator})
				h.wantsCutTurn("after a person stopped the released claim", false)
			}},
		"the daemon's own stop": {end: RequestStop{Claim: testToken, By: AskedByDaemon}},
		"an end of the daemon after the pod ended in the turn": {gone: true, end: RequestEnd{Claim: testToken, Reason: "the daemon ends the session"},
			then: func(h *harness) {
				h.must(RequestEnd{Claim: testToken, Reason: "the task was stopped", TaskStopped: true})
				h.wantsCutTurn("after the stop of the task reached the queued claim", false)
			}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := owesTurnHarness(t)
			h.must(StreamTurnStart{Claim: testToken})
			if tc.gone {
				h.clock.Advance(time.Minute)
				h.observe(runtime.Gone)
			}
			h.must(tc.end)
			h.wantState(StateQueued)
			h.wantsCutTurn("after the end", true)
			h.wantsStoppedWork("after the end", 0)
			if tc.then != nil {
				tc.then(h)
			}
		})
	}
}

func TestARestartOfAReadyTaskProcessKeepsTheTurnThatTheAgentOwes(t *testing.T) {
	t.Parallel()
	for name, gone := range map[string]bool{"while the process runs": false, "after the process ended": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := owesTurnHarness(t)
			h.must(StreamTurnStart{Claim: testToken})
			h.loses("after the end of the process during the turn")
			h.holdsATask()
			ready := h.claim()
			if gone {
				h.observe(runtime.Gone)
				h.wantState(StateQueued)
			}
			if err := h.m.StopReadyTaskProcess(h.ctx, ready); err != nil {
				t.Fatalf("stop the ready process for its restart: %v", err)
			}
			h.wantState(StateQueued)
			h.wantsCutTurn("after the stop of the ready process", true)
			h.wantsStoppedWork("after the stop of the ready process", 0)
		})
	}
}

func TestTheOwedTurnStaysOfTheProcessThatAskedTheModelAndEndsWithItsTask(t *testing.T) {
	t.Parallel()
	h := owesTurnHarness(t)
	asked := h.generation()
	h.must(StreamTurnStart{Claim: testToken})
	h.loses("after the end of the process during the turn")
	h.must(StreamTurnStart{Claim: testToken, NoWork: true})
	later := h.generation()
	if got := h.claim().SessionRun.OwedTurnGeneration; got != asked || later == asked {
		t.Fatalf("in process %d, which has not asked the model, the owed turn is of process %d, want %d", later, got, asked)
	}
	h.stopsWork(asked)
	h.wantsCutTurn("while a process runs", true)
	h.holdsATask()
	h.clock.Advance(time.Minute)
	h.observe(runtime.Gone)
	h.wantState(StateQueued)
	h.stopsWork(asked)
	h.wantsCutTurn("after the end of the owed turn of that process", false)
	h.wantsStoppedWork("after the end of the owed turn of that process", asked)
}

func TestTheStopOfWorkReachesThatProcessAndTheOnesBeforeItAlone(t *testing.T) {
	t.Parallel()
	h := owesTurnHarness(t)
	h.must(StreamTurnStart{Claim: testToken})
	h.loses("after the end of the process during the turn")
	h.must(StreamTurnStart{Claim: testToken})
	h.holdsATask()
	h.observe(runtime.Gone)
	h.wantState(StateQueued)
	last := h.generation()
	for _, stop := range []struct {
		generation, upTo uint64
		owes             bool
	}{{last - 1, last - 1, true}, {last + 1, last - 1, true}, {last, last, false}, {last - 1, last, false}} {
		h.stopsWork(stop.generation)
		when := fmt.Sprintf("after the stop of the work of process %d of %d", stop.generation, last)
		h.wantsCutTurn(when, stop.owes)
		h.wantsStoppedWork(when, stop.upTo)
	}
}

func TestTheWorkOfTheLastProcessIsStoppedAlsoWhenItOwesNoTurn(t *testing.T) {
	t.Parallel()
	h := owesTurnHarness(t)
	h.holdsATask()
	h.observe(runtime.Gone)
	h.wantState(StateQueued)
	h.stopsWork(h.generation())
	h.wantsStoppedWork("after the stop of the work of the last process", h.generation())
}

func TestATurnAfterTheStopOfEarlierWorkIsOwed(t *testing.T) {
	t.Parallel()
	h := owesTurnHarness(t)
	h.must(StreamTurnStart{Claim: testToken})
	stopped := h.generation()
	h.must(RequestEnd{Claim: testToken, Reason: "the issue moved to backlog", CutsTurn: true})
	h.must(RequestSpawn{Claim: testToken})
	h.relaunched()
	h.must(StreamTurnStart{Claim: testToken})
	h.loses("after the end of the process in a turn that came after the stop")
	h.wantsStoppedWork("after that turn", stopped)
}

func TestTheWordOfTheLauncherDecidesWhetherTheAgentOwesATurn(t *testing.T) {
	t.Parallel()
	h := owesTurnHarness(t)
	says := func(generation uint64, owes bool) {
		h.mustQuiet(StreamTurnOwed{Claim: testToken, Generation: generation, Owes: owes})
	}
	h.must(StreamTurnStart{Claim: testToken, Turn: "turn-1"})
	h.must(StreamTurnEnd{Claim: testToken})
	says(h.generation(), true)
	h.wantsCutTurn("after a turn that was interrupted while its launcher lives", true)
	h.restart()
	says(h.generation()-1, false)
	h.wantsCutTurn("after the word of the launcher of another run", true)
	says(h.generation(), false)
	h.wantsCutTurn("after the launcher said that the agent owes none", false)
	says(h.generation(), true)
	h.wantsCutTurn("after the launcher said that the agent owes one", true)
	if err := h.m.StopTaskProcess(h.ctx, h.generation(), true); err != nil {
		t.Fatal(err)
	}
	h.stopsWork(h.generation())
	says(h.generation(), true)
	h.wantsCutTurn("after the launcher spoke of work that was stopped", false)
	if owed := h.claim().SessionRun.OwedTurnGeneration; owed != 0 {
		t.Errorf("the claim names process %d as the one of an owed turn, and the work of it was stopped", owed)
	}
}

func TestARecordOfAnEndedTurnFromBeforeTheStoredDebtOwesNoTurn(t *testing.T) {
	t.Parallel()
	h := owesTurnHarness(t)
	h.m.claim.EndedWork = EndedWork{At: h.clock.Now(), Cause: "the pod of the agent ended", Generation: h.m.claim.Generation, Turn: true, AgentRun: true}
	h.wantsCutTurn("with a record that a daemon before this one wrote,", false)
}

func TestTheDebtOfATurnIsInTheSameWriteAsTheTurn(t *testing.T) {
	t.Parallel()
	h := owesTurnHarness(t)
	h.store.fail("PutClaimStep", errBoom)
	if err := h.handle(StreamTurnStart{Claim: testToken}); !errors.Is(err, errBoom) {
		t.Fatalf("the start of a turn whose step is not written = %v, want the error of the store", err)
	}
	h.store.fail("PutClaimStep", nil)
	h.restart()
	h.wantState(StateWorking)
	h.clock.Advance(time.Minute)
	h.observe(runtime.Gone)
	h.wantsCutTurn("after a daemon that wrote the turn and not its step,", true)
}

func TestTheEndThatTheLauncherSavedSettlesTheTurnThatTheAgentOwes(t *testing.T) {
	t.Parallel()
	t.Run("of the turn that the daemon heard begin", func(t *testing.T) {
		t.Parallel()
		h := owesTurnHarness(t)
		h.must(StreamTurnStart{Claim: testToken, Turn: "turn-2"})
		h.restart()
		h.mustQuiet(StreamTurnEnd{Claim: testToken, Generation: h.generation(), Saved: "turn-1"})
		h.wantState(StateWorking)
		h.wantsCutTurn("after the saved end of the turn before it", true)
		h.mustQuiet(StreamTurnEnd{Claim: testToken, Generation: h.generation(), Saved: "turn-2"})
		h.wantState(StateWorking)
		h.wantsCutTurn("after the saved end of that turn", false)
	})
	for name, tc := range map[string]struct {
		next  StreamTurnStart
		rests bool
	}{
		"that came while a compaction ran":                        {next: StreamTurnStart{NoWork: true}},
		"that came after the next turn failed and waits to go on": {rests: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := owesTurnHarness(t)
			h.must(StreamTurnStart{Claim: testToken, Turn: "turn-1"})
			h.must(StreamTurnEnd{Claim: testToken})
			tc.next.Claim, tc.next.Turn = testToken, "turn-2"
			h.must(tc.next)
			if tc.rests {
				h.must(StreamTurnEnd{Claim: testToken})
				h.wantState(StateIdle)
			}
			h.wantsCutTurn("before the saved ends", true)
			h.mustQuiet(StreamTurnEnd{Claim: testToken, Generation: h.generation(), Saved: "turn-1"})
			h.wantsCutTurn("after the saved end of the first turn", tc.rests)
			h.mustQuiet(StreamTurnEnd{Claim: testToken, Generation: h.generation(), Saved: "turn-2"})
			h.wantsCutTurn("after the saved end of the second one", false)
		})
	}
	t.Run("of a turn that ran while no daemon did", func(t *testing.T) {
		t.Parallel()
		h := owesTurnHarness(t)
		h.must(StreamTurnStart{Claim: testToken, Turn: "turn-1"})
		h.loses("after the end of the process during the turn")
		h.mustQuiet(StreamTurnEnd{Claim: testToken, Generation: h.generation() - 1, Saved: "turn-0"})
		h.wantsCutTurn("after the saved end of a turn of the run before,", true)
		h.mustQuiet(StreamTurnEnd{Claim: testToken, Generation: h.generation(), Saved: "turn-2"})
		h.wantState(StateReady)
		h.wantsCutTurn("after the saved end of a turn of this run,", false)
	})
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
