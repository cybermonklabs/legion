package workflow

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestGitHubReviewKeepsItsReceiptWithoutAdvancingPositionalWork(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReview(t, pool, "green")
	anEarlierReviewRead(t, pool)
	engine := testEngine(config.DesignGateRootIssues, nil)
	const event = "review-source-only"
	fact := intake.PullRequestReview{
		Repo: "sjawhar/legion", Number: 42, ID: 7, State: "approved", CommitID: headOne,
		Author: testReviewApp, Body: "Reviewed this exact head.", Submitted: roundSubmitted(t, pool, reviewClaim, headOne),
		SubmittedAt: reviewTestedAt,
	}
	for range 2 {
		if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "github", event, fact, engine); err != nil {
			t.Fatalf("retain the GitHub review: %v", err)
		}
	}
	applied, err := intake.Applied(t.Context(), testpg.ForProject(pool), "github", []string{event})
	if err != nil || !applied[event] {
		t.Fatalf("GitHub review receipt = %v, %v, want the original source event retained", applied, err)
	}
	const issue = "LEGION-208"
	pr := pullRequestsOf(t, pool, issue)[fact.Number]
	if order := fact.Order(); pr.ReviewSeen.ID != order.ID || !pr.ReviewSeen.SubmittedAt.Equal(order.SubmittedAt) {
		t.Fatalf("the pull request's observed review = %+v, want %+v", pr.ReviewSeen, fact.Order())
	}
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("GitHub review advanced the legacy cursor to %s without the task's Dispatch result", got)
	}

	fact.State = "dismissed"
	for range 2 {
		if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "github", "dismissed-source", fact, engine); err != nil {
			t.Fatalf("retain the review's dismissal: %v", err)
		}
	}
	pr = pullRequestsOf(t, pool, issue)[fact.Number]
	if !slices.Equal(pr.DismissedReviewIDs, []int64{fact.ID}) {
		t.Fatalf("recorded review dismissals are %v, want only %d", pr.DismissedReviewIDs, fact.ID)
	}
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("GitHub's dismissal advanced the legacy cursor to %s", got)
	}
}

func TestGitHubApprovalKeepsReportedPositionsWithoutCompletingTheirJoin(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "change", steps: []string{"implementer", "tester", "+reviewer"}, agents: []claim.Agent{"implementer", "tester", "reviewer"},
			state: record.TaskRunning, place: stepPlace(2)})
	pr := f.pulls["change"]
	pr.Mergeability, pr.MergeState = record.MergeabilityMergeable, record.MergeStateClean
	seedPR(t, f.pool, pr)
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		for _, item := range []struct {
			role  claim.Role
			place int
		}{{claim.RoleTester, 2}, {claim.RoleReviewer, 3}} {
			if err := f.engine.store.PutPhase(t.Context(), tx, record.PhaseRow{Issue: f.issue.Key, Role: item.role,
				Claim: agentClaim(t, f.issue.Key, claim.Agent(item.role)), StepTask: "change", StepPlace: item.place,
				HandoffCommit: pr.HeadSHA, HandoffRecord: "original-" + string(item.role), HandoffVersion: 1,
				CompletedAt: stepClock, Verdict: "pass"}); err != nil {
				return err
			}
		}
		return f.engine.store.ReportJoinedStep(t.Context(), tx, f.issue.Key, f.issue.Generation, "change", 2, 0)
	})
	before := tasksOf(t, f.pool, f.engine, f.issue.Key)["change"]
	if !slices.Equal(before.JoinReported, []int{2}) {
		t.Fatalf("the tester report did not reach the stored join: %+v", before)
	}
	beforeStarts := len(taskStarts(t, f.pool, f.issue.Key, "change"))
	const event = "approval-of-retained-joined-review"
	approval := intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, ID: 71, State: "approved",
		CommitID: pr.HeadSHA, HeadSHA: pr.HeadSHA, SubmittedAt: reviewTestedAt, Author: "maintainer", AuthorCanWrite: true}
	for range 2 {
		if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(f.pool), "github", event, approval, f.engine); err != nil {
			t.Fatalf("record the joined review observation: %v", err)
		}
	}
	applied, err := intake.Applied(t.Context(), testpg.ForProject(f.pool), "github", []string{event})
	if err != nil || !applied[event] {
		t.Fatalf("GitHub review receipt = %v, %v, want the original approval retained", applied, err)
	}
	if seen := pullRequestsOf(t, f.pool, f.issue.Key)[pr.Number].ReviewSeen.ID; seen != approval.ID {
		t.Fatalf("GitHub review watermark = %d, want %d", seen, approval.ID)
	}
	got := tasksOf(t, f.pool, f.engine, f.issue.Key)["change"]
	if got.State != before.State || got.Place != before.Place || got.JoinReturnTo != before.JoinReturnTo ||
		!slices.Equal(got.JoinReported, before.JoinReported) {
		t.Fatalf("GitHub approval changed the retained join: before %+v, after %+v", before, got)
	}
	if after := len(taskStarts(t, f.pool, f.issue.Key, "change")); after != beforeStarts {
		t.Fatalf("GitHub approval changed the task starts from %d to %d", beforeStarts, after)
	}
}

