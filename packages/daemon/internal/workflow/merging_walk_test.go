package workflow

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Each task whose work merges by itself (record.StoredPlan.Merging) walks its steps, then
// Legion's retro and merge, and every other task ends at its last step: the one task of a plan
// of one task; a task that says merges though another needs it, and the task that needs it; two
// tasks that no task needs; a task of the top level and a part of it that says merges.
//
// The fault it catches is the walk reading the one task that no task needs, as before several
// merges (its control: walksOf reading record.StoredPlan.MergingTask, under which the last three
// rows fail and the first passes).
func TestEachTaskThatMergesWalksToItsRetroAndItsMerge(t *testing.T) {
	t.Parallel()
	steps := []string{"implementer", "reviewer"}
	waiting := func(id string, needs ...string) keyedTask {
		return keyedTask{id: id, steps: steps, needs: needs, state: record.TaskWaiting}
	}
	for _, tc := range []struct {
		name     string
		tasks    []keyedTask
		explicit string
		partOf   string
		merging  []string
	}{
		{name: "one task", tasks: []keyedTask{waiting("a")}, merging: []string{"a"}},
		{name: "a needed task says merges", tasks: []keyedTask{waiting("a"), waiting("b"), waiting("c", "a", "b")},
			explicit: "a", merging: []string{"a", "c"}},
		{name: "two tasks no task needs", tasks: []keyedTask{waiting("a"), waiting("b")}, merging: []string{"a", "b"}},
		{name: "a part says merges", tasks: []keyedTask{waiting("a"), waiting("b")}, explicit: "b", partOf: "a", merging: []string{"a", "b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine, _ := waitEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedKeyed(t, pool, root.Key, root.Generation, tc.tasks...)
			if tc.explicit != "" {
				tag, err := pool.Exec(t.Context(), `update plan_tasks set merges = true, part_of = $4
					where issue = $1 and generation = $2 and task = $3`, root.Key, root.Generation, tc.explicit, tc.partOf)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("set merges for task %s: %v (%d rows)", tc.explicit, err, tag.RowsAffected())
				}
			}

			var stored *record.StoredPlan
			onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
				var err error
				stored, err = engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
				return err
			})
			walks := walksOf(root.Key, stored)
			if len(walks) != len(tc.tasks) {
				t.Fatalf("got %d walks, want %d", len(walks), len(tc.tasks))
			}
			for i, w := range walks {
				id := tc.tasks[i].id
				merges := slices.Contains(tc.merging, id)
				want := []phase.Phase{phase.Implementing, phase.Reviewing}
				if merges {
					want = append(want, phase.Retro, phase.Merging)
				}
				if w.Task != id || w.Merges != merges || !slices.Equal(w.Line, want) {
					t.Errorf("walk of task %s: task %s, merges %t on %v; want task %s, merges %t on %v", id, w.Task, w.Merges, w.Line, id, merges, want)
				}
			}
		})
	}
}
