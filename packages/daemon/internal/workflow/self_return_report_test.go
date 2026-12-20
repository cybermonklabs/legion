package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A step that fails with no step of the type implementation before it runs again itself (the core's
// returnPlace), and its entry clears that step's row (enteredRow) in the same step that completed
// it, while the owe_task the entry emits carries that row's report. The start the runner composes
// for that owe tells the report the owe carries: the checker of plan `checker implementer` fails at
// step 1, as the completion route applies it (the workflow core's runner, then the engine), and is
// started again at step 1 with its own report, one pass counted. The control is plan
// `implementer checker`: the checker at step 2 fails back to the implementer at step 1, another
// place, whose entry clears no row of the checker's.
//
// The fault it catches: a runner that reads the owed start's report back from the row, which finds
// the cleared row, fails the apply and answers every retry 500 FACT_APPLY_FAILED.
func TestAFailedStepWithNoImplementationBeforeItRunsAgainWithItsReport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		steps    []string
		at, back int
		starts   claim.Role
	}{
		{name: "the checker at step 1 runs again itself", steps: []string{"checker", "implementer"}, at: 1, back: 1, starts: "checker"},
		{name: "control: the checker at step 2 returns to the implementer at step 1", steps: []string{"implementer", "checker"}, at: 2, back: 1,
			starts: claim.RoleImplementer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := deploymentEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, tc.steps...)
			if _, err := pool.Exec(t.Context(), "update plan_steps set type = 'testing' where issue = $1 and task = 'a' and position = $2", root.Key, tc.at); err != nil {
				t.Fatalf("store the type of checker: %v", err)
			}
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			if tc.at == 2 {
				stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")
			}
			assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(tc.at))
			entry := roleEntryOf(t, pool, engine, root.Key, "checker").Entry.Entry
			fact := intake.HandoffComplete{Generation: root.Generation, Issue: root.Key, Role: "checker", Claim: wakeTokenOf(t, root.Key, "checker"),
				Summary: "checks fail", Commit: stepHead, Verdict: "fail", Entry: entry}
			result, err := selfReturnApply(t, pool, engine, "checker-fail", fact)
			if err != nil {
				t.Fatalf("the checker's failure of step %d was not applied, which the route answers 500 FACT_APPLY_FAILED: %v", tc.at, err)
			}
			mustTake(t, "the checker's failure", result)
			task := taskOf(t, pool, engine, root.Key)
			if task.State != record.TaskRunning || task.Place != stepPlace(tc.back) || task.Counts.Pass != 1 {
				t.Fatalf("task a after the checker's failure = %+v, want it running at step %d, one pass counted", task, tc.back)
			}
			report := fmt.Sprintf("Step %d (checker) reported: fail.", tc.at)
			var told []string
			for _, row := range issueOutboxOf(t, pool, root.Key, string(record.OutboxKindSupervise)) {
				if start := decodeSupervise(t, row); start.Op == "start" && start.PlanTask == "a" && start.Role == tc.starts {
					told = append(told, start.Task)
				}
			}
			if len(told) == 0 || !strings.Contains(told[len(told)-1], report) {
				t.Fatalf("the starts of task a's %s = %q, want the last to tell %q", tc.starts, told, report)
			}
		})
	}
}

// A fail whose returnTo names an earlier step of its own role enters that step again, while the
// reporting step's row, at another place, still holds the report: the start keeps that row and its
// own place (step 2), since the record holds the exact report there (the runner's handoffOf), and
// tells no carried report at step 1. Plan `checker checker`: the checker passes step 1, then fails
// step 2 naming returnTo 1. The control of the restart above, whose row the entry cleared.
func TestAFailReturningToAnEarlierStepOfItsRoleKeepsItsReportsPlace(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := deploymentEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "checker", "checker")
	if _, err := pool.Exec(t.Context(), "update plan_steps set type = 'testing' where issue = $1 and task = 'a'", root.Key); err != nil {
		t.Fatalf("store the type of checker: %v", err)
	}
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(1))
	checker := wakeTokenOf(t, root.Key, "checker")
	pass := intake.HandoffComplete{Generation: root.Generation, Issue: root.Key, Role: "checker", Claim: checker, Summary: "checks pass",
		Commit: stepHead, Verdict: "pass", Entry: roleEntryOf(t, pool, engine, root.Key, "checker").Entry.Entry}
	result, err := selfReturnApply(t, pool, engine, "checker-pass", pass)
	if err != nil {
		t.Fatalf("the checker's pass of step 1: %v", err)
	}
	mustTake(t, "the checker's pass", result)
	assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(2))
	// The second step of a role runs on its own numbered claim (record.PlaceAgents): its run names it.
	second := roleEntryOf(t, pool, engine, root.Key, "checker")
	fail := intake.HandoffComplete{Generation: root.Generation, Issue: root.Key, Role: "checker", Claim: second.Claim, Summary: "checks fail",
		Commit: stepHead, Verdict: "fail", ReturnTo: 1, Entry: second.Entry.Entry}
	if result, err = selfReturnApply(t, pool, engine, "checker-fail", fail); err != nil {
		t.Fatalf("the checker's failure of step 2 naming step 1 was not applied: %v", err)
	}
	mustTake(t, "the checker's failure", result)
	if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskRunning || task.Place != stepPlace(1) {
		t.Fatalf("task a after the checker's failure = %+v, want it running at step 1", task)
	}
	var told []string
	for _, row := range issueOutboxOf(t, pool, root.Key, string(record.OutboxKindSupervise)) {
		if start := decodeSupervise(t, row); start.Op == "start" && start.PlanTask == "a" && start.Role == "checker" {
			told = append(told, start.Task)
		}
	}
	if len(told) == 0 || !strings.Contains(told[len(told)-1], "Step 2 (checker) reported: fail.") ||
		strings.Contains(told[len(told)-1], "Step 1 (checker) reported: fail.") {
		t.Fatalf("the checker's starts = %q, want the last to tell step 2's report from its own row", told)
	}
}

// selfReturnApply applies fact under id as the completion route applies a completion (the workflow
// core's runner over engine, then engine and admission, in one fact), and answers the apply's error,
// which the route answers 500 FACT_APPLY_FAILED, instead of failing on it.
func selfReturnApply(t *testing.T, pool *pgxpool.Pool, engine *Engine, id string, fact intake.HandoffComplete) (intake.Result, error) {
	t.Helper()
	bootBefore(t, pool, engine)
	result, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "api", id, fact, completion(pool, engine, id), engine, admissionStub{})
	if err == nil {
		factLeft(t, pool)
	}
	return result, err
}
