package workflow

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestOnlyTheCompletionDecidesAndRecordsItsFindings(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		verdict, decision string
		want              phase.Phase
		pass              int
	}{
		{verdict: "fail", decision: "changes_requested", want: phase.Implementing, pass: 1},
		{verdict: "pass", decision: "approved", want: phase.Accepting},
	} {
		t.Run(tc.verdict, func(t *testing.T) {
			pool := migratedPool(t)
			seedReview(t, pool, "green")
			anEarlierReviewRead(t, pool)
			engine := testEngine(config.DesignGateRootIssues, nil)
<<<<<<< HEAD
			apply := applyFacts(t, pool, engine)
			report := reviewCompletion(t, pool, "LEGION-208", headOne, tc.verdict)
			mustTake(t, "GitHub review", apply("review", intake.PullRequestReview{
				Repo: "sjawhar/legion", Number: 42, State: tc.decision, CommitID: headOne, HeadSHA: headOne, Author: testReviewApp,
				Body: "the GitHub review", SubmittedAt: reviewTestedAt, Submitted: submittedAt(report.Claim, headOne, report.Entry)}))
			assertPhase(t, pool, phase.Reviewing)
			if row := reviewerRow(t, pool); row.Completed() || row.Decision != nil || row.ReviewedHead != headEarlier {
				t.Fatalf("GitHub review changed the reviewer's row: %+v", row)
||||||| merged common ancestors
			review := func() {
				t.Helper()
				if _, err := intake.ApplyFact(ctx, countedFixturePool(pool), "github", "review", intake.PullRequestReview{
					Repo: "sjawhar/legion", Number: 42, State: tc.decision, CommitID: headOne, Author: testReviewApp, Body: "the review", Submitted: roundSubmitted(t, pool, reviewClaim, headOne),
					SubmittedAt: reviewTestedAt}, engine); err != nil {
					t.Fatalf("apply the review: %v", err)
				}
			}
			complete := func() {
				t.Helper()
				result, err := intake.ApplyFact(ctx, countedFixturePool(pool), "api", "reviewer-handoff", intake.HandoffComplete{Generation: 1,
					Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1}, completion(pool, engine, "reviewer-handoff"), engine)
				if err != nil || result.Refusal != nil {
					t.Fatalf("the reviewer's completion = %+v, %v; want it recorded", result.Refusal, err)
				}
			}
			if tc.completeFirst {
				complete()
				if got := issuePhase(t, pool); got != phase.Reviewing {
					t.Fatalf("after the completion alone the issue is in %s, want reviewing until GitHub reports the decision", got)
				}
				review()
			} else {
				review()
				if got := issuePhase(t, pool); got != tc.want {
					t.Fatalf("after the review alone the issue is in %s, want %s: the review event decides", got, tc.want)
				}
				complete()
=======
			review := func() {
				t.Helper()
				if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "github", "review", intake.PullRequestReview{
					Repo: "sjawhar/legion", Number: 42, State: tc.decision, CommitID: headOne, Author: testReviewApp, Body: "the review", Submitted: roundSubmitted(t, pool, reviewClaim, headOne),
					SubmittedAt: reviewTestedAt}, engine); err != nil {
					t.Fatalf("apply the review: %v", err)
				}
			}
			complete := func() {
				t.Helper()
				result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "reviewer-handoff", intake.HandoffComplete{Generation: 1,
					Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1}, completion(pool, engine, "reviewer-handoff"), engine)
				if err != nil || result.Refusal != nil {
					t.Fatalf("the reviewer's completion = %+v, %v; want it recorded", result.Refusal, err)
				}
			}
			if tc.completeFirst {
				complete()
				if got := issuePhase(t, pool); got != phase.Reviewing {
					t.Fatalf("after the completion alone the issue is in %s, want reviewing until GitHub reports the decision", got)
				}
				review()
			} else {
				review()
				if got := issuePhase(t, pool); got != tc.want {
					t.Fatalf("after the review alone the issue is in %s, want %s: the review event decides", got, tc.want)
				}
				complete()
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
			}

			mustTake(t, "reviewer completion", apply("reviewer-handoff", report))
			assertPhase(t, pool, tc.want)
			row := reviewerRow(t, pool)
			if row.HandoffRecord != "review-1" || row.HandoffCommit != headOne ||
				row.Decision == nil || row.Decision.State != tc.decision || row.Decision.Head != headOne || row.Decision.Person {
				t.Fatalf("reviewer's row = %+v, want review-1 and its own %s at %s", row, tc.decision, headOne)
			}
			if got := implementerPass(t, pool); got != tc.pass {
				t.Fatalf("passes = %d, want %d: only a request for changes sends the work back", got, tc.pass)
			}
			decidedAtHeadOne(t, pool, engine, tc.decision)
		})
	}
}

// An approval moves the issue on only once GitHub reports the head one the issue may advance on
// (record.MergeState.Mergeable). While the record holds no merge state for the head
// (record.PullRequest.StateReadAt says what that means), or GitHub answers `unknown` because it is
// still computing the merge, the round waits
// where it stands and nobody is told: the answer is about GitHub, not about the head, and the
// read that finds the state clean is what moves the issue to accepting.
func TestAnApprovalWaitsWhileGitHubHasNotAnsweredForTheHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state record.MergeState
	}{
		{"no merge state on record", record.MergeStateUnread},
		{"GitHub still computing it", record.MergeStateUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedMergeStateRound(t, pool, tc.state)
			engine := testEngine(config.DesignGateRootIssues, nil)
			apply := applyFacts(t, pool, engine)

			mustTake(t, "reviewer approval", apply("approve", reviewCompletion(t, pool, "LEGION-208", headOne, "pass")))
			if got := issuePhase(t, pool); got != phase.Reviewing {
				t.Fatalf("after the completion the issue is in %s, want reviewing: GitHub has still not answered", got)
			}
			if told := reviewStuckNotices(t, pool); len(told) != 0 {
				t.Fatalf("the architect was told the round was stuck %+v, want nothing: an approval waiting for GitHub's answer is not stuck", told)
			}

			apply("merge-state", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
				Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
			if got := issuePhase(t, pool); got != phase.Accepting {
				t.Fatalf("after GitHub reported the head clean the issue is in %s, want accepting", got)
			}
			if told := reviewStuckNotices(t, pool); len(told) != 0 {
				t.Fatalf("the architect was told the round was stuck %+v, want nothing", told)
			}
		})
	}
}

// Mergeability alone cannot distinguish an up-to-date head from one the base requires to catch up.
// Keep the pull request's merge state separate from the reviewer's verdict.
func TestAnApprovalOnAHeadGitHubWillNotMergeTellsTheArchitectOnce(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedMergeStateRound(t, pool, record.MergeStateBehind)
	engine := testEngine(config.DesignGateRootIssues, nil)
	apply := applyFacts(t, pool, engine)

	mustTake(t, "reviewer approval", apply("approve", reviewCompletion(t, pool, "LEGION-208", headOne, "pass")))
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the approval of a behind head the issue is in %s, want reviewing: GitHub would not merge the head", got)
	}
	told := reviewStuckNotices(t, pool)
	if len(told) != 1 || !strings.Contains(told[0].Reason, headOne) || !strings.Contains(told[0].Reason, "sjawhar/legion#42") ||
		!strings.Contains(told[0].Reason, string(record.MergeStateBehind)) || told[0].Topic != "" {
		t.Fatalf("review-stuck notices %+v, want one naming the head, the pull request and behind, with no role topic", told)
	}

	apply("second-read", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateBehind})
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the second read the issue is in %s, want reviewing: the head is still behind", got)
	}
	if again := reviewStuckNotices(t, pool); len(again) != 1 {
		t.Fatalf("the architect was told %d times (%+v), want once for the head", len(again), again)
	}

	apply("merge-state", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
	if got := issuePhase(t, pool); got != phase.Accepting {
		t.Fatalf("after GitHub reported the head clean the issue is in %s, want accepting", got)
	}
	if again := reviewStuckNotices(t, pool); len(again) != 1 {
		t.Fatalf("the architect was told %d times (%+v), want the one notice of the behind head", len(again), again)
	}
}

// A merge state is GitHub's answer about the head as GitHub holds it now, and it changes under a
// head nobody pushed to: a draft reads `draft`, and the same head reads `clean` once it is marked
// ready for review. So the stuck round an approval on a draft head leaves is there to stop a second
// notice, never to stop the move: the read that answers clean for that very head ends the round and
// moves the issue to accepting, as it would have had GitHub answered clean the first time. The
// architect and the reviewer are told once, when the head was a draft, and the clean read tells
// neither of them again - it is the answer they were waiting for, not news of a round that goes
// nowhere.
func TestAnApprovalOnADraftHeadGitHubLaterReportsCleanMovesOnAndTellsOnce(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedMergeStateRound(t, pool, record.MergeStateUnread)
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))

	mustTake(t, "reviewer approval", apply("approve", reviewCompletion(t, pool, "LEGION-208", headOne, "pass")))
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the approval the issue is in %s, want reviewing: GitHub has not answered for the head", got)
	}

	apply("draft", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateDraft})
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after GitHub reported the head a draft the issue is in %s, want reviewing: GitHub would not merge the head", got)
	}
	told := reviewStuckNotices(t, pool)
	if len(told) != 1 || !strings.Contains(told[0].Reason, headOne) || !strings.Contains(told[0].Reason, "sjawhar/legion#42") ||
		!strings.Contains(told[0].Reason, string(record.MergeStateDraft)) {
		t.Fatalf("review-stuck notices %+v, want one naming the head, the pull request and draft", told)
	}
	stuck := []record.RoleMessage{{Role: treeRoleToken(t, "LEGION-208", claim.RoleReviewer),
		Body: "The round you approved is stuck: " + told[0].Reason + "."}}
	assertRoleMessages(t, pool, "LEGION-208", stuck)

	apply("clean", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
	if got := issuePhase(t, pool); got != phase.Accepting {
		t.Fatalf("after GitHub reported the same head clean the issue is in %s, want accepting: the round recorded stuck stops a second notice, not the approval", got)
	}
	if again := reviewStuckNotices(t, pool); len(again) != 1 {
		t.Fatalf("the architect was told %d times (%+v), want the one notice of the draft head: the clean read is the answer it waited for", len(again), again)
	}
	assertRoleMessages(t, pool, "LEGION-208", stuck)
}

// The notice of a head GitHub will not merge from is read by a person deciding what to push next,
// so it names GitHub's state and every check GitHub reported on that head with its conclusion, and
// what ends the round at that head: a state GitHub would merge from, or `blocked` with the head
// MERGEABLE, nothing of it running, every check run of the head concluded and no review request
// open (the workflow core's mergeOutcomeOf). The reviewer is told as well as the architect, since it
// approved that head and is the role that reads the head's checks on GitHub; both are told once
// for the head and the state.
func TestAnApprovalOnABehindHeadNamesTheStateAndEveryCheckGitHubReported(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedMergeStateRound(t, pool, record.MergeStateBehind)
	// GitHub settled the head reporting the one check run it made there.
	behind := record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", HeadSHA: headOne, Failing: []string{}, Cancelled: []string{},
		Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateBehind,
		CheckedHead: headOne, CheckRuns: []record.AttemptRun{{Name: "unit tests", ID: 1, Head: headOne, Conclusion: record.RunSucceeded}}}
	seedPR(t, pool, behind)
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))

	mustTake(t, "reviewer approval", apply("approve", reviewCompletion(t, pool, "LEGION-208", headOne, "pass")))

	told := reviewStuckNotices(t, pool)
	if len(told) != 1 {
		t.Fatalf("review-stuck notices %+v, want one", told)
	}
	requireReason := func(reason string, state record.MergeState) {
		t.Helper()
		for _, phrase := range []string{"the reviewer approved head " + headOne + " on pull request sjawhar/legion#42",
			"GitHub reports that head " + string(state) + " rather than one it would merge", `"unit tests" succeeded`,
			"until GitHub reports that head clean, unstable or has_hooks, or blocked with the head MERGEABLE, no check or status of it running, every check run it reported there concluded and no review request open"} {
			if !strings.Contains(reason, phrase) {
				t.Fatalf("the notice reads %q, want it to name %q", reason, phrase)
			}
		}
	}
	want := told[0].Reason
	requireReason(want, record.MergeStateBehind)
	assertRoleMessages(t, pool, "LEGION-208", []record.RoleMessage{
		{Role: treeRoleToken(t, "LEGION-208", claim.RoleReviewer), Body: "The round you approved is stuck: " + want + "."},
	})

	// A second read of the same head answering the same state tells neither of them again.
	apply("second-read", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateBehind})
	if again := reviewStuckNotices(t, pool); len(again) != 1 {
		t.Fatalf("the architect was told %d times (%+v), want once for the head and state", len(again), again)
	}
	assertRoleMessages(t, pool, "LEGION-208", []record.RoleMessage{
		{Role: treeRoleToken(t, "LEGION-208", claim.RoleReviewer), Body: "The round you approved is stuck: " + want + "."},
	})

	// GitHub answering the same head `draft` is a different finding, and is told once in its turn.
	apply("draft", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateDraft})
	again := reviewStuckNotices(t, pool)
	if len(again) != 2 || again[0].Reason != want {
		t.Fatalf("review-stuck notices %+v, want the behind notice followed by a draft notice", again)
	}
	requireReason(again[1].Reason, record.MergeStateDraft)
}

