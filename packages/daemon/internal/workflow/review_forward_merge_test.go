package workflow

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The reviewer approves head H, and its round waits on GitHub's answer for H. The implementer then
// merges main forward, and the head moves to M. The approval stays yes, and the move queues a read
// of the commits M adds over H (readForwardMerge); until that read answers, the round waits on it
// and tells nobody. An answer that every commit only merges the base, a resolved conflict among
// them, judges the move a forward merge: nothing runs again, no review is asked, and the round waits
// on GitHub's answer for M, M's own checks included. A read of M that finds a check running, and
// one that finds the rollup concluded before CI settled M, keep it waiting; once M's checks settle,
// the read that finds M mergeable ends it. An answer that M adds an ordinary commit is a reset: the
// approval is set to no, the round is stuck as after any other push, and the architect is told
// once. An answer Dispatch could not read ends nothing: the read is queued again, the round waits on
// it, and nobody is told until the owner's notice after three such answers.
func TestAnApprovalStandsAcrossAMergeOfTheBaseAndItsRoundWaitsForTheNewHeadsChecks(t *testing.T) {
	t.Parallel()
	answer := func(read, forwardMergeOnly, baseMergesOnly bool, reason string, to string) dispatch.ForwardMergeAnswer {
		a := dispatch.ForwardMergeAnswer{Read: read, From: headOne, To: to, Reason: reason}
		if read {
			a.Base, a.ForwardMergeOnly, a.BaseMergesOnly, a.ConflictMerges = "b1", forwardMergeOnly, baseMergesOnly, []string{headThree}
		}
		return a
	}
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
	// pendingRead is the read the push to head queued: of the move to head on main, from H while a
	// read of an earlier move is on its way, the one read the outbox holds of the pull request's
	// forward merges.
	pendingRead := func(t *testing.T, pool *pgxpool.Pool, head string) record.ForwardMergeRead {
		t.Helper()
		read := recordedPR(t, pool, "LEGION-208").ForwardRead
		if read == nil || read.Answer != nil || read.From != headOne || read.Head != head || read.BaseBranch != "main" {
			t.Fatalf("after the push to %s the forward read is %+v, want one pending from %s on main", head, read, headOne)
		}
		if queued := queuedForwardReads(t, pool); len(queued) == 0 || queued[len(queued)-1] != read.ForwardMergeRead {
			t.Fatalf("the outbox holds forward reads %+v, want the last %+v", queued, read.ForwardMergeRead)
		}
		return read.ForwardMergeRead
	}

	t.Run("a merge of the base that resolved a conflict carries the approval, and the round ends on the new head's checks", func(t *testing.T) {
		t.Parallel()
		pool, step := approvedAndWaiting(t)
		step("merge main", mergesMain(headOne, headTwo))
		waitsQuietly(t, pool, "a read of the merge still on its way")
		read := pendingRead(t, pool, headTwo)

		step("answer", intake.ForwardMergeComputed{Issue: "LEGION-208", Read: read, Answer: answer(true, false, true, "", headTwo)})
		if pr := recordedPR(t, pool, "LEGION-208"); !classify.ApprovalStands(withApproval(pr, phaseRowOf(t, pool, claim.RoleReviewer).Decision)) {
			t.Fatalf("after the answer the approval does not stand at %s", pr.HeadSHA)
		}
		waitsQuietly(t, pool, "an approval carried to a head GitHub has not answered for")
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

	t.Run("a chain of merges of the base carries in one read from the approved head", func(t *testing.T) {
		t.Parallel()
		pool, step := approvedAndWaiting(t)
		step("merge main", mergesMain(headOne, headTwo))
		first := pendingRead(t, pool, headTwo)
		step("merge main again", mergesMain(headTwo, headThree))
		second := pendingRead(t, pool, headThree)
		step("the first read's late answer", intake.ForwardMergeComputed{Issue: "LEGION-208", Read: first, Answer: answer(true, true, true, "", headTwo)})
		if got := recordedPR(t, pool, "LEGION-208").ForwardRead; got == nil || got.ForwardMergeRead != second || got.Answer != nil {
			t.Fatalf("the first read's answer left the forward read %+v, want the second %+v still pending", got, second)
		}
		waitsQuietly(t, pool, "the answer of a read the next push replaced")
		step("answer", intake.ForwardMergeComputed{Issue: "LEGION-208", Read: second, Answer: answer(true, true, true, "", headThree)})
		step("settled", settles(headThree))
		step("clean", readOf(headThree, record.MergeStateClean, record.HeadChecksConcluded))
		if got := issuePhase(t, pool); got != phase.Accepting {
			t.Fatalf("after GitHub answered the last head clean the issue is in %s, want accepting", got)
		}
	})

	t.Run("an ordinary commit after the approved head leaves the approval at its own head", func(t *testing.T) {
		t.Parallel()
		pool, step := approvedAndWaiting(t)
		step("push", mergesMain(headOne, headTwo))
		step("answer", intake.ForwardMergeComputed{Issue: "LEGION-208", Read: pendingRead(t, pool, headTwo), Answer: answer(true, false, false, "", headTwo)})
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

	t.Run("a read Dispatch could not make keeps the round waiting on the read", func(t *testing.T) {
		t.Parallel()
		pool, step := approvedAndWaiting(t)
		step("push", mergesMain(headOne, headTwo))
		for attempt := 1; attempt <= 2; attempt++ {
			step(fmt.Sprintf("answer %d", attempt), intake.ForwardMergeComputed{Issue: "LEGION-208", Read: pendingRead(t, pool, headTwo),
				Answer: answer(false, false, false, "the conflict worker timed out", headTwo)})
			if told := reviewStuckNotices(t, pool); len(told) != 0 {
				t.Fatalf("unread answer %d told %+v, want the read queued again and nobody told", attempt, told)
			}
		}
		step("settled", settles(headTwo))
		step("clean", readOf(headTwo, record.MergeStateClean, record.HeadChecksConcluded))
		if got := issuePhase(t, pool); got != phase.Reviewing {
			t.Fatalf("with the read unanswered the issue is in %s, want reviewing: the round waits on the read", got)
		}
		step("answer", intake.ForwardMergeComputed{Issue: "LEGION-208", Read: pendingRead(t, pool, headTwo), Answer: answer(true, true, true, "", headTwo)})
		step("clean again", readOf(headTwo, record.MergeStateClean, record.HeadChecksConcluded))
		if got := issuePhase(t, pool); got != phase.Accepting {
			t.Fatalf("after the read answered that the merge carries the issue is in %s, want accepting", got)
		}
	})

	// GitHub took the reviewer's approval of H before the merge of main, and the daemon applies the
	// merge's head first, so the head's arrival finds no approval behind it and reads nothing. The
	// approval, delivered after, names H in its footer while GitHub's commit_id has moved to M: it
	// is taken at H, its arrival queues the read of the commits since H, and the round waits on it
	// and ends as it does when the approval comes first.
	t.Run("the reviewer's approval delivered after the merge's head waits on the read and carries", func(t *testing.T) {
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
		if read := recordedPR(t, pool, "LEGION-208").ForwardRead; read != nil {
			t.Fatalf("the merge's head, with no approval behind it, left the forward read %+v, want none", read)
		}
		step("approve", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headTwo,
			HeadSHA: headTwo, Author: testReviewApp, Body: reviewBody("ship it", headOne)})
		step("complete", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim,
			Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1})
		waitsQuietly(t, pool, "an approval of the head the merge left, its read on its way")
		step("answer", intake.ForwardMergeComputed{Issue: "LEGION-208", Read: pendingRead(t, pool, headTwo), Answer: answer(true, true, true, "", headTwo)})
		step("settled", settles(headTwo))
		step("clean", readOf(headTwo, record.MergeStateClean, record.HeadChecksConcluded))
		if got := issuePhase(t, pool); got != phase.Accepting {
			t.Fatalf("after GitHub answered the merge's head clean the issue is in %s, want accepting", got)
		}
	})

	t.Run("a person's approval delivered after the merge's head queues the read", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		seedMergeStateRound(t, pool, record.MergeStateBlocked)
		apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
		apply("merge main", mergesMain(headOne, headTwo))
		apply("approve", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headOne,
			HeadSHA: headTwo, Author: "a-writer", AuthorCanWrite: true})
		pendingRead(t, pool, headTwo)
	})
}

