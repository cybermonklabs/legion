package workflow

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// The review event decides the round, and the reviewer's handoff records its findings
// (dispatch://INFRA-714/spec R1): a request for changes on the current head returns the issue to
// implementing the moment GitHub reports it, counting the round, and an approval of a head GitHub
// reports clean moves it to accepting. The reviewer is still mid-turn when either happens, so the
// completion that follows is recorded on its own row with the issue where the review left it -
// the findings the next implementer reads - rather than refused as a phase it no longer runs. A
// completion that arrives first records the same row and moves nothing, the review deciding when
// it lands. In either order the review records the head its footer names as the commit the
// reviewer read (record.PhaseRow.ReviewedHead), over the one an earlier review recorded, and a
// request for changes tells the reviewer's next round that head.
func TestTheReviewEventDecidesAndTheCompletionRecordsItsFindings(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		decision      string
		completeFirst bool
		want          phase.Phase
		pass          int
	}{
		{name: "changes requested, then the reviewer completes", decision: "changes_requested", want: phase.Implementing, pass: 1},
		{name: "the reviewer completes, then changes are requested", decision: "changes_requested", completeFirst: true, want: phase.Implementing, pass: 1},
		{name: "approved on a clean head, then the reviewer completes", decision: "approved", want: phase.Accepting},
		{name: "the reviewer completes, then an approval on a clean head", decision: "approved", completeFirst: true, want: phase.Accepting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			ctx := context.Background()
			seedReview(t, pool, "green")
			anEarlierReviewRead(t, pool)
			engine := testEngine(config.DesignGateRootIssues, nil)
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
			}

			if got := issuePhase(t, pool); got != tc.want {
				t.Fatalf("the issue is in %s, want %s", got, tc.want)
			}
			if handoff := roleRowOf(t, pool, engine, "LEGION-208", claim.RoleReviewer).HandoffRecord; handoff != "review-1" {
				t.Fatalf("the reviewer's handoff record = %q, want its completion's review-1", handoff)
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

			apply("approve", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headOne,
				HeadSHA: headOne, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headOne)})
			if got := issuePhase(t, pool); got != phase.Reviewing {
				t.Fatalf("after the approval the issue is in %s, want reviewing: GitHub has not answered for the head", got)
			}
			if result := complete(t, pool, engine, "complete", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer,
				Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1}); result.Refusal != nil {
				t.Fatalf("the reviewer's completion = %+v, want it recorded", result.Refusal)
			}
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

// GitHub answers `mergeable: true` for a head whose base requires it be up to date and that is
// behind it just as it does for one it would merge now, so the merge state is the only answer that
// tells the two apart. An approval standing on a head GitHub answers for with a state it would not
// merge from and the round does not end on, every check reported on that head having concluded,
// moves nothing. So the architect that owns the issue is told, in the round's review-stuck notice
// naming the pull request, the head and the state GitHub gave - once for that head, however many
// facts ask the round again: the reviewer's completion after it, and every further read of the
// same head that answers the same, tell nothing more. The notice names no role topic: the decision
// is not the reviewer's to give.
func TestAnApprovalOnAHeadGitHubWillNotMergeTellsTheArchitectOnce(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedMergeStateRound(t, pool, record.MergeStateBehind)
	engine := testEngine(config.DesignGateRootIssues, nil)
	apply := applyFacts(t, pool, engine)

	apply("approve", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headOne,
		HeadSHA: headOne, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headOne)})
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the approval of a behind head the issue is in %s, want reviewing: GitHub would not merge the head", got)
	}
	told := reviewStuckNotices(t, pool)
	if len(told) != 1 || !strings.Contains(told[0].Reason, headOne) || !strings.Contains(told[0].Reason, "sjawhar/legion#42") ||
		!strings.Contains(told[0].Reason, string(record.MergeStateBehind)) || told[0].Topic != "" {
		t.Fatalf("review-stuck notices %+v, want one naming the head, the pull request and behind, with no role topic", told)
	}

	if result := complete(t, pool, engine, "complete", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer,
		Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1}); result.Refusal != nil {
		t.Fatalf("the reviewer's completion = %+v, want it recorded", result.Refusal)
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

	apply("approve", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headOne,
		HeadSHA: headOne, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headOne)})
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
// open (classify.MergeOutcomeOf). The reviewer is told as well as the architect, since it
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

	apply("approve", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headOne,
		HeadSHA: headOne, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headOne)})

	want := stuckMergeStateReason(behind, classify.MergeWaitsTold)
	told := reviewStuckNotices(t, pool)
	if len(told) != 1 || told[0].Reason != want {
		t.Fatalf("review-stuck notices %+v, want one reading %q", told, want)
	}
	for _, phrase := range []string{"GitHub reports that head behind", `"unit tests" succeeded`,
		"until GitHub reports that head clean, unstable or has_hooks, or blocked with the head MERGEABLE, no check or status of it running, every check run it reported there concluded and no review request open"} {
		if !strings.Contains(told[0].Reason, phrase) {
			t.Fatalf("the notice reads %q, want it to name %q", told[0].Reason, phrase)
		}
	}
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
	draft := behind
	draft.MergeState = record.MergeStateDraft
	if again := reviewStuckNotices(t, pool); len(again) != 2 || again[1].Reason != stuckMergeStateReason(draft, classify.MergeWaitsTold) {
		t.Fatalf("review-stuck notices %+v, want a second naming draft", again)
	}
}

// The reviewer's own push runs CI, so the head an approval stands on has checks running for as long
// as they take, and whatever GitHub answers for it meanwhile - `blocked` for a required check still
// running, or `behind` - is no finding about the round: nothing is told, and nothing moves. What
// says the head's own checks are over is GitHub having reported a check run on that head itself,
// every one of them concluded (classify.ChecksConcludedOnHead). Once such a run is recorded and the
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

	apply("approve", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headOne,
		HeadSHA: headOne, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headOne)})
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

// A synchronize can arrive before the push webhook of its own move, and GitHub's verdict for the
// head the branch has left says nothing about the one it arrives at while no recorded push says
// what the move changed. An approval of the new head stands at once - no push can change what an
// approval of the head itself approves - so a verdict kept across that move would move the issue
// to accepting on the old head's `clean` (dispatch://INFRA-714 R2). The verdict goes with the
// move instead: the round waits for GitHub's answer about the head it now stands at, and the read
// that lands is what moves it.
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

	apply("approve", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headTwo,
		HeadSHA: headTwo, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headTwo)})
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

// The read of GitHub's merge state is asked for once, after the fact's handler (Apply), for each
// fact that can change the answer: the pull request's own events, a push to it, a review, a CI
// settlement, and a push to the base it sits on. Keyed on the fact rather than called from the
// handlers, a handler's own early return cannot drop it (dispatch://INFRA-714 R3). GitHub's own
// answer asks for nothing: a read that asked for another would read the same head for as long as
// GitHub kept answering the same way. A push to the branch moves no head of the record - its
// synchronize does - so it asks only for a round left waiting on GitHub.
func TestEveryFactThatCanChangeGitHubsAnswerAsksForAMergeStateRead(t *testing.T) {
	t.Parallel()
	push := intake.Push{Repo: "sjawhar/legion", Branch: "legion/LEGION-208", Before: headOne, After: headTwo, Pusher: testReviewApp}
	for _, tc := range []struct {
		name string
		fact intake.Fact
		// approved is the head the reviewer's standing approval names, headOne for every fact that
		// leaves the record there: an approval of a head the fact moves past stands on nothing,
		// and such a round waits on the push that says what the move changed, not on GitHub.
		approved string
		want     bool
	}{
		// A push whose new head has not arrived leaves the round waiting on that head, not on
		// GitHub: the approval of the head the push replaced stands for nothing until the move is
		// known, so nothing is read. The push moves no head of the record either: the synchronize
		// that carries the head moves it. The head move of an active issue asks for the read.
		{name: "a push to the branch", fact: push, want: false},
		{name: "the head arriving", fact: intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208",
			HeadSHA: headTwo, Before: headOne, Sender: testReviewApp}, approved: headTwo, want: true},
		{name: "a synchronize that moves nothing", fact: intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
			Branch: "legion/LEGION-208", HeadSHA: headOne, Before: headEarlier, Sender: testReviewApp}, want: true},
		{name: "a CI settlement", fact: intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: headOne, Generation: 1,
			Snapshot: "settled", CheckRuns: []record.AttemptRun{{Name: "unit tests", ID: 1}}, Failing: []string{}, Cancelled: []string{}}, want: true},
		{name: "a review", fact: intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "commented", CommitID: headOne,
			HeadSHA: headOne, Author: testReviewApp, Body: "a note"}, want: true},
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
			// An approval standing on a head GitHub has not answered for since its checks began:
			// the one round that waits on a read (reviewRound).
			waiting := record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
				Number: 42, Branch: "legion/LEGION-208", Base: "main", HeadSHA: headOne, Failing: []string{}, Cancelled: []string{},
				Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateBlocked}
			seedPR(t, pool, waiting)
			approved := tc.approved
			if approved == "" {
				approved = headOne
			}
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim,
				Decision: &record.ReviewDecision{State: "approved", Head: approved}})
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

// seedMergeStateRound seeds LEGION-208 in reviewing, its pull request at head with GitHub's
// mergeability read mergeable and its merge state state, and its reviewer's round not yet
// decided. CI settled on the head, reporting the one check run GitHub made there: a round
// reports a head GitHub will not merge from only once GitHub has reported a check run on the
// head itself and every one of them has concluded (reviewRound,
// classify.ChecksConcludedOnHead), which is what that run says.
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
// head itself has been reported and concluded (classify.ChecksConcludedOnHead, over
// classify.HeadRuns), and the architect is told nothing while GitHub holds the new head blocked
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
	apply("approve", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headTwo,
		HeadSHA: headTwo, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headTwo)})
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

// An approval of the head ends the round whatever CI says at that head: red, green, or no verdict
// yet. The round reads no CI verdict - the reviewer reads the code commit's checks on GitHub before
// it approves, and a red at the head is the daemon's separate rule, acted on by the CI fact that
// makes it stand - so the issue moves to accepting by the review's approval in either order of the
// round's two halves, with no checks-red told and no review-stuck notice but the one a completion
// before its decision always writes.
func TestAnApprovalEndsTheRoundWhateverCISays(t *testing.T) {
	t.Parallel()
	for _, verdict := range []string{"red", "green", "undecided"} {
		for _, completeFirst := range []bool{false, true} {
			name := verdict + ", the approval then the completion"
			if completeFirst {
				name = verdict + ", the completion then the approval"
			}
			t.Run(name, func(t *testing.T) {
				pool := migratedPool(t)
				if verdict == "undecided" {
					seedReviewUndecided(t, pool, headOne)
				} else {
					seedReviewOf(t, pool, headOne, verdict)
				}
				apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
				approve := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headOne, Author: testReviewApp,
					Body: "ship it", Submitted: reviewerSubmitted(headOne), SubmittedAt: time.Date(2026, 9, 22, 23, 59, 0, 0, time.UTC)}
				complete := intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1}
				halves := []intake.Fact{approve, complete}
				if completeFirst {
					halves[0], halves[1] = halves[1], halves[0]
				}
				for i, half := range halves {
					if result := apply(fmt.Sprintf("half-%d", i), half); result.Refusal != nil {
						t.Fatalf("half %d (%T) was refused: %+v", i, half, result.Refusal)
					}
				}
				if got := issuePhase(t, pool); got != phase.Accepting {
					t.Fatalf("the issue is in %s, want accepting: the approval ends the round whatever CI says", got)
				}
				kinds := noticeKinds(t, pool, "LEGION-208")
				if !containsNotice(kinds, "phase-finished") || containsNotice(kinds, "checks-red") {
					t.Fatalf("notices %v, want the reviewer's phase-finished and no checks-red", kinds)
				}
				told, want := reviewStuckNotices(t, pool), 0
				if completeFirst {
					// The completion before the decision leaves the round undecided until the
					// approval lands, as it always has; the approval tells nothing more.
					want = 1
				}
				if len(told) != want {
					t.Fatalf("the architect was told the round was stuck %d times (%+v), want %d", len(told), told, want)
				}
			})
		}
	}
}

