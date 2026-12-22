package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestSubOwnerStandInLoadsAsStep(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Implementing, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return putContractPlan(ctx, tx, false, contractTask{id: "f", roles: []string{workflow.SubOwner}})
	})
	loaded := r.load(workflow.NewSettle(ms(epoch)))
	for _, task := range loaded.Tasks {
		if task.ID != "f" {
			continue
		}
		if len(task.Line) == 0 || task.Line[0].Role != workflow.SubOwner || task.Line[0].Phase != workflow.StepPhase {
			t.Fatalf("loaded f's line = %+v; want sub-owner in the step phase at place 1", task.Line)
		}
		return
	}
	t.Fatalf("loader omitted the sub-owner group f: %+v", loaded.Tasks)
}
