package workflow

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The reviewer approves head H, and its round waits on GitHub's answer for H. The implementer then
// merges main forward, and the head moves to M. The approval stays yes, and the move is owed its
// judgement (oweMoveRead); until the merge-state read judges it, the round waits and tells nobody. A
// judgement that the move is a forward merge of main, a resolved conflict in it or not, keeps the approval:
// nothing runs again, no review is asked, and the round waits on GitHub's answer for M, M's own
// checks included. A read of M that finds a check running, and one that finds the rollup concluded
// before CI settled M, keep it waiting; once M's checks settle, the read that finds M mergeable ends
// it. A judgement that M is a plain commit is a reset: the approval is set to no, the round is stuck
// as after any other push, and the architect is told once. A read that leaves the move unjudged ends
// nothing: the round waits on the judgement.
func TestAnApprovalStandsAcrossAMergeOfTheBaseAndItsRoundWaitsForTheNewHeadsChecks(t *testing.T) {
	t.Parallel()
	zero := 0
	readOf := func(head string, state record.MergeState, checks record.HeadChecks) intake.PullRequestMergeability {
		return intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: head,
			Mergeable: record.MergeabilityMergeable, MergeState: state, HeadChecks: checks, ReviewsRequested: &zero}
	}
	settles := func(head string) intake.PullRequestChecks {
		return intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: head, Generation: 2, Snapshot: "settled-" + head,
			CheckRuns: []record.AttemptRun{{Name: "unit tests", ID: 2}}, Failing: []string{}, Cancelled: []string{}}
	}
	mergesMain := func(before, head string) intake.PullRequestSynchronized {
		return intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main",
			HeadSHA: head, Before: before, Sender: "legion-implementer[bot]"}
	}
	// approvedAndWaiting is the round of H: approved by the reviewer, completed, and waiting on
	// GitHub, which has answered `blocked` for H with no rollup of its checks yet.
	approvedAndWaiting := func(t *testing.T) (*pgxpool.Pool, func(string, intake.Fact)) {
		t.Helper()
		pool := migratedPool(t)
		seedMergeStateRound(t, pool, record.MergeStateBlocked)
		apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
		step := func(name string, fact intake.Fact) {
			t.Helper()
			if result := apply(name, fact); result.Refusal != nil {
				t.Fatalf("%s was refused: %+v", name, result.Refusal)
			}
		}
		step("approve", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headOne,
			HeadSHA: headOne, Author: testReviewApp, Body: reviewBody("ship it", headOne)})
		step("complete", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim,
			Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1})
		waitsQuietly(t, pool, "the approval of a head GitHub answers blocked for")
		return pool, step
	}
	// owed fails t unless the record owes exactly moves, each still unjudged.
	owed := func(t *testing.T, pool *pgxpool.Pool, moves ...[2]string) {
		t.Helper()
		var want []record.MoveRead
		for _, move := range moves {
			want = append(want, record.MoveRead{Before: move[0], SHA: move[1]})
		}
		if got := recordedPR(t, pool, "LEGION-208").MoveReads; !reflect.DeepEqual(got, want) {
			t.Fatalf("the move reads are %+v, want %+v owed", got, want)
		}
	}

	t.Run("a merge of the base keeps the approval, and the round ends on the new head's checks", func(t *testing.T) {
		t.Parallel()
		pool, step := approvedAndWaiting(t)
		step("merge main", mergesMain(headOne, headTwo))
		waitsQuietly(t, pool, "a merge whose judgement is owed")
		owed(t, pool, [2]string{headOne, headTwo})

		step("judged", moveJudged(true, [2]string{headOne, headTwo}))
		if pr := recordedPR(t, pool, "LEGION-208"); !classify.ApprovalStands(withApproval(pr, phaseRowOf(t, pool, claim.RoleReviewer).Decision)) {
			t.Fatalf("after the judgement the approval does not stand at %s", pr.HeadSHA)
		}
		waitsQuietly(t, pool, "an approval kept at a head GitHub has not answered for")
		step("blocked while running", readOf(headTwo, record.MergeStateBlocked, record.HeadChecksRunning))
		waitsQuietly(t, pool, "a check of the new head still running")
		step("blocked before the settlement", readOf(headTwo, record.MergeStateBlocked, record.HeadChecksConcluded))
		waitsQuietly(t, pool, "a rollup concluded before CI settled the new head")
		step("settled", settles(headTwo))
		waitsQuietly(t, pool, "the settlement of the new head, which moves nothing")
		step("blocked once settled", readOf(headTwo, record.MergeStateBlocked, record.HeadChecksConcluded))
		if got := issuePhase(t, pool); got != phase.Accepting {
			t.Fatalf("after GitHub answered for the new head with its checks concluded the issue is in %s, want accepting", got)
		}
		if told := reviewStuckNotices(t, pool); len(told) != 0 {
			t.Fatalf("the architect was told %+v, want nothing", told)
		}
	})

	t.Run("a chain of merges of the base keeps the approval once each move is judged", func(t *testing.T) {
		t.Parallel()
		pool, step := approvedAndWaiting(t)
		step("merge main", mergesMain(headOne, headTwo))
		step("merge main again", mergesMain(headTwo, headThree))
		owed(t, pool, [2]string{headOne, headTwo}, [2]string{headTwo, headThree})
		step("the second move judged", moveJudged(true, [2]string{headTwo, headThree}))
		waitsQuietly(t, pool, "the first move still owed")
		step("the first move judged", moveJudged(true, [2]string{headOne, headTwo}))
		step("settled", settles(headThree))
		step("clean", readOf(headThree, record.MergeStateClean, record.HeadChecksConcluded))
		if got := issuePhase(t, pool); got != phase.Accepting {
			t.Fatalf("after GitHub answered the last head clean the issue is in %s, want accepting", got)
		}
	})

	t.Run("a plain commit after the approved head sets the approval to no", func(t *testing.T) {
		t.Parallel()
		pool, step := approvedAndWaiting(t)
		step("push", mergesMain(headOne, headTwo))
		step("judged", moveJudged(false, [2]string{headOne, headTwo}))
		told := reviewStuckNotices(t, pool)
		if len(told) != 1 || told[0].Summary != byForwardMerge || !strings.Contains(told[0].Reason, headTwo) {
			t.Fatalf("review-stuck notices %+v, want one by %q naming %s", told, byForwardMerge, headTwo)
		}
		step("settled", settles(headTwo))
		step("clean", readOf(headTwo, record.MergeStateClean, record.HeadChecksConcluded))
		if got := issuePhase(t, pool); got != phase.Reviewing {
			t.Fatalf("after GitHub answered the new head clean the issue is in %s, want reviewing: no approval stands there", got)
		}
		if again := reviewStuckNotices(t, pool); len(again) != 1 {
			t.Fatalf("the architect was told %d times (%+v), want once", len(again), again)
		}
	})

	t.Run("a read that leaves the move unjudged keeps the round waiting on the judgement", func(t *testing.T) {
		t.Parallel()
		pool, step := approvedAndWaiting(t)
		step("push", mergesMain(headOne, headTwo))
		step("settled", settles(headTwo))
		step("clean, the move unread", readOf(headTwo, record.MergeStateClean, record.HeadChecksConcluded))
		if got := issuePhase(t, pool); got != phase.Reviewing {
			t.Fatalf("with the move unjudged the issue is in %s, want reviewing: the round waits on the judgement", got)
		}
		if told := reviewStuckNotices(t, pool); len(told) != 0 {
			t.Fatalf("with the move unjudged the architect was told %+v, want nothing", told)
		}
		judged := readOf(headTwo, record.MergeStateClean, record.HeadChecksConcluded)
		judged.Moves = moveJudged(true, [2]string{headOne, headTwo}).Moves
		step("clean, the move judged", judged)
		if got := issuePhase(t, pool); got != phase.Accepting {
			t.Fatalf("after the read judged the move a merge of the base the issue is in %s, want accepting", got)
		}
	})

	// GitHub took the reviewer's approval of H before the merge of main, and the daemon applies the
	// merge's head first, so the head's arrival finds no approval behind it and owes nothing. The
	// approval, delivered after, names H in its footer while the pull request stands at M: it reviewed
	// code the branch no longer holds, and Legion reads no earlier approval, so it is no (decidedAt),
	// and the round is stuck until the reviewer approves M.
	t.Run("the reviewer's approval delivered after the merge's head is no", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		seedMergeStateRound(t, pool, record.MergeStateBlocked)
		apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
		step := func(name string, fact intake.Fact) {
			t.Helper()
			if result := apply(name, fact); result.Refusal != nil {
				t.Fatalf("%s was refused: %+v", name, result.Refusal)
			}
		}
		step("merge main", mergesMain(headOne, headTwo))
		owed(t, pool)
		step("approve", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headTwo,
			HeadSHA: headTwo, Author: testReviewApp, Body: reviewBody("ship it", headOne)})
		step("complete", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim,
			Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1})
		step("settled", settles(headTwo))
		step("clean", readOf(headTwo, record.MergeStateClean, record.HeadChecksConcluded))
		if got := issuePhase(t, pool); got != phase.Reviewing {
			t.Fatalf("after GitHub answered the merge's head clean the issue is in %s, want reviewing: the approval of %s is no", got, headOne)
		}
	})
}

