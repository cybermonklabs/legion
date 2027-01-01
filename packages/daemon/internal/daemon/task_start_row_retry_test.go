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
	"github.com/sjawhar/legion/daemon/internal/wakepace"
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
// is a reported worker that is queued, or failed, or exhausted; the row's retry queues a failed or exhausted worker
// again, and both take the same branch of the row (round-6 review). The control is the failed worker whose start
// boots: the row queues its words once, after the start. The test fails while the row finishes with its words never
// queued. The tester and the reviewer of round 5 wrote this as probes, which this test reuses.
func TestAByCommandStartRowWhoseStartFailsForGoodQueuesItsWordsOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		down  supervise.ClaimState
		boots bool
	}{
		{name: "a queued reported worker"},
		{name: "a failed reported worker", down: supervise.StateFailed},
		{name: "an exhausted reported worker", down: supervise.StateExhausted},
		{name: "control: a failed reported worker whose start boots", down: supervise.StateFailed, boots: true},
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
			if tc.down != "" {
				restoreFailedTester(t, rig, asks, tc.down)
			}
			rig.rosterPass("a roster pass after the end")
			byCommand.Store(true)
			if c := rig.claim(); !rig.machine.TakesTasksByCommand() || c.Locator != nil || (tc.down != "" && c.State != tc.down) ||
				(tc.down == "" && supervise.IsGone(c.State)) {
				t.Fatalf("the premise: the tester is %s over %+v and takes its tasks by command: %t; want it %q (queued if empty) with no process, by command",
					c.State, c.Locator, rig.machine.TakesTasksByCommand(), tc.down)
			}
			end := supervise.StateFailed
			if !tc.boots {
				fails := fmt.Errorf("sandbox launch %s: %w", rig.token, &runtime.PromptTooLarge{Role: claim.RoleTester, Bytes: 1_100_000, Frame: 1_100_400})
				if tc.down == supervise.StateExhausted {
					// Each refused launch is charged, so the retry spends the launch failure budget and the worker is
					// exhausted again: the row's next run sees an exhausted worker.
					fails = fmt.Errorf("sandbox launch %s: the pod did not start", rig.token)
					end = supervise.StateExhausted
				}
				for range max(8, 4*rig.sup.deps.Limits.LaunchFailures) {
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
			if !tc.boots && (c.State != end || rig.starts() == before || c.Locator != nil) {
				t.Fatalf("the premise: the tester is %s over %+v after %d launch attempts; want it %s for good after attempts refused with no process\n%s",
					c.State, c.Locator, rig.starts()-before, end, asks.log())
			}
			if words != 1 {
				t.Fatalf("the by-command start row %d finished with %d messages of its start words queued (the tester is %s); want exactly one: the row recorded "+
					"the words' entry as given at its first run and held the words back while its ask stood, so the worker's task is lost\n%s",
					row.ID, words, c.State, asks.log())
			}
		})
	}
}

