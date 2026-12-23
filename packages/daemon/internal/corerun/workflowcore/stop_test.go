package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestATaskTheRecordHoldsStoppedReadsAsHeld(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update plan_tasks set state = 'stopped', stopped_reason = 'stopped by its owner' where issue = $1`, issueKey)
		return err
	})
	if got := r.load(workflow.Event{}).Tasks[0].State; got != workflow.TaskHeld {
		t.Fatalf("the stopped task reads %s, want %s", got, workflow.TaskHeld)
	}
}
