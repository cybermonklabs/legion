package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The carrier reads the role from the stored plan; it does not revalidate the plan on a read.
func TestTheCoreLoadsTheStepRoleFromThePlan(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Planning, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update plan_steps set role = 'gone-role' where issue = $1 and position = 3`, issueKey)
		return err
	})
	line := r.load(workflow.Event{}).Tasks[0].Line
	if len(line) < 3 || line[2].Role != "gone-role" {
		t.Fatalf("the line reads %+v, want step 3 read with its role gone-role", line)
	}
}