// seedReviewUndecided is seedReviewOf with a settlement in that reports one check, lint, and
// names none failing: the round reads none of it either way (dispatch://INFRA-714/spec R1).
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

// stepHeads is what a step's word for a head means: the 40 hexadecimal characters the fixture
// seeds that head as, which a review the review App submits must name in its Legion footer to
// decide the round (refusesRound).
var stepHeads = map[string]string{"head": headOne, "head-2": headTwo, "head-3": headThree}

// An approval is of the code the head it names carries, and stands only for that head: any push
// may change code, so a push since the approved head leaves the approval standing for nothing,
// whichever of the approval, the new head and its push is processed first, and a push still on its
// way from the approved head keeps the round open until its head arrives. The review event moves
// the issue as it lands (dispatch://INFRA-714/spec R1), so an approval that stands ends the round
// there and a push after it finds the issue already in accepting, while a second deciding review,
// however it is ordered, finds the phase the first sent the issue to and decides nothing. Deciding
// reviews are ordered by when they were submitted, then by GitHub's review id, so the newest one
// submitted decides; a review without a submission time is ordered by id against any other. A pull
// request recorded before the daemon kept its pushes has none, so only an approval of its current
// head stands. Only the review App's reviews and those of an account with write access to the
// repository decide anything: an outsider's approval neither overrides the reviewer's request for
// changes nor, delivered first, makes it look old.
func TestAnApprovalStandsOnlyForTheHeadItNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		steps []string
		want  phase.Phase
		// unsettled seeds the approved head with its checks still running, rather than green.
		unsettled bool
		// quiet is a round the architect is told nothing of: no review-stuck notice.
		quiet bool
		// told is what the round's one review-stuck notice names, when it has one.
		told string
	}{
		{name: "a new head whose push never arrives", steps: []string{"sync", "approve head", "green", "complete"}, want: phase.Reviewing},
		{name: "a push, then the approval of the head before it", steps: []string{"sync", "push", "green", "approve head", "complete"}, want: phase.Reviewing},
		{name: "the approval of the head, then a push: the round had already ended", steps: []string{"approve head", "sync", "push", "green", "complete"}, want: phase.Accepting},
		{name: "a comment between a push and its new head", steps: []string{"push", "approve head", "comment", "sync", "green", "complete"}, want: phase.Reviewing},
		{name: "a push whose new head has not arrived", steps: []string{"push", "approve head", "complete"}, want: phase.Reviewing},
		{name: "the round ends on its approval of the head before a push arrives", steps: []string{"approve head", "complete", "push", "green head"}, want: phase.Accepting, unsettled: true},
		{name: "a push that does not say which head it replaced", steps: []string{"push unplaced", "approve head", "complete"}, want: phase.Reviewing},
		{name: "a request for changes written after the approval, delivered first", steps: []string{"cr head id=12", "approve head id=11", "complete"}, want: phase.Implementing},
		{name: "a request for changes written after the approval, delivered after it moved the issue", steps: []string{"approve head id=11", "cr head id=12", "complete"}, want: phase.Accepting},
		{name: "a comment written after a request for changes, delivered first", steps: []string{"comment id=12", "cr head id=11", "complete"}, want: phase.Implementing},
		{name: "a comment written after an approval, delivered first", steps: []string{"comment id=12", "approve head id=11", "complete"}, want: phase.Accepting},
		{name: "the reviewer's approval written after its request for changes, which moved the issue first", steps: []string{"cr head id=11", "approve head id=12", "complete"}, want: phase.Implementing},
		{name: "an outsider's approval written after the reviewer's request for changes", steps: []string{"cr head id=11", "approve head id=12 by=outsider", "complete"}, want: phase.Implementing},
		{name: "an outsider's approval written after the reviewer's request for changes, delivered first", steps: []string{"approve head id=12 by=outsider", "cr head id=11", "complete"}, want: phase.Implementing},
		{name: "an outsider's approval the only review of the round", steps: []string{"approve head id=12 by=outsider", "complete"}, want: phase.Reviewing, told: "no review that decides it"},
		{name: "a request for changes by an account with write access, delivered after the approval moved the issue", steps: []string{"approve head id=11", "cr head id=12 by=writer", "complete"}, want: phase.Accepting},
		{name: "an approval by an account with write access, delivered after the request for changes moved the issue", steps: []string{"cr head id=11", "approve head id=12 by=writer", "complete"}, want: phase.Implementing},
		{name: "a draft's request for changes submitted after a one-step approval that moved the issue", steps: []string{"approve head id=101 at=2", "cr head id=100 at=3", "complete"}, want: phase.Accepting},
		{name: "a draft's request for changes submitted after a one-step approval, delivered first", steps: []string{"cr head id=100 at=3", "approve head id=101 at=2", "complete"}, want: phase.Implementing},
		{name: "a draft's approval submitted after a request for changes that moved the issue", steps: []string{"cr head id=101 at=2", "approve head id=100 at=3", "complete"}, want: phase.Implementing},
		{name: "an untimed request for changes, then an older approval redelivered with a time", steps: []string{"cr head id=12", "approve head id=11 at=2", "complete"}, want: phase.Implementing},
		{name: "a timed approval, then a newer untimed request for changes", steps: []string{"approve head id=11 at=2", "cr head id=12", "complete"}, want: phase.Accepting},
		{name: "an approval, a push, then the new head's own pending settlement and its green", steps: []string{"sync", "push", "approve head", "cancelled", "complete", "rerun green"}, want: phase.Reviewing, unsettled: true, told: "no review that decides it"},
		{name: "the checks of a head a push replaced", steps: []string{"sync", "push", "approve head", "green head", "complete"}, want: phase.Reviewing, unsettled: true},
		{name: "a late settlement of a head a push replaced leaves the head's own", steps: []string{"sync", "push", "green", "red head", "read head-2", "approve", "complete"}, want: phase.Accepting, unsettled: true},
		{name: "recorded before the chain: an approval of the current head", steps: []string{"approve head", "complete"}, want: phase.Accepting},
		{name: "recorded before the chain: an approval of an earlier head", steps: []string{"approve older", "complete"}, want: phase.Reviewing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			ctx := context.Background()
			verdict := "green"
			if tc.unsettled {
				verdict = ""
			}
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
			}
		})
	}
}

// A review that carries no decision - a comment - leaves the round's decision and its reason as
// they are: the next implementer is told what the request for changes said, not the comment
// posted after it.
func TestACommentLeavesTheRoundsRequestForChanges(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedReview(t, pool, "")
	engine := testEngine(config.DesignGateRootIssues, nil)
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

// Deciding reviews are ordered by when they were submitted, then by GitHub's review id, and the
// order holds across rounds: a review from an earlier round, delivered again while a later round is
// open, is no newer than one already processed and records nothing, so the reviewer's completion
// waits for the round's own review.
func TestAReviewFromAnEarlierRoundDeliveredAgainRecordsNothing(t *testing.T) {
	t.Parallel()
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
		if result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "test", id, fact, completion(pool, engine, id), engine); err != nil || result.Refusal != nil {
			t.Fatalf("step %d = %+v, %v", i, result.Refusal, err)
		}
		switch got := issuePhase(t, pool); {
		case i == 1 && got != phase.Implementing:
			t.Fatalf("after round 1 the issue is in %s, want implementing", got)
		case i == 5 && got != phase.Reviewing:
			t.Fatalf("after round 1's review delivered again and round 2's completion the issue is in %s, want reviewing", got)
		}
	}
	if got := issuePhase(t, pool); got != phase.Accepting {
		t.Fatalf("the issue is in %s, want accepting: round 2's approval is the newest review", got)
	}
}

// A review that arrives once the round has ended - in accepting, after the approval moved the issue on
// - decides nothing and sends nothing back: the move back belongs to the round that was open.
func TestAReviewOutsideReviewingSendsNothingBack(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedReview(t, pool, "green")
	engine := testEngine(config.DesignGateRootIssues, nil)
	for i, fact := range []intake.Fact{
		intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 11, State: "approved", CommitID: headOne, Author: testReviewApp, Body: "", Submitted: reviewerSubmitted(headOne)},
		intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1},
	} {
		id := fmt.Sprintf("step-%d", i)
		if result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "test", id, fact, completion(pool, engine, id), engine); err != nil || result.Refusal != nil {
			t.Fatalf("step %d = %+v, %v", i, result.Refusal, err)
		}
	}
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

// A review can be processed while its issue is held from reviewing: the reviewer's launch budget
// ran out after it posted the review. That review still decides the round, so once the retry puts
// the issue back in reviewing, the reviewer's completion ends the round on it; and it records the
// head its footer names as the commit the reviewer read, over the one an earlier review recorded,
// which a request for changes tells the reviewer's next round.
func TestAReviewWhileHeldFromReviewingDecidesTheRound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		state string
		want  phase.Phase
	}{
		{state: "approved", want: phase.Accepting},
		{state: "changes_requested", want: phase.Implementing},
	} {
		t.Run(tc.state, func(t *testing.T) {
			pool := migratedPool(t)
			ctx := context.Background()
			seedReview(t, pool, "green")
			anEarlierReviewRead(t, pool)
			engine := testEngine(config.DesignGateRootIssues, nil)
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
			}
			if got := issuePhase(t, pool); got != tc.want {
				t.Fatalf("the issue is in %s, want %s", got, tc.want)
			}
			decidedAtHeadOne(t, pool, engine, tc.state)
		})
	}
}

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

func TestADismissalDeliveredBeforeItsReviewStillDismissesIt(t *testing.T) {
	t.Parallel()
	apply, decision, approval := dismissalRound(t, false)
	dismissal := approval
	dismissal.State = "dismissed"
	apply(dismissal)
	apply(approval)
	if got := decision(); got != "" {
		t.Fatalf("review decision = %q after dismissal then approval; want no decision", got)
	}
}

func TestADismissalDeliveredAfterItsReviewDismissesIt(t *testing.T) {
	t.Parallel()
	apply, decision, approval := dismissalRound(t, false)
	dismissal := approval
	dismissal.State = "dismissed"
	apply(approval)
	if got := decision(); got != "approved" {
		t.Fatalf("review decision = %q before dismissal; want approved", got)
	}
	apply(dismissal)
	if got := decision(); got != "" {
		t.Fatalf("review decision = %q after approval then dismissal; want no decision", got)
	}
}

func TestAReviewerCanApproveAgainAfterADismissal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		id    int64
		delay time.Duration
	}{
		{name: "later submission with a smaller id", id: -1, delay: time.Minute},
		{name: "same submission time with a larger id", id: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			apply, decision, approval := dismissalRound(t, false)
			dismissal := approval
			dismissal.State = "dismissed"
			apply(approval)
			apply(dismissal)
			if got := decision(); got != "" {
				t.Fatalf("review decision before re-approval = %q; want no decision", got)
			}
			again := approval
			again.ID += tc.id
			again.SubmittedAt = again.SubmittedAt.Add(tc.delay)
			apply(again)
			apply(dismissal)
			if got := decision(); got != "approved" {
				t.Fatalf("review decision after re-approval and a redelivered dismissal = %q; want approved", got)
			}
		})
	}
}

