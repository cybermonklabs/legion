package daemon

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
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

// A start row whose retry of a failed reported task worker started nothing, and asked nothing of the task roster,
// retries the worker again at its next run (INFRA-10393). Here the task gate's read of the task claim fails at the
// row's first run (Deps.TaskClaim): the retry clears the claim's failure, but the claim stays failed, no start is made,
// and none is asked, so the row stays open. A row that took such a retry as its one retry finished at its next run
// without another retry, and the worker never started. The row must retry again once the read works, start the worker
// once and finish. The row carries its task, or gives the worker none, as a by-command start row does. The test fails
// while a retry that started nothing counts as the row's retry. The tester of round 4 found this with a probe, which
// this test reuses.
func TestAStartRowWhoseRetryStartedNothingRetriesAgain(t *testing.T) {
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
			rig, asks := newRosterAsksRig(t, false)
			rig.workTheLaunch("completed")
			rig.reportTheLaunch()
			rig.handle(supervise.RequestEnd{Claim: rig.token, Reason: "the daemon ends the idle session"})
			asks.answer(rig, "after the end")
			var failing atomic.Bool
			token := rig.token
			asks.restored = func(deps *supervise.Deps) {
				read := deps.TaskClaim
				deps.TaskClaim = func(ctx context.Context, asked claim.Token) (bool, error) {
					if failing.Load() {
						return false, errors.New("the store did not answer the read of the task claim")
					}
					return read(ctx, asked)
				}
				if tc.byCommand {
					deps.TaskByCommand = func(c supervise.Claim) bool { return c.Token == token }
				}
			}
			restoreFailedTester(t, rig, asks, supervise.StateFailed)
			rig.rosterPass("a roster pass over the failed tester")
			if c := rig.claim(); c.State != supervise.StateFailed || c.Locator != nil || rig.machine.TakesTasksByCommand() != tc.byCommand {
				t.Fatalf("the premise: the restored tester is %s with process %+v and takes its tasks by command: %t; want it failed with no process, by command: %t",
					c.State, c.Locator, rig.machine.TakesTasksByCommand(), tc.byCommand)
			}
			before, asked := rig.starts(), asks.count()
			row := enqueueStartRow(t, rig, "Check the release notes of LEGION-208.")
			failing.Store(true)
			runStartRow(t, rig, row)
			failing.Store(false)
			first := rig.claim()
			if first.State != supervise.StateFailed || first.Failure != "" || asks.count() != asked || rig.starts() != before || startRowState(t, rig, row.ID) == "" {
				t.Fatalf("the premise: after the row's first run, whose read of the task claim failed, the tester is %s with failure %q, its machine asked the roster %d times, "+
					"%d starts were made, and the row is %q; want the tester revived (its failure cleared) but still failed, no ask, no start and the row open\n%s",
					first.State, first.Failure, asks.count()-asked, rig.starts()-before, startRowState(t, rig, row.ID), asks.log())
			}
			runs := 1
			for ; runs < 4 && startRowState(t, rig, row.ID) != ""; runs++ {
				runStartRow(t, rig, row)
				ran, errs := asks.answerFailing(rig, fmt.Sprintf("after run %d of the start row", runs+1))
				c := rig.claim()
				t.Logf("after run %d of start row %d: the row %q; %d asks of the roster, %d passes with errors %v; starts %d -> %d; claim %s, failure %q",
					runs+1, row.ID, startRowState(t, rig, row.ID), asks.count()-asked, ran, errs, before, rig.starts(), c.State, c.Failure)
			}
			c, left := rig.claim(), startRowState(t, rig, row.ID)
			if rig.starts() != before+1 || left != "" || supervise.IsGone(c.State) {
				t.Fatalf("after %d runs of start row %d the tester made %d launch attempts, the row is %q, and the tester is %s; want exactly one start, "+
					"the row finished and the tester no longer failed: the row took its own retry, which started nothing, as made\n%s",
					runs, row.ID, rig.starts()-before, left, c.State, asks.log())
			}
		})
	}
}

