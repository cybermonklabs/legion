package supervise

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// wantFinishedTask checks that the numbered report finished the task in memory
// and in the store, rather than leaving it to be taken again.
func (h *takeHarness) wantFinishedTask(number uint64) {
	h.t.Helper()
	if p := h.claim().Pending; p != nil {
		h.t.Fatalf("the claim holds %+v after the let-go, want task %d finished by its report rather than taken back", p, number)
	}
	if stored := h.store.load(h.token); stored.Pending != nil || stored.TaskFinished != number {
		h.t.Fatalf("the store holds %+v with task %d finished, want task %d finished and nothing pending", stored.Pending, stored.TaskFinished, number)
	}
}

// Once the numbered report finishes the task, the next process end records no cut task turn.
func TestARelaunchRecordsNoTaskTurnForADeathBetweenATakesTurnEndAndItsReport(t *testing.T) {
	for _, report := range []struct {
		name  string
		kinds []string
	}{
		{name: "its report names a subagent", kinds: []string{"subagent"}},
		{name: "its report says nothing runs"},
	} {
		for _, tc := range []struct {
			name  string
			end   func(h *takeHarness)
			cause string
			// died and displaced are the record's type, which died and displaced give it
			// (EndedWork.Died, EndedWork.Displaced).
			died, displaced bool
		}{
			{name: "a death", end: func(h *takeHarness) { h.observe(runtime.Gone) },
				cause: endDied(runtime.Observation{Kind: runtime.Gone}), died: true},
			{name: "a repoint", end: func(h *takeHarness) { h.observe(runtime.StaleAddress) }, cause: endRepointed},
			{name: "a stale-plugin relaunch", end: func(h *takeHarness) {
				// The harness's register() walk records h.deps's contract, so the relaunched
				// process comes up on the contract this daemon now speaks.
				h.deps.PluginContract, h.m.deps.PluginContract = testTakeContract+1, testTakeContract+1
				h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
			}, cause: endStalePlugin},
			{name: "a displacement", end: func(h *takeHarness) { h.observeDisplaced(runtime.Gone) }, cause: endDisplaced, displaced: true},
		} {
			t.Run(tc.name+": "+report.name, func(t *testing.T) {
				h, number := overATakesEndedTurn(t, queuedClaim())
				h.reportActivity(report.kinds...)
				h.mustReport(nil)
				cutOff, at := h.generation(), h.clock.Now()

				tc.end(h)

				h.wantState(StateLaunching)
				h.wantFinishedTask(number)
				sent := len(h.prompts())
				if len(report.kinds) == 0 {
					if tc.displaced {
						// The judgement stands for a later report of the same launch, told
						// already since it ended nothing to tell (markDisplaced).
						h.wantEnded(EndedWork{At: at, Cause: tc.cause, Displaced: true, Generation: cutOff, Told: true})
					} else {
						h.wantNoEnded()
					}
					h.relaunched()
					h.m.Wait()
					h.wantPrompts(sent)
					return
				}
				h.wantEnded(EndedWork{At: at, Cause: tc.cause, Died: tc.died, Displaced: tc.displaced, Generation: cutOff,
					Background: true, Kinds: report.kinds, Reported: true})
				h.wantEndedLine(tc.cause)
				h.relaunched()
				told := h.mustTake()
				wantSays(t, told, "Your previous process ended because "+tc.cause+".", saysSubagentStopped)
				wantSaysNot(t, told, saysTaskTurn, saysTurnCut, "the daemon recorded no cause")
			})
		}
	}
}

func TestTakeGoesBackUnstartedWhenItsProcessDiesDuringCompaction(t *testing.T) {
	h, sent := takenBeforeACompaction(t)
	h.reportActivity("subagent")
	generation := h.generation()
	release, compacted := h.compactHeld()
	t.Cleanup(release)
	h.m.mu.Lock()
	noTurn := h.m.compacting != nil && !h.m.compacting.inTurn
	h.m.mu.Unlock()
	if !noTurn || !h.pending().awaitsStart() {
		t.Fatal("want a compaction in progress over a take that still awaits its turn")
	}

	h.observe(runtime.Gone)

	h.wantState(StateLaunching)
	release()
	if err := <-compacted; !errors.Is(err, ErrCompactProcessGone) {
		t.Fatalf("compaction answered %v, want ErrCompactProcessGone", err)
	}
	for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
		if e := c.EndedWork; !e.Died || e.Generation != generation || e.Turn || e.TaskTurn {
			t.Errorf("ended work = %+v; want the death of generation %d with no turn cut off", e, generation)
		}
		if p := c.Pending; p == nil || p.ID != sent.DeliveryID || p.Number != sent.Number ||
			p.taken() || p.TurnStarted || p.Interrupted {
			t.Errorf("pending = %+v; want task %d given back unstarted and not interrupted", p, sent.Number)
		}
	}
}

func TestTakeGoesBackInterruptedWhenItsTurnDiesAfterAFalseCompactionDeath(t *testing.T) {
	h, sent := takeAfterFalseCompactionDeath(t)
	h.must(StreamTurnStart{Claim: h.token})
	wantTakeAfterDeath(h, sent, true)
}

func TestTakeGoesBackUnstartedWhenItsProcessDiesAfterAFalseCompactionDeath(t *testing.T) {
	h, sent := takeAfterFalseCompactionDeath(t)
	wantTakeAfterDeath(h, sent, false)
}

func TestStreamingReconnectAfterAFalseCompactionDeathCutsTheTakesTurn(t *testing.T) {
	h, sent := takeAfterFalseCompactionDeath(t)
	h.reconnectLater()
	h.helloOf(true, true)
	h.answerAsk(true)
	wantTakeAfterDeath(h, sent, true)
}

func TestTurnEndAfterAFalseCompactionDeathLetsTheTakesLaterTurnBeCut(t *testing.T) {
	h, sent := takeAfterFalseCompactionDeath(t)
	// The end of a turn of the agent's own, whose start frame was lost, idles the claim.
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)
	h.must(StreamTurnStart{Claim: h.token})
	wantTakeAfterDeath(h, sent, true)
}

