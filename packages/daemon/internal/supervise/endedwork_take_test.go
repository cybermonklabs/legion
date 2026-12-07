package supervise

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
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

// A take after a false death during a compaction is the take of a claim the running verdict gave
// back, and a real death in the take's turn cuts that turn. The compaction is taken over a restored
// push row, which a numbered take row replaces while it runs; the gone verdict drops the compaction
// with the process (compactionLostProcess); the store does not answer the relaunch's lifecycle
// check, so the claim stands working over its process; and the compaction's end comes while the
// compaction is dropped and is kept on it (Machine.fence, compacting.ended). The running verdict
// gives the claim back ready, as the compaction found it (judge, returnDroppedCompaction,
// compactionOver), the worker's take is accepted from that ready claim and leaves it ready, and a
// death in the take's turn records the turn and the task's turn as cut and gives the task back
// interrupted (wantTakeAfterDeath).
//
// The negative control is judge without its call of returnDroppedCompaction: the claim stays
// working over the dropped compaction, the sweep asks whether a turn runs (observe, askTurnOver),
// the agent's answer that none does idles the claim, and the claim is idle after the running
// verdict rather than ready.
func TestTakeIntoAFalseCompactionDeathLetsItsTurnBeCut(t *testing.T) {
	h, finish := compactOverARestoredPushRow(t)
	replaceRestoredPushRow(h)
	dropCompactionAtFalseDeath(h, errUnanswered)
	finish(ErrCompactProcessGone)
	h.wantState(StateWorking)
	h.observe(runtime.Alive)
	h.wantState(StateReady)

	h.mustTake()
	h.wantState(StateReady)
	p := h.pending()
	h.must(StreamTurnStart{Claim: h.token})
	wantTakeAfterDeath(h, taken{DeliveryID: p.ID, Number: p.Number}, true)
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

func takeAfterFalseCompactionDeath(t *testing.T) (*takeHarness, taken) {
	t.Helper()
	return takeAfterFalseCompactionDeathOf(t, nil)
}

// takeAfterFalseCompactionDeathOf is takeAfterFalseCompactionDeath where Oh My Pi's handoff answers
// (unanswered nil) or fails under the frame with unanswered, as a transport failure does.
func takeAfterFalseCompactionDeathOf(t *testing.T, unanswered error) (*takeHarness, taken) {
	t.Helper()
	h, sent := takenBeforeACompaction(t)
	h.manualTakes()
	locator := h.locator()
	if unanswered != nil {
		h.conn.FailCompact(unanswered)
	}
	release, compacted := h.compactHeld()
	t.Cleanup(release)
	h.conn.FailCompact(nil)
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
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	wantSays(t, h.mustTake(), sentAgainTask)

	return h, sent
}

func TestAnAnsweredHandoffOfADroppedCompactionLeavesNoGuardOnTheRetake(t *testing.T) {
	h, _ := takeAfterFalseCompactionDeath(t)

	wantDue := h.clock.Now().Add(time.Minute)
	h.m.mu.Lock()
	protected := h.m.protectedRecovery()
	due := h.m.laterOfHandoff(wantDue)
	h.m.mu.Unlock()
	if protected || !due.Equal(wantDue) {
		t.Fatalf("retake guard: protected=%t, due=%s (want false, %s)", protected, due, wantDue)
	}
	release, compacted := h.compactHeld()
	release()
	if err := <-compacted; err != nil {
		t.Fatalf("second compaction answered %v, want it taken and ended", err)
	}
	if got := len(h.conn.Compactions()); got != 2 {
		t.Fatalf("compactions asked = %d, want the first and the second", got)
	}
}

func TestAnUnansweredHandoffOfADroppedCompactionKeepsTheGuardOnTheRetake(t *testing.T) {
	h, _ := takeAfterFalseCompactionDeathOf(t, errBoom)

	wantDue := h.clock.Now().Add(time.Minute)
	h.m.mu.Lock()
	protected := h.m.protectedRecovery()
	due := h.m.laterOfHandoff(wantDue)
	h.m.mu.Unlock()
	if !protected || !due.After(wantDue) {
		t.Fatalf("retake guard: protected=%t, due=%s (want true and after %s)", protected, due, wantDue)
	}
	if err := h.m.Compact(h.ctx, testCompactInstructions); !errors.Is(err, ErrCompactNotTaken) {
		t.Fatalf("second compaction answered %v, want %v", err, ErrCompactNotTaken)
	}
	if got := len(h.conn.Compactions()); got != 1 {
		t.Fatalf("compactions asked = %d, want only the first", got)
	}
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

// A held suspension's deadline over a take claim whose compaction a false death dropped runs the
// stop as one with no turn, compaction or report of a take left: no compaction is in flight, so
// the deadline stops nothing mid-compaction (suspendTakeAtTimeout). The gone verdict drops the
// compaction with the process (compactionLostProcess), the store does not answer the relaunch's
// lifecycle check, so the claim stands working over its process, and the compaction's end comes
// while the compaction is dropped. The running verdict's write of what it cleared is owed, which
// ends that verdict before its give-back (judge, writeCleared, returnDroppedCompaction), so the
// claim still stands working over the dropped compaction while its task is retired, the next one
// is queued and the operator's suspension is held for that working (holdSuspension).
//
// The negative control is suspendTakeAtTimeout's mid-compaction case read from the dropped
// compaction as well as from the one in flight (m.compacting != nil || m.lostCompaction != nil):
// the deadline logs a stop mid-compaction and logs no line of a stop with no work left.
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
	unavailable := brokenConnection()
	h.store.fail("PutClaim", unavailable)
	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{
		Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now(),
	}}); !errors.Is(err, unavailable) {
		t.Fatalf("running verdict answered %v, want the owed write of what it cleared", err)
	}
	h.store.fail("PutClaim", nil)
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
	if err := h.handle(operatorStopOf(h.token)); !errors.Is(err, ErrSuspendHeld) {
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

func TestDeathWhileATakesReportFinishIsOwedRecordsNoTaskTurn(t *testing.T) {
	h := boundsHarness(t)
	number := h.takeOf("implement the plan")
	h.must(StreamTurnStart{Claim: h.token})
	h.store.fail("RetireDelivery", errBoom)
	if err := h.reportTurn(number, nil); !errors.Is(err, errBoom) {
		t.Fatalf("report answered %v, want the refused retirement", err)
	}
	h.wantState(StateWorking)
	h.store.fail("RetireDelivery", nil)

	h.observe(runtime.Gone)

	h.wantState(StateLaunching)
	if e := h.store.load(h.token).EndedWork; !e.Turn || e.TaskTurn {
		t.Errorf("stored end = %+v; want Turn=true and TaskTurn=false", e)
	}
	h.wantFinishedTask(number)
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
					e.Earlier == nil || !e.Earlier.Told || e.Earlier.ToldBy != d.ID {
					t.Errorf("end after the death report = %+v, earlier = %+v; want the earlier record still told and the take-back of %q with prior marks %t",
						e, e.Earlier, d.ID, tc.marks)
				}
			}

			readRunning(t, h.harness)
			earlier.SentAgain = d.ID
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

func TestUntypedFalseDeathReturnsAnAwaitingTake(t *testing.T) {
	for _, finish := range []string{"running verdict then restart", "relaunch"} {
		t.Run(finish, func(t *testing.T) {
			h := pacedTakeHarness(t, wakeRate)
			queued, _ := takenEntryOne(h)
			gone := goneForTake(h)
			id := h.pending().ID
			h.must(gone)
			wake := h.wantWaitingWake(WakeLaunch)
			h.wantDeathTakeBack(id, false, false)
			if e := h.store.load(h.token).EndedWork; e.Cause != "" || e.TookBack != id {
				t.Fatalf("stored end = %+v; want only the take-back of %q", e, id)
			}
			h.wantHandshake("after the take-back,", EntryHandshake{Entry: 1, Generation: 7, QueuedAt: queued})

			if finish == "running verdict then restart" {
				h.observe(runtime.Alive)
				h.wantUnarmed("after the running verdict,", TimerWake)
				h.restart()
				h.helloOf(true, false)
				h.answerAsk(false)
				h.wantDeathRetake(id, false, false)
				return
			}
			h.advance(wake.At.Sub(h.clock.Now()))
			for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
				if e := c.EndedWork; e.TookBack != "" || e.SentAgain != "" || e.Tells() {
					t.Fatalf("relaunch left end = %+v; want no take-back marker or sentence", e)
				}
			}
			h.relaunched()
			wantSaysNot(t, h.mustTake(), endDied(gone.Observation), sentAgainTask, saysTaskTurn, saysTurnCut)
		})
	}
}

