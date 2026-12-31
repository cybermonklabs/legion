package workflow

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

type VersionCarry struct {
	from     uint64
	unmerged []string
}

func (e *Engine) pendingVersion(ctx context.Context, tx pgx.Tx, issue record.Issue) (*VersionCarry, error) {
	if issue.OwnState != record.IssueVerifying {
		return nil, nil
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return nil, err
	}
	if !holdsWaitingTask(stored) {
		return nil, nil
	}
	carry := &VersionCarry{from: issue.Generation}
	for _, task := range stored.Tasks {
		if !task.State.StepsPassed() {
			continue
		}
		merged, err := e.ownPullRequestMerged(ctx, tx, issue, stored, task)
		if err != nil {
			return nil, err
		}
		if task.PassedHead == "" || !merged {
			carry.unmerged = append(carry.unmerged, task.Task)
		}
	}
	return carry, nil
}

func holdsWaitingTask(stored *record.StoredPlan) bool {
	return stored != nil && slices.ContainsFunc(stored.Tasks, func(task record.PlanTask) bool { return task.State == record.TaskWaiting })
}

func (e *Engine) carryVersion(ctx context.Context, tx pgx.Tx, key string, carry *VersionCarry, started *record.Issue) error {
	if carry == nil || started == nil {
		return nil
	}
	if err := e.store.CarryPlan(ctx, tx, key, carry.from, started.Generation, true); err != nil {
		return err
	}
	if err := e.store.MarkEndedUnmerged(ctx, tx, key, started.Generation, carry.unmerged); err != nil {
		return err
	}
	if err := e.store.CarryRunRules(ctx, tx, key, carry.from, started.Generation); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a next change carries the plan a version wrote while the issue stood in verifying", "issue", key,
		"generation", started.Generation, "from", carry.from, "ended_unmerged", carry.unmerged)
	return nil
}