// A by-command start row queues its start words once, also when the start it asked of the task roster fails for good
// (INFRA-10393). A by-command worker holds no typed task, so the row's words tell it its task (queueStartWords); main
// queues them at the row's run, whatever the start did. The row's first run records the words' entry as given to the
// worker (startWords, EntryGiven) and may tell the workflow core that the worker has its task (owedDelivered), but it
// keeps the words back while the start it asked for stands (TaskStartWaitOf). Here the roster's pass hands the start
// back, and the machine's launch is refused for good (the worker's system prompt is too large), so the worker fails.
// The row's next run asks for no start again (WaitedForTaskStart), but it must still queue its words once. The worker
// is a reported worker that is queued, or failed, which the row's retry queues again. The control is the failed
// worker whose start boots: the row queues its words once, after the start. The test fails while the row finishes
// with its words never queued. The tester and the reviewer of round 5 wrote this as probes, which this test reuses.
func TestAByCommandStartRowWhoseStartFailsForGoodQueuesItsWordsOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		failed, boots bool
	}{
		{name: "a queued reported worker"},
		{name: "a failed reported worker", failed: true},
		{name: "control: a failed reported worker whose start boots", failed: true, boots: true},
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
			token := rig.token
			asks.restored = func(deps *supervise.Deps) {
				deps.TaskByCommand = func(c supervise.Claim) bool { return c.Token == token }
			}
			if tc.failed {
				restoreFailedTester(t, rig, asks, supervise.StateFailed)
			}
			rig.rosterPass("a roster pass after the end")
			byCommand.Store(true)
			if c := rig.claim(); !rig.machine.TakesTasksByCommand() || c.Locator != nil || (c.State == supervise.StateFailed) != tc.failed {
				t.Fatalf("the premise: the tester is %s over %+v and takes its tasks by command: %t; want it failed (%t) with no process, by command",
					c.State, c.Locator, rig.machine.TakesTasksByCommand(), tc.failed)
			}
			if !tc.boots {
				fails := fmt.Errorf("sandbox launch %s: %w", rig.token, &runtime.PromptTooLarge{Role: claim.RoleTester, Bytes: 1_100_000, Frame: 1_100_400})
				for range 8 {
					rig.rt.ScriptSpawn(fake.SpawnResult{Err: fails})
					rig.rt.ScriptResume(fake.SpawnResult{Err: fails})
				}
			}
			before, asked := rig.starts(), asks.count()
			const text = "Check the release notes of LEGION-208, by command, once."
			row := enqueueStartRow(t, rig, text)
			runStartRow(t, rig, row)
			if startRowState(t, rig, row.ID) == "" || startWordsOf(t, rig, text) != 0 || rig.machine.TaskStartWait() == nil || asks.count() == asked ||
				rig.starts() != before {
				t.Fatalf("the premise: after its first run the by-command start row %d is %q, %d messages of its start words are queued, its claim waits %v, "+
					"the machine asked the roster %d times and %d starts were made; want the row open, no words yet, the ask standing and no start\n%s",
					row.ID, startRowState(t, rig, row.ID), startWordsOf(t, rig, text), rig.machine.TaskStartWait(), asks.count()-asked, rig.starts()-before, asks.log())
			}
			booted := false
			for runs := 1; runs < 5 && startRowState(t, rig, row.ID) != ""; runs++ {
				ran, errs := asks.answerFailing(rig, fmt.Sprintf("after run %d of the start row", runs))
				c := rig.claim()
				if tc.boots && !booted && c.Locator != nil && c.ProcessEndedAt().IsZero() {
					rig.boot()
					booted = true
				}
				t.Logf("after run %d of start row %d and a roster pass (%d passes, errors %v): %d launch attempts; the tester is %s over %+v, failure %q; "+
					"TaskStartWait %v; words %d", runs, row.ID, ran, errs, rig.starts()-before, c.State, c.Locator, c.Failure, rig.machine.TaskStartWait(),
					startWordsOf(t, rig, text))
				runStartRow(t, rig, row)
			}
			c, left, words := rig.claim(), startRowState(t, rig, row.ID), startWordsOf(t, rig, text)
			t.Logf("at the end: the row %q; %d messages of its start words; %d launch attempts; the tester is %s over %+v, failure %q",
				left, words, rig.starts()-before, c.State, c.Locator, c.Failure)
			if left != "" {
				t.Fatalf("after its runs start row %d is %q; want it finished\n%s", row.ID, left, asks.log())
			}
			if tc.boots && (rig.starts()-before != 1 || c.Locator == nil) {
				t.Fatalf("the premise (control): the tester made %d launch attempts and is %s over %+v; want one start and a process\n%s",
					rig.starts()-before, c.State, c.Locator, asks.log())
			}
			if !tc.boots && (c.State != supervise.StateFailed || rig.starts() == before || c.Locator != nil) {
				t.Fatalf("the premise: the tester is %s over %+v after %d launch attempts; want it failed for good after an attempt refused with no process\n%s",
					c.State, c.Locator, rig.starts()-before, asks.log())
			}
			if words != 1 {
				t.Fatalf("the by-command start row %d finished with %d messages of its start words queued (the tester is %s); want exactly one: the row recorded "+
					"the words' entry as given at its first run and held the words back while its ask stood, so the worker's task is lost\n%s",
					row.ID, words, c.State, asks.log())
			}
		})
	}
}