func TestStreamingSweepAfterAFalseCompactionDeathCutsTheTurnOfATakeWorkerWithAPushRow(t *testing.T) {
	h, finish := compactOverARestoredPushRow(t)
	dropCompactionAtFalseDeath(h, errUnanswered)
	finish(ErrCompactProcessGone)
	h.wantState(StateWorking)
	generation := h.generation()
	h.conn.SetStreaming(true)
	h.observe(runtime.Alive)
	h.observe(runtime.Gone)

	h.wantState(StateLaunching)
	for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
		if e := c.EndedWork; !e.Died || e.Generation != generation || !e.Turn || e.TaskTurn {
			t.Errorf("ended work = %+v; want the death of generation %d with a turn cut off but no task turn", e, generation)
		}
	}
}

func TestTakeIntoAFalseCompactionDeathLetsItsTurnBeCut(t *testing.T) {
	h, finish := compactOverARestoredPushRow(t)
	replaceRestoredPushRow(h)
	dropCompactionAtFalseDeath(h, errUnanswered)
	finish(ErrCompactProcessGone)
	h.wantState(StateWorking)
	h.observe(runtime.Alive)

	h.mustTake()
	h.wantState(StateIdle)
	wantTurnCutAfterTheIdleTake(h)
}

func TestTakeWaitsForLiveCompactionThenRuns(t *testing.T) {
	h, finish := compactOverARestoredPushRow(t)
	replaceRestoredPushRow(h)
	// The worker's host is idle and asks before the daemon reads the end of the handoff.
	number := h.pending().Number
	h.wantRefused(HoldInTurn)
	h.wantState(StateWorking)
	writes := len(h.taskValues().written())

	finish(nil)
	h.wantState(StateReady)
	if stored := h.store.load(h.token); stored.State != StateReady {
		t.Fatalf("stored state after compaction = %s, want %s", stored.State, StateReady)
	}
	if got := len(h.taskValues().written()); got != writes+1 {
		t.Fatalf("compaction end wrote %d task values, want one", got-writes)
	}

	// A foreign turn can start before the take sent in response to the new value arrives.
	h.must(StreamTurnStart{Claim: h.token})
	h.wantRefused(HoldInTurn)
	h.wantState(StateWorking)
	if stored := h.store.load(h.token); stored.State != StateWorking {
		t.Fatalf("stored state during the foreign turn = %s, want %s", stored.State, StateWorking)
	}
	h.mustQuiet(StreamTurnEnd{Claim: h.token})

	h.mustTake()
	h.must(StreamTurnStart{Claim: h.token})
	if p := h.pending(); p.Number != number || !p.startRecorded() {
		t.Fatalf("after the turn's start the claim holds %+v, want task %d's take given that turn", p, number)
	}
	h.must(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)
	h.wantFinishedOnce(finishedByReport)
}

func TestTakeAfterCompactionWithNoPendingTaskWaitsForTurn(t *testing.T) {
	h, finish := compactOverARestoredPushRow(t)
	retireFixturePhaseTask(h)
	finish(nil)
	h.must(RequestDeliver{Claim: h.token, Task: "the next task"})

	h.must(StreamTurnStart{Claim: h.token})
	h.wantRefused(HoldInTurn)
	h.wantState(StateWorking)
}

func TestTakeTurnEndDuringCompactionClearsAskFirst(t *testing.T) {
	h, finish := compactOverARestoredPushRow(t)
	replaceRestoredPushRow(h)
	// The shim lost the start, but replays the end before the handoff answer arrives.
	h.reconnectLater()
	h.helloOf(false, false)
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.m.mu.Lock()
	askFirst := h.m.askFirst
	h.m.mu.Unlock()
	if askFirst {
		t.Fatal("askFirst survived a turn end under compaction")
	}
	h.wantState(StateWorking)
	finish(nil)
}

func TestTakeTurnEndClearsBusyTurn(t *testing.T) {
	h := newBareTakeHarness(t)
	h.manualTakes()
	h.restore(reconnectFixture(StateWorking))
	h.m.mu.Lock()
	h.m.busyTurn = true
	h.m.mu.Unlock()

	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.m.mu.Lock()
	busy := h.m.busyTurn
	h.m.mu.Unlock()
	if busy {
		t.Fatal("the busy answer still asks about a turn that ended")
	}
}

func TestTakeTurnEndClearsStreamingStartAfterTaskRetirement(t *testing.T) {
	h := newBareTakeHarness(t)
	h.manualTakes()
	c := reconnectFixture(StateReady)
	c.Pending.Phase, c.Pending.Generation = phase.Implementing, 1
	h.restore(c)
	h.helloOf(true, false)
	h.answerAsk(false)
	release, compacted := h.compactHeld()
	t.Cleanup(release)
	h.reconnectLater()
	h.helloOf(false, true)
	h.answerAsk(true)
	retireFixturePhaseTask(h)
	wantTurnEndClearsAnswerAdmission(t, h)
	release()
	if err := <-compacted; err != nil {
		t.Fatal(err)
	}

	h.must(RequestDeliver{Claim: h.token, Task: "the next task"})
	release, compacted = h.compactHeld()
	t.Cleanup(release)
	h.must(StreamTurnStart{Claim: h.token})
	release()
	if err := <-compacted; err != nil {
		t.Fatal(err)
	}
	h.wantState(StateWorking)
}

func TestTakeTurnAfterFalseCompactionDeathRecordsStartBeforeEnd(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start func(*takeHarness)
	}{
		{"frame", func(h *takeHarness) { h.must(StreamTurnStart{Claim: h.token}) }},
		{"streaming-answer", func(h *takeHarness) {
			h.reconnectLater()
			h.helloOf(false, true)
			h.answerAsk(true)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, sent := takeAfterFalseCompactionDeath(t)
			tc.start(h)
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
			// No report came. The end record distinguishes the ended turn from the task
			// whose turn ran but still has to be given back on death.
			h.observe(runtime.Gone)
			for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
				if c.EndedWork.Turn || !c.EndedWork.TaskTurn || c.Pending == nil ||
					c.Pending.Number != sent.Number || c.Pending.taken() || !c.Pending.Interrupted {
					t.Errorf("end = %+v, pending = %+v; want task %d given back cut after its turn ended",
						c.EndedWork, c.Pending, sent.Number)
				}
			}
		})
	}
}

func replaceRestoredPushRow(h *takeHarness) {
	h.t.Helper()
	retireFixturePhaseTask(h)
	h.must(RequestDeliver{Claim: h.token, Task: "the next task"})
}

