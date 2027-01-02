package daemon

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A start row whose task start is no longer asked finishes at its next run and waits no more (INFRA-10393). The
// outbox keeps a start row of a task worker open only while the start it asked of the task roster stands
// (supervise.Machine.TaskStartWait, TestAStartRowsStartOfAReportedTaskWorkerSurvivesADaemonRestart). When the roster's
// pass answers and the worker's machine makes the start, the row's next run finishes it with no other start. When a
// person stops the worker while its start is asked, the row's next run finishes it with no start, and the roster's
// next pass answers the ask and starts nothing.
func TestAStartRowFinishesOnceItsTaskStartIsNoLongerAsked(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		stop bool
	}{
		{name: "the roster's pass answers and the machine makes the start"},
		{name: "a person stops the worker while its start is asked", stop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, asks := newRosterAsksRig(t, false)
			rig.workTheLaunch("completed")
			rig.reportTheLaunch()
			rig.handle(supervise.RequestEnd{Claim: rig.token, Reason: "the daemon ends the idle session"})
			asks.answer(rig, "after the end")
			rig.rosterPass("a roster pass after the end")
			before, asked := rig.starts(), asks.count()
			row := enqueueStartRow(t, rig, "Check the release notes of LEGION-208.")
			runStartRow(t, rig, row)
			if state, wait := startRowState(t, rig, row.ID), rig.machine.TaskStartWait(); state == "" || wait == nil || asks.count() == asked ||
				rig.starts() != before {
				t.Fatalf("the premise: after start row %d ran it is %q, its claim waits %v, its machine asked the roster %d times and made %d starts; "+
					"want the row open and waiting for the start it asked of the roster, and no start yet\n%s",
					row.ID, state, wait, asks.count()-asked, rig.starts()-before, asks.log())
			}
			want := before
			if tc.stop {
				rig.handle(supervise.RequestStop{Claim: rig.token, By: supervise.AskedByOperator})
				if c := rig.claim(); !c.StopHolds() {
					t.Fatalf("the premise: after the person's stop the tester is %s, its stop mark %d and its last start row %d; want its stop holding",
						c.State, c.StoppedStartRow, c.LastStartRow)
				}
			} else {
				rig.rosterPass("the roster pass after the row")
				asks.answer(rig, "after the roster pass")
				if want++; rig.starts() != want {
					t.Fatalf("the premise: after the roster's pass the tester made %d process starts; want the one its machine makes\n%s",
						rig.starts()-before, asks.log())
				}
				rig.boot()
			}

			runStartRow(t, rig, row)

			if state, wait := startRowState(t, rig, row.ID), rig.machine.TaskStartWait(); state != "" || wait != nil || rig.starts() != want {
				t.Fatalf("after %s, the next run of start row %d left it %q, its claim waits %v, and the tester made %d process starts; "+
					"want the row finished, no wait and %d starts: a row whose start is no longer asked waited again\n%s",
					tc.name, row.ID, state, wait, rig.starts()-before, want-before, asks.log())
			}
			rig.rosterPass("a later roster pass")
			asks.answer(rig, "after the later roster pass")
			if rig.starts() != want || rig.machine.TaskStartWait() != nil {
				t.Fatalf("after a later roster pass the tester made %d process starts and its claim waits %v; want %d starts and no wait\n%s",
					rig.starts()-before, rig.machine.TaskStartWait(), want-before, asks.log())
			}
		})
	}
}

