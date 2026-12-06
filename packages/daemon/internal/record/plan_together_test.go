package record

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A step that runs together with the step before it keeps that mark in the store (PlanStep.Together,
// plan_steps.together): PutPlan writes it, Plan and PlanStepsOf read it back, a carry copies it
// with where each task stands and without, and the steps the record names (NamedSteps) print as
// the plan gave them (plan.Written) while each keeps its own place. A step row written in the
// columns of the release before, which names no mark, reads as not joined, and a write that marks
// the first step of a task is refused by the store's check, since that step runs together with no
// step before it.
//
// The fault it catches is a read, a write or a carry that drops the mark, which would walk a join
// as steps one after the other and compare a later version that gives the join again as a change.
func TestAJoinOfStepsKeepsItsMarkInTheStore(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	v := PlanVersion{Issue: planIssue, Generation: 1, Version: 0, Source: PlanSourceDefault, GivenAt: planGivenAt}
	tasks := []PlanTask{{Issue: planIssue, Generation: 1, Task: plan.DefaultTask, BlockText: "The project's default steps.",
		StepsByDefault: true, State: TaskWaiting}}
	steps := []PlanStep{
		{Issue: planIssue, Generation: 1, Task: plan.DefaultTask, Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
		{Issue: planIssue, Generation: 1, Task: plan.DefaultTask, Position: 2, Role: "tester", Type: plan.TypeTesting, Agent: "tester"},
		{Issue: planIssue, Generation: 1, Task: plan.DefaultTask, Position: 3, Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer", Together: true},
		{Issue: planIssue, Generation: 1, Task: plan.DefaultTask, Position: 4, Role: "acceptance", Type: plan.TypeReview, AgentKey: "owner"},
	}
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, v, tasks, steps)
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 2, false))
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 3, true))
		if _, err := tx.Exec(ctx, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('LEGION-300', 1, 0, 'default', '', '', now())`); err != nil {
			t.Fatalf("record the plan of LEGION-300: %v", err)
		}
		if _, err := tx.Exec(ctx, `insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position, pass)
			values ('LEGION-300', 1, 'default', 0, 'The project''s default steps.', 'waiting', '', 0, 0)`); err != nil {
			t.Fatalf("record the task of LEGION-300: %v", err)
		}
		for _, row := range []struct {
			at   int
			role string
		}{{1, "implementer"}, {2, "tester"}, {3, "reviewer"}} {
			if _, err := tx.Exec(ctx, `insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
				values ('LEGION-300', 1, 'default', $1, $2, '', '', $2)`, row.at, row.role); err != nil {
				t.Fatalf("write step %d of LEGION-300 in the columns of the release before: %v", row.at, err)
			}
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		for _, generation := range []uint64{1, 2, 3} {
			read := readPlan(t, tx, planIssue, generation)
			if read == nil {
				t.Fatalf("the plan of %s at generation %d = none, want the written or carried plan", planIssue, generation)
			}
			got := read.Steps[plan.DefaultTask]
			want := make([]PlanStep, len(steps))
			for i, step := range steps {
				step.Generation = generation
				want[i] = step
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("the steps of %s at generation %d = %#v, want %#v, the reviewer's run together with the tester's", planIssue, generation, got, want)
			}
			if written, want := plan.Written(NamedSteps(got)), []string{"implementer", "tester+reviewer", "acceptance:owner"}; !slices.Equal(written, want) {
				t.Fatalf("the steps of %s at generation %d are written %q, want %q, as the plan gave them", planIssue, generation, written, want)
			}
			if words := plan.Words(NamedSteps(got)); len(words) != len(steps) {
				t.Fatalf("the steps of %s at generation %d are %d words, want one for each of the %d steps: %q", planIssue, generation, len(words), len(steps), words)
			}
		}
		every, err := NewStore().PlanStepsOf(ctx, tx, planIssue)
		must(t, err)
		var marked []int
		for _, step := range every {
			if step.Together {
				marked = append(marked, int(step.Generation)*10+step.Position)
			}
		}
		if want := []int{13, 23, 33}; !slices.Equal(marked, want) {
			t.Fatalf("PlanStepsOf(%s) marks generation and place %v as run together, want %v: the reviewer's step of each generation", planIssue, marked, want)
		}
		before := readPlan(t, tx, "LEGION-300", 1)
		if before == nil {
			t.Fatalf("the plan of LEGION-300 = none, want the steps the release before wrote")
		}
		for _, step := range before.Steps[plan.DefaultTask] {
			if step.Together {
				t.Fatalf("step %d of LEGION-300, which the release before wrote, reads %#v, want it not joined", step.Position, step)
			}
		}
	})

	first := []PlanStep{{Issue: "LEGION-301", Generation: 1, Task: plan.DefaultTask, Position: 1, Role: "tester", Type: plan.TypeTesting, Together: true}}
	err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return NewStore().PutPlan(ctx, tx, PlanVersion{Issue: "LEGION-301", Generation: 1, Source: PlanSourceDefault, GivenAt: planGivenAt},
			[]PlanTask{{Issue: "LEGION-301", Generation: 1, Task: plan.DefaultTask, State: TaskWaiting}}, first)
	})
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.ConstraintName != "plan_steps_together_check" {
		t.Fatalf("PutPlan of a first step run together with no step before it = %v, want the store's plan_steps_together_check", err)
	}
}