// A by-command start row's start whose agent never registers is tried again within the worker's launch failure
// budget, and the worker is exhausted when the budget runs out, as the worker of a start row that carries its task
// (INFRA-10393). The row asks the task roster for the start, the roster's pass hands it back (it starts nothing for a
// reported worker), and the worker's machine starts the process (AnswerTaskStart). The agent never registers, so the
// registration deadline retires the process and charges a launch failure. A by-command worker holds no task of its
// own, so its relaunch went back through the task gate (launchGated), which asks the roster for nothing for a
// relaunch nobody asked for: the worker stayed launching with no process and nothing armed, and its start was lost.
// The control is a start row that carries its task: its worker holds the task, and its machine relaunches it. The
// test fails while the by-command worker is not tried again. The tester of round 6 found this with a probe, which
// this test reuses.
func TestAByCommandStartWhoseAgentNeverRegistersIsTriedAgainUntilItsLaunchFailuresRunOut(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		byCommand bool
	}{
		{name: "a by-command start row gives the worker no task", byCommand: true},
		{name: "control: the start row carries its task"},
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
			asks.answer(rig, "the roster pass that answers the row's ask")
			if c := rig.claim(); tc.byCommand && asks.count() == asked || rig.starts() != before+1 || c.Locator == nil ||
				rig.machine.TakesTasksByCommand() != tc.byCommand {
				t.Fatalf("the premise: after start row %d and the roster passes that answered its %d asks the tester made %d launch attempts, is %s over "+
					"%+v, and takes its tasks by command: %t; want one start and a process, by command: %t, and for a by-command row an ask of the "+
					"roster, which hands the start back\n%s",
					row.ID, asks.count()-asked, rig.starts()-before, c.State, c.Locator, rig.machine.TakesTasksByCommand(), tc.byCommand, asks.log())
			}
			limit := rig.sup.deps.Limits.LaunchFailures
			for step := 1; step <= 3*limit; step++ {
				fired := passTimersDueWithin(t, rig, time.Hour)
				ran, errs := asks.answerFailing(rig, fmt.Sprintf("step %d", step))
				if startRowState(t, rig, row.ID) != "" {
					runStartRow(t, rig, row)
				}
				c := rig.claim()
				t.Logf("step %d: %d timers fired, %d roster passes (errors %v); %d launch attempts; the tester is %s over %+v, launch failures %d; the row %q",
					step, fired, ran, errs, rig.starts()-before, c.State, c.Locator, c.Budgets.LaunchFailures, startRowState(t, rig, row.ID))
			}
			c := rig.claim()
			if rig.starts()-before != limit || c.State != supervise.StateExhausted || c.Budgets.LaunchFailures != limit {
				t.Fatalf("after its agent never registered, the tester made %d launch attempts and is %s over %+v with %d launch failures charged; want "+
					"%d attempts and the tester exhausted with its %d launch failures spent: the start of the start row was tried again within its "+
					"budget (by command: %t)\n%s", rig.starts()-before, c.State, c.Locator, c.Budgets.LaunchFailures, limit, limit, tc.byCommand, asks.log())
			}
		})
	}
}