// An answer that carries an approval to the head leaves the round waiting on GitHub's answer for
// that head, so the answer itself asks for a read of it (askMergeState): the read the head's move
// asked for may have landed while the approval still waited on Dispatch, and nothing else on its
// way would ask again. An answer that sets the approval aside leaves a round no read decides, and
// asks for none.
func TestAForwardMergeAnswerThatCarriesAnApprovalAsksGitHubForTheHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		baseMergesOnly bool
		asks           bool
	}{
		{name: "an answer that carries the approval", baseMergesOnly: true, asks: true},
		{name: "an answer that resets the approval", asks: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedMergeStateRound(t, pool, record.MergeStateBlocked)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, HandoffRecord: "review-1",
				HandoffVersion: 1, Decision: &record.ReviewDecision{State: "approved", Head: headOne}})
			var asked []PullRequestKey
			engine := testEngine(config.DesignGateRootIssues, nil)
			engine.cfg.ReadMergeState = func(pr PullRequestKey) { asked = append(asked, pr) }
			apply := applyFacts(t, pool, engine)
			apply("merge main", intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main",
				HeadSHA: headTwo, Before: headOne, Sender: "legion-implementer[bot]"})
			read := recordedPR(t, pool, "LEGION-208").ForwardRead
			if read == nil {
				t.Fatal("the merge of main queued no forward read")
			}
			asked = nil
			apply("answer", intake.ForwardMergeComputed{Issue: "LEGION-208", Read: read.ForwardMergeRead,
				Answer: dispatch.ForwardMergeAnswer{Read: true, Base: "b1", From: headOne, To: headTwo, BaseMergesOnly: tc.baseMergesOnly, ConflictMerges: []string{}}})
			if got := len(asked) > 0; got != tc.asks {
				t.Fatalf("the answer asked for reads %v, want asked=%t", asked, tc.asks)
			}
		})
	}
}