func retireFixturePhaseTask(h *takeHarness) {
	h.t.Helper()
	p := h.pending()
	if retired, err := h.m.RetireStoppedTask(h.ctx, p.Phase, p.Generation, 0); !retired || err != nil {
		h.t.Fatalf("retiring the stopped phase task = %t, %v; want true, nil", retired, err)
	}
}

func compactOverARestoredPushRow(t *testing.T) (*takeHarness, func(error)) {
	t.Helper()
	h := newBareTakeHarness(t)
	h.manualTakes()
	h.deps.Store = &epochStore{memStore: h.store, epoch: 1, unanswered: 1}
	// The worker is already on the take contract, but the delivery was queued
	// before the contract was enabled. It stays unsent on the first hello.
	h.deps.DeliveryWaits = func(c Claim) error {
		if pendingNumber(c.Pending) == 0 {
			return errBoom
		}
		return nil
	}
	c := fixture(StateReady)
	c.PluginContract, c.TreeEpoch = testTakeContract, 1
	c.Pending.Phase, c.Pending.Generation = phase.Implementing, 1
	h.restore(c)
	h.helloOf(true, false)
	release, compacted := h.compactHeld()
	t.Cleanup(release)
	return h, func(want error) {
		t.Helper()
		release()
		if err := <-compacted; !errors.Is(err, want) {
			t.Fatalf("compaction answered %v, want %v", err, want)
		}
	}
}

func dropCompactionAtFalseDeath(h *takeHarness, want error) {
	h.t.Helper()
	if !h.m.View().Claim.Compacting {
		h.t.Fatal("want the compaction still recorded when the first death arrives")
	}
	gone := RuntimeObservation{Observation: runtime.Observation{
		Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
	}}
	if err := h.handle(gone); !errors.Is(err, want) {
		h.t.Fatalf("first death answered %v, want %v", err, want)
	}
}

func wantTurnCutAfterTheIdleTake(h *takeHarness) {
	h.t.Helper()
	p := h.pending()
	h.must(StreamTurnStart{Claim: h.token})
	wantTakeAfterDeath(h, taken{DeliveryID: p.ID, Number: p.Number}, true)
}

func takeAfterFalseCompactionDeath(t *testing.T) (*takeHarness, taken) {
	t.Helper()
	h, sent := takenBeforeACompaction(t)
	locator := h.locator()
	release, compacted := h.compactHeld()
	t.Cleanup(release)
	store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	h.m.deps.Store = store
	gone := RuntimeObservation{Observation: runtime.Observation{
		Locator: locator, Kind: runtime.Gone, At: h.clock.Now(),
	}}
	if err := h.handle(gone); err == nil {
		t.Fatal("want the lifecycle check to refuse the relaunch")
	}
	release()
	if err := <-compacted; !errors.Is(err, ErrCompactProcessGone) {
		t.Fatalf("compaction answered %v, want ErrCompactProcessGone", err)
	}
	h.observe(runtime.Alive)
	store.failing = false
	if c := h.claim(); c.ProcessGone || c.Locator == nil || *c.Locator != locator {
		t.Fatalf("running verdict left process gone=%t, locator=%+v; want the original process running", c.ProcessGone, c.Locator)
	}

	return h, sent
}

func wantTakeAfterDeath(h *takeHarness, sent taken, interrupted bool) {
	h.t.Helper()
	generation := h.generation()
	h.observe(runtime.Gone)

	h.wantState(StateLaunching)
	for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
		if e := c.EndedWork; !e.Died || e.Generation != generation || e.Turn != interrupted || e.TaskTurn != interrupted {
			h.t.Errorf("ended work = %+v; want the death of generation %d with Turn and TaskTurn both %t", e, generation, interrupted)
		}
		if p := c.Pending; p == nil || p.ID != sent.DeliveryID || p.Number != sent.Number ||
			p.taken() || p.TurnStarted || p.Interrupted != interrupted {
			h.t.Errorf("pending = %+v; want task %d given back with TurnStarted false and Interrupted %t", p, sent.Number, interrupted)
		}
	}
}

func TestHeldSuspensionDoesNotCutAnUnstartedTakeAfterCompactionLostItsProcess(t *testing.T) {
	h, sent := takenBeforeACompaction(t)
	release, compacted := h.compactHeld()
	t.Cleanup(release)
	holdsTakeSuspension(h)
	unavailable := brokenConnection()
	h.store.fail("PutDelivery", unavailable)
	h.store.fail("PutClaimAndDelivery", unavailable)
	gone := RuntimeObservation{Observation: runtime.Observation{
		Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
	}}
	if err := h.handle(gone); !errors.Is(err, unavailable) {
		t.Fatalf("death answered %v, want the take-back write failure", err)
	}
	h.store.fail("PutDelivery", nil)
	h.store.fail("PutClaimAndDelivery", nil)
	release()
	if err := <-compacted; !errors.Is(err, ErrCompactProcessGone) {
		t.Fatalf("compaction answered %v, want ErrCompactProcessGone", err)
	}

	h.rt.FailSuspend(errBoom)
	h.advance(testStop)

	h.wantState(StateWorking)
	if p := h.pending(); p.Number != sent.Number || !p.awaitsStart() {
		t.Errorf("pending = %+v; want task %d still accepted after the runtime refused the stop", p, sent.Number)
	}
	if lines := h.logs.lines("suspending it mid-turn"); len(lines) != 0 {
		t.Errorf("suspension logged %q; want no mid-turn stop", lines)
	}
}

func TestTakeSuspensionDeadlineDoesNotStopAMissingCompaction(t *testing.T) {
	h := newBareTakeHarness(t)
	h.manualTakes()
	c := reconnectFixture(StateReady)
	c.Pending.Phase, c.Pending.Generation = phase.Implementing, 1
	h.restore(c)
	h.helloOf(true, false)
	h.answerAsk(false)
	h.mustTake()
	release, compacted := h.compactHeld()
	t.Cleanup(release)
	store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	h.m.deps.Store = store
	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{
		Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
	}}); err == nil {
		t.Fatal("want the lifecycle check to refuse the relaunch")
	}
	release()
	if err := <-compacted; !errors.Is(err, ErrCompactProcessGone) {
		t.Fatalf("compaction answered %v, want ErrCompactProcessGone", err)
	}
	store.failing = false
	h.observe(runtime.Alive)
	retireFixturePhaseTask(h)
	h.must(RequestDeliver{Claim: h.token, Task: "the next task"})
	holdsTakeSuspension(h)

	h.wantState(StateWorking)
	if c := h.claim(); c.Compacting || c.Pending == nil || c.Pending.Number == 0 || c.Pending.taken() {
		t.Fatalf("before the deadline: compacting=%t pending=%+v; want no compaction and an untaken numbered task", c.Compacting, c.Pending)
	}
	h.advance(testStop)

	h.wantState(StateSuspended)
	if lines := h.logs.lines("suspending it mid-compaction"); len(lines) != 0 {
		t.Errorf("deadline logged %q for a compaction no longer in flight", lines)
	}
	if lines := h.logs.lines("with no turn, compaction or report of a take left"); len(lines) != 1 {
		t.Errorf("deadline's no-work log = %q, want one line", lines)
	}
}

