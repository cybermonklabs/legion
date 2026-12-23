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
// pull request Number of Repo at Head, a full commit ID, which takes precedence at launch
// (the daemon's recordedReviewPR). Generation is the issue's generation when the architect's
// authority was read, TreeGeneration is its tree's run (the root's Issue.TreeRun), and
// OwnPullRequest is the number of the issue's own pull request read by the write (0 for none).
// AssignedBy and AssignedAt name the architect's claim and the time it assigned the review.
// The table review_assignments (migration 20261213104702) holds one row for each issue, so a new
// assignment replaces the issue's last one (PutReviewAssignment). Submitting the assigned review
// deletes that assignment (CompleteReviewAssignment). The write records nothing where Issue left
// Generation or its tree left TreeGeneration, the read answers none once either has, and each
// clear of a generation that covers the issue deletes it (clearReviewAssignments).
// The launch reads the assignment only while the issue's own pull request is still
// OwnPullRequest (the daemon's recordedReviewPR).
type ReviewAssignment struct {
	Issue          string
	Generation     uint64
	TreeGeneration uint64
	OwnPullRequest int
	Repo           string
	Number         int
	Head           string
	AssignedBy     string
	AssignedAt     time.Time
}

// ErrReviewAssignmentStale is an assignment whose issue no longer stands at the generation it was
// authorized at (ReviewAssignment.Generation), or whose tree no longer runs the run it was
// authorized in (ReviewAssignment.TreeGeneration), which PutReviewAssignment records nothing for.
var ErrReviewAssignmentStale = errors.New("the issue left the generation, or its tree the run, the assignment was authorized at")

// PullRequest is the assignment as the pull request a reviewer's launch reads its commits from:
// Repo's pull request Number at Head, of Issue.
func (a ReviewAssignment) PullRequest() PullRequest {
	return PullRequest{Issue: a.Issue, Repo: a.Repo, Number: a.Number, HeadSHA: a.Head}
}

func (s *Postgres) PutReviewAssignment(ctx context.Context, tx pgx.Tx, assigned ReviewAssignment) error {
	switch {
	case assigned.Issue == "":
		return errors.New("record a review assignment: it names the issue whose reviewer it assigns")
	case strings.TrimSpace(assigned.Repo) == "" || assigned.Number <= 0 || assigned.OwnPullRequest < 0:
		return fmt.Errorf("record the review assignment of %s: it names no pull request of a repository", assigned.Issue)
	case !reviewround.IsHead(assigned.Head):
		return fmt.Errorf("record the review assignment of %s: head %q is no full commit ID", assigned.Issue, assigned.Head)
	case strings.TrimSpace(assigned.AssignedBy) == "" || assigned.AssignedAt.IsZero():
		return fmt.Errorf("record the review assignment of %s: it names the architect that assigned it and when", assigned.Issue)
	}
	// The issue's row and its tree root's are read for share, so a write that moves the issue's
	// generation or the tree's run waits for this one or this one for it, and the insert writes a
	// row only while the issue stands at the generation and its tree at the run.
	tag, err := tx.Exec(ctx, `insert into review_assignments (issue, generation, tree_generation, own_pull_request, repo, number, head, assigned_by, assigned_at)
		select $1, $2, $3, $4, $5, $6, $7, $8, $9 from issues i join issues r on r.key = i.tree
		where i.key = $1 and i.generation = $2 and r.tree_generation = $3 for share of i, r
		on conflict (issue) do update set generation = excluded.generation, tree_generation = excluded.tree_generation,
			own_pull_request = excluded.own_pull_request, repo = excluded.repo, number = excluded.number,
			head = excluded.head, assigned_by = excluded.assigned_by, assigned_at = excluded.assigned_at`,
		assigned.Issue, int64(assigned.Generation), int64(assigned.TreeGeneration), assigned.OwnPullRequest, assigned.Repo, assigned.Number,
		assigned.Head, assigned.AssignedBy, assigned.AssignedAt.UTC())
	if err != nil {
		return fmt.Errorf("record the review assignment of %s: %w", assigned.Issue, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("record the review assignment of %s at generation %d of tree run %d: %w", assigned.Issue, assigned.Generation,
			assigned.TreeGeneration, ErrReviewAssignmentStale)
	}
	return nil
}

// CompleteReviewAssignment removes exactly the assignment that the confirmed review fulfilled.
// A replacement recorded while GitHub answered the review is left in place.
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

// ReviewAssignmentOf reads issue's assignment, nil where it holds none or where the issue or its
// tree has left the generation or run that the architect assigned it in.
func (s *Postgres) ReviewAssignmentOf(ctx context.Context, tx pgx.Tx, issue string) (*ReviewAssignment, error) {
	assigned := ReviewAssignment{Issue: issue}
	var generation, treeGeneration int64
	err := tx.QueryRow(ctx, `select a.generation, a.tree_generation, a.own_pull_request, a.repo, a.number, a.head, a.assigned_by, a.assigned_at
		from review_assignments a
		join issues i on i.key = a.issue and i.generation = a.generation
		join issues r on r.key = i.tree and r.tree_generation = a.tree_generation
		where a.issue = $1`, issue).
		Scan(&generation, &treeGeneration, &assigned.OwnPullRequest, &assigned.Repo, &assigned.Number, &assigned.Head, &assigned.AssignedBy, &assigned.AssignedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the review assignment of %s: %w", issue, err)
	}
	assigned.Generation, assigned.TreeGeneration, assigned.AssignedAt = uint64(generation), uint64(treeGeneration), assigned.AssignedAt.UTC()
	return &assigned, nil
}

// ActiveReviewAssignment reads the assignment that can supply the built-in reviewer's head.
// An assignment beside an earlier issue pull request must not take precedence in a later round.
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