// A by-command start row of a reported tester whose process died starts the tester exactly once through the outbox,
// also when the wake pacing holds the launch (INFRA-10393). The death queues the tester over its ended process
// (taskProcessDied). The row asks the task roster for the start, the roster's pass hands it back, and the machine's
// launch waits for the pacing's next turn (one launch a minute here): the tester's own launch spent the last one. The
// row must stay open while the launch waits, and finish once the tester started. The control is a tester whose
// session the daemon ended, so it has no process: its waiting launch is written launching, and its turn runs it. The
// test fails while the launch held for a tester queued over its ended process never runs: the turn of a queued claim
// runs only a task process start that the roster's pass makes, so the row stays open for ever. The tester of round 6
// found this with a probe, which this test reuses.
func TestADeadTestersStartRowWhoseLaunchThePacingHoldsStartsOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		dead bool
	}{
		{name: "the tester's process died", dead: true},
		{name: "control: the daemon ended the tester's session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var byCommand atomic.Bool
			rig, asks := newRosterAsksRig(t, false, func(deps *supervise.Deps) {
				deps.TaskByCommand = func(supervise.Claim) bool { return byCommand.Load() }
				limiter := wakepace.New(1, 1, func(time.Duration) time.Duration { return 0 })
				deps.WakePace = supervise.WakePace{Rate: 1, Burst: 1}
				deps.WakePace.Pacer, deps.WakePace.Interval = supervise.NewPacer(limiter, deps.Clock), limiter.Interval()
			})
			rig.workTheLaunch("completed")
			rig.reportTheLaunch()
			running := rig.claim()
			if running.Locator == nil || running.Pending != nil {
				t.Fatalf("the premise: the reported tester is %s over %+v holding %+v; want its process running and no task",
					running.State, running.Locator, running.Pending)
			}
			if tc.dead {
				if err := rig.machine.Handle(context.Background(), supervise.RuntimeObservation{Observation: runtime.Observation{
					Locator: *running.Locator, Kind: runtime.Gone, At: rig.sup.deps.Clock.Now()}}); err != nil {
					t.Logf("the death: %v", err)
				}
				testwait.Returns(t, "the tester's machine's decisions in flight to end", rig.machine.Wait)
			} else {
				rig.handle(supervise.RequestEnd{Claim: rig.token, Reason: "the daemon ends the idle session"})
				asks.answer(rig, "after the end")
			}
			down := rig.claim()
			ended := down.Locator != nil && !down.ProcessEndedAt().IsZero()
			if down.State != supervise.StateQueued || down.Pending != nil || ended != tc.dead || !tc.dead && down.Locator != nil {
				t.Fatalf("the premise: the tester is %s over %+v, its process ended at %s, holding %+v; want it queued, holding no task, over its "+
					"ended process (%t)\n%s", down.State, down.Locator, down.ProcessEndedAt(), down.Pending, tc.dead, asks.log())
			}
			byCommand.Store(true)
			before := rig.starts()
			row := enqueueStartRow(t, rig, "Check the release notes of LEGION-208.")
			runStartRow(t, rig, row)
			if _, errs := asks.answerFailing(rig, "the roster pass that answers the row's ask"); len(errs) > 0 {
				t.Logf("the answers: %v", errs)
			}
			if rig.starts() != before || rig.machine.View().WakeWaiting == nil {
				t.Fatalf("the premise: after the pass that answered the row's ask the tester made %d launch attempts, and its wake is %+v; "+
					"want none yet, the pacing holding its launch\n%s", rig.starts()-before, rig.machine.View().WakeWaiting, asks.log())
			}
			runStartRow(t, rig, row)
			if startRowState(t, rig, row.ID) == "" {
				t.Fatalf("the premise: start row %d finished while the pacing held the launch of its start; want it open\n%s", row.ID, asks.log())
			}
			booted := false
			for step := 1; step <= 8; step++ {
				fired := passTimersDueWithin(t, rig, 2*time.Minute)
				if _, errs := asks.answerFailing(rig, fmt.Sprintf("step %d", step)); len(errs) > 0 {
					t.Logf("step %d: the answers: %v", step, errs)
				}
				if c := rig.claim(); !booted && c.Locator != nil && c.ProcessEndedAt().IsZero() {
					rig.boot()
					booted = true
				}
				if startRowState(t, rig, row.ID) != "" {
					runStartRow(t, rig, row)
				}
				c := rig.claim()
				t.Logf("step %d: %d timers fired; %d launch attempts; the tester is %s over %+v, its wake %+v; the row %q",
					step, fired, rig.starts()-before, c.State, c.Locator, rig.machine.View().WakeWaiting, startRowState(t, rig, row.ID))
			}
			c, left := rig.claim(), startRowState(t, rig, row.ID)
			if rig.starts()-before != 1 || c.Locator == nil || !c.ProcessEndedAt().IsZero() || left != "" {
				t.Fatalf("the start row of the tester (its process died: %t), whose launch the pacing held, made %d launch attempts, the tester is "+
					"%s over %+v, and the row is %q, TaskStartWait %v; want exactly one launch, a running process and the row finished\n%s",
					tc.dead, rig.starts()-before, c.State, c.Locator, left, rig.machine.TaskStartWait(), asks.log())
			}
		})
	}
}