// The reviewer's row holds an approval recorded before reviews carried an id (the pull request's
// newest seen review is 10). GitHub's dismissal of a newer review (6214393395) reaches the record
// before its submission, so it stands for that submission: it writes no decision and clears the
// older approval. Its replay brings the old approval back no more than the first delivery did.
func TestADismissalReplayCannotReassignAnOldApproval(t *testing.T) {
	t.Parallel()
	apply, decision, dismissed := dismissalRound(t, true)
	dismissed.State = "dismissed"
	if got := decision(); got != "approved" {
		t.Fatalf("seeded review decision = %q; want approved", got)
	}
	for i := 1; i <= 2; i++ {
		apply(dismissed)
		if got := decision(); got != "" {
			t.Fatalf("review decision after delivery %d of a newer review's dismissal = %q; want none", i, got)
		}
	}
}

func TestADismissedReviewKeepsSubmissionOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		order string
		want  int64
	}{
		{"D1 R3 R1", 300}, {"R3 D1 R1", 300},
		{"D1 R0 R1", 0}, {"R0 R1 D1", 0},
		{"N DN W", 100}, {"W N DN", 100}, {"DN N W", 100},
		{"R1 D2 R2", 0}, {"D2 R1 R2", 0}, {"R1 R2 D2", 0}, {"R2 R1 D2", 0},
		{"DC C", 0},
	} {
		t.Run(tc.order, func(t *testing.T) {
			t.Parallel()
			apply, _, base, pool := dismissalFixture(t, false, false)
			facts := map[string]intake.PullRequestReview{}
			for _, row := range []struct {
				name   string
				id     int64
				minute time.Duration
			}{{"R0", 50, -1}, {"R1", 100, 0}, {"R2", 200, 1}, {"R3", 300, 1}, {"N", 200, 1}, {"W", 100, 0}, {"C", 100, 0}} {
				f := base
				f.ID, f.SubmittedAt = row.id, base.SubmittedAt.Add(row.minute*time.Minute)
				if row.name == "N" {
					f.Author = "reader"
				}
				if row.name == "C" {
					f.State = "changes_requested"
				}
				facts[row.name] = f
				f.State = "dismissed"
				facts["D"+strings.TrimPrefix(row.name, "R")] = f
			}
			for _, step := range strings.Fields(tc.order) {
				apply(facts[step])
			}
			d := reviewerDecision(t, pool)
			if tc.want == 0 && d != nil || tc.want != 0 && (d == nil || d.ReviewID != tc.want || d.State != "approved") {
				t.Fatalf("decision = %+v; want approval ID %d (zero means none)", d, tc.want)
			}
			if p := issuePhase(t, pool); p != phase.Reviewing {
				t.Fatalf("phase = %s; want reviewing", p)
			}
		})
	}
}

func TestADismissedReviewAppReviewDoesNotDecideInCommentMode(t *testing.T) {
	t.Parallel()
	apply, _, approval, pool := dismissalFixture(t, false, true)
	app := approval
	app.Author, app.ID, app.State = testReviewApp, approval.ID+1, "dismissed"
	apply(app)
	app.State = "approved"
	apply(app)
	if pr := storedPullRequest(t, pool, approval.Repo, approval.Number); pr == nil || pr.ReviewSeen.ID != 0 || len(pr.DismissedReviewIDs) != 0 {
		t.Fatalf("after the App review, pull request = %+v; want no review mark or dismissal", pr)
	}
	if d := reviewerDecision(t, pool); d != nil && d.State != "" {
		t.Fatalf("the App supplied a decision in comment mode: %+v", d)
	}
	apply(approval)
	if d := reviewerDecision(t, pool); d == nil || d.ReviewID != approval.ID {
		t.Fatalf("the App fenced a writer's approval: %+v", d)
	}
}

func TestADismissalClearsTheApprovalCopiedToALinkedPullRequest(t *testing.T) {
	t.Parallel()
	apply, _, approval, pool := dismissalFixture(t, false, false)
	linked := seedDismissalLink(t, pool, approval.Repo)
	apply(approval)
	pr := storedPullRequest(t, pool, linked.Repo, linked.Number)
	if pr == nil || pr.ReviewDecision == nil || pr.ReviewDecision.ReviewID != approval.ID {
		t.Fatalf("linked pull request = %+v; want a copy of review %d", pr, approval.ID)
	}
	approval.State = "dismissed"
	apply(approval)
	if pr := storedPullRequest(t, pool, linked.Repo, linked.Number); pr == nil || pr.ReviewDecision != nil {
		t.Fatalf("linked pull request after dismissal = %+v; want no decision", pr)
	}
}

func TestAnOlderReviewCannotReplaceANewerSharedHeadDecision(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"late submission", "dismissal before submission", "dismissal after submission"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			apply, _, older, pool := dismissalFixture(t, false, false)
			linked := seedDismissalLink(t, pool, older.Repo)
			newer := older
			newer.Number, newer.ID = linked.Number, older.ID-1
			newer.SubmittedAt = newer.SubmittedAt.Add(time.Minute)
			if name == "late submission" {
				newer.ID, newer.SubmittedAt = older.ID+1, older.SubmittedAt
			}
			apply(newer)
			dismissal := older
			dismissal.State = "dismissed"
			switch name {
			case "dismissal before submission":
				apply(dismissal)
				apply(older)
			case "dismissal after submission":
				apply(older)
				apply(dismissal)
			default:
				apply(older)
			}
			pr := storedPullRequest(t, pool, linked.Repo, linked.Number)
			if pr == nil {
				t.Fatal("linked pull request not recorded")
			}
			for where, decision := range map[string]*record.ReviewDecision{
				"reviewer row": reviewerDecision(t, pool), "linked pull request": pr.ReviewDecision,
			} {
				if decision == nil || decision.State != "approved" || decision.ReviewID != newer.ID {
					t.Errorf("%s has decision %+v; want approval %d", where, decision, newer.ID)
				}
			}
		})
	}
}

func TestADismissedSharedReviewStillFencesAnOlderSubmission(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"N DN O", "DN N O", "O N DN", "N O DN", "DN O N", "O DN N"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			apply, _, older, pool := dismissalFixture(t, false, false)
			linked := seedDismissalLink(t, pool, older.Repo)
			newer := older
			newer.Number, newer.ID = linked.Number, older.ID-1
			newer.SubmittedAt = newer.SubmittedAt.Add(time.Minute)
			dismissal := newer
			dismissal.State = "dismissed"
			facts := map[string]intake.PullRequestReview{"N": newer, "DN": dismissal, "O": older}
			for _, delivery := range strings.Fields(order) {
				apply(facts[delivery])
			}
			assertDecision := func(want int64) {
				t.Helper()
				pr := storedPullRequest(t, pool, linked.Repo, linked.Number)
				if pr == nil {
					t.Fatal("linked pull request not recorded")
				}
				for _, d := range []*record.ReviewDecision{reviewerDecision(t, pool), pr.ReviewDecision} {
					if (want == 0 && d != nil) || (want != 0 && (d == nil || d.State != "approved" || d.ReviewID != want)) {
						t.Errorf("decision = %+v; want approval ID %d (zero means none)", d, want)
					}
				}
			}
			assertDecision(0)
			later := older
			later.ID++
			later.SubmittedAt = newer.SubmittedAt.Add(time.Minute)
			apply(later)
			assertDecision(later.ID)
		})
	}
}

// Own #42 and linked #43 share headOne. X (id 100, t) is older than Y (id 200, t+1m), each on
// either pull request, and GitHub dismisses one of them. With X dismissed Y decides both; with Y
// dismissed nothing does. Every delivery order of the two submissions and the dismissal ends the
// same.
func TestASharedHeadDismissalEndsTheSameInEveryDeliveryOrder(t *testing.T) {
	t.Parallel()
	orders := [][]string{{"X", "Y", "D"}, {"X", "D", "Y"}, {"Y", "X", "D"}, {"Y", "D", "X"}, {"D", "X", "Y"}, {"D", "Y", "X"}}
	for _, place := range []struct {
		name string
		x, y int
	}{
		{"X#42 Y#43", 42, 43}, {"X#43 Y#42", 43, 42}, {"X#43 Y#43", 43, 43},
	} {
		for _, gone := range []string{"X", "Y"} {
			for _, order := range orders {
				name := fmt.Sprintf("%s D=%s %s", place.name, gone, strings.Join(order, " "))
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					apply, _, base, pool := dismissalFixture(t, false, false)
					linked := seedDismissalLink(t, pool, base.Repo)
					x, y := base, base
					x.Number, x.ID = place.x, 100
					y.Number, y.ID, y.SubmittedAt = place.y, 200, base.SubmittedAt.Add(time.Minute)
					dismissal, want := x, y.ID
					if gone == "Y" {
						dismissal, want = y, 0
					}
					dismissal.State = "dismissed"
					facts := map[string]intake.PullRequestReview{"X": x, "Y": y, "D": dismissal}
					for _, step := range order {
						apply(facts[step])
					}
					pr := storedPullRequest(t, pool, linked.Repo, linked.Number)
					if pr == nil {
						t.Fatal("linked pull request not recorded")
					}
					for where, d := range map[string]*record.ReviewDecision{"reviewer row": reviewerDecision(t, pool), "#43": pr.ReviewDecision} {
						if want == 0 && d != nil && d.State != "" || want != 0 && (d == nil || d.State != "approved" || d.ReviewID != want) {
							t.Errorf("%s has decision %+v; want approval %d (zero means none)", where, d, want)
						}
					}
				})
			}
		}
	}
}

// Own #42 and linked #43 stand at headOne. The target, either of them, is pushed to headTwo (P); X
// approves the target at headTwo (id 200, t+1m); Y approves the other pull request at headOne (id
// 300, t+2m). Y is newer, but of a head the target leaves, so it cannot fence X: GitHub counts X for
// the target in every delivery order. Where X reaches the record before the push, the copy of Y at
// the target's recorded head holds X back only until the push brings the target to X's head. Where
// GitHub dismisses X (D), the target ends with no decision, and W, an older approval of linked #44
// at headTwo (id 100, t+30s), does not take X's place, whether the push comes before or after D.
func TestAReviewOfALeftHeadCannotFenceAReviewOfTheNewHead(t *testing.T) {
	t.Parallel()
	for _, target := range []struct{ number, other int }{{42, 43}, {43, 42}} {
		for _, tc := range []struct {
			order   string
			decides bool
		}{
			{"Y P X", true}, {"P X Y", true}, {"P Y X", true}, {"X P Y", true}, {"Y X P", true}, {"X Y P", true},
			{"Y X D P", false}, {"X Y D P", false}, {"Y X D P W", false}, {"Y X P D W", false},
		} {
			t.Run(fmt.Sprintf("#%d %s", target.number, tc.order), func(t *testing.T) {
				t.Parallel()
				apply, push, base, pool := dismissalFixture(t, false, false)
				seedDismissalLink(t, pool, base.Repo)
				if strings.Contains(tc.order, "W") {
					seedRecord(t, pool, func(tx pgx.Tx) error {
						return record.NewStore().ReplacePullRequestLinks(t.Context(), tx, "LEGION-208",
							[]record.PullRequestLink{{Repo: base.Repo, Number: 43}, {Repo: base.Repo, Number: 44}})
					})
					seedPR(t, pool, record.PullRequest{Issue: "LEGION-208", Repo: base.Repo, Number: 44, Branch: "linked-two",
						HeadSHA: headTwo, State: record.PullRequestOpen, Linked: true})
				}
				x, y, w := base, base, base
				x.Number, x.ID, x.CommitID, x.HeadSHA, x.SubmittedAt = target.number, 200, headTwo, headTwo, base.SubmittedAt.Add(time.Minute)
				y.Number, y.ID, y.SubmittedAt = target.other, 300, base.SubmittedAt.Add(2*time.Minute)
				w.Number, w.ID, w.CommitID, w.HeadSHA, w.SubmittedAt = 44, 100, headTwo, headTwo, base.SubmittedAt.Add(30*time.Second)
				dismissal := x
				dismissal.State = "dismissed"
				facts := map[string]intake.PullRequestReview{"X": x, "Y": y, "D": dismissal, "W": w}
				for _, step := range strings.Fields(tc.order) {
					if step == "P" {
						push(target.number, headTwo)
						continue
					}
					apply(facts[step])
				}
				d := reviewerDecision(t, pool)
				if target.number == 43 {
					d = storedPullRequest(t, pool, base.Repo, 43).ReviewDecision
				}
				byX := d != nil && d.State == "approved" && d.ReviewID == x.ID && d.Head == headTwo
				if tc.decides && !byX || !tc.decides && d != nil && d.State != "" {
					t.Errorf("#%d has decision %+v after %s; want X's approval %d at %s: %t, else none", target.number, d, tc.order, x.ID, headTwo, tc.decides)
				}
			})
		}
	}
}

