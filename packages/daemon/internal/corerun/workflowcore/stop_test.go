package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A task the record holds stopped reads as held in the core, where no role works, with the cause of
// its stop: its owner's, or the loss of its step's role or model, where this release's writer wrote
// it with the stop's stamp; unknown where the stop names no stamp, as the release before writes one,
// whatever its reason says. The legacy merge row held for its children reads as held for an unknown
// cause; every other held row runs. The core keeps no stopped state of its own and never writes one.
func TestATaskTheRecordHoldsStoppedReadsAsHeldWithItsCause(t *testing.T) {
	t.Parallel()
	const lostReason = "step 2 names the role auditor, which the deployment no longer defines"
	for _, tc := range []struct {
		name, write string
		state       workflow.TaskState
		cause       string
	}{
		{"owner", `update plan_tasks set state = 'stopped', stopped_reason = 'stopped', stop_cause = 'owner',
			stop_cause_stamp = nextval('plan_tasks_stop_episode_seq') where issue = $1`, workflow.TaskHeld, workflow.StopOwner},
		{"lost role", `update plan_tasks set state = 'stopped', stopped_reason = 'stopped', stop_cause = 'lost_role',
			stop_cause_stamp = nextval('plan_tasks_stop_episode_seq') where issue = $1`, workflow.TaskHeld, workflow.StopLostRole},
		{"the release before's stop with a lost role's words", `update plan_tasks set state = 'stopped', stopped_reason = '` + lostReason +
			`' where issue = $1`, workflow.TaskHeld, workflow.StopUnknown},
		{"the legacy merge row held for its children", `update plan_tasks set state = 'held', hold_reason = 'children',
			running_kind = 'merge', position = 0 where issue = $1`, workflow.TaskHeld, workflow.StopUnknown},
		{"control: a held escalated row", `update plan_tasks set state = 'held', hold_reason = 'escalated' where issue = $1`,
			workflow.TaskRunning, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Testing, nil)
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, tc.write, issueKey)
				return err
			})
			if got := r.load(workflow.Event{}).Tasks[0]; got.State != tc.state || got.StopCause != tc.cause {
				t.Fatalf("the task reads %s for %q, want %s for %q", got.State, got.StopCause, tc.state, tc.cause)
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