func TestTakeFalseCompactionDeathDoesNotKeepAnUnprovenCut(t *testing.T) {
	h, sent := takenBeforeACompaction(t)
	release, compacted := h.compactHeld()
	t.Cleanup(release)
	h.reconnectLater()
	h.helloOf(true, false)
	// The running verdict and the complete replay both precede the real death. The
	// first verdict arrived before the daemon could read the answer proving no turn ran.
	unavailable := brokenConnection()
	h.store.fail("PutDelivery", unavailable)
	dropCompactionAtFalseDeath(h, unavailable)
	release()
	if err := <-compacted; !errors.Is(err, ErrCompactProcessGone) {
		t.Fatalf("compaction answered %v, want ErrCompactProcessGone", err)
	}
	h.store.fail("PutDelivery", nil)
	h.observe(runtime.Alive)
	h.answerAsk(false)

	wantTakeAfterDeath(h, sent, false)
}

func TestTakeSuspensionKeepsACutViewForTheTakeBack(t *testing.T) {
	h := boundsHarness(t)
	number := h.takeOf("implement the plan")
	h.reconnectLater()
	h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator})

	h.wantState(StateSuspended)
	for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
		if p := c.Pending; p == nil || p.Number != number || p.taken() || !p.Interrupted {
			t.Errorf("pending = %+v, want task %d given back as a possible cut turn", p, number)
		}
	}
}

func TestHeldStopTakesBackTheTaskAtReconnectDeadlineAfterCompactionLostItsProcess(t *testing.T) {
	h, number := overATakesEndedTurn(t, queuedClaim())
	kept := h.locator()
	release, compacted := h.compactHeld()
	t.Cleanup(release)
	h.must(StreamClosed{Claim: h.token})
	due, armed := h.dueOf(TimerRegistration)
	if !armed {
		t.Fatal("want a reconnect deadline over the closed connection")
	}
	if err := h.handle(operatorStop(h.token)); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("stop answered %v, want it held for the take's report", err)
	}
	unavailable := brokenConnection()
	h.store.fail("PutDelivery", unavailable)
	gone := RuntimeObservation{Observation: runtime.Observation{
		Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
	}}
	if err := h.handle(gone); !errors.Is(err, unavailable) {
		t.Fatalf("death answered %v, want the take-back write failure", err)
	}
	release()
	if err := <-compacted; !errors.Is(err, ErrCompactProcessGone) {
		t.Fatalf("compaction answered %v, want ErrCompactProcessGone", err)
	}
	h.store.fail("PutDelivery", nil)

	h.advance(due.Sub(h.clock.Now()))

	h.wantStoppedFrom(kept)
	h.wantTakenBackWithItsNote(number)
	if p := h.store.load(h.token).Pending; p == nil || p.Number != number || p.taken() || !p.Interrupted {
		t.Fatalf("stored pending = %+v; want task %d given back interrupted because its turn had ended", p, number)
	}
	if lines := h.logs.lines(reportMissedLine, "the reconnect deadline"); len(lines) != 1 {
		t.Fatalf("logged %q, want one take-back attempt before the held stop", lines)
	}
}

// A report whose finish the store refused still decides the task during a compaction.
func TestALetGoDuringACompactionAfterATakesTurnEndedFinishesItsTask(t *testing.T) {
	for _, tc := range []struct {
		name  string
		end   func(h *takeHarness)
		cause string
		died  bool
	}{
		{name: "a death", end: func(h *takeHarness) { h.observe(runtime.Gone) },
			cause: endDied(runtime.Observation{Kind: runtime.Gone}), died: true},
		{name: "a stale-plugin relaunch", end: func(h *takeHarness) {
			// The harness's register() walk records h.deps's contract, so the relaunched
			// process comes up on the contract this daemon now speaks.
			h.deps.PluginContract, h.m.deps.PluginContract = testTakeContract+1, testTakeContract+1
			h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
		}, cause: endStalePlugin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTakeHarnessOf(t, controllerClaim())
			h.reach(StateIdle)
			h.takesTurnEndsWithItsReportToCome()
			number := h.pending().Number
			h.advance(time.Second)
			h.reportActivity("subagent")
			release, compacted := h.compactHeld()
			letGo, at := h.generation(), h.clock.Now()
			h.store.fail("RetireDelivery", errBoom)
			if err := h.reportTurn(number, nil); err == nil {
				t.Fatal("the report unexpectedly finished the task while the store refused its write")
			}
			h.store.fail("RetireDelivery", nil)

			tc.end(h)

			h.wantState(StateLaunching)
			h.wantEnded(EndedWork{At: at, Cause: tc.cause, Died: tc.died, Generation: letGo,
				Background: true, Kinds: []string{"subagent"}, Reported: true})
			h.wantFinishedTask(number)
			release()
			if err := <-compacted; !errors.Is(err, ErrCompactProcessGone) {
				t.Fatalf("the compaction whose process was let go answered %v, want ErrCompactProcessGone", err)
			}
			h.m.Wait()
			sent := len(h.prompts())
			h.relaunched()
			h.m.Wait()
			h.wantPrompts(sent)
		})
	}
}