// The facts of TestAReviewOfALeftHeadCannotFenceAReviewOfTheNewHead in the order Y X P, with the
// issue held from reviewing (its reviewer's failed claim held it, as a release before the workflow
// core took failed workers did: heldByFailure) when the push P arrives: the round still stands, as
// a review delivered during the hold decides it, so the push applies X there, and the retry finds X
// on the reviewer's row.
func TestAReviewOfTheNewHeadDecidesWhenItsPushArrivesDuringAHold(t *testing.T) {
	t.Parallel()
	apply, push, base, pool := dismissalFixture(t, false, false)
	seedDismissalLink(t, pool, base.Repo)
	engine := testEngine(config.DesignGateRootIssues, nil)
	raw := applyFactsRaw(t, pool, engine)
	x, y := base, base
	x.ID, x.CommitID, x.HeadSHA, x.SubmittedAt = 200, headTwo, headTwo, base.SubmittedAt.Add(time.Minute)
	y.Number, y.ID, y.SubmittedAt = 43, 300, base.SubmittedAt.Add(2*time.Minute)
	apply(y)
	apply(x)
	heldByFailure(t, pool, engine, "LEGION-208", claim.RoleReviewer, "")
	if p := issuePhase(t, pool); p != phase.Held {
		t.Fatalf("setup: after the failed claim the issue is in %s; want held", p)
	}
	push(42, headTwo)
	mustTake(t, "the retry", raw("retry", intake.RetryOrEscalate{Issue: "LEGION-208", Decision: intake.RetryDecision}))
	if d := reviewerDecision(t, pool); d == nil || d.State != "approved" || d.ReviewID != x.ID || d.Head != headTwo {
		t.Errorf("reviewer row after the retry has decision %+v; want approval %d at %s, the review of #42's head", d, x.ID, headTwo)
	}
}

// Own #42 and linked #43 share headOne. N (id 300, t+2m) approves at headOne; O (id 200, t+1m)
// approves the other pull request with an outdated commit_id (headEarlier). N is the newer
// submission, so it decides the pull request O is on in either delivery order.
func TestAnOlderReviewOfAnOutdatedCommitCannotReplaceANewerOne(t *testing.T) {
	t.Parallel()
	for _, place := range []struct {
		name string
		o, n int
	}{{"O#42 N#43", 42, 43}, {"O#43 N#42", 43, 42}} {
		for _, order := range []string{"O N", "N O"} {
			t.Run(place.name+" "+order, func(t *testing.T) {
				t.Parallel()
				apply, _, base, pool := dismissalFixture(t, false, false)
				linked := seedDismissalLink(t, pool, base.Repo)
				o, n := base, base
				o.Number, o.ID, o.CommitID, o.SubmittedAt = place.o, 200, headEarlier, base.SubmittedAt.Add(time.Minute)
				n.Number, n.ID, n.SubmittedAt = place.n, 300, base.SubmittedAt.Add(2*time.Minute)
				facts := map[string]intake.PullRequestReview{"O": o, "N": n}
				for _, step := range strings.Fields(order) {
					apply(facts[step])
				}
				d := reviewerDecision(t, pool)
				if place.o == linked.Number {
					d = storedPullRequest(t, pool, linked.Repo, linked.Number).ReviewDecision
				}
				if d == nil || d.State != "approved" || d.ReviewID != n.ID {
					t.Errorf("#%d holds %+v after %s; want N's approval %d", place.o, d, order, n.ID)
				}
			})
		}
	}
}

// Own #42 and linked #43 share headOne. X approves #42 at headOne (id 150, t+30s); Y, newer,
// approves #43 at the same head (id 300, t+2m), so it decides #42 too; P pushes #42 to headTwo and
// Q back to headOne; D is GitHub's dismissal of Y. X is older than Y and of the head Y decided #42
// at, so X cannot take Y's place there, before or after #42 leaves that head: with Y dismissed the
// row holds no decision, and with #42 back at headOne it holds Y.
func TestAnOlderReviewOfTheSameHeadStaysFencedAfterThePush(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		order string
		want  int64
	}{{"X Y P D", 0}, {"Y X P D", 0}, {"Y P X D", 0}, {"Y P D X", 0}, {"Y P X Q", 300}} {
		t.Run(tc.order, func(t *testing.T) {
			t.Parallel()
			apply, push, base, pool := dismissalFixture(t, false, false)
			seedDismissalLink(t, pool, base.Repo)
			x, y := base, base
			x.ID, x.SubmittedAt = 150, base.SubmittedAt.Add(30*time.Second)
			y.Number, y.ID, y.SubmittedAt = 43, 300, base.SubmittedAt.Add(2*time.Minute)
			dismissal := y
			dismissal.State = "dismissed"
			facts := map[string]intake.PullRequestReview{"X": x, "Y": y, "D": dismissal}
			for _, step := range strings.Fields(tc.order) {
				switch step {
				case "P":
					push(42, headTwo)
				case "Q":
					push(42, headOne)
				default:
					apply(facts[step])
				}
			}
			d := reviewerDecision(t, pool)
			if tc.want == 0 && d != nil && d.State != "" || tc.want != 0 && (d == nil || d.State != "approved" || d.ReviewID != tc.want || d.Head != headOne) {
				t.Errorf("reviewer row has decision %+v after %s; want approval %d at %s (zero means none)", d, tc.order, tc.want, headOne)
			}
		})
	}
}

// A review with no id and no submission time is ordered by when it is processed, so the review
// applied before it does not hold it back.
func TestAReviewWithNoIDDecidesAfterAnAppliedReview(t *testing.T) {
	t.Parallel()
	apply, _, approval, pool := dismissalFixture(t, false, false)
	apply(approval)
	untimed := approval
	untimed.ID, untimed.SubmittedAt = 0, time.Time{}
	apply(untimed)
	if d := reviewerDecision(t, pool); d == nil || d.State != "approved" || d.ReviewID != 0 {
		t.Fatalf("reviewer row has decision %+v; want the approval with no id", d)
	}
}

func seedDismissalLink(t *testing.T, pool *pgxpool.Pool, repo string) record.PullRequest {
	t.Helper()
	linked := record.PullRequest{Issue: "LEGION-208", Repo: repo, Number: 43,
		Branch: "linked", HeadSHA: headOne, State: record.PullRequestOpen, Linked: true}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().ReplacePullRequestLinks(t.Context(), tx, linked.Issue, []record.PullRequestLink{{Repo: linked.Repo, Number: linked.Number}})
	})
	seedPR(t, pool, linked)
	return linked
}

func dismissalRound(t *testing.T, legacyApproval bool) (func(intake.PullRequestReview), func() string, intake.PullRequestReview) {
	t.Helper()
	apply, _, approval, pool := dismissalFixture(t, legacyApproval, false)
	return apply, func() string {
		if d := reviewerDecision(t, pool); d != nil {
			return d.State
		}
		return ""
	}, approval
}

// dismissalFixture is LEGION-208 in reviewing with its own pull request #42 at headOne, read from a
// stream: apply delivers a review's submission or dismissal, and push(number, head) GitHub's
// synchronize of that pull request to head, failing t unless the record takes it. The consumer
// holds #43 on branch linked as linked (seedDismissalLink records it), so a push of #43 decodes too.
// Each push is a minute after the one before, so a push back to an earlier head is not taken as late.
func dismissalFixture(t *testing.T, legacyApproval, commentMode bool) (func(intake.PullRequestReview), func(int, string), intake.PullRequestReview, *pgxpool.Pool) {
	t.Helper()
	pool := migratedPool(t)
	issue := reviewRoot()
	issue.Repo, issue.GitHubRepo = "acme/widgets", "acme/widgets"
	seedAt(t, pool, issue, phase.Reviewing)
	pr := record.PullRequest{State: record.PullRequestOpen, Issue: issue.Key, Repo: issue.Repo,
		Number: 42, Branch: claim.IssueBranch(issue.Key), HeadSHA: headOne}
	if legacyApproval {
		pr.ReviewSeen.ID = 10
		seedPhase(t, pool, record.PhaseRow{Issue: issue.Key, Role: claim.RoleReviewer,
			Decision: &record.ReviewDecision{State: "approved", Head: headOne, Person: true}})
	}
	seedPR(t, pool, pr)
	engine := testEngine(config.DesignGateRootIssues, nil)
	engine.cfg.CommentReviews = commentMode
	publish := streamPublisherWith(t, pool, engine, []intake.LinkedPullRequest{{Issue: issue.Key, Repo: issue.Repo, Number: 43, Branch: "linked"}}, intake.ConsumerSpec{
		Project: issue.Project, Repositories: []ghrepo.Repository{ghrepo.MustParse(issue.Repo)},
		ReviewPermission: func(_ context.Context, f intake.PullRequestReview) (bool, error) {
			return f.Author == "maintainer", nil
		},
	})
	// Reconstructed from GitHub's review GET (same ID and submitted_at) and its review_dismissed
	// timeline event (previous state approved, dismissed at 2026-12-07T01:43:35Z). Both webhook
	// payloads name the original submission time. Repository, actor, and commit names are anonymized.
	approval := intake.PullRequestReview{Repo: issue.Repo, Number: 42, ID: 6214393395, State: "approved",
		CommitID: headOne, HeadSHA: headOne, Author: "maintainer",
		SubmittedAt: time.Date(2026, 12, 7, 1, 6, 17, 0, time.UTC)}
	apply := func(review intake.PullRequestReview) {
		t.Helper()
		action := "submitted"
		if review.State == "dismissed" {
			action = "dismissed"
		}
		// A listener that predates review_id and submitted_at carries neither.
		payload := map[string]any{
			"kind": "review", "action": action, "repo": review.Repo, "number": strconv.Itoa(review.Number),
			"parent_kind": "pr", "state": review.State, "commit_id": review.CommitID,
			"head_sha": review.HeadSHA, "author": review.Author,
		}
		if review.ID != 0 {
			payload["review_id"] = strconv.FormatInt(review.ID, 10)
		}
		if !review.SubmittedAt.IsZero() {
			payload["submitted_at"] = review.SubmittedAt.Format(time.RFC3339)
		}
		publish(fmt.Sprintf("notifications.github.acme.widgets.pr.%d.review", review.Number), "github", payload)
	}
	pushedAt := approval.SubmittedAt.Add(-30 * time.Second)
	push := func(number int, head string) {
		t.Helper()
		before := storedPullRequest(t, pool, issue.Repo, number)
		if before == nil {
			t.Fatalf("push of #%d: no pull request recorded", number)
		}
		pushedAt = pushedAt.Add(time.Minute)
		publish(fmt.Sprintf("notifications.github.acme.widgets.pr.%d", number), "github", map[string]any{
			"kind": "pr", "action": "synchronize", "repo": issue.Repo, "number": strconv.Itoa(number),
			"head_repo": issue.Repo, "head_ref": before.Branch, "head_sha": head, "before": before.HeadSHA,
			"base_ref": "main", "updated_at": pushedAt.Format(time.RFC3339), "merged": "false",
		})
		if after := storedPullRequest(t, pool, issue.Repo, number); after == nil || after.HeadSHA != head {
			t.Fatalf("the push of #%d to %s was not taken: %+v", number, head, after)
		}
	}
	return apply, push, approval, pool
}

