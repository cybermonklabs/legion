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

// A link read that shows a merge of a pull request the record does not hold yet (an issue's link
// to a pull request first read when it has already merged) takes its issue's tree and the trees of
// the pull requests the merge reads, read before the take by the branch the read names, with no pull
// request the take must find recorded (intake.ScopeOf, treelock.MergedRef). So the read of tree A's
// link to its merged #9, unrecorded, with B's open pull request based on #9's branch, commits on its
// first attempt, shared, holding A's and B's keys and no fallback. The control is the merge's scope
// with its pull request ref (treelock.ForMergedPullRequest): the take finds #9 unrecorded (LGT03)
// and the read runs again exclusive.
func TestALinkReadOfAnUnrecordedMergedPullRequestRunsShared(t *testing.T) {
	// Not parallel: treelock.UseHooks and the default logger are the process's.
	const a, b = "CAPTURE-1", "CAPTURE-2"
	pool := isolatedOutboxPool(t)
	w := guardRuntime(t, pool)
	for _, tree := range []string{a, b} {
		seedLiveTree(t, pool, tree)
		seedTickMirror(t, pool, tree, "in_progress", 1)
	}
	seedMergeTreePullRequest(t, pool, b, 2, claim.IssueBranch(a), "open", "")
	takes := &takeRecord{}
	useTakeHolds(t, takes.hook)
	fallbacks := fallbackLines(t)
	read := intake.PullRequestLinkReadDone{Issue: a, Repo: "acme/widgets", Number: 9, State: "merged", HeadSHA: "aaaa" + a,
		HeadRepo: "acme/widgets", BaseRepo: "acme/widgets", Branch: claim.IssueBranch(a), Base: "main", MergeSHA: "m9",
		MergedAt: time.Now().UTC()}
	if _, err := intake.ApplyFact(markHold(context.Background(), "link-read"), w.pool, "github", "link-read-9", read, w.handlers...); err != nil {
		// The handlers' answer to this fixture is not judged: the test judges the scope.
		t.Logf("the link read: the handlers answered %v (not judged)", err)
	}
	if got := fallbacks(); len(got) != 0 {
		t.Fatalf("the link read fell back %v, want it committed on its first, shared attempt", got)
	}
	if got, want := takes.of("link-read"), []string{"trees [" + a + " " + b + "]"}; !slices.Equal(got, want) {
		t.Fatalf("the link read took %v, want %v: its issue's tree and the tree of the pull request based on #9's branch", got, want)
	}
}

// A push to an issue's branch writes each pull request recorded on that branch (workflow's
// pushedTo), and a pull request on an issue's branch can be another issue's, of another tree (one
// the other issue links). So the push holds the issue's tree and, read before the take, the trees of
// the pull requests recorded on the branch (intake.ScopeOf: OptionalHeads beside
// ForOwnIssueIfRecorded): the push to A's branch, on which B's #2 is recorded, commits on its first
// attempt holding A's and B's keys, with no fallback. The control is the issue's scope alone: the
// write of #2 is refused (LGT01, "put pull request acme/widgets#2 of CAPTURE-2") and the push runs
// again exclusive.
func TestAPushToAnIssuesBranchHoldsTheTreesOfItsPullRequests(t *testing.T) {
	// Not parallel: treelock.UseHooks and the default logger are the process's.
	const a, b = "CAPTURE-1", "CAPTURE-2"
	pool := isolatedOutboxPool(t)
	w := guardRuntime(t, pool)
	for _, tree := range []string{a, b} {
		seedLiveTree(t, pool, tree)
		seedTickMirror(t, pool, tree, "in_progress", 1)
	}
	seedMergeTreePullRequest(t, pool, b, 2, "main", "open", "")
	if _, err := pool.Exec(context.Background(), `update pull_requests set branch = $1 where number = 2`, claim.IssueBranch(a)); err != nil {
		t.Fatalf("put #2 on %s's branch: %v", a, err)
	}
	takes := &takeRecord{}
	useTakeHolds(t, takes.hook)
	fallbacks := fallbackLines(t)
	push := intake.Push{Repo: "acme/widgets", Branch: claim.IssueBranch(a), Before: "aaaa" + b, After: "bbbb" + b, Pusher: "someone", Sender: "someone"}
	if _, err := intake.ApplyFact(markHold(context.Background(), "push"), w.pool, "github", "push-a", push, w.handlers...); err != nil {
		// The handlers' answer to this fixture is not judged: the test judges the scope.
		t.Logf("the push: the handlers answered %v (not judged)", err)
	}
	if got := fallbacks(); len(got) != 0 {
		t.Fatalf("the push fell back %v, want it committed on its first, shared attempt", got)
	}
	if got, want := takes.of("push"), []string{"trees [" + a + " " + b + "]"}; !slices.Equal(got, want) {
		t.Fatalf("the push took %v, want %v: its issue's tree and the tree of the pull request on its branch", got, want)
	}
}
