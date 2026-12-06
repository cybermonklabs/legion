package workflow

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAForwardReadPersistsAndFencesOldHeads(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Merging, "in_progress", settledGreen("ci"))
	seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
	apply := applyFacts(t, pool, readsAfter(3*time.Minute))
	sync := intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main", HeadSHA: forwardHead}
	apply("a new head with no ask", sync)
	pr := recordedPR(t, pool, "LEGION-208")
	if pr.MergeForward == nil || pr.MergeForward.Read == nil || pr.MergeForward.Read.State != "" {
		t.Fatalf("new head lost its pending decision: %+v", pr.MergeForward)
	}
	if got := mergeForwardMessages(t, pool); len(got) != 0 {
		t.Fatalf("the uncomputed head already sent a decision: %+v", got)
	}
	unknown := intake.ForwardMergeComputed{Issue: "LEGION-208", Number: 42, OldHead: conflictHead, Head: forwardHead}
	apply("a failed fetch is not clean", unknown)
	messages := mergeForwardMessages(t, pool)
	if want := []string{"merger wait", "reviewer review"}; !reflect.DeepEqual(toldWho(messages), want) {
		t.Fatalf("unknown evidence sent %v, want %v", toldWho(messages), want)
	}
	// A new engine, as at restart, reads the decision from JSONB and sends no
	// second request when a repeated external computation reaches it.
	apply = applyFacts(t, pool, readsAfter(4*time.Minute))
	apply("the same Git decision after restart", unknown)
	if got := mergeForwardMessages(t, pool); len(got) != len(messages) {
		t.Fatalf("restart repeated the read: %+v", got)
	}
	approval := intake.PullRequestReview{Repo: sync.Repo, Number: 42, State: "approved", HeadSHA: forwardHead, Author: testReviewApp, Body: reviewBody("approved", forwardHead)}
	apply("the reviewer's exact-head approval", approval)
	pr = recordedPR(t, pool, "LEGION-208")
	if got := pr.MergeForward.Read; got.State != record.ForwardApproved || got.Session != "ses-reviewer" {
		t.Fatalf("approval not persisted: %+v", got)
	}
	approved := len(mergeForwardMessages(t, pool))
	apply("a duplicate approval", approval)
	if got := mergeForwardMessages(t, pool); len(got) != approved {
		t.Fatalf("the approval was announced twice: %+v", got)
	}
	const newest = "3333333333333333333333333333333333333333"
	sync.HeadSHA = newest
	apply("another push in merging", sync)
	apply("the old computed clean decision", intake.ForwardMergeComputed{Issue: "LEGION-208", Number: 42, OldHead: conflictHead, Head: forwardHead, Clean: true})
	apply("the previous head's approval", approval)
	pr = recordedPR(t, pool, "LEGION-208")
	if pr.MergeForward.Read.State != "" || pr.MergeForward.Read.Session != "" || pr.MergeForward.Landed != newest {
		t.Fatalf("a stale fact released the new head: %+v", pr.MergeForward)
	}
	if task := startReport(storedIssue(t, pool, "LEGION-208"), record.PhaseRow{}, &pr); !strings.Contains(task, "waits for the daemon's Git decision") {
		t.Fatalf("restart lost its pending hold: %s", task)
	}
	if got := issuePhase(t, pool); got != phase.Merging {
		t.Fatalf("the read moved to %s", got)
	}
	if row := phaseRowOf(t, pool, claim.RoleImplementer); row.Rounds != 0 {
		t.Fatalf("read counted %d rounds", row.Rounds)
	}
}

func TestAForwardReadOrdersReviews(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"changes_requested", "commented"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, phase.Merging, "in_progress", settledGreen("ci"))
			seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
			apply := githubFacts(t, pool, readsAfter(4*time.Minute))
			apply("a new head", intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
				Branch: "legion/LEGION-208", Base: "main", HeadSHA: forwardHead})
			apply("the head needs review", intake.ForwardMergeComputed{Issue: "LEGION-208", Number: 42,
				OldHead: conflictHead, Head: forwardHead})

			review := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 20,
				SubmittedAt: firstConflictRead.Add(3 * time.Minute), State: state, HeadSHA: forwardHead,
				Author: testReviewApp, Body: reviewBody("the head needs changes", forwardHead)}
			apply("a non-approving review", review)
			pr := recordedPR(t, pool, "LEGION-208")
			if got, want := pr.ReviewSeen, review.Order(); got.ID != want.ID || !got.SubmittedAt.Equal(want.SubmittedAt) {
				t.Fatalf("stored ReviewSeen = %+v, want non-approving review's order %+v", got, want)
			}
			if got := pr.MergeForward.Read.State; got != record.ForwardNeedsReview {
				t.Fatalf("non-approving review left state %q, want %q", got, record.ForwardNeedsReview)
			}
			lateChangesNothing(t, pool, apply, "the same review again", review)

			approval := review
			approval.State, approval.Body = "approved", reviewBody("approved", forwardHead)
			older := approval
			older.ID, older.SubmittedAt = 21, review.SubmittedAt.Add(-time.Minute)
			lateChangesNothing(t, pool, apply, "an older approval with a higher id", older)
			older.ID, older.SubmittedAt = 19, review.SubmittedAt
			lateChangesNothing(t, pool, apply, "an approval ordered earlier by id", older)

			messages := len(mergeForwardMessages(t, pool))
			approval.ID, approval.SubmittedAt = 22, review.SubmittedAt.Add(time.Minute)
			apply("the newer exact-head approval", approval)
			pr = recordedPR(t, pool, "LEGION-208")
			if got, want := pr.ReviewSeen, approval.Order(); got.ID != want.ID || !got.SubmittedAt.Equal(want.SubmittedAt) {
				t.Fatalf("stored ReviewSeen = %+v, want approving review's order %+v", got, want)
			}
			if got := pr.MergeForward.Read; got.State != record.ForwardApproved || got.Session != "ses-reviewer" {
				t.Fatalf("the newer approval did not approve the head: %+v", got)
			}
			if got := toldWho(mergeForwardMessages(t, pool)[messages:]); !reflect.DeepEqual(got, []string{"merger approved"}) {
				t.Fatalf("approval sent %v, want the merger told once", got)
			}
			lateChangesNothing(t, pool, apply, "the same approval again", approval)
		})
	}
}