// The reviewer can complete before its review arrives and before the issue is held from reviewing:
// the review then lands while held, and the retry that restores reviewing finds both halves of the
// round already in. It ends the round there rather than starting the reviewer again, whose second
// completion of the same commit would be refused as not new and leave the issue in reviewing.
func TestARetryEndsARoundWhoseReviewerCompletedBeforeTheHold(t *testing.T) {
	t.Parallel()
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
	}
}

// A round the retry restores to reviewing that its reviewer completed before the hold, and that no
// review decides, is stuck as it was: the restarted reviewer's task says why, so it submits the
// decision rather than reviewing afresh. The architect ordered the retry, so it is told nothing new:
// the one review-stuck notice is the completion's, and a second would read as the reviewer's answer.
func TestARetryOfAStuckRoundTellsTheReviewerWhy(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReviewOf(t, pool, headOne, "green")
	engine := testEngine(config.DesignGateRootIssues, nil)
	apply := applyFacts(t, pool, engine)
	for i, fact := range []intake.Fact{
		intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1},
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

// The retry restores the phase the hold came from and starts its worker. It re-decides no CI
// result: a settlement that reached the issue while it was held moved nothing, as it would have
// moved nothing had it arrived with the issue in its phase (dispatch://INFRA-714/spec R1), so the
// restored worker reads the head's checks itself. Nothing goes back to implementing and the
// architect hears no checks-red, from whatever phase the hold was taken.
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

// A round ends only on a review that decides it: an APPROVE of the head or a REQUEST_CHANGES. A
// reviewer that completes its round with none - it submitted a COMMENT, a review in any other
// state, or no review at all - leaves the issue in reviewing with nothing on its way to end it, so
// its architect is told, naming the head, and told again each time the reviewer (the review App)
// submits another review that decides nothing. A reply on a review thread is a review GitHub gives
// no body, not a submitted one, and it tells nothing; nor does anyone else's comment, which changes
// nothing about the round. A review that arrives before the reviewer completes tells nobody: the
// completion is still to come. A deciding review from the same round still ends it, as always.
func TestARoundNoReviewDecidesTellsTheArchitect(t *testing.T) {
	t.Parallel()
	// testEngine's clock applies the completion at midnight; GitHub stamps each review's submission,
	// and answerSkew bounds how far the two clocks can disagree.
	early, late := time.Date(2026, 9, 22, 23, 59, 0, 0, time.UTC), time.Date(2026, 9, 23, 0, 0, 30, 0, time.UTC)
	withinSkew := time.Date(2026, 9, 23, 0, 0, 5, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		before   []string
		after    []intake.PullRequestReview
		told     int
		decision string
		want     phase.Phase
	}{
		{name: "a COMMENT, then the reviewer completes", before: []string{"commented"}, told: 1, decision: "approved", want: phase.Accepting},
		{name: "no review at all", told: 1, decision: "approved", want: phase.Accepting},
		{name: "the reviewer completes, then its COMMENT submitted after the completion", after: []intake.PullRequestReview{{State: "commented", Author: testReviewApp, Body: "one more thought", Submitted: reviewerSubmitted(""), SubmittedAt: late}},
			told: 2, decision: "changes_requested", want: phase.Implementing},
		{name: "the reviewer completes, then its COMMENT submitted before the completion, delivered after", after: []intake.PullRequestReview{{State: "commented", Author: testReviewApp, Body: "one more thought", Submitted: reviewerSubmitted(""), SubmittedAt: early}},
			told: 1, decision: "changes_requested", want: phase.Implementing},
		{name: "the reviewer completes, then its COMMENT with no submission time", after: []intake.PullRequestReview{{State: "commented", Author: testReviewApp, Body: "one more thought", Submitted: reviewerSubmitted("")}},
			told: 1, decision: "approved", want: phase.Accepting},
		{name: "the reviewer completes, then its COMMENT submitted within the clocks' skew of the completion", after: []intake.PullRequestReview{{State: "commented", Author: testReviewApp, Body: "one more thought", Submitted: reviewerSubmitted(""), SubmittedAt: withinSkew}},
			told: 1, decision: "approved", want: phase.Accepting},
		{name: "the reviewer completes, then its reply on a review thread", after: []intake.PullRequestReview{{State: "commented", Author: testReviewApp, SubmittedAt: late}},
			told: 1, decision: "approved", want: phase.Accepting},
		{name: "the reviewer completes, then another account's COMMENT", after: []intake.PullRequestReview{{State: "commented", Author: "a-human", Body: "a thought", SubmittedAt: late}},
			told: 1, decision: "approved", want: phase.Accepting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedReviewOf(t, pool, headOne, "green")
			engine := testEngine(config.DesignGateRootIssues, nil)
			apply := applyFacts(t, pool, engine)
			review := func(id string, review intake.PullRequestReview) {
				t.Helper()
				review.Repo, review.Number, review.CommitID = "sjawhar/legion", 42, headOne
				apply(id, review)
			}
			for i, state := range tc.before {
				review(fmt.Sprintf("before-%d", i), intake.PullRequestReview{State: state, Author: testReviewApp, Body: "the " + state + " review"})
				if got := reviewStuckNotices(t, pool); len(got) != 0 {
					t.Fatalf("a %s review before the reviewer completed told the architect %+v, want nothing", state, got)
				}
			}
			if result := complete(t, pool, engine, "complete", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer,
				Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1}); result.Refusal != nil {
				t.Fatalf("the reviewer's completion was refused: %+v", result.Refusal)
			}
			for i, after := range tc.after {
				review(fmt.Sprintf("after-%d", i), after)
			}
			if got := issuePhase(t, pool); got != phase.Reviewing {
				t.Fatalf("after the reviews that followed the completion the issue is in %s, want reviewing", got)
			}
			told := reviewStuckNotices(t, pool)
			if len(told) != tc.told {
				t.Fatalf("the architect was told %d times (%+v), want %d", len(told), told, tc.told)
			}
			for _, notice := range told {
				if notice.Role != claim.RoleReviewer || notice.Phase != phase.Reviewing || !strings.Contains(notice.Reason, headOne) ||
					notice.Topic != "notifications.role.legion-legion-legion-208-reviewer" {
					t.Fatalf("notice %+v, want the reviewer's reviewing round, naming the head, at the reviewer's role topic", notice)
				}
			}
			if told[0].Summary != "the reviewer's completion" || len(told) == 2 && told[1].Summary != "the reviewer's review" {
				t.Fatalf("notices %+v, want the first written by the reviewer's completion and any second by its review", told)
			}
			review("decides", intake.PullRequestReview{State: tc.decision, Author: testReviewApp, Body: "the decision", Submitted: reviewerSubmitted(headOne), SubmittedAt: late})
			if got := issuePhase(t, pool); got != tc.want {
				t.Fatalf("after the %s review the issue is in %s, want %s", tc.decision, got, tc.want)
			}
			if got := reviewStuckNotices(t, pool); len(got) != tc.told {
				t.Fatalf("the deciding review told the architect again: %+v", got)
			}
		})
	}
}

// On a public repository any GitHub account can review a pull request, so a review decides a round
// only when the review App submitted it or its author has write access or higher to the repository,
// which intake reads from GitHub before the fact arrives (intake.PullRequestReview.AuthorCanWrite).
// Anyone else's APPROVE or REQUEST_CHANGES decides nothing, as a COMMENT does, and so does one by
// an author GitHub answers 404, or a 403 that is not its rate limit, for (intake retries every other
// failed read before the review arrives): a round the reviewer completed undecided stays stuck, the
// architect is told nothing more, and the review App's decision, submitted before the other review
// but delivered after it, still ends the round. The review App's own reviews decide by its login
// and the claim that the daemon's record of submitting them names (byReviewer), never by write
// access: GitHub gives its bot account no collaborator permission of its own.
//
// Under `review_on_github: comment` (Config.CommentReviews) no review of the review App decides,
// the reviewer's own included: its APPROVE and its REQUEST_CHANGES leave the round as stuck as a
// stranger's, refused at every head for that reason, against the reviewer's claim and against no
// claim alike (reviewersClaim reads none where the reviewer's step has no worker), so the daemon's
// read of the list judges them once, and the architect is told that the reviewer's verdict decides.
// A writer's review decides as before.
func TestOnlyTheReviewAppOrAWriterDecidesARound(t *testing.T) {
	t.Parallel()
	submitted := time.Date(2026, 9, 23, 0, 1, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, author, state string
		canWrite            bool
		want                phase.Phase
	}{
		{name: "the review App's approval", author: testReviewApp, state: "approved", want: phase.Accepting},
		{name: "the review App's request for changes", author: testReviewApp, state: "changes_requested", want: phase.Implementing},
		{name: "an approval by an account with write access", author: "a-writer", canWrite: true, state: "approved", want: phase.Accepting},
		{name: "a request for changes by an account with write access", author: "a-writer", canWrite: true, state: "changes_requested", want: phase.Implementing},
		{name: "an approval by an account without write access", author: "a-reader", state: "approved", want: phase.Reviewing},
		{name: "a request for changes by an account without write access", author: "a-reader", state: "changes_requested", want: phase.Reviewing},
		{name: "another App's approval", author: "another-app[bot]", state: "approved", want: phase.Reviewing},
	} {
		for _, comment := range []bool{false, true} {
			want, decision := tc.want, phase.Accepting
			name := tc.name
			if comment {
				name += " under comment reviews"
				decision = phase.Reviewing
				if tc.author == testReviewApp {
					want = phase.Reviewing
				}
			}
			t.Run(name, func(t *testing.T) {
				pool := migratedPool(t)
				seedReviewOf(t, pool, headOne, "green")
				engine := testEngine(config.DesignGateRootIssues, nil)
				engine.cfg.CommentReviews = comment
				apply := applyFacts(t, pool, engine)
				complete(t, pool, engine, "complete", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", Commit: headOne, HandoffRecord: "review-1", HandoffVersion: 1})
				told := reviewStuckNotices(t, pool)
				if len(told) != 1 {
					t.Fatalf("the reviewer's completion told the architect %d times (%+v), want once", len(told), told)
				}
				if verdictDecides := strings.Contains(told[0].Reason, commentReviewsDecideNothing); verdictDecides != comment {
					t.Errorf("the stuck notice says the reviewer's verdict decides: %t, want %t: %q", verdictDecides, comment, told[0].Reason)
				}
				review := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 8, SubmittedAt: submitted.Add(time.Minute), State: tc.state,
					CommitID: headOne, Author: tc.author, AuthorCanWrite: tc.canWrite, Body: "the review", Submitted: submittedBy(tc.author, headOne)}
				if comment && tc.author == testReviewApp {
					for _, reviewer := range []claim.Token{reviewClaim, ""} {
						refusal := engine.RefusesRound(review, record.PullRequest{HeadSHA: headOne}, reviewer)
						if !strings.Contains(refusal.Reason, commentReviewsDecideNothing) || refusal.Lasts != RefusedAtEveryHead {
							t.Errorf("the reviewer's own review under comment reviews, judged against the reviewer claim %q, is refused %+v, want a refusal at every head because %s", reviewer, refusal, commentReviewsDecideNothing)
						}
					}
				}
				apply("review", review)
				if got := issuePhase(t, pool); got != want {
					t.Fatalf("after the review the issue is in %s, want %s", got, want)
				}
				if want != phase.Reviewing {
					return
				}
				if got := reviewStuckNotices(t, pool); len(got) != 1 {
					t.Fatalf("a review that decides nothing told the architect again: %+v", got)
				}
				apply("the reviewer's decision", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 7, SubmittedAt: submitted, State: "approved",
					CommitID: headOne, Author: testReviewApp, Body: "the decision", Submitted: reviewerSubmitted(headOne)})
				if got := issuePhase(t, pool); got != decision {
					t.Fatalf("after the review App's approval the issue is in %s, want %s", got, decision)
				}
			})
		}
	}
}