func TestAFalseDeathOfATakeRestoresTheEarlierEndAndTaskMarks(t *testing.T) {
	for _, tc := range []struct {
		name  string
		marks bool
	}{
		{"clears the false death's marks", false},
		{"restores the earlier end's marks", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareTakeHarness(t)
			h.manualTakes()
			c := reconnectFixture(StateWorking)
			d := c.Pending
			d.Interrupted, d.OutOfMemory = tc.marks, tc.marks
			earlier := EndedWork{At: epoch, Cause: "the earlier process ended", Generation: c.Generation - 1,
				Turn: true, TaskTurn: true, Told: true, ToldBy: d.ID}
			c.EndedWork = earlier
			h.restore(c)
			store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
			h.m.deps.Store = store

			gone := RuntimeObservation{Observation: runtime.Observation{
				Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(), OutOfMemory: !tc.marks,
			}}
			if err := h.handle(gone); err == nil {
				t.Fatal("want the lifecycle check to refuse the relaunch")
			}
			for _, got := range []Claim{h.claim(), h.store.load(h.token)} {
				e, p := got.EndedWork, got.Pending
				if p == nil || p.ID != d.ID || p.taken() || !p.Interrupted || p.OutOfMemory != !tc.marks {
					t.Fatalf("pending after the death report = %+v; want task %q taken back with that death's marks", p, d.ID)
				}
				if !e.Died || e.TookBack != d.ID || e.TookBackEarlierTask != tc.marks || e.TookBackEarlierOutOfMemory != tc.marks ||
					e.Earlier == nil || e.Earlier.Told || e.Earlier.ToldBy != "" {
					t.Errorf("end after the death report = %+v, earlier = %+v; want the earlier record untold and the take-back of %q with prior marks %t",
						e, e.Earlier, d.ID, tc.marks)
				}
			}

			readRunning(t, h.harness)
			earlier.Told, earlier.ToldBy, earlier.SentAgain = false, "", d.ID
			h.wantEnded(earlier)
			for _, got := range []Claim{h.claim(), h.store.load(h.token)} {
				if p := got.Pending; p == nil || p.Interrupted != tc.marks || p.OutOfMemory != tc.marks {
					t.Errorf("pending after a running report = %+v; want prior interruption and out-of-memory marks %t", p, tc.marks)
				}
			}
		})
	}
}

func TestAFalseDeathOfAnIdleTakeClearsTheInterruptionWhenItsReportIsOwed(t *testing.T) {
	h, number := overATakesEndedTurn(t, queuedClaim())
	h.wantState(StateIdle)
	h.wantReportOwed(true, "before the death,")
	id := h.pending().ID
	h.m.deps.Store = &unansweredCheckLaunchStore{memStore: h.store, failing: true}

	gone := RuntimeObservation{Observation: runtime.Observation{
		Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
	}}
	if err := h.handle(gone); err == nil {
		t.Fatal("want the lifecycle check to refuse the relaunch")
	}
	if p := h.pending(); p.Number != number || p.taken() || !p.Interrupted {
		t.Fatalf("pending after the death = %+v; want task %d taken back and interrupted", p, number)
	}

	readRunning(t, h.harness)

	for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
		if p := c.Pending; p == nil || p.ID != id || p.Number != number || p.Interrupted || c.EndedWork.SentAgain != id {
			t.Errorf("pending after a running read = %+v, sent again = %q; want task %d no longer interrupted and marked sent again under %q",
				p, c.EndedWork.SentAgain, number, id)
		}
	}
}

func TestFinishingATakeClearsTheSentAgainMark(t *testing.T) {
	h := newBareTakeHarness(t)
	h.manualTakes()
	c := reconnectFixture(StateWorking)
	c.EndedWork = EndedWork{At: epoch, Cause: "the earlier process ended", Generation: c.Generation - 1,
		Told: true, SentAgain: c.Pending.ID}
	h.restore(c)
	h.helloOf(true, true)
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.mustReport(nil)
	h.wantFinishedTask(c.Pending.Number)
	for _, got := range []Claim{h.claim(), h.store.load(h.token)} {
		if got.EndedWork.SentAgain != "" {
			t.Errorf("finished task still named by SentAgain: %q", got.EndedWork.SentAgain)
		}
	}
}

