package supervise

// Work held behind the take of a claim whose plugin names its task's number (reportwait.go), under
// two bounds that come while it waits and are no bound of that wait: the reconnect deadline a
// hello arms again for the agent's word on whether it is in a turn (reconnectDeadline), and the
// project's pause, which holds the take while the work waits behind it (secondWaitNow).

import (
	"errors"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"slices"
	"strings"
	"testing"
	"time"
)

// restoreStaleTake is a daemon start over a claim restored ready on a plugin that names its task's
// number (testTakeContract), which this daemon's later contract makes stale, holding a take the
// daemon before accepted and whose turn has not started: the boot's pass has posted the claim its
// relaunch, which waits for the agent's word on whether it is in a turn (askTurn). set changes the
// daemon's deps before the start.
func restoreStaleTake(t *testing.T, set ...func(*Deps)) *takeHarness {
	t.Helper()
	h := newBareTakeHarness(t)
	h.deps.PluginContract, h.deps.PluginRelaunchable = testTakeContract+1, true
	for _, change := range set {
		change(&h.deps)
	}
	h.manualTakes()
	c := reconnectFixture(StateReady)
	c.PluginContract = testTakeContract
	c.Pending.ConfirmedAt, c.Pending.TakenText, c.TaskTaken = epoch, c.Pending.Task, 1
	h.restore(c)
	h.must(StalePlugin{Claim: h.token, Trigger: "boot"})
	h.wantCalls("Resume", 0)
	return h
}

// The reconnect deadline that a hello arms again for an unanswered ask of a restored stale claim
// (askRestoredTurn) bounds the ask; it does not end a suspension held over the take's turn. The
// shim came back, so the turn's end and the take's report reach the machine: the hold waits for
// them, as reready leaves it, and lands at the report's finish, the task finished once. The
// relaunch the deadline makes waits for the turn as well (holdStaleRelaunch). A shim that never
// says hello is the deadline's own case: no turn's end will come from it, so the held suspension
// stops the process there, and the task goes back as a cut turn.
//
// The negative control is the head before this change (1d8f65eb), where the deadline runs the
// held suspension with no look at the take: it stops the process in the take's own turn and takes
// the task back as a cut turn, though that turn runs whole and its report comes, so the task runs
// again on resume.
func TestAReconnectDeadlineLeavesAHeldSuspensionToTheTakesTurnAndReport(t *testing.T) {
	t.Run("a hello, the ask unanswered, and the take's turn running at the deadline", func(t *testing.T) {
		h := restoreStaleTake(t)
		number := h.pending().Number
		h.conn.FailGetState(errBoom)
		h.connect()
		h.must(StreamTurnStart{Claim: h.token})
		h.wantTakesTurnStanding(number, "once the replayed start came")
		if err := h.handle(daemonSuspension(h)); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("the daemon's suspension during the take's turn answered %v, want it held", err)
		}

		h.advance(deadline)

		h.wantState(StateWorking)
		h.wantCalls("Suspend", 0)
		h.wantCalls("Resume", 0)
		h.wantTakesTurnStanding(number, "at the reconnect deadline")
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.wantState(StateIdle)
		h.wantCalls("Suspend", 0)
		h.mustReport(nil)

		h.wantState(StateSuspended)
		h.wantCalls("Suspend", 1)
		h.wantCalls("Resume", 0)
		h.wantFinishedOnce(finishedByReport)
	})
	t.Run("no hello", func(t *testing.T) {
		h := newBareTakeHarness(t)
		h.deps.PluginContract = testTakeContract
		restored := reconnectFixture(StateWorking)
		restored.PluginContract = testTakeContract
		h.restore(restored)
		if err := h.handle(daemonSuspension(h)); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("the daemon's suspension of the restored working claim answered %v, want it held", err)
		}

		h.advance(deadline)

		h.wantState(StateSuspended)
		h.wantCalls("Suspend", 1)
		if p := h.pending(); p.taken() || !p.Interrupted {
			t.Fatalf("the claim holds %+v, want its task taken back with the note of a cut turn", p)
		}
	})
}