// The reviewer's own push runs CI, so the head an approval stands on has checks running for as long
// as they take, and whatever GitHub answers for it meanwhile - `blocked` for a required check still
// running, or `behind` - is no finding about the round: nothing is told, and nothing moves. What
// says the head's own checks are over is GitHub having reported a check run on that head itself,
// every one of them concluded (classify.HeadRuns). Once such a run is recorded and the
// read it asks for finds the head still one GitHub would not merge and the round does not end on,
// the architect and the reviewer are told, once. The telling is marked on the round's decision
// rather than recomputed from the record, so GitHub answering `unknown` while it recomputes and
// then `behind` again for the same head is one finding, told once.
func TestAnApprovalWhoseHeadHasACheckRunningTellsNobodyUntilItConcludes(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedMergeStateRound(t, pool, record.MergeStateBehind)
	// The head the reviewer approved is the one its own push left: GitHub has reported no check
	// run on it, which is what a head run of CI still going leaves behind.
	running := record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", HeadSHA: headOne, Failing: []string{}, Cancelled: []string{},
		Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateBehind}
	seedPR(t, pool, running)
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))

	mustTake(t, "reviewer approval", apply("approve", reviewCompletion(t, pool, "LEGION-208", headOne, "pass")))
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the approval the issue is in %s, want reviewing: GitHub would not merge a head it is still checking", got)
	}
	if told := reviewStuckNotices(t, pool); len(told) != 0 {
		t.Fatalf("the architect was told the round was stuck %+v, want nothing: a check is still running on the head", told)
	}
	assertRoleMessages(t, pool, "LEGION-208", nil)

	// Another read while the check runs, `blocked` for it, says the same thing, and tells nobody
	// either.
	apply("blocked-while-running", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateBlocked})
	if told := reviewStuckNotices(t, pool); len(told) != 0 || issuePhase(t, pool) != phase.Reviewing {
		t.Fatalf("the architect was told the round was stuck %+v in %s, want nothing in reviewing: the head's checks have not concluded",
			told, issuePhase(t, pool))
	}

	// The last check concludes. The settlement moves nothing and tells nobody of the round; the
	// read it asks for is what finds the head behind.
	apply("checks", intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: headOne, Generation: 1, Snapshot: "settled",
		CheckRuns: []record.AttemptRun{{Name: "unit tests", ID: 1}}, Failing: []string{}, Cancelled: []string{}})
	if told := reviewStuckNotices(t, pool); len(told) != 0 {
		t.Fatalf("the settlement told the architect %+v, want nothing: a CI result decides no round", told)
	}
	apply("behind", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateBehind})
	told := reviewStuckNotices(t, pool)
	if len(told) != 1 || !strings.Contains(told[0].Reason, "GitHub reports that head behind") ||
		!strings.Contains(told[0].Reason, `"unit tests" succeeded`) {
		t.Fatalf("review-stuck notices %+v, want one naming behind and the check that concluded", told)
	}
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the behind read the issue is in %s, want reviewing", got)
	}
	if stuck := stuckRoleMessages(t, pool); len(stuck) != 1 {
		t.Fatalf("the reviewer was told %d times %+v, want once", len(stuck), stuck)
	}

	// GitHub recomputes the state, answering `unknown` and then `behind` again: the same finding,
	// which the mark on the decision has already told.
	apply("unknown", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateUnknown})
	apply("behind-again", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateBehind})
	if again := reviewStuckNotices(t, pool); len(again) != 1 {
		t.Fatalf("the architect was told %d times (%+v), want once for the head and state", len(again), again)
	}
	if stuck := stuckRoleMessages(t, pool); len(stuck) != 1 {
		t.Fatalf("the reviewer was told %d times %+v, want once for the head and state", len(stuck), stuck)
	}
}

// toldStuckMark is the head and GitHub's merge state the reviewer's decision records having been
// reported stuck on (record.ReviewDecision.ToldStuckHead), each "" while no notice has gone out.
func toldStuckMark(t *testing.T, pool *pgxpool.Pool) (string, string) {
	t.Helper()
	var head, state string
	if err := pool.QueryRow(t.Context(), `select coalesce(decision ->> 'toldStuckHead', ''), coalesce(decision ->> 'toldStuckState', '')
		from phases where issue = $1 and role = $2`, "LEGION-208", string(claim.RoleReviewer)).Scan(&head, &state); err != nil {
		t.Fatalf("read the reviewer's told-stuck mark: %v", err)
	}
	return head, state
}