func TestTakeAwaitingItsTurnStaysUntilTheDeathRelaunchRuns(t *testing.T) {
	for _, tc := range []struct {
		name              string
		running           bool
		close             bool
		restart           bool
		repeatGone        bool
		kind              runtime.DeathCauseKind
		repeatKind        runtime.DeathCauseKind
		firstOutOfMemory  bool
		repeatOutOfMemory bool
		background        bool
		logTail           bool
	}{
		{name: "running verdict", running: true, firstOutOfMemory: true},
		{name: "wake lets the process go"},
		{name: "close_after_death_verdict", close: true},
		{name: "restart_in_relaunch_window", restart: true},
		{name: "restart_before_next_gone_report", restart: true, repeatGone: true, firstOutOfMemory: true},
		{name: "untyped_then_typed_after_restart", restart: true, repeatGone: true, repeatKind: runtime.DeathMemoryLimit, repeatOutOfMemory: true},
		{name: "untyped_record_then_typed_after_restart", restart: true, repeatGone: true, repeatKind: runtime.DeathMemoryLimit, firstOutOfMemory: true, background: true},
		{name: "restart_replay_quotes_the_log_tail", restart: true, logTail: true},
		{name: "restart_with_recorded_death_cause", restart: true, kind: runtime.DeathMemoryLimit, firstOutOfMemory: true},
		{name: "restart_replays_untyped_oom", restart: true, firstOutOfMemory: true, logTail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := pacedTakeHarness(t, wakeRate)
			queued, confirmed := takenEntryOne(h)
			original := h.pending()
			locator, generation := h.locator(), h.generation()
			death := runtime.Observation{Locator: locator, Kind: runtime.Gone, At: h.clock.Now(),
				Detail: "the worker stopped responding", Cause: runtime.DeathCause{Kind: tc.kind}, OutOfMemory: tc.firstOutOfMemory}
			const fakePrompt = "\nfake prompt"
			if tc.logTail {
				death.Detail = runtimeDetail + fakePrompt
			}
			if tc.background {
				h.reportActivity("subagent")
			}

			h.must(RuntimeObservation{Observation: death})
			waiting := h.wantWaitingWake(WakeLaunch)
			cause, kind := endDied(death), tc.kind
			if tc.logTail {
				stored := h.store.load(h.token).LastDeathCause
				if !strings.Contains(stored, runtimeDetail+fakePrompt) {
					t.Fatalf("stored death cause = %q; want the runtime detail and its newline", stored)
				}
			}
			for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
				p := c.Pending
				if p == nil || p.ID != original.ID || p.ConfirmedAt != confirmed || p.TakenText != original.TakenText ||
					!p.awaitsStart() || c.Handshake.ConfirmedAt != confirmed {
					t.Fatalf("while the relaunch waits, pending = %+v, handshake = %+v; want the original take and its confirmation", p, c.Handshake)
				}
				if c.EndedWork.DeathOutOfMemory != tc.firstOutOfMemory {
					t.Fatalf("while waiting to relaunch, end = %+v; want death's out-of-memory mark %t", c.EndedWork, tc.firstOutOfMemory)
				}
				if tc.repeatKind != "" {
					e := c.EndedWork
					if e.Death != "" || e.TaskTurn || (e.Cause != "") != tc.background || e.Background != tc.background {
						t.Fatalf("before restart the record is %+v; want no typed cause or cut, and a record only for background work (%t)", e, tc.background)
					}
				}
			}
			if !tc.running {
				if tc.close {
					h.reconnectLater()
				}
				if tc.restart {
					h.restart()
					if tc.repeatGone {
						death.OutOfMemory = tc.repeatOutOfMemory
						death.Cause.Kind = tc.repeatKind
						if !tc.background {
							cause, kind = endDied(death), death.Cause.Kind
						}
						h.must(RuntimeObservation{Observation: death})
					} else {
						h.must(RecordedDeath{Claim: h.token, Generation: generation})
					}
				} else {
					h.advance(waiting.At.Sub(h.clock.Now()))
				}
				h.wantState(StateLaunching)
				outOfMemory := tc.firstOutOfMemory || tc.repeatOutOfMemory
				for where, c := range map[string]Claim{"machine": h.claim(), "store": h.store.load(h.token)} {
					if p := c.Pending; p == nil || p.Number != original.Number || p.taken() ||
						p.Interrupted != tc.restart || p.OutOfMemory != outOfMemory {
						t.Fatalf("%s: pending after relaunch = %+v; want task %d back untaken, interrupted=%t, out of memory=%t",
							where, p, original.Number, tc.restart, outOfMemory)
					}
					if e := c.EndedWork; e.DeathOutOfMemory || e.TaskTurn != tc.restart || e.Background != tc.background ||
						tc.restart && (!e.Tells() || !e.Died || e.Generation != generation || e.Cause != cause || e.Death != kind) {
						t.Fatalf("%s: end after relaunch = %+v; want TaskTurn=%t, cause %q and kind %q if cut, background=%t",
							where, e, tc.restart, cause, kind, tc.background)
					}
				}
				h.wantHandshake("after the wake,", EntryHandshake{Entry: 1, Generation: 7, QueuedAt: queued})
				h.relaunched()
				text := h.mustTake()
				if tc.restart {
					wantSays(t, text, saysTaskTurn, cause)
					wantSaysNot(t, text, "recorded no cause", "You were not in a turn then")
					if outOfMemory {
						wantSays(t, text, outOfMemoryGuidance)
						if kind != runtime.DeathMemoryLimit {
							wantSays(t, text, outOfMemoryTask)
						}
					}
					if tc.logTail {
						wantSaysNot(t, text, fakePrompt)
					}
				} else {
					wantSaysNot(t, text, saysTaskTurn, saysTurnCut)
				}
				return
			}

			h.observe(runtime.Alive)
			if c := h.claim(); c.ProcessGone || c.Locator == nil || *c.Locator != locator || h.armed(TimerWake) {
				t.Fatalf("running verdict left gone=%t locator=%+v wake=%t; want the original running process", c.ProcessGone, c.Locator, h.armed(TimerWake))
			}
			for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
				if c.EndedWork.DeathOutOfMemory {
					t.Fatalf("running verdict kept the death's out-of-memory bit: %+v", c.EndedWork)
				}
			}
			h.must(StreamTurnStart{Claim: h.token})
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
			h.reportOf(1, original.Number)
			h.wantFinishedTask(original.Number)
			h.wantPrompts(1)
		})
	}

	t.Run("suspend_after_restart_and_refused_relaunch", func(t *testing.T) {
		h, sent := takenBeforeACompaction(t)
		h.manualTakes()
		accepted := h.pending()
		h.reportActivity()
		release, compacted := h.compactHeld()
		t.Cleanup(release)
		generation := h.generation()
		gone := RuntimeObservation{Observation: runtime.Observation{
			Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(), Detail: "the worker stopped during compaction",
		}}
		store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
		h.deps.Store, h.m.deps.Store = store, store
		reportGone := func() {
			t.Helper()
			if err := h.handle(gone); err == nil || !strings.Contains(err.Error(), "the store did not answer") {
				t.Fatalf("the gone report returned %v, want the lifecycle check to refuse the relaunch", err)
			}
			h.wantState(StateWorking)
			h.wantTakeKept(sent, accepted, "after the refused relaunch,")
		}

		reportGone()
		release()
		if err := <-compacted; !errors.Is(err, ErrCompactProcessGone) {
			t.Fatalf("compaction returned %v, want ErrCompactProcessGone", err)
		}
		h.restart()
		if c := h.claim(); !c.DeathCharged || c.ProcessGone || c.EndedWork.Cause != "" {
			t.Fatalf("after restart: charged=%t, gone=%t, end=%+v; want a charged death without a verdict or record",
				c.DeathCharged, c.ProcessGone, c.EndedWork)
		}
		reportGone()
		h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator, NeverHold: true})

		cause := endDied(gone.Observation)
		for where, c := range map[string]Claim{"machine": h.claim(), "store": h.store.load(h.token)} {
			if c.State != StateSuspended || c.Locator != nil {
				t.Fatalf("%s: state=%s and locator=%+v; want suspension with no process", where, c.State, c.Locator)
			}
			if p := c.Pending; p == nil || p.ID != sent.DeliveryID || p.Number != sent.Number || p.taken() || !p.Interrupted {
				t.Fatalf("%s: pending after suspension = %+v; want task %d back untaken and interrupted", where, p, sent.Number)
			}
			if e := c.EndedWork; !e.Tells() || !e.Died || !e.TaskTurn || e.Generation != generation || e.Cause != cause {
				t.Fatalf("%s: end after suspension = %+v; want a cut task turn due to %q", where, e, cause)
			}
		}

		store.failing = false
		h.must(RequestResume{Claim: h.token, By: SuspendedByOperator})
		h.relaunched()
		text := h.mustTake()
		wantSays(t, text, saysTaskTurn, cause)
		wantSaysNot(t, text, "no cause")
	})

	for _, route := range []string{"displaced", "suspend_deadline_cuts_turn", "death_over_held_suspension"} {
		t.Run(route, func(t *testing.T) {
			h, _ := takenBeforeACompaction(t)
			h.manualTakes()
			number, generation := h.pending().Number, h.generation()
			death := runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
				Detail: "the worker stopped during compaction", Cause: runtime.DeathCause{Kind: runtime.DeathMemoryLimit}, OutOfMemory: true}
			release, compacted := h.compactHeld()
			t.Cleanup(release)
			store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
			h.deps.Store, h.m.deps.Store = store, store
			if err := h.handle(RuntimeObservation{Observation: death}); err == nil {
				t.Fatal("want the lifecycle check to refuse the relaunch")
			}
			release()
			if err := <-compacted; !errors.Is(err, ErrCompactProcessGone) {
				t.Fatalf("compaction returned %v, want ErrCompactProcessGone", err)
			}
			h.restart()
			h.wantState(StateWorking)
			if c := h.claim(); !c.chargedDeath() || !c.Pending.awaitsStart() {
				t.Fatalf("after restart: charged=%t pending=%+v; want the charged death and its awaiting take", c.chargedDeath(), c.Pending)
			}
			store.failing = false
			if route == "displaced" {
				h.observeDisplaced(runtime.Gone)
				h.wantState(StateLaunching)
			} else {
				holdsTakeSuspension(h)
				if route == "suspend_deadline_cuts_turn" {
					// No compaction survived the restart, so the working claim now cuts a turn.
					h.advance(testStop)
				} else {
					repeat := death
					repeat.At, repeat.OutOfMemory = h.clock.Now(), false
					h.must(RuntimeObservation{Observation: repeat})
				}
				h.wantState(StateSuspended)
			}
			h.wantKeptDeathCut(number, generation, death)
		})
	}

	for _, name := range []string{"turn_start_before_restart", "turn_start_after_restart", "blind_turn_end_after_death", "turn_end_after_death_has_no_report_bound"} {
		t.Run(name, func(t *testing.T) {
			h := pacedTakeHarness(t, wakeRate, withWaits)
			takenEntryOne(h)
			number, generation := h.pending().Number, h.generation()
			death := runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
				Detail: "the process stopped", Cause: runtime.DeathCause{Kind: runtime.DeathMemoryLimit}, OutOfMemory: true}
			h.must(RuntimeObservation{Observation: death})
			waiting := h.wantWaitingWake(WakeLaunch)
			if name == "turn_start_after_restart" {
				h.restart()
			}
			if name == "blind_turn_end_after_death" {
				h.mustQuiet(StreamTurnEnd{Claim: h.token})
			} else {
				h.must(StreamTurnStart{Claim: h.token})
				if p := h.pending(); !p.startRecorded() {
					t.Fatalf("turn start after death left pending = %+v; want the take's start recorded", p)
				}
			}
			if name == "turn_end_after_death_has_no_report_bound" {
				h.mustQuiet(StreamTurnEnd{Claim: h.token})
				h.wantUnarmed("while the death relaunch waits,", TimerReport)
			}
			if name == "turn_start_after_restart" {
				h.must(RecordedDeath{Claim: h.token, Generation: generation})
			} else {
				h.advance(waiting.At.Sub(h.clock.Now()))
			}
			h.wantState(StateLaunching)
			h.wantKeptDeathCut(number, generation, death)
		})
	}
}

