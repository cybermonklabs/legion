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
// In the first case, the daemon gives the accepted take to run 1. The worker holds the text and
// starts run 2 with it as soon as run 1 ends, before sending run 1's report (pi-legion's agent_end
// hook starts the held text, then reports). Run 1's report names no task. While run 2 is running,
// that report moves the take's turn to run 2 and leaves it started (notTheTakesTurn). Run 2's
// report names the task number and finishes the task after run 2's end frame. The daemon already
// saw run 2's start, so the next start belongs to the next task and its line names that task
// (startTakesTurn).
// The second case holds a suspension over run 2. Run 2's end leaves the suspension waiting for
// its report (takePhase), which finishes the task once before the stop. In the third case, run 1's
// report arrives after run 2 ended. Run 2 ran the whole take, so the suspension still waits for
// run 2's report. In the fourth case, the take is accepted after run 1 ends, and run 1's report
// arrives while run 2 runs the take. The report names no task and is from before the take's turn,
// so it gives nothing back. In the fifth case, run 1 ends before the agent says ready. The
// machine cannot number that end (turnEndedBeforeReady), and the late report still gives
// nothing back.
//
// The negative controls: a mark set for a report whatever its turn (startedUnseen marking any
// ready or idle claim) names the finished task in the next task's start line and leaves that
// task's take awaiting its turn while the turn runs; a put-back by run 1's report while a later run
// runs or has run (notTheTakesTurn before this change) leaves the take awaiting a turn it already
// had, so the suspension at run 2's end, or after it, stops the claim before run 2's report and gives
// the task back as never run, to run again on resume; a put-back by any report of the claim's
// generation (notTheTakesTurn with no sequence) gives the fourth case's take its turn back while
// that turn runs; and a turn's end before ready ignored with the count still known (the table's
// ignore before this change) gives run 1 to the take in the fifth case, and run 1's report then
// gives the take its turn back while that turn runs.
func TestTurnReportReachesTheTakeOnlyFromTheTurnItWasGiven(t *testing.T) {
	// givenR1RunningR2 gives the take to run 1 and ends it, then starts run 2, the take's own
	// run. It returns the task number.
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
	t.Run("report run 1 while run 2 runs, then report run 2 after its end", func(t *testing.T) {
		h, number := givenR1RunningR2(t)
		if err := h.reportTurn(0, nil); err != nil {
			t.Fatalf("report run 1 with no task: %v", err)
		}
		if p := h.pending(); !p.startRecorded() {
			t.Fatalf("after run 1's report the task is %+v, want its take's turn still started, moved to run 2", p)
		}
		if lines := h.logs.lines(notTheTakesTurnLine); len(lines) != 0 {
			t.Fatalf("logged %q, want no turn given back while the take's own run runs", lines)
		}
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		if err := h.reportTurn(number, nil); err != nil {
			t.Fatalf("report run 2 for task %d: %v", number, err)
		}
		if p := h.claim().Pending; p != nil {
			t.Fatalf("pending %+v after run 2's report, want task %d finished", p, number)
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
	t.Run("report run 1 while run 2 runs with a held suspension", func(t *testing.T) {
		h, number := givenR1RunningR2(t)
		if err := h.reportTurn(0, nil); err != nil {
			t.Fatalf("report run 1 with no task: %v", err)
		}
		holdsTakeSuspension(h)
		stops := len(h.calls("Suspend"))
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.wantStillAwaitingItsReport(number, stops)

		if err := h.reportTurn(number, nil); err != nil {
			t.Fatalf("report run 2 for task %d: %v", number, err)
		}

		h.wantState(StateSuspended)
		h.wantCalls("Suspend", stops+1)
		h.wantFinishedOnce(finishedByReport)
		h.wantTakenNoMore(number, resumedTakeByTheOperator)
	})
	t.Run("report run 1 after run 2 ended, suspend before run 2's report", func(t *testing.T) {
		h, number := givenR1RunningR2(t)
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		if err := h.reportTurn(0, nil); err != nil {
			t.Fatalf("report run 1 with no task: %v", err)
		}
		stops := len(h.calls("Suspend"))
		h.wantStillAwaitingItsReport(number, stops)
		if err := h.handle(operatorTakeSuspension(h)); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("the suspension after run 1's late report answered %v, want it held for run 2's report", err)
		}
		h.wantStillAwaitingItsReport(number, stops)

		if err := h.reportTurn(number, nil); err != nil {
			t.Fatalf("report run 2 for task %d: %v", number, err)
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
			t.Fatalf("report run 1 with no task: %v", err)
		}

		if p := h.pending(); !p.startRecorded() {
			t.Fatalf("after run 1's late report the task is %+v, want its take's turn still started", p)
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
			t.Fatalf("report run 1 with no task: %v", err)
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