// stuckRoleMessages is every message the outbox holds for a role saying the round it approved is
// stuck, in order: the half of the review-stuck notice the reviewer gets.
func stuckRoleMessages(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload->>'body' from outbox where kind = 'role_message'
		and payload->>'body' like 'The round you approved is stuck:%' order by id`)
	if err != nil {
		t.Fatalf("read the reviewer's stuck messages: %v", err)
	}
	defer rows.Close()
	bodies := []string{}
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			t.Fatalf("scan a stuck message: %v", err)
		}
		bodies = append(bodies, body)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the stuck messages: %v", err)
	}
	return bodies
}

// A synchronize can arrive before its push webhook; the previous head's clean read cannot carry over.
func TestASynchronizeBeforeItsPushLeavesNoVerdictToMoveAnApprovalOn(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedMergeStateRound(t, pool, record.MergeStateClean)
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))

	apply("sync", intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208",
		HeadSHA: headTwo, Before: headOne, Sender: testReviewApp})
	if got := recordedPR(t, pool, "LEGION-208"); got.HeadSHA != headTwo || got.MergeState != record.MergeStateUnread {
		t.Fatalf("after the head arrived before its push the record stands at %s with merge state %q, want head-2 with nothing read",
			got.HeadSHA, got.MergeState)
	}

	mustTake(t, "reviewer approval", apply("approve", reviewCompletion(t, pool, "LEGION-208", headTwo, "pass")))
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the approval of the new head the issue is in %s, want reviewing: GitHub's clean was about the head the branch has left", got)
	}
	if told := reviewStuckNotices(t, pool); len(told) != 0 {
		t.Fatalf("the architect was told the round was stuck %+v, want nothing: GitHub has answered nothing for this head", told)
	}

	apply("read", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headTwo,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
	if got := issuePhase(t, pool); got != phase.Accepting {
		t.Fatalf("after GitHub answered for the head the branch stands at the issue is in %s, want accepting", got)
	}
}

// A fact queues a fresh merge-state read only when it can change the answer the review is waiting for.
func TestEveryFactThatCanChangeGitHubsAnswerAsksForAMergeStateRead(t *testing.T) {
	t.Parallel()
	push := intake.Push{Repo: "sjawhar/legion", Branch: "legion/LEGION-208", Before: headOne, After: headTwo, Pusher: testReviewApp}
	for _, tc := range []struct {
		name         string
		fact         intake.Fact
		approvalHead string
		want         bool
	}{
		// A push whose new head has not arrived leaves the round waiting on that head, not on
		// GitHub: the approval of the head the push replaced stands for nothing until the move is
		// known, so nothing is read. The push moves no head of the record either: the synchronize
		// that carries the head moves it. The head move of an active issue asks for the read.
		{name: "a push to the branch", fact: push, want: false},
		{name: "the head arriving", fact: intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208",
			HeadSHA: headTwo, Before: headOne, Sender: testReviewApp}, want: true},
		{name: "a synchronize that moves nothing", fact: intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
			Branch: "legion/LEGION-208", HeadSHA: headOne, Before: headEarlier, Sender: testReviewApp}, want: true},
		{name: "review requests with approval bound to a different review", fact: intake.PullRequestReviewRequests{Repo: "sjawhar/legion",
			Number: 42, HeadSHA: headOne}, approvalHead: headEarlier},
		{name: "a CI settlement", fact: intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: headOne, Generation: 1,
			Snapshot: "settled", CheckRuns: []record.AttemptRun{{Name: "unit tests", ID: 1}}, Failing: []string{}, Cancelled: []string{}}, want: true},
		{name: "GitHub changes the review requests", fact: intake.PullRequestReviewRequests{Repo: "sjawhar/legion",
			Number: 42, HeadSHA: headOne}, want: true},
		{name: "a legacy raw review", fact: intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "commented",
			CommitID: headOne, HeadSHA: headOne, Author: testReviewApp}},
		{name: "GitHub marks the task's own pull request draft", fact: intake.PullRequestDraft{Repo: "sjawhar/legion", Number: 42,
			HeadSHA: headOne, Draft: true}, want: true},
		{name: "GitHub marks a pull request ready", fact: intake.PullRequestDraft{Repo: "sjawhar/legion", Number: 42,
			HeadSHA: headOne}, want: true},
		{name: "a push to the base", fact: intake.BasePush{Repo: "sjawhar/legion", Branch: "main", After: "base-2"}, want: true},
		{name: "a reopen", fact: intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main",
			HeadSHA: headOne, Reopened: true, UpdatedAt: time.Date(2026, 9, 23, 1, 0, 0, 0, time.UTC)}, want: true},
		{name: "GitHub's own answer", fact: intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
			Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateBlocked}, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedMergeStateRound(t, pool, record.MergeStateBlocked)
			approvalHead := tc.approvalHead
			if approvalHead == "" {
				approvalHead = headOne
			}
			waiting := record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
				Number: 42, Branch: "legion/LEGION-208", Base: "main", HeadSHA: headOne, Failing: []string{}, Cancelled: []string{},
				Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateBlocked, Approval: &record.Approval{Yes: true, Head: approvalHead}}
			seedPR(t, pool, waiting)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim,
				CompletedAt: reviewTestedAt, HandoffRecord: "review-1", HandoffVersion: 1, Verdict: "pass", HandoffCommit: headOne,
				Decision: &record.ReviewDecision{State: "approved", Head: headOne, Entry: 1}})
			var asked []string
			engine := New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(),
				Linger: time.Hour, ReviewAppLogin: testReviewApp, Repositories: testRepositories,
				Clock:          func() time.Time { return time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC) },
				ReadMergeState: func(pr PullRequestKey) { asked = append(asked, prName(pr.Repo, pr.Number)) },
				ReadBaseMergeStates: func(_, _ string, reads []BaseRead) {
					for _, read := range reads {
						asked = append(asked, prName(read.Repo, read.Number))
					}
				}}, nil, testCore)

			applyFacts(t, pool, engine)("fact", tc.fact)
			if got := len(asked) > 0; got != tc.want {
				t.Fatalf("%s asked for %d reads %v, want asked=%v", tc.name, len(asked), asked, tc.want)
			}
		})
	}
}

// Keep the seeded check on the same head so a blocked merge state is judged after that head's CI.
func seedMergeStateRound(t *testing.T, pool *pgxpool.Pool, state record.MergeState) {
	t.Helper()
	seedAt(t, pool, reviewRoot(), phase.Reviewing)
	pr := record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", HeadSHA: headOne, Failing: []string{},
		CheckedHead: headOne, CheckRuns: []record.AttemptRun{{Name: "unit tests", ID: 1, Head: headOne, Conclusion: record.RunSucceeded}},
		Mergeability: record.MergeabilityMergeable, MergeState: state}
	if state == record.MergeStateUnread {
		// A head GitHub has never been read for has neither answer recorded, where seedPR's
		// default clean is for the tests that are about something else.
		pr.Mergeability = ""
	}
	seedPR(t, pool, pr)
	if state == record.MergeStateUnread {
		if _, err := pool.Exec(t.Context(), "update pull_requests set mergeability = '', merge_state = '' where issue = $1", pr.Issue); err != nil {
			t.Fatalf("clear GitHub's answer on the seeded pull request: %v", err)
		}
	}
	seedRoundOneRows(t, pool)
}

// A read of GitHub's merge state is one round trip outside the record's transaction, so a push can
// land between GitHub's answer and the apply. A read that answers for a head the record has moved
// past is dropped whole: it records neither verdict, not the time it was read, and it decides
// nothing - not even the first read of a conflict, which would wait for a second read
// (record.PullRequest.ConflictRead), since the head that conflicts is not the head the branch now
// carries. A stamp written there would say the head the record stands at had been read when it
// was the head before it that was.
func TestAMergeStateReadForAHeadTheRecordHasMovedPastIsDropped(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedMergeStateRound(t, pool, record.MergeStateClean)
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
	apply("push", intake.Push{Repo: "sjawhar/legion", Branch: "legion/LEGION-208", Before: headOne, After: headTwo, Pusher: "legion-reviewer[bot]"})
	apply("sync", intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: headTwo})

	apply("stale-read", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "other", HeadSHA: headOne,
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
		ReadAt: time.Date(2026, 11, 12, 7, 5, 3, 0, time.UTC)})
	got := recordedPR(t, pool, "LEGION-208")
	if got.Mergeability != "" || got.MergeState != record.MergeStateUnread || got.Base != "" {
		t.Fatalf("after the stale read the record holds %q/%q on base %q, want nothing read: the move to head-2 took GitHub's answer with it and the read was of the head it left",
			got.Mergeability, got.MergeState, got.Base)
	}
	if got.ConflictRead != nil || got.ConflictingHead != "" {
		t.Fatalf("after the stale read the record holds first read %+v and %q conflicting, want neither: the conflict was of a head the branch has left", got.ConflictRead, got.ConflictingHead)
	}
	if !got.StateReadAt.IsZero() {
		t.Fatalf("after the stale read the record was last read at %v, want no read time at all: the read was of the head head-2 replaced", got.StateReadAt)
	}
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the stale read the issue is in %s, want reviewing: the conflict was of a head the branch has left", got)
	}
}

// The fence keeps the newest run of each check name with the head GitHub ran it on, so after a
// push it still holds the runs of the head the push left until the new head's own CI settles.
// Those runs say nothing about the new head: a round on the new head waits until a run of that
// head itself has been reported and concluded (classify.HeadRuns), and the architect is told
// nothing while GitHub holds the new head blocked
// for checks still running there. A head test that counted the left head's runs would tell the
// architect the new head is stuck while its CI runs, naming the old head's checks, and would
// count them into the runs a round is judged by (classify.HeadRuns): this test holds that the
// round on the new head is not reported stuck and that no notice names the left head's runs.
func TestARoundOnANewHeadIsNotJudgedByTheRunsOfTheHeadItLeft(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedMergeStateRound(t, pool, record.MergeStateBlocked)
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
	apply("push", intake.Push{Repo: "sjawhar/legion", Branch: "legion/LEGION-208", Before: headOne, After: headTwo, Pusher: "legion-reviewer[bot]"})
	apply("sync", intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: headTwo})
	if got := recordedPR(t, pool, "LEGION-208"); len(got.CheckRuns) == 0 || got.CheckRuns[0].Head != headOne {
		t.Fatalf("after the push the fence holds %+v, want the left head's run still there: this test proves nothing without it", got.CheckRuns)
	}
	mustTake(t, "reviewer approval", apply("approve", reviewCompletion(t, pool, "LEGION-208", headTwo, "pass")))
	apply("blocked", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headTwo,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateBlocked})
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the approval of %s the issue is in %s, want reviewing: GitHub holds the head blocked", headTwo, got)
	}
	if told := reviewStuckNotices(t, pool); len(told) != 0 {
		t.Fatalf("the architect was told the round was stuck %+v, want nothing: no run of %s itself has been reported, and the only run in the fence is %s's",
			told, headTwo, headOne)
	}
	if got := classify.HeadRuns(recordedPR(t, pool, "LEGION-208")); len(got) != 0 {
		t.Fatalf("classify.HeadRuns = %+v, want none: every run in the fence ran on %s, the head the push left", got, headOne)
	}
}

// What record.PullRequest.StateReadAt records is the read, not the change: a head read a minute
// ago and found blocked must read differently from a head nothing has read for a day.
// So a read that answers exactly what is recorded - the same mergeability, the same merge state,
// the same base - writes the row for the read time alone, and moves nothing else. A fact that
// carries no read time was minted by something that read no GitHub, which is what every test that
// states a verdict rather than reading one does: it writes no stamp and erases none, and the
// recorded one stands as the last real read left it.
func TestAConfirmingReadStampsWhenItWasMadeAndAFactWithNoReadTimeStampsNothing(t *testing.T) {
	t.Parallel()
	recordedAt := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	readAt := time.Date(2026, 11, 12, 7, 5, 3, 0, time.UTC)
	for _, tc := range []struct {
		name string
		read time.Time
		want time.Time
	}{
		{"a read that confirms the recorded verdict, merge state and base", readAt, readAt},
		{"a fact nothing read GitHub for", time.Time{}, recordedAt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedMergeStateRound(t, pool, record.MergeStateBlocked)
			// The record a read of headOne wrote, its evidence stamped by that read, so a read that
			// confirms it answers exactly what is recorded.
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
				Number: 42, Branch: "legion/LEGION-208", Base: "main", HeadSHA: headOne, Failing: []string{}, Cancelled: []string{},
				Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateBlocked, StateReadAt: recordedAt, EvidenceReadAt: recordedAt,
				CheckedHead: headOne, CheckRuns: []record.AttemptRun{{Name: "unit tests", ID: 1, Head: headOne, Conclusion: record.RunSucceeded}}})
			before := recordedPR(t, pool, "LEGION-208")

			applyRefusingNothing(t, pool, testEngine(config.DesignGateRootIssues, nil),
				intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
					Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateBlocked, ReadAt: tc.read})

			got := recordedPR(t, pool, "LEGION-208")
			if !got.StateReadAt.Equal(tc.want) || !got.EvidenceReadAt.Equal(tc.want) {
				t.Fatalf("after the read the record was last read at %v with evidence of %v, want both %v", got.StateReadAt, got.EvidenceReadAt, tc.want)
			}
			// The evidence is the read's, so its stamp moves with the read time and nothing else does.
			moved, kept := got, before
			moved.StateReadAt, kept.StateReadAt, moved.EvidenceReadAt, kept.EvidenceReadAt = time.Time{}, time.Time{}, time.Time{}, time.Time{}
			if !reflect.DeepEqual(moved, kept) {
				t.Fatalf("the read left the pull request %+v, want %+v: the read time is the only thing a confirming read moves", moved, kept)
			}
		})
	}
}

// A CI settlement and the reviewer's approval are separate inputs.
func TestAnApprovalEndsTheRoundWhateverCISays(t *testing.T) {
	t.Parallel()
	for _, verdict := range []string{"red", "green", "undecided"} {
		t.Run(verdict, func(t *testing.T) {
			pool := migratedPool(t)
			if verdict == "undecided" {
				seedReviewUndecided(t, pool, headOne)
			} else {
				seedReviewOf(t, pool, headOne, verdict)
			}
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
			mustTake(t, "reviewer approval", apply("approve", reviewCompletion(t, pool, "LEGION-208", headOne, "pass")))
			assertPhase(t, pool, phase.Accepting)
			kinds := noticeKinds(t, pool, "LEGION-208")
			if !containsNotice(kinds, "phase-finished") || containsNotice(kinds, "checks-red") {
				t.Fatalf("notices %v, want the reviewer's phase-finished and no checks-red", kinds)
			}
			if told := reviewStuckNotices(t, pool); len(told) != 0 {
				t.Fatalf("the architect was told the round was stuck: %+v, want no notice", told)
			}
		})
	}
}

func seedReviewUndecided(t *testing.T, pool *pgxpool.Pool, head string) {
	t.Helper()
	seedAt(t, pool, reviewRoot(), phase.Reviewing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", HeadSHA: head, CheckedHead: head, Failing: []string{},
		CheckRuns: []record.AttemptRun{{Name: "lint", ID: 1}}})
	seedRoundOneRows(t, pool)
}

func seedReview(t *testing.T, pool *pgxpool.Pool, verdict string) {
	t.Helper()
	seedReviewOf(t, pool, headOne, verdict)
}

// seedReviewOf seeds LEGION-208 in reviewing, its pull request's head at head with the settlement
// verdict names on it ("green", "red", or "" for none yet), and its reviewer's round not yet
// completed. The settlement reports the one check ci.
func seedReviewOf(t *testing.T, pool *pgxpool.Pool, head, verdict string) {
	t.Helper()
	seedReviewReporting(t, pool, head, verdict, "ci")
}

// seedReviewReporting is seedReviewOf whose settlement reports the checks named: it ran each of
// them, and in a red one each failed.
func seedReviewReporting(t *testing.T, pool *pgxpool.Pool, head, verdict string, checks ...string) {
	t.Helper()
	seedAt(t, pool, reviewRoot(), phase.Reviewing)
	seedReviewHead(t, pool, head, verdict, checks...)
}

// reviewRoot is the record these review tests seed, a root at generation 1 whose
// Dispatch status is needs_review.
func reviewRoot() record.Issue {
	return record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
		Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "U"}
}

// seedReviewHead is what seedReviewReporting seeds beside the issue: its pull request's head at
// head with the settlement verdict names on it, reporting the checks named, and its reviewer's
// round not yet completed. A test whose run has plan rows of its own seeds the issue on them first.
func seedReviewHead(t *testing.T, pool *pgxpool.Pool, head, verdict string, checks ...string) {
	t.Helper()
	pr := record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", HeadSHA: head}
	if verdict != "" {
		pr.CheckedHead = head
		for i, name := range checks {
			pr.CheckRuns = append(pr.CheckRuns, record.AttemptRun{Name: name, ID: int64(i + 1)})
		}
	}
	if verdict == "red" {
		pr.Failing = append([]string{}, checks...)
	}
	seedPR(t, pool, pr)
	seedRoundOneRows(t, pool)
}

func issuePhase(t *testing.T, pool *pgxpool.Pool) phase.Phase {
	t.Helper()
	var got string
	if err := pool.QueryRow(context.Background(), "select phase from issues where key = $1", "LEGION-208").Scan(&got); err != nil {
		t.Fatal(err)
	}
	return phase.Phase(got)
}

func TestAnApprovalStandsOnlyForTheHeadItNames(t *testing.T) {
	t.Parallel()
	push := intake.Push{Repo: "sjawhar/legion", Branch: "legion/LEGION-208", Before: headOne, After: headTwo, Pusher: "legion-implementer[bot]"}
	sync := intake.PullRequestSynchronized{Repo: push.Repo, Number: 42, Branch: push.Branch, Before: headOne, HeadSHA: headTwo,
		Commits: &intake.HeadCommits{NewWork: true}}
	for _, tc := range []struct {
		name  string
		first intake.Fact
		last  intake.Fact
	}{
		{name: "push then synchronize", first: push, last: sync},
		{name: "synchronize then push", first: sync, last: push},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedReview(t, pool, "green")
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
			mustTake(t, "first head event", apply("first", tc.first))
			review := reviewCompletion(t, pool, "LEGION-208", headOne, "pass")
			if result := apply("old-head", review); refusalCode(result) != "REVIEW_HEAD_MOVED" {
				t.Fatalf("approval of the moving head = %+v, want REVIEW_HEAD_MOVED", result.Refusal)
			}
<<<<<<< HEAD
			assertPhase(t, pool, phase.Reviewing)
			if row := reviewerRow(t, pool); row.Decision != nil || row.Completed() {
				t.Fatalf("the refused completion changed the reviewer row: %+v", row)
||||||| merged common ancestors
			seedReview(t, pool, verdict)
			engine := testEngine(config.DesignGateRootIssues, nil)
			// A head's push replaces the head before it, and a step's word for a head is the
			// 40 hexadecimal characters the fixture seeds it as (stepHeads).
			before := map[string]string{headTwo: headOne, headThree: headTwo}
			for i, step := range tc.steps {
				// A step is its name, then optional words: a head it names (head, head-2, ...), a
				// review id (id=N), a review's submission time (at=N, minutes past noon), a review's
				// author when it is not the review App (by=outsider, an account with no write access
				// to the repository, or by=writer), and the head a push replaced when the map above
				// does not say (from=H).
				head, id, from, by := headTwo, int64(0), "", ""
				var submitted time.Time
				var name []string
				for _, word := range strings.Fields(step) {
					switch {
					case strings.HasPrefix(word, "head"):
						head = stepHeads[word]
					case strings.HasPrefix(word, "id="):
						id, _ = strconv.ParseInt(strings.TrimPrefix(word, "id="), 10, 64)
					case strings.HasPrefix(word, "at="):
						minutes, _ := strconv.Atoi(strings.TrimPrefix(word, "at="))
						submitted = time.Date(2026, 9, 26, 12, minutes, 0, 0, time.UTC)
					case strings.HasPrefix(word, "from="):
						from = strings.TrimPrefix(word, "from=")
					case strings.HasPrefix(word, "by="):
						by = strings.TrimPrefix(word, "by=")
					default:
						name = append(name, word)
					}
				}
				step := strings.Join(name, " ")
				var fact intake.Fact
				switch step {
				case "approve", "approve older", "cr":
					commit, state := head, "approved"
					if step == "approve older" {
						commit = headEarlier
					}
					if step == "cr" {
						state = "changes_requested"
					}
					// The review App decides by its login and the daemon's record of its submission
					// for the reviewer's claim (byReviewer); another account decides only with write
					// access to the repository, which intake read before the fact arrived.
					author, canWrite := testReviewApp, false
					switch by {
					case "outsider":
						author = "a-stranger"
					case "writer":
						author, canWrite = "a-writer", true
					}
					// A review the review App submits carries the daemon's record of the head it
					// read, which is what lets it decide the round (refusesRound); a person's review
					// decides on the commit_id its webhook carried, as a person's review has no
					// record.
					fact = intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: id, SubmittedAt: submitted, State: state,
						CommitID: commit, Author: author, AuthorCanWrite: canWrite, Body: step, Submitted: submittedBy(author, commit)}
				case "sync":
					fact = intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: head}
				case "comment":
					fact = intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: id, State: "commented", CommitID: headTwo, Body: "a comment"}
				case "push", "push unplaced":
					replaced := before[head]
					if from != "" {
						replaced = from
					}
					if step == "push unplaced" {
						replaced = ""
					}
					fact = intake.Push{Repo: "sjawhar/legion", Branch: "legion/LEGION-208", Before: replaced, After: head, Pusher: "legion-implementer[bot]"}
				case "green":
					fact = intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: head,
						CheckRuns: []record.AttemptRun{{Name: "ci", ID: 2}}, Generation: 2, Snapshot: "green-" + head, Failing: []string{}}
				case "red":
					fact = intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: head,
						CheckRuns: []record.AttemptRun{{Name: "ci", ID: 3}}, Generation: 2, Snapshot: "red-" + head, Failing: []string{"ci"}}
				case "cancelled":
					// Every check ended cancelled and none failed: the listener's cancelled group.
					fact = intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: head,
						CheckRuns: []record.AttemptRun{{Name: "ci", ID: 4}}, Generation: 3, Snapshot: "cancelled-" + head, Failing: []string{}, Cancelled: []string{"ci"}}
				case "rerun green":
					// The run concurrency cancelled, run again and passed.
					fact = intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: head,
						CheckRuns: []record.AttemptRun{{Name: "ci", ID: 5}}, Generation: 4, Snapshot: "rerun-green-" + head, Failing: []string{}}
				case "read":
					fact = intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: head,
						Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean}
				case "complete":
					fact = intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim,
						Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1}
				}
				event := fmt.Sprintf("%d-%s", i, step)
				result, err := intake.ApplyFact(ctx, countedFixturePool(pool), "test", event, fact, completion(pool, engine, event), engine)
				if err != nil || result.Refusal != nil {
					t.Fatalf("%s = %+v, %v", step, result.Refusal, err)
				}
			}
			if got := issuePhase(t, pool); got != tc.want {
				t.Fatalf("the issue is in %s, want %s", got, tc.want)
			}
			got := reviewStuckNotices(t, pool)
			if tc.quiet && len(got) != 0 {
				t.Fatalf("the architect was told the round was stuck: %+v, want nothing", got)
			}
			if tc.told != "" && (len(got) != 1 || !strings.Contains(got[0].Reason, tc.told)) {
				t.Fatalf("review-stuck notices %+v, want one naming %q", got, tc.told)
=======
			seedReview(t, pool, verdict)
			engine := testEngine(config.DesignGateRootIssues, nil)
			// A head's push replaces the head before it, and a step's word for a head is the
			// 40 hexadecimal characters the fixture seeds it as (stepHeads).
			before := map[string]string{headTwo: headOne, headThree: headTwo}
			for i, step := range tc.steps {
				// A step is its name, then optional words: a head it names (head, head-2, ...), a
				// review id (id=N), a review's submission time (at=N, minutes past noon), a review's
				// author when it is not the review App (by=outsider, an account with no write access
				// to the repository, or by=writer), and the head a push replaced when the map above
				// does not say (from=H).
				head, id, from, by := headTwo, int64(0), "", ""
				var submitted time.Time
				var name []string
				for _, word := range strings.Fields(step) {
					switch {
					case strings.HasPrefix(word, "head"):
						head = stepHeads[word]
					case strings.HasPrefix(word, "id="):
						id, _ = strconv.ParseInt(strings.TrimPrefix(word, "id="), 10, 64)
					case strings.HasPrefix(word, "at="):
						minutes, _ := strconv.Atoi(strings.TrimPrefix(word, "at="))
						submitted = time.Date(2026, 9, 26, 12, minutes, 0, 0, time.UTC)
					case strings.HasPrefix(word, "from="):
						from = strings.TrimPrefix(word, "from=")
					case strings.HasPrefix(word, "by="):
						by = strings.TrimPrefix(word, "by=")
					default:
						name = append(name, word)
					}
				}
				step := strings.Join(name, " ")
				var fact intake.Fact
				switch step {
				case "approve", "approve older", "cr":
					commit, state := head, "approved"
					if step == "approve older" {
						commit = headEarlier
					}
					if step == "cr" {
						state = "changes_requested"
					}
					// The review App decides by its login and the daemon's record of its submission
					// for the reviewer's claim (byReviewer); another account decides only with write
					// access to the repository, which intake read before the fact arrived.
					author, canWrite := testReviewApp, false
					switch by {
					case "outsider":
						author = "a-stranger"
					case "writer":
						author, canWrite = "a-writer", true
					}
					// A review the review App submits carries the daemon's record of the head it
					// read, which is what lets it decide the round (refusesRound); a person's review
					// decides on the commit_id its webhook carried, as a person's review has no
					// record.
					fact = intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: id, SubmittedAt: submitted, State: state,
						CommitID: commit, Author: author, AuthorCanWrite: canWrite, Body: step, Submitted: submittedBy(author, commit)}
				case "sync":
					fact = intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: head}
				case "comment":
					fact = intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: id, State: "commented", CommitID: headTwo, Body: "a comment"}
				case "push", "push unplaced":
					replaced := before[head]
					if from != "" {
						replaced = from
					}
					if step == "push unplaced" {
						replaced = ""
					}
					fact = intake.Push{Repo: "sjawhar/legion", Branch: "legion/LEGION-208", Before: replaced, After: head, Pusher: "legion-implementer[bot]"}
				case "green":
					fact = intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: head,
						CheckRuns: []record.AttemptRun{{Name: "ci", ID: 2}}, Generation: 2, Snapshot: "green-" + head, Failing: []string{}}
				case "red":
					fact = intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: head,
						CheckRuns: []record.AttemptRun{{Name: "ci", ID: 3}}, Generation: 2, Snapshot: "red-" + head, Failing: []string{"ci"}}
				case "cancelled":
					// Every check ended cancelled and none failed: the listener's cancelled group.
					fact = intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: head,
						CheckRuns: []record.AttemptRun{{Name: "ci", ID: 4}}, Generation: 3, Snapshot: "cancelled-" + head, Failing: []string{}, Cancelled: []string{"ci"}}
				case "rerun green":
					// The run concurrency cancelled, run again and passed.
					fact = intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: head,
						CheckRuns: []record.AttemptRun{{Name: "ci", ID: 5}}, Generation: 4, Snapshot: "rerun-green-" + head, Failing: []string{}}
				case "read":
					fact = intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: head,
						Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean}
				case "complete":
					fact = intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim,
						Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1}
				}
				event := fmt.Sprintf("%d-%s", i, step)
				result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "test", event, fact, completion(pool, engine, event), engine)
				if err != nil || result.Refusal != nil {
					t.Fatalf("%s = %+v, %v", step, result.Refusal, err)
				}
			}
			if got := issuePhase(t, pool); got != tc.want {
				t.Fatalf("the issue is in %s, want %s", got, tc.want)
			}
			got := reviewStuckNotices(t, pool)
			if tc.quiet && len(got) != 0 {
				t.Fatalf("the architect was told the round was stuck: %+v, want nothing", got)
			}
			if tc.told != "" && (len(got) != 1 || !strings.Contains(got[0].Reason, tc.told)) {
				t.Fatalf("review-stuck notices %+v, want one naming %q", got, tc.told)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
			}

			mustTake(t, "second head event", apply("second", tc.last))
			mustTake(t, "current head merge state", apply("clean", intake.PullRequestMergeability{
				Repo: push.Repo, Number: 42, HeadSHA: headTwo, Base: "main", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean}))
			mustTake(t, "current head approval", apply("new-head", reviewCompletion(t, pool, "LEGION-208", headTwo, "pass")))
			assertPhase(t, pool, phase.Accepting)
		})
	}
}

func TestACommentLeavesTheRoundsRequestForChanges(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedReview(t, pool, "")
	engine := testEngine(config.DesignGateRootIssues, nil)
<<<<<<< HEAD
	apply := applyFacts(t, pool, engine)
	report := reviewCompletion(t, pool, "LEGION-208", headOne, "fail")
	report.Summary, report.Report = "rename the widget", `{"findings":"rename the widget"}`
	mustTake(t, "reviewer requests changes", apply("rejection", report))
	mustTake(t, "GitHub comment", apply("comment", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42,
		State: "commented", CommitID: headOne, HeadSHA: headOne, Body: "one more thought"}))
||||||| merged common ancestors
	for i, fact := range []intake.Fact{
		intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "changes_requested", CommitID: headOne, Author: testReviewApp, Body: "rename the widget", Submitted: reviewerSubmitted(headOne)},
		intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "commented", CommitID: headOne, Body: "one more thought"},
		intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1},
	} {
		id := fmt.Sprintf("step-%d", i)
		if result, err := intake.ApplyFact(ctx, countedFixturePool(pool), "test", id, fact, completion(pool, engine, id), engine); err != nil || result.Refusal != nil {
			t.Fatalf("step %d = %+v, %v", i, result.Refusal, err)
		}
	}
=======
	for i, fact := range []intake.Fact{
		intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "changes_requested", CommitID: headOne, Author: testReviewApp, Body: "rename the widget", Submitted: reviewerSubmitted(headOne)},
		intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "commented", CommitID: headOne, Body: "one more thought"},
		intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1},
	} {
		id := fmt.Sprintf("step-%d", i)
		if result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "test", id, fact, completion(pool, engine, id), engine); err != nil || result.Refusal != nil {
			t.Fatalf("step %d = %+v, %v", i, result.Refusal, err)
		}
	}
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	if got := issuePhase(t, pool); got != phase.Implementing {
		t.Fatalf("the issue is in %s, want implementing", got)
	}
	var task string
	if err := pool.QueryRow(ctx, "select payload->>'task' from outbox where kind = 'supervise' and payload->>'op' = 'start' order by id desc limit 1").Scan(&task); err != nil {
		t.Fatalf("read the implementer's start task: %v", err)
	}
	if !strings.Contains(task, "rename the widget") || strings.Contains(task, "one more thought") {
		t.Fatalf("the implementer's task = %q, want the request for changes' body and not the comment's", task)
	}
}

func TestAReviewFromAnEarlierRoundDeliveredAgainRecordsNothing(t *testing.T) {
	t.Parallel()
<<<<<<< HEAD
	pool, engine, apply := reviewRoundOne(t)
	first := reviewCompletion(t, pool, "LEGION-208", headOne, "fail")
	review := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 10, State: "changes_requested", CommitID: headOne,
		Author: testReviewApp, Body: "round 1", Submitted: submittedAt(first.Claim, headOne, first.Entry)}
	mustTake(t, "round 1's GitHub review", apply("first-review", review))
	mustTake(t, "round 1's completion", apply("round-1", first))
	assertPhase(t, pool, phase.Implementing)
	backToReviewing(t, pool, engine, 2)
	if result := apply("old-completion", first); refusalCode(result) != "HANDOFF_STALE_ENTRY" {
		t.Fatalf("round 1's stale completion = %+v, want HANDOFF_STALE_ENTRY", result.Refusal)
||||||| merged common ancestors
	pool := migratedPool(t)
	ctx := context.Background()
	seedReview(t, pool, "green")
	engine := testEngine(config.DesignGateRootIssues, nil)
	requestChanges := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 10, State: "changes_requested", CommitID: headOne, Author: testReviewApp, Body: "round 1", Submitted: reviewerSubmitted(headOne)}
	for i, fact := range []intake.Fact{
		requestChanges,
		intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1},
		intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleImplementer), Summary: "fixed", Commit: "round-2", HandoffRecord: "implement-2", HandoffVersion: 2},
		intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleTester), Summary: "tested", Verdict: "pass", HandoffRecord: "test-2", HandoffVersion: 2},
		requestChanges,
		intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-2", HandoffVersion: 2},
		intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 11, State: "approved", CommitID: headOne, Author: testReviewApp, Body: "round 2", Submitted: reviewerSubmitted(headOne)},
	} {
		id := fmt.Sprintf("step-%d", i)
		if result, err := intake.ApplyFact(ctx, countedFixturePool(pool), "test", id, fact, completion(pool, engine, id), engine); err != nil || result.Refusal != nil {
			t.Fatalf("step %d = %+v, %v", i, result.Refusal, err)
		}
		switch got := issuePhase(t, pool); {
		case i == 1 && got != phase.Implementing:
			t.Fatalf("after round 1 the issue is in %s, want implementing", got)
		case i == 5 && got != phase.Reviewing:
			t.Fatalf("after round 1's review delivered again and round 2's completion the issue is in %s, want reviewing", got)
		}
=======
	pool := migratedPool(t)
	ctx := context.Background()
	seedReview(t, pool, "green")
	engine := testEngine(config.DesignGateRootIssues, nil)
	requestChanges := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 10, State: "changes_requested", CommitID: headOne, Author: testReviewApp, Body: "round 1", Submitted: reviewerSubmitted(headOne)}
	for i, fact := range []intake.Fact{
		requestChanges,
		intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1},
		// Round 2's implementer reports headOne, the head the pull request still stands at: the
		// round's reviews all name it, and no push here moves it.
		intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleImplementer), Summary: "fixed", Commit: headOne, HandoffRecord: "implement-2", HandoffVersion: 2},
		intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleTester), Summary: "tested", Verdict: "pass", HandoffRecord: "test-2", HandoffVersion: 2},
		requestChanges,
		intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-2", HandoffVersion: 2},
		intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 11, State: "approved", CommitID: headOne, Author: testReviewApp, Body: "round 2", Submitted: reviewerSubmitted(headOne)},
	} {
		id := fmt.Sprintf("step-%d", i)
		if result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "test", id, fact, completion(pool, engine, id), engine); err != nil || result.Refusal != nil {
			t.Fatalf("step %d = %+v, %v", i, result.Refusal, err)
		}
		switch got := issuePhase(t, pool); {
		case i == 1 && got != phase.Implementing:
			t.Fatalf("after round 1 the issue is in %s, want implementing", got)
		case i == 5 && got != phase.Reviewing:
			t.Fatalf("after round 1's review delivered again and round 2's completion the issue is in %s, want reviewing", got)
		}
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	}
	mustTake(t, "round 1's redelivered GitHub review", apply("replayed-review", review))
	assertPhase(t, pool, phase.Reviewing)
	if row := reviewerRow(t, pool); row.Decision != nil || row.Completed() {
		t.Fatalf("round 1's GitHub review changed the next round's reviewer row: %+v", row)
	}
	mustTake(t, "round 2's completion", apply("round-2", reviewCompletion(t, pool, "LEGION-208", headOne, "pass")))
	assertPhase(t, pool, phase.Accepting)
}

func TestAReviewOutsideReviewingSendsNothingBack(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedReview(t, pool, "green")
	engine := testEngine(config.DesignGateRootIssues, nil)
<<<<<<< HEAD
	mustTake(t, "reviewer approval", complete(t, pool, engine, "approved", reviewCompletion(t, pool, "LEGION-208", headOne, "pass")))
||||||| merged common ancestors
	for i, fact := range []intake.Fact{
		intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 11, State: "approved", CommitID: headOne, Author: testReviewApp, Body: "", Submitted: reviewerSubmitted(headOne)},
		intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1},
	} {
		id := fmt.Sprintf("step-%d", i)
		if result, err := intake.ApplyFact(ctx, countedFixturePool(pool), "test", id, fact, completion(pool, engine, id), engine); err != nil || result.Refusal != nil {
			t.Fatalf("step %d = %+v, %v", i, result.Refusal, err)
		}
	}
=======
	for i, fact := range []intake.Fact{
		intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 11, State: "approved", CommitID: headOne, Author: testReviewApp, Body: "", Submitted: reviewerSubmitted(headOne)},
		intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1},
	} {
		id := fmt.Sprintf("step-%d", i)
		if result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "test", id, fact, completion(pool, engine, id), engine); err != nil || result.Refusal != nil {
			t.Fatalf("step %d = %+v, %v", i, result.Refusal, err)
		}
	}
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	if got := issuePhase(t, pool); got != phase.Accepting {
		t.Fatalf("the issue is in %s, want accepting", got)
	}
	before := implementerPass(t, pool)
	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "test", "late", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 12,
		State: "changes_requested", CommitID: headOne, Author: testReviewApp, Body: "too late", Submitted: reviewerSubmitted(headOne)}, engine); err != nil {
		t.Fatalf("apply the late review: %v", err)
	}
	if got := issuePhase(t, pool); got != phase.Accepting {
		t.Fatalf("after the late review the issue is in %s, want accepting", got)
	}
	if got := implementerPass(t, pool); got != before {
		t.Fatalf("the implementer's passes went from %d to %d on a review outside reviewing", before, got)
	}
}

func TestARetryResumesReviewingWithoutTakingTheGitHubVerdict(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		state, verdict string
		want           phase.Phase
	}{
		{state: "changes_requested", verdict: "pass", want: phase.Accepting},
		{state: "approved", verdict: "fail", want: phase.Implementing},
	} {
		t.Run(tc.verdict, func(t *testing.T) {
			pool := migratedPool(t)
			seedReview(t, pool, "green")
			anEarlierReviewRead(t, pool)
			engine := testEngine(config.DesignGateRootIssues, nil)
<<<<<<< HEAD
			apply := applyFacts(t, pool, engine)
			first := reviewCompletion(t, pool, "LEGION-208", headOne, tc.verdict)
			heldByFailure(t, pool, engine, first.Issue, first.Role, first.Claim)
			assertPhase(t, pool, phase.Held)
			mustTake(t, "GitHub review during the hold", apply("held-review", intake.PullRequestReview{Repo: "sjawhar/legion",
				Number: 42, State: tc.state, CommitID: headOne, HeadSHA: headOne, Author: testReviewApp,
				Submitted: submittedAt(first.Claim, headOne, first.Entry)}))
			assertPhase(t, pool, phase.Held)
			mustTake(t, "retry", apply("retry", intake.RetryOrEscalate{Issue: first.Issue, Decision: intake.RetryDecision}))
			assertPhase(t, pool, phase.Reviewing)
			if row := reviewerRow(t, pool); row.Decision != nil || row.ReviewedHead != headEarlier {
				t.Fatalf("after retry the reviewer row = %+v, want no GitHub decision and the earlier reviewed head", row)
||||||| merged common ancestors
			// Seed a stored failed-claim hold for the retry to release.
			heldByFailure(t, pool, engine, "LEGION-208", claim.RoleReviewer, "")
			for i, fact := range []intake.Fact{
				intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 11, State: tc.state, CommitID: headOne, Author: testReviewApp, Body: "the review", Submitted: roundSubmitted(t, pool, reviewClaim, headOne),
					SubmittedAt: reviewTestedAt},
				intake.RetryOrEscalate{Issue: "LEGION-208", Decision: intake.RetryDecision},
				intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1},
			} {
				if i == 0 {
					if got := issuePhase(t, pool); got != phase.Held {
						t.Fatalf("before the review the issue is in %s, want held", got)
					}
				}
				id := fmt.Sprintf("held-%d", i)
				result, err := intake.ApplyFact(ctx, countedFixturePool(pool), "test", id, fact, completion(pool, engine, id), engine)
				if err != nil || result.Refusal != nil {
					t.Fatalf("fact %d (%T) = %+v, %v", i, fact, result.Refusal, err)
				}
=======
			// Seed a stored failed-claim hold for the retry to release.
			heldByFailure(t, pool, engine, "LEGION-208", claim.RoleReviewer, "")
			for i, fact := range []intake.Fact{
				intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 11, State: tc.state, CommitID: headOne, Author: testReviewApp, Body: "the review", Submitted: roundSubmitted(t, pool, reviewClaim, headOne),
					SubmittedAt: reviewTestedAt},
				intake.RetryOrEscalate{Issue: "LEGION-208", Decision: intake.RetryDecision},
				intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1},
			} {
				if i == 0 {
					if got := issuePhase(t, pool); got != phase.Held {
						t.Fatalf("before the review the issue is in %s, want held", got)
					}
				}
				id := fmt.Sprintf("held-%d", i)
				result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "test", id, fact, completion(pool, engine, id), engine)
				if err != nil || result.Refusal != nil {
					t.Fatalf("fact %d (%T) = %+v, %v", i, fact, result.Refusal, err)
				}
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
			}
			mustTake(t, "retried reviewer's completion", apply("retried-review", reviewCompletion(t, pool, first.Issue, headOne, tc.verdict)))
			assertPhase(t, pool, tc.want)
			wantPasses := 0
			if tc.verdict == "fail" {
				wantPasses = 1
			}
			if passes := implementerPass(t, pool); passes != wantPasses {
				t.Fatalf("the implementer's passes = %d, want %d: only the completion decided the round", passes, wantPasses)
			}
		})
	}
}

<<<<<<< HEAD
||||||| merged common ancestors
// Reviews are ordered across the pull request's whole life: reopening it keeps the newest deciding
// review it has had, so an earlier review delivered again after the reopen records nothing.
func TestAReopenedPullRequestKeepsItsNewestReview(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedReview(t, pool, "green")
	engine := testEngine(config.DesignGateRootIssues, nil)
	for i, fact := range []intake.Fact{
		intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 12, State: "approved", CommitID: headOne, Author: testReviewApp, Body: "approved", Submitted: reviewerSubmitted(headOne)},
		intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: headOne},
		intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: headOne, CheckRuns: []record.AttemptRun{{Name: "ci", ID: 3}},
			Generation: 3, Snapshot: "green-again", Failing: []string{}},
		intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 11, State: "changes_requested", CommitID: headOne, Author: testReviewApp, Body: "redelivered", Submitted: reviewerSubmitted(headOne)},
		intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1},
	} {
		id := fmt.Sprintf("reopen-%d", i)
		result, err := intake.ApplyFact(ctx, countedFixturePool(pool), "test", id, fact, completion(pool, engine, id), engine)
		if err != nil || result.Refusal != nil {
			t.Fatalf("fact %d (%T) = %+v, %v", i, fact, result.Refusal, err)
		}
	}
	if got := issuePhase(t, pool); got != phase.Accepting {
		t.Fatalf("the issue is in %s, want accepting: the redelivered request for changes is older than the approval", got)
	}
}

// The reviewer can complete before its review arrives and before the issue is held from reviewing:
// the review then lands while held, and the retry that restores reviewing finds both halves of the
// round already in. It ends the round there rather than starting the reviewer again, whose second
// completion of the same commit would be refused as not new and leave the issue in reviewing.
=======
// Reviews are ordered across the pull request's whole life: reopening it keeps the newest deciding
// review it has had, so an earlier review delivered again after the reopen records nothing.
func TestAReopenedPullRequestKeepsItsNewestReview(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedReview(t, pool, "green")
	engine := testEngine(config.DesignGateRootIssues, nil)
	for i, fact := range []intake.Fact{
		intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 12, State: "approved", CommitID: headOne, Author: testReviewApp, Body: "approved", Submitted: reviewerSubmitted(headOne)},
		intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: headOne},
		intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: headOne, CheckRuns: []record.AttemptRun{{Name: "ci", ID: 3}},
			Generation: 3, Snapshot: "green-again", Failing: []string{}},
		intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 11, State: "changes_requested", CommitID: headOne, Author: testReviewApp, Body: "redelivered", Submitted: reviewerSubmitted(headOne)},
		intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1},
	} {
		id := fmt.Sprintf("reopen-%d", i)
		result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "test", id, fact, completion(pool, engine, id), engine)
		if err != nil || result.Refusal != nil {
			t.Fatalf("fact %d (%T) = %+v, %v", i, fact, result.Refusal, err)
		}
	}
	if got := issuePhase(t, pool); got != phase.Accepting {
		t.Fatalf("the issue is in %s, want accepting: the redelivered request for changes is older than the approval", got)
	}
}

// The reviewer can complete before its review arrives and before the issue is held from reviewing:
// the review then lands while held, and the retry that restores reviewing finds both halves of the
// round already in. It ends the round there rather than starting the reviewer again, whose second
// completion of the same commit would be refused as not new and leave the issue in reviewing.
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
func TestARetryEndsARoundWhoseReviewerCompletedBeforeTheHold(t *testing.T) {
	t.Parallel()
<<<<<<< HEAD
	pool := migratedPool(t)
	seedMergeStateRound(t, pool, record.MergeStateUnread)
	engine := testEngine(config.DesignGateRootIssues, nil)
	apply := applyFacts(t, pool, engine)
	report := reviewCompletion(t, pool, "LEGION-208", headOne, "pass")
	mustTake(t, "reviewer approves", apply("complete", report))
	assertPhase(t, pool, phase.Reviewing)
	heldByFailure(t, pool, engine, report.Issue, report.Role, report.Claim)
	assertPhase(t, pool, phase.Held)
	mustTake(t, "merge state during the hold", apply("clean", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42,
		HeadSHA: headOne, Base: "main", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean}))
	assertPhase(t, pool, phase.Held)
	mustTake(t, "retry takes the existing reviewer approval", apply("retry", intake.RetryOrEscalate{Issue: report.Issue, Decision: intake.RetryDecision}))
	assertPhase(t, pool, phase.Accepting)
	for _, start := range superviseRowsOf(t, pool, report.Issue, "start") {
		if start.Role == claim.RoleReviewer {
			t.Fatalf("retry restarted the reviewer despite the existing completion: %+v", start)
		}
	}
	if passes := implementerPass(t, pool); passes != 0 {
		t.Fatalf("the implementer's passes = %d, want none after a retry of an approved round", passes)
||||||| merged common ancestors
	for _, tc := range []struct {
		state string
		want  phase.Phase
		pass  int
	}{
		{state: "approved", want: phase.Accepting},
		{state: "changes_requested", want: phase.Implementing, pass: 1},
	} {
		t.Run(tc.state, func(t *testing.T) {
			pool := migratedPool(t)
			ctx := context.Background()
			seedReview(t, pool, "green")
			engine := testEngine(config.DesignGateRootIssues, nil)
			for i, fact := range []intake.Fact{
				intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1},
				intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 11, State: tc.state, CommitID: headOne, Author: testReviewApp, Body: "the review", Submitted: reviewerSubmitted(headOne)},
				intake.RetryOrEscalate{Issue: "LEGION-208", Decision: intake.RetryDecision},
			} {
				if i == 1 {
					// Seed a stored failed-claim hold after the reviewer completes.
					heldByFailure(t, pool, engine, "LEGION-208", claim.RoleReviewer, "")
				}
				id := fmt.Sprintf("early-%d", i)
				result, err := intake.ApplyFact(ctx, countedFixturePool(pool), "test", id, fact, completion(pool, engine, id), engine)
				if err != nil || result.Refusal != nil {
					t.Fatalf("fact %d (%T) = %+v, %v", i, fact, result.Refusal, err)
				}
			}
			if got := issuePhase(t, pool); got != tc.want {
				t.Fatalf("the issue is in %s, want %s", got, tc.want)
			}
			var starts int
			if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'supervise' and payload->>'op' = 'start'
				and payload->>'role' = 'reviewer' and payload->>'phase' = 'reviewing'`).Scan(&starts); err != nil {
				t.Fatal(err)
			}
			if starts != 0 {
				t.Fatalf("the retry started the reviewer %d times, want none: its round had already ended", starts)
			}
			if pass := implementerPass(t, pool); pass != tc.pass {
				t.Fatalf("the implementer's passes = %d, want %d: the round ended once", pass, tc.pass)
			}
		})
