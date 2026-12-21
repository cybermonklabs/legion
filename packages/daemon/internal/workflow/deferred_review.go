package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// ConflictReviewer is the reviewer's own phases row for pr's task, as store holds it in tx, and
// false where that task's reviewer's step does not run where it stands (TaskScope.reviewOpen: in
// reviewing, or at a join whose reviewer's step runs) or the record holds no issue of pr. The task's
// scope (pullRequestScopeIn) selects the task whose branch pr is on, else the task that merges.
// taskReviewer reads the role's row where that task stands, as mergeability weighs the conflict
// it confirms. Every planned step, including one of a plan of one task, reads its own row; a run
// with no plan rows reads the role's row now.
func ConflictReviewer(ctx context.Context, store record.Store, tx pgx.Tx, pr record.PullRequest) (record.PhaseRow, bool, error) {
	issue, err := store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return record.PhaseRow{}, false, err
	}
	stored, err := store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return record.PhaseRow{}, false, err
	}
	s, err := pullRequestScopeIn(*issue, stored, pr)
	if err != nil {
		return record.PhaseRow{}, false, err
	}
	if !s.reviewOpen() {
		return record.PhaseRow{}, false, nil
	}
	rows, err := store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return record.PhaseRow{}, false, err
	}
	_, row := taskReviewer(s, rows)
	return row, true, nil
}
