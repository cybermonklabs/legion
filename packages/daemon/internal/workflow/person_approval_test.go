package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func personApprovalAt(head string, submitted time.Time) intake.PullRequestReview {
	return intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1, State: "approved", CommitID: head,
		Author: "a-writer", AuthorCanWrite: true, Body: "Approved by an agent on its owner's account.", SubmittedAt: submitted}
}

func retainPersonApproval(t *testing.T, pool *pgxpool.Pool, engine *Engine, review intake.PullRequestReview) {
	t.Helper()
	observeReviewWithoutMoving(t, pool, engine, "observe-person-approval", review)
	row := reviewerRow(t, pool)
	row.Decision = &record.ReviewDecision{
		State: review.State, Head: review.CommitID, Body: review.Body, ReviewID: review.ID, Person: true,
	}
	seedPhase(t, pool, row)
}

func checkPersonReviewRound(t *testing.T, pool *pgxpool.Pool, engine *Engine, want roundOutcome) {
	t.Helper()
	pull := recordedPR(t, pool, "LEGION-208")
	row := reviewerRow(t, pool)
	if got := engine.pullRound(phase.Reviewing, row, &pull, true); got.outcome != want {
		t.Fatalf("the retained decision and report at %s give %+v, want outcome %d", pull.HeadSHA, got, want)
	}
}

func reviewerCompletesAt(commit string) intake.HandoffComplete {
	return intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim,
		Summary: "reviewed", Commit: commit, HandoffRecord: "review-1", HandoffVersion: 1}
}

func TestAPersonsApprovalEndsTheRoundOnlyOnceTheReviewerCompletes(t *testing.T) {
	t.Parallel()
	submitted := time.Date(2026, 9, 23, 0, 1, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		waiting []intake.Fact
		then    intake.Fact
		want    phase.Phase
	}{
		{name: "the reviewer completes", then: reviewerCompletesAt(headOne), want: phase.Accepting},
		{name: "the reviewer requests changes", then: intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 2, State: "changes_requested",
			CommitID: headOne, Author: testReviewApp, Body: "fix the widget", Submitted: reviewerSubmitted(headOne), SubmittedAt: submitted.Add(time.Minute)}, want: phase.Implementing},
		{name: "the reviewer approves", then: intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 2, State: "approved",
			CommitID: headOne, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headOne), SubmittedAt: submitted.Add(time.Minute)}, want: phase.Accepting},
		{name: "the pull request merges, then the reviewer completes",
			waiting: []intake.Fact{intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge", HeadSHA: headOne}},
			then:    reviewerCompletesAt(headOne), want: phase.Accepting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedReviewOf(t, pool, headOne, "green")
			engine := testEngine(config.DesignGateRootIssues, nil)
			apply := applyFacts(t, pool, engine)
			retainPersonApproval(t, pool, engine, personApprovalAt(headOne, submitted))
			if got := issuePhase(t, pool); got != phase.Reviewing {
				t.Fatalf("after a person's approval of the head the issue is in %s, want reviewing: the reviewer has not completed", got)
			}
			if got := reviewerDecision(t, pool); got == nil || got.State != "approved" || got.Head != headOne || !got.Person {
				t.Fatalf("the round's decision = %+v, want the person's approval of %s", got, headOne)
			}
			waiting := append([]intake.Fact{intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
				Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean}}, tc.waiting...)
			for i, fact := range waiting {
				mustTake(t, "the current fact", apply(fmt.Sprintf("a fact the round waits through %d", i), fact))
				checkPersonReviewRound(t, pool, engine, roundOpen)
				if got := issuePhase(t, pool); got != phase.Reviewing {
					t.Fatalf("after the fact %d the round waits through (%T) the issue is in %s, want reviewing: the reviewer has not completed", i, fact, got)
				}
			}
			switch fact := tc.then.(type) {
			case intake.HandoffComplete:
				mustTake(t, tc.name, complete(t, pool, engine, tc.name, fact))
			case intake.PullRequestReview:
				observeAndContinueReview(t, pool, engine, tc.name, fact)
			}
			if got := issuePhase(t, pool); got != tc.want {
				t.Fatalf("after %s the issue is in %s, want %s", tc.name, got, tc.want)
			}
		})
	}
}

