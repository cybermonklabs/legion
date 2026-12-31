package daemon

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A start row retries a failed reported task worker once (INFRA-10393). The outbox runs the row as a retry of the
// failed claim (outbox.go), and the row stays open while the start it asked of the task roster stands
// (TaskStartWait). Here the launch of that start is refused for good: the role's system prompt is too large, so the
// claim fails again and no launch failure is charged. The row must then finish at its next run, and must not retry
// the claim again. Each retry resets the claim's budgets, so a row that retried the claim at each run never finished,
// and held back the close of the issue's bundle. The row carries its task, or gives the worker none, as a by-command
// start row does. The test fails while each run of the open row retries the failed worker again.
func TestAStartRowRetriesAFailedTaskWorkerOnly(t *testing.T) {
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
			if tc.byCommand {
				token := rig.token
				asks.restored = func(deps *supervise.Deps) {
					deps.TaskByCommand = func(c supervise.Claim) bool { return c.Token == token }
				}
			}
			restoreFailedTester(t, rig, asks, supervise.StateFailed)
			rig.rosterPass("a roster pass over the failed tester")
			if c := rig.claim(); c.State != supervise.StateFailed || c.Locator != nil || rig.machine.TakesTasksByCommand() != tc.byCommand {
				t.Fatalf("the premise: the restored tester is %s with process %+v and takes its tasks by command: %t; want it failed with no process, by command: %t",
					c.State, c.Locator, rig.machine.TakesTasksByCommand(), tc.byCommand)
			}
			refused := fmt.Errorf("sandbox launch %s: %w", rig.token, &runtime.PromptTooLarge{Role: claim.RoleTester, Bytes: 1_100_000, Frame: 1_100_400})
			for range 4 {
				rig.rt.ScriptSpawn(fake.SpawnResult{Err: refused})
				rig.rt.ScriptResume(fake.SpawnResult{Err: refused})
			}
			before, asked := rig.starts(), asks.count()
			row := enqueueStartRow(t, rig, "Check the release notes of LEGION-208.")
			runs := 0
			for ; runs < 3 && startRowState(t, rig, row.ID) != ""; runs++ {
				runStartRow(t, rig, row)
				ran, errs := asks.answerFailing(rig, fmt.Sprintf("after run %d of the start row", runs+1))
				c := rig.claim()
				t.Logf("after run %d of start row %d: the row %q; %d asks of the roster, %d passes with errors %v; starts %d -> %d; claim %s, budgets %+v, failure %q",
					runs+1, row.ID, startRowState(t, rig, row.ID), asks.count()-asked, ran, errs, before, rig.starts(), c.State, c.Budgets, c.Failure)
			}
			c, left := rig.claim(), startRowState(t, rig, row.ID)
			if rig.starts() != before+1 || left != "" || c.State != supervise.StateFailed {
				t.Fatalf("after %d runs of start row %d the tester made %d launch attempts, the row is %q, and the tester is %s; "+
					"want exactly one attempt (the row's one retry), the row finished and the tester failed: the open row retried the failed worker at each run\n%s",
					runs, row.ID, rig.starts()-before, left, c.State, asks.log())
			}
		})
	}
}