// A start row of a reported tester whose process died starts the tester exactly once, also when the daemon restarts
// while the wake pacing holds the launch of its start (round-6 review I), and the launch that the restart dropped
// charges nothing (round-7 tester, F-A and F-B). The process dies for a missing checkout, so the death is a failed
// launch (taskProcessDied, finishTaskLaunchFailure): it queues the tester over its ended process with no death
// charged. A by-command row asks the task roster for the start, the roster's pass hands it back, and the machine
// writes the tester launching while the pacing holds the launch (waitOnMachine). A row that carries its task gives the
// tester that task, so the tester holds a task of its own, and the machine makes its start. The wake and the
// handed-back start live in the machine's memory, so the restart drops them: the restored tester is launching over its
// ended process, and nothing makes its launch. Boot relaunch takes it neither as an unfinished launch (the claim
// records a process) nor as a recorded death (no death is charged). The restored machine's boot timer looks at the
// ended process. The row must stay open until a look gets an answer, or until the launch's registration deadline, and
// its next run must ask for the start again. The row runs before that timer here. The launch that the restart dropped
// made no process, and the end of the process it launched over was counted when it was recorded, so no look at that
// process and no registration deadline of that launch may count the end again: the tester's launch failures, deaths
// and failed launch times stay as the row's retry left them, and no death is charged (round-7 review L-A).
// In some cases the first look after the restart gets no answer. In the rig's timeouts the registration deadline comes
// one boot timeout after that look, so an uncertain first look leaves the tester launching over its ended process at
// the launch's registration deadline (round-7 tester, F-B). Other cases run at production timing: the boot timeout is
// a minute, the registration deadline comes three boot timeouts after the restart (the daemon's default
// worker_boot_registration_deadline_intervals), and each step passes only the earliest timer, with the row's run
// before it, as the outbox runs a waiting row at most 64 seconds apart. There a second look, or the deadline, comes
// after the row's next run: the row must still wait at that run, or the second look queues the tester with no start
// asked, and the start is lost (round-7 review L-C, tester F-C). The controls are the same rows with no restart, and a
// restart whose first look finds the process gone. The test fails while the row's run after the restart finishes the
// row before a look gets an answer or the deadline comes, or while a look or the deadline after the restart counts the
// recorded end again (which then holds the start for the hour its failed launches fill).
func TestADeadTestersStartRowWhosePacedLaunchADaemonRestartDropsStartsOnce(t *testing.T) {
	t.Parallel()
	uncertain := fake.ProbeResult{Kind: runtime.Uncertain, Detail: "the pod does not answer"}
	noAnswer := fake.ProbeResult{Err: fmt.Errorf("the runtime is not reachable")}
	gone := fake.ProbeResult{Kind: runtime.Gone}
	for _, tc := range []struct {
		name       string
		byCommand  bool
		restart    bool
		looks      []fake.ProbeResult
		production bool
	}{
		{name: "the daemon restarts while the pacing holds the launch", byCommand: true, restart: true},
		{name: "the row carries its task, and the daemon restarts while the pacing holds the launch", restart: true},
		{name: "the daemon restarts while the pacing holds the launch, and the first look after it is uncertain", byCommand: true, restart: true,
			looks: []fake.ProbeResult{uncertain}},
		{name: "at production timing, the runtime gives no answer at the first look after the restart, and the second finds the process gone",
			byCommand: true, restart: true, looks: []fake.ProbeResult{noAnswer, gone}, production: true},
		{name: "at production timing, the first look after the restart is uncertain, and the second finds the process gone", byCommand: true,
			restart: true, looks: []fake.ProbeResult{uncertain, gone}, production: true},
		{name: "at production timing, the looks after the restart are uncertain until the registration deadline", byCommand: true, restart: true,
			looks: []fake.ProbeResult{uncertain, uncertain, uncertain}, production: true},
		{name: "at production timing, the row carries its task, the first look after the restart is uncertain, and the second finds the " +
			"process gone", restart: true, looks: []fake.ProbeResult{uncertain, gone}, production: true},
		{name: "control: at production timing, the first look after the restart finds the process gone", byCommand: true, restart: true,
			looks: []fake.ProbeResult{gone}, production: true},
		{name: "control: no restart", byCommand: true},
		{name: "control: the row carries its task, no restart"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var byCommand atomic.Bool
			rig, asks := newRosterAsksRig(t, false, func(deps *supervise.Deps) {
				deps.TaskByCommand = func(supervise.Claim) bool { return byCommand.Load() }
				limiter := wakepace.New(1, 1, func(time.Duration) time.Duration { return 0 })
				deps.WakePace = supervise.WakePace{Rate: 1, Burst: 1}
				deps.WakePace.Pacer, deps.WakePace.Interval = supervise.NewPacer(limiter, deps.Clock), limiter.Interval()
			})
			token := rig.token
			asks.restored = func(deps *supervise.Deps) {
				deps.TaskByCommand = func(c supervise.Claim) bool { return tc.byCommand && c.Token == token }
				if tc.production {
					deps.Timeouts.Boot, deps.Timeouts.RegistrationIntervals = time.Minute, 3
				}
			}
			rig.workTheLaunch("completed")
			rig.reportTheLaunch()
			running := rig.claim()
			if running.Locator == nil || running.Pending != nil {
				t.Fatalf("the premise: the reported tester is %s over %+v holding %+v; want its process running and no task",
					running.State, running.Locator, running.Pending)
			}
			ctx := context.Background()
			// The runtime holds the process no more, so a later look at it finds it gone, as a look finds a dead process.
			if err := rig.rt.Stop(ctx, *running.Locator); err != nil {
				t.Fatalf("end the tester's process in the runtime: %v", err)
			}
			if err := rig.machine.Handle(ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
				Locator: *running.Locator, Kind: runtime.Gone, At: rig.sup.deps.Clock.Now(),
				Cause: runtime.DeathCause{Kind: runtime.DeathMissingCheckout}}}); err != nil {
				t.Logf("the death: %v", err)
			}
			testwait.Returns(t, "the tester's machine's decisions in flight to end", rig.machine.Wait)
			down := rig.claim()
			if down.State != supervise.StateQueued || down.Pending != nil || down.ProcessEndedAt().IsZero() || down.DeathCharged {
				t.Fatalf("the premise: the tester is %s over %+v, its process ended at %s, holding %+v, its death charged %t; want it queued over "+
					"its ended process, holding no task, with no death charged\n%s", down.State, down.Locator, down.ProcessEndedAt(), down.Pending,
					down.DeathCharged, asks.log())
			}
			byCommand.Store(tc.byCommand)
			before := rig.starts()
			text := fmt.Sprintf("Check the release notes of LEGION-208, also after a restart (by command %t).", tc.byCommand)
			row := enqueueStartRow(t, rig, text)
			runStartRow(t, rig, row)
			if _, errs := asks.answerFailing(rig, "the roster pass that answers the row's ask"); len(errs) > 0 {
				t.Logf("the answers: %v", errs)
			}
			runStartRow(t, rig, row)
			held := rig.claim()
			if rig.starts() != before || rig.machine.View().WakeWaiting == nil || held.State != supervise.StateLaunching || held.ProcessEndedAt().IsZero() ||
				startRowState(t, rig, row.ID) == "" || (held.Pending != nil) == tc.byCommand {
				t.Fatalf("the premise: after the pass that answered the row's ask the tester made %d launch attempts, its wake is %+v, it is %s, its "+
					"process ended at %s, it holds %+v, and the row is %q; want no launch yet, the pacing holding it, the tester launching over its "+
					"ended process, holding the row's task unless the row is by command (%t), and the row open\n%s", rig.starts()-before,
					rig.machine.View().WakeWaiting, held.State, held.ProcessEndedAt(), held.Pending, startRowState(t, rig, row.ID), tc.byCommand,
					asks.log())
			}
			if tc.restart {
				restartTester(t, rig, asks)
				if len(tc.looks) > 0 {
					rig.rt.ScriptProbeOf(token, tc.looks...)
				}
				restored := rig.claim()
				if restored.State != supervise.StateLaunching || restored.ProcessEndedAt().IsZero() || rig.machine.View().WakeWaiting != nil ||
					rig.machine.TaskStartWait() != nil || restored.DeathCharged {
					t.Fatalf("the premise: after the restart the tester is %s, its process ended at %s, its wake is %+v, TaskStartWait is %v, and "+
						"its death charged %t; want it launching over its ended process with no wake, no ask and no death charged: the restart "+
						"dropped both\n%s", restored.State, restored.ProcessEndedAt(), rig.machine.View().WakeWaiting, rig.machine.TaskStartWait(),
						restored.DeathCharged, asks.log())
				}
			}
			booted := false
			// The row's retry resets the tester's budgets and keeps the times of its failed launches, so each count after it
			// is measured from the claim that the retry left.
			failures, deaths, times, charged := held.Budgets.LaunchFailures, held.Budgets.Deaths, len(held.LaunchFailureTimes), false
			steps := 12
			if tc.production {
				steps = 16
			}
			for step := 1; step <= steps; step++ {
				// The row runs first at each step: after the restart it runs before the restored machine's timers fire.
				if startRowState(t, rig, row.ID) != "" {
					runStartRow(t, rig, row)
				}
				var fired int
				if tc.production {
					fired = passTheEarliestTimer(t, rig)
				} else {
					fired = passTimersDueWithin(t, rig, 2*time.Minute)
				}
				if _, errs := asks.answerFailing(rig, fmt.Sprintf("step %d", step)); len(errs) > 0 {
					t.Logf("step %d: the answers: %v", step, errs)
				}
				c := rig.claim()
				failures, deaths = max(failures, c.Budgets.LaunchFailures), max(deaths, c.Budgets.Deaths)
				times, charged = max(times, len(c.LaunchFailureTimes)), charged || c.DeathCharged
				if !booted && c.Locator != nil && c.ProcessEndedAt().IsZero() {
					rig.boot()
					booted = true
				}
				c = rig.claim()
				t.Logf("step %d: %d timers fired; %d launch attempts; the tester is %s over %+v, its death charged %t, budgets %+v, %d failed "+
					"launch times; its wake %+v; the row %q; words %d", step, fired, rig.starts()-before, c.State, c.Locator, c.DeathCharged,
					c.Budgets, len(c.LaunchFailureTimes), rig.machine.View().WakeWaiting, startRowState(t, rig, row.ID), startWordsOf(t, rig, text))
			}
			c, left, words := rig.claim(), startRowState(t, rig, row.ID), startWordsOf(t, rig, text)
			if rig.starts()-before != 1 || c.Locator == nil || !c.ProcessEndedAt().IsZero() || left != "" || tc.byCommand && words != 1 {
				t.Fatalf("the start row (by command %t) of the tester whose process died (a restart while the pacing held its launch: %t) made %d "+
					"launch attempts, the tester is %s over %+v, the row is %q, and %d messages of its start words are queued; want exactly one "+
					"launch, a running process, the row finished and, for a by-command row, its words queued once\n%s", tc.byCommand, tc.restart,
					rig.starts()-before, c.State, c.Locator, left, words, asks.log())
			}
			if failures != held.Budgets.LaunchFailures || deaths != held.Budgets.Deaths || times != len(held.LaunchFailureTimes) || charged {
				t.Fatalf("after the row's retry the tester was charged up to %d launch failures (%d after the retry) and %d deaths (%d after the "+
					"retry), had up to %d failed launch times (%d after the retry), and a death was charged at some step: %t; want nothing "+
					"charged: the launch that the restart dropped made no process, and the end was counted when it was recorded\n%s", failures,
					held.Budgets.LaunchFailures, deaths, held.Budgets.Deaths, times, len(held.LaunchFailureTimes), charged, asks.log())
			}
		})
	}
}