func TestDeathHoldsTakeBeforeBootReplay(t *testing.T) {
	for _, tt := range []struct {
		name     string
		refused  bool
		accepted bool
	}{
		{"awaiting take", false, true},
		{"offered task", false, false},
		{"awaiting take after relaunch refusal", true, true},
		{"offered task after relaunch refusal", true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := pacedTakeHarness(t, wakeRate, withWaits)
			h.manualTakes()
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
			if tt.accepted {
				h.mustTake()
			}
			id, generation := h.pending().ID, h.generation()
			if tt.refused {
				h.refuseDeathRelaunch(goneForTake(h))
			} else {
				h.observe(runtime.Gone)
				h.wantWaitingWake(WakeLaunch)
			}
			h.restart()
			if c := h.claim(); c.ProcessGone || !c.DeathCharged {
				t.Fatalf("after restart: gone=%t, charged=%t; want only the persisted death charge", c.ProcessGone, c.DeathCharged)
			}
			if e := h.claim().EndedWork; (e.TookBack == id) != tt.accepted {
				t.Fatalf("stored end = %+v; want the take-back marker only for an accepted take", e)
			}
			h.helloOf(true, false)
			h.answerAsk(false)
			h.wantRefused(HoldProcessGone)
			h.wantUnarmed("before boot replays the death,", TimerTurnStart)
			h.advance(turnStartBound)
			if charges := h.charges(); len(charges) != 0 {
				t.Fatalf("take waits charged the dead process: %v", charges)
			}
			h.deps.Store = h.store
			h.m.deps.Store = h.store
			h.must(RecordedDeath{Claim: h.token, Generation: generation})
			h.wantState(StateLaunching)
		})
	}
}

