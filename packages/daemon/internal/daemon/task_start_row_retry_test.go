package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A start row retries a failed or exhausted reported task worker once (INFRA-10393). The outbox runs the row as a
// retry of the ended claim (outbox.go), and the row stays open while the start it asked of the task roster stands
// (TaskStartWait). Here the launch of that start fails for good: a failed worker's launch is refused for its system
// prompt, which is too large, so it fails again and no launch failure is charged; each launch of an exhausted worker
// fails until its launch failures run out again. The row must then finish at its next run, and must not retry the
// worker again. Each retry resets the claim's budgets, so a row that retried the worker at each run never finished,
// and held back the close of the issue's bundle. The row carries its task, or gives the worker none, as a by-command
// start row does. The control is a failed claim that is no task worker: it asks the task roster for nothing, so no
// wait keeps its row open, and its row, which runs again because the task it carries is refused to the failed claim,
// retries it at each run, as on main. The test fails while the open row retries the ended worker again, or while the
// row of a claim that is no task worker stops its retries.
func TestAStartRowRetriesAFailedTaskWorkerOnly(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		state     supervise.ClaimState
		byCommand bool
		notTask   bool
	}{
		{name: "a failed worker, the start row carries its task", state: supervise.StateFailed},
		{name: "a failed worker, a by-command start row gives it no task", state: supervise.StateFailed, byCommand: true},
		{name: "an exhausted worker, the start row carries its task", state: supervise.StateExhausted},
		{name: "an exhausted worker, a by-command start row gives it no task", state: supervise.StateExhausted, byCommand: true},
		{name: "control: a failed claim that is no task worker, the start row carries its task", state: supervise.StateFailed, notTask: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, asks := newRosterAsksRig(t, false)
			rig.workTheLaunch("completed")
			rig.reportTheLaunch()
			rig.handle(supervise.RequestEnd{Claim: rig.token, Reason: "the daemon ends the idle session"})
			asks.answer(rig, "after the end")
			token := rig.token
			asks.restored = func(deps *supervise.Deps) {
				if tc.byCommand {
					deps.TaskByCommand = func(c supervise.Claim) bool { return c.Token == token }
				}
				if tc.notTask {
					deps.TaskClaim = func(context.Context, claim.Token) (bool, error) { return false, nil }
				}
			}
			restoreFailedTester(t, rig, asks, tc.state)
			rig.rosterPass("a roster pass over the ended tester")
			if c := rig.claim(); c.State != tc.state || c.Locator != nil || rig.machine.TakesTasksByCommand() != tc.byCommand {
				t.Fatalf("the premise: the restored tester is %s with process %+v and takes its tasks by command: %t; want it %s with no process, by command: %t",
					c.State, c.Locator, rig.machine.TakesTasksByCommand(), tc.state, tc.byCommand)
			}
			fails := fmt.Errorf("sandbox launch %s: %w", rig.token, &runtime.PromptTooLarge{Role: claim.RoleTester, Bytes: 1_100_000, Frame: 1_100_400})
			if tc.state == supervise.StateExhausted {
				fails = fmt.Errorf("sandbox launch %s: the pod did not start", rig.token)
			}
			for range 4 * rig.sup.deps.Limits.LaunchFailures {
				rig.rt.ScriptSpawn(fake.SpawnResult{Err: fails})
				rig.rt.ScriptResume(fake.SpawnResult{Err: fails})
			}
			before, asked := rig.starts(), asks.count()
			row := enqueueStartRow(t, rig, "Check the release notes of LEGION-208.")
			runs, first := 0, 0
			for ; runs < 3 && startRowState(t, rig, row.ID) != ""; runs++ {
				runStartRow(t, rig, row)
				ran, errs := asks.answerFailing(rig, fmt.Sprintf("after run %d of the start row", runs+1))
				if runs == 0 {
					first = rig.starts() - before
				}
				c := rig.claim()
				t.Logf("after run %d of start row %d: the row %q; %d asks of the roster, %d passes with errors %v; starts %d -> %d; claim %s, budgets %+v, failure %q",
					runs+1, row.ID, startRowState(t, rig, row.ID), asks.count()-asked, ran, errs, before, rig.starts(), c.State, c.Budgets, c.Failure)
			}
			c, left := rig.claim(), startRowState(t, rig, row.ID)
			if tc.notTask {
				if runs != 3 || rig.starts()-before != 3 || left == "" || c.State != supervise.StateFailed {
					t.Fatalf("control: after %d runs of start row %d the claim that is no task worker made %d launch attempts, the row is %q, and the claim is %s; "+
						"want 3 runs of the row, each a retry with one refused attempt, the row still open and the claim failed, as on main: it asks the "+
						"task roster for nothing, so no wait kept its row open, and the row must retry it at each run\n%s",
						runs, row.ID, rig.starts()-before, left, c.State, asks.log())
				}
				return
			}
			if first == 0 || rig.starts()-before != first || left != "" || c.State != tc.state {
				t.Fatalf("after %d runs of start row %d the tester made %d launch attempts (%d by the end of the row's first run), the row is %q, and the tester is %s; "+
					"want only the attempts of the row's one retry, the row finished and the tester %s again: the open row retried the ended worker again\n%s",
					runs, row.ID, rig.starts()-before, first, left, c.State, tc.state, asks.log())
			}
		})
	}
}

