package workflow

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The tree the tests of a merge that takes (ownMergeTakes) drive: the root LEGION-208 and its child
// LEGION-209 on sjawhar/legion.
const (
	omRoot  = "LEGION-208"
	omChild = "LEGION-209"
	omRepo  = "sjawhar/legion"
)

// omCase is one issue of the tree walked to its merge: key, its run's generation, the number and
// head of its own pull request, and the base its merge goes into, main for the root, the root's
// branch for the child.
type omCase struct {
	name, key  string
	generation uint64
	number     int
	head, base string
}

func omCases() []omCase {
	return []omCase{
		{name: "a child whose merge goes into its parent's branch", key: omChild, generation: 3, number: 43, head: retroHead(43),
			base: claim.IssueBranch(omRoot)},
		{name: "control: a root whose merge goes to main", key: omRoot, generation: 1, number: 42, head: headOne, base: "main"},
	}
}

// omAtItsMerge is c's issue, a root or a child of the root (which stands implementing), whose plan
// is steps, walked to its review and approved there through the workflow core at c.head, so it
// stands at its merge with its merge bound to its own pull request.
func omAtItsMerge(t *testing.T, c omCase, steps ...string) *retroRig {
	t.Helper()
	r := newRetroRig(t)
	if c.key == omRoot {
		r.root(t, phase.Admitted)
	} else {
		r.root(t, phase.Implementing)
		r.member(t, c.key, omRoot, phase.Admitted, c.number)
	}
	seedStepsPlan(t, r.pool, c.key, c.generation, steps...)
	firstStep(t, r.pool, r.engine, c.key)
	r.walkTo(t, c.key, phase.Reviewing)
	approvesReviewOf(t, r.pool, r.engine, c.key)
	issueStandsIn(t, r.pool, c.key, phase.Merging)
	if got := recordedPR(t, r.pool, c.key); got.Approval == nil || !got.Approval.Yes || got.Approval.Head != c.head {
		t.Fatalf("premise: %s's approval at its merge = %+v, want yes at %s", c.key, got.Approval, c.head)
	}
	if bound := taskOf(t, r.pool, r.engine, c.key).MergePull; bound != c.number {
		t.Fatalf("premise: %s's merge stands on #%d after its approval, want #%d", c.key, bound, c.number)
	}
	return r
}

// omUncarried says whether key's stored wait holds number as uncarried
// (record.PullRequestHoldUncarried): a child's merge into its parent's branch waits for a carrier.
func omUncarried(t *testing.T, r *retroRig, key string, number int) bool {
	t.Helper()
	stored, err := storedWaitOf(*issueRecord(t, r.pool, key))
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(stored.PullRequests, func(held record.WaitPullRequest) bool {
		return held.Number == number && held.Hold == record.PullRequestHoldUncarried
	})
}