=======
	for _, tc := range []struct {
		state string
		want  phase.Phase
		pass  int
	}{
		{state: "approved", want: phase.Accepting},
		{state: "changes_requested", want: phase.Implementing, pass: 1},
	} {
		t.Run(tc.state, func(t *testing.T) {
			pool := migratedPool(t)
			ctx := context.Background()
			seedReview(t, pool, "green")
			engine := testEngine(config.DesignGateRootIssues, nil)
			for i, fact := range []intake.Fact{
				intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1},
				intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 11, State: tc.state, CommitID: headOne, Author: testReviewApp, Body: "the review", Submitted: reviewerSubmitted(headOne)},
				intake.RetryOrEscalate{Issue: "LEGION-208", Decision: intake.RetryDecision},
			} {
				if i == 1 {
					// Seed a stored failed-claim hold after the reviewer completes.
					heldByFailure(t, pool, engine, "LEGION-208", claim.RoleReviewer, "")
				}
				id := fmt.Sprintf("early-%d", i)
				result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "test", id, fact, completion(pool, engine, id), engine)
				if err != nil || result.Refusal != nil {
					t.Fatalf("fact %d (%T) = %+v, %v", i, fact, result.Refusal, err)
				}
			}
			if got := issuePhase(t, pool); got != tc.want {
				t.Fatalf("the issue is in %s, want %s", got, tc.want)
			}
			var starts int
			if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'supervise' and payload->>'op' = 'start'
				and payload->>'role' = 'reviewer' and payload->>'phase' = 'reviewing'`).Scan(&starts); err != nil {
				t.Fatal(err)
			}
			if starts != 0 {
				t.Fatalf("the retry started the reviewer %d times, want none: its round had already ended", starts)
			}
			if pass := implementerPass(t, pool); pass != tc.pass {
				t.Fatalf("the implementer's passes = %d, want %d: the round ended once", pass, tc.pass)
			}
		})
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	}
}

func TestAReopenedPullRequestDoesNotTakeARedeliveredGitHubReview(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedMergeStateRound(t, pool, record.MergeStateUnread)
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
	report := reviewCompletion(t, pool, "LEGION-208", headOne, "pass")
	mustTake(t, "reviewer approval", apply("approve", report))
	mustTake(t, "reopen", apply("reopen", intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", HeadSHA: headOne, Reopened: true}))
	mustTake(t, "redelivered rejection", apply("redelivered", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 11,
		State: "changes_requested", CommitID: headOne, Author: testReviewApp, Submitted: submittedAt(report.Claim, headOne, report.Entry)}))
	if got := reviewerDecision(t, pool); got == nil || got.State != "approved" || got.Head != headOne {
		t.Fatalf("decision after reopen and redelivery = %+v, want the completion's approval at %s", got, headOne)
	}
	mustTake(t, "merge state", apply("clean", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42,
		HeadSHA: headOne, Base: "main", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean}))
	assertPhase(t, pool, phase.Accepting)
}

func TestARetryOfAStuckRoundTellsTheReviewerWhy(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedMergeStateRound(t, pool, record.MergeStateBehind)
	engine := testEngine(config.DesignGateRootIssues, nil)
	apply := applyFacts(t, pool, engine)
	report := reviewCompletion(t, pool, "LEGION-208", headOne, "pass")
	for i, fact := range []intake.Fact{
		report,
		intake.RetryOrEscalate{Issue: "LEGION-208", Decision: intake.RetryDecision},
	} {
		if i == 1 {
			// Seed a stored failed-claim hold after the reviewer completes.
			heldByFailure(t, pool, engine, "LEGION-208", claim.RoleReviewer, "")
		}
		if result := apply(fmt.Sprintf("stuck-%d", i), fact); result.Refusal != nil {
			t.Fatalf("fact %d (%T) was refused: %+v", i, fact, result.Refusal)
		}
	}
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("the issue is in %s, want reviewing", got)
	}
	told := reviewStuckNotices(t, pool)
	if len(told) != 1 {
		t.Fatalf("the architect was told %d times (%+v), want once: at the completion, not at the retry", len(told), told)
	}
	var task string
	if err := pool.QueryRow(t.Context(), `select payload->>'task' from outbox where kind = 'supervise' and payload->>'op' = 'start'
		and payload->>'role' = 'reviewer' order by id desc limit 1`).Scan(&task); err != nil {
		t.Fatalf("read the reviewer's retry task: %v", err)
	}
	if !strings.Contains(task, told[0].Reason) {
		t.Fatalf("the reviewer's retry task = %q, want it to carry the reason the architect was told, %q", task, told[0].Reason)
	}
}

func TestARetryOfAHoldWithASettledHeadRestoresThePhase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		from   phase.Phase
		status string
	}{
		{from: phase.Testing, status: "testing"},
		{from: phase.Retro, status: "retro"},
		{from: phase.Merging, status: "retro"},
	} {
		t.Run(string(tc.from), func(t *testing.T) {
			pool := migratedPool(t)
			role := recordtest.LineRole(tc.from)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
				Phase: tc.from, Generation: 1, Status: tc.status, Rank: "U"}, tc.from)
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
				Number: 42, Branch: "legion/LEGION-208", HeadSHA: headOne})
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
			if role != claim.RoleImplementer {
				seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: role, Claim: claim.Token(string(role) + "-claim")})
			}
			engine := testEngine(config.DesignGateRootIssues, nil)
			apply := applyFacts(t, pool, engine)
			// Seed a stored failed-claim hold before applying the review facts.
			heldByFailure(t, pool, engine, "LEGION-208", role, "")
			for i, fact := range []intake.Fact{
				intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: headOne, CheckRuns: []record.AttemptRun{{Name: "lint", ID: 1}},
					Generation: 1, Snapshot: "red-head", Failing: []string{"lint"}},
				intake.RetryOrEscalate{Issue: "LEGION-208", Decision: intake.RetryDecision},
			} {
				if result := apply(fmt.Sprintf("held-red-%d", i), fact); result.Refusal != nil {
					t.Fatalf("fact %d (%T) was refused: %+v", i, fact, result.Refusal)
				}
			}
			if got := issuePhase(t, pool); got != tc.from {
				t.Fatalf("the issue is in %s, want %s restored: a settlement moves nothing", got, tc.from)
			}
			if got := noticeKinds(t, pool, "LEGION-208"); containsNotice(got, "checks-red") {
				t.Fatalf("notices %v, want no checks-red", got)
			}
			// A start is two rows (workflow.StartOrOwe) and only the one carrying the task is the
			// start: the other is the relaunch, which brings the role's session back and asks it
			// nothing.
			starts := func(role claim.Role) int {
				var n int
				if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = 'supervise' and payload->>'op' = 'start'
					and payload->>'role' = $1 and coalesce(payload->>'task', '') <> ''`, string(role)).Scan(&n); err != nil {
					t.Fatalf("count the %s's starts: %v", role, err)
				}
				return n
			}
			if starts(role) != 1 {
				t.Fatalf("the retry started the %s %d times, want once: the restored phase is its own", role, starts(role))
			}
			if role != claim.RoleImplementer && starts(claim.RoleImplementer) != 0 {
				t.Fatalf("the retry started the implementer %d times, want none: nothing sent the work back", starts(claim.RoleImplementer))
			}
		})
	}
}