// In accepting the review has approved the task's work. A merge of main pushed there moves
// nothing and asks no review: the push owes the move's judgement, and a judgement that it is a
// forward merge of main keeps the approval yes at the new head while the task stays where it stands and nothing is
// queued.
func TestAMergeOfTheBaseInAcceptingKeepsTheApprovalAndMovesNothing(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Accepting, PhaseStatus(phase.Accepting), settledGreen("lint"))
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: seededClaim(t, claim.RoleReviewer), Entry: 1,
		Decision: &record.ReviewDecision{State: "approved", Head: conflictHead}})
	mark := lastOutboxID(t, pool)
	applyRefusingNothing(t, pool, readsAfter(0), intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", Base: "main", HeadSHA: forwardHead, Before: conflictHead, Sender: "legion-implementer[bot]"})
	if got, want := recordedPR(t, pool, "LEGION-208").MoveReads, []record.MoveRead{{Before: conflictHead, SHA: forwardHead}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the merge of main in accepting the move reads are %+v, want %+v owed", got, want)
	}
	if got := payloadsSince(t, pool, mark); len(got) != 0 {
		t.Fatalf("the merge of main in accepting queued %#v, want nothing", got)
	}
	issueBefore := storedIssue(t, pool, "LEGION-208")
	applyRefusingNothing(t, pool, readsAfter(time.Minute), moveJudged(true, [2]string{conflictHead, forwardHead}))
	if got := payloadsSince(t, pool, mark); len(got) != 0 {
		t.Fatalf("the judgement in accepting queued %#v, want nothing", got)
	}
	if got := storedIssue(t, pool, "LEGION-208"); !reflect.DeepEqual(got, issueBefore) {
		t.Fatalf("the judgement changed the issue to %+v, want %+v", got, issueBefore)
	}
	if pr := recordedPR(t, pool, "LEGION-208"); !classify.ApprovalStands(withApproval(pr, phaseRowOf(t, pool, claim.RoleReviewer).Decision)) {
		t.Fatalf("the approval does not stand at %s after the judgement", pr.HeadSHA)
	}
}

// waitsQuietly fails t unless the test's issue stands in reviewing with no review-stuck notice: what
// names the fact that left it so.
func waitsQuietly(t *testing.T, pool *pgxpool.Pool, what string) {
	t.Helper()
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after %s the issue is in %s, want reviewing", what, got)
	}
	if told := reviewStuckNotices(t, pool); len(told) != 0 {
		t.Fatalf("after %s the architect was told %+v, want nothing", what, told)
	}
}