// A start row whose start the task roster's pass handed back to the worker's machine finishes once an end of the
// worker's session drops that start while its launch waits (INFRA-10393). The launch waits for its pod's update round,
// and the daemon ends the session during that wait (an end row, say): the end queues the tester and drops the launch's
// retry, so nothing makes the start any more, and it no longer stands (TaskStartWait). The end is newer than the
// start, so the row's next run finishes it with no other start, and the roster's passes start nothing either. The row
// carries its task, or gives the worker none, as a by-command start row does. The test fails while the handed-back
// start stands with nothing left to make it, and the row stays open at each of its runs. The tester of round 4 wrote
// this as a probe, which this test reuses.
func TestAStartRowFinishesAfterAnEndWhileItsHandedBackStartWaits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		byCommand bool
	}{
		{name: "the start row carries its task"},
		{name: "a by-command start row gives the worker no task", byCommand: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var byCommand atomic.Bool
			rig, asks := newRosterAsksRig(t, false, func(deps *supervise.Deps) {
				deps.TaskByCommand = func(supervise.Claim) bool { return byCommand.Load() }
			})
			rig.workTheLaunch("completed")
			rig.reportTheLaunch()
			rig.handle(supervise.RequestEnd{Claim: rig.token, Reason: "the daemon ends the idle session"})
			asks.answer(rig, "after the end")
			rig.rosterPass("a roster pass after the end")
			byCommand.Store(tc.byCommand)
			before, asked := rig.starts(), asks.count()
			row := enqueueStartRow(t, rig, "Check the release notes of LEGION-208.")
			runStartRow(t, rig, row)
			if asks.count() == asked || rig.starts() != before || startRowState(t, rig, row.ID) == "" || rig.machine.TakesTasksByCommand() != tc.byCommand {
				t.Fatalf("the premise: after start row %d ran, the machine asked the roster %d times, %d starts were made, the row is %q and the tester takes its tasks "+
					"by command: %t; want an ask, no start, the row open, by command: %t\n%s", row.ID, asks.count()-asked, rig.starts()-before,
					startRowState(t, rig, row.ID), rig.machine.TakesTasksByCommand(), tc.byCommand, asks.log())
			}
			waits := fmt.Errorf("launch %s: %w", rig.token, runtime.ErrAwaitingPodRound)
			rig.rt.ScriptSpawn(fake.SpawnResult{Err: waits})
			rig.rt.ScriptResume(fake.SpawnResult{Err: waits})
			asks.answerFailing(rig, "the roster pass that answers the row's ask")
			waiting, waited := rig.claim(), rig.starts()-before
			if waited < 1 || waiting.Locator != nil || waiting.State != supervise.StateLaunching || rig.machine.TaskStartWait() == nil {
				t.Fatalf("the premise: after the pass that answered the row's ask the tester made %d launch attempts and is %s over %+v, and TaskStartWait = %v; "+
					"want the handed-back launch made and waiting for its pod's round, launching with no process, and the start standing\n%s",
					waited, waiting.State, waiting.Locator, rig.machine.TaskStartWait(), asks.log())
			}
			endErr := rig.machine.Handle(context.Background(), supervise.RequestEnd{Claim: rig.token, Reason: "the workflow ends the session"})
			testwait.Returns(t, "the tester's machine's decisions in flight to end", rig.machine.Wait)
			ended := rig.claim()
			t.Logf("after the end during the wait (%v): the tester is %s over %+v, pending %+v; TaskStartWait = %v; the row %q",
				endErr, ended.State, ended.Locator, ended.Pending, rig.machine.TaskStartWait(), startRowState(t, rig, row.ID))
			for runs := 0; runs < 3 && startRowState(t, rig, row.ID) != ""; runs++ {
				runStartRow(t, rig, row)
				ran, errs := asks.answerFailing(rig, fmt.Sprintf("after run %d of the start row after the end", runs+1))
				rig.rosterPass(fmt.Sprintf("a roster pass after run %d of the start row after the end", runs+1))
				c := rig.claim()
				t.Logf("after run %d of the start row after the end: the row %q; %d passes with errors %v; starts %d; claim %s over %+v; TaskStartWait = %v",
					runs+1, startRowState(t, rig, row.ID), ran, errs, rig.starts()-before, c.State, c.Locator, rig.machine.TaskStartWait())
			}
			c, left := rig.claim(), startRowState(t, rig, row.ID)
			if left != "" || rig.starts() != before+waited || rig.machine.TaskStartWait() != nil {
				t.Fatalf("after the end during the handed-back start's launch wait, the runs of start row %d and the roster's passes, the row is %q, the tester made %d "+
					"launch attempts in all (%d before the end) and is %s over %+v, and TaskStartWait = %v; want the row finished, no attempt after the end and no "+
					"wait: the end dropped the start, and the handed-back start must not stand with nothing left to make it\n%s",
					row.ID, left, rig.starts()-before, waited, c.State, c.Locator, rig.machine.TaskStartWait(), asks.log())
			}
		})
	}
}

