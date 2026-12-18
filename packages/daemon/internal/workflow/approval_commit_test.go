package workflow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Past the review, a dismissal of the approving review or a change of the pull request's base ends
// the approval on its one record, the reviewer row, and moves no work back: the work did not
// change, so the merge waits in place for a reviewer's approval of the head. A dismissal of
// another review, or a base changed away and back before the approval ended, leaves it standing.
// An approval an earlier release stored with no review id is ended by the approver's dismissed
// review of the head it approved, and left by one of another head or by another reviewer's.
func TestARetargetOrDismissalPastTheReviewEndsTheApprovalInPlace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		facts    []intake.Fact
		stands   bool
		legacyID bool
	}{
		{name: "the approving review was dismissed", facts: []intake.Fact{
			intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 11, State: "dismissed"},
		}},
		{name: "another review was dismissed", stands: true, facts: []intake.Fact{
			intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 10, State: "dismissed"},
		}},
		{name: "the pull request changed base", facts: []intake.Fact{
			intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, HeadSHA: headOne, Base: "release"},
		}},
		{name: "the base changed away and back", facts: []intake.Fact{
			intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, HeadSHA: headOne, Base: "release"},
			intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, HeadSHA: headOne, Base: "main"},
		}},
		{name: "an approval with no review id, a dismissal of the App's review of its head", legacyID: true, facts: []intake.Fact{
			intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 12, State: "dismissed", CommitID: headOne, HeadSHA: headOne, Author: testReviewApp, Body: reviewBody("ship it", headOne)},
		}},
		{name: "an approval with no review id, a dismissal of a review of another head", legacyID: true, stands: true, facts: []intake.Fact{
			intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 12, State: "dismissed", CommitID: headTwo, HeadSHA: headOne, Author: testReviewApp, Body: reviewBody("ship it", headTwo)},
		}},
		{name: "an approval with no review id, a dismissal of another reviewer's review of its head", legacyID: true, stands: true, facts: []intake.Fact{
			intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 13, State: "dismissed", CommitID: headOne, HeadSHA: headOne, Author: "octocat"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Merging, Generation: 1, Status: "retro", Rank: "U"}, phase.Merging)
			decision := record.ReviewDecision{State: "approved", Head: headOne, Base: "main", ReviewID: 11}
			if tc.legacyID {
				decision.ReviewID = 0
			}
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
				Branch: "legion/LEGION-208", HeadSHA: headOne, Base: "main"})
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: "review-claim", Decision: &decision})
			applyRefusingNothing(t, pool, mergingEngine(), tc.facts...)
			got := reviewerRow(t, pool).Decision
			if got == nil || got.Head != headOne || got.ReviewID != decision.ReviewID || (got.EndedReason == "") != tc.stands {
				t.Fatalf("approval record = %+v, want review %d of %s, ended=%t", got, decision.ReviewID, headOne, !tc.stands)
			}
			if pr := recordedPR(t, pool, "LEGION-208"); pr.ReviewDecision != nil {
				t.Fatalf("the own pull request holds an approval of its own, %+v: the reviewer row is its one record", pr.ReviewDecision)
			}
			if got := issuePhase(t, pool); got != phase.Merging {
				t.Fatalf("task is in %s, want merging: the work did not change", got)
			}
		})
	}
}

