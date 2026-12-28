package workflow

import (
	"context"
	"fmt"
	"reflect"
	"slices"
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
			ctx := t.Context()
			seedReview(t, pool, "green")
			anEarlierReviewRead(t, pool)
			engine := testEngine(config.DesignGateRootIssues, nil)
			const reviewID = 37
			review := func() {
				t.Helper()
				if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "github", "review", intake.PullRequestReview{
					Repo: "sjawhar/legion", Number: 42, ID: reviewID, State: tc.decision, CommitID: headOne, Author: testReviewApp, Body: "the review", Submitted: roundSubmitted(t, pool, reviewClaim, headOne),
					SubmittedAt: reviewTestedAt}, engine); err != nil {
					t.Fatalf("apply the review: %v", err)
				}
				pr := storedPullRequest(t, pool, "sjawhar/legion", 42)
				if pr == nil || pr.ReviewSeen.ID != reviewID {
					t.Fatalf("GitHub review %d was not recorded: %+v", reviewID, pr)
				}
				if row := reviewerRow(t, pool); row.Decision != nil || row.ReviewedHead != headEarlier || issuePhase(t, pool) != phase.Reviewing {
					t.Fatalf("the GitHub observation changed the round before Dispatch accepted a result: %+v", row)
				}
			}
			complete := func() {
				t.Helper()
				result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "reviewer-handoff", intake.HandoffComplete{Generation: 1,
					Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1}, completion(pool, engine, "reviewer-handoff"), engine)
				if err != nil || result.Refusal != nil {
					t.Fatalf("the reviewer's completion = %+v, %v; want it recorded", result.Refusal, err)
				}
				row := reviewerRow(t, pool)
				if row.HandoffRecord != "review-1" || row.HandoffVersion != 1 || row.Decision != nil ||
					row.ReviewedHead != headEarlier || issuePhase(t, pool) != phase.Reviewing {
					t.Fatalf("the handoff rewrote the round or lost the original report: %+v", row)
				}
			}
			if tc.completeFirst {
				complete()
				review()
			} else {
				review()
				complete()
			}
			continueWithRetainedReview(t, pool, engine, record.ReviewDecision{
				State: tc.decision, Head: headOne, Body: "the review", ReviewID: reviewID,
			})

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

// Exercise continuation from a review that has already been accepted by Dispatch.
func continueWithRetainedReview(t *testing.T, pool *pgxpool.Pool, engine *Engine, decision record.ReviewDecision) {
	t.Helper()
	row := reviewerRow(t, pool)
	row.Decision = &decision
	run := reviewerEntry(t, pool)
	onStored(t, pool, engine, "LEGION-208", func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		if err := recordReview(ctx, tx, engine.store, issue, &row, run, decision.Head); err != nil {
			return err
		}
		return engine.store.PutPhase(ctx, tx, row)
	})
	trigger := TriggerReviewApproved
	if decision.State == "changes_requested" {
		trigger = TriggerReviewRejected
	}
	move(t, pool, engine, "LEGION-208", trigger, record.TaskPlace{}, row)
}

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
			github := newGitHubFake(t, pool, engine, record.MergeStateClean)

			github.retainApproval("approve", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 11, State: "approved", CommitID: headOne,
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

			github.read()
			if got := issuePhase(t, pool); got != phase.Accepting {
				t.Fatalf("after GitHub reported the head clean the issue is in %s, want accepting", got)
			}
			if told := reviewStuckNotices(t, pool); len(told) != 0 {
				t.Fatalf("the architect was told the round was stuck %+v, want nothing", told)
			}
		})
	}
}

func TestAnApprovalOnADraftHeadNamesTheStateAndEveryCheckGitHubReported(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedMergeStateRound(t, pool, record.MergeStateDraft)
	draft := record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", HeadSHA: headOne, Failing: []string{}, Cancelled: []string{},
		Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateDraft,
		CheckedHead: headOne, CheckRuns: []record.AttemptRun{{Name: "unit tests", ID: 1, Head: headOne, Conclusion: record.RunSucceeded}}}
	seedPR(t, pool, draft)
	engine := testEngine(config.DesignGateRootIssues, nil)
	github := newGitHubFake(t, pool, engine, record.MergeStateClean)
	apply := applyFacts(t, pool, engine)

	github.retainApproval("approve", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 11, State: "approved", CommitID: headOne,
		HeadSHA: headOne, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headOne)})
	mustTake(t, "the first draft read", apply("first-draft-read", intake.PullRequestMergeability{
		Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateDraft, HeadChecks: record.HeadChecksConcluded}))

	want := stuckMergeStateReason(draft, classify.MergeWaitsTold)
	told := reviewStuckNotices(t, pool)
	if len(told) != 1 || told[0].Reason != want {
		t.Fatalf("review-stuck notices %+v, want one reading %q", told, want)
	}
	for _, phrase := range []string{
		"the reviewer's approval stands on head " + headOne + " of pull request sjawhar/legion#42",
		"GitHub reports that head draft", `"unit tests" succeeded`,
	} {
		if !strings.Contains(told[0].Reason, phrase) {
			t.Fatalf("the notice reads %q, want it to name %q", told[0].Reason, phrase)
		}
	}
	if strings.Contains(told[0].Reason, "The issue waits in reviewing") {
		t.Fatalf("the notice still gives wait instructions: %q", told[0].Reason)
	}
	assertRoleMessages(t, pool, "LEGION-208", []record.RoleMessage{
		{Role: treeRoleToken(t, "LEGION-208", claim.RoleReviewer), Body: "The round you approved is stuck: " + want + "."},
	})

	apply("second-read", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateDraft})
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the second draft read the issue is in %s, want reviewing", got)
	}
	if again := reviewStuckNotices(t, pool); len(again) != 1 {
		t.Fatalf("the architect was told %d times (%+v), want once for the head and state", len(again), again)
	}
	assertRoleMessages(t, pool, "LEGION-208", []record.RoleMessage{
		{Role: treeRoleToken(t, "LEGION-208", claim.RoleReviewer), Body: "The round you approved is stuck: " + want + "."},
	})

	github.read()
	if got := issuePhase(t, pool); got != phase.Accepting {
		t.Fatalf("after GitHub reported the head clean the issue is in %s, want accepting", got)
	}
	if again := reviewStuckNotices(t, pool); len(again) != 1 {
		t.Fatalf("the architect was told %d times (%+v), want only the notice of the draft head", len(again), again)
	}
}

func TestAnApprovalWhoseHeadHasACheckRunningTellsNobodyUntilItConcludes(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedMergeStateRound(t, pool, record.MergeStateDraft)
	running := record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", HeadSHA: headOne, Failing: []string{}, Cancelled: []string{},
		Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateDraft}
	seedPR(t, pool, running)
	engine := testEngine(config.DesignGateRootIssues, nil)
	github := newGitHubFake(t, pool, engine, record.MergeStateDraft)
	apply := applyFacts(t, pool, engine)

	github.retainApproval("approve", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 11, State: "approved", CommitID: headOne,
		HeadSHA: headOne, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headOne)})
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the approval the issue is in %s, want reviewing: GitHub would not merge a head it is still checking", got)
	}
	if told := reviewStuckNotices(t, pool); len(told) != 0 {
		t.Fatalf("the architect was told the round was stuck %+v, want nothing: a check is still running on the head", told)
	}
	assertRoleMessages(t, pool, "LEGION-208", nil)

	apply("blocked-while-running", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateBlocked})
	if told := reviewStuckNotices(t, pool); len(told) != 0 || issuePhase(t, pool) != phase.Reviewing {
		t.Fatalf("the architect was told the round was stuck %+v in %s, want nothing in reviewing: the head's checks have not concluded",
			told, issuePhase(t, pool))
	}

	apply("checks", intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: headOne, Generation: 1, Snapshot: "settled",
		CheckRuns: []record.AttemptRun{{Name: "unit tests", ID: 1}}, Failing: []string{}, Cancelled: []string{}})
	if told := reviewStuckNotices(t, pool); len(told) != 0 {
		t.Fatalf("the settlement told the architect %+v, want nothing: a CI result decides no round", told)
	}
	apply("draft", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateDraft})
	told := reviewStuckNotices(t, pool)
	if len(told) != 1 || !strings.Contains(told[0].Reason, "GitHub reports that head draft") ||
		!strings.Contains(told[0].Reason, `"unit tests" succeeded`) {
		t.Fatalf("review-stuck notices %+v, want one naming draft and the check that concluded", told)
	}
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the draft read the issue is in %s, want reviewing", got)
	}
	if stuck := stuckRoleMessages(t, pool); len(stuck) != 1 {
		t.Fatalf("the reviewer was told %d times %+v, want once", len(stuck), stuck)
	}

	apply("unknown", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateUnknown})
	apply("draft-again", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateDraft})
	if again := reviewStuckNotices(t, pool); len(again) != 1 {
		t.Fatalf("the architect was told %d times (%+v), want once for the head and state", len(again), again)
	}
	if stuck := stuckRoleMessages(t, pool); len(stuck) != 1 {
		t.Fatalf("the reviewer was told %d times %+v, want once for the head and state", len(stuck), stuck)
	}
}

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

