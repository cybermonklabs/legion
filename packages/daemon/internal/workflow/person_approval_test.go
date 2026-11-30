package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// personApprovalAt is a person's approval of head - an account with write access to the
// repository, delivered by its webhook, with no Legion footer - submitted at submitted.
func personApprovalAt(head string, submitted time.Time) intake.PullRequestReview {
	return intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1, State: "approved", CommitID: head,
		Author: "a-writer", AuthorCanWrite: true, Body: "Approved by an agent on its owner's account.", SubmittedAt: submitted}
}

// reviewerCompletesAt is the reviewer's completion of its round, naming commit as the head it
// read, with verdict ("" for none, as a reviewer before the verdict completed).
func reviewerCompletesAt(commit, verdict string) intake.HandoffComplete {
	return intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim,
		Summary: "reviewed", Verdict: verdict, Commit: commit, HandoffRecord: "review-1", HandoffVersion: 1}
}

// On a head a Legion issue owns, no one else's review stands in for the Legion reviewer's: a
// person's approval decides no review step and ends no review round. The approval of a person, an
// account of type User with write access, delivered by its webhook, records no decision, and the
// round waits in reviewing through GitHub's clean answer, through the reviewer's completion with no
// verdict, and through the pull request's merge; only the reviewer's verdict decides it. A
// decision an earlier
// release recorded from a person's approval (record.ReviewDecision.Person) is read as none. A
// person's request for changes still refuses the head and sends the work back. The control is the
// approval taken as #6004 took it, a decision of the round: the first case fails.
func TestAPersonsApprovalDecidesNoLegionReviewRound(t *testing.T) {
	t.Parallel()
	submitted := time.Date(2026, 9, 23, 0, 1, 0, 0, time.UTC)
	clean := intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean}

	t.Run("an approval waits for the reviewer's verdict, which alone decides", func(t *testing.T) {
		pool := migratedPool(t)
		seedReviewOf(t, pool, headOne, "green")
		apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
		apply("a person's approval", personApprovalAt(headOne, submitted))
		if got := reviewerDecision(t, pool); got != nil {
			t.Fatalf("the round's decision after a person's approval = %+v, want none: a person's approval decides no Legion round", got)
		}
		for _, step := range []struct {
			name string
			fact intake.Fact
		}{
			{"GitHub's clean answer", clean},
			{"the reviewer's completion of no verdict", reviewerCompletesAt(headOne, "")},
			{"the pull request's merge", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge", HeadSHA: headOne}},
		} {
			apply(step.name, step.fact)
			if got := issuePhase(t, pool); got != phase.Reviewing {
				t.Fatalf("after %s the issue is in %s, want reviewing: a person's approval decides no round", step.name, got)
			}
		}
		reviewer := reviewerCompletesAt(headOne, "approve")
		reviewer.HandoffRecord, reviewer.HandoffVersion = "review-2", 2
		apply("the reviewer's approve", reviewer)
		if got := issuePhase(t, pool); got != phase.Accepting {
			t.Fatalf("after the reviewer's approve the issue is in %s, want accepting", got)
		}
	})

	t.Run("a person's approval an earlier release recorded is no decision", func(t *testing.T) {
		pool := migratedPool(t)
		seedReviewOf(t, pool, headOne, "green")
		row := reviewerRow(t, pool)
		row.Decision = &record.ReviewDecision{State: "approved", Body: "approved on a person's account", Head: headOne, Person: true}
		seedPhase(t, pool, row)
		apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
		apply("GitHub's clean answer", clean)
		if got := issuePhase(t, pool); got != phase.Reviewing {
			t.Fatalf("after GitHub's clean answer the issue is in %s, want reviewing: a person's approval recorded before is no decision", got)
		}
	})

	t.Run("a person's request for changes still refuses the head", func(t *testing.T) {
		pool := migratedPool(t)
		seedReviewOf(t, pool, headOne, "green")
		apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
		changes := personApprovalAt(headOne, submitted)
		changes.State, changes.Body = "changes_requested", "the empty list is not covered"
		apply("a person's request for changes", changes)
		if got := issuePhase(t, pool); got != phase.Implementing {
			t.Fatalf("after a person's request for changes the issue is in %s, want implementing", got)
		}
		if got := reviewerDecision(t, pool); got == nil || got.State != "changes_requested" || got.Head != headOne {
			t.Fatalf("the round's decision = %+v, want the person's request for changes at %s", got, headOne)
		}
	})
}