func TestDeathTakeBackHoldsWhenItsChargeWriteIsRefused(t *testing.T) {
	h := boundsHarness(t)
	h.takeOf("implement the plan")
	id := h.pending().ID
	h.refuseDeathCharge(goneForTake(h))
	if c := h.store.load(h.token); c.DeathCharged || c.EndedWork.Cause != "" {
		t.Fatalf("stored charge=%t, end=%+v; want only the take-back written", c.DeathCharged, c.EndedWork)
	}
	h.wantDeathTakeBack(id, false, false)
	h.advance(testProbe)
	h.wantRefused(HoldProcessGone)
	h.restart()
	h.helloOf(true, false)
	h.answerAsk(false)
	h.wantRefused(HoldProcessGone)
	h.observe(runtime.Alive)
	h.wantDeathRetake(id, false, false)
}

func TestTypedGoneAfterRefusedDeathChargeKeepsTakeBackForRunningVerdict(t *testing.T) {
	h := boundsHarness(t)
	h.takeOf("implement the plan")
	h.wantState(StateReady)
	id := h.pending().ID
	h.refuseDeathCharge(goneForTake(h))
	if c := h.store.load(h.token); c.DeathCharged || c.EndedWork.Cause != "" {
		t.Fatalf("stored charge=%t, end=%+v; want only the take-back written", c.DeathCharged, c.EndedWork)
	}
	h.wantDeathTakeBack(id, false, false)
	h.advance(testProbe)
	h.wantRefused(HoldProcessGone)
	h.restart()
	h.helloOf(true, false)
	h.answerAsk(false)
	h.wantRefused(HoldProcessGone)

	gone := goneForTake(h)
	gone.Observation.Cause.Kind = runtime.DeathMemoryLimit
	h.refuseDeathRelaunch(gone)
	if e := h.store.load(h.token).EndedWork; !e.Died || e.Death != runtime.DeathMemoryLimit {
		t.Fatalf("second gone report stored %+v; want the typed death", e)
	}
	h.observe(runtime.Alive)

	h.wantDeathRetake(id, false, false)
}

func TestTypedFalseDeathReturnsAnAwaitingTakeUncut(t *testing.T) {
	for _, prior := range []bool{false, true} {
		name := "no prior marks"
		if prior {
			name = "earlier cut"
		}
		t.Run(name, func(t *testing.T) {
			h := newBareTakeHarness(t)
			h.manualTakes()
			c := reconnectFixture(StateReady)
			c.Pending.Interrupted, c.Pending.OutOfMemory = prior, prior
			h.restore(c)
			h.helloOf(true, false)
			h.answerAsk(false)
			h.mustTake()
			gone := goneForTake(h)
			gone.Observation.Cause.Kind = runtime.DeathMemoryLimit
			gone.Observation.OutOfMemory = true
			h.refuseDeathRelaunch(gone)
			h.wantDeathTakeBack(c.Pending.ID, prior, prior)
			if e := h.claim().EndedWork; !e.Died || e.TaskTurn || e.Earlier != nil || e.Death != runtime.DeathMemoryLimit {
				t.Fatalf("typed death recorded %+v; want an uncut death without an earlier record", e)
			}
			h.observe(runtime.Alive)
			h.wantDeathRetake(c.Pending.ID, prior, prior)
		})
	}
}