// A claim a daemon start restored ready on a stale plugin, holding a take, whose relaunch waits for
// its agent's word on whether it is in a turn (askTurn): the first hello's ask goes unanswered, the
// replay shows the take's turn start, and the connection breaks with that turn's end frame lost, so
// the claim is working on a turn whose end will not come. Every reconnect hello of a claim holding
// a pending task asks once, bounded by the reconnect deadline (connview.go), so the relaunch is
// decided by the next hello's answer or by that deadline, and never left to the stall backstop:
//
//   - the next hello asks again (askView), and an answer of no turn ends the turn the claim
//     is read in (answerView): the relaunch waits for the take's report, which finishes the
//     task once before the relaunch runs;
//   - with no answer and no turn frame on that connection by the reconnect deadline, the process is
//     relaunched, charged nothing, and the task taken back as a cut turn, as at the deadline of
//     every hello no answer followed (reconnectDeadline);
//   - with no hello again by that deadline, the process is retired and relaunched as one whose shim
//     never reconnected, the task taken back as a cut turn.
//
// The negative control is the commit under this change: a hello over the working claim asked
// nothing for the relaunch and disarmed the reconnect deadline (reconnectedMidTurn), and with no
// hello the deadline held the relaunch for the turn's end (refreshPlugin, holdStaleRelaunch), so
// the claim stayed working until the stall backstop.
func TestTakeOfARestoredStaleClaimInATurnWhoseEndWasLostIsDecidedByTheNextAnswerOrTheDeadline(t *testing.T) {
	inATurnWithItsEndLost := func(t *testing.T) (*takeHarness, uint64) {
		t.Helper()
		h := restoreStaleTake(t)
		number := h.pending().Number
		h.conn.FailGetState(errBoom)
		h.connect()
		h.must(StreamTurnStart{Claim: h.token})
		h.wantTakesTurnStanding(number, "once the replayed start came")
		h.reconnectLater()
		return h, number
	}
	t.Run("the next hello's ask answered no turn", func(t *testing.T) {
		h, number := inATurnWithItsEndLost(t)
		h.connect()
		if h.conn.LastAsk() == "" {
			t.Fatal("the hello over the working claim asked its agent nothing")
		}

		h.answerAsk(false)

		h.wantState(StateIdle)
		h.wantCalls("Resume", 0)
		h.wantTakesTurnStanding(number, "after the answer")
		h.mustReport(nil)
		h.wantState(StateLaunching)
		h.wantCalls("Resume", 1)
		h.wantFinishedOnce(finishedByReport)
		h.wantTakenNoMore(number, (*takeHarness).relaunched)
	})
	t.Run("the next hello's ask unanswered by the reconnect deadline", func(t *testing.T) {
		h, number := inATurnWithItsEndLost(t)
		h.conn.FailGetState(errBoom)
		h.connect()

		h.advance(deadline)

		h.wantCalls("Resume", 1)
		h.wantState(StateLaunching)
		h.wantBudgets(Budgets{})
		h.wantCharges()
		if lines := h.logs.lines(viewUnansweredRelaunchLine); len(lines) != 1 {
			t.Fatalf("logged %q, want the relaunch of a hello no answer followed once", lines)
		}
		h.wantTakenBackWithItsNote(number)
		h.wantTakenOnceMore(number, relaunchedAndTaken)
	})
	t.Run("no hello again by the reconnect deadline", func(t *testing.T) {
		h, number := inATurnWithItsEndLost(t)

		h.advance(deadline)

		h.wantCalls("Resume", 1)
		if cause := h.claim().PendingCause; cause != CauseNeverReconnected {
			t.Fatalf("the relaunch is pending cause %q, want %q", cause, CauseNeverReconnected)
		}
		h.wantTakenBackWithItsNote(number)
		h.wantTakenOnceMore(number, relaunchedAndTaken)
	})
}

