package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A task the record holds stopped loads as stopped in the core (workflow.TaskStopped), where no
// role works and which the core stands in held: the loader reads the stored row, not a copy of the
// issue's phase.
func TestATaskTheRecordHoldsStoppedLoadsAsStopped(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing)
	if got := r.load(workflow.Event{}).Tasks[0].State; got != workflow.TaskRunning {
		t.Fatalf("precondition: the task loads as %s before its stop, want %s", got, workflow.TaskRunning)
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update plan_tasks set state = 'stopped', stopped_reason = 'stopped by its owner' where issue = $1`, issueKey)
		return err
	})
	if got := r.load(workflow.Event{}).Tasks[0].State; got != workflow.TaskStopped {
		t.Fatalf("the stopped task loads as %s, want %s", got, workflow.TaskStopped)
	}
}