func TestWaitForReportStopRunsAfterDeath(t *testing.T) {
	for _, refusedWrite := range []bool{false, true} {
		name := "successful take-back"
		if refusedWrite {
			name = "failed take-back"
		}
		t.Run(name, func(t *testing.T) {
			h, number := overATakesEndedTurn(t, queuedClaim())
			gone := goneForTake(h)
			kept := h.locator()
			if refusedWrite {
				unavailable := brokenConnection()
				h.store.fail("PutDelivery", unavailable)
				if err := h.handle(gone); !errors.Is(err, unavailable) {
					t.Fatalf("death returned %v; want its take-back write to fail", err)
				}
				h.store.fail("PutDelivery", nil)
				if c := h.claim(); !c.ProcessGone || c.DeathCharged || !c.Pending.taken() {
					t.Fatalf("after failed take-back: gone=%t, charged=%t, pending=%+v", c.ProcessGone, c.DeathCharged, c.Pending)
				}
			} else {
				h.refuseDeathRelaunch(gone)
			}
			h.wantUnarmed("after the death,", TimerReport)
			h.must(operatorStopOf(h.token))
			h.wantState(StateRetired)
			if released := h.wantCalls("Release", 1)[0].Released; released.Locator == nil || *released.Locator != kept {
				t.Fatalf("stop released %+v; want the dead process %+v", released.Locator, kept)
			}
			if p := h.store.load(h.token).Pending; p == nil || p.Number != number || p.taken() || !p.Interrupted {
				t.Fatalf("stored task after stop = %+v; want task %d back cut", p, number)
			}
		})
	}
}

func TestDeathReturnsOnlyAnAwaitingTakesTelling(t *testing.T) {
	for _, started := range []bool{false, true} {
		name := "awaiting"
		if started {
			name = "started"
		}
		t.Run(name, func(t *testing.T) {
			h := newBareTakeHarness(t)
			h.manualTakes()
			c := reconnectFixture(StateReady)
			id := c.Pending.ID
			c.Abandoned = AbandonedSession{Session: "old-session", Why: "the session was lost", At: epoch}
			c.EndedWork = EndedWork{At: epoch, Cause: "the earlier process ended", Generation: c.Generation - 1, SentAgain: id}
			h.restore(c)
			h.helloOf(true, false)
			h.answerAsk(false)
			h.mustTake()
			if p := h.pending(); !p.TakeTold.Abandoned || !p.TakeTold.Ended {
				t.Fatalf("take told %+v; want both records", p.TakeTold)
			}
			if started {
				h.must(StreamTurnStart{Claim: h.token})
			}
			h.refuseDeathRelaunch(goneForTake(h))
			h.wantDeathTakeBack(id, started, false)
			for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
				e, prior := c.EndedWork, c.EndedWork
				if e.Earlier != nil {
					prior = *e.Earlier
				}
				if c.Abandoned.Told != started || prior.Told != started || (e.SentAgain == id) == started {
					t.Fatalf("abandonment=%+v, earlier end=%+v, sent again=%q; want telling kept only after a start and SentAgain cleared only at cut",
						c.Abandoned, prior, e.SentAgain)
				}
			}
		})
	}
}

func TestReconnectDeadlineDoesNotCutATakeReturnedUnstartedByDeath(t *testing.T) {
	h := boundsHarness(t)
	h.takeOf("implement the plan")
	id := h.pending().ID
	gone := goneForTake(h)
	h.refuseDeathRelaunch(gone)
	h.wantDeathTakeBack(id, false, false)
	h.rt.HoldProbe(func(runtime.Locator) { h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone}) })
	if err := h.handle(StreamClosed{Claim: h.token}); err == nil || !strings.Contains(err.Error(), "the store did not answer") {
		t.Fatalf("close's probe returned %v; want the retried relaunch refused", err)
	}
	h.conns.Remove(h.token)
	due, armed := h.dueOf(TimerRegistration)
	if !armed {
		t.Fatal("closing the stream did not arm its reconnect deadline")
	}
	h.advance(due.Sub(h.clock.Now()))
	h.rt.HoldProbe(nil)
	h.wantDeathTakeBack(id, false, false)
	h.m.deps.Store = h.store
	gone.Observation.At = h.clock.Now()
	h.must(gone)
	h.wantState(StateLaunching)
	if c := h.store.load(h.token); c.Pending.Interrupted || c.EndedWork.TaskTurn || c.EndedWork.TookBack != "" {
		t.Fatalf("after reconnect deadline and relaunch: pending=%+v end=%+v; want no cut or take-back marker", c.Pending, c.EndedWork)
	}
}