// A report that gives a take its turn back while the project is paused, the pause's own stop held
// behind the take (reportwait.go), leaves that stop to the take's own turn or to R5's second bound
// armed from the put-back, as for any work held there (decision 8 of dispatch://INFRA-2811): the
// pause holds the take, not the work that waits on it (secondWaitNow). With no turn started by the
// bound, the worker is charged, the take is taken back with no note, since no turn of it ran, and
// the pause's stop lands, owing the role a launch for the task it keeps.
//
// The negative control is the head before this change (1d8f65eb), whose second wait reads the
// pause's hold first and arms nothing (claimHold): a stop with no deadline waits for a turn the
// worker may never start, and the claim stays idle and held while the pause stands.
func TestChargeOnceAtTheSecondBoundForAPutBackWhilePausedThenThePausesStopLands(t *testing.T) {
	h, flag, stops := pauseTakeHarness(t, queuedClaim(), withWaits, currentPlugin)
	h.manualTakes()
	h.reach(StateReady)
	number := h.takeOf("implement the plan")
	h.must(StreamTurnStart{Claim: h.token})
	if p := h.pending(); !p.startRecorded() {
		t.Fatalf("the run that started after the take is %+v, want it given to the take", p)
	}
	flag.set(7)
	if err := h.handle(pauseStop(h.token, 7)); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("the pause's stop during the run given the take answered %v, want it held", err)
	}
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)
	h.reportOf(h.worker.sequence+1, 0)
	if p := h.pending(); p.Number != number || !p.awaitsStart() {
		t.Fatalf("after the report of the run given the take the claim holds %+v, want task %d's take awaiting its turn again", p, number)
	}

	h.advance(turnStartBound - time.Second)
	h.wantState(StateIdle)
	h.wantCharges()
	stops.wantStops(t)

	h.advance(time.Second)

	h.wantCharges(WaitTurnStart)
	h.wantState(StateSuspended)
	h.wantCalls("Suspend", 1)
	stops.wantStops(t, stopCall{stop: PauseStop{Pause: 7, LaunchOwed: true}, landed: true})
	if p := h.pending(); p.Number != number || p.taken() || p.Interrupted {
		t.Fatalf("after the second bound the claim holds %+v, want task %d taken back with no note of a cut turn", p, number)
	}
}

