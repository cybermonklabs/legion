package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A task the record holds stopped reads as held in the core, where no role works: the core keeps no
// stopped state of its own, and never writes one.
func TestATaskTheRecordHoldsStoppedReadsAsHeld(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update plan_tasks set state = 'stopped', stopped_reason = 'stopped by its owner' where issue = $1`, issueKey)
		return err
	})
	if got := r.load(workflow.NewRestart(0)).Tasks[0].State; got != workflow.TaskHeld {
		t.Fatalf("the stopped task reads %s, want %s", got, workflow.TaskHeld)
	}
}
