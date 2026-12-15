package store

import (
	"context"
	"fmt"
	"testing"
)

// 20261215102522 bounds the generation of a run and of a plan. A run belongs to a generation the
// issue was admitted at, which is 1 or more, so step_starts refuses generation 0
// (step_starts_generation_check). A plan an owner gives before the daemon records its issue is
// written at generation 0 and waits there for the issue's first step, so issue_plans, plan_tasks
// and plan_steps take 0 and refuse only a negative generation (their *_generation_check). Each
// refusal is the named check's (SQLSTATE 23514). The controls: a run at generation 1 is taken, and a
// plan at generation 0 (the plan given before its issue is recorded) and at generation 1 are taken,
// which holds each refusal to the generation and not to another column. For plan_tasks and
// plan_steps, which reference a parent at their own generation, the row's own check is evaluated
// before the foreign key's after-trigger, so a negative insert is refused by the generation check
// and not by the missing parent.
func TestARunIsOfAGenerationFromOneAndAPlanFromZero(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	exec := func(sql string) error { _, err := store.Pool().Exec(ctx, sql); return err }

	t.Run("a run", func(t *testing.T) {
		const run = `insert into step_starts (issue, generation, task, kind, place, starts, claim, run, entry, branch, role)
			values ('LEGION-1', %d, 'a', 'step', 1, %d, 'legion-legion-legion-1-implementer', 'open', 0, 'legion/LEGION-1', 'implementer')`
		if err := exec(fmt.Sprintf(run, 0, 1)); !refusedBy(err, "23514", "step_starts_generation_check") {
			t.Fatalf("a run at generation 0 = %v, want step_starts_generation_check to refuse it (23514)", err)
		}
		if err := exec(fmt.Sprintf(run, 1, 2)); err != nil {
			t.Fatalf("control: a run at generation 1 = %v, want it taken", err)
		}
	})

	// A plan at each generation, its version, a task and a step, as register_plan writes it.
	plan := func(generation int) []string {
		return []string{
			fmt.Sprintf(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
				values ('LEGION-2', %d, 1, 'owner', 'doc', 'legion-legion-legion-2-architect', now())`, generation),
			fmt.Sprintf(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state)
				values ('LEGION-2', %d, 'a', 1, 'Build it.', 'waiting')`, generation),
			fmt.Sprintf(`insert into plan_steps (issue, generation, task, position, role, type)
				values ('LEGION-2', %d, 'a', 1, 'implementer', 'implementation')`, generation),
		}
	}
	for _, generation := range []int{0, 1} {
		for _, statement := range plan(generation) {
			if err := exec(statement); err != nil {
				t.Fatalf("control: a plan row at generation %d = %v, want it taken: %s", generation, err, statement)
			}
		}
	}
	for i, check := range []string{"issue_plans_generation_check", "plan_tasks_generation_check", "plan_steps_generation_check"} {
		t.Run(check, func(t *testing.T) {
			if err := exec(plan(-1)[i]); !refusedBy(err, "23514", check) {
				t.Fatalf("a plan row at generation -1 = %v, want %s to refuse it (23514)", err, check)
			}
		})
	}
}