// An end row newer than a start row ends the start that the row's run asked the task roster for, when the end acts
// before the roster's pass answers (INFRA-10393). The start row's run asks the roster to start the reported tester
// (askTaskStart) and waits for its answer (TaskStartWait). Meanwhile a newer end_session or issue_close row of the
// tester's issue runs: the open start row does not hold those rows back, and the end acts, since no start row newer
// than it has run (workflow.StopActs). The tester's session is already ended, so the end changes nothing else of the
// queued claim, but the start must not stand after it: the roster's answer must not start the tester after the newer
// end, and the start row's next run finishes it with no start. The control has no end: the roster's answer starts the
// tester once. The reviewer of round 5 wrote this as a probe, which this test reuses. The test fails while an end of
// the queued tester leaves the start it asked for standing.
func TestAnEndRowNewerThanAStartRowBeforeTheRostersAnswerLeavesNoStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		op   record.SuperviseOp
	}{
		{name: "an end_session row newer than the start row", op: "end_session"},
		{name: "an issue_close row newer than the start row", op: "issue_close"},
		{name: "control: no end, the roster's pass answers"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, asks := newRosterAsksRig(t, false)
			rig.workTheLaunch("completed")
			rig.reportTheLaunch()
			rig.handle(supervise.RequestEnd{Claim: rig.token, Reason: "the daemon ends the idle session"})
			asks.answer(rig, "after the end")
			rig.rosterPass("a roster pass after the end")
			before, asked := rig.starts(), asks.count()
			row := enqueueStartRow(t, rig, "Check the release notes of LEGION-208.")
			runStartRow(t, rig, row)
			if state, wait := startRowState(t, rig, row.ID), rig.machine.TaskStartWait(); state == "" || wait == nil || asks.count() == asked ||
				rig.starts() != before {
				t.Fatalf("the premise: after start row %d ran it is %q, its claim waits %v, its machine asked the roster %d times and made %d starts; "+
					"want the row open and waiting for the start it asked of the roster, and no start yet\n%s",
					row.ID, state, wait, asks.count()-asked, rig.starts()-before, asks.log())
			}
			want := 1
			if tc.op != "" {
				want = 0
				end := enqueueSuperviseRow(t, rig, record.SuperviseRequest{Op: tc.op, Tree: rig.issue.Tree, Role: claim.RoleTester, Claim: rig.token,
					Generation: rig.issue.Generation, Reason: "the workflow ends the session"})
				if end.ID <= row.ID {
					t.Fatalf("the premise: the %s row %d is not newer than start row %d", tc.op, end.ID, row.ID)
				}
				err := runOutboxRow(t, rig, end)
				c := rig.claim()
				if err != nil || startRowState(t, rig, end.ID) != "" || c.State != supervise.StateQueued || c.Locator != nil {
					t.Fatalf("the premise: the %s row %d ran with error %v and is %q, and the tester is %s over %+v; want the row finished and the tester queued "+
						"with no process\n%s", tc.op, end.ID, err, startRowState(t, rig, end.ID), c.State, c.Locator, asks.log())
				}
				t.Logf("after the %s row %d: the tester is %s, pending %+v, last start row %d; TaskStartWait = %v; the start row %q; starts %d",
					tc.op, end.ID, c.State, c.Pending, c.LastStartRow, rig.machine.TaskStartWait(), startRowState(t, rig, row.ID), rig.starts()-before)
			}
			for runs := range 3 {
				rig.rosterPass(fmt.Sprintf("roster pass %d", runs+1))
				ran, errs := asks.answerFailing(rig, fmt.Sprintf("after roster pass %d", runs+1))
				if startRowState(t, rig, row.ID) != "" {
					runStartRow(t, rig, row)
				}
				c := rig.claim()
				t.Logf("after roster pass %d and the start row's run: %d passes with errors %v; the row %q; starts %d; claim %s over %+v; TaskStartWait = %v",
					runs+1, ran, errs, startRowState(t, rig, row.ID), rig.starts()-before, c.State, c.Locator, rig.machine.TaskStartWait())
				if c.Locator != nil && c.ProcessEndedAt().IsZero() && c.State == supervise.StateLaunching {
					rig.boot()
				}
			}
			c, left := rig.claim(), startRowState(t, rig, row.ID)
			if left != "" || rig.starts()-before != want {
				t.Fatalf("after %q, the roster's passes and the start row's runs, the row is %q and the tester made %d process starts (is %s over %+v); "+
					"want the row finished and %d starts: an end newer than the start must leave no start\n%s",
					tc.op, left, rig.starts()-before, c.State, c.Locator, want, asks.log())
			}
		})
	}
}