// An approval that ends while the task waits at its merge with no change of the work (a dismissal,
// a change of the base branch) ends in place: it holds the merge (the merger is told no approval
// stands), moves nothing back, and makes the round stuck, so the owner is told, once for each head
// and cause: the same end applied again tells nobody. A later approval given outside a run of the
// review step brings nothing back (R27's "A review at the merge"). An end that changes the work, a
// request for changes here, returns the task to the step of its type, so that step and the steps
// after it run again before the merge.
func TestAnApprovalThatEndsAtTheMergeHoldsItAndTellsTheOwnerOnce(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Merging, Generation: 1, Status: "retro", Rank: "U"}, phase.Merging)
	decision := record.ReviewDecision{State: "approved", Head: headOne, Base: "main", ReviewID: 11}
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", HeadSHA: headOne, Base: "main"})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: "review-claim", Decision: &decision})
	engine := mergingEngine()
	owner := func() int {
		n := 0
		for _, notice := range reviewStuckNotices(t, pool) {
			if strings.Contains(notice.Reason, "the work did not change, so nothing moves back") {
				n++
			}
		}
		return n
	}
	held := func(when string) {
		t.Helper()
		if got := issuePhase(t, pool); got != phase.Merging {
			t.Fatalf("%s the task is in %s, want merging: the work did not change", when, got)
		}
		if got := reviewerRow(t, pool).Decision; got == nil || got.EndedReason == "" {
			t.Fatalf("%s the approval is %+v, want it ended in place", when, got)
		}
	}

	applyRefusingNothing(t, pool, engine, intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 11, State: "dismissed"})
	held("after the dismissal")
	if got := owner(); got != 1 {
		t.Fatalf("after the dismissal the owner was told %d times, want once", got)
	}
	// A synchronize of the same head judges the ended approval again (revalidateApproval): the
	// same head and cause tell nobody again.
	applyRefusingNothing(t, pool, engine, intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208",
		HeadSHA: headOne, Base: "main"})
	if got := owner(); got != 1 {
		t.Fatalf("after the same end judged again the owner was told %d times, want once", got)
	}

	// A person with write access gives the later reviews: no reviewer session needs to be recorded
	// for them to decide, as a review-App review's would.
	applyRefusingNothing(t, pool, engine, intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 14, State: "approved",
		CommitID: headOne, HeadSHA: headOne, Author: "octocat", AuthorCanWrite: true, Body: "ship it"})
	held("after an approval outside a review run")

	applyRefusingNothing(t, pool, engine, intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 15, State: "changes_requested",
		CommitID: headOne, HeadSHA: headOne, Author: "octocat", AuthorCanWrite: true, Body: "not yet"})
	if got := issuePhase(t, pool); got != phase.Implementing {
		t.Fatalf("after a request for changes the task is in %s, want implementing: the work changed", got)
	}
}

// An entry into reviewing starts a round with no approval on the reviewer row. The earlier
// round's ended approval left on the own pull request by an earlier release is no record of this
// round, so a base change or a dismissal of that review in the new round writes nothing from it.
func TestAnEarlierRoundsApprovalIsNotRevivedInTheNextRound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		fact intake.Fact
	}{
		{name: "a dismissal", fact: intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 11, State: "dismissed"}},
		{name: "a base change", fact: intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, HeadSHA: headTwo, Base: "release"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Reviewing, Generation: 1, Status: "in_review", Rank: "U"}, phase.Reviewing)
			earlier := record.ReviewDecision{State: "approved", Head: headOne, Base: "main", ReviewID: 11, EndedReason: "the head is not approved"}
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
				Branch: "legion/LEGION-208", HeadSHA: headTwo, Base: "main", ReviewDecision: &earlier})
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: "review-claim"})
			applyRefusingNothing(t, pool, mergingEngine(), tc.fact)
			if got := reviewerRow(t, pool).Decision; got != nil {
				t.Fatalf("reviewer row after %s = %+v, want no approval: the round has none", tc.name, got)
			}
		})
	}
}

func TestASharedHeadApprovalRecordsEachPullRequestsOwnBase(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReview(t, pool, "green")
	own := recordedPR(t, pool, "LEGION-208")
	own.Base = "main"
	seedPR(t, pool, own)
	other := own
	other.Number, other.Base, other.Branch = 43, "release", "contrib/shared-head"
	seedPR(t, pool, other)
	engine := mergingEngine()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		pulls := roundPulls{own: &own, others: []record.PullRequest{other}}
		if _, err := engine.decideEach(context.Background(), tx, &pulls, own,
			record.ReviewDecision{State: "approved", Head: own.HeadSHA, Base: "main", ReviewID: 11}); err != nil {
			return err
		}
		stored, err := engine.store.PullRequestByNumber(context.Background(), tx, other.Repo, other.Number)
		if err != nil {
			return err
		}
		if stored == nil || stored.ReviewDecision == nil {
			t.Fatal("the shared head's other pull request has no approval")
		}
		if stored.ReviewDecision.Base != "release" {
			t.Fatalf("the shared approval records base %q, want the other pull request's own base release", stored.ReviewDecision.Base)
		}
		return nil
	})
}