// A merge that takes and lands while stale steps still have to pass again is taken by the last
// rerun's pass (the workflow core's rerunPassed, takesMergeNow, then EffectTakeMerge, which the
// runner carries through Engine.TakeMergeInPlace). The issue's plan is `implementer tester
// reviewer`; it stands approved at its merge, and its own pull request then merges at a head no
// step read, so the tester's and the reviewer's steps are stale and run again in place, and
// closeMerged takes nothing while they are owed. The tester passes, the reviewer reports, and a
// writer approves the merged head: the issue stands in verifying with no rerun left.
//
// The case is a child whose #43 merges into its parent's branch: its own merge, which takes
// (ownMergeTakes), so it then waits for a carrier (#43 held uncarried). Before the fix
// TakeMergeInPlace refused any merge record.IssueMerged does not count, a merge into another issue's
// branch among them (review r5 of #11857 at 3a928e75, H1): the last pass failed with "is not
// recorded as a merge of the issue" every time it was sent, and the child stayed in merging. The
// control is a root whose #42 merges to main, which the same pass takes before and after the fix.
func TestTheLastRerunsPassTakesAMergeThatTakesInPlace(t *testing.T) {
	t.Parallel()
	for _, c := range omCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := omAtItsMerge(t, c, "implementer", "tester", "reviewer")
			r.at(time.Hour)
			mustSpend(t, "the merge at a head no step read", r.apply("merged", intake.PullRequestMerged{Repo: omRepo, Number: c.number,
				Base: c.base, HeadSHA: headTwo, MergeSHA: "merge-own", MergedAt: r.engine.Now()}))
			if pr := msPull(t, r, c.number); pr.State != record.PullRequestMerged || pr.MergedIntoIssueBase != (c.key == omChild) {
				t.Fatalf("premise: #%d after its merge is %s, into another issue's branch %v; want merged, into another issue's branch only for the child",
					c.number, pr.State, pr.MergedIntoIssueBase)
			}
			issueStandsIn(t, r.pool, c.key, phase.Merging)
			if reruns := taskOf(t, r.pool, r.engine, c.key).Reruns; !slices.Equal(reruns, []int64{2, 3}) {
				t.Fatalf("after the merge at %s %s owes reruns %v, want [2 3]: the tester's and the reviewer's steps", headTwo, c.key, reruns)
			}

			r.at(2 * time.Hour)
			mustTake(t, "the tester's pass of its rerun at the merged head", complete(t, r.pool, r.engine, "rerun-test", intake.HandoffComplete{
				Generation: c.generation, Issue: c.key, Role: claim.RoleTester, Claim: wakeTokenOf(t, c.key, claim.RoleTester),
				Summary: "tested again", Verdict: "pass", Commit: headTwo, HandoffRecord: "rerun-test-record", HandoffVersion: 1}))
			if reruns := taskOf(t, r.pool, r.engine, c.key).Reruns; !slices.Equal(reruns, []int64{3}) {
				t.Fatalf("after the tester's pass %s owes reruns %v, want [3]: the reviewer's", c.key, reruns)
			}
			mustTake(t, "the reviewer's report of its rerun at the merged head", complete(t, r.pool, r.engine, "rerun-review", intake.HandoffComplete{
				Generation: c.generation, Issue: c.key, Role: claim.RoleReviewer, Claim: wakeTokenOf(t, c.key, claim.RoleReviewer),
				Summary: "reviewed again", Commit: headTwo, HandoffRecord: "rerun-review-record", HandoffVersion: 1}))
			mustTake(t, "a writer's approval of the merged head", r.apply("rerun-approval", intake.PullRequestReview{Repo: omRepo,
				Number: c.number, ID: approvalReviewID.Add(1), State: "approved", CommitID: headTwo, Author: "maintainer",
				AuthorCanWrite: true, SubmittedAt: r.engine.Now()}))
			issueStandsIn(t, r.pool, c.key, phase.Verifying)
			if reruns := taskOf(t, r.pool, r.engine, c.key).Reruns; len(reruns) != 0 {
				t.Fatalf("after the last rerun's pass %s owes reruns %v, want none", c.key, reruns)
			}
			if got, want := omUncarried(t, r, c.key, c.number), c.key == omChild; got != want {
				t.Fatalf("after the take %s's wait holds #%d uncarried: %t, want %t (a child's merge into its parent's branch waits for a carrier)",
					c.key, c.number, got, want)
			}
		})
	}
}

// A replacement pull request that GitHub merged where its merge takes before any event loaded it
// open is a reset of its own (the workflow core's ReplacedAtMerge, resetForReplacement): its merge
// is bound to it, its stale steps are owed, and closeMerged takes nothing until they pass. The
// issue's plan is `implementer reviewer`; it stands approved at its merge on its own pull request,
// which then closes unmerged, and the replacement, recorded open on the issue's branch at another
// head, merges before any event of it.
//
// The case is a child whose replacement #44 merges into its parent's branch, its own merge that
// takes (ownMergeTakes). Before the fix ReplacedAtMerge read only a merge to main, so no reset bound
// the reviewer's rerun and closeMerged took #44 at once, with no review round (review r5 of #11857 at
// 3a928e75, M1): the child stood in verifying. The control is a root whose replacement #43 merges to
// main, which the reset holds at its merge before and after the fix.
func TestAReplacementMergedWhereItsMergeTakesWaitsForItsResetsReruns(t *testing.T) {
	t.Parallel()
	for _, c := range omCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := omAtItsMerge(t, c, "implementer", "reviewer")
			replacement := c.number + 1
			seedRecord(t, r.pool, func(tx pgx.Tx) error {
				_, err := tx.Exec(t.Context(), `update pull_requests set state = 'closed' where issue = $1 and number = $2`, c.key, c.number)
				return err
			})
			seedPR(t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: c.key, Repo: omRepo, Number: replacement,
				Branch: claim.IssueBranch(c.key), Base: c.base, HeadSHA: headTwo, Failing: []string{}})
			r.at(time.Hour)
			mustSpend(t, "the replacement's merge before any event of it", r.apply("replacement-merged", intake.PullRequestMerged{Repo: omRepo,
				Number: replacement, Base: c.base, HeadSHA: headTwo, MergeSHA: "merge-replacement", MergedAt: r.engine.Now()}))
			if pr := msPull(t, r, replacement); pr.State != record.PullRequestMerged || pr.MergedIntoIssueBase != (c.key == omChild) {
				t.Fatalf("premise: #%d after its merge is %s, into another issue's branch %v; want merged, into another issue's branch only for the child",
					replacement, pr.State, pr.MergedIntoIssueBase)
			}
			issueStandsIn(t, r.pool, c.key, phase.Merging)
			if task := taskOf(t, r.pool, r.engine, c.key); task.MergePull != replacement || !slices.Equal(task.Reruns, []int64{2}) {
				t.Fatalf("after #%d merged %s's merge stands on #%d with reruns %v; want #%d with the reviewer's step owed again",
					replacement, c.key, task.MergePull, task.Reruns, replacement)
			}
		})
	}
}
