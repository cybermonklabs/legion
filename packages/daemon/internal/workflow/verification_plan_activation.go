package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// queueVerificationBranchesRead queues the read of the issue's newest person-approved Verification
// version (record.VerificationBranchesRead) when tasks, the plan coming into force, hold a task that
// does not merge by itself, for tellNonMergingBranches to judge.
func (e *Engine) queueVerificationBranchesRead(ctx context.Context, tx pgx.Tx, issue string, tasks []plan.Task) error {
	if len(tasks) < 2 || len(plan.Merging(tasks)) == len(tasks) {
		return nil
	}
	// Approval preparation and plan registration can each read before the other's write commits.
	return e.enqueue(ctx, tx, issue, record.VerificationBranchesRead{})
}
