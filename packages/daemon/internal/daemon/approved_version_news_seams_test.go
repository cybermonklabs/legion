//go:build e2e

package daemon

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// recordTaskAt moves the task of issue's run that merges (record.StoredPlan.MergingTask), the one
// task of the plans these proofs give, to the place that stands in issue.Phase, as the
// workflow's own move does (workflow's moveTask), for a record a test writes in a phase by hand:
// issues.phase and the task's place are two records of where the issue stands, and every later
// write of the issue (workflow.Engine.WriteIssue) refuses a record in which they disagree. The task
// runs at the step that runs as the phase, at its retro or at its merge, and waits at no act at
// admitted. A run with no plan rows has only its phase. It, seedTransact,
// versionNewsPluginContract, seedLineRole and seedIssueAt are seams of the approved-version-news
// driver that its control supplies on an older base (scripts/e2e/approved-version-news.sh,
// control_compat). The first four live here. seedIssueAt lives in seed_at_test.go. The control
// copies neither file.
func recordTaskAt(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue) error {
	stored, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return err
	}
	merging, _ := stored.MergingTask()
	task, ok := stored.TaskOf(merging)
	if !ok {
		return fmt.Errorf("the plan of %s at generation %d holds no one task that merges", issue.Key, issue.Generation)
	}
	place, state := record.TaskPlace{}, record.TaskRunning
	switch issue.Phase {
	case phase.Admitted:
		state = record.TaskWaiting
	case phase.Retro:
		place.Kind = record.PlaceRetro
	case phase.Merging:
		place.Kind = record.PlaceMerge
	default:
		steps := stored.Steps[task.Task]
		at := slices.IndexFunc(steps, func(step record.PlanStep) bool { return planwords.RunsAs(step.Role) == issue.Phase })
		if at < 0 {
			return fmt.Errorf("the task %s of %s runs no step as %s", task.Task, issue.Key, issue.Phase)
		}
		place = record.TaskPlace{Kind: record.PlaceStep, Position: steps[at].Position}
	}
	return records.MoveTask(ctx, tx, task.ID, place, state)
}

// seedTransact runs write in one transaction on pool whose commit runs the hooks its writes
// register (store.Transact), as a fact the daemon applies writes them: the approved-version-news
// seed takes its transaction here (recordTaskAt says why it is a seam).
func seedTransact(ctx context.Context, pool *store.Pool, write func(ctx context.Context, tx pgx.Tx) error) error {
	return store.Transact(ctx, pool, write)
}

// versionNewsPluginContract is the contract the approved-version-news driver's claims register
// with, this daemon's own. Since dispatch://INFRA-1569 the registry gives it
// (api.DaemonAPIVersion()), where an older base declares it as a constant, so it is a seam of
// that driver too (recordTaskAt says why it lives here).
func versionNewsPluginContract() int { return api.DaemonAPIVersion() }

// seedLineRole is the role the approved-version-news seed starts as a member's phase worker in p,
// the role that works p on the line of the task default (recordtest.LineRole). An older base reads
// it from the phase alone and has no recordtest package, so it is a seam of that driver too
// (recordTaskAt says why it lives here).
func seedLineRole(p phase.Phase) claim.Role { return recordtest.LineRole(p) }