func TestTakeUnderAHeldStopOverAViewNotWholeIsStoppedUnchargedAtTheReconnectDeadline(t *testing.T) {
	for _, tc := range []struct {
		name string
		cut  func(h *takeHarness)
	}{
		{"a daemon restart, the shim's hello never coming", func(h *takeHarness) { h.restart() }},
		{"a close, the shim's hello never coming", func(h *takeHarness) { h.must(StreamClosed{Claim: h.token}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, number := overATakesEndedTurn(t, queuedClaim())
			tc.cut(h)
			due, armed := h.dueOf(TimerRegistration)
			if !armed {
				t.Fatal("no reconnect deadline is armed over the cut view: this case proves nothing")
			}
			kept := h.locator()

			h.wantStopHeld(h.handle(operatorStop(h.token)), number, kept, "the reconnect deadline")
			h.advance(due.Sub(h.clock.Now()) - time.Second)
			h.wantStopStillHeld(number, kept, "a second before the reconnect deadline")

			h.advance(time.Second)

			h.wantStoppedCuttingTheTurn(number, kept)
			if lines := h.logs.lines("supervise: the shim never reconnected"); len(lines) != 0 {
				t.Fatalf("logged %v, want no retirement of a shim that never reconnected", lines)
			}
			if cause := h.claim().PendingCause; cause != "" {
				t.Fatalf("the stopped claim carries the pending cause %q, want none: the operator's stop charges nothing", cause)
			}
			h.wantTakenOnceMore(number, retriedAndTaken)
		})
	}
}

func TestTakeUnderAHeldStaleAddressRelaunchOverAViewNotWholeIsRelaunchedUnchargedAtTheReconnectDeadline(t *testing.T) {
	for _, tc := range []struct {
		name string
		cut  func(h *takeHarness)
	}{
		{"a daemon restart, the shim's hello never coming", func(h *takeHarness) { h.restart() }},
		{"a close, the shim's hello never coming", func(h *takeHarness) { h.must(StreamClosed{Claim: h.token}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, number := overATakesEndedTurn(t, queuedClaim())
			tc.cut(h)
			due, armed := h.dueOf(TimerRegistration)
			if !armed {
				t.Fatal("no reconnect deadline is armed over the cut view: this case proves nothing")
			}
			stale := h.locator()

			h.observe(runtime.StaleAddress)

			h.wantReplacementHeld(number, stale, 1, "at the stale observation")
			h.advance(due.Sub(h.clock.Now()) - time.Second)
			h.wantReplacementHeld(number, stale, 1, "a second before the reconnect deadline")

			h.advance(time.Second)

			h.wantRelaunchedFrom(stale)
			h.wantTakenBackWithItsNote(number)
			if lines := h.logs.lines("supervise: the shim never reconnected"); len(lines) != 0 {
				t.Fatalf("logged %v, want no retirement of a shim that never reconnected", lines)
			}
			if cause := h.claim().EndedWork.Cause; cause != endRepointed {
				t.Fatalf("the let-go recorded the cause %q, want the repoint's %q", cause, endRepointed)
			}
			h.wantTakenOnceMore(number, relaunchedAndTaken)
		})
	}
}

func TestTakeBackOverAnOwedFinishFinishesOnEveryPath(t *testing.T) {
	// refusedUntil holds the store refusing the finish until after the caller ran, for a caller
	// that comes after the end-frame bound would have made the finish: the caller's own finish is
	// refused and takes nothing back, and the bound makes it once the store answers.
	refusedUntil := func(t *testing.T, h *takeHarness, number uint64, caller func(h *takeHarness), retry time.Duration) {
		t.Helper()
		caller(h)
		if p := h.pending(); p.Number != number || !p.taken() {
			t.Fatalf("the caller left %+v while the store refused the finish, want task %d's take kept", p, number)
		}
		h.store.fail("RetireDelivery", nil)
		h.advance(retry)
	}
	for _, tc := range []struct {
		name     string
		refusing bool
		set      []func(*Deps)
		run      func(t *testing.T, h *takeHarness, number uint64)
	}{
		{name: "settle, at the claim's failure", run: func(t *testing.T, h *takeHarness, number uint64) {
			// A run of refused turns fails no claim (dispatch://INFRA-4508): a refusal whose
			// status cannot clear does, at once, from a report of a turn that was not the take's.
			h.must(RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: h.worker.sequence + 1, Refused: true,
				ProviderError: &ProviderError{Status: 400, Message: "invalid_request_error"}})
			h.wantState(StateFailed)
		}},
		{name: "a death", run: func(t *testing.T, h *takeHarness, number uint64) {
			h.observe(runtime.Gone)
		}},
		{name: "a replacement for a stale address, made at once", run: func(t *testing.T, h *takeHarness, number uint64) {
			h.observe(runtime.StaleAddress)
			h.wantState(StateLaunching)
		}},
		{name: "the stale-plugin relaunch", run: func(t *testing.T, h *takeHarness, number uint64) {
			h.m.mu.Lock()
			h.m.claim.PluginContract = h.deps.PluginContract + 1
			h.m.mu.Unlock()
			h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
			h.wantState(StateLaunching)
		}},
		{name: "a replacement carried to the wake's turn", refusing: true, set: []func(*Deps){pacedDeps(wakeRate)}, run: func(t *testing.T, h *takeHarness, number uint64) {
			h.observe(runtime.StaleAddress)
			waiting := h.wantWaitingWake(WakeLaunch)
			refusedUntil(t, h, number, func(h *takeHarness) { h.advance(waiting.At.Sub(h.clock.Now())) }, testRPC)
		}},
		{name: "the stall backstop, in a turn", refusing: true, run: func(t *testing.T, h *takeHarness, number uint64) {
			h.must(StreamTurnStart{Claim: h.token})
			last := h.clock.Now()
			h.advance(backstopBound + time.Minute)
			h.store.fail("RetireDelivery", nil)
			h.must(h.backstop(last))
			h.wantState(StateLaunching)
		}},
		{name: "the report wait's bound, which arms over no owed finish", refusing: true, run: func(t *testing.T, h *takeHarness, number uint64) {
			h.observe(runtime.Alive)
			refusedUntil(t, h, number, func(h *takeHarness) { h.advance(2 * turnStartBound) }, testRPC)
			if lines := h.logs.lines(reportMissedLine); len(lines) != 0 {
				t.Fatalf("logged %q, want the report wait's bound never armed", lines)
			}
		}},
		{name: "the held suspension's deadline, in a turn", refusing: true, run: func(t *testing.T, h *takeHarness, number uint64) {
			h.must(StreamTurnStart{Claim: h.token})
			if err := h.handle(operatorSuspension(h.harness)); !errors.Is(err, ErrSuspendHeld) {
				t.Fatalf("the suspension answered %v, want it held for the turn", err)
			}
			refusedUntil(t, h, number, func(h *takeHarness) { h.advance(testStop) }, testProbe)
			h.wantState(StateSuspended)
		}},
		{name: "a suspension over a process the daemon found gone, in a turn", refusing: true, run: func(t *testing.T, h *takeHarness, number uint64) {
			h.must(StreamTurnStart{Claim: h.token})
			if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}); err == nil {
				t.Fatal("the death was judged whole while the store refused the finish")
			}
			h.store.fail("RetireDelivery", nil)
			if err := h.handle(operatorSuspension(h.harness)); err != nil {
				t.Fatalf("the suspension over the dead process answered %v", err)
			}
			h.wantState(StateSuspended)
		}},
		{name: "the reconnect deadline of a close", refusing: true, run: func(t *testing.T, h *takeHarness, number uint64) {
			h.reconnectLater()
			refusedUntil(t, h, number, func(h *takeHarness) { h.advance(deadline) }, testProbe)
			// The end-frame bound's finish takes the deadline's retry with the task (row 29c).
			h.wantCalls("Resume", 0)
		}},
		{name: "the reconnect deadline of a hello no answer followed", refusing: true, run: func(t *testing.T, h *takeHarness, number uint64) {
			h.reconnectLater()
			h.helloOf(true, false)
			refusedUntil(t, h, number, func(h *takeHarness) { h.advance(deadline) }, testProbe)
			h.wantCalls("Resume", 1)
		}},
		{name: "a retirement", run: func(t *testing.T, h *takeHarness, number uint64) {
			h.must(RequestStop{Claim: h.token, By: SuspendedByOperator})
			h.wantState(StateRetired)
		}},
		{name: "a suspension", run: func(t *testing.T, h *takeHarness, number uint64) {
			h.must(operatorSuspension(h.harness))
			h.wantState(StateSuspended)
		}},
		{name: "the operator's compaction", run: func(t *testing.T, h *takeHarness, number uint64) {
			compactedByTheOperator(t, h)
		}},
		{name: "R5's second wait, which arms over no owed finish", refusing: true, run: func(t *testing.T, h *takeHarness, number uint64) {
			h.observe(runtime.Alive)
			refusedUntil(t, h, number, func(h *takeHarness) { h.advance(2 * turnStartBound) }, testRPC)
			h.wantCharges()
		}},
		{name: "a provider error's report", run: func(t *testing.T, h *takeHarness, number uint64) {
			if err := h.m.Handle(h.ctx, RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 2,
				Task: number, ProviderError: &ProviderError{Status: 400}}); err != nil {
				t.Fatalf("the provider error's report answered %v", err)
			}
			h.m.Wait()
			h.wantState(StateFailed)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, number := owedFinishAwaitingItsTurn(t, tc.refusing, tc.set...)

			tc.run(t, h, number)

			h.wantOwedFinishMade(number)
		})
	}
}

