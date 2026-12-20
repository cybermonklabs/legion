package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// storedHeadlessApproval is the SQL test of a stored decision column that readStoredDecision reads
// as set aside: a person's approval with no head.
func storedHeadlessApproval(column string) string {
	return "(" + column + ` @> '{"state": "approved", "person": true}'::jsonb and not ` + column + ` ? 'head')`
}

// dueReviewRows is the from and where of the reads of due technical reviews, with the project as
// $1, the reviewer's role as $2 and the latest completion as $3.
// Each task selects its own latest reviewer row using its stored runs' entries. It reads no phase
// of the issue, which names the least finished task of a plan of several, so a reviewer's step of
// a join, which runs in testing beside the tester's, is read as one in reviewing is: the workflow
// reads each row's task where that task stands (workflow's expireDeferredReviews), and clears the
// wait of a task outside its review or of an issue outside the workflow. The row of a task held or
// stopped at the issue's generation is left out, its wait kept until the task runs again: the
// release of a hold puts the task back at its review, where the wait is of that review, and the
// expiry that reads a task started again at another step clears it. So the entry sweep's gate
// (HasDeferredReviewRows, and the workflow's HasDeferredReviewDue over DeferredReviewRows) runs no
// sweep for a wait no sweep can end while the hold stands.
// A completed row is due too where it, or a pull request of its issue, holds a person's approval
// stored with no head (storedHeadlessApproval): the sweep writes each such decision as the record
// reads it, which ends the match, and tells the round once (workflow's tellSetAsideRound).
var dueReviewRows = builtSQL(` from (select distinct on (issue, step_task) * from phases
	where issue in (select member.key from issues member
		where member.project = $1
		and not exists (select 1 from issues root where root.key = member.tree and root.linger_until is not null))
	and role = $2 order by issue, step_task, ` + rowNowOrder("phases") + `) phases
	where completed_at <= $3 and (decision ? 'deferredStuck' or ` + storedHeadlessApproval("decision") + `
		or exists (select 1 from pull_requests where pull_requests.issue = phases.issue and ` + storedHeadlessApproval("pull_requests.review_decision") + `))
	and not exists (select 1 from issues member join plan_tasks t on t.issue = member.key and t.generation = member.generation
		where member.key = phases.issue and t.task = phases.step_task and t.state in ('held', 'stopped'))`)

func (s *Postgres) HasDeferredReviewRows(ctx context.Context, tx pgx.Tx, project string, completedBy time.Time) (bool, error) {
	var due bool
	if err := tx.QueryRow(ctx, `select exists(select 1`+string(dueReviewRows)+`)`,
		project, claim.RoleReviewer, completedBy).Scan(&due); err != nil {
		return false, fmt.Errorf("check for due technical reviews: %w", err)
	}
	return due, nil
}

func (s *Postgres) DeferredReviewRows(ctx context.Context, tx pgx.Tx, project string, completedBy time.Time) ([]PhaseRow, error) {
	rows, err := tx.Query(ctx, `select `+phaseColumns+string(dueReviewRows)+` order by issue, step_task`, project, claim.RoleReviewer, completedBy)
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

// StoredHeadlessApprovalPullRequests is each pull request of issue whose review decision is a
// person's approval stored with no head (storedHeadlessApproval), in repository and number order.
func (s *Postgres) StoredHeadlessApprovalPullRequests(ctx context.Context, tx pgx.Tx, issue string) ([]PullRequest, error) {
	describe := "read the pull requests of " + issue + " that hold a person's approval stored with no head"
	rows, err := tx.Query(ctx, "select "+pullRequestColumns+" from pull_requests where issue = $1 and "+
		storedHeadlessApproval("review_decision")+" order by repo, number", issue)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	scanned, err := collectPullRequestRows(rows, describe, "StoredHeadlessApprovalPullRequests")
	if err != nil {
		return nil, err
	}
	held := make([]PullRequest, 0, len(scanned))
	for _, row := range scanned {
		held = append(held, row.PullRequest)
	}
	return held, nil
}