func TestGitHubMergeStateReadDoesNotSettleAnEarlierReview(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedMergeStateRound(t, pool, record.MergeStateBlocked)
	engine := testEngine(config.DesignGateRootIssues, nil)
	const issue = "LEGION-208"
	reviewer := roleRowOf(t, pool, engine, issue, claim.RoleReviewer)
	reviewer.CompletedAt = reviewTestedAt
	reviewer.HandoffCommit = headOne
	reviewer.HandoffRecord = "prior-review"
	reviewer.HandoffVersion = 1
	reviewer.Decision = &record.ReviewDecision{State: "approved", Head: headOne}
	seedPhase(t, pool, reviewer)

	blocked := intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateBlocked, ReviewsRequested: new(1),
		HeadChecks: record.HeadChecksConcluded, ReadAt: reviewTestedAt}
	for _, id := range []string{"one-requested-review", "another-read-of-the-request"} {
		if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "github", id, blocked, engine); err != nil {
			t.Fatalf("retain GitHub's outstanding review request: %v", err)
		}
	}
	if notices := reviewStuckNotices(t, pool); len(notices) != 1 || notices[0].Role != claim.RoleReviewer {
		t.Fatalf("the carried review wait produced %+v, want one notice for its reviewer", notices)
	}

	const event = "clean-after-legacy-review"
	fact := intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean}
	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "github", event, fact, engine); err != nil {
		t.Fatalf("retain GitHub's merge state: %v", err)
	}
	if pr := pullRequestsOf(t, pool, issue)[fact.Number]; pr.MergeState != record.MergeStateClean {
		t.Fatalf("stored merge state = %s, want GitHub's clean observation", pr.MergeState)
	}
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("the read advanced the old review to %s without a Dispatch task result", got)
	}
}

func TestGitHubSynchronizeKeepsTheNewHeadWithoutReplayingARetainedReview(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedMergeStateRound(t, pool, record.MergeStateClean)
	engine := testEngine(config.DesignGateRootIssues, nil)
	const issue = "LEGION-208"
	pr := pullRequestsOf(t, pool, issue)[42]
	pr.ReviewSeen = record.ReviewOrder{ID: 20}
	pr.ReviewApplied, pr.ReviewAppliedHead = record.ReviewOrder{ID: 10}, headOne
	pr.DirectReview = &record.DirectReview{Order: pr.ReviewSeen, Head: headTwo,
		Decision: &record.ReviewDecision{State: "approved", Head: headTwo, ReviewID: 20}}
	seedPR(t, pool, pr)

	apply := applyFactsRaw(t, pool, engine)
	synchronizeTo(t, apply, pr, "synchronize-held-review", headOne, headTwo, reviewTestedAt)
	got := pullRequestsOf(t, pool, issue)[pr.Number]
	if got.HeadSHA != headTwo || got.DirectReview == nil || got.DirectReview.Head != headTwo || got.DirectReview.Order.ID != 20 {
		t.Fatalf("synchronize preserved the wrong head or source review: %+v", got)
	}
	if got.ReviewApplied.ID != 10 || decisionWords(reviewerDecision(t, pool)) != "none" {
		t.Fatalf("synchronize credited the retained review to the old attempt: applied %+v, decision %+v",
			got.ReviewApplied, reviewerDecision(t, pool))
	}
}