func TestALateGitHubApprovalDoesNotEndAReviewWaitingOnMergeState(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedMergeStateRound(t, pool, record.MergeStateUnread)
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
	report := reviewCompletion(t, pool, "LEGION-208", headOne, "pass")
	mustTake(t, "reviewer approval", apply("complete", report))
	before := reviewerDecision(t, pool)
	if before == nil || before.State != "approved" || before.Head != headOne {
		t.Fatalf("the completion recorded %+v, want approval at %s", before, headOne)
	}
	mustTake(t, "late GitHub approval", apply("late", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42,
		State: "approved", CommitID: headOne, HeadSHA: headOne, Author: testReviewApp, Body: "the GitHub approval",
		Submitted: submittedAt(report.Claim, headOne, report.Entry)}))
	assertPhase(t, pool, phase.Reviewing)
	if after := reviewerDecision(t, pool); !reflect.DeepEqual(after, before) {
		t.Fatalf("decision after GitHub review = %+v, want unchanged %+v", after, before)
	}
	mustTake(t, "merge state", apply("clean", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42,
		HeadSHA: headOne, Base: "main", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean}))
	assertPhase(t, pool, phase.Accepting)
}

func TestNoGitHubReviewDecidesTheRoundInEitherMode(t *testing.T) {
	t.Parallel()
	for _, comment := range []bool{false, true} {
		t.Run(fmt.Sprintf("comment reviews %t", comment), func(t *testing.T) {
			pool := migratedPool(t)
			seedReview(t, pool, "green")
			engine := testEngine(config.DesignGateRootIssues, nil)
			engine.cfg.CommentReviews = comment
			apply := applyFacts(t, pool, engine)
			report := reviewCompletion(t, pool, "LEGION-208", headOne, "pass")
			for i, review := range []intake.PullRequestReview{
				{State: "approved", Author: testReviewApp, Submitted: submittedAt(report.Claim, headOne, report.Entry)},
				{State: "changes_requested", Author: testReviewApp, Submitted: submittedAt(report.Claim, headOne, report.Entry)},
				{State: "commented", Author: testReviewApp, Submitted: submittedAt(report.Claim, headOne, report.Entry)},
				{State: "approved", Author: "a-writer", AuthorCanWrite: true},
				{State: "changes_requested", Author: "a-writer", AuthorCanWrite: true},
				{State: "approved", Author: "a-reader"},
				{State: "changes_requested", Author: "a-reader"},
				{State: "approved", Author: "another-app[bot]"},
			} {
				review.Repo, review.Number, review.ID, review.CommitID, review.HeadSHA = "sjawhar/legion", 42, int64(i+1), headOne, headOne
				review.SubmittedAt = reviewTestedAt.Add(time.Duration(i) * time.Minute)
				mustTake(t, "GitHub review", apply(fmt.Sprintf("review-%d", i), review))
				assertPhase(t, pool, phase.Reviewing)
				if row := reviewerRow(t, pool); row.Completed() || row.Decision != nil || row.ReviewedHead != "" {
					t.Fatalf("review %d changed the reviewer's row: %+v", i, row)
				}
			}
			if told := reviewStuckNotices(t, pool); len(told) != 0 {
				t.Fatalf("GitHub reviews wrote review-stuck notices: %+v", told)
			}
			mustTake(t, "reviewer approval", apply("complete", report))
			assertPhase(t, pool, phase.Accepting)
		})
	}
}

