package record

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Every rerun place of a stored task is a step of the task's line that is not its merge (CHECK's
// premise for S3OnMain of 2026-12-20 18:34Z, the loader's ledger row): the record keeps a task's
// stale steps that run again at its merge in plan_tasks.reruns, which the workflow core alone writes
// (SetTaskReruns), and a task's merge is no plan step, so each rerun must be the position of one of
// the task's plan_steps rows. The test reads the task back where the premise could break:
//
//   - (a) the core's write: reruns [2, 3] at the tester's and the reviewer's steps read back as written.
//   - (b) a carried re-admission (CarryPlan, carried): the task of the next generation keeps them.
//   - (c) a new version of the plan that drops the reviewer's step: the task keeps [2] alone, its
//     order kept, so no rerun names a place the new line lacks.
//
// A writer that stores a place that is no step of the line, a merge or one beyond the line, makes it
// fail (its plant, s3-reruns-plant.patch, has SetTaskReruns store one more place).
func TestATasksRerunsAreStepsOfItsLine(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	threeSteps := []PlanStep{
		{Role: "implementer", Type: "implementation", Agent: "implementer"},
		{Role: "tester", Type: "testing", Agent: "tester"},
		{Role: "reviewer", Type: "review", Agent: "reviewer"},
	}
	// reruns is task a's reruns at generation, each checked to be the position of one of its steps.
	reruns := func(t *testing.T, tx pgx.Tx, when string, generation uint64) []int64 {
		t.Helper()
		stored := readPlan(t, tx, planIssue, generation)
		a, ok := stored.TaskOf("a")
		if !ok {
			t.Fatalf("%s: the plan of %s at generation %d holds no task a", when, planIssue, generation)
		}
		for _, place := range a.Reruns {
			if !slices.ContainsFunc(stored.Steps["a"], func(s PlanStep) bool { return int64(s.Position) == place }) {
				t.Fatalf("%s: task a at generation %d keeps the rerun place %d in %v, which is no step of its line %+v: a rerun is never the merge or beyond the line",
					when, generation, place, a.Reruns, stored.Steps["a"])
			}
		}
		return a.Reruns
	}
	inTx(t, st, func(tx pgx.Tx) {
		putKeyedPlan(t, tx, 1, 1, slices.Clone(threeSteps)...)
		must(t, records.SetTaskReruns(ctx, tx, planIssue, 1, "a", []int64{2, 3}))
		if got := reruns(t, tx, "(a) after the core's write", 1); !slices.Equal(got, []int64{2, 3}) {
			t.Fatalf("(a) task a reads back the reruns %v, want [2 3] as the core wrote them", got)
		}
		must(t, records.CarryPlan(ctx, tx, planIssue, 1, 2, true))
		if got := reruns(t, tx, "(b) after the carried re-admission", 2); !slices.Equal(got, []int64{2, 3}) {
			t.Fatalf("(b) task a carried with its run reads the reruns %v, want [2 3]: a re-admission keeps the stale steps of the merge", got)
		}
		putKeyedPlan(t, tx, 2, 2, slices.Clone(threeSteps[:2])...)
		if got := reruns(t, tx, "(c) after a version that drops the reviewer's step", 2); !slices.Equal(got, []int64{2}) {
			t.Fatalf("(c) task a reads the reruns %v after a version that drops its step 3, want [2]", got)
		}
	})
}