// In accepting the review has approved the task's work. A merge of the base pushed there moves
// nothing and asks no review: the push queues the read of the move, and its answer judges it a
// forward merge, so the approval stays yes and stands at the new head while the task stays where
// it stands and nothing else is queued.
func TestAMergeOfTheBaseInAcceptingCarriesTheApprovalAndMovesNothing(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Accepting, PhaseStatus(phase.Accepting), settledGreen("lint"))
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: seededClaim(t, claim.RoleReviewer), Entry: 1,
		Decision: &record.ReviewDecision{State: "approved", Head: conflictHead}})
	mark := lastOutboxID(t, pool)
	applyRefusingNothing(t, pool, readsAfter(0), intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", Base: "main", HeadSHA: forwardHead, Before: conflictHead, Sender: "legion-implementer[bot]"})
	read := recordedPR(t, pool, "LEGION-208").ForwardRead
	if read == nil || read.From != conflictHead || read.Head != forwardHead {
		t.Fatalf("after the merge of main in accepting the forward read is %+v, want one from %s to %s", read, conflictHead, forwardHead)
	}
	pending := read.ForwardMergeRead
	if got := payloadsSince(t, pool, mark); !reflect.DeepEqual(got, []record.OutboxPayload{pending}) {
		t.Fatalf("the merge of main in accepting queued %#v, want the read alone", got)
	}
	issueBefore := storedIssue(t, pool, "LEGION-208")
	applyRefusingNothing(t, pool, readsAfter(time.Minute), intake.ForwardMergeComputed{Issue: "LEGION-208", Read: pending,
		Answer: dispatch.ForwardMergeAnswer{Read: true, Base: "b1", From: conflictHead, To: forwardHead, BaseMergesOnly: true, ConflictMerges: []string{headThree}}})
	if got := payloadsSince(t, pool, mark); !reflect.DeepEqual(got, []record.OutboxPayload{pending}) {
		t.Fatalf("the answer in accepting queued %#v, want nothing beside the read", got)
	}
	if got := storedIssue(t, pool, "LEGION-208"); !reflect.DeepEqual(got, issueBefore) {
		t.Fatalf("the answer changed the issue to %+v, want %+v", got, issueBefore)
	}
	if pr := recordedPR(t, pool, "LEGION-208"); !classify.ApprovalStands(withApproval(pr, phaseRowOf(t, pool, claim.RoleReviewer).Decision)) {
		t.Fatalf("the approval does not stand at %s after the answer", pr.HeadSHA)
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

// queuedForwardReads is every forward-merge read the outbox holds, in the order written.
func queuedForwardReads(t *testing.T, pool *pgxpool.Pool) []record.ForwardMergeRead {
	t.Helper()
	reads := []record.ForwardMergeRead{}
	for _, row := range queuedRows(t, pool) {
		if read, ok := row.payload.(record.ForwardMergeRead); ok {
			reads = append(reads, read)
		}
	}
	return reads
}
