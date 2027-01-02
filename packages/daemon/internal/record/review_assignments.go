package record

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
)

type ReviewAssignment struct {
	Issue           string
	Generation      uint64
	TreeGeneration  uint64
	OwnPullRequest  int
	Repo            string
	Number          int
	Head            string
	AssignedBy      string
	AssignedAt      time.Time
	RepositoryNode  string
	PullRequestNode string
}

var ErrReviewAssignmentStale = errors.New("the issue left the generation, or its tree the run, the assignment was authorized at")

func (a ReviewAssignment) PullRequest() PullRequest {
	return PullRequest{Issue: a.Issue, Repo: a.Repo, Number: a.Number, HeadSHA: a.Head}
}

// SameAssignment compares the complete identity of a retained review assignment.
func (a ReviewAssignment) SameAssignment(b ReviewAssignment) bool {
	return a.Issue == b.Issue && a.Generation == b.Generation && a.TreeGeneration == b.TreeGeneration &&
		a.OwnPullRequest == b.OwnPullRequest && a.Repo == b.Repo && a.Number == b.Number && a.Head == b.Head &&
		a.AssignedBy == b.AssignedBy && a.AssignedAt.Equal(b.AssignedAt)
}

func (s *Postgres) PutReviewAssignment(ctx context.Context, tx pgx.Tx, assigned ReviewAssignment) error {
	switch {
	case assigned.Issue == "":
		return errors.New("record a review assignment: it names the issue whose reviewer it assigns")
	case strings.TrimSpace(assigned.Repo) == "" || assigned.Number <= 0 || assigned.OwnPullRequest < 0:
		return fmt.Errorf("record the review assignment of %s: it names no pull request of a repository", assigned.Issue)
	case !commitid.Valid(assigned.Head):
		return fmt.Errorf("record the review assignment of %s: head %q is no full commit ID", assigned.Issue, assigned.Head)
	case strings.TrimSpace(assigned.AssignedBy) == "" || assigned.AssignedAt.IsZero():
		return fmt.Errorf("record the review assignment of %s: it names the architect that assigned it and when", assigned.Issue)
	}
	err := tx.QueryRow(ctx, `insert into review_assignments (issue, generation, tree_generation, own_pull_request, repo, number, head, assigned_by, assigned_at)
		select $1, $2, $3, $4, $5, $6, $7, $8,
			greatest($9::timestamptz, (i.retained_review_assignment_history->>'lastAssignedAt')::timestamptz + interval '1 microsecond')
		from issues i join issues r on r.key = i.tree
		where i.key = $1 and i.generation = $2 and r.tree_generation = $3 for share of i, r
		on conflict (issue) do update set generation = excluded.generation, tree_generation = excluded.tree_generation,
			own_pull_request = excluded.own_pull_request, repo = excluded.repo, number = excluded.number,
			head = excluded.head, assigned_by = excluded.assigned_by, assigned_at = excluded.assigned_at
		returning assigned_at`,
		assigned.Issue, int64(assigned.Generation), int64(assigned.TreeGeneration), assigned.OwnPullRequest, assigned.Repo, assigned.Number,
		assigned.Head, assigned.AssignedBy, assigned.AssignedAt.UTC()).Scan(&assigned.AssignedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("record the review assignment of %s at generation %d of tree run %d: %w", assigned.Issue, assigned.Generation,
			assigned.TreeGeneration, ErrReviewAssignmentStale)
	}
	if err != nil {
		return fmt.Errorf("record the review assignment of %s: %w", assigned.Issue, err)
	}
	assigned.AssignedAt = assigned.AssignedAt.UTC()
	_, err = tx.Exec(ctx, `update issues
		set retained_review_assignment_history = retained_review_assignment_history || jsonb_build_object(
			'lastAssignedAt', $3::timestamptz,
			$2::bigint::text || ':' || extract(epoch from $3::timestamptz)::text, $4::jsonb)
		where key = $1`, assigned.Issue, int64(assigned.Generation), assigned.AssignedAt, assigned)
	if err != nil {
		return fmt.Errorf("keep the review assignment of %s: %w", assigned.Issue, err)
	}
	return nil
}

func (s *Postgres) CompleteReviewAssignment(ctx context.Context, tx pgx.Tx, assigned ReviewAssignment) error {
	_, err := tx.Exec(ctx, `delete from review_assignments
		where issue = $1 and generation = $2 and tree_generation = $3 and own_pull_request = $4
		  and repo = $5 and number = $6 and head = $7 and assigned_by = $8 and assigned_at = $9`,
		assigned.Issue, int64(assigned.Generation), int64(assigned.TreeGeneration), assigned.OwnPullRequest,
		assigned.Repo, assigned.Number, assigned.Head, assigned.AssignedBy, assigned.AssignedAt)
	if err != nil {
		return fmt.Errorf("complete the review assignment of %s: %w", assigned.Issue, err)
	}
	return nil
}

func (s *Postgres) ReviewAssignmentOf(ctx context.Context, tx pgx.Tx, issue string) (*ReviewAssignment, error) {
	assigned := ReviewAssignment{Issue: issue}
	var generation, treeGeneration int64
	var historical *ReviewAssignment
	err := tx.QueryRow(ctx, `select a.generation, a.tree_generation, a.own_pull_request, a.repo, a.number, a.head, a.assigned_by, a.assigned_at,
			i.retained_review_assignment_history -> (a.generation::text || ':' || extract(epoch from a.assigned_at)::text)
		from review_assignments a
		join issues i on i.key = a.issue and i.generation = a.generation
		join issues r on r.key = i.tree and r.tree_generation = a.tree_generation
		where a.issue = $1`, issue).
		Scan(&generation, &treeGeneration, &assigned.OwnPullRequest, &assigned.Repo, &assigned.Number, &assigned.Head, &assigned.AssignedBy, &assigned.AssignedAt, &historical)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the review assignment of %s: %w", issue, err)
	}
	assigned.Generation, assigned.TreeGeneration, assigned.AssignedAt = uint64(generation), uint64(treeGeneration), assigned.AssignedAt.UTC()
	if historical != nil && assigned.SameAssignment(*historical) {
		assigned.RepositoryNode, assigned.PullRequestNode = historical.RepositoryNode, historical.PullRequestNode
	}
	return &assigned, nil
}

func ActiveReviewAssignment(ctx context.Context, records Store, tx pgx.Tx, issue string) (*ReviewAssignment, error) {
	own, err := records.MergePullRequestRow(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	assigned, err := records.ReviewAssignmentOf(ctx, tx, issue)
	if err != nil || assigned == nil {
		return nil, err
	}
	ownNumber := 0
	if own != nil {
		ownNumber = own.Number
	}
	if assigned.OwnPullRequest != ownNumber {
		return nil, nil
	}
	return assigned, nil
}
