package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// dueReviewRows is the from and where of the reads of due technical reviews, with the project as
// $1, the reviewer's role as $2 and the latest completion as $3: of each reviewing issue, the
// reviewer's latest row in each task (TaskRowOf's rule, by phaseRowNowOrder within the task; a run
// with no plan rows keeps one row, of no task), so a review round waits on its own task's reviewer
// row whatever another task's reviewer step started since.
const dueReviewRows = ` from (select distinct on (issue, step_task) * from phases
	where issue in (select member.key from issues member
		where member.project = $1 and member.phase = 'reviewing'
		and not exists (select 1 from issues root where root.key = member.tree and root.linger_until is not null))
	and role = $2 order by issue, step_task, ` + phaseRowNowOrder + `) phases
	where completed_at <= $3 and decision ? 'deferredStuck'`

func (s *Postgres) HasDeferredReviewRows(ctx context.Context, tx pgx.Tx, project string, completedBy time.Time) (bool, error) {
	var due bool
	if err := tx.QueryRow(ctx, `select exists(select 1`+dueReviewRows+`)`,
		project, claim.RoleReviewer, completedBy).Scan(&due); err != nil {
		return false, fmt.Errorf("check for due technical reviews: %w", err)
	}
	return due, nil
}

func (s *Postgres) DeferredReviewRows(ctx context.Context, tx pgx.Tx, project string, completedBy time.Time) ([]PhaseRow, error) {
	rows, err := tx.Query(ctx, `select `+phaseColumns+dueReviewRows+` order by issue, step_task`, project, claim.RoleReviewer, completedBy)
	if err != nil {
		return nil, fmt.Errorf("list due technical reviews: %w", err)
	}
	defer rows.Close()
	var due []PhaseRow
	for rows.Next() {
		row, err := scanPhase(rows)
		if err != nil {
			return nil, fmt.Errorf("read a due technical review: %w", err)
		}
		due = append(due, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list due technical reviews: %w", err)
	}
	return due, nil
}