func TestAControllerSessionRunReadsTheTakeModelsFinishAtTheReconnectDeadline(t *testing.T) {
	t.Run("a restored controller whose shim never says hello by its reconnect deadline ends a launch of its session", func(t *testing.T) {
		h := controllerTakeUp(t)
		h.restart()
		h.advance(deadline)

		if cause := h.claim().PendingCause; cause != CauseNeverReconnected {
			t.Fatalf("the relaunch is pending cause %q, want %q: the reconnect deadline did not retire the process", cause, CauseNeverReconnected)
		}
		h.wantEnds(1)
		if endings := h.claim().SessionRun.Endings; len(endings) != 1 || !strings.Contains(endings[0], "shim never reconnected") {
			t.Errorf("the run records the endings %q, want the one end of a shim that never reconnected", endings)
		}
	})
}

func TestTakeWhoseTurnEndedBeforeADelayedReplacementsTurnHoldsThatReplacementForItsReportAfterAnUnansweredHello(t *testing.T) {
	for _, delayed := range []delayedReconnectCase{delayedUnansweredHello} {
		t.Run(delayed.name, func(t *testing.T) {
			h := pacedTakeHarness(t, wakeRate, currentPlugin)
			h.manualTakes()
			h.reach(StateReady)
			number := h.takeOf("implement the plan")
			h.must(StreamTurnStart{Claim: h.token})
			kept := h.locator()
			delayed.raise(h)
			waiting := h.wantWaitingWake(WakeLaunch)
			h.wantStarts(h.token, 1)
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
			h.wantState(StateIdle)

			h.advance(waiting.At.Sub(h.clock.Now()))

			h.wantReplacementHeld(number, kept, 1, "at the wake's turn")

			h.mustReport(nil)

			h.wantFinishedOnce(finishedByReport)
			if relaunch := h.m.View().WakeWaiting; relaunch != nil {
				h.advance(relaunch.At.Sub(h.clock.Now()))
			}
			h.wantState(StateLaunching)
			h.wantStarts(h.token, 2)
			if resume := h.wantCalls("Resume", 1)[0]; resume.Previous == nil || *resume.Previous != kept {
				t.Fatalf("the relaunch replaced %+v, want the process the replacement waited on, %+v", resume.Previous, kept)
			}
			h.relaunched()
			h.wantRunOnce(number)
		})
	}
}