func TestARoundStuckOnOtherCodeNamesWhatEndsIt(t *testing.T) {
	t.Parallel()
	for _, comment := range []bool{false, true} {
		t.Run(fmt.Sprintf("comment reviews %t", comment), func(t *testing.T) {
			t.Parallel()
			engine := testEngine(config.DesignGateRootIssues, nil)
			engine.cfg.CommentReviews = comment
			pool := migratedPool(t)
			root := reviewRoot()
			seedAt(t, pool, root, phase.Reviewing)
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: root.Repo,
				Number: 42, Branch: claim.IssueBranch(root.Key), Base: root.DefaultBranch, HeadSHA: headTwo, Failing: []string{}})
			seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, StepTask: "default", StepPlace: 4,
				HandoffCommit: headOne, HandoffRecord: "review-1", HandoffVersion: 1, CompletedAt: reviewTestedAt, Verdict: "pass",
				Decision: &record.ReviewDecision{State: "approved", Head: headOne, Entry: 1}})
			var reason string
			onTask(t, pool, engine, root.Key, "default", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				var err error
				reason, err = engine.coreEvents.StuckReason(ctx, tx, root.Key, s.taskID.String())
				return err
			})
			if !strings.Contains(reason, "the reviewer approved "+headOne) || !strings.Contains(reason, "does not approve head "+headTwo) {
				t.Fatalf("the stuck reason %q must name the approval of %s set aside at %s", reason, headOne, headTwo)
			}
			if !strings.Contains(reason, "handoff_complete") || !strings.Contains(reason, "approve or changes and commit "+headTwo) {
				t.Fatalf("the stuck reason %q must name handoff_complete and the current head %s", reason, headTwo)
			}
		})
	}
}

func TestAGitHubApprovalCannotDecideEvenAfterItsHeadArrives(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReview(t, pool, "green")
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
	report := reviewCompletion(t, pool, "LEGION-208", headTwo, "pass")
	approval := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headTwo, HeadSHA: headTwo,
		Author: testReviewApp, Submitted: submittedAt(report.Claim, headTwo, report.Entry)}
	mustTake(t, "early GitHub approval", apply("early", approval))
	if result := apply("early-completion", report); refusalCode(result) != "REVIEW_HEAD_MOVED" {
		t.Fatalf("approval before the head arrived = %+v, want REVIEW_HEAD_MOVED", result.Refusal)
	}
	mustTake(t, "head arrives", apply("sync", intake.PullRequestSynchronized{Repo: approval.Repo, Number: approval.Number,
		Branch: "legion/LEGION-208", HeadSHA: headTwo, Before: headOne}))
	mustTake(t, "merge state", apply("clean", intake.PullRequestMergeability{Repo: approval.Repo, Number: approval.Number,
		HeadSHA: headTwo, Base: "main", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean}))
	mustTake(t, "redelivered GitHub approval", apply("redelivered", approval))
	assertPhase(t, pool, phase.Reviewing)
	if row := reviewerRow(t, pool); row.Decision != nil || row.Completed() {
		t.Fatalf("reviewer row after redelivery = %+v, want no decision or completion", row)
	}
	mustTake(t, "current head approval", apply("complete", reviewCompletion(t, pool, "LEGION-208", headTwo, "pass")))
	assertPhase(t, pool, phase.Accepting)
}

