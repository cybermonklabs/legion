package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A task the record holds stopped reads as held in the core, where no role works, with the cause of
// its stop: its owner's, or the loss of its step's role or model. The core keeps no stopped state of
// its own, never writes one, and holds a task for no cause the record does not name.
func TestATaskTheRecordHoldsStoppedReadsAsHeldWithItsCause(t *testing.T) {
	t.Parallel()
	for _, cause := range []string{workflow.StopOwner, workflow.StopLostRole} {
		t.Run(cause, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Testing, nil)
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update plan_tasks set state = 'stopped', stopped_reason = 'stopped', stop_cause = $2 where issue = $1`,
					issueKey, cause)
				return err
			})
			if got := r.load(workflow.Event{}).Tasks[0]; got.State != workflow.TaskHeld || got.StopCause != cause {
				t.Fatalf("the task stopped for %s reads %s for %q, want %s for %q", cause, got.State, got.StopCause, workflow.TaskHeld, cause)
			}
		})
	}
	t.Run("control: a running task", func(t *testing.T) {
		t.Parallel()
		if got := newRig(t, phase.Testing, nil).load(workflow.Event{}).Tasks[0]; got.State != workflow.TaskRunning || got.StopCause != "" {
			t.Fatalf("the running task reads %s for %q, want %s for no cause", got.State, got.StopCause, workflow.TaskRunning)
		}
	})
}
