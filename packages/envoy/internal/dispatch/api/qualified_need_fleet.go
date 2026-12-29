package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// A plan need into another issue adds an edge between two issues to the wait graph
// (workflowstore.NewDependencyGraph) that no issue link holds. pmdoc.CanIntroduceQualifiedPlanNeed
// decides whether this build may write such a need. packages/envoy/ARCHITECTURE.md adds the fleet:
// every replica must read those needs, and its plan writer and relationship writer must check the
// same graph under the same dependency lock. Block schema 25 is the first whose relationship writer
// (assertNoWaitPath) walks plan needs beside issue links; a process below it accepts a blocked_by or
// parent link that closes a cycle through such a need. So this build adds a need into another issue,
// and grants a task that needs another issue's work, only while no process below 25 serves.
//
// Activation records the deployment owner's proof that earlier processes have stopped or been
// fenced. A missing or expired registration cannot supply that proof. Once activation commits,
// the registry refuses incompatible starts even if every cross-issue need is later removed.
const qualifiedNeedReaderFloor = 25

var taskNeedsFleetBehindRefusal = apicode.Refusal{Condition: apicode.TaskNeedsFleetUnshared, Code: apicode.TaskTakeFleetBehind}

func qualifiedNeedFleetSharesGraph(ctx context.Context, tx pgx.Tx) (bool, error) {
	var shares bool
	if err := tx.QueryRow(ctx, `select public.qualified_need_fleet_shares_graph($1)`, processes.PruneAge.Seconds()).Scan(&shares); err != nil {
		return false, fmt.Errorf("read whether every Dispatch process serving checks plan needs and issue links as one graph: %w", err)
	}
	return shares, nil
}

func qualifiedNeedActivationMissing() string {
	return fmt.Sprintf("the deployment has not confirmed that every Dispatch process serving this database runs block schema %d or later",
		qualifiedNeedReaderFloor)
}

// requireFleetSharesTaskNeeds refuses a take of a task that needs another issue's work while a
// process below the floor serves: a new grant, which binds that work's results
// (TaskWorkflow.DependencyInputs), and an outside grant that Take authorizes again. An exact local
// retry of a grant is not refused. It takes no dependency lock, and
// TestQualifiedTaskDependencyUsesOriginalAttempt requires that such a take does not wait on it: a
// take holds the owner locks, which a dependency write takes after the dependency locks, and the
// need it reads is stored, so the reader floor already refuses every registration below the floor.
// The refusal is a 503, so the daemon keeps its take request and sends it again; a 409 would end
// that request (the daemon's RefuseTaskTake).
func requireFleetSharesTaskNeeds(ctx context.Context, tx pgx.Tx, issue string, task workflowstore.PlanTask) error {
	if !slices.ContainsFunc(task.QualifiedNeeds, func(need workflowstore.TaskNeed) bool { return need.Issue != issue }) {
		return nil
	}
	shares, err := qualifiedNeedFleetSharesGraph(ctx, tx)
	if err != nil || shares {
		return err
	}
	return core.Errorf(apicode.TaskTakeFleetBehind,
		"task %s needs work of another issue; %s; send the same take again later",
		task.ID, qualifiedNeedActivationMissing())
}