// passTimersDueWithin passes every timer of the rig's clock that is due within window from now, and returns how many
// it passed once the tester's machine has made the decisions they started.
func passTimersDueWithin(t *testing.T, rig *readyWorkerRig, window time.Duration) int {
	t.Helper()
	clock := rig.sup.deps.Clock.(*hourClock)
	now := clock.Now()
	var dues []time.Time
	clock.mu.Lock()
	for _, timer := range clock.timers {
		if !timer.stopped && timer.due.Before(now.Add(window)) {
			dues = append(dues, timer.due)
		}
	}
	clock.mu.Unlock()
	for _, due := range dues {
		clock.passTheHold(due)
	}
	testwait.Returns(t, "the tester's machine's decisions in flight to end", rig.machine.Wait)
	return len(dues)
}

// passTheEarliestTimer passes only the earliest armed timer of the rig's clock, with any due within the same second, and
// returns how many it passed once the tester's machine has made the decisions they started.
func passTheEarliestTimer(t *testing.T, rig *readyWorkerRig) int {
	t.Helper()
	clock := rig.sup.deps.Clock.(*hourClock)
	var first time.Time
	clock.mu.Lock()
	for _, timer := range clock.timers {
		if !timer.stopped && (first.IsZero() || timer.due.Before(first)) {
			first = timer.due
		}
	}
	passed := 0
	for _, timer := range clock.timers {
		if !timer.stopped && !first.IsZero() && !timer.due.Before(first) && timer.due.Before(first.Add(time.Second)) {
			passed++
		}
	}
	clock.mu.Unlock()
	if first.IsZero() {
		return 0
	}
	clock.passTheHold(first)
	testwait.Returns(t, "the tester's machine's decisions in flight to end", rig.machine.Wait)
	return passed
}