// reviewStuckNotices is every review-stuck notice the outbox holds, in order.
func reviewStuckNotices(t *testing.T, pool *pgxpool.Pool) []record.Notice {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select coalesce(payload->>'role', ''), coalesce(payload->>'phase', ''), coalesce(payload->>'summary', ''),
		coalesce(payload->>'reason', ''), coalesce(payload->>'topic', '')
		from outbox where kind = 'notice' and payload->>'kind' = 'review-stuck' order by id`)
	if err != nil {
		t.Fatalf("read review-stuck notices: %v", err)
	}
	defer rows.Close()
	notices := []record.Notice{}
	for rows.Next() {
		notice := record.Notice{Kind: "review-stuck"}
		if err := rows.Scan(&notice.Role, &notice.Phase, &notice.Summary, &notice.Reason, &notice.Topic); err != nil {
			t.Fatalf("scan review-stuck notice: %v", err)
		}
		notices = append(notices, notice)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate review-stuck notices: %v", err)
	}
	return notices
}

// reviewClaim is LEGION-208's reviewer claim as the daemon names it here, the reviewer role's own
// token claim.NewToken spells for the issue's project, key and role: the claim of the worker on the
// reviewer's step where no plan row names another (the workflow's reviewersClaim), the claim the
// fixtures record the reviewer's session on, and the claim each of the reviewer's completions
// carries, as the claim a reviewer's agent completes under does.
const reviewClaim claim.Token = "legion-legion-legion-208-reviewer"

// Keep the role row unclaimed so authorization has to read the run, not the row.
func seedRoundOneRows(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer})
	roundOne := record.RunEntry{Entry: 1, Task: "Continue root. Issue: LEGION-208. Phase: reviewing. Pull request: sjawhar/legion#42."}
	if !roundEntryOnOpenRun(t, pool, "LEGION-208", claim.RoleReviewer, roundOne, seededRaisedAt) {
		seedEntry(t, pool, "LEGION-208", claim.RoleReviewer, roundOne, seededRaisedAt)
	}
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleImplementer)})
	seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
}

// roundEntryOnOpenRun writes entry, raised at raised, on role's open run of key at its generation,
// as the start that opened that run writes them (record.RunStart's Entry and StartedAt, and the
// moment of the record it keeps), and answers whether role works such a run. The run keeps its
// count, and so the id of its record, where a second start of its place (seedEntry) would end it
// and count the next.
func roundEntryOnOpenRun(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, entry record.RunEntry, raised time.Time) bool {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `update step_starts set entry = $3, entry_task = $4, given_task = $5, started_at = $6,
			record = jsonb_set(record, '{started_at}', to_jsonb($6::timestamptz))
		where issue = $1 and role = $2 and run = 'open' and generation = (select generation from issues where key = $1)`,
		key, string(role), entry.Entry, entry.Task, entry.Given, raised)
	if err != nil || tag.RowsAffected() > 1 {
		t.Fatalf("write entry %d on the %s's open run of %s: %d rows, %v", entry.Entry, role, key, tag.RowsAffected(), err)
	}
	return tag.RowsAffected() == 1
}

// seedClaimSession records the reviewer claim's session identity (seedClaimSessionAs).
func seedClaimSession(t *testing.T, pool *pgxpool.Pool, token claim.Token, session string) {
	t.Helper()
	seedClaimSessionAs(t, pool, token, claim.RoleReviewer, session)
}

// seedClaimSessionAs records the claim token, of role, with its session identity. A claim's
// recorded role is its agent's own role (pods.AgentRoleSQL), so role is the role of the agent's
// first step. It proves no started step: that needs the entry's task on the role's run. A row
// already seeded takes the given session, so separate claim and session fixtures do not collide.
func seedClaimSessionAs(t *testing.T, pool *pgxpool.Pool, token claim.Token, role claim.Role, session string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'LEGION', 'LEGION-208', 'LEGION-208', $3, 1, $2, '', 'working', 0, 0, 0, 0)
		on conflict (token) do update set session = excluded.session`,
		string(token), session, string(role)); err != nil {
		t.Fatalf("seed the claim's session: %v", err)
	}
}

func reviewerDecision(t *testing.T, pool *pgxpool.Pool) *record.ReviewDecision {
	t.Helper()
	return phaseRowOf(t, pool, claim.RoleReviewer).Decision
}

func TestAReviewAppReviewForAnotherClaimOrWithoutARecordIsSetAside(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReview(t, pool, "green")
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
	report := reviewCompletion(t, pool, "LEGION-208", headOne, "pass")
	other := wakeTokenOf(t, report.Issue, claim.RoleTester)
	for i, submitted := range []*record.SubmittedReview{submittedAt(other, headOne, report.Entry), nil} {
		mustTake(t, "GitHub review", apply(fmt.Sprintf("review-%d", i), intake.PullRequestReview{Repo: "sjawhar/legion",
			Number: 42, ID: int64(i + 1), State: "approved", CommitID: headOne, Author: testReviewApp, Submitted: submitted}))
		assertPhase(t, pool, phase.Reviewing)
		if row := reviewerRow(t, pool); row.Decision != nil || row.Completed() {
			t.Fatalf("GitHub review %d changed the reviewer's row: %+v", i, row)
		}
	}
	mustTake(t, "the reviewer completes", apply("complete", report))
	assertPhase(t, pool, phase.Accepting)
}

func TestAnActiveReviewerMustSendItsVerdictAndCommit(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReview(t, pool, "green")
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
	report := reviewCompletion(t, pool, "LEGION-208", headOne, "pass")
	for _, tc := range []struct {
		name, verdict, commit, refusal string
	}{
		{name: "missing commit", verdict: "pass", refusal: "VERDICT_COMMIT_REQUIRED"},
		{name: "missing verdict", commit: headOne, refusal: "REVIEWER_VERDICT_REQUIRED"},
	} {
		invalid := report
		invalid.Verdict, invalid.Commit = tc.verdict, tc.commit
		if result := apply(tc.name, invalid); refusalCode(result) != tc.refusal {
			t.Fatalf("%s: got %+v, want %s", tc.name, result.Refusal, tc.refusal)
		}
		assertPhase(t, pool, phase.Reviewing)
		if row := reviewerRow(t, pool); row.Claim != "" || row.Completed() || row.Decision != nil {
			t.Fatalf("%s changed the reviewer's row: %+v", tc.name, row)
		}
	}
	mustTake(t, "the reviewer approves with the commit", apply("complete", report))
	assertPhase(t, pool, phase.Accepting)
	if result := apply("complete", report); !result.Duplicate || result.Refusal != nil {
		t.Fatalf("retry of the accepted completion = %+v, want a duplicate without a refusal", result)
	}
}

func TestGitHubCommentsDoNotRetellAStuckRound(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedMergeStateRound(t, pool, record.MergeStateBehind)
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
	report := reviewCompletion(t, pool, "LEGION-208", headOne, "pass")
	mustTake(t, "the reviewer completes", apply("complete", report))
	before := reviewStuckNotices(t, pool)
	if len(before) != 1 {
		t.Fatalf("the reviewer completion told the architect %+v, want one notice", before)
	}
	for i, who := range []claim.Token{report.Claim, wakeTokenOf(t, report.Issue, claim.RoleTester)} {
		mustTake(t, "the GitHub comment", apply(fmt.Sprintf("comment-%d", i), intake.PullRequestReview{Repo: "sjawhar/legion",
			Number: 42, ID: int64(i + 1), State: "commented", CommitID: headOne, HeadSHA: headOne, Author: testReviewApp,
			Body: "one more thought", Submitted: submittedAt(who, headOne, report.Entry), SubmittedAt: reviewTestedAt.Add(time.Minute)}))
	}
<<<<<<< HEAD
	if got := reviewStuckNotices(t, pool); !reflect.DeepEqual(got, before) {
		t.Fatalf("review-stuck notices after GitHub comments = %+v, want unchanged %+v", got, before)
||||||| merged common ancestors
	complete(t, pool, engine, "complete", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim,
		Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1})
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the reviewer completed the issue is in %s, want reviewing: the round is stuck", got)
	}
	told := reviewStuckNotices(t, pool)
	want := "a review that would otherwise have decided this round was set aside - it was submitted at " + headEarlier + ", not the head " + headOne
	if len(told) != 1 || !strings.Contains(told[0].Reason, want) {
		t.Fatalf("review-stuck notices %+v, want one naming the refusal %q", told, want)
	}
}

// A round opens with no refusal of the round before it: the refusal lives with the reviewer's
// decision, which every entry into reviewing clears (clearHandoff), so the stuck notice of a
// second round names only what that round was refused. Round 1 is refused for its head, the
// architect's send-back takes the work through implementing and testing, and round 2's reviewer
// completes with no review at all.
func TestANewRoundInheritsNoRefusal(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReviewOf(t, pool, headOne, "green")
	engine := testEngine(config.DesignGateRootIssues, nil)
	apply := applyFacts(t, pool, engine)
	apply("stale-approval", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1, State: "approved", CommitID: headOne,
		Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headEarlier), SubmittedAt: time.Date(2026, 9, 22, 23, 59, 0, 0, time.UTC)})
	apply("request-changes", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 2, State: "changes_requested", CommitID: headOne,
		Author: testReviewApp, Body: "fix the widget", Submitted: reviewerSubmitted(headOne), SubmittedAt: time.Date(2026, 9, 23, 0, 1, 0, 0, time.UTC)})
	if got := issuePhase(t, pool); got != phase.Implementing {
		t.Fatalf("after the request for changes the issue is in %s, want implementing", got)
	}
	if result := complete(t, pool, engine, "implementer", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleImplementer),
		Summary: "fixed", Commit: "round-2", HandoffRecord: "implement-2", HandoffVersion: 2}); result.Refusal != nil {
		t.Fatalf("round 2's implementer was refused: %+v", result.Refusal)
	}
	assertPhase(t, pool, phase.Testing)
	if result := complete(t, pool, engine, "tester", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleTester),
		Summary: "tested", Verdict: "pass", HandoffRecord: "test-2", HandoffVersion: 2}); result.Refusal != nil {
		t.Fatalf("round 2's tester was refused: %+v", result.Refusal)
=======
	complete(t, pool, engine, "complete", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim,
		Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1})
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the reviewer completed the issue is in %s, want reviewing: the round is stuck", got)
	}
	told := reviewStuckNotices(t, pool)
	want := "a review that would otherwise have decided this round was set aside - it was submitted at " + headEarlier + ", not the head " + headOne
	if len(told) != 1 || !strings.Contains(told[0].Reason, want) {
		t.Fatalf("review-stuck notices %+v, want one naming the refusal %q", told, want)
	}
}

// A round opens with no refusal of the round before it: the refusal lives with the reviewer's
// decision, which every entry into reviewing clears (clearHandoff), so the stuck notice of a
// second round names only what that round was refused. Round 1 is refused for its head, the
// architect's send-back takes the work through implementing and testing, and round 2's reviewer
// completes with no review at all.
func TestANewRoundInheritsNoRefusal(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReviewOf(t, pool, headOne, "green")
	engine := testEngine(config.DesignGateRootIssues, nil)
	apply := applyFacts(t, pool, engine)
	apply("stale-approval", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1, State: "approved", CommitID: headOne,
		Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headEarlier), SubmittedAt: time.Date(2026, 9, 22, 23, 59, 0, 0, time.UTC)})
	apply("request-changes", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 2, State: "changes_requested", CommitID: headOne,
		Author: testReviewApp, Body: "fix the widget", Submitted: reviewerSubmitted(headOne), SubmittedAt: time.Date(2026, 9, 23, 0, 1, 0, 0, time.UTC)})
	if got := issuePhase(t, pool); got != phase.Implementing {
		t.Fatalf("after the request for changes the issue is in %s, want implementing", got)
	}
	// Round 2's implementer reports headOne, the head the pull request still stands at: no push
	// here moves it, and round 1's refusal was of headEarlier.
	if result := complete(t, pool, engine, "implementer", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleImplementer),
		Summary: "fixed", Commit: headOne, HandoffRecord: "implement-2", HandoffVersion: 2}); result.Refusal != nil {
		t.Fatalf("round 2's implementer was refused: %+v", result.Refusal)
	}
	assertPhase(t, pool, phase.Testing)
	if result := complete(t, pool, engine, "tester", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleTester),
		Summary: "tested", Verdict: "pass", HandoffRecord: "test-2", HandoffVersion: 2}); result.Refusal != nil {
		t.Fatalf("round 2's tester was refused: %+v", result.Refusal)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	}
	assertPhase(t, pool, phase.Reviewing)
}