// A linked pull request's review of the head the own pull request shares decides the own one too,
// but decideEach writes the own pull request nothing: its one live record is the reviewer row,
// which review writes with the own pull request's base.
func TestALinkedSharedHeadReviewDecidesTheOwnWithoutASecondRecord(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReview(t, pool, "green")
	own := recordedPR(t, pool, "LEGION-208")
	own.Base = "main"
	seedPR(t, pool, own)
	other := own
	other.Number, other.Base, other.Branch = 43, "release", "contrib/shared-head"
	other.ReviewDecision = &record.ReviewDecision{State: "approved", Head: other.HeadSHA, Base: "release", ReviewID: 11}
	seedPR(t, pool, other)
	engine := mergingEngine()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		pulls := roundPulls{own: &own, others: []record.PullRequest{other}}
		ownDecided, err := engine.decideEach(context.Background(), tx, &pulls, other, *other.ReviewDecision)
		if err != nil {
			return err
		}
		if !ownDecided {
			t.Fatal("a review of the shared head did not decide the own pull request")
		}
		stored, err := engine.store.PullRequestByNumber(context.Background(), tx, own.Repo, own.Number)
		if err != nil {
			return err
		}
		if stored == nil || stored.ReviewDecision != nil {
			t.Fatalf("the own pull request = %+v, want it recorded with no approval of its own: the reviewer row is its one record", stored)
		}
		return nil
	})
}

func TestAReadyLinkedPullRequestKeepsOnlyItsOwnApproval(t *testing.T) {
	t.Parallel()
	for _, approved := range []bool{false, true} {
		name := "no linked approval"
		if approved {
			name = "the linked approval waits on its comparison"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer,
				Claim: seededClaim(t, claim.RoleReviewer), Entry: 1,
				Decision: &record.ReviewDecision{State: "approved", Head: conflictHead, Base: "main"}})
			linked := recordedPR(t, pool, "LEGION-208")
			linked.Number, linked.Branch, linked.Linked, linked.Draft = 43, "contrib/linked", true, true
			linked.HeadSHA, linked.ReviewDecision = forwardHead, nil
			if approved {
				linked.ReviewDecision = &record.ReviewDecision{State: "approved", Head: headEarlier, Base: "main", ReviewID: 12}
				linked.ForwardRead = &record.ForwardRead{ForwardMergeRead: record.ForwardMergeRead{
					ID: "linked-read", Generation: 1, Task: linked.Task, Repo: linked.Repo, Number: linked.Number,
					BaseBranch: "main", From: headEarlier, Head: forwardHead}}
			}
			seedPR(t, pool, linked)
			applyRefusingNothing(t, pool, readsAfter(0), linkEvent(t, pool, linked.Issue, "", 1,
				intake.PullRequestLink{Repo: linked.Repo, Number: linked.Number}))
			seedRecord(t, pool, func(tx pgx.Tx) error {
				_, err := record.NewStore().SetPullRequestDraft(t.Context(), tx, linked.Repo, linked.Number, true, firstConflictRead, firstConflictRead)
				return err
			})
			applyRefusingNothing(t, pool, readsAfter(time.Minute), intake.PullRequestDraft{
				Repo: linked.Repo, Number: linked.Number, HeadSHA: linked.HeadSHA, Draft: false, UpdatedAt: firstConflictRead.Add(time.Minute)})
			got := storedPullRequest(t, pool, linked.Repo, linked.Number)
			if got == nil || got.Draft {
				t.Fatalf("ready linked pull request = %+v, want recorded ready", got)
			}
			if approved {
				if decision := got.ReviewDecision; decision == nil || decision.Head != headEarlier ||
					decision.ReviewID != 12 || decision.EndedReason != "" || decision.MergeHold != forwardHead {
					t.Fatalf("linked approval = %+v, want its own approval pending at %s", decision, forwardHead)
				}
			} else if got.ReviewDecision != nil {
				t.Fatalf("linked pull request inherited another approval: %+v", got.ReviewDecision)
			}
			if got := issuePhase(t, pool); got != phase.Merging {
				t.Fatalf("ready linked pull request moved the task to %s, want merging", got)
			}
		})
	}
}