// A start row that waited for its claim's task start leaves no mark of that wait in the claim's machine once the row
// has ended (INFRA-10393). The machine marks a start row whose run found its start still asked
// (supervise.Machine.TaskStartWaitOf), so that a later run of the row asks for no start again. The mark is of no use
// once the row has ended, and no other row takes its id, so a mark kept after the end stays in memory for the life of
// the machine. The row ends at a later run, also where that run finishes it before it reaches the start: here a person
// stops the worker while its start is asked, and the row's next run meets the claim's stop (store.ClaimStartStop). The
// control is the row whose start the roster's pass makes: its next run finishes it, and the mark goes. The test fails
// while an ended row's mark stays.
func TestAStartRowLeavesNoMarkOfItsWaitOnceItEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		stop bool
	}{
		{name: "a person stops the worker while its start is asked, and the row's next run meets the stop", stop: true},
		{name: "control: the roster's pass answers and the machine makes the start"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, asks := newRosterAsksRig(t, false)
			rig.workTheLaunch("completed")
			rig.reportTheLaunch()
			rig.handle(supervise.RequestEnd{Claim: rig.token, Reason: "the daemon ends the idle session"})
			asks.answer(rig, "after the end")
			rig.rosterPass("a roster pass after the end")
			row := enqueueStartRow(t, rig, "Check the release notes of LEGION-208.")
			runStartRow(t, rig, row)
			if state, wait := startRowState(t, rig, row.ID), rig.machine.TaskStartWait(); state == "" || wait == nil || !rig.machine.WaitedForTaskStart(row.ID) {
				t.Fatalf("the premise: after start row %d ran it is %q, its claim waits %v, and its wait is marked: %t; want the row open, waiting and marked\n%s",
					row.ID, state, wait, rig.machine.WaitedForTaskStart(row.ID), asks.log())
			}
			if tc.stop {
				rig.handle(supervise.RequestStop{Claim: rig.token, By: supervise.AskedByOperator})
				if c := rig.claim(); !c.StopHolds() || c.StoppedStartRow < row.ID {
					t.Fatalf("the premise: after the person's stop the tester's stop holds: %t, with mark %d; want it holding at start row %d or later",
						c.StopHolds(), c.StoppedStartRow, row.ID)
				}
			} else {
				rig.rosterPass("the roster pass after the row")
				asks.answer(rig, "after the roster pass")
				rig.boot()
			}

			runStartRow(t, rig, row)

			if left := startRowState(t, rig, row.ID); left != "" {
				t.Fatalf("the premise: after %s the next run of start row %d left it %q; want it finished\n%s", tc.name, row.ID, left, asks.log())
			}
			if rig.machine.WaitedForTaskStart(row.ID) {
				t.Fatalf("after %s, start row %d has finished, and its claim's machine still marks its wait (WaitedForTaskStart); want the mark gone "+
					"with the row\n%s", tc.name, row.ID, asks.log())
			}
		})
	}
}