func (h *takeHarness) wantKeptDeathCut(number, generation uint64, death runtime.Observation) {
	h.t.Helper()
	cause := endDied(death)
	for where, c := range map[string]Claim{"machine": h.claim(), "store": h.store.load(h.token)} {
		if p := c.Pending; p == nil || p.Number != number || p.taken() || !p.Interrupted || !p.OutOfMemory {
			h.t.Fatalf("%s: pending = %+v; want task %d back untaken, interrupted and out of memory", where, p, number)
		}
		if e := c.EndedWork; !e.Tells() || !e.TaskTurn || !e.Died || e.Generation != generation ||
			e.Cause != cause || e.Death != death.Cause.Kind || e.DeathOutOfMemory {
			h.t.Fatalf("%s: end = %+v; want a cut task turn due to %q (%s) and no pending out-of-memory bit",
				where, e, cause, death.Cause.Kind)
		}
	}
	if h.claim().State == StateSuspended {
		h.must(RequestResume{Claim: h.token, By: SuspendedByOperator})
	}
	h.relaunched()
	text := h.mustTake()
	wantSays(h.t, text, saysTaskTurn, cause, outOfMemoryGuidance)
	wantSaysNot(h.t, text, "recorded no cause", "You were not in a turn then")
}

func TestTakeReportBoundCutSurvivesAFalseDeath(t *testing.T) {
	for _, tc := range []struct {
		name               string
		deathBeforeTimeout bool
		earlier            bool
		restart            bool
	}{
		{name: "report bound before death"},
		{name: "restart between verdicts", restart: true},
		{name: "report bound after refused death", deathBeforeTimeout: true},
		{name: "report bound after refused death with earlier end", deathBeforeTimeout: true, earlier: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := boundsHarness(t)
			if tc.earlier {
				h.reportActivity("subagent")
				h.observe(runtime.Gone)
				h.relaunched()
			}
			number := h.takeOf("implement the plan")
			h.must(StreamTurnStart{Claim: h.token})
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
			id, locator, generation := h.pending().ID, h.locator(), h.generation()
			store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
			h.deps.Store, h.m.deps.Store = store, store
			gone := RuntimeObservation{Observation: runtime.Observation{
				Locator: locator, Kind: runtime.Gone, At: h.clock.Now(),
			}}
			if tc.deathBeforeTimeout {
				unavailable := brokenConnection()
				h.store.fail("PutDelivery", unavailable)
				if err := h.handle(gone); !errors.Is(err, unavailable) {
					t.Fatalf("death returned %v, want a refused take-back write", err)
				}
				h.store.fail("PutDelivery", nil)
			}
			h.advance(turnStartBound)
			h.wantTakenBackWithItsNote(number)
			if !tc.deathBeforeTimeout {
				gone.Observation.At = h.clock.Now()
				if err := h.handle(gone); err == nil {
					t.Fatal("want the lifecycle check to refuse the relaunch")
				}
			}
			if e := h.claim().EndedWork; !e.Died || e.TookBack != "" || (e.Earlier != nil) != tc.earlier {
				t.Fatalf("record before the running verdict = %+v; want a death without its own take-back (earlier=%t)", e, tc.earlier)
			}
			if tc.restart {
				h.restart()
			}

			h.observe(runtime.Alive)
			for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
				if p := c.Pending; p == nil || p.ID != id || p.taken() || !p.Interrupted ||
					c.EndedWork.SentAgain != "" || c.EndedWork.Died && c.EndedWork.Generation == generation {
					t.Fatalf("after the running verdict, pending = %+v, end = %+v; want only the report bound's cut", p, c.EndedWork)
				}
			}
			store.failing = false
			h.observe(runtime.Gone)
			if e := h.store.load(h.token).EndedWork; !e.Died || e.Generation != generation || !e.TaskTurn {
				t.Fatalf("real death recorded %+v; want the report bound's cut turn for generation %d", e, generation)
			}
		})
	}
}

