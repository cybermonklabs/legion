package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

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
			engine := returnEngine()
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

func TestAFailReturningToAnEarlierStepOfItsRoleKeepsItsReportsPlace(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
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

func TestASelfReturnStartKeptForABusyAgentStartsWithItsReportOnceTheAgentIsFree(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "y", steps: []string{"tester:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "x", steps: []string{"tester:k"}, state: record.TaskWaiting},
		keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
	seedTaskPRs(t, pool, root.Key, "y")
	onTask(t, pool, engine, root.Key, "y", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return engine.start(ctx, tx, s, claim.RoleTester, record.WaitedStart{}, taskPull{})
	})
	coreWait(t, pool, engine, root.Key, "x", stepPlace(1), claim.RoleTester)
	seedTaskPRs(t, pool, root.Key, "x")
	tasks := tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "y", stepPlace(1), record.StepWaitNone)
	assertWaits(t, tasks, "x", stepPlace(1), record.StepWaitAgent)
	first := newestTaskStart(t, pool, root.Key, "y")

	fail := testerReportOf(t, pool, root, "y", "fail", "tests fail on y")
	result, err := selfReturnApply(t, pool, engine, "y-tester-fail", fail)
	if err != nil {
		t.Fatalf("y's tester's failure was not applied: %v", err)
	}
	mustTake(t, "y's tester's failure", result)
	tasks = tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "y", stepPlace(1), record.StepWaitAgent)
	assertWaits(t, tasks, "x", stepPlace(1), record.StepWaitNone)
	if waited := newestTaskStart(t, pool, root.Key, "y"); waited.Entry != first.Entry {
		t.Fatalf("y's tester's newest start after its failure is of entry %d, want its first (%d): the start again waits for k", waited.Entry, first.Entry)
	}

	pass := testerReportOf(t, pool, root, "x", "pass", "tests pass on x")
	if result, err = selfReturnApply(t, pool, engine, "x-tester-pass", pass); err != nil {
		t.Fatalf("x's tester's pass, which frees k for y's kept start, was not applied: %v", err)
	}
	mustTake(t, "x's tester's pass", result)
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "y", stepPlace(1), record.StepWaitNone)
	again := newestTaskStart(t, pool, root.Key, "y")
	if again.Entry <= first.Entry || !strings.Contains(again.Task, "Handoff commit: head-y.") || !strings.Contains(again.Task, "Tester's verdict: fail.") {
		t.Fatalf("y's tester's newest start once k is free = %+v, want a start after entry %d, told its own failure at head-y", again, first.Entry)
	}
}

func newestTaskStart(t *testing.T, pool *pgxpool.Pool, key, task string) record.SuperviseRequest {
	t.Helper()
	starts := startsOfTaskStep(t, pool, key, claim.RoleTester, task)
	if len(starts) == 0 {
		t.Fatalf("the outbox of %s holds no start of task %s's tester", key, task)
	}
	return starts[len(starts)-1]
}

func testerReportOf(t *testing.T, pool *pgxpool.Pool, root record.Issue, task, verdict, summary string) intake.HandoffComplete {
	t.Helper()
	var run record.Run
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var found bool
		var err error
		if run, found, err = record.NewStore().LastRunOfRole(t.Context(), tx, root.Key, root.Generation, task, claim.RoleTester); err == nil && !found {
			t.Fatalf("the tester ran nothing on task %s of %s", task, root.Key)
		}
		return err
	})
	return intake.HandoffComplete{Generation: root.Generation, Issue: root.Key, Role: claim.RoleTester, Claim: run.Claim, Task: task,
		Summary: summary, Commit: "head-" + task, Verdict: verdict, Entry: run.Entry.Entry, HandoffRecord: "test-" + task, HandoffVersion: 1}
}

func selfReturnApply(t *testing.T, pool *pgxpool.Pool, engine *Engine, id string, fact intake.HandoffComplete) (intake.Result, error) {
	t.Helper()
	bootBefore(t, pool, engine)
	result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", id, fact, completion(pool, engine, id), engine, admissionStub{})
	if err == nil {
		factLeft(t, pool)
	}
	return result, err
}