func TestAPersonsApprovalOfAHeadTheReviewerDidNotReadStaysStuck(t *testing.T) {
	t.Parallel()
	submitted := time.Date(2026, 9, 23, 0, 1, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		commit string
		told   string
	}{
		{name: "the reviewer completes at the head before the push", commit: headOne, told: "completed its round at " + headOne},
		{name: "the reviewer completes at no head", commit: "", told: "completed its round at no head"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedReviewOf(t, pool, headOne, "green")
			engine := testEngine(config.DesignGateRootIssues, nil)
			apply := applyFacts(t, pool, engine)
			apply("the push", intake.Push{Repo: "sjawhar/legion", Branch: "legion/LEGION-208", Before: headOne, After: headTwo, Pusher: "legion-implementer[bot]"})
			apply("the new head", intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: headTwo})
			retainPersonApproval(t, pool, engine, personApprovalAt(headTwo, submitted))
			app := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 2, State: "approved",
				CommitID: headTwo, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headOne), SubmittedAt: submitted.Add(time.Minute)}
			observeReviewWithoutMoving(t, pool, engine, "the reviewer's approval of the head it read", app)
			if refusal := engine.RefusesRound(app, recordedPR(t, pool, "LEGION-208"), reviewClaim); refusal.Lasts != RefusedAtThisHead {
				t.Fatalf("the App approval with evidence of an earlier head received refusal %+v, want a refusal at this head", refusal)
			}
			mustTake(t, "the existing reviewer's completion", complete(t, pool, engine, "the reviewer's completion", reviewerCompletesAt(tc.commit)))
			if got := issuePhase(t, pool); got != phase.Reviewing {
				t.Fatalf("after the reviewer completed at %q the issue is in %s, want reviewing: the reviewer never read %s", tc.commit, got, headTwo)
			}
			told := reviewStuckNotices(t, pool)
			if len(told) != 1 || !strings.Contains(told[0].Reason, "a person approved head "+headTwo) || !strings.Contains(told[0].Reason, tc.told) {
				t.Fatalf("review-stuck notices %+v, want one naming the person's approval of %s and %q", told, headTwo, tc.told)
			}
			current := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 3, State: "approved",
				CommitID: headTwo, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headTwo), SubmittedAt: submitted.Add(2 * time.Minute)}
			observeReviewWithoutMoving(t, pool, engine, "the reviewer's approval of the new head", current)
			apply("GitHub's clean read of the new head", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headTwo,
				Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
			row, pull := reviewerRow(t, pool), recordedPR(t, pool, "LEGION-208")
			if row.Decision == nil || !row.Decision.Person || row.Decision.Head != headTwo {
				t.Fatalf("the App observation replaced the retained approval before its result stood: %+v", row)
			}
			row.Decision = &record.ReviewDecision{State: current.State, Head: headTwo, Body: current.Body, ReviewID: current.ID}
			if got := engine.pullRound(phase.Reviewing, row, &pull, true); got.outcome != roundApproved {
				t.Fatalf("the retained App approval at the exact new head did not stand: %+v", got)
			}
			continueWithRetainedReview(t, pool, engine, *row.Decision)
			if got := issuePhase(t, pool); got != phase.Accepting {
				t.Fatalf("after the reviewer's approval of %s the issue is in %s, want accepting", headTwo, got)
			}
		})
	}
}

func TestAPersonsApprovalAfterTheCompletionEndsTheRoundAndADraftWaits(t *testing.T) {
	t.Parallel()
	submitted := time.Date(2026, 9, 23, 0, 1, 0, 0, time.UTC)
	t.Run("the reviewer completed first", func(t *testing.T) {
		pool := migratedPool(t)
		seedReviewOf(t, pool, headOne, "green")
		engine := testEngine(config.DesignGateRootIssues, nil)
		complete(t, pool, engine, "the reviewer's completion", reviewerCompletesAt(headOne))
		retainPersonApproval(t, pool, engine, personApprovalAt(headOne, submitted))
		mustTake(t, "the clean mergeability read", applyFacts(t, pool, engine)("clean", intake.PullRequestMergeability{
			Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
			Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
		}))
		checkPersonReviewRound(t, pool, engine, roundApproved)
		onStored(t, pool, engine, "LEGION-208", func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			s, err := engine.mergingScope(ctx, tx, issue)
			if err != nil {
				return err
			}
			row, err := engine.phaseRowOn(ctx, tx, issue, s.walk, claim.RoleReviewer)
			if err != nil {
				return err
			}
			if !row.Completed() || row.HandoffRecord != "review-1" || row.HandoffCommit != headOne {
				t.Fatalf("the approval did not retain the original completed report: %+v", row)
			}
			pull, err := engine.scopePullRequestRow(ctx, tx, s)
			if err != nil {
				return err
			}
			return engine.transition(ctx, tx, s, TriggerReviewApproved, record.TaskPlace{}, row, pull, "")
		})
		if got := issuePhase(t, pool); got != phase.Accepting {
			t.Fatalf("after the completion and then a person's approval the issue is in %s, want accepting", got)
		}
	})
	t.Run("GitHub answers draft while the approval waits", func(t *testing.T) {
		pool := migratedPool(t)
		seedReviewOf(t, pool, headOne, "green")
		engine := testEngine(config.DesignGateRootIssues, nil)
		apply := applyFacts(t, pool, engine)
		retainPersonApproval(t, pool, engine, personApprovalAt(headOne, submitted))
		apply("GitHub's read of the head", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
			Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateDraft})
		if told := reviewStuckNotices(t, pool); len(told) != 0 {
			t.Fatalf("review-stuck notices %+v before the completion, want none: the approval waits for the reviewer", told)
		}
		complete(t, pool, engine, "the reviewer's completion", reviewerCompletesAt(headOne))
		pull, report := recordedPR(t, pool, "LEGION-208"), reviewerRow(t, pool)
		if pull.MergeState != record.MergeStateDraft || pull.HeadSHA != headOne {
			t.Fatalf("the exact head did not retain GitHub's draft observation: %+v", pull)
		}
		if pending := engine.pullRound(phase.Reviewing, report, &pull, true); !report.Completed() || pending.outcome != roundOpen || !pending.waitsOnMergeState {
			t.Fatalf("the exact completed report and draft did not retain the merge wait: reviewer %+v, round %+v", report, pending)
		}
		if got := issuePhase(t, pool); got != phase.Reviewing {
			t.Fatalf("after the completion the issue is in %s, want reviewing: GitHub reports a draft", got)
		}
		if told := reviewStuckNotices(t, pool); len(told) != 0 {
			t.Fatalf("review-stuck notices %+v after the completion, want none: the head's own checks have not concluded, so the round waits quietly", told)
		}
	})
}