func TestASynchronizeBeforeItsPushLeavesNoVerdictToMoveAnApprovalOn(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedMergeStateRound(t, pool, record.MergeStateClean)
	engine := testEngine(config.DesignGateRootIssues, nil)
	github := newGitHubFake(t, pool, engine, record.MergeStateClean)
	apply := applyFacts(t, pool, engine)

	apply("sync", intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208",
		HeadSHA: headTwo, Before: headOne, Sender: testReviewApp})
	if got := recordedPR(t, pool, "LEGION-208"); got.HeadSHA != headTwo || got.MergeState != record.MergeStateUnread {
		t.Fatalf("after the head arrived before its push the record stands at %s with merge state %q, want head-2 with nothing read",
			got.HeadSHA, got.MergeState)
	}

	github.retainApproval("approve", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 11, State: "approved", CommitID: headTwo,
		HeadSHA: headTwo, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headTwo)})
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the approval of the new head the issue is in %s, want reviewing: GitHub's clean was about the head the branch has left", got)
	}
	if told := reviewStuckNotices(t, pool); len(told) != 0 {
		t.Fatalf("the architect was told the round was stuck %+v, want nothing: GitHub has answered nothing for this head", told)
	}

	mustTake(t, "the late read of the replaced head", apply("old-read", intake.PullRequestMergeability{
		Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean}))
	if got := recordedPR(t, pool, "LEGION-208"); got.HeadSHA != headTwo || got.MergeState != record.MergeStateUnread {
		t.Fatalf("the late read of the old head changed the current pull to %s with merge state %q", got.HeadSHA, got.MergeState)
	}
	github.read()
	if got := issuePhase(t, pool); got != phase.Accepting {
		t.Fatalf("after GitHub answered for the head the branch stands at the issue is in %s, want accepting", got)
	}
}

func TestEveryFactThatCanChangeGitHubsAnswerAsksForAMergeStateRead(t *testing.T) {
	t.Parallel()
	push := intake.Push{Repo: "sjawhar/legion", Branch: "legion/LEGION-208", Before: headOne, After: headTwo, Pusher: testReviewApp}
	for _, tc := range []struct {
		name     string
		fact     intake.Fact
		approved string
		want     bool
	}{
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

func seedMergeStateRound(t *testing.T, pool *pgxpool.Pool, state record.MergeState) {
	t.Helper()
	seedAt(t, pool, reviewRoot(), phase.Reviewing)
	pr := record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", HeadSHA: headOne, Failing: []string{},
		CheckedHead: headOne, CheckRuns: []record.AttemptRun{{Name: "unit tests", ID: 1, Head: headOne, Conclusion: record.RunSucceeded}},
		Mergeability: record.MergeabilityMergeable, MergeState: state}
	if state == record.MergeStateUnread {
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
			moved, kept := got, before
			moved.StateReadAt, kept.StateReadAt, moved.EvidenceReadAt, kept.EvidenceReadAt = time.Time{}, time.Time{}, time.Time{}, time.Time{}
			if !reflect.DeepEqual(moved, kept) {
				t.Fatalf("the read left the pull request %+v, want %+v: the read time is the only thing a confirming read moves", moved, kept)
			}
		})
	}
}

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
				engine := testEngine(config.DesignGateRootIssues, nil)
				apply := applyFacts(t, pool, engine)
				approve := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 19, State: "approved", CommitID: headOne, Author: testReviewApp,
					Body: "ship it", Submitted: reviewerSubmitted(headOne), SubmittedAt: time.Date(2026, 9, 22, 23, 59, 0, 0, time.UTC)}
				complete := intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1}
				handoff := func() {
					t.Helper()
					mustTake(t, "the original reviewer handoff", apply("reviewer-handoff", complete))
				}
				if completeFirst {
					handoff()
				}
				observeAndContinueReview(t, pool, engine, "review-approval", approve)
				if !completeFirst {
					handoff()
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
					want = 1
				}
				if len(told) != want {
					t.Fatalf("the architect was told the round was stuck %d times (%+v), want %d", len(told), told, want)
				}
			})
		}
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

func seedReviewOf(t *testing.T, pool *pgxpool.Pool, head, verdict string) {
	t.Helper()
	seedReviewReporting(t, pool, head, verdict, "ci")
}

func seedReviewReporting(t *testing.T, pool *pgxpool.Pool, head, verdict string, checks ...string) {
	t.Helper()
	seedAt(t, pool, reviewRoot(), phase.Reviewing)
	seedReviewHead(t, pool, head, verdict, checks...)
}

func reviewRoot() record.Issue {
	return record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
		Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "U"}
}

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

var stepHeads = map[string]string{"head": headOne, "head-2": headTwo, "head-3": headThree}

// If this test fails because it is brittle, delete it.
func TestAnApprovalStandsOnlyForTheHeadItNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		steps     []string
		want      phase.Phase
		unsettled bool
		quiet     bool
		told      string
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
			before := map[string]string{headTwo: headOne, headThree: headTwo}
			for i, step := range tc.steps {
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
					author, canWrite := testReviewApp, false
					switch by {
					case "outsider":
						author = "a-stranger"
					case "writer":
						author, canWrite = "a-writer", true
					}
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
					fact = intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: head,
						CheckRuns: []record.AttemptRun{{Name: "ci", ID: 4}}, Generation: 3, Snapshot: "cancelled-" + head, Failing: []string{}, Cancelled: []string{"ci"}}
				case "rerun green":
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
				if review, ok := fact.(intake.PullRequestReview); ok {
					roundStep(t, pool, engine, event, review)
					continue
				}
				result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "test", event, fact, completion(pool, engine, event), engine)
				if err != nil || result.Refusal != nil {
					t.Fatalf("%s = %+v, %v", step, result.Refusal, err)
				}
			}
			t.Logf("end: phase %s, reviewer decision %+v, notices %+v", issuePhase(t, pool), reviewerDecision(t, pool), reviewStuckNotices(t, pool))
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

// observeUnchanged delivers a GitHub review and checks that the observation changes no decision and no phase
// (INFRA-3570: a GitHub review records its receipt only).
func observeUnchanged(t *testing.T, pool *pgxpool.Pool, engine *Engine, id string, review intake.PullRequestReview) {
	t.Helper()
	decisions := func() map[int]*record.ReviewDecision {
		got := map[int]*record.ReviewDecision{}
		for number, pr := range pullRequestsOf(t, pool, "LEGION-208") {
			got[number] = pr.ReviewDecision
		}
		return got
	}
	row, at, pulls := reviewerRow(t, pool), issuePhase(t, pool), decisions()
	mustTake(t, "the GitHub review "+id, applyFacts(t, pool, engine)(id, review))
	if after := reviewerRow(t, pool); !reflect.DeepEqual(after, row) {
		t.Fatalf("GitHub %s review %q changed the reviewer's row: before %+v, after %+v", review.State, id, row, after)
	}
	if got := issuePhase(t, pool); got != at {
		t.Fatalf("GitHub %s review %q moved the issue from %s to %s", review.State, id, at, got)
	}
	if after := decisions(); !reflect.DeepEqual(after, pulls) {
		t.Fatalf("GitHub %s review %q changed a pull request's decision: before %+v, after %+v", review.State, id, pulls, after)
	}
}

// retainRound seeds the decision Dispatch keeps for review on the reviewer's row and lets the engine judge the round
// on it with pullRound, as githubFake.read does. When the round ends, the review is recorded on the row as
// continueWithRetainedReview records it. A review by an account other than the review App is a person's.
func retainRound(t *testing.T, pool *pgxpool.Pool, engine *Engine, review intake.PullRequestReview) {
	t.Helper()
	row := reviewerRow(t, pool)
	row.Decision = &record.ReviewDecision{State: review.State, Head: review.CommitID, Body: review.Body, ReviewID: review.ID,
		Person: review.Author != testReviewApp}
	seedPhase(t, pool, row)
	run := reviewerEntry(t, pool)
	onStored(t, pool, engine, "LEGION-208", func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		if issue.Phase != phase.Reviewing {
			return nil
		}
		s, err := engine.mergingScope(ctx, tx, issue)
		if err != nil {
			return err
		}
		row, err := engine.phaseRowOn(ctx, tx, issue, s.walk, claim.RoleReviewer)
		if err != nil {
			return err
		}
		pull, err := engine.scopePullRequestRow(ctx, tx, s)
		if err != nil {
			return err
		}
		trigger, reason := TriggerReviewApproved, ""
		switch engine.pullRound(s.roundAt(), row, pull, true).outcome {
		case roundApproved:
		case roundRejected:
			trigger, reason = TriggerReviewRejected, row.Decision.Body
		default:
			return nil
		}
		if err := recordReview(ctx, tx, engine.store, issue, &row, run, row.Decision.Head); err != nil {
			return err
		}
		if err := engine.store.PutPhase(ctx, tx, row); err != nil {
			return err
		}
		return engine.transition(ctx, tx, s, trigger, record.TaskPlace{}, row, pull, reason)
	})
}

// roundStep observes a GitHub review of the round, which decides nothing. While the round is open, an approval or a
// request for changes that the engine would let decide the round (RefusesRound for the reviewer's claim, at the
// recorded head) is then retained, as Dispatch keeps the reviewer's decision, and the engine judges the round on it.
func roundStep(t *testing.T, pool *pgxpool.Pool, engine *Engine, id string, review intake.PullRequestReview) {
	t.Helper()
	open := issuePhase(t, pool) == phase.Reviewing
	observeUnchanged(t, pool, engine, id, review)
	if !open || review.State != "approved" && review.State != "changes_requested" {
		return
	}
	if refusal := engine.RefusesRound(review, recordedPR(t, pool, "LEGION-208"), reviewClaim); refusal.Reason != "" {
		t.Logf("review %q decides nothing: %s", id, refusal.Reason)
		return
	}
	retainRound(t, pool, engine, review)
}

