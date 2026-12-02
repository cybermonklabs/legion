package supervise

import (
	"errors"
	"strconv"
	"testing"
)

// A report of a run reaches the take of the pending task only where the run is the turn the
// daemon gave that take, its generation and sequence that turn's (notTheTakesTurn, turnCount);
// and a report naming the take's number marks the start of its turn as still to come only where
// that start has not been seen (startedUnseen, Machine.reportedAhead).
//
// The first case is the report of the run given the take landing after the take's own run
// started. The take is accepted, and the run R1 that starts next is given it; the worker holds the
// text and runs it as R2 as soon as R1 ends, before it sends R1's report (pi-legion's agent_end
// hook starts the held text, then reports). R1's report, naming no task, lands while R2 runs: R1
// was not the take's turn, and R2, the turn after it, is, so the take's turn stays started, moved
// to R2 (notTheTakesTurn); R2's report, naming the take's number, lands after R2's end frame and
// finishes the task. R2's start was seen, so none is left to come for it, and the next task's
// turn is that task's: its start line names it, and its take's turn is started (startTakesTurn).
// The second case is the first with a suspension held over R2: R2's end leaves the hold waiting
// for R2's report (takePhase), which finishes the task once before the stop. The third is R1's
// report landing only after R2 ended: R2 ran the take whole, so the take's turn is R2's and over,
// and a suspension then waits for R2's report. The fourth case is a run's report sent late, after
// the take's own turn started: the take was accepted after R1 ended, R2 is its turn, and R1's
// report naming no task lands while R2 runs. It is of an earlier turn than the take's and gives
// nothing back. The fifth case is the fourth with R1 run and ended before the agent said ready, an
// end the machine cannot number (turnEndedBeforeReady): its late report gives nothing back either.
//
// The negative controls: a mark set for a report whatever its turn (startedUnseen marking any
// ready or idle claim) names the finished task in the next task's start line and leaves that
// task's take awaiting its turn while the turn runs; a put-back by R1's report while a later run
// runs or has run (notTheTakesTurn before this change) leaves the take awaiting a turn it already
// had, so the suspension at R2's end, or after it, stops the claim before R2's report and gives
// the task back as never run, to run again on resume; a put-back by any report of the claim's
// generation (notTheTakesTurn with no sequence) gives the fourth case's take its turn back while
// that turn runs; and a turn's end before ready ignored with the count still known (the table's
// ignore before this change) gives R1's turn to the take in the fifth case, and R1's report then
// gives the take its turn back while that turn runs.
func TestTurnReportReachesTheTakeOnlyFromTheTurnItWasGiven(t *testing.T) {
	// givenR1RunningR2 is the take accepted, R1 given it and ended, and R2, the take's own run,
	// started; it answers the task's number.
	givenR1RunningR2 := func(t *testing.T) (*takeHarness, uint64) {
		t.Helper()
		h := newTakeHarnessOf(t, queuedClaim(), currentPlugin)
		h.manualTakes()
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: h.token, Task: "the first task"})
		h.mustTake()
		number := h.pending().Number
		h.must(StreamTurnStart{Claim: h.token})
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.must(StreamTurnStart{Claim: h.token})
		return h, number
	}
	t.Run("R1's report while the take's run runs, then its report after its end", func(t *testing.T) {
		h, number := givenR1RunningR2(t)
		if err := h.reportTurn(0, nil); err != nil {
			t.Fatalf("report R1 as no task's: %v", err)
		}
		if p := h.pending(); !p.startRecorded() {
			t.Fatalf("after R1's report the task is %+v, want its take's turn still started, moved to R2", p)
		}
		if lines := h.logs.lines(notTheTakesTurnLine); len(lines) != 0 {
			t.Fatalf("logged %q, want no turn given back while the take's own run runs", lines)
		}
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		if err := h.reportTurn(number, nil); err != nil {
			t.Fatalf("report R2 as task %d's: %v", number, err)
		}
		if p := h.claim().Pending; p != nil {
			t.Fatalf("pending %+v after R2's report, want task %d finished", p, number)
		}

		h.must(RequestDeliver{Claim: h.token, Task: "the second task"})
		h.mustTake()
		next := h.pending().Number
		starts := len(h.records.of(turnStartedLine))
		h.must(StreamTurnStart{Claim: h.token})

		wantAttr(t, h.records.of(turnStartedLine)[starts], "task", strconv.FormatUint(next, 10))
		if p := h.pending(); p.Number != next || !p.startRecorded() {
			t.Fatalf("while the next task's turn runs the claim holds %+v, want task %d's take with its turn started", p, next)
		}
		h.must(StreamTurnEnd{Claim: h.token})
		if p := h.claim().Pending; p != nil {
			t.Fatalf("pending %+v after the next task's turn was reported, want task %d finished", p, next)
		}
	})
	t.Run("R1's report while the take's run runs, a suspension held over that run", func(t *testing.T) {
		h, number := givenR1RunningR2(t)
		if err := h.reportTurn(0, nil); err != nil {
			t.Fatalf("report R1 as no task's: %v", err)
		}
		holdsTakeSuspension(h)
		stops := len(h.calls("Suspend"))
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.wantStillAwaitingItsReport(number, stops)

		if err := h.reportTurn(number, nil); err != nil {
			t.Fatalf("report R2 as task %d's: %v", number, err)
		}

		h.wantState(StateSuspended)
		h.wantCalls("Suspend", stops+1)
		h.wantFinishedOnce(finishedByReport)
		h.wantTakenNoMore(number, resumedTakeByTheOperator)
	})
	t.Run("R1's report after the take's run ended, a suspension before its report", func(t *testing.T) {
		h, number := givenR1RunningR2(t)
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		if err := h.reportTurn(0, nil); err != nil {
			t.Fatalf("report R1 as no task's: %v", err)
		}
		stops := len(h.calls("Suspend"))
		h.wantStillAwaitingItsReport(number, stops)
		if err := h.handle(operatorTakeSuspension(h)); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("the suspension after R1's late report answered %v, want it held for R2's report", err)
		}
		h.wantStillAwaitingItsReport(number, stops)

		if err := h.reportTurn(number, nil); err != nil {
			t.Fatalf("report R2 as task %d's: %v", number, err)
		}

		h.wantState(StateSuspended)
		h.wantCalls("Suspend", stops+1)
		h.wantFinishedOnce(finishedByReport)
		h.wantTakenNoMore(number, resumedTakeByTheOperator)
	})
	t.Run("a run's report sent after the take's turn started", func(t *testing.T) {
		h := newTakeHarnessOf(t, queuedClaim(), currentPlugin)
		h.manualTakes()
		h.reach(StateReady)
		h.must(StreamTurnStart{Claim: h.token})
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.must(RequestDeliver{Claim: h.token, Task: "the first task"})
		h.mustTake()
		h.must(StreamTurnStart{Claim: h.token})

		if err := h.reportTurn(0, nil); err != nil {
			t.Fatalf("report R1 as no task's: %v", err)
		}

		if p := h.pending(); !p.startRecorded() {
			t.Fatalf("after R1's late report the task is %+v, want its take's turn still started", p)
		}
		if lines := h.logs.lines(notTheTakesTurnLine); len(lines) != 0 {
			t.Fatalf("logged %q, want no turn given back by the report of an earlier turn", lines)
		}
		h.must(StreamTurnEnd{Claim: h.token})
		if p := h.claim().Pending; p != nil {
			t.Fatalf("pending %+v after the take's turn was reported, want its task finished", p)
		}
		h.wantFinishedOnce(finishedByReport)
	})
	t.Run("a run that ended before ready, reported after the take's turn started", func(t *testing.T) {
		h := newTakeHarnessOf(t, queuedClaim(), currentPlugin)
		h.manualTakes()
		h.reach(StateRegistered)
		h.must(RequestDeliver{Claim: h.token, Task: "the first task"})
		h.mustQuiet(StreamTurnStart{Claim: h.token})
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.reach(StateReady)
		h.mustTake()
		h.must(StreamTurnStart{Claim: h.token})

		if err := h.reportTurn(0, nil); err != nil {
			t.Fatalf("report R1 as no task's: %v", err)
		}

		if p := h.pending(); !p.startRecorded() {
			t.Fatalf("after the late report of the run before ready the task is %+v, want its take's turn still started", p)
		}
		if lines := h.logs.lines(notTheTakesTurnLine); len(lines) != 0 {
			t.Fatalf("logged %q, want no turn given back by the report of the run before ready", lines)
		}
		h.must(StreamTurnEnd{Claim: h.token})
		if p := h.claim().Pending; p != nil {
			t.Fatalf("pending %+v after the take's turn was reported, want its task finished", p)
		}
		h.wantFinishedOnce(finishedByReport)
	})
}
