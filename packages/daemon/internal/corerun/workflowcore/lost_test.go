package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A step whose role the deployment no longer defines is lost, in the words the task's stop gives,
// and a step a role may start is not.
func TestAStepOfARoleTheDeploymentLostReadsLost(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Planning, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update plan_steps set role = 'gone-role' where issue = $1 and position = 3`, issueKey)
		return err
	})
	line := r.load(workflow.NewRestart(0)).Tasks[0].Line
	if line[2].Lost != "step 3 names the role gone-role, which the deployment no longer defines" || line[1].Lost != "" {
		t.Fatalf("the line reads %+v, want step 3 lost to the deployment and step 2 not", line)
	}
}