// roundFacts applies facts as applyFacts does, except that a GitHub review goes through roundStep.
func roundFacts(t *testing.T, pool *pgxpool.Pool, engine *Engine) func(string, intake.Fact) intake.Result {
	apply := applyFacts(t, pool, engine)
	return func(id string, fact intake.Fact) intake.Result {
		t.Helper()
		if review, ok := fact.(intake.PullRequestReview); ok {
			roundStep(t, pool, engine, id, review)
			return intake.Result{}
		}
		return apply(id, fact)
	}
}

func TestACommentLeavesTheRoundsRequestForChanges(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := t.Context()
	seedReview(t, pool, "")
	engine := testEngine(config.DesignGateRootIssues, nil)
	row := reviewerRow(t, pool)
	rejection := record.ReviewDecision{State: "changes_requested", Head: headOne, Body: "rename the widget", ReviewID: 10}
	row.Decision = &rejection
	seedPhase(t, pool, row)

	comment := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 11, State: "commented",
		CommitID: headOne, Body: "one more thought", SubmittedAt: reviewTestedAt}
	mustTake(t, "the GitHub comment", applyFacts(t, pool, engine)("review-comment", comment))
	if observed := storedPullRequest(t, pool, comment.Repo, comment.Number); observed == nil || observed.ReviewSeen.ID != comment.ID {
		t.Fatalf("the comment was not observed: %+v", observed)
	}
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("the GitHub comment moved the issue to %s without a task decision", got)
	}
	mustTake(t, "the reviewer's original handoff", complete(t, pool, engine, "reviewer-handoff", intake.HandoffComplete{
		Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim,
		Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1,
	}))
	row = reviewerRow(t, pool)
	if row.HandoffRecord != "review-1" || row.HandoffVersion != 1 || row.Decision == nil || row.Decision.Body != rejection.Body ||
		row.Decision.State != rejection.State || row.Decision.Head != rejection.Head || row.Decision.ReviewID != rejection.ReviewID {
		t.Fatalf("the completed review lost its handoff or request for changes: %+v", row)
	}
	move(t, pool, engine, "LEGION-208", TriggerReviewRejected, record.TaskPlace{}, row)
	if got := issuePhase(t, pool); got != phase.Implementing {
		t.Fatalf("the retained rejection left the issue in %s, want implementing", got)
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
	pool := migratedPool(t)
	seedReview(t, pool, "green")
	engine := testEngine(config.DesignGateRootIssues, nil)
	apply := applyFacts(t, pool, engine)
	completeReview := func(id, report string, version int) {
		t.Helper()
		mustTake(t, "the report for "+report, complete(t, pool, engine, id, intake.HandoffComplete{
			Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim,
			Summary: "reviewed", HandoffRecord: report, HandoffVersion: version,
		}))
	}
	requestChanges := reviewAt(t, pool, 10, "changes_requested", headOne, reviewTestedAt)
	mustTake(t, "the first GitHub observation", apply("review-first", requestChanges))
	completeReview("handoff-first", "review-1", 1)
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("the first unaccepted review moved the task to %s", got)
	}
	continueWithRetainedReview(t, pool, engine, record.ReviewDecision{
		State: "changes_requested", Head: headOne, Body: "the review", ReviewID: 10,
	})
	if got := issuePhase(t, pool); got != phase.Implementing {
		t.Fatalf("the retained first rejection left the task in %s, want implementing", got)
	}
	backToReviewing(t, pool, engine, 2)
	before := reviewerRow(t, pool)
	reviewed := storedPullRequest(t, pool, "sjawhar/legion", 42)
	mustTake(t, "the earlier GitHub review redelivered under a new envelope", apply("review-first-again", requestChanges))
	if row := reviewerRow(t, pool); !reflect.DeepEqual(row, before) {
		t.Fatalf("redelivering the old review changed the new entry: before %+v, after %+v", before, row)
	}
	if pr := storedPullRequest(t, pool, "sjawhar/legion", 42); reviewed == nil || reviewed.ReviewSeen.ID != 10 || !reflect.DeepEqual(pr, reviewed) {
		t.Fatalf("redelivering review 10 changed its recorded observation: before %+v, after %+v", reviewed, pr)
	}
	completeReview("handoff-second", "review-2", 2)
	approval := reviewAt(t, pool, 11, "approved", headOne, reviewTestedAt.Add(time.Minute))
	mustTake(t, "the second GitHub observation", apply("review-second", approval))
	if pr := storedPullRequest(t, pool, approval.Repo, approval.Number); pr == nil || pr.ReviewSeen.ID != approval.ID {
		t.Fatalf("the current GitHub approval %d was not recorded: %+v", approval.ID, pr)
	}
	if row := reviewerRow(t, pool); row.HandoffRecord != "review-2" || row.HandoffVersion != 2 || row.Decision != nil {
		t.Fatalf("the current observation rewrote the second handoff: %+v", row)
	}
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("the earlier receipt and current observation moved the task to %s without a current decision", got)
	}
	continueWithRetainedReview(t, pool, engine, record.ReviewDecision{
		State: "approved", Head: headOne, Body: "the review", ReviewID: 11,
	})
	if got := issuePhase(t, pool); got != phase.Accepting {
		t.Fatalf("the retained current approval left the task in %s, want accepting", got)
	}
}

func TestAReviewOfTheCurrentEntryStillDecidesAfterTheReviewerStops(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, state string
		want        phase.Phase
		retryFirst  bool
	}{
		{name: "approval before any operator retry", state: "approved", want: phase.Accepting},
		{name: "approval after one operator retry", state: "approved", want: phase.Accepting, retryFirst: true},
		{name: "request for changes", state: "changes_requested", want: phase.Implementing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const key = "LEGION-208"
			pool := migratedPool(t)
			seedReview(t, pool, "green")
			anEarlierReviewRead(t, pool)
			engine := testEngine(config.DesignGateRootIssues, nil)
			apply := roundFacts(t, pool, engine)
			run := reviewerEntry(t, pool)
			if run.Entry.Entry == 0 || run.Claim != reviewClaim {
				t.Fatalf("the reviewer has no current entry on its own claim: %+v", run)
			}
			for attempt := int64(1); attempt <= 3; attempt++ {
				mustTake(t, "a reviewer failure", apply(fmt.Sprintf("reviewer-failed-%d", attempt),
					intake.ClaimFailed{Issue: key, Role: claim.RoleReviewer, Reason: budgetRanOut, StartRow: attempt}))
				want := 1
				if attempt == 3 {
					want = 0
				}
				if starts := roleStartsOf(t, pool, key, claim.RoleReviewer); len(starts) != want {
					t.Fatalf("after failure %d the reviewer has starts %+v; want %d", attempt, starts, want)
				}
				deliveredToCore(t, pool, engine, key)
				outboxRan(t, pool)
			}
			if got := noticesOfKind(t, pool, key, "worker-restarts-stopped"); len(got) != 1 {
				t.Fatalf("at the loss cap the architect got %+v, want one stop notice", got)
			}
			if got := reviewerEntry(t, pool); got.Ref != run.Ref || got.Entry != run.Entry || issuePhase(t, pool) != phase.Reviewing {
				t.Fatalf("the cap left review run %+v, want the unchanged current run %+v in reviewing", got, run)
			}

			review := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 11, State: tc.state, CommitID: headOne,
				Author: testReviewApp, Body: "the review", Submitted: roundSubmitted(t, pool, reviewClaim, headOne), SubmittedAt: reviewTestedAt}
			retry := intake.RestartPhase{Issue: key, Role: claim.RoleReviewer, Claim: reviewClaim}
			if tc.retryFirst {
				mustTake(t, "the current reviewer's retry", apply("retry", retry))
				if got := onlyReviewerStart(t, pool); got.Entry != run.Entry.Entry || !got.ResendEntry {
					t.Fatalf("the retry queued %+v, want a resend of the same review entry %d", got, run.Entry.Entry)
				}
				deliveredToCore(t, pool, engine, key)
				outboxRan(t, pool)
				mustTake(t, "a loss after the operator's retry", apply("reviewer-failed-after-retry",
					intake.ClaimFailed{Issue: key, Role: claim.RoleReviewer, Reason: budgetRanOut, StartRow: 4}))
				if starts := roleStartsOf(t, pool, key, claim.RoleReviewer); len(starts) != 0 {
					t.Fatalf("loss after operator retry queued starts %+v; the cap must still apply", starts)
				}
			}
			mustTake(t, "the current entry's review", apply("review", review))
			if result := apply("retry-ended-review", retry); result.Refusal == nil || result.Refusal.Code != "PHASE_NOT_RESTARTED" {
				t.Fatalf("retry of the ended review = %+v, want PHASE_NOT_RESTARTED", result)
			}
			if starts := roleStartsOf(t, pool, key, claim.RoleReviewer); len(starts) != 0 {
				t.Fatalf("the ended review queued reviewer starts %+v, want none", starts)
			}
			if got := issuePhase(t, pool); got != tc.want {
				t.Fatalf("the issue is in %s, want %s", got, tc.want)
			}
			decidedAtHeadOne(t, pool, engine, tc.state)
		})
	}
}