// A round stuck on an approval of other code - the reviewer's approval of an earlier head, or a
// person's approval of the head where the reviewer completed at another - tells the architect what
// ends it: under `review_on_github: comment` (Config.CommentReviews) the reviewer's verdict at its
// completion (verdictEnds), and otherwise an APPROVE of the head.
func TestARoundStuckOnOtherCodeNamesWhatEndsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		decision record.ReviewDecision
	}{
		{name: "the reviewer's approval of an earlier head", decision: record.ReviewDecision{State: "approved", Head: headOne}},
		{name: "a person's approval of the head the reviewer did not complete at", decision: record.ReviewDecision{State: "approved", Head: headTwo, Person: true}},
	} {
		for _, comment := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, comment reviews %t", tc.name, comment), func(t *testing.T) {
				t.Parallel()
				engine := testEngine(config.DesignGateRootIssues, nil)
				engine.cfg.CommentReviews = comment
				decision := tc.decision
				row := record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, HandoffCommit: headOne, Decision: &decision}
				pr := record.PullRequest{State: record.PullRequestOpen, Repo: "sjawhar/legion", Number: 42, HeadSHA: headTwo}
				r := engine.pullRound(phase.Reviewing, row, &pr, true)
				if r.outcome != roundStuck || r.cause != stuckApprovedOtherCode {
					t.Fatalf("the round is %+v, want it stuck on an approval of other code", r)
				}
				if named := strings.Contains(r.reason, verdictEnds(headTwo)); named != comment {
					t.Errorf("the stuck notice says the reviewer's verdict ends the round: %t, want %t: %q", named, comment, r.reason)
				}
			})
		}
	}
}

// An approval ends the round only while it approves the head's code. One that does not - the pull
// request has moved on since the head the approval names, by a push that may have changed code -
// leaves the round as stuck as no review at all, so the architect is told, once, when the round
// becomes stuck, by whichever fact made it so: the
// completion, or the arrival of the new head a push was still on its way from. A push recorded
// late that leaves the round stuck the same way tells nothing more. An approval of the head, or a
// request for changes, then ends the round and tells nothing further. A round whose
// approved head a push is still on its way from is open, not stuck, and tells nobody: the
// push's new head decides whether the approval stands. Each round's push comes before its
// approval, since an approval of the head the pull request stands at ends the round as it lands
// (dispatch://INFRA-714/spec R1). No CI verdict is read anywhere here
// (TestAnApprovalEndsTheRoundWhateverCISays).
func TestARoundItsApprovalCannotEndTellsTheArchitect(t *testing.T) {
	t.Parallel()
	approve := func(head string) intake.Fact {
		return intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: head, Author: testReviewApp, Body: "approved", Submitted: reviewerSubmitted(head)}
	}
	requestChanges := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "changes_requested", CommitID: headTwo, Author: testReviewApp, Body: "fix the widget", Submitted: reviewerSubmitted(headTwo)}
	complete := intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1}
	sync := func(head string) intake.Fact {
		return intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: head}
	}
	// A push leaves GitHub's answer for the head before it saying nothing about the new head
	// (classify's advance), so the round that ends on an approval of that head ends on a read of
	// it: the daemon's own, which every push asks for (workflow's askMergeState).
	read := func(head string) intake.Fact {
		return intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: head,
			Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean}
	}
	push := func(from, to string) intake.Fact {
		return intake.Push{Repo: "sjawhar/legion", Branch: "legion/LEGION-208", Before: from, After: to, Pusher: "legion-reviewer[bot]"}
	}
	for _, tc := range []struct {
		name  string
		steps []intake.Fact
		// told is what the one notice's reason names, and by the fact that wrote it; empty, the
		// architect is told nothing.
		told []string
		by   string
		// then is what ends the round, read before approved where the push dropped GitHub's
		// answer for the head.
		then []intake.Fact
		want phase.Phase
	}{
		{name: "a push since the approved head, then an approval of the head",
			steps: []intake.Fact{sync(headTwo), push(headOne, headTwo), approve(headOne), complete},
			told:  []string{headTwo}, by: "the reviewer's completion", then: []intake.Fact{read(headTwo), approve(headTwo)}, want: phase.Accepting},
		{name: "a push since the approved head, then a request for changes",
			steps: []intake.Fact{sync(headTwo), push(headOne, headTwo), approve(headOne), complete},
			told:  []string{headTwo}, by: "the reviewer's completion", then: []intake.Fact{requestChanges}, want: phase.Implementing},
		{name: "a second push recorded after the completion",
			steps: []intake.Fact{sync(headTwo), push(headOne, headTwo), sync(headThree), approve(headOne), complete, push(headTwo, headThree)},
			told:  []string{headThree}, by: "the reviewer's completion", then: []intake.Fact{read(headThree), approve(headThree)}, want: phase.Accepting},
		{name: "a push whose new head has not arrived",
			steps: []intake.Fact{push(headOne, headTwo), approve(headOne), complete}, want: phase.Reviewing},
		{name: "a push whose new head arrives after the completion",
			steps: []intake.Fact{push(headOne, headTwo), approve(headOne), complete, sync(headTwo)},
			told:  []string{headTwo}, by: "a push", then: []intake.Fact{read(headTwo), approve(headTwo)}, want: phase.Accepting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedReviewOf(t, pool, headOne, "green")
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
			for i, fact := range tc.steps {
				if result := apply(fmt.Sprintf("step-%d", i), fact); result.Refusal != nil {
					t.Fatalf("step %d (%T) was refused: %+v", i, fact, result.Refusal)
				}
			}
			if got := issuePhase(t, pool); got != phase.Reviewing {
				t.Fatalf("the issue is in %s, want reviewing", got)
			}
			told := reviewStuckNotices(t, pool)
			if len(tc.told) == 0 && len(told) != 0 {
				t.Fatalf("the architect was told %+v, want nothing while the push's new head is on its way", told)
			}
			if len(tc.told) != 0 {
				if len(told) != 1 {
					t.Fatalf("the architect was told %d times (%+v), want once", len(told), told)
				}
				for _, want := range tc.told {
					if !strings.Contains(told[0].Reason, want) {
						t.Fatalf("the notice's reason %q does not name %q", told[0].Reason, want)
					}
				}
				if told[0].Summary != tc.by {
					t.Fatalf("the notice was written by %q, want %q", told[0].Summary, tc.by)
				}
			}
			for i, fact := range tc.then {
				if result := apply(fmt.Sprintf("then-%d", i), fact); result.Refusal != nil {
					t.Fatalf("then %d (%T) was refused: %+v", i, fact, result.Refusal)
				}
			}
			if got := issuePhase(t, pool); got != tc.want {
				t.Fatalf("the issue is in %s, want %s", got, tc.want)
			}
			if got := reviewStuckNotices(t, pool); len(got) != len(told) {
				t.Fatalf("the round's end told the architect again: %+v", got)
			}
		})
	}
}

// GitHub delivers a branch's push and the pull request's synchronize in either order. A round
// already stuck - its reviewer completed before its approval landed - is re-asked by the head's
// arrival whether or not the head's push is known yet: any push may change code, so the decision
// must now be of the new head, and the architect is told once that the round is stuck there. The
// push, arriving on either side of its head, leaves the round stuck the same way and tells nothing
// more, and so does an approval of the head the push replaced, which the footer rule sets aside
// where it stands (refusesRound): the round is stuck in the way it was already told.
// Both orders tell the same notices.
func TestAHeadArrivingReasksAStuckRoundInEitherOrder(t *testing.T) {
	t.Parallel()
	// A step is a fact and how many review-stuck notices the outbox holds once it is applied.
	type step struct {
		fact intake.Fact
		told int
	}
	complete := intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1}
	approve := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headOne, Author: testReviewApp, Body: "approved", Submitted: reviewerSubmitted(headOne)}
	sync := intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: headTwo}
	push := intake.Push{Repo: "sjawhar/legion", Branch: "legion/LEGION-208", Before: headOne, After: headTwo, Pusher: "legion-implementer[bot]"}
	// told is each review-stuck notice in the order written: the fact that wrote it, and what its
	// reason names.
	told := []record.Notice{{Summary: byCompletion, Reason: "APPROVE of head " + headOne + " or"}, {Summary: byPush, Reason: "APPROVE of head " + headTwo + " or"}}
	for _, tc := range []struct {
		name  string
		steps []step
	}{
		{name: "the head before its push", steps: []step{{complete, 1}, {sync, 2}, {push, 2}, {approve, 2}}},
		{name: "the push before its head", steps: []step{{complete, 1}, {push, 1}, {sync, 2}, {approve, 2}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedReviewOf(t, pool, headOne, "green")
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
			for i, s := range tc.steps {
				if result := apply(fmt.Sprintf("step-%d", i), s.fact); result.Refusal != nil {
					t.Fatalf("step %d (%T) was refused: %+v", i, s.fact, result.Refusal)
				}
				if got := reviewStuckNotices(t, pool); len(got) != s.told {
					t.Fatalf("after step %d (%T) the architect was told %d times (%+v), want %d", i, s.fact, len(got), got, s.told)
				}
			}
			if got := issuePhase(t, pool); got != phase.Reviewing {
				t.Fatalf("the issue is in %s, want reviewing", got)
			}
			got := reviewStuckNotices(t, pool)
			if len(got) != len(told) {
				t.Fatalf("the architect was told %d times (%+v), want %d", len(got), got, len(told))
			}
			for i, want := range told {
				if got[i].Summary != want.Summary || !strings.Contains(got[i].Reason, want.Reason) {
					t.Fatalf("notice %d was written by %q naming %q, want by %q naming %q", i, got[i].Summary, got[i].Reason, want.Summary, want.Reason)
				}
			}
		})
	}
}

