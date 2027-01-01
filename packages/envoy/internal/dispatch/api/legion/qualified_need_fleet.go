package legion

import (
	"context"

	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

var taskNeedsFleetBehindRefusal = apicode.Refusal{Condition: apicode.TaskNeedsFleetUnshared, Code: apicode.TaskTakeFleetBehind}

// requireFleetSharesTaskNeeds refuses a take of a task that needs another issue's work while a
// process below the floor serves: a new grant, which binds that work's results
// (TaskWorkflow.DependencyInputs), and an outside grant that Take authorizes again. An exact local
// retry of a grant is not refused. It takes no lock of the wait graph, and
// TestQualifiedTaskDependencyUsesOriginalAttempt requires that such a take does not wait on one: a
// take holds the owner locks, which a write of the graph takes after those locks, and the
// need it reads is stored, so the reader floor already refuses every registration below the floor.
// The refusal is a 503, so the daemon keeps its take request and sends it again; a 409 would end
// that request (the daemon's RefuseTaskTake).
func requireFleetSharesTaskNeeds(ctx context.Context, tx pgx.Tx, issue string, task workflowstore.PlanTask) error {
	if !slices.ContainsFunc(task.QualifiedNeeds, func(need workflowstore.TaskNeed) bool { return need.Issue != issue }) {
		return nil
	}
	shares, err := legionkit.QualifiedNeedFleetSharesGraph(ctx, tx)
	if err != nil || shares {
		return err
	}
	return core.Errorf(apicode.TaskTakeFleetBehind,
		"task %s needs work of another issue; %s; send the same take again later",
		task.ID, legionkit.QualifiedNeedActivationMissing())
}