func TestAReopenedPullRequestKeepsItsNewestReview(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	const issue, repo, number = "LEGION-208", "sjawhar/legion", 42
	ctx := t.Context()
	seedReview(t, pool, "green")
	engine := testEngine(config.DesignGateRootIssues, nil)
	observe := func(id string, fact intake.Fact) {
		t.Helper()
		result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "github", id, fact, engine)
		if err != nil || result.Refusal != nil {
			t.Fatalf("%s (%T) = %+v, %v", id, fact, result.Refusal, err)
		}
		if got := issuePhase(t, pool); got != phase.Reviewing {
			t.Fatalf("after %s the issue is in %s, want reviewing without a Dispatch decision", id, got)
		}
		if row := reviewerRow(t, pool); row.Decision != nil || row.ReviewedHead != "" {
			t.Fatalf("after %s the reviewer has decision %+v and reviewed head %q, want neither", id, row.Decision, row.ReviewedHead)
		}
	}
	review := func(id int64, state, body string) intake.PullRequestReview {
		return intake.PullRequestReview{Repo: repo, Number: number, ID: id, State: state, CommitID: headOne,
			Author: testReviewApp, Body: body, Submitted: reviewerSubmitted(headOne), SubmittedAt: reviewTestedAt}
	}
	observe("newer-approval", review(12, "approved", "approved"))
	closedAt := reviewTestedAt.Add(time.Minute)
	observe("closed", intake.PullRequestClosed{Repo: repo, Number: number, HeadSHA: headOne, ClosedAt: closedAt, UpdatedAt: closedAt})
	if pr := storedPullRequest(t, pool, repo, number); pr == nil || pr.State != record.PullRequestClosed {
		t.Fatalf("after close the pull request is %+v, want closed", pr)
	}
	reopenedAt := closedAt.Add(time.Minute)
	observe("reopened", intake.PullRequestOpened{Repo: repo, Number: number, Branch: "legion/LEGION-208", HeadSHA: headOne,
		Reopened: true, UpdatedAt: reopenedAt})
	observe("checks-on-reopened-head", intake.PullRequestChecks{Repo: repo, Number: number, HeadSHA: headOne,
		CheckRuns: []record.AttemptRun{{Name: "ci", ID: 3}}, Generation: 3, Snapshot: "green-again", Failing: []string{}})
	observe("older-request-for-changes", review(11, "changes_requested", "redelivered"))
	pr := storedPullRequest(t, pool, repo, number)
	if pr == nil || pr.State != record.PullRequestOpen || !pr.HeadUpdatedAt.Equal(reopenedAt) || pr.HeadSHA != headOne {
		t.Fatalf("after reopen the pull request is %+v, want open at %s with head %s", pr, reopenedAt, headOne)
	}
	if seen := pr.ReviewSeen; seen.ID != 12 || !seen.SubmittedAt.Equal(reviewTestedAt) {
		t.Fatalf("after the older request for changes the pull request saw %+v, want review 12 at %s", seen, reviewTestedAt)
	}
	if seen, err := intake.Applied(ctx, testpg.ForProject(pool), "github", []string{"older-request-for-changes"}); err != nil || !seen["older-request-for-changes"] {
		t.Fatalf("older request for changes receipt = %v, %v, want the delivery recorded", seen, err)
	}

	mustTake(t, "the reviewer's completion", complete(t, pool, engine, "reviewer-handoff", intake.HandoffComplete{
		Generation: 1, Issue: issue, Role: claim.RoleReviewer, Claim: reviewClaim,
		Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1,
	}))
	if row := reviewerRow(t, pool); row.HandoffRecord != "review-1" || row.Decision != nil || row.ReviewedHead != "" {
		t.Fatalf("after completion the reviewer has handoff %q, decision %+v, and reviewed head %q, want only the handoff",
			row.HandoffRecord, row.Decision, row.ReviewedHead)
	}
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after completion the issue is in %s, want reviewing without a Dispatch decision", got)
	}
}

func TestADismissalDeliveredBeforeItsReviewStillDismissesIt(t *testing.T) {
	t.Parallel()
	apply, _, approval, pool := dismissalFixture(t, false, false)
	dismissal := approval
	dismissal.State = "dismissed"
	apply(dismissal)
	apply(approval)
	requireObservedDismissal(t, pool, dismissal)
	requireObservedApproval(t, pool, approval)
	if got := reviewerDecision(t, pool); got != nil {
		t.Fatalf("the late GitHub approval supplied a review decision: %+v", got)
	}
	seedRecoveredApproval(t, pool, approval)
	recoverReviewAfterDismissal(t, pool)
	if got := reviewerDecision(t, pool); got != nil {
		t.Fatalf("the recovered round restored dismissed approval %d: %+v", approval.ID, got)
	}
}

func TestADismissalDeliveredAfterItsReviewDismissesIt(t *testing.T) {
	t.Parallel()
	apply, _, approval, pool := dismissalFixture(t, false, false)
	apply(approval)
	requireObservedApproval(t, pool, approval)
	if got := reviewerDecision(t, pool); got != nil {
		t.Fatalf("the GitHub approval supplied a review decision: %+v", got)
	}
	decision := seedRecoveredApproval(t, pool, approval)
	recoverReviewAfterDismissal(t, pool)
	if got := reviewerDecision(t, pool); !reflect.DeepEqual(got, &decision) {
		t.Fatalf("the recovered round lost its approval before dismissal: %+v, want %+v", got, decision)
	}
	dismissal := approval
	dismissal.State = "dismissed"
	apply(dismissal)
	requireObservedDismissal(t, pool, dismissal)
	if got := reviewerDecision(t, pool); !reflect.DeepEqual(got, &decision) {
		t.Fatalf("the dismissal observation rewrote the saved decision before recovery: %+v", got)
	}
	recoverReviewAfterDismissal(t, pool)
	if got := reviewerDecision(t, pool); got != nil {
		t.Fatalf("the recovered round kept dismissed approval %d: %+v", approval.ID, got)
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
			apply, _, approval, pool := dismissalFixture(t, false, false)
			dismissal := approval
			dismissal.State = "dismissed"
			apply(approval)
			requireObservedApproval(t, pool, approval)
			seedRecoveredApproval(t, pool, approval)
			apply(dismissal)
			requireObservedDismissal(t, pool, dismissal)
			recoverReviewAfterDismissal(t, pool)
			if got := reviewerDecision(t, pool); got != nil {
				t.Fatalf("recovered review decision before re-approval = %+v; want none", got)
			}
			again := approval
			again.ID += tc.id
			again.SubmittedAt = again.SubmittedAt.Add(tc.delay)
			apply(again)
			requireObservedApproval(t, pool, again)
			if got := reviewerDecision(t, pool); got != nil {
				t.Fatalf("the new GitHub approval supplied a review decision: %+v", got)
			}
			decision := seedRecoveredApproval(t, pool, again)
			apply(dismissal)
			requireObservedDismissal(t, pool, dismissal)
			requireObservedApproval(t, pool, again)
			recoverReviewAfterDismissal(t, pool)
			if got := reviewerDecision(t, pool); !reflect.DeepEqual(got, &decision) {
				t.Fatalf("review decision after re-approval and a redelivered dismissal = %+v; want %+v", got, decision)
			}
		})
	}
}

// INFRA-3570: a GitHub dismissal records its receipt only. A replayed dismissal of a newer review is recorded once and
// leaves the approval Dispatch holds; recovery then drops only a decision whose own review was dismissed.
func TestADismissalReplayCannotReassignAnOldApproval(t *testing.T) {
	t.Parallel()
	apply, _, dismissed, pool := dismissalFixture(t, true, false)
	approval := dismissed
	dismissed.State = "dismissed"
	seeded := reviewerDecision(t, pool)
	if seeded == nil || seeded.State != "approved" || seeded.ReviewID != 0 {
		t.Fatalf("seeded review decision = %+v; want the approval that names no review", seeded)
	}
	for i := 1; i <= 2; i++ {
		apply(dismissed)
		requireObservedDismissal(t, pool, dismissed)
		if got := reviewerDecision(t, pool); !reflect.DeepEqual(got, seeded) {
			t.Fatalf("delivery %d of a newer review's dismissal rewrote the held decision: %+v, want %+v", i, got, seeded)
		}
	}
	recoverReviewAfterDismissal(t, pool)
	if got := reviewerDecision(t, pool); !reflect.DeepEqual(got, seeded) {
		t.Fatalf("recovery after the replayed dismissal changed the held approval: %+v, want %+v", got, seeded)
	}
	seedRecoveredApproval(t, pool, approval)
	recoverReviewAfterDismissal(t, pool)
	if got := reviewerDecision(t, pool); got != nil {
		t.Fatalf("recovery kept the approval of dismissed review %d: %+v", approval.ID, got)
	}
}

