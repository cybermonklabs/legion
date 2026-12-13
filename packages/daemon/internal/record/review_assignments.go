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
// pull request Number of Repo at Head, a full commit ID, which Issue's reviewer launches on while
// Issue records no open pull request of its own (the daemon's recordedReviewPR). Generation is
// Issue's generation the architect's authority was read at, AssignedBy the claim of that architect
// and AssignedAt when it wrote it. The table review_assignments (migration 20261213104702) holds
// one row for each issue, so a new assignment replaces the issue's last one (PutReviewAssignment).
// An assignment is of the run it was written in: the write records nothing where Issue left
// Generation, the read answers none once it has, and each clear of a generation that covers the
// issue deletes it (clearReviewAssignments).
type ReviewAssignment struct {
	Issue      string
	Generation uint64
	Repo       string
	Number     int
	Head       string
	AssignedBy string
	AssignedAt time.Time
}

// ErrReviewAssignmentStale is an assignment whose issue no longer stands at the generation it was
// authorized at (ReviewAssignment.Generation), which PutReviewAssignment records nothing for.
var ErrReviewAssignmentStale = errors.New("the issue left the generation the assignment was authorized at")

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
	// The issue's row is read for share, so a write that moves its generation waits for this one or
	// this one for it, and the insert writes a row only while the issue stands at the generation.
	tag, err := tx.Exec(ctx, `insert into review_assignments (issue, generation, repo, number, head, assigned_by, assigned_at)
		select $1, $2, $3, $4, $5, $6, $7 from issues where key = $1 and generation = $2 for share
		on conflict (issue) do update set generation = excluded.generation, repo = excluded.repo, number = excluded.number,
			head = excluded.head, assigned_by = excluded.assigned_by, assigned_at = excluded.assigned_at`,
		assigned.Issue, int64(assigned.Generation), assigned.Repo, assigned.Number, assigned.Head, assigned.AssignedBy, assigned.AssignedAt.UTC())
	if err != nil {
		return fmt.Errorf("record the review assignment of %s: %w", assigned.Issue, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("record the review assignment of %s at generation %d: %w", assigned.Issue, assigned.Generation, ErrReviewAssignmentStale)
	}
	return nil
}

// ReviewAssignmentOf reads issue's assignment, nil where it holds none, where the issue left the
// generation the assignment was authorized at, and where a record names its pull request, an
// issue's own (pull_requests) or an issue's link (pull_request_links): that pull request's review
// is its issue's, as the assignment route refuses it when it writes.
func (s *Postgres) ReviewAssignmentOf(ctx context.Context, tx pgx.Tx, issue string) (*ReviewAssignment, error) {
	assigned := ReviewAssignment{Issue: issue}
	var generation int64
	err := tx.QueryRow(ctx, `select a.generation, a.repo, a.number, a.head, a.assigned_by, a.assigned_at from review_assignments a
		join issues i on i.key = a.issue and i.generation = a.generation
		where a.issue = $1
			and not exists (select 1 from pull_requests p where lower(p.repo) = lower(a.repo) and p.number = a.number)
			and not exists (select 1 from pull_request_links l where lower(l.repo) = lower(a.repo) and l.number = a.number)`, issue).
		Scan(&generation, &assigned.Repo, &assigned.Number, &assigned.Head, &assigned.AssignedBy, &assigned.AssignedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the review assignment of %s: %w", issue, err)
	}
	assigned.Generation, assigned.AssignedAt = uint64(generation), assigned.AssignedAt.UTC()
	return &assigned, nil
}
