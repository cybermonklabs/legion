package record

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// ReviewAssignment is the pull request an architect of Issue's tree assigned Issue's reviewer:
// pull request Number of Repo at Head, a full commit ID, which Issue's reviewer launches on where
// Issue records no pull request of its own (the daemon's recordedReviewPR). AssignedBy is the claim
// of the architect that wrote it and AssignedAt when. The table review_assignments (migration
// 20261213104702) holds one row for each issue, so a new assignment replaces the issue's last one
// (PutReviewAssignment), and each clear of a generation that covers the issue deletes it
// (runStatements): an assignment is of the run it was written in.
type ReviewAssignment struct {
	Issue      string
	Repo       string
	Number     int
	Head       string
	AssignedBy string
	AssignedAt time.Time
}

// PullRequest is the assignment as the pull request a reviewer's launch reads its commits from:
// Repo's pull request Number at Head, of Issue.
func (a ReviewAssignment) PullRequest() PullRequest {
	return PullRequest{Issue: a.Issue, Repo: a.Repo, Number: a.Number, HeadSHA: a.Head}
}

func (s *Postgres) PutReviewAssignment(ctx context.Context, tx pgx.Tx, assigned ReviewAssignment) error {
	switch {
	case assigned.Issue == "":
		return errors.New("record a review assignment: it names the issue whose reviewer it assigns")
	case strings.TrimSpace(assigned.Repo) == "" || assigned.Number <= 0:
		return fmt.Errorf("record the review assignment of %s: it names no pull request of a repository", assigned.Issue)
	case !reviewround.IsHead(assigned.Head):
		return fmt.Errorf("record the review assignment of %s: head %q is no full commit ID", assigned.Issue, assigned.Head)
	case strings.TrimSpace(assigned.AssignedBy) == "" || assigned.AssignedAt.IsZero():
		return fmt.Errorf("record the review assignment of %s: it names the architect that assigned it and when", assigned.Issue)
	}
	if _, err := tx.Exec(ctx, `insert into review_assignments (issue, repo, number, head, assigned_by, assigned_at)
		values ($1, $2, $3, $4, $5, $6)
		on conflict (issue) do update set repo = excluded.repo, number = excluded.number, head = excluded.head,
			assigned_by = excluded.assigned_by, assigned_at = excluded.assigned_at`,
		assigned.Issue, assigned.Repo, assigned.Number, assigned.Head, assigned.AssignedBy, assigned.AssignedAt.UTC()); err != nil {
		return fmt.Errorf("record the review assignment of %s: %w", assigned.Issue, err)
	}
	return nil
}

func (s *Postgres) ReviewAssignmentOf(ctx context.Context, tx pgx.Tx, issue string) (*ReviewAssignment, error) {
	assigned := ReviewAssignment{Issue: issue}
	err := tx.QueryRow(ctx, `select repo, number, head, assigned_by, assigned_at from review_assignments where issue = $1`, issue).
		Scan(&assigned.Repo, &assigned.Number, &assigned.Head, &assigned.AssignedBy, &assigned.AssignedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the review assignment of %s: %w", issue, err)
	}
	assigned.AssignedAt = assigned.AssignedAt.UTC()
	return &assigned, nil
}