// requireDecidesNothing delivers each GitHub review and checks that it changes no decision: neither the reviewer's
// row nor any pull request of the issue, and the issue stays in reviewing (INFRA-3570: a GitHub review records its
// receipt only).
func requireDecidesNothing(t *testing.T, pool *pgxpool.Pool, apply func(intake.PullRequestReview), reviews ...intake.PullRequestReview) {
	t.Helper()
	decisions := func() map[int]*record.ReviewDecision {
		got := map[int]*record.ReviewDecision{0: reviewerDecision(t, pool)}
		for number, pr := range pullRequestsOf(t, pool, "LEGION-208") {
			got[number] = pr.ReviewDecision
		}
		return got
	}
	for _, review := range reviews {
		before := decisions()
		apply(review)
		if after := decisions(); !reflect.DeepEqual(after, before) {
			t.Fatalf("GitHub %s review %d on #%d changed a decision (0 is the reviewer's row): before %+v, after %+v",
				review.State, review.ID, review.Number, before, after)
		}
		if got := issuePhase(t, pool); got != phase.Reviewing {
			t.Fatalf("GitHub %s review %d moved the issue to %s", review.State, review.ID, got)
		}
	}
}

// requireReceipts checks the receipt each pull request recorded: the newest submission by submission order and the
// dismissals.
func requireReceipts(t *testing.T, pool *pgxpool.Pool, number int, seen int64, dismissed ...int64) {
	t.Helper()
	pr := storedPullRequest(t, pool, "acme/widgets", number)
	if pr == nil || pr.ReviewSeen.ID != seen || !slices.Equal(pr.DismissedReviewIDs, dismissed) {
		t.Fatalf("#%d recorded %+v; want the receipt of review %d and dismissals %v", number, pr, seen, dismissed)
	}
}

// retainApprovalOn seeds the approval Dispatch retained where its pull request keeps it: the reviewer's row for #42,
// the linked pull request's own decision for another number.
func retainApprovalOn(t *testing.T, pool *pgxpool.Pool, approval intake.PullRequestReview) record.ReviewDecision {
	t.Helper()
	if approval.Number == 42 {
		return seedRecoveredApproval(t, pool, approval)
	}
	decision := record.ReviewDecision{State: "approved", Head: approval.CommitID, ReviewID: approval.ID, Person: true}
	pr := storedPullRequest(t, pool, approval.Repo, approval.Number)
	if pr == nil {
		t.Fatalf("no pull request #%d to keep approval %d", approval.Number, approval.ID)
	}
	pr.ReviewDecision = &decision
	seedPR(t, pool, *pr)
	return decision
}

func decisionOn(t *testing.T, pool *pgxpool.Pool, number int) *record.ReviewDecision {
	t.Helper()
	if number == 42 {
		return reviewerDecision(t, pool)
	}
	pr := storedPullRequest(t, pool, "acme/widgets", number)
	if pr == nil {
		t.Fatalf("no pull request #%d", number)
	}
	return pr.ReviewDecision
}

// The GitHub stream decides nothing; its receipt keeps submission order whatever the delivery order and whatever a
// dismissal says. Recovery keeps the retained approval the old table named and drops one whose review was dismissed.
func TestADismissedReviewKeepsSubmissionOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		order     string
		want      int64
		seen      int64
		dismissed int64
	}{
		{"D1 R3 R1", 300, 300, 100}, {"R3 D1 R1", 300, 300, 100},
		{"D1 R0 R1", 0, 100, 100}, {"R0 R1 D1", 0, 100, 100},
		{"N DN W", 100, 200, 200}, {"W N DN", 100, 200, 200}, {"DN N W", 100, 200, 200},
		{"R1 D2 R2", 0, 200, 200}, {"D2 R1 R2", 0, 200, 200}, {"R1 R2 D2", 0, 200, 200}, {"R2 R1 D2", 0, 200, 200},
		{"DC C", 0, 100, 100},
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
				requireDecidesNothing(t, pool, apply, facts[step])
			}
			requireReceipts(t, pool, 42, tc.seen, tc.dismissed)
			id, kept := tc.want, true
			if tc.want == 0 {
				id, kept = tc.dismissed, false
			}
			seedRecoveredApproval(t, pool, intake.PullRequestReview{ID: id, CommitID: headOne})
			recoverAndRequire(t, pool, id, kept, 42)
		})
	}
}

func TestADismissedReviewAppReviewDoesNotDecideInCommentMode(t *testing.T) {
	t.Parallel()
	apply, _, approval, pool := dismissalFixture(t, false, true)
	app := approval
	app.Author, app.ID, app.State = testReviewApp, approval.ID+1, "dismissed"
	approved := app
	approved.State = "approved"
	requireDecidesNothing(t, pool, apply, app, approved)
	if pr := storedPullRequest(t, pool, approval.Repo, approval.Number); pr == nil || pr.ReviewSeen.ID != app.ID || len(pr.DismissedReviewIDs) != 0 {
		t.Fatalf("after the App review, pull request = %+v; want the App's receipt and no dismissal", pr)
	}
	requireDecidesNothing(t, pool, apply, approval)
	seedRecoveredApproval(t, pool, approval)
	recoverAndRequire(t, pool, approval.ID, true, 42)
}

func TestADismissalClearsTheApprovalCopiedToALinkedPullRequest(t *testing.T) {
	t.Parallel()
	apply, _, approval, pool := dismissalFixture(t, false, false)
	linked := seedDismissalLink(t, pool, approval.Repo)
	apply(approval)
	requireObservedApproval(t, pool, approval)
	if pr := storedPullRequest(t, pool, linked.Repo, linked.Number); pr == nil || pr.ReviewDecision != nil {
		t.Fatalf("the GitHub observation wrote a linked approval: %+v", pr)
	}
	decision := seedRecoveredApproval(t, pool, approval)
	linked.ReviewDecision = &decision
	seedPR(t, pool, linked)
	recoverReviewAfterDismissal(t, pool)
	if pr := storedPullRequest(t, pool, linked.Repo, linked.Number); pr == nil || !reflect.DeepEqual(pr.ReviewDecision, &decision) {
		t.Fatalf("the recovered linked pull lost its approval before dismissal: %+v", pr)
	}
	dismissal := approval
	dismissal.State = "dismissed"
	apply(dismissal)
	requireObservedDismissal(t, pool, dismissal)
	recoverReviewAfterDismissal(t, pool)
	if pr := storedPullRequest(t, pool, linked.Repo, linked.Number); pr == nil || pr.ReviewDecision != nil {
		t.Fatalf("the recovered linked pull kept dismissed approval %d: %+v", approval.ID, pr)
	}
	if got := reviewerDecision(t, pool); got != nil {
		t.Fatalf("the recovered reviewer's row kept dismissed approval %d: %+v", approval.ID, got)
	}
}

// recoverAndRequire runs the recovery that drops dismissed decisions once, then checks each pull request: the
// retained approval of review id stays where kept, else none is left.
func recoverAndRequire(t *testing.T, pool *pgxpool.Pool, id int64, kept bool, numbers ...int) {
	t.Helper()
	recoverReviewAfterDismissal(t, pool)
	for _, number := range numbers {
		d := decisionOn(t, pool, number)
		if kept && (d == nil || d.State != "approved" || d.ReviewID != id) || !kept && d != nil {
			t.Errorf("after recovery #%d holds %+v; want approval %d kept: %t", number, d, id, kept)
		}
	}
}

// An older review on #42, and its dismissal, decide nothing and cannot replace the newer approval retained for the
// shared head on the reviewer's row and on #43.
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
			requireDecidesNothing(t, pool, apply, newer)
			seedRecoveredApproval(t, pool, newer)
			retainApprovalOn(t, pool, newer)
			dismissal := older
			dismissal.State = "dismissed"
			var dismissed []int64
			switch name {
			case "dismissal before submission":
				requireDecidesNothing(t, pool, apply, dismissal, older)
				dismissed = []int64{older.ID}
			case "dismissal after submission":
				requireDecidesNothing(t, pool, apply, older, dismissal)
				dismissed = []int64{older.ID}
			default:
				requireDecidesNothing(t, pool, apply, older)
			}
			requireReceipts(t, pool, 42, older.ID, dismissed...)
			requireReceipts(t, pool, linked.Number, newer.ID)
			recoverAndRequire(t, pool, newer.ID, true, 42, linked.Number)
		})
	}
}

// The dismissal of the newer shared review on #43 drops the approval retained for it on the reviewer's row and on #43;
// the older review on #42 decides nothing in any order. A later review decides nothing either; its retained approval
// stays through recovery.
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
				requireDecidesNothing(t, pool, apply, facts[delivery])
			}
			requireReceipts(t, pool, 42, older.ID)
			requireReceipts(t, pool, linked.Number, newer.ID, newer.ID)
			seedRecoveredApproval(t, pool, newer)
			retainApprovalOn(t, pool, newer)
			recoverAndRequire(t, pool, newer.ID, false, 42, linked.Number)
			later := older
			later.ID++
			later.SubmittedAt = newer.SubmittedAt.Add(time.Minute)
			requireDecidesNothing(t, pool, apply, later)
			requireReceipts(t, pool, 42, later.ID)
			seedRecoveredApproval(t, pool, later)
			atLinked := later
			atLinked.Number = linked.Number
			retainApprovalOn(t, pool, atLinked)
			recoverAndRequire(t, pool, later.ID, true, 42, linked.Number)
		})
	}
}