// An approval of a head the record has not reached - the reviewer approved the head its own push
// left while the synchronize that brings it was still on its way - decides nothing where it
// lands: a review the review App submitted decides only when its Legion footer names the head
// the record stands at (refusesRound). The round stays open, the head's arrival finds it stuck
// there, and the same approval read again once the record holds the head its footer names -
// which the daemon's read of the pull request's reviews does within its two minutes (daemon's
// readReviews) - ends the round on the read the arrival asked for, GitHub's verdict having gone
// with the move (dispatch://INFRA-714 R2). An approval of a head the branch never reached decides
// nothing however often it is read.
func TestAnApprovalOfAHeadTheRecordHasNotReachedDecidesOnlyOnceItArrives(t *testing.T) {
	t.Parallel()
	complete := intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1}
	approve := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headTwo, Author: testReviewApp, Body: "approved", Submitted: reviewerSubmitted(headTwo)}
	sync := func(head string) intake.Fact {
		return intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: head}
	}
	for _, tc := range []struct {
		name string
		head string
		want phase.Phase
		// told is every review-stuck notice the round writes, by the fact that wrote it: the
		// completion's at the head the record held, and the arrival's at the head it moves to,
		// which is a head the round is stuck at afresh.
		told []string
	}{
		{name: "the approved head arrives", head: headTwo, want: phase.Accepting, told: []string{byCompletion, byPush}},
		{name: "a head above the approved one arrives", head: headThree, want: phase.Reviewing, told: []string{byCompletion, byPush}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedReviewOf(t, pool, headOne, "green")
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
			for i, fact := range []intake.Fact{approve, complete, sync(tc.head)} {
				if result := apply(fmt.Sprintf("step-%d", i), fact); result.Refusal != nil {
					t.Fatalf("step %d (%T) was refused: %+v", i, fact, result.Refusal)
				}
			}
			if got := issuePhase(t, pool); got != phase.Reviewing {
				t.Fatalf("after the head arrived the issue is in %s, want reviewing: the approval named a head the record had not reached", got)
			}
			told := func(step string) {
				t.Helper()
				got := reviewStuckNotices(t, pool)
				if len(got) != len(tc.told) {
					t.Fatalf("after %s the architect was told %+v, want %d times", step, got, len(tc.told))
				}
				for i, want := range tc.told {
					if got[i].Summary != want {
						t.Fatalf("after %s notice %d was written by %q, want by %q", step, i, got[i].Summary, want)
					}
				}
			}
			told("the head arrived")

			apply("read", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: tc.head,
				Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
			if got := issuePhase(t, pool); got != phase.Reviewing {
				t.Fatalf("after GitHub answered for %s the issue is in %s, want reviewing: no review has decided the round", tc.head, got)
			}
			// The read of the pull request's reviews applies the same review again, as an event
			// of its own: at the head its footer names it decides the round, and at any other
			// head it is set aside again.
			apply("review-read", approve)
			if got := issuePhase(t, pool); got != tc.want {
				t.Fatalf("after the approval was read again at head %s the issue is in %s, want %s", tc.head, got, tc.want)
			}
			// A round stuck as it already was tells nothing again, and the round the approval
			// ended tells nothing either.
			told("the approval read again")
		})
	}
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

// seedRoundOneRows seeds LEGION-208's implementer and reviewer rows as a first review round holds
// them. The implementer's row names the claim its completion carried, the implementer's own (the
// claim of the run its step ran, seedAt). The reviewer stands on the entry the round's start
// raised, with its task, raised before any review of the round, on the run that start opened
// (roundEntryOnOpenRun, record.RunEntry and record.Run.StartedAt), as every round's entry does:
// only a review submitted after that entry moves the commit the reviewer read (workflow's review).
// Where the issue stands short of reviewing, so no run of the reviewer's is open, the entry is
// raised on a run of its step that starts and ends at once (seedEntry), and the issue stands where
// it stood. Its row names no claim yet: the reviewer submits its review before it completes, and
// only a completion writes a row's claim (record.PhaseRow.Claim, which the engine's completion
// handler writes). The reviewer's claim is recorded as the daemon records it, under the token the
// daemon names it by (reviewClaim) and with the session its agent registered, the session
// reviewBody's footer names.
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

// seedClaimSession records the reviewer claim's session identity for byReviewer's ClaimSession
// read (seedClaimSessionAs).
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

// reviewerDecision is LEGION-208's reviewer row's recorded decision, nil until a review decides.
func reviewerDecision(t *testing.T, pool *pgxpool.Pool) *record.ReviewDecision {
	t.Helper()
	return phaseRowOf(t, pool, claim.RoleReviewer).Decision
}

// The controller holds the review App's token too, so its own reviews, and a sibling tree's or an
// architect's, arrive under the review App's own login. The workflow tells the reviewer's own
// review from any other by the daemon's record of the submission
// (intake.PullRequestReview.Submitted), whose claim must be the reviewer's. A review-App review the
// daemon submitted for another claim decides nothing: it is set aside, the round stays undecided,
// and the line logged names both claims. The reviewer's own decides exactly as before.
func TestAReviewAppReviewForAnotherClaimIsSetAside(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReviewOf(t, pool, headOne, "green")
	var logs bytes.Buffer
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logs, nil)))
	apply := applyFacts(t, pool, engine)
	complete(t, pool, engine, "complete", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1})

	other := wakeTokenOf(t, "LEGION-208", claim.RoleTester)
	apply("another claim's approval", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1, State: "approved", CommitID: headOne,
		Author: testReviewApp, Body: "ship it", Submitted: submittedAt(other, headOne, 0), SubmittedAt: time.Date(2026, 9, 23, 0, 1, 0, 0, time.UTC)})
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after another claim's review the issue is in %s, want reviewing", got)
	}
	if got := reviewerDecision(t, pool); got != nil {
		t.Fatalf("the reviewer's decision = %+v, want nil", got)
	}
	if got := logs.String(); !strings.Contains(got, "a review decides nothing: the daemon submitted it for the claim "+string(other)+", not the reviewer's") ||
		!strings.Contains(got, "submitted_claim="+string(other)) || !strings.Contains(got, "reviewer_claim="+string(reviewClaim)) {
		t.Fatalf("logs = %s, want the set-aside line naming both claims", got)
	}

	apply("the reviewer's own approval", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 2, State: "approved", CommitID: headOne,
		Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headOne), SubmittedAt: time.Date(2026, 9, 23, 0, 2, 0, 0, time.UTC)})
	if got := issuePhase(t, pool); got != phase.Accepting {
		t.Fatalf("after the reviewer's own review the issue is in %s, want accepting", got)
	}
}

// In the reviewer's first round its row names no claim (seedRoundOneRows): the reviewer submits the
// review of its first round before it completes, and only a completion writes a row's claim. The
// reviewer's claim is the one the daemon starts the reviewer under, in that round as in every later
// one (reviewersClaim), so a review-App APPROVE or REQUEST_CHANGES the daemon submitted for another
// claim decides nothing in round 1 either: it is set aside as in a later round, the issue stays in
// reviewing and the round has no decision. The reviewer's own review decides, and records the
// commit it read. Each review is the review App's as production delivers it: the daemon never
// reads write access for the review App's login, so AuthorCanWrite is false.
func TestInTheReviewersFirstRoundOnlyItsOwnClaimDecides(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state string
		// other is whether the daemon submitted the review for another claim than the reviewer's.
		other    bool
		want     phase.Phase
		reviewed string
	}{
		{name: "another claim's approval", state: "approved", other: true, want: phase.Reviewing},
		{name: "another claim's request for changes", state: "changes_requested", other: true, want: phase.Reviewing},
		{name: "the reviewer's own approval", state: "approved", want: phase.Accepting, reviewed: headOne},
		{name: "the reviewer's own request for changes", state: "changes_requested", want: phase.Implementing, reviewed: headOne},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedReviewOf(t, pool, headOne, "green")
			var logs bytes.Buffer
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logs, nil))))
			by := reviewClaim
			if tc.other {
				by = wakeTokenOf(t, "LEGION-208", claim.RoleTester)
			}
			apply("review", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1, State: tc.state, CommitID: headOne, Author: testReviewApp,
				Body: "the review", Submitted: roundSubmitted(t, pool, by, headOne), SubmittedAt: time.Date(2026, 9, 23, 0, 1, 0, 0, time.UTC)})
			row := reviewerRow(t, pool)
			if row.Claim != "" {
				t.Fatalf("the reviewer's row names the claim %q, want none: no completion of the reviewer's was applied", row.Claim)
			}
			if got := issuePhase(t, pool); got != tc.want {
				t.Fatalf("after the review the issue is in %s, want %s", got, tc.want)
			}
			switch {
			case tc.other && row.Decision != nil:
				t.Fatalf("the round's decision = %+v, want none: the daemon submitted the review for %s, not the reviewer's claim", row.Decision, by)
			case !tc.other && (row.Decision == nil || row.Decision.State != tc.state || row.Decision.Head != headOne):
				t.Fatalf("the round's decision = %+v, want the review's %s at %s", row.Decision, tc.state, headOne)
			}
			if row.ReviewedHead != tc.reviewed {
				t.Fatalf("the reviewer's row reads the reviewed commit %q, want %q", row.ReviewedHead, tc.reviewed)
			}
			setAside := strings.Contains(logs.String(), "a review decides nothing: the daemon submitted it for the claim "+string(by)+", not the reviewer's")
			if setAside != tc.other {
				t.Fatalf("logs = %s, want the set-aside line logged: %t", logs.String(), tc.other)
			}
			if tc.other && (!strings.Contains(logs.String(), "submitted_claim="+string(by)) || !strings.Contains(logs.String(), "reviewer_claim="+string(reviewClaim))) {
				t.Fatalf("logs = %s, want the set-aside line naming both claims", logs.String())
			}
		})
	}
}

// A comment delivered after the reviewer completes an undecided round is the reviewer's answer
// only where the daemon submitted it for the reviewer's claim (byReviewer); one submitted for
// another claim is nobody's answer and tells the architect nothing more.
func TestACommentForAnotherClaimIsNotTheReviewersAnswer(t *testing.T) {
	t.Parallel()
	late := time.Date(2026, 9, 23, 0, 1, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		other bool
		want  int
	}{
		{name: "a comment submitted for another claim", other: true, want: 1},
		{name: "a comment submitted for the reviewer's claim", want: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedReviewOf(t, pool, headOne, "green")
			engine := testEngine(config.DesignGateRootIssues, nil)
			apply := applyFacts(t, pool, engine)
			complete(t, pool, engine, "complete", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1})
			if got := reviewStuckNotices(t, pool); len(got) != 1 {
				t.Fatalf("the completion told the architect %d times (%+v), want once", len(got), got)
			}
			by := reviewClaim
			if tc.other {
				by = wakeTokenOf(t, "LEGION-208", claim.RoleTester)
			}
			apply("comment", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 9, State: "commented", CommitID: headOne, Author: testReviewApp,
				Body: "one more thought", Submitted: submittedAt(by, headOne, 0), SubmittedAt: late})
			if got := reviewStuckNotices(t, pool); len(got) != tc.want {
				t.Fatalf("after the comment the architect was told %d times (%+v), want %d", len(got), got, tc.want)
			}
		})
	}
}

// A review-App review the daemon holds no record of, while the reviewer's claim stands, decides
// nothing: nothing says whose it is, so it is set aside at every head, and its set-aside line names
// no submitted claim.
func TestAReviewAppReviewWithNoRecordIsSetAside(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReviewOf(t, pool, headOne, "green")
	var logs bytes.Buffer
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logs, nil)))
	apply := applyFacts(t, pool, engine)
	complete(t, pool, engine, "complete", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1})
	apply("no record", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1, State: "approved", CommitID: headOne, Author: testReviewApp,
		Body: "ship it", SubmittedAt: time.Date(2026, 9, 23, 0, 1, 0, 0, time.UTC)})
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the review with no record the issue is in %s, want reviewing", got)
	}
	if got := reviewerDecision(t, pool); got != nil {
		t.Fatalf("the reviewer's decision = %+v, want nil", got)
	}
	if got := logs.String(); !strings.Contains(got, "a review decides nothing: the review App submitted it and the daemon has no record of submitting it, so it is nobody's") ||
		!strings.Contains(got, `submitted_claim=""`) {
		t.Fatalf("logs = %s, want the set-aside line with an empty submitted_claim", got)
	}
}

