package workflowcore_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Reading plan_tasks from multiple generations can give the core duplicate
// task IDs or a task that belongs to a previous run of the issue.
func TestLoadOnlyIncludesTasksOfTheCurrentGeneration(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Planning, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: issueKey, Generation: 6, Source: record.PlanSourceDefault, GivenAt: epoch}
		tasks := []record.PlanTask{
			{Issue: issueKey, Generation: 6, Task: "default", BlockText: "previous default", State: record.TaskWaiting},
			{Issue: issueKey, Generation: 6, Task: "old-only", BlockText: "previous task", State: record.TaskWaiting},
		}
		return record.NewStore().PutPlan(ctx, tx, version, tasks, nil)
	})

	if n := r.count(`select count(*) from plan_tasks where issue = $1 and generation in (6, 7)`, issueKey); n != 3 {
		t.Fatalf("fixture has %d task rows across both generations, want 3", n)
	}
	state := r.load(workflow.NewRestart(0))
	var ids []string
	for _, task := range state.Tasks {
		ids = append(ids, task.ID)
	}
	if state.Generation != 7 || !reflect.DeepEqual(ids, []string{"default"}) {
		t.Fatalf("loaded generation %d with tasks %q; want generation 7 with only [default]", state.Generation, ids)
	}
}