// In every delivery order the stream decides nothing and records the same receipts; recovery keeps Y's retained
// approval when X was dismissed and drops it when Y was.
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
					dismissal, kept := x, true
					if gone == "Y" {
						dismissal, kept = y, false
					}
					dismissal.State = "dismissed"
					facts := map[string]intake.PullRequestReview{"X": x, "Y": y, "D": dismissal}
					for _, step := range order {
						requireDecidesNothing(t, pool, apply, facts[step])
					}
					seen := map[int]int64{42: 0, 43: 0}
					seen[place.x] = x.ID
					seen[place.y] = y.ID
					for number, id := range seen {
						var dismissed []int64
						if dismissal.Number == number {
							dismissed = []int64{dismissal.ID}
						}
						requireReceipts(t, pool, number, id, dismissed...)
					}
					seedRecoveredApproval(t, pool, y)
					atLinked := y
					atLinked.Number = linked.Number
					retainApprovalOn(t, pool, atLinked)
					recoverAndRequire(t, pool, y.ID, kept, 42, linked.Number)
				})
			}
		}
	}
}

// A review of the head a pull request left, a push, and a review of another pull request decide nothing in any order;
// X's approval of the new head, retained, stays through recovery unless X itself was dismissed.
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
					requireDecidesNothing(t, pool, apply, facts[step])
				}
				if pr := storedPullRequest(t, pool, base.Repo, target.number); pr == nil || pr.ReviewSeen.ID != x.ID ||
					slices.Contains(pr.DismissedReviewIDs, x.ID) == tc.decides {
					t.Fatalf("#%d recorded %+v; want the receipt of X %d, its dismissal recorded: %t", target.number, pr, x.ID, !tc.decides)
				}
				retainApprovalOn(t, pool, x)
				recoverAndRequire(t, pool, x.ID, tc.decides, target.number)
				if d := decisionOn(t, pool, target.number); tc.decides && (d == nil || d.Head != headTwo) {
					t.Errorf("#%d holds %+v; want X's approval of %s", target.number, d, headTwo)
				}
			})
		}
	}
}

// The approval of #42's new head, retained by Dispatch, stays on the reviewer's row when the push arrives during an
// owner's stop and after the stop ends. The GitHub reviews decide nothing.
func TestAReviewOfTheNewHeadDecidesWhenItsPushArrivesDuringAnOwnersStop(t *testing.T) {
	t.Parallel()
	apply, push, base, pool := dismissalFixture(t, false, false)
	seedDismissalLink(t, pool, base.Repo)
	engine := testEngine(config.DesignGateRootIssues, nil)
	raw := applyFactsRaw(t, pool, engine)
	x, y := base, base
	x.ID, x.CommitID, x.HeadSHA, x.SubmittedAt = 200, headTwo, headTwo, base.SubmittedAt.Add(time.Minute)
	y.Number, y.ID, y.SubmittedAt = 43, 300, base.SubmittedAt.Add(2*time.Minute)
	requireDecidesNothing(t, pool, apply, y, x)
	requireObservedApproval(t, pool, x)
	seedRecoveredApproval(t, pool, x)
	mustTake(t, "the owner's stop", raw("stop", ownersStop(t, issueOf(t, pool, engine, "LEGION-208"), defaultTask)))
	if issue := issueOf(t, pool, engine, "LEGION-208"); issue.Phase != phase.Held || issue.Hold == nil ||
		issue.Hold.From != phase.Reviewing || issue.Hold.Reason != record.HoldTaskStopped {
		t.Fatalf("setup: after the owner's stop the issue is in %s with hold %+v; want held from reviewing for the stopped task", issue.Phase, issue.Hold)
	}
	push(42, headTwo)
	byX := func(d *record.ReviewDecision) bool {
		return d != nil && d.State == "approved" && d.ReviewID == x.ID && d.Head == headTwo
	}
	if d := reviewerDecision(t, pool); !byX(d) {
		t.Errorf("reviewer row after the push during the stop has decision %+v; want approval %d at %s, the review of #42's head", d, x.ID, headTwo)
	}
	stopped := issueOf(t, pool, engine, "LEGION-208")
	todo := intake.DispatchIssue{Key: stopped.Key, ResolvedRepo: stopped.Repo, Seq: stopped.LastDispatchSeq + 1, Type: "issue.updated",
		Status: "todo", Title: stopped.Title, Rank: stopped.Rank}
	mustTake(t, "a person's todo on the stopped root", raw("todo", todo))
	if issue := issueOf(t, pool, engine, "LEGION-208"); issue.Phase == phase.Held {
		t.Fatalf("setup: after the person's todo the issue is still held (hold %+v); want the stop ended", issue.Hold)
	}
	if d := reviewerDecision(t, pool); !byX(d) {
		t.Errorf("reviewer row after the todo ended the stop has decision %+v; want approval %d at %s still", d, x.ID, headTwo)
	}
}

// An older review of an outdated commit decides nothing and leaves N's retained approval, in either order.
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
				seedDismissalLink(t, pool, base.Repo)
				o, n := base, base
				o.Number, o.ID, o.CommitID, o.SubmittedAt = place.o, 200, headEarlier, base.SubmittedAt.Add(time.Minute)
				n.Number, n.ID, n.SubmittedAt = place.n, 300, base.SubmittedAt.Add(2*time.Minute)
				facts := map[string]intake.PullRequestReview{"O": o, "N": n}
				atO := n
				atO.Number = place.o
				for _, step := range strings.Fields(order) {
					requireDecidesNothing(t, pool, apply, facts[step])
					if step == "N" {
						retainApprovalOn(t, pool, atO)
					}
				}
				requireReceipts(t, pool, place.o, o.ID)
				requireReceipts(t, pool, place.n, n.ID)
				if d := decisionOn(t, pool, place.o); d == nil || d.State != "approved" || d.ReviewID != n.ID {
					t.Errorf("#%d holds %+v after %s; want N's approval %d", place.o, d, order, n.ID)
				}
			})
		}
	}
}

// An older review of the same head and the pushes decide nothing; Y's retained approval of head one stays through
// recovery unless Y was dismissed.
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
			atRow := y
			atRow.Number = 42
			for _, step := range strings.Fields(tc.order) {
				switch step {
				case "P":
					push(42, headTwo)
				case "Q":
					push(42, headOne)
				default:
					requireDecidesNothing(t, pool, apply, facts[step])
					if step == "Y" {
						retainApprovalOn(t, pool, atRow)
					}
				}
			}
			recoverAndRequire(t, pool, y.ID, tc.want != 0, 42)
			if d := reviewerDecision(t, pool); tc.want != 0 && (d == nil || d.Head != headOne) {
				t.Errorf("reviewer row has decision %+v after %s; want approval %d at %s", d, tc.order, tc.want, headOne)
			}
		})
	}
}

// A review with no id records no receipt and decides nothing, after an applied review too; a retained approval that
// names no review stays through recovery.
func TestAReviewWithNoIDDecidesAfterAnAppliedReview(t *testing.T) {
	t.Parallel()
	apply, _, approval, pool := dismissalFixture(t, false, false)
	untimed := approval
	untimed.ID, untimed.SubmittedAt = 0, time.Time{}
	requireDecidesNothing(t, pool, apply, approval, untimed)
	requireObservedApproval(t, pool, approval)
	seedRecoveredApproval(t, pool, untimed)
	recoverAndRequire(t, pool, 0, true, 42)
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

func requireObservedApproval(t *testing.T, pool *pgxpool.Pool, approval intake.PullRequestReview) {
	t.Helper()
	pr := storedPullRequest(t, pool, approval.Repo, approval.Number)
	if pr == nil || pr.ReviewSeen.ID != approval.ID || !pr.ReviewSeen.SubmittedAt.Equal(approval.SubmittedAt) {
		t.Fatalf("the GitHub approval %d at %s was not observed: %+v", approval.ID, approval.SubmittedAt, pr)
	}
}

func seedRecoveredApproval(t *testing.T, pool *pgxpool.Pool, approval intake.PullRequestReview) record.ReviewDecision {
	t.Helper()
	decision := record.ReviewDecision{State: "approved", Head: approval.CommitID, ReviewID: approval.ID, Person: true}
	engine := testEngine(config.DesignGateRootIssues, nil)
	onStored(t, pool, engine, "LEGION-208", func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		scope, err := engine.mergingScope(ctx, tx, issue)
		if err != nil {
			return err
		}
		row, err := engine.phaseRowOn(ctx, tx, issue, scope.walk, claim.RoleReviewer)
		if err != nil {
			return err
		}
		row.Decision = &decision
		return engine.store.PutPhase(ctx, tx, row)
	})
	return decision
}

