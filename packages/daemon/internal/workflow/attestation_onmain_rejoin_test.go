package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// C reviews A, and C's own pull request merged as the issue's work; A's is open. A maintainer
// requests changes on C's review. The failure names A, whose work is not on main, so the rejection
// keeps failing A and A goes back to its implementation. C implements nothing and its own work is on
// main: no report will stand it and no attestation will reach it, so in the same step C rejoins its
// inputs' corrected work: its step waits for its join at the next attempt, one pass counted, at its
// first attesting place, its own pull request still merged. The rejoin enters that step, so it
// clears its round as the core's rejoin does (core/workflow clearRejoinedRound): C's reviewer's row
// keeps its claim, its completion's time and verdict and its review history, and holds no decision,
// so the request for changes from before the rejoin decides no round of the new join. With C's own
// pull request open, C waits for its attestation, as before, and its reviewer's row holds the
// request for changes: the control that the rejection writes the decision the rejoin clears.
//
// The faults it catches are the plain wait: C, on main, waiting for an attestation at the passed
// head "" that nothing will ever end; and the rejoin that keeps the round it enters, whose request
// for changes rejects the new join's report again (the copy's Faults/EngineRejoinKeepsRound.lean).
func TestARejectionRejoinsAnAttesterWhoseOwnWorkIsOnMain(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{true, false} {
		name := "its own pull request merged"
		if !merged {
			name = "its own pull request open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
			pr := f.pulls["c"]
			if merged {
				pr.State = record.PullRequestMerged
				seedPR(t, f.pool, pr)
			}
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			beforeRow := reviewerRowOf(t, f.pool, f.issue.Key, "c")
			rejection := intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, State: "changes_requested",
				CommitID: "head-c", HeadSHA: "head-c", Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}
			mustTake(t, "the rejection of A", applyFactsRaw(t, f.pool, f.engine)("rejection", rejection))
			tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
			if a := tasks["a"]; a.State != record.TaskRunning || a.Place != stepPlace(1) || a.Counts.Pass != 1 {
				t.Fatalf("A after the rejection = %+v, want it failed and sent back to its implementation, one pass counted", a)
			}
			c := tasks["c"]
			row := reviewerRowOf(t, f.pool, f.issue.Key, "c")
			if !merged {
				if c.StepWait != record.StepWaitAttestation {
					t.Fatalf("C, its own pull request open, after the rejection = %+v, want it waiting for its attestation", c)
				}
				if row.Decision == nil || row.Decision.State != "changes_requested" {
					t.Fatalf("C's reviewer's row, its own pull request open, after the rejection holds %s, want the request for changes",
						joinWaitDecision(row))
				}
				return
			}
			if c.StepWait != record.StepWaitJoin || c.JoinAttempt != before.JoinAttempt+1 || c.Counts.Pass != before.Counts.Pass+1 ||
				c.Place != stepPlace(1) || c.State != record.TaskRunning {
				t.Fatalf("C, its own work on main, after the rejection waits %q at join attempt %d (was %d), pass %d (was %d), place %+v, state %s, passed head %q; "+
					"want it rejoined: waiting for its join at the next attempt, one pass counted, running at its first attesting place",
					c.StepWait, c.JoinAttempt, before.JoinAttempt, c.Counts.Pass, before.Counts.Pass, c.Place, c.State, c.PassedHead)
			}
			if again := pullRequestsOf(t, f.pool, f.issue.Key)[pr.Number]; again.State != record.PullRequestMerged {
				t.Fatalf("C's own pull request after the rejoin = %+v, want it still merged", again)
			}
			if row.Decision != nil || row.HandoffCommit != "" || row.HandoffRecord != "" || row.Claim != beforeRow.Claim ||
				row.Verdict != beforeRow.Verdict || !row.CompletedAt.Equal(beforeRow.CompletedAt) ||
				row.ReviewedHead != beforeRow.ReviewedHead || len(row.Reviews) != len(beforeRow.Reviews) {
				t.Fatalf("C's reviewer's row after the rejoin = decision %s, commit %q, record %q, claim %q (was %q), verdict %q (was %q), "+
					"completed %v (was %v), reviewed head %q (was %q), %d reviews (was %d); want its round cleared: no decision, no report, "+
					"its claim, completion and review history kept",
					joinWaitDecision(row), row.HandoffCommit, row.HandoffRecord, row.Claim, beforeRow.Claim, row.Verdict, beforeRow.Verdict,
					row.CompletedAt, beforeRow.CompletedAt, row.ReviewedHead, beforeRow.ReviewedHead, len(row.Reviews), len(beforeRow.Reviews))
			}
		})
	}
}

