package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const approvalYesOrNoVersion = 20261219012128

// 20261219012128 sets to no, once, each approval of a head its open pull request has left, unless a
// move read from the approved head to the head the pull request stands at is judged forward or is
// still owed: the release before let only such an approval stand, or held it on a read on its way.
// It writes the reviewer's phase row and a pull request's own decision alike, and leaves an
// approval of the current head, and every decision of a pull request that is not open, as it is.
func TestTheApprovalConversionSetsToNoOnlyAnApprovalOfALeftHeadNoMoveReadCarries(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, approvalYesOrNoVersion-1)
	forward, notForward := true, false
	cases := []struct {
		key      string
		head     string
		state    record.PullRequestState
		reads    []record.MoveRead
		linked   bool
		approved string
	}{
		{key: "LEGION-1", head: "h2", state: record.PullRequestOpen, approved: "h1"},
		{key: "LEGION-2", head: "h2", state: record.PullRequestOpen, approved: "h1", reads: []record.MoveRead{{Before: "h1", SHA: "h2", Forward: &forward}}},
		{key: "LEGION-3", head: "h2", state: record.PullRequestOpen, approved: "h1", reads: []record.MoveRead{{Before: "h1", SHA: "h2"}}},
		{key: "LEGION-4", head: "h2", state: record.PullRequestOpen, approved: "h1", reads: []record.MoveRead{{Before: "h1", SHA: "h2", Forward: &notForward}}},
		{key: "LEGION-5", head: "h2", state: record.PullRequestOpen, approved: "h2"},
		{key: "LEGION-6", head: "h2", state: record.PullRequestMerged, approved: "h1"},
		{key: "LEGION-7", head: "h2", state: record.PullRequestOpen, approved: "h1", linked: true},
	}
	if err := Transact(context.Background(), store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		for at, tc := range cases {
			if _, err := tx.Exec(ctx, `insert into issues (key, project, tree, repo, github_repo, default_branch, title, phase, generation,
				status, rank, last_dispatch_seq) values ($1, 'LEGION', $1, 'acme/widgets', 'acme/widgets', 'main', $1, 'merging', 1, 'retro', 'U', 1)`,
				tc.key); err != nil {
				return err
			}
			decision := &record.ReviewDecision{State: "approved", Head: tc.approved, ReviewID: int64(10 + at)}
			pr := record.PullRequest{State: tc.state, Issue: tc.key, Repo: "acme/widgets", Number: 42 + at, Branch: "legion/" + tc.key,
				HeadSHA: tc.head, Failing: []string{}, MoveReads: tc.reads}
			if tc.linked {
				pr.ReviewDecision = decision
			} else if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: tc.key, Role: claim.RoleReviewer,
				Claim: claim.Token("tok-" + tc.key), Decision: decision}); err != nil {
				return err
			}
			if err := records.PutPullRequest(ctx, tx, pr); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the approvals: %v", err)
	}

	migrateThrough(t, store, approvalYesOrNoVersion)
	rows := `select issue || ' ' || coalesce(decision->>'endedReason', '') from phases where role = 'reviewer' order by issue`
	want := []string{
		"LEGION-1 it approves h1, not the head h2",
		"LEGION-2 ",
		"LEGION-3 ",
		"LEGION-4 it approves h1, not the head h2",
		"LEGION-5 ",
		"LEGION-6 ",
	}
	if got := rowsAsText(t, store, rows); !slices.Equal(got, want) {
		t.Fatalf("the reviewers' approvals after the migration = %q, want %q", got, want)
	}
	if got, want := rowsAsText(t, store, `select issue || ' ' || coalesce(review_decision->>'endedReason', '') from pull_requests where review_decision is not null order by issue`),
		[]string{"LEGION-7 it approves h1, not the head h2"}; !slices.Equal(got, want) {
		t.Fatalf("the pull request's own approval after the migration = %q, want %q", got, want)
	}
}
