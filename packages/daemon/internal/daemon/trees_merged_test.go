package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// seedMergeTreePullRequest records issue's pull request number on its issue branch, based on base,
// in state, with its stacked check wait on stackedBase where that is not empty.
func seedMergeTreePullRequest(t *testing.T, pool *store.Pool, issue string, number int, base, state, stackedBase string) {
	t.Helper()
	head := "aaaa" + issue
	if _, err := pool.Exec(context.Background(), `insert into pull_requests (issue, repo, number, branch, base, head_sha, head_updated_at,
		failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state, mergeability, merge_sha,
		stacked_check_base, stacked_check_after)
		values ($1, 'acme/widgets', $2, $3, $4, $5, now() - interval '1 hour', '[]', 0, 0, '[]', 1, '', '', $6, 'MERGEABLE', '',
		$7, case when $7 = '' then null else now() - interval '1 hour' end)`,
		issue, number, claim.IssueBranch(issue), base, head, state, stackedBase); err != nil {
		t.Fatalf("record %s's pull request #%d: %v", issue, number, err)
	}
}

// A merge takes the trees of the pull requests its reads touch, read inside its transaction
// before its take (treelock.ForMergedPullRequest, INFRA-6726's architect,
// dispatch://INFRA-9065/comment/0b68d6ed-bfdf-4da9-bfa5-509a0bb6c782): its own pull request's
// tree; the trees of the open pull requests based on its branch, which workflow's tellBaseMerged
// tells of the merge; the trees of the pull requests whose stacked check waits on its branch,
// which openStackedChecks reads; and the trees of the pull requests whose branch is its base, which
// a merge into another issue's branch reads (stackedMergePath). Its reads of the pull requests on
// its branch are allowed under its scope's base (treelock.ProjectReadOfBase). So the merge of
// tree A's pull request, with B's open pull request based on A's branch and C's merged pull
// request waiting on it, commits on its first attempt, shared, holding A's, B's and C's keys and no
// other, with no fallback, and tells B of the merge. The control is the merge's own tree alone
// (treelock.ForPullRequests): tellBaseMerged's read is refused (needs exclusive), the merge runs
// again exclusive, and the test fails on its fallback and its takes.
func TestAMergeRunsOnTheTreesOfThePullRequestsItsReadsTouch(t *testing.T) {
	// Not parallel: treelock.UseHooks and the default logger are the process's.
	const a, b, c, d = "CAPTURE-1", "CAPTURE-2", "CAPTURE-3", "CAPTURE-4"
	pool := isolatedOutboxPool(t)
	w := guardRuntime(t, pool)
	for _, tree := range []string{a, b, c, d} {
		seedLiveTree(t, pool, tree)
		seedTickMirror(t, pool, tree, "in_progress", 1)
	}
	seedMergeTreePullRequest(t, pool, a, 1, "main", "open", "")
	seedMergeTreePullRequest(t, pool, b, 2, claim.IssueBranch(a), "open", "")
	seedMergeTreePullRequest(t, pool, c, 3, claim.IssueBranch(a), "merged", claim.IssueBranch(a))
	// D's pull request is based on main, which the merge reads nothing of: its key is not taken.
	seedMergeTreePullRequest(t, pool, d, 4, "main", "open", "")
	takes := &takeRecord{}
	useTakeHolds(t, takes.hook)
	fallbacks := fallbackLines(t)
	merged := intake.PullRequestMerged{Repo: "acme/widgets", Number: 1, MergeSHA: "m1", HeadSHA: "aaaa" + a, Base: "main", MergedAt: time.Now().UTC()}
	if _, err := intake.ApplyFact(markHold(context.Background(), "merge"), w.pool, "github", "merged-1", merged, w.handlers...); err != nil {
		t.Fatalf("apply the merge: %v", err)
	}
	if got := fallbacks(); len(got) != 0 {
		t.Fatalf("the merge fell back %v, want it committed on its first, shared attempt", got)
	}
	if got, want := takes.of("merge"), []string{"trees [" + a + " " + b + " " + c + "]"}; !slices.Equal(got, want) {
		t.Fatalf("the merge took %v, want %v: its own tree and the trees its reads touch, and no other", got, want)
	}
	var state string
	if err := pool.QueryRow(context.Background(), `select state from pull_requests where number = 1`).Scan(&state); err != nil || state != "merged" {
		t.Fatalf("pull request #1 is %q (%v), want merged", state, err)
	}
	var told int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and payload->>'kind' = 'base-merged'`, b).Scan(&told); err != nil {
		t.Fatalf("read %s's notices: %v", b, err)
	}
	if told != 1 {
		t.Fatalf("%s holds %d base-merged notices, want the one the merge of its base wrote", b, told)
	}
}