// A person's review is no review-App review: no record decides who wrote it, so the reviewer's
// claim recording no session changes nothing for it. An account with write access decides the
// round as before, and leaves the reviewer's commit where it stands, since the reviewer never read
// it. Its approval ends the round once the reviewer completes (reviewRound).
func TestAPersonsReviewDecidesWhileTheReviewersClaimRecordsNoSession(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReviewOf(t, pool, headOne, "green")
	seedClaimSession(t, pool, reviewClaim, "")
	engine := testEngine(config.DesignGateRootIssues, nil)
	apply := applyFacts(t, pool, engine)
	apply("a writer's approval", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1, State: "approved", CommitID: headOne,
		Author: "a-writer", AuthorCanWrite: true, Body: "looks good", SubmittedAt: time.Date(2026, 9, 23, 0, 1, 0, 0, time.UTC)})
	complete(t, pool, engine, "complete", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", Commit: headOne, HandoffRecord: "review-1", HandoffVersion: 1})
	if got := issuePhase(t, pool); got != phase.Accepting {
		t.Fatalf("after the writer's approval and the reviewer's completion the issue is in %s, want accepting", got)
	}
	row := reviewerRow(t, pool)
	if row.Decision == nil || row.Decision.State != "approved" || row.Decision.Head != headOne {
		t.Fatalf("the round's decision = %+v, want the writer's approval at %s", row.Decision, headOne)
	}
	if row.ReviewedHead != "" {
		t.Fatalf("the reviewer's row reads the reviewed commit %q, want none: a person's review moves no commit", row.ReviewedHead)
	}
}

// Envoy's normalizer caps a review's body before the daemon sees it
// (intake.PullRequestReview.BodyTruncated). A truncated review-App review the daemon holds no
// record of is set aside exactly as any other such review is, and its log line names the
// truncation.
func TestATruncatedReviewWithNoRecordIsSetAsideAndLogsTruncation(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReviewOf(t, pool, headOne, "green")
	var logs bytes.Buffer
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logs, nil)))
	apply := applyFacts(t, pool, engine)
	complete(t, pool, engine, "complete", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1})
	apply("truncated", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1, State: "approved", CommitID: headOne, Author: testReviewApp,
		Body: "a capped body", BodyTruncated: true, SubmittedAt: time.Date(2026, 9, 23, 0, 1, 0, 0, time.UTC)})
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the truncated review the issue is in %s, want reviewing", got)
	}
	if got := reviewerDecision(t, pool); got != nil {
		t.Fatalf("the reviewer's decision = %+v, want nil", got)
	}
	if got := logs.String(); !strings.Contains(got, "body_truncated=true") {
		t.Fatalf("logs = %s, want the set-aside line to carry body_truncated=true", got)
	}
}

// A review the reviewer submits through the daemon decides a round only when the head the daemon
// posted it at (record.SubmittedReview.Head) is the pull request's current head (refusesRound):
// GitHub rewrites a review's commit_id to that current head, so the
// record is the one thing that says which code the review read, and a force push back to a head
// the review never saw cannot forge it. An approval recorded at the head decides; one recorded at
// another head decides nothing and leaves the issue in reviewing with the refusal recorded for the
// stuck notice to name.
func TestAReviewAppReviewDecidesOnlyTheHeadItWasSubmittedAt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		head    string
		want    phase.Phase
		refused string
		logged  string
	}{
		{name: "submitted at the head", head: headOne, want: phase.Accepting},
		{
			name: "submitted at another head", head: headTwo, want: phase.Reviewing,
			refused: "it was submitted at " + headTwo + ", not the head " + headOne,
			logged:  "submitted_head=" + headTwo,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedReviewOf(t, pool, headOne, "green")
			var logs bytes.Buffer
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logs, nil))))
			apply("approve", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1, State: "approved", CommitID: headOne,
				Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(tc.head), SubmittedAt: time.Date(2026, 9, 22, 23, 59, 0, 0, time.UTC)})
			if got := issuePhase(t, pool); got != tc.want {
				t.Fatalf("after the approval the issue is in %s, want %s", got, tc.want)
			}
			decision := reviewerDecision(t, pool)
			if tc.refused == "" {
				if decision == nil || decision.State != "approved" || decision.Refused != "" {
					t.Fatalf("the reviewer's decision = %+v, want the approval recorded with no refusal", decision)
				}
				return
			}
			if decision == nil || decision.State != "" || decision.Refused != tc.refused {
				t.Fatalf("the reviewer's decision = %+v, want no decision and the refusal %q", decision, tc.refused)
			}
			if got := logs.String(); !strings.Contains(got, "a review decides nothing: "+tc.refused) ||
				!strings.Contains(got, tc.logged) || !strings.Contains(got, "head="+headOne) {
				t.Fatalf("logs = %s, want the refusal naming the recorded head and the pull request's", got)
			}
		})
	}
}

// The head the round records for a review is the head the review read, not the one GitHub lists
// the review under (reviewHead): the daemon records the head it posted a review-App review at,
// where GitHub's commit_id for it is the pull request's head as GitHub holds it, which GitHub
// moves onto each later head. Here the reviewer approves the head the
// record holds while the implementer's push to the next head is on its way, so the approval
// arrives with its record naming the head it read and a commit_id naming the head after it.
// Recorded from the commit_id, the approval would stand the moment that next head arrived and
// send the issue to accepting on code no review ever read. The commit the reviewer's next round is
// told (record.PhaseRow.ReviewedHead) is the recorded head for the same reason.
func TestTheRoundRecordsTheHeadTheReviewsRecordNames(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReviewOf(t, pool, headOne, "green")
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
	apply("push", intake.Push{Repo: "sjawhar/legion", Branch: "legion/LEGION-208", Before: headOne, After: headTwo, Pusher: "legion-implementer[bot]"})
	apply("approve", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1, State: "approved", CommitID: headTwo,
		Author: testReviewApp, Body: "ship it", Submitted: roundSubmitted(t, pool, reviewClaim, headOne), SubmittedAt: time.Date(2026, 9, 22, 23, 59, 0, 0, time.UTC)})
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the approval the issue is in %s, want reviewing: a push is on its way from the head it read", got)
	}
	if got := reviewerDecision(t, pool); got == nil || got.State != "approved" || got.Head != headOne {
		t.Fatalf("the reviewer's decision = %+v, want the approval recorded at %s, the head its record names", got, headOne)
	}
	if got := reviewerRow(t, pool).ReviewedHead; got != headOne {
		t.Fatalf("the reviewer's row reads the reviewed commit %q, want %s, the head its record names, and not %s, its commit_id", got, headOne, headTwo)
	}

	apply("sync", intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: headTwo})
	apply("read", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headTwo,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the push's head arrived the issue is in %s, want reviewing: no review read that head", got)
	}
	if got := reviewerDecision(t, pool); got == nil || got.Head != headOne {
		t.Fatalf("the reviewer's decision = %+v, want it still recorded at %s", got, headOne)
	}
}

// A REQUEST_CHANGES is held to its recorded head exactly as an approval is: one the daemon posted
// at a head the branch has left ends no round, so the issue stays in reviewing and the round
// goes stuck when its reviewer completes, rather than sending the work back on a reading of code
// the head no longer carries. The notice the architect gets names the refusal, which is the only
// thing that says why a round GitHub shows a review on has no decision
// (record.ReviewDecision.Refused).
func TestARequestForChangesNamingAnOlderHeadLeavesTheRoundStuck(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReviewOf(t, pool, headOne, "green")
	engine := testEngine(config.DesignGateRootIssues, nil)
	apply := applyFacts(t, pool, engine)
	apply("request-changes", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1, State: "changes_requested", CommitID: headOne,
		Author: testReviewApp, Body: "fix the widget", Submitted: reviewerSubmitted(headEarlier), SubmittedAt: time.Date(2026, 9, 22, 23, 59, 0, 0, time.UTC)})
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the request for changes the issue is in %s, want reviewing: it was submitted at a head the branch has left", got)
	}
	if got := implementerPass(t, pool); got != 0 {
		t.Fatalf("the implementer's passes = %d, want none: no review sent the work back", got)
	}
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
	}
	assertPhase(t, pool, phase.Reviewing)
	if got := reviewerDecision(t, pool); got != nil {
		t.Fatalf("round 2's reviewer row holds %+v, want nothing: the round's entry cleared round 1's decision and its refusal", got)
	}
	complete(t, pool, engine, "complete", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim,
		Summary: "reviewed", HandoffRecord: "review-2", HandoffVersion: 2})
	told := reviewStuckNotices(t, pool)
	if len(told) != 1 || strings.Contains(told[0].Reason, "was set aside") {
		t.Fatalf("review-stuck notices %+v, want one naming no refusal of the round before it", told)
	}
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

// Where the open run of the reviewer's step names another claim (RoleWorker), the reviewer is that
// claim (workflow's reviewersClaim), never the reviewer role's own token: only the review the
// daemon submitted for the claim on the step decides the round and records the head it read, and
// one submitted for the reviewer role's own token is set aside, the line naming the claim on the
// step as the reviewer's. The issue's plan is today's line as one task, a, standing at the
// reviewer's step, whose start wrote its run under the claim (seedStepRun) and its row: the issue
// is seeded on that plan before the review's pull request and rows (seedReviewHead).
func TestTheClaimOnTheReviewersStepDecidesTheRoundByItsOwnClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		by       claim.Token
		decides  bool
		want     phase.Phase
		reviewed string
	}{
		{name: "a request for changes submitted for the claim on the step", by: keyedReviewClaim, decides: true, want: phase.Implementing, reviewed: headOne},
		{name: "a request for changes submitted for the reviewer role's own token", by: reviewClaim, want: phase.Reviewing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedIssue(t, pool, reviewRoot())
			seedStepRun(t, pool, "LEGION-208", 1, []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}, 4, keyedReviewClaim)
			seedReviewHead(t, pool, headOne, "green", "ci")
			row := reviewerRow(t, pool)
			row.StepTask, row.StepPlace, row.Claim = "a", 4, keyedReviewClaim
			seedPhase(t, pool, row)
			var logs bytes.Buffer
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logs, nil))))
			apply("review", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1, State: "changes_requested", CommitID: headOne, Author: testReviewApp,
				Body: "the review", Submitted: roundSubmitted(t, pool, tc.by, headOne),
				SubmittedAt: time.Date(2026, 9, 23, 0, 1, 0, 0, time.UTC)})
			if got := issuePhase(t, pool); got != tc.want {
				t.Fatalf("after the review submitted for %s the issue is in %s, want %s: the reviewer is the claim %s",
					tc.by, got, tc.want, keyedReviewClaim)
			}
			got := reviewerRow(t, pool)
			switch {
			case !tc.decides && got.Decision != nil:
				t.Fatalf("the round's decision = %+v, want none: only the claim on the reviewer's step, %s, decides", got.Decision, keyedReviewClaim)
			case tc.decides && (got.Decision == nil || got.Decision.Head != headOne):
				t.Fatalf("the round's decision = %+v, want the request for changes of the claim on the step at %s", got.Decision, headOne)
			}
			if got.ReviewedHead != tc.reviewed {
				t.Fatalf("the reviewer's row reads the reviewed commit %q, want %q", got.ReviewedHead, tc.reviewed)
			}
			// A review set aside names, in the fields of its line, the claim it was submitted for and
			// the reviewer's claim: the claim on the reviewer's step.
			if !tc.decides && (!strings.Contains(logs.String(), "submitted_claim="+string(reviewClaim)) ||
				!strings.Contains(logs.String(), "reviewer_claim="+string(keyedReviewClaim))) {
				t.Fatalf("logs = %s, want the set-aside review's line to name %s as submitted and %s as the reviewer's claim", logs.String(), reviewClaim, keyedReviewClaim)
			}
		})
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