// The two parts of the rejoin's clear that the rejoin above does not reach (clearRejoinedRound). C
// reviews A and works the pull request the issue links, since C merges (worksLinks); C's own pull
// request merged as the issue's work.
//
// A linked pull request's decision: a maintainer requested changes on the linked pull request, which
// on its own applies nothing (C's row holds no decision to read the failure at), then on C's own
// pull request. The rejoin that request makes clears the linked decision too, so it rejects no round
// of the new join. The fault: a rejoin that keeps the linked decisions.
//
// A person's approval on a kept completion: C's reviewer's row holds a completion and no report, as
// an earlier rejoin leaves it, and a person's approval of C's own pull request at C's joined head.
// A maintainer's request for changes on the linked pull request fails A at that head and rejoins C.
// The person's approval stays on the row, so it passes C once its reviewer reports on the new join;
// the linked decision is cleared. The fault: a rejoin that clears that approval.
func TestARejoinClearsTheLinkedDecisionsAndKeepsAPersonsApproval(t *testing.T) {
	t.Parallel()
	rejectLinked := intake.PullRequestReview{Repo: deployLink.Repo, Number: deployLink.Number, State: "changes_requested",
		CommitID: "head-6990", HeadSHA: "head-6990", Author: "maintainer", AuthorCanWrite: true, Body: "The deploy fails."}
	setUp := func(t *testing.T) (*attestationFixture, func(string, intake.Fact) intake.Result) {
		t.Helper()
		f := newAttestationFixture(t,
			planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
			planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
		apply := applyFactsRaw(t, f.pool, f.engine)
		linkDeploy(t, f.pool, apply, f.issue.Key, "", 2, "fix/deploy")
		pr := f.pulls["c"]
		pr.State = record.PullRequestMerged
		seedPR(t, f.pool, pr)
		return f, apply
	}
	rejoined := func(t *testing.T, f *attestationFixture, before record.PlanTask) {
		t.Helper()
		tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
		if a := tasks["a"]; a.State != record.TaskRunning || a.Place != stepPlace(1) || a.Counts.Pass != 1 {
			t.Fatalf("A after the rejection = %+v, want it failed and sent back to its implementation, one pass counted", a)
		}
		if c := tasks["c"]; c.StepWait != record.StepWaitJoin || c.JoinAttempt != before.JoinAttempt+1 || c.State != record.TaskRunning {
			t.Fatalf("C after the rejection waits %q at join attempt %d (was %d), state %s; want it rejoined",
				c.StepWait, c.JoinAttempt, before.JoinAttempt, c.State)
		}
		if linked := storedPullRequest(t, f.pool, deployLink.Repo, deployLink.Number); linked == nil || linked.ReviewDecision != nil {
			t.Fatalf("%s after the rejoin = %+v, want it to hold no decision", linkedPR, linked)
		}
	}
	t.Run("a linked pull request's decision", func(t *testing.T) {
		t.Parallel()
		f, apply := setUp(t)
		before := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
		mustTake(t, "the request for changes on "+linkedPR, apply("linked-rejection", rejectLinked))
		if linked := storedPullRequest(t, f.pool, deployLink.Repo, deployLink.Number); linked == nil || linked.ReviewDecision == nil ||
			linked.ReviewDecision.State != "changes_requested" {
			t.Fatalf("premise: %s after its rejection = %+v, want it to hold the request for changes", linkedPR, linked)
		}
		if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.StepWait != before.StepWait || c.JoinAttempt != before.JoinAttempt {
			t.Fatalf("premise: C after the rejection of %s alone = %+v, want it as it was", linkedPR, c)
		}
		pr := f.pulls["c"]
		own := intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, State: "changes_requested",
			CommitID: "head-c", HeadSHA: "head-c", Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}
		mustTake(t, "the rejection of A", apply("rejection", own))
		rejoined(t, f, before)
	})
	t.Run("a person's approval on a kept completion", func(t *testing.T) {
		t.Parallel()
		f, apply := setUp(t)
		row := reviewerRowOf(t, f.pool, f.issue.Key, "c")
		row.Issue, row.Role, row.StepTask, row.StepPlace = f.issue.Key, claim.RoleReviewer, "c", 1
		row.CompletedAt = stepClock
		row.HandoffCommit, row.HandoffRecord = "", ""
		row.Decision = &record.ReviewDecision{State: "approved", Head: "head-c", Person: true}
		seedPhase(t, f.pool, row)
		before := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
		mustTake(t, "the request for changes on "+linkedPR, apply("linked-rejection", rejectLinked))
		rejoined(t, f, before)
		if got := reviewerRowOf(t, f.pool, f.issue.Key, "c"); got.Decision == nil || got.Decision.State != "approved" ||
			!got.Decision.Person || got.Decision.Head != "head-c" || !got.CompletedAt.Equal(stepClock) {
			t.Fatalf("C's reviewer's row after the rejoin = decision %s, completed %v; want the person's approval at head-c kept, "+
				"and the completion", joinWaitDecision(got), got.CompletedAt)
		}
	})
}