func recoverReviewAfterDismissal(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	engine := testEngine(config.DesignGateRootIssues, nil)
	const key = "LEGION-208"
	var task string
	onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		scope, err := engine.mergingScope(ctx, tx, issue)
		if err != nil {
			return err
		}
		task = scope.walk.Task
		if _, err := recordtest.SeedLegacyJoinWait(ctx, tx, issue.Key, issue.Generation, task, reviewTestedAt); err != nil {
			return err
		}
		return engine.store.KeepWaitedStart(ctx, tx, issue.Key, issue.Generation, task,
			record.WaitedStart{StepWaitFrom: phase.Implementing, StartFirst: true})
	})
	before := tasksOf(t, pool, engine, key)[task]
	if before.StepWait != record.StepWaitJoin || before.State != record.TaskRunning {
		t.Fatalf("the saved review did not enter a legacy join wait: %+v", before)
	}
	settleOnce(t, pool, engine, key)
	after := tasksOf(t, pool, engine, key)[task]
	if after.StepWait != record.StepWaitNone || after.State != record.TaskRunning ||
		after.Place != before.Place || after.JoinAttempt != before.JoinAttempt {
		t.Fatalf("dismissal recovery did not resume the same saved join: before %+v, after %+v", before, after)
	}
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("dismissal recovery moved the task to %s, want reviewing", got)
	}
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
	approval := intake.PullRequestReview{Repo: issue.Repo, Number: 42, ID: 6214393395, State: "approved",
		CommitID: headOne, HeadSHA: headOne, Author: "maintainer",
		SubmittedAt: time.Date(2026, 12, 7, 1, 6, 17, 0, time.UTC)}
	apply := func(review intake.PullRequestReview) {
		t.Helper()
		action := "submitted"
		if review.State == "dismissed" {
			action = "dismissed"
		}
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

func TestALateDecisionEndsTheCompletedReviewWithoutRestartingTheReviewer(t *testing.T) {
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
			seedReview(t, pool, "green")
			engine := testEngine(config.DesignGateRootIssues, nil)
			apply := applyFacts(t, pool, engine)
			mustTake(t, "the reviewer's handoff", apply("handoff",
				intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim,
					Summary: "reviewed", Commit: headOne, HandoffRecord: "review-1", HandoffVersion: 1}))
			if got := issuePhase(t, pool); got != phase.Reviewing {
				t.Fatalf("after the handoff and before the decision the issue is in %s, want reviewing", got)
			}
			observeAndContinueReview(t, pool, engine, "decision", intake.PullRequestReview{
				Repo: "sjawhar/legion", Number: 42, ID: 11, State: tc.state, CommitID: headOne,
				Author: testReviewApp, Body: "the review", Submitted: reviewerSubmitted(headOne)})
			if row := reviewerRow(t, pool); row.HandoffRecord != "review-1" || row.HandoffVersion != 1 {
				t.Fatalf("continuation lost the original handoff: %+v", row)
			}
			if got := issuePhase(t, pool); got != tc.want {
				t.Fatalf("the issue is in %s, want %s", got, tc.want)
			}
			if result := apply("retry-ended-review", intake.RestartPhase{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim}); result.Refusal == nil || result.Refusal.Code != "PHASE_NOT_RESTARTED" {
				t.Fatalf("retry of the ended review = %+v, want PHASE_NOT_RESTARTED", result)
			}
			if starts := roleStartsOf(t, pool, "LEGION-208", claim.RoleReviewer); len(starts) != 0 {
				t.Fatalf("the decision and refused retry queued reviewer starts %+v, want none", starts)
			}
			if pass := implementerPass(t, pool); pass != tc.pass {
				t.Fatalf("the implementer's passes = %d, want %d: the round ended once", pass, tc.pass)
			}
		})
	}
}

func TestTheOperatorsRetryOfAWorkerWithASettledRedHeadResendsItsEntry(t *testing.T) {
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
			const key = "LEGION-208"
			pool := seedConflictIssue(t, tc.from, tc.status, record.PullRequest{})
			role := recordtest.LineRole(tc.from)
			before := entryOf(t, pool, key, role)
			if before.Entry.Entry == 0 || before.Claim == "" {
				t.Fatalf("no current %s entry: %+v", role, before)
			}
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
			mustTake(t, "the red check result", apply("red-head",
				intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: headOne, CheckRuns: []record.AttemptRun{{Name: "lint", ID: 1}},
					Generation: 1, Snapshot: "red-head", Failing: []string{"lint"}}))
			if starts := superviseRowsOf(t, pool, key, "start"); len(starts) != 0 {
				t.Fatalf("the red settlement queued starts %+v before the retry, want none", starts)
			}
			mustTake(t, "the current worker's retry", apply("retry",
				intake.RestartPhase{Issue: key, Role: role, Claim: before.Claim}))
			if got := issuePhase(t, pool); got != tc.from {
				t.Fatalf("the retry left the issue in %s, want %s: neither settlement nor retry moves it", got, tc.from)
			}
			if got := noticeKinds(t, pool, "LEGION-208"); containsNotice(got, "checks-red") {
				t.Fatalf("notices %v, want no checks-red", got)
			}
			starts := superviseRowsOf(t, pool, key, "start")
			if len(starts) != 1 || starts[0].Task == "" || starts[0].Role != role ||
				starts[0].Entry != before.Entry.Entry || !starts[0].ResendEntry {
				t.Fatalf("the retry queued %+v, want one task resending the %s's entry %d", starts, role, before.Entry.Entry)
			}
			if after := entryOf(t, pool, key, role); after.Ref != before.Ref || after.Entry != before.Entry {
				t.Fatalf("the retry changed the %s's entry: before %+v, after %+v", role, before, after)
			}
		})
	}
}

func TestARoundNoReviewDecidesTellsTheArchitect(t *testing.T) {
	t.Parallel()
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
		// INFRA-3570: a GitHub review records its receipt only. On main this COMMENT was the reviewer's answer and told
		// the architect a second time (told: 2); on this line it tells nothing more.
		{name: "the reviewer completes, then its COMMENT submitted after the completion", after: []intake.PullRequestReview{{State: "commented", Author: testReviewApp, Body: "one more thought", Submitted: reviewerSubmitted(""), SubmittedAt: late}},
			told: 1, decision: "changes_requested", want: phase.Implementing},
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
			apply := roundFacts(t, pool, engine)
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
				apply := roundFacts(t, pool, engine)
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

// If this test fails because it is brittle, delete it.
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
				if !strings.Contains(r.reason, headOne) || !strings.Contains(r.reason, headTwo) {
					t.Errorf("the stuck notice does not name both the earlier head and the current head: %q", r.reason)
				}
				want := comment && tc.decision.Person
				if named := strings.HasSuffix(r.reason, "only a REQUEST_CHANGES from an account with write access to the repository ends the round"); named != want {
					t.Errorf("the stuck notice says only a request for changes by an account with write access ends the round: %t, want %t: %q", named, want, r.reason)
				}
				if strings.Contains(r.reason, "reviewer's verdict") {
					t.Errorf("the stuck notice offers a handoff verdict: %q", r.reason)
				}
			})
		}
	}
}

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
		told  []string
		by    string
		then  []intake.Fact
		want  phase.Phase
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
			apply := roundFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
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

func TestAHeadArrivingReasksAStuckRoundInEitherOrder(t *testing.T) {
	t.Parallel()
	type step struct {
		fact intake.Fact
		told int
	}
	complete := intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1}
	approve := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headOne, Author: testReviewApp, Body: "approved", Submitted: reviewerSubmitted(headOne)}
	sync := intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: headTwo}
	push := intake.Push{Repo: "sjawhar/legion", Branch: "legion/LEGION-208", Before: headOne, After: headTwo, Pusher: "legion-implementer[bot]"}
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
		told []string
	}{
		{name: "the approved head arrives", head: headTwo, want: phase.Accepting, told: []string{byCompletion, byPush}},
		{name: "a head above the approved one arrives", head: headThree, want: phase.Reviewing, told: []string{byCompletion, byPush}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedReviewOf(t, pool, headOne, "green")
			apply := roundFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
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
			apply("review-read", approve)
			if got := issuePhase(t, pool); got != tc.want {
				t.Fatalf("after the approval was read again at head %s the issue is in %s, want %s", tc.head, got, tc.want)
			}
			told("the approval read again")
		})
	}
}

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

const reviewClaim claim.Token = "legion-legion-legion-208-reviewer"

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

func seedClaimSession(t *testing.T, pool *pgxpool.Pool, token claim.Token, session string) {
	t.Helper()
	seedClaimSessionAs(t, pool, token, claim.RoleReviewer, session)
}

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

func TestInTheReviewersFirstRoundOnlyItsOwnClaimDecides(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		state    string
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
			engine := testEngine(config.DesignGateRootIssues, nil)
			by := reviewClaim
			if tc.other {
				by = wakeTokenOf(t, "LEGION-208", claim.RoleTester)
			}
			review := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1, State: tc.state, CommitID: headOne, Author: testReviewApp,
				Body: "the review", Submitted: roundSubmitted(t, pool, by, headOne), SubmittedAt: time.Date(2026, 9, 23, 0, 1, 0, 0, time.UTC)}
			// INFRA-3570: the GitHub review records its receipt only. The engine's RefusesRound says whether the review would
			// decide the round; roundStep retains it as Dispatch's decision only then.
			refusal := engine.RefusesRound(review, recordedPR(t, pool, "LEGION-208"), reviewClaim)
			roundStep(t, pool, engine, "review", review)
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
			setAside := refusal.Reason == "the daemon submitted it for the claim "+string(by)+", not the reviewer's" && refusal.Lasts == RefusedAtEveryHead
			if setAside != tc.other || !tc.other && refusal.Reason != "" {
				t.Fatalf("the review is refused %+v, want it set aside because it was submitted for %s: %t", refusal, by, tc.other)
			}
		})
	}
}