func TestSuspensionAfterRefusedPodReplacementKeepsDeathCause(t *testing.T) {
	for _, restart := range []bool{false, true} {
		name := "same machine"
		if restart {
			name = "after restart"
		}
		t.Run(name, func(t *testing.T) {
			h, _ := overATakesEndedTurn(t, queuedClaim())
			gone := goneForTake(h)
			h.refuseDeathRelaunch(gone)
			if restart {
				h.restart()
			}
			displaced := gone
			displaced.Observation.At, displaced.Observation.Displaced = h.clock.Now(), true
			displaced.Observation.Detail = "its pod was replaced to launch another role"
			if err := h.handle(displaced); err == nil {
				t.Fatal("want the lifecycle check to refuse the pod replacement")
			}
			h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator, NeverHold: true})
			h.wantState(StateSuspended)
			for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
				if e := c.EndedWork; e.Cause != endDied(gone.Observation) || !e.TaskTurn || !e.Died || e.TookBack != "" {
					t.Fatalf("suspension recorded %+v; want the death's cut cause, not the pod replacement", e)
				}
			}
		})
	}
}

func TestNonDeathTakeBackDoesNotHoldTheProcessGone(t *testing.T) {
	t.Run("missed report", func(t *testing.T) {
		h, _ := overATakesEndedTurn(t, queuedClaim())
		h.advance(turnStartBound)
		if c := h.store.load(h.token); c.Pending.taken() || !c.Pending.Interrupted || c.EndedWork.TookBack != "" {
			t.Fatalf("after the report bound: pending=%+v, end=%+v; want a cut without a death take-back", c.Pending, c.EndedWork)
		}
		wantSays(t, h.mustTake(), saysTaskTurn)
	})
	t.Run("never reconnected", func(t *testing.T) {
		h := boundsHarness(t)
		h.takeOf("implement the plan")
		// Refuse suspension's write after the reconnect deadline writes the take-back.
		h.store.fail("PutClaim", brokenConnection())
		h.reconnectLater()
		due, armed := h.dueOf(TimerRegistration)
		if !armed {
			t.Fatal("closing the stream did not arm its reconnect deadline")
		}
		h.advance(due.Sub(h.clock.Now()))
		h.store.fail("PutClaim", nil)
		if c := h.store.load(h.token); c.Pending.taken() || !c.Pending.Interrupted || c.EndedWork.TookBack != "" {
			t.Fatalf("after the reconnect deadline: pending=%+v, end=%+v; want a cut without a death take-back", c.Pending, c.EndedWork)
		}
		h.restart()
		h.helloOf(true, false)
		h.answerAsk(false)
		wantSays(t, h.mustTake(), saysTaskTurn)
	})
}

func TestOOMDeathWritesItsCutBeforeRestartReplay(t *testing.T) {
	for _, kind := range []runtime.DeathCauseKind{"", runtime.DeathMemoryLimit} {
		name := "untyped"
		if kind != "" {
			name = string(kind)
		}
		t.Run(name, func(t *testing.T) {
			for _, seen := range []bool{true, false} {
				name := "started"
				if !seen {
					name = "unseen"
				}
				t.Run(name, func(t *testing.T) {
					h := boundsHarness(t)
					h.takeOf("implement the plan")
					if seen {
						h.must(StreamTurnStart{Claim: h.token})
					} else {
						h.reconnectLater()
					}
					id, generation := h.pending().ID, h.generation()
					gone := goneForTake(h)
					gone.Observation.Cause.Kind, gone.Observation.OutOfMemory = kind, true
					h.refuseDeathRelaunch(gone)
					h.wantDeathTakeBack(id, true, true)
					check := func(marker string) {
						t.Helper()
						for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
							p, e := c.Pending, c.EndedWork
							if p == nil || p.ID != id || p.taken() || !p.Interrupted || !p.OutOfMemory ||
								!e.TaskTurn || !e.Died || e.Generation != generation || e.Cause != endDied(gone.Observation) || e.Death != kind || e.TookBack != marker {
								t.Fatalf("pending=%+v, end=%+v; want the OOM cut and its record with TookBack %q", p, e, marker)
							}
						}
					}
					check(id)
					h.deps.Store = h.store
					h.restart()
					check(id)
					h.must(RecordedDeath{Claim: h.token, Generation: generation})
					check("")
					h.relaunched()
					wantSays(t, h.mustTake(), saysTaskTurn, endDied(gone.Observation), outOfMemoryGuidance)
				})
			}
		})
	}
}