func TestAPersonsGitHubReviewDoesNotDecideWhenTheReviewerHasNoSession(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReview(t, pool, "green")
	seedClaimSession(t, pool, reviewClaim, "")
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
	mustTake(t, "a writer's approval", apply("writer-approval", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42,
		ID: 1, State: "approved", CommitID: headOne, Author: "a-writer", AuthorCanWrite: true, Body: "looks good"}))
	assertPhase(t, pool, phase.Reviewing)
	if row := reviewerRow(t, pool); row.Decision != nil || row.ReviewedHead != "" {
		t.Fatalf("a writer's review changed the reviewer's row: %+v", row)
	}
	mustTake(t, "the reviewer requests changes", apply("complete", reviewCompletion(t, pool, "LEGION-208", headOne, "fail")))
	assertPhase(t, pool, phase.Implementing)
}

func TestARequestForChangesNamingAnOlderHeadIsRefused(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReview(t, pool, "green")
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
	report := reviewCompletion(t, pool, "LEGION-208", headEarlier, "fail")
	if result := apply("old-head", report); refusalCode(result) != "REVIEW_HEAD_MOVED" {
		t.Fatalf("rejection of the older head = %+v, want REVIEW_HEAD_MOVED", result.Refusal)
	}
	assertPhase(t, pool, phase.Reviewing)
	if row := reviewerRow(t, pool); row.Decision != nil || row.Completed() || row.ReviewedHead != "" {
		t.Fatalf("the refused completion changed the reviewer's row: %+v", row)
	}
	if got := implementerPass(t, pool); got != 0 {
		t.Fatalf("the implementer's passes = %d, want 0", got)
	}
	report.Commit = headOne
	mustTake(t, "the reviewer rejects the current head", apply("complete", report))
	assertPhase(t, pool, phase.Implementing)
}

// A push the record's bound lets go - the oldest of more pushes waiting for a link than the bound
// keeps, each behind a webhook that never arrived - is logged as a warning that names it, once, by
// the push that let it go: the move it would have linked into is judged without it.
func TestAPushTheBoundLetsGoIsWarnedByName(t *testing.T) {
	t.Parallel()
	const message = "workflow: a pull request holds the most pushes waiting for a link; the oldest is let go"
	pool := migratedPool(t)
	seedReviewOf(t, pool, "head", "green")
	var logged bytes.Buffer
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logged, nil))))
	// Sixteen pushes of a line the branch never takes are the most the record keeps waiting
	// (classify's maxWaitingPushes); the seventeenth lets the first go.
	for i := 1; i <= 17; i++ {
		logged.Reset()
		if result := apply(fmt.Sprintf("push-%d", i), pushedFromTo(fmt.Sprintf("x%d", i-1), fmt.Sprintf("x%d", i), "legion-implementer[bot]")); result.Refusal != nil {
			t.Fatalf("push %d was refused: %+v", i, result.Refusal)
		}
		var warned []string
		for _, line := range strings.Split(logged.String(), "\n") {
			if strings.Contains(line, message) {
				warned = append(warned, line)
			}
		}
		if i < 17 {
			if len(warned) != 0 {
				t.Fatalf("push %d of 16 waiting warned %q, want nothing", i, warned)
			}
			continue
		}
		if len(warned) != 1 {
			t.Fatalf("the push past the bound warned %d times (%q), want once", len(warned), warned)
		}
		for _, want := range []string{"level=WARN", "issue=LEGION-208", "pullRequest=42", "before=x0", "after=x1"} {
			if !strings.Contains(warned[0], want) {
				t.Fatalf("the warning %q does not name %s, want the push let go named", warned[0], want)
			}
		}
	}
}

// A pull request holds at most seventeen pushes of the same two heads on their way, before their
// move is made (classify's maxCopies): the eighteenth lets the oldest after the first go, logged as
// a warning that names it, once, and no push waiting for a link is let go with it.
func TestACopyOfTwoHeadsOnTheirWayLetGoIsWarnedByName(t *testing.T) {
	t.Parallel()
	const message = "workflow: a pull request holds the most pushes of the same two heads on their way; the oldest after the first is let go"
	pool := migratedPool(t)
	seedReviewOf(t, pool, "head", "green")
	var logged bytes.Buffer
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logged, nil))))
	for i := 1; i <= 18; i++ {
		logged.Reset()
		if result := apply(fmt.Sprintf("push-%d", i), pushedFromTo("head", "h1", "legion-implementer[bot]")); result.Refusal != nil {
			t.Fatalf("push %d was refused: %+v", i, result.Refusal)
		}
		var warned []string
		for _, line := range strings.Split(logged.String(), "\n") {
			if strings.Contains(line, "let go") {
				warned = append(warned, line)
			}
		}
		if i < 18 {
			if len(warned) != 0 {
				t.Fatalf("copy %d of 17 warned %q, want nothing", i, warned)
			}
			continue
		}
		if len(warned) != 1 || !strings.Contains(warned[0], message) {
			t.Fatalf("the copy past the bound warned %q, want the one copy let go", warned)
		}
		for _, want := range []string{"level=WARN", "issue=LEGION-208", "pullRequest=42", "before=head", "after=h1"} {
			if !strings.Contains(warned[0], want) {
				t.Fatalf("the warning %q does not name %s, want the copy let go named", warned[0], want)
			}
		}
	}
}

// A move holds at most sixteen later pushes of its two heads (classify's maxRepeats), each the
// move made again or its push delivered again; the seventeenth lets the oldest go, logged as a
// warning that names it, once, and no push waiting for a link is let go with it.
func TestARepeatAMoveLetsGoIsWarnedByName(t *testing.T) {
	t.Parallel()
	const message = "workflow: a move holds the most pushes of its two heads made again; the oldest is let go"
	pool := migratedPool(t)
	seedReviewOf(t, pool, "head", "green")
	var logged bytes.Buffer
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logged, nil))))
	if result := apply("push-0", pushedFromTo("head", "h1", "legion-implementer[bot]")); result.Refusal != nil {
		t.Fatalf("the first push was refused: %+v", result.Refusal)
	}
	if result := apply("sync", intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Before: "head", HeadSHA: "h1"}); result.Refusal != nil {
		t.Fatalf("h1's synchronize was refused: %+v", result.Refusal)
	}
	for i := 1; i <= 17; i++ {
		logged.Reset()
		pusher := "legion-implementer[bot]"
		if i%2 == 0 {
			pusher = testReviewApp
		}
		if result := apply(fmt.Sprintf("push-%d", i), pushedFromTo("head", "h1", pusher)); result.Refusal != nil {
			t.Fatalf("push %d was refused: %+v", i, result.Refusal)
		}
		var warned []string
		for _, line := range strings.Split(logged.String(), "\n") {
			if strings.Contains(line, message) || strings.Contains(line, "waiting for a link") {
				warned = append(warned, line)
			}
		}
		if i < 17 {
			if len(warned) != 0 {
				t.Fatalf("repeat %d of 16 warned %q, want nothing", i, warned)
			}
			continue
		}
		if len(warned) != 1 || !strings.Contains(warned[0], message) {
			t.Fatalf("the repeat past the bound warned %q, want the one repeat let go", warned)
		}
		for _, want := range []string{"level=WARN", "issue=LEGION-208", "pullRequest=42", "before=head", "after=h1"} {
			if !strings.Contains(warned[0], want) {
				t.Fatalf("the warning %q does not name %s, want the repeat let go named", warned[0], want)
			}
		}
	}
}

// keyedReviewClaim is the claim of an agent that started as LEGION-208's tester and works its
// reviewer's step: its claim is the tester role's token while it works that step.
const keyedReviewClaim claim.Token = "legion-legion-legion-208-tester"

func TestTheClaimOnTheReviewersStepDecidesTheRoundByItsOwnClaim(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedIssue(t, pool, reviewRoot())
	seedStepRun(t, pool, "LEGION-208", 1, []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}, 4, keyedReviewClaim)
	seedReviewHead(t, pool, headOne, "green", "ci")
	row := reviewerRow(t, pool)
	row.StepTask, row.StepPlace, row.Claim = "a", 4, keyedReviewClaim
	seedPhase(t, pool, row)
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
	report := reviewCompletion(t, pool, "LEGION-208", headOne, "fail")
	if report.Claim != keyedReviewClaim {
		t.Fatalf("the review run works under %s, want %s", report.Claim, keyedReviewClaim)
	}
	wrong := report
	wrong.Claim = reviewClaim
	if result := apply("role-token", wrong); refusalCode(result) != "HANDOFF_NOT_THE_STEPS_WORKER" {
		t.Fatalf("completion from the reviewer role's token = %+v, want HANDOFF_NOT_THE_STEPS_WORKER", result.Refusal)
	}
	assertPhase(t, pool, phase.Reviewing)
	if got := reviewerRow(t, pool); got.Decision != nil || got.ReviewedHead != "" {
		t.Fatalf("completion from the wrong claim changed the reviewer row: %+v", got)
	}
	mustTake(t, "the working claim's completion", apply("working-claim", report))
	assertPhase(t, pool, phase.Implementing)
	if got := reviewerRow(t, pool); got.Decision == nil || got.Decision.State != "changes_requested" ||
		got.Decision.Head != headOne || got.ReviewedHead != headOne {
		t.Fatalf("reviewer row = %+v, want the working claim's rejection at %s", got, headOne)
	}
}

func TestASettlementOfAnUnrecordedHeadAsksAMergeStateRead(t *testing.T) {
	t.Parallel()
	for _, at := range []phase.Phase{phase.Implementing, phase.Testing, phase.Reviewing, phase.Accepting, phase.Retro, phase.Merging} {
		for _, head := range []string{headOne, headTwo} {
			t.Run(string(at)+"/"+head, func(t *testing.T) {
				pool := migratedPool(t)
				seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main",
					GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Phase: at,
					Generation: 1, Status: "in_progress", Rank: "U"})
				seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208",
					Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main", HeadSHA: headOne})
				seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
				var asked []PullRequestKey
				engine := New(record.NewStore(), Config{Project: "LEGION", Repositories: testRepositories,
					ReadMergeState: func(pr PullRequestKey) { asked = append(asked, pr) }}, nil, testCore)
				// Boot through the existing fixture before counting this settlement's commit hook.
				bootBefore(t, pool, engine)
				asked = nil
				applyFacts(t, pool, engine)("checks-at-"+head, intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42,
					HeadSHA: head, Generation: 1, Snapshot: "settled", Failing: []string{}, Cancelled: []string{},
					CheckRuns: []record.AttemptRun{{Name: "unit", ID: 1, Head: head, Conclusion: record.RunSucceeded}}})
				want := 0
				if head != headOne {
					want = 1
				}
				if len(asked) != want {
					t.Fatalf("a settlement of %s in %s asked for %v, want %d reads", head, at, asked, want)
				}
				if want == 1 && (asked[0].Repo != "sjawhar/legion" || asked[0].Number != 42) {
					t.Fatalf("the settlement asked for %+v, want sjawhar/legion#42", asked[0])
				}
			})
		}
	}
}

// A forward merge keeps the verdict at the reviewed head, but the read it owes is for the new head.
func TestACarriedApprovalAsksTheReadItsRoundWaitsOn(t *testing.T) {
	t.Parallel()
	for _, carried := range []bool{false, true} {
		t.Run(fmt.Sprintf("carried=%t", carried), func(t *testing.T) {
			pool := migratedPool(t)
			seedMergeStateRound(t, pool, record.MergeStateBlocked)
			waiting := record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
				Number: 42, Branch: "legion/LEGION-208", Base: "main", HeadSHA: headOne, Failing: []string{}, Cancelled: []string{},
				Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateBlocked}
			approved := headOne
			if carried {
				approved = headEarlier
			}
			waiting.Approval = &record.Approval{Yes: true, Head: approved}
			seedPR(t, pool, waiting)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim,
				CompletedAt: reviewTestedAt, HandoffRecord: "review-1", HandoffVersion: 1, Verdict: "pass", HandoffCommit: approved,
				Decision: &record.ReviewDecision{State: "approved", Head: approved, Entry: 1}})
			var asked []string
			engine := New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(),
				Linger: time.Hour, ReviewAppLogin: testReviewApp, Repositories: testRepositories,
				Clock:          func() time.Time { return time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC) },
				ReadMergeState: func(pr PullRequestKey) { asked = append(asked, prName(pr.Repo, pr.Number)) }}, nil, testCore)
			apply := applyFacts(t, pool, engine)
			mustTake(t, "CI settlement", apply("ci", intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: headOne, Generation: 1,
				Snapshot: "settled", CheckRuns: []record.AttemptRun{{Name: "unit tests", ID: 1, Head: headOne, Conclusion: record.RunSucceeded}},
				Failing: []string{}, Cancelled: []string{}}))
			assertPhase(t, pool, phase.Reviewing)
			if len(asked) != 1 || asked[0] != "sjawhar/legion#42" {
				t.Fatalf("carried=%t: the CI settlement asked the reads %v, want [sjawhar/legion#42]", carried, asked)
			}
			apply("clean", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
				Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
			if got := issuePhase(t, pool); got != phase.Accepting {
				t.Fatalf("carried=%t: GitHub's clean answer left the issue in %s, want accepting: the core's round stands on the approval of %s",
					carried, got, approved)
			}
		})
	}
}