func TestACommentForAnotherClaimIsNotTheReviewersAnswer(t *testing.T) {
	t.Parallel()
	late := time.Date(2026, 9, 23, 0, 1, 0, 0, time.UTC)
	// INFRA-3570: a GitHub review records its receipt only. On main the reviewer's own COMMENT was its answer and told
	// the architect again (byAnswer); on this line neither comment tells the architect anything more. The engine
	// still tells the reviewer's comment from another claim's with byReviewer.
	for _, tc := range []struct {
		name  string
		other bool
	}{
		{name: "a comment submitted for another claim", other: true},
		{name: "a comment submitted for the reviewer's claim"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedReviewOf(t, pool, headOne, "green")
			engine := testEngine(config.DesignGateRootIssues, nil)
			apply := roundFacts(t, pool, engine)
			complete(t, pool, engine, "complete", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1})
			if got := reviewStuckNotices(t, pool); len(got) != 1 {
				t.Fatalf("the completion told the architect %d times (%+v), want once", len(got), got)
			}
			by := reviewClaim
			if tc.other {
				by = wakeTokenOf(t, "LEGION-208", claim.RoleTester)
			}
			comment := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 9, State: "commented", CommitID: headOne, Author: testReviewApp,
				Body: "one more thought", Submitted: submittedAt(by, headOne, 0), SubmittedAt: late}
			if own := engine.byReviewer(comment, reviewClaim); own == tc.other {
				t.Fatalf("the comment submitted for %s is the reviewer's own: %t, want %t", by, own, !tc.other)
			}
			apply("comment", comment)
			if got := reviewStuckNotices(t, pool); len(got) != 1 {
				t.Fatalf("after the comment the architect was told %d times (%+v), want once: a GitHub review records its receipt only", len(got), got)
			}
			if seen := recordedPR(t, pool, "LEGION-208").ReviewSeen; seen.ID != comment.ID {
				t.Fatalf("the comment's receipt is %+v, want review %d", seen, comment.ID)
			}
		})
	}
}

func TestAReviewAppReviewWithNoRecordIsSetAside(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReviewOf(t, pool, headOne, "green")
	engine := testEngine(config.DesignGateRootIssues, nil)
	complete(t, pool, engine, "complete", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1})
	review := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1, State: "approved", CommitID: headOne, Author: testReviewApp,
		Body: "ship it", SubmittedAt: time.Date(2026, 9, 23, 0, 1, 0, 0, time.UTC)}
	observeReviewWithoutMoving(t, pool, engine, "no record", review)
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the review with no record the issue is in %s, want reviewing", got)
	}
	if got := reviewerDecision(t, pool); got != nil {
		t.Fatalf("the reviewer's decision = %+v, want nil", got)
	}
	pull := recordedPR(t, pool, "LEGION-208")
	refusal := engine.RefusesRound(review, pull, reviewClaim)
	if refusal.Lasts != RefusedAtEveryHead || !strings.Contains(refusal.Reason, "the daemon has no record of submitting it") {
		t.Fatalf("the App observation without a submission receipt has refusal %+v, want a permanent refusal explaining the missing receipt", refusal)
	}
	review.Submitted = reviewerSubmitted(headOne)
	if got := engine.RefusesRound(review, pull, reviewClaim); got.Reason != "" {
		t.Fatalf("the same review with its exact submission receipt was refused: %+v", got)
	}
}

func TestTheRoundRecordsTheHeadTheReviewsRecordNames(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReviewOf(t, pool, headOne, "green")
	engine := testEngine(config.DesignGateRootIssues, nil)
	apply := applyFacts(t, pool, engine)
	apply("push", intake.Push{Repo: "sjawhar/legion", Branch: "legion/LEGION-208", Before: headOne, After: headTwo, Pusher: "legion-implementer[bot]"})
	review := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1, State: "approved", CommitID: headTwo,
		Author: testReviewApp, Body: "ship it", Submitted: roundSubmitted(t, pool, reviewClaim, headOne), SubmittedAt: time.Date(2026, 9, 22, 23, 59, 0, 0, time.UTC)}
	observeReviewWithoutMoving(t, pool, engine, "approve", review)
	if got := submission(review).Head; got != headOne {
		t.Fatalf("the recorded submission names %q, want %s", got, headOne)
	}
	row := reviewerRow(t, pool)
	row.Decision = &record.ReviewDecision{State: "approved", Head: headOne, Body: review.Body, ReviewID: review.ID}
	run := reviewerEntry(t, pool)
	onStored(t, pool, engine, "LEGION-208", func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		if err := recordReview(ctx, tx, engine.store, issue, &row, run, headOne); err != nil {
			return err
		}
		return engine.store.PutPhase(ctx, tx, row)
	})
	recorded := reviewerRow(t, pool)
	pending := recordedPR(t, pool, "LEGION-208")
	if r := engine.pullRound(phase.Reviewing, recorded, &pending, true); r.outcome != roundOpen || !r.codeOnItsWay {
		t.Fatalf("the retained approval did not wait for the pending push: %+v", r)
	}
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

func TestARequestForChangesNamingAnOlderHeadLeavesTheRoundStuck(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReviewOf(t, pool, headOne, "green")
	engine := testEngine(config.DesignGateRootIssues, nil)
	review := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1, State: "changes_requested", CommitID: headOne,
		Author: testReviewApp, Body: "fix the widget", Submitted: reviewerSubmitted(headEarlier), SubmittedAt: time.Date(2026, 9, 22, 23, 59, 0, 0, time.UTC)}
	observeReviewWithoutMoving(t, pool, engine, "request-changes", review)
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the request for changes the issue is in %s, want reviewing: it was submitted at a head the branch has left", got)
	}
	if got := implementerPass(t, pool); got != 0 {
		t.Fatalf("the implementer's passes = %d, want none: no review sent the work back", got)
	}
	refusal := engine.RefusesRound(review, recordedPR(t, pool, "LEGION-208"), reviewClaim)
	if refusal.Lasts != RefusedAtThisHead || refusal.Reason != "it was submitted at "+headEarlier+", not the head "+headOne {
		t.Fatalf("the older submitted head produced %+v, want a refusal against the current head", refusal)
	}
	row := reviewerRow(t, pool)
	row.Decision = &record.ReviewDecision{Refused: refusal.Reason}
	seedPhase(t, pool, row)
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

func TestANewRoundInheritsNoRefusal(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReviewOf(t, pool, headOne, "green")
	engine := testEngine(config.DesignGateRootIssues, nil)
	apply := applyFacts(t, pool, engine)
	stale := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1, State: "approved", CommitID: headOne,
		Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headEarlier), SubmittedAt: time.Date(2026, 9, 22, 23, 59, 0, 0, time.UTC)}
	mustTake(t, "the old-head GitHub observation", apply("stale-approval", stale))
	if pr := storedPullRequest(t, pool, stale.Repo, stale.Number); pr == nil || pr.ReviewSeen.ID != stale.ID {
		t.Fatalf("the old-head observation was not recorded: %+v", pr)
	}
	if row := reviewerRow(t, pool); row.Decision != nil || row.ReviewedHead != "" || issuePhase(t, pool) != phase.Reviewing {
		t.Fatalf("the old-head observation changed review evidence without an accepted decision: %+v", row)
	}
	observeAndContinueReview(t, pool, engine, "request-changes", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 2, State: "changes_requested", CommitID: headOne,
		Author: testReviewApp, Body: "fix the widget", Submitted: reviewerSubmitted(headOne), SubmittedAt: time.Date(2026, 9, 23, 0, 1, 0, 0, time.UTC)})
	if got := issuePhase(t, pool); got != phase.Implementing {
		t.Fatalf("after the request for changes the issue is in %s, want implementing", got)
	}
	const priorRefusal = "the submission named the head that the pull request left"
	prior := reviewerRow(t, pool)
	if prior.Decision == nil {
		t.Fatal("the previous round did not retain its decision")
	}
	prior.Decision.Refused = priorRefusal
	seedPhase(t, pool, prior)
	if stored := reviewerDecision(t, pool); stored == nil || stored.Refused != priorRefusal {
		t.Fatalf("the old round did not retain its refusal: %+v", stored)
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

const keyedReviewClaim claim.Token = "legion-legion-legion-208-tester"

func TestGitHubReviewsForEitherClaimLeaveTheBoundReviewUnchanged(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		by   claim.Token
	}{
		{name: "the claim on the reviewer's step", by: keyedReviewClaim},
		{name: "the reviewer role's token", by: reviewClaim},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedIssue(t, pool, reviewRoot())
			seedStepRun(t, pool, "LEGION-208", 1, []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}, 4, keyedReviewClaim)
			seedReviewHead(t, pool, headOne, "green", "ci")
			row := reviewerRow(t, pool)
			row.StepTask, row.StepPlace, row.Claim = "a", 4, keyedReviewClaim
			seedPhase(t, pool, row)
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
			fact := intake.PullRequestReview{
				Repo: "sjawhar/legion", Number: 42, ID: 1, State: "changes_requested", CommitID: headOne, Author: testReviewApp,
				Body: "the review", Submitted: roundSubmitted(t, pool, tc.by, headOne),
				SubmittedAt: time.Date(2026, 9, 23, 0, 1, 0, 0, time.UTC),
			}
			apply("review", fact)
			if got := issuePhase(t, pool); got != phase.Reviewing {
				t.Fatalf("GitHub review for %s advanced the bound reviewer's issue to %s without a current task report", tc.by, got)
			}
			got := reviewerRow(t, pool)
			if got.Claim != keyedReviewClaim || got.Decision != nil || got.ReviewedHead != row.ReviewedHead {
				t.Fatalf("GitHub review for %s changed the bound reviewer: before %+v, after %+v", tc.by, row, got)
			}
			seen := pullRequestsOf(t, pool, "LEGION-208")[fact.Number].ReviewSeen
			if seen.ID != fact.ID || !seen.SubmittedAt.Equal(fact.SubmittedAt) {
				t.Fatalf("GitHub review for %s recorded %+v, want review %d at %s", tc.by, seen, fact.ID, fact.SubmittedAt)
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