func TestTakeWhoseReportMissesItsBoundUnderAPausedDelayedRelaunchIsTakenBackBeforeTheSuspensionAfterAnUnansweredHello(t *testing.T) {
	for _, delayed := range []delayedReconnectCase{delayedUnansweredHello} {
		t.Run(delayed.name+"'s turn under the pause", func(t *testing.T) {
			h, flag, stops := pauseTakeHarness(t, queuedClaim(), pacedDeps(wakeRate), currentPlugin, withWaits)
			h.manualTakes()
			h.reach(StateReady)
			number := h.takeOf("implement the plan")
			h.must(StreamTurnStart{Claim: h.token})
			delayed.raise(h)
			waiting := h.wantWaitingWake(WakeLaunch)
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
			h.wantState(StateIdle)
			flag.set(7)

			h.advance(waiting.At.Sub(h.clock.Now()))
			stopped := h.clock.Now()
			h.advance(time.Second)

			if p := h.pending(); p.Number != number || !p.taken() || p.Interrupted {
				t.Fatalf("under the pause, a second past the delayed relaunch's turn, before the report of task %d's turn came, the claim is %s holding %+v: want the take standing for its report",
					number, h.state(), p)
			}
			h.wantState(StateIdle)
			if deadline, held := h.heldDeadline(); !held || !deadline.Equal(stopped.Add(turnStartBound)) {
				t.Fatalf("the pause's stop is held %t with deadline %s, want it held to R5's second bound from the stop, %s",
					held, deadline, stopped.Add(turnStartBound))
			}
			if made := stops.stopsOfClaim(h.token); len(made) != 0 {
				t.Fatalf("the stop transaction was asked %+v of the claim before the report's bound, want nothing", made)
			}

			h.advance(stopped.Add(turnStartBound).Sub(h.clock.Now()))

			h.wantTakenBackWithItsNote(number)
			h.wantState(StateSuspended)
			if made, want := stops.stopsOfClaim(h.token), []claimStop{{stop: PauseStop{Pause: 7, LaunchOwed: true}, landed: true}}; !slices.Equal(made, want) {
				t.Fatalf("the stop transaction was asked %+v of the claim at the report's bound, want %+v: the stop of a role whose task was taken back owes it a launch", made, want)
			}
		})
	}
}

