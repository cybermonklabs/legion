package workflow

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// At a join of tester and reviewer, the tester passed head H while the reviewer still reviews, so
// no approval is yes yet. The implementer's merge of main moves the head to M. The tester's pass
// would otherwise go stale at M, so the move is owed its judgement (oweMoveRead), and a judgement
// that it merges main keeps that pass (spec v129 R27: a pass that counts at the head before a forward
// merge of main counts at the head after it, and no testing round starts again for it). The
// reviewer then approves M, GitHub answers M clean once its checks settle, and the join advances
// with the tester's one run.
func TestAJoinKeepsTheTestersPassAcrossAMergeOfMainBeforeTheApproval(t *testing.T) {
	t.Parallel()
	pool, engine, root := joinRootInOrder(t, false)
	apply := applyFacts(t, pool, engine)
	implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
	leaseJoinedReviewStart(t, pool, root.Key)
	testerReports(t, pool, engine, root.Key, "pass", headOne, "test-1", 0)
	branch := claim.IssueBranch(root.Key)
	mustSpend(t, "the merge of main arrives", apply("synchronize-own", intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
		Branch: branch, Base: "main", Before: headOne, HeadSHA: headTwo, Sender: "legion-implementer[bot]"}))
	mustSpend(t, "its push", apply("push-own", intake.Push{Repo: "sjawhar/legion", Branch: branch, Before: headOne, After: headTwo,
		Pusher: "legion-implementer[bot]"}))
	if got, want := recordedPR(t, pool, root.Key).MoveReads, []record.MoveRead{{Before: headOne, SHA: headTwo}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the merge of main at the join the move reads are %+v, want %+v owed: the tester's pass waits on it", got, want)
	}
	mustSpend(t, "the move's judgement", apply("judged-own", moveJudged(true, [2]string{headOne, headTwo})))
	reviewerDecides(t, pool, engine, "approved", headTwo, "approved the merged head")
	mustSpend(t, "CI settles the new head", apply("settled-own", intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42,
		HeadSHA: headTwo, Generation: 2, Snapshot: "settled-" + headTwo, CheckRuns: []record.AttemptRun{{Name: "ci", ID: 2}},
		Failing: []string{}, Cancelled: []string{}}))
	zero := 0
	mustSpend(t, "GitHub answers the new head clean", apply("own-clean", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42,
		Base: "main", HeadSHA: headTwo, Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
		HeadChecks: record.HeadChecksConcluded, ReviewsRequested: &zero}))
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleTester); len(starts) != 1 {
		t.Fatalf("the tester started %d times, want its one run: a merge of main makes no pass stale", len(starts))
	}
	if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Accepting {
		t.Fatalf("after the approval of the merged head the join stands in %s, want accepting", got.Phase)
	}
}

// The same join in the other order: the merge of main lands before any step of the join has
// reported, and nobody asked for it. The move is still owed its judgement, as any move of the
// task's own head at a join is (moveReadOwed), so the tester's report at the head the merge
// replaced counts at the new head once the move is judged a forward merge of main (R27), and the
// join advances with the tester's one run.
func TestAJoinKeepsATestersPassAtTheReplacedHeadAcrossAMergeOfMainBeforeAnyReport(t *testing.T) {
	t.Parallel()
	pool, engine, root := joinRootInOrder(t, false)
	apply := applyFacts(t, pool, engine)
	implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
	leaseJoinedReviewStart(t, pool, root.Key)
	branch := claim.IssueBranch(root.Key)
	mustSpend(t, "the merge of main arrives", apply("synchronize-own", intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
		Branch: branch, Base: "main", Before: headOne, HeadSHA: headTwo, Sender: "legion-implementer[bot]"}))
	mustSpend(t, "its push", apply("push-own", intake.Push{Repo: "sjawhar/legion", Branch: branch, Before: headOne, After: headTwo,
		Pusher: "legion-implementer[bot]"}))
	if got, want := recordedPR(t, pool, root.Key).MoveReads, []record.MoveRead{{Before: headOne, SHA: headTwo}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the merge of main at the join before any report the move reads are %+v, want %+v owed", got, want)
	}
	mustSpend(t, "the move's judgement", apply("judged-own", moveJudged(true, [2]string{headOne, headTwo})))
	testerReports(t, pool, engine, root.Key, "pass", headOne, "test-1", 0)
	reviewerDecides(t, pool, engine, "approved", headTwo, "approved the merged head")
	mustSpend(t, "CI settles the new head", apply("settled-own", intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42,
		HeadSHA: headTwo, Generation: 2, Snapshot: "settled-" + headTwo, CheckRuns: []record.AttemptRun{{Name: "ci", ID: 2}},
		Failing: []string{}, Cancelled: []string{}}))
	zero := 0
	mustSpend(t, "GitHub answers the new head clean", apply("own-clean", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42,
		Base: "main", HeadSHA: headTwo, Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
		HeadChecks: record.HeadChecksConcluded, ReviewsRequested: &zero}))
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleTester); len(starts) != 1 {
		t.Fatalf("the tester started %d times, want its one run: a merge of main makes no pass stale", len(starts))
	}
	if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Accepting {
		t.Fatalf("after the approval of the merged head the join stands in %s, want accepting", got.Phase)
	}
}
