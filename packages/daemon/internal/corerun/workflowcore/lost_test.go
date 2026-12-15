package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A step whose role the deployment no longer defines loads as the plan writes it, its role read
// plainly: the core keeps no lost state, since the daemon boots with no deployment that loses a
// role a registered plan uses.
func TestAStepOfARoleTheDeploymentLostLoadsAsThePlanWritesIt(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Planning, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update plan_steps set role = 'gone-role' where issue = $1 and position = 3`, issueKey)
		return err
	})
	line := r.load(workflow.NewRestart(0)).Tasks[0].Line
	if len(line) < 3 || line[2].Role != "gone-role" {
		t.Fatalf("the line reads %+v, want step 3 read with its role gone-role", line)
	}
}