func TestTakeSentAgainEndsAtTheRetakenTurnsCut(t *testing.T) {
	h := boundsHarness(t)
	number := h.takeOf("implement the plan")
	h.must(StreamTurnStart{Claim: h.token})
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	id := h.pending().ID
	store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	h.m.deps.Store = store
	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{
		Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
	}}); err == nil {
		t.Fatal("want the lifecycle check to refuse the relaunch")
	}
	for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
		if e := c.EndedWork; e.TookBack != id || e.Earlier != nil {
			t.Errorf("death record = %+v; want its take-back of %q without an earlier record", e, id)
		}
	}
	h.observe(runtime.Alive)
	h.wantUnarmed("after the running verdict", TimerReport)
	for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
		if e := c.EndedWork; !e.Outlived || e.TookBack != "" || e.SentAgain != id {
			t.Errorf("running verdict left %+v; want only SentAgain for %q", e, id)
		}
	}

	wantSays(t, h.mustTake(), sentAgainTask)
	h.must(StreamTurnStart{Claim: h.token})
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.advance(turnStartBound)
	h.wantTakenBackWithItsNote(number)
	for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
		if e := c.EndedWork; e.SentAgain != "" {
			t.Errorf("cut take-back left SentAgain = %q; want no false-death note", e.SentAgain)
		}
	}
	text := h.mustTake()
	wantSays(t, text, saysTaskTurn)
	wantSaysNot(t, text, sentAgainTask)
}

func TestTakeReportBoundCutsRetakeOnceRunningVerdictClearsDeath(t *testing.T) {
	h := boundsHarness(t)
	number := h.takeOf("implement the plan")
	h.must(StreamTurnStart{Claim: h.token})
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	id, locator := h.pending().ID, h.locator()
	store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	h.deps.Store, h.m.deps.Store = store, store
	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{
		Locator: locator, Kind: runtime.Gone, At: h.clock.Now(),
	}}); err == nil {
		t.Fatal("want the lifecycle check to refuse the relaunch")
	}
	if end := h.store.load(h.token).EndedWork; !end.Died || end.TookBack != id {
		t.Fatalf("stored death = %+v, want its take-back of %q", end, id)
	}
	h.restart()
	h.helloOf(true, false)
	h.answerAsk(false)
	h.mustTake()
	if p := h.pending(); p.ID != id || p.Number != number || !p.taken() {
		t.Fatalf("pending = %+v, want task %d taken again under %q", p, number, id)
	}
	h.must(StreamTurnStart{Claim: h.token})
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.wantUnarmed("while the death is charged,", TimerReport)
	h.observe(runtime.Alive)
	h.advance(turnStartBound)
	h.wantTakenBackWithItsNote(number)
	for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
		if p := c.Pending; p == nil || p.ID != id || !p.Interrupted || c.EndedWork.SentAgain != "" || c.EndedWork.Died {
			t.Fatalf("after the running verdict and report bound, pending = %+v, end = %+v; want only the retaken turn's cut", p, c.EndedWork)
		}
	}
	text := h.mustTake()
	wantSays(t, text, saysTaskTurn)
	wantSaysNot(t, text, sentAgainTask)
}

func TestTakeProviderRetryKeepsTheSentAgainNote(t *testing.T) {
	h := newBareTakeHarness(t)
	h.manualTakes()
	c := reconnectFixture(StateWorking)
	c.EndedWork = EndedWork{At: epoch, Cause: "a false death", Generation: c.Generation,
		Outlived: true, Told: true, SentAgain: c.Pending.ID}
	h.restore(c)
	h.helloOf(true, true)
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.mustReport(&ProviderError{Message: "overloaded_error", Status: 529})
	for _, got := range []Claim{h.claim(), h.store.load(h.token)} {
		if p, e := got.Pending, got.EndedWork; p == nil || p.taken() || e.SentAgain != c.Pending.ID {
			t.Errorf("provider retry left pending=%+v end=%+v; want the task back with its sent-again note", p, e)
		}
	}
}

func TestTakeKeepsItsTellingWhenAFalseDeathsWriteFails(t *testing.T) {
	h := boundsHarness(t)
	h.reportActivity("subagent")
	h.observe(runtime.Gone)
	h.relaunched()
	number := h.takeOf("implement the plan")
	id := h.pending().ID
	h.wantEndedTold(true, id, "after the take")
	if !h.pending().TakeTold.Ended {
		t.Fatal("the take carried no earlier end")
	}
	earlier := h.claim().EndedWork
	h.reconnectLater()
	unavailable := brokenConnection()
	h.store.fail("PutDelivery", unavailable)
	gone := RuntimeObservation{Observation: runtime.Observation{
		Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
	}}
	if err := h.handle(gone); !errors.Is(err, unavailable) {
		t.Fatalf("death returned %v; want failure to write the cut take-back", err)
	}
	if end := h.claim().EndedWork; !end.TaskTurn || end.Earlier == nil || !end.Earlier.Told || !h.pending().TakeTold.Ended {
		t.Errorf("refused take-back left end = %+v, earlier = %+v, pending = %+v; want the earlier telling still owned by the take",
			end, end.Earlier, h.pending())
	}
	h.store.fail("PutDelivery", nil)
	h.observe(runtime.Alive)
	h.wantEnded(earlier)
	h.helloOf(true, false)
	h.answerAsk(false)
	h.must(StreamTurnStart{Claim: h.token})
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.reportOf(1, number)
	h.wantFinishedTask(number)
	h.must(RequestDeliver{Claim: h.token, Task: "the next task"})
	wantSaysNot(t, h.mustTake(), saysSubagentStopped)
}