func TestTakeWhoseTurnEndedWaitsForItsReportUnderAPausedDelayedRelaunchAfterAnUnansweredHello(t *testing.T) {
	for _, delayed := range []delayedReconnectCase{delayedUnansweredHello} {
		t.Run(delayed.name+"'s turn under the pause", func(t *testing.T) {
			h, flag, _ := pauseTakeHarness(t, queuedClaim(), pacedDeps(wakeRate), currentPlugin)
			h.manualTakes()
			h.reach(StateReady)
			number := h.takeOf("implement the plan")
			h.must(StreamTurnStart{Claim: h.token})
			delayed.raise(h)
			waiting := h.wantWaitingWake(WakeLaunch)
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
			h.wantState(StateIdle)
			flag.set(7)

			h.advance(waiting.At.Sub(h.clock.Now()))
			h.advance(time.Second)

			if p := h.pending(); p.Number != number || !p.taken() || p.Interrupted {
				t.Fatalf("under the pause, a second past the delayed relaunch's turn, before the report of task %d's turn came, the claim is %s holding %+v: want the take standing for its report",
					number, h.state(), p)
			}
			h.mustReport(nil)
			h.wantFinishedOnce(finishedByReport)
		})
	}
}

// Reconnect recovery joins the same pace gate as other process replacements.
type delayedReconnectCase struct {
	name  string
	raise func(*takeHarness)
}

var delayedUnansweredHello = delayedReconnectCase{"a delayed unanswered-hello relaunch", func(h *takeHarness) {
	h.t.Helper()
	h.must(StreamClosed{Claim: h.token})
	h.helloOf(true, true)
	h.advance(h.m.reconnectBound() - time.Nanosecond)
	pacingBusy(h)
	h.advance(time.Nanosecond)
}}