// A by-command start row of a reported task worker starts the worker exactly once, also when the started process dies
// before the row runs again (INFRA-10393). The row stays open while the start it asked of the task roster stands
// (TaskStartWait); the roster's pass hands the start back, and the worker's machine starts it. The process then dies
// before it is ready, which charges nothing, and the worker, which holds no task of its own, is queued for the roster
// (taskProcessDied). The row's next run must finish the row: its start was made. Each retry of the open row starts
// the worker again and resets its budgets, so a row that retried at each run started a worker whose processes die
// early again and again, and never finished. The control: the started process boots, and the row's next run
// finishes it. The test fails while the open row retries a worker whose start it already made.
func TestAStartRowStartsItsWorkerOnceAlsoWhenTheStartedProcessDies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		dies bool
	}{
		{name: "the started process dies before the row runs again", dies: true},
		{name: "control: the started process boots"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, asks := newRosterAsksRig(t, false)
			rig.workTheLaunch("completed")
			rig.reportTheLaunch()
			rig.handle(supervise.RequestEnd{Claim: rig.token, Reason: "the daemon ends the idle session"})
			asks.answer(rig, "after the end")
			token := rig.token
			asks.restored = func(deps *supervise.Deps) {
				deps.TaskByCommand = func(c supervise.Claim) bool { return c.Token == token }
			}
			restartTester(t, rig, asks)
			rig.rosterPass("a roster pass over the restored tester")
			asks.answer(rig, "after the roster pass over the restored tester")
			if c := rig.claim(); c.State != supervise.StateQueued || c.Session == "" || c.Pending != nil || !rig.machine.TakesTasksByCommand() {
				t.Fatalf("the premise: the restored tester is %s in session %q holding %+v, by command %t; want it queued with its session, no task, by command",
					c.State, c.Session, c.Pending, rig.machine.TakesTasksByCommand())
			}
			before, asked := rig.starts(), asks.count()
			row := enqueueStartRow(t, rig, "Check the release notes of LEGION-208.")
			runStartRow(t, rig, row)
			if startRowState(t, rig, row.ID) == "" || rig.machine.TaskStartWait() == nil || asks.count() == asked || rig.starts() != before {
				t.Fatalf("the premise: after start row %d ran it is %q, its claim waits %v, its machine asked the roster %d times, and it made %d starts; "+
					"want the row open and waiting, an ask and no start yet\n%s",
					row.ID, startRowState(t, rig, row.ID), rig.machine.TaskStartWait(), asks.count()-asked, rig.starts()-before, asks.log())
			}
			rig.rosterPass("the roster pass after the row")
			asks.answer(rig, "after the roster pass")
			held := rig.claim()
			if rig.starts() != before+1 || held.Locator == nil || rig.machine.TaskStartWait() != nil {
				t.Fatalf("the premise: after the roster's answer the tester made %d starts, is %s over %+v, and waits %v; want one start, a process and no wait\n%s",
					rig.starts()-before, held.State, held.Locator, rig.machine.TaskStartWait(), asks.log())
			}
			if tc.dies {
				err := rig.machine.Handle(context.Background(), supervise.RuntimeObservation{Observation: runtime.Observation{
					Locator: *held.Locator, Kind: runtime.Gone, At: time.Now()}})
				testwait.Returns(t, "the tester's machine's decisions in flight to end", rig.machine.Wait)
				if c := rig.claim(); err != nil || c.State != supervise.StateQueued {
					t.Fatalf("the premise: after the death (%v) the tester is %s; want it queued for the roster", err, c.State)
				}
			} else {
				rig.boot()
			}

			runStartRow(t, rig, row)
			asks.answer(rig, "after the row's next run")
			rig.rosterPass("a later roster pass")
			asks.answer(rig, "after a later roster pass")
			if startRowState(t, rig, row.ID) != "" {
				runStartRow(t, rig, row)
				asks.answer(rig, "after the row's third run")
			}

			c, left := rig.claim(), startRowState(t, rig, row.ID)
			t.Logf("at the end: the row %q; %d asks; starts %d -> %d; claim %s generation %d, process %+v (ended %+v), budgets %+v",
				left, asks.count()-asked, before, rig.starts(), c.State, c.Generation, c.Locator, c.ProcessEnded, c.Budgets)
			if rig.starts() != before+1 || left != "" {
				t.Fatalf("start row %d made %d process starts of the tester in all (the process died before the row ran again: %t), and the row is %q; "+
					"want exactly one start and the row finished: the open row retried a worker whose start it had already made\n%s",
					row.ID, rig.starts()-before, tc.dies, left, asks.log())
			}
		})
	}
}