func goneForTake(h *takeHarness) RuntimeObservation {
	return RuntimeObservation{Observation: runtime.Observation{
		Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(), Detail: "the worker stopped responding",
	}}
}

func (h *takeHarness) refuseDeathRelaunch(gone RuntimeObservation) {
	h.t.Helper()
	refused := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	h.deps.Store, h.m.deps.Store = refused, refused
	err := h.handle(gone)
	if err == nil || !strings.Contains(err.Error(), "the store did not answer") {
		h.t.Fatalf("death returned %v; want the lifecycle check to refuse the relaunch", err)
	}
}

// refusedDeathChargeStore refuses the second write of a death, not the take-back transaction.
type refusedDeathChargeStore struct {
	*unansweredCheckLaunchStore
	refused error
}

func (s *refusedDeathChargeStore) PutClaim(ctx context.Context, c Claim) error {
	if c.DeathCharged {
		return s.refused
	}
	return s.memStore.PutClaim(ctx, c)
}

func (h *takeHarness) refuseDeathCharge(gone RuntimeObservation) {
	h.t.Helper()
	refused := &RowRefusedError{Rule: RuleJSONEncode, Err: errBoom}
	store := &refusedDeathChargeStore{
		unansweredCheckLaunchStore: &unansweredCheckLaunchStore{memStore: h.store, failing: true},
		refused:                    refused,
	}
	h.deps.Store, h.m.deps.Store = store, store
	if err := h.handle(gone); !errors.Is(err, refused) {
		h.t.Fatalf("death returned %v; want its charge write refused", err)
	}
	h.deps.Store, h.m.deps.Store = h.store, h.store
}

func (h *takeHarness) wantDeathTakeBack(id string, cut, oom bool) {
	h.t.Helper()
	for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
		if p := c.Pending; p == nil || p.ID != id || p.taken() || p.Interrupted != cut || p.OutOfMemory != oom || c.EndedWork.TookBack != id {
			h.t.Fatalf("after death: pending=%+v, end=%+v; want take %q back with Interrupted=%t, OutOfMemory=%t",
				p, c.EndedWork, id, cut, oom)
		}
	}
}

func (h *takeHarness) wantDeathRetake(id string, cut, oom bool) {
	h.t.Helper()
	for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
		p, e := c.Pending, c.EndedWork
		if p == nil || p.ID != id || p.taken() || p.Interrupted != cut || p.OutOfMemory != oom || e.TookBack != "" || e.SentAgain != id || e.Tells() {
			h.t.Fatalf("after running verdict: pending=%+v, end=%+v; want SentAgain=%q, Interrupted=%t, OutOfMemory=%t and no sentence",
				p, e, id, cut, oom)
		}
	}
	wantSays(h.t, h.mustTake(), sentAgainTask)
}

func TestTakeReportBoundCutSurvivesAFalseDeath(t *testing.T) {
	for _, tc := range []struct {
		name    string
		earlier bool
		restart bool
	}{
		{name: "report bound before death"},
		{name: "restart between verdicts", restart: true},
		{name: "after an earlier end", earlier: true},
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
			h.advance(turnStartBound)
			h.wantTakenBackWithItsNote(number)
			gone.Observation.At = h.clock.Now()
			if err := h.handle(gone); err == nil {
				t.Fatal("want the lifecycle check to refuse the relaunch")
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
	h.observe(runtime.Alive)
	wantSays(t, h.mustTake(), sentAgainTask)
	if p := h.pending(); p.ID != id || p.Number != number || !p.taken() {
		t.Fatalf("pending = %+v, want task %d taken again under %q", p, number, id)
	}
	h.must(StreamTurnStart{Claim: h.token})
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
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