func TestBootRelaunchOfAStaleClaimWaitsForTheTurnOverAnswer(t *testing.T) {
	t.Run("a replayed agent_start before an answer of a turn", func(t *testing.T) {
		h := restoreStaleTake(t)
		h.conn.SetStreaming(true)
		h.connect()
		h.wantCalls("Resume", 0)
		h.must(StreamTurnStart{Claim: h.token})
		h.answer(true)

		h.wantState(StateWorking)
		h.wantCalls("Resume", 0)
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.reportActivity()
		h.mustReport(nil)
		h.wantFinishedOnceAndRelaunchedEmpty()
	})
	t.Run("an answer of a turn whose agent_start the backlog dropped", func(t *testing.T) {
		h := restoreStaleTake(t)
		h.conn.SetStreaming(true)
		h.connect()
		h.answer(true)

		h.wantState(StateWorking)
		if p := h.pending(); !p.startRecorded() || p.TakenText != "the task" {
			t.Fatalf("the task after the answer is %+v, want its take's turn started", p)
		}
		h.wantCalls("Resume", 0)
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.reportActivity()
		h.mustReport(nil)
		h.wantFinishedOnceAndRelaunchedEmpty()
	})
	t.Run("a replayed start and end before an answer of no turn", func(t *testing.T) {
		h := restoreStaleTake(t)
		h.connect()
		h.must(StreamTurnStart{Claim: h.token})
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.reportActivity()
		h.wantCalls("Resume", 0)
		h.answer(false)
		h.mustReport(nil)

		h.wantFinishedOnceAndRelaunchedEmpty()
	})
	t.Run("a connection that broke before its answer: the relaunch waits for the next connection's own answer", func(t *testing.T) {
		h := restoreStaleTake(t)
		// The first connection breaks between the hello's ask and the agent's answer, which
		// stays in the shim's backlog with the take's agent_start behind it.
		h.conn.FailGetState(errBoom)
		h.connect()
		h.must(StreamClosed{Claim: h.token})
		h.conn = fake.NewConn()
		h.conn.SetStreaming(true)
		h.connect()
		if unanswered := h.logs.lines("supervise: the agent could not say whether it is in a turn"); len(unanswered) != 1 {
			t.Fatalf("the asks the agent left unanswered are %q, want the first connection's alone", unanswered)
		}
		if ask := h.conn.LastAsk(); ask != "ask-1" {
			t.Fatalf("the next connection was asked up to %q, want its one ask", ask)
		}
		h.wantCalls("Resume", 0)
		// The replay: the first connection's answer of no turn is no event of the next
		// connection's, so the replayed agent_start is the first thing the machine reads.
		h.must(StreamTurnStart{Claim: h.token})
		h.answer(true)

		h.wantState(StateWorking)
		h.wantCalls("Resume", 0)
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.reportActivity()
		h.mustReport(nil)
		h.wantFinishedOnceAndRelaunchedEmpty()
	})
	t.Run("an unanswered ask", func(t *testing.T) {
		h := restoreStaleTake(t)
		h.conn.FailGetState(errBoom)
		// The hello comes half a deadline after the daemon's start, so a deadline counted from
		// the start would come due half a deadline early.
		h.advance(deadline / 2)
		h.connect()
		h.advance(deadline / 2)
		h.observe(runtime.Alive)
		if asks := h.logs.lines("supervise: the agent could not say whether it is in a turn"); len(asks) != 1 {
			t.Fatalf("the asks the agent left unanswered are %q, want the hello's alone: no sweep asks its connection again", asks)
		}
		h.wantRelaunchedUnchargedAtTheDeadline()
	})
	t.Run("a hello whose connection closed before its ask", func(t *testing.T) {
		h := restoreStaleTake(t)
		// The stream queued the hello and then the close of its connection, which went before
		// the decision that reads the hello could ask on it; the shim cannot reach the daemon
		// again, and the process it runs lives.
		h.advance(deadline / 2)
		h.must(StreamHello{Claim: h.token, Generation: h.generation()})
		h.must(StreamClosed{Claim: h.token})
		h.advance(deadline / 2)
		h.observe(runtime.Alive)
		if asks := h.logs.lines("supervise: the agent could not say whether it is in a turn"); len(asks) != 0 {
			t.Fatalf("the asks made are %q, want none: no connection was there to ask on", asks)
		}
		h.wantRelaunchedUnchargedAtTheDeadline()
	})
	t.Run("no hello", func(t *testing.T) {
		h := restoreStaleTake(t)
		h.advance(deadline - time.Second)
		h.wantCalls("Resume", 0)
		h.advance(time.Second)

		h.wantCalls("Resume", 1)
		if cause := h.claim().PendingCause; cause != CauseNeverReconnected {
			t.Fatalf("the relaunch is pending cause %q, want %q", cause, CauseNeverReconnected)
		}
	})
}
func (h *takeHarness) wantRelaunchedUnchargedAtTheDeadline() {
	h.t.Helper()
	h.advance(deadline - deadline/2 - time.Second)
	h.wantCalls("Resume", 0)
	h.advance(time.Second)

	h.wantCalls("Resume", 1)
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})
	if cause := h.claim().PendingCause; cause != "" {
		h.t.Fatalf("the relaunch is pending cause %q, want none: the lane's relaunch is charged nothing", cause)
	}
}
func (h *takeHarness) wantFinishedOnceAndRelaunchedEmpty() {
	h.t.Helper()
	relaunchedTaking(h)
	if p := h.claim().Pending; p != nil {
		h.t.Fatalf("pending %+v after the relaunch, want the task its turn ran finished", p)
	}
	h.wantFinishedOnce(finishedByReport)
	if back := h.records.of(takenBackLiteral); len(back) != 0 {
		h.t.Fatalf("%q was logged %d times, want the task never taken back", takenBackLiteral, len(back))
	}
	h.wantCalls("Resume", 1)
	h.wantPrompts(0)
}
