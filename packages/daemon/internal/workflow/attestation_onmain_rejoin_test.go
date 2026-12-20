package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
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
// so the request for changes from before the rejoin decides no round of the new join. The join keeps
// the rejoin's own start, as the core's carry of its join keeps it (corerun/workflowcore Core.join):
// moved back from C's review, with the core's rejoin reason, also where C's row kept the start of
// its first join. With C's own pull request open, C waits for its attestation, as before, and its
// reviewer's row holds the request for changes: the control that the rejection writes the decision
// the rejoin clears.
//
// The faults it catches are the plain wait: C, on main, waiting for an attestation at the passed
// head "" that nothing will ever end; the rejoin that keeps the round it enters, whose request for
// changes rejects the new join's report again (the copy's Faults/EngineRejoinKeepsRound.lean); and
// the join that keeps the start the row holds, none or the first start's.
func TestARejectionRejoinsAnAttesterWhoseOwnWorkIsOnMain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		merged, keptFirst bool
	}{
		{name: "its own pull request merged", merged: true},
		{name: "its own pull request merged, its first start kept", merged: true, keptFirst: true},
		{name: "its own pull request open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
			pr := f.pulls["c"]
			if tc.merged {
				pr.State = record.PullRequestMerged
				seedPR(t, f.pool, pr)
			}
			if tc.keptFirst {
				// The start C's first join kept (KeepWaitedStart at a first start's join wait), which the
				// end of that join (SetStepWait with no wait) leaves on the row.
				if _, err := f.pool.Exec(t.Context(), `update plan_tasks set start_first = true, start_reason = 'the first start'
					where issue = $1 and task = 'c'`, f.issue.Key); err != nil {
					t.Fatal(err)
				}
				if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; !c.WaitedStart.StartFirst || c.WaitedStart.StartReason != "the first start" {
					t.Fatalf("premise: C's kept start = %+v, want the first start's", c.WaitedStart)
				}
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
			if !tc.merged {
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
			if w := c.WaitedStart; w.StartFirst || !w.StartMovedBack || w.StepWaitFrom != phase.Reviewing || w.StartReason != coreRejoinReason {
				t.Fatalf("C's kept start after the rejoin = from %q, moved back %v, first %v, reason %q; want the rejoin's own start: "+
					"moved back from reviewing, with the rejoin's reason, no first start", w.StepWaitFrom, w.StartMovedBack, w.StartFirst, w.StartReason)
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

// coreRejoinReason is the core's words for the start after its rejoin's join (core/workflow
// rejoinReason), which the engine's rejoin gives too.
const coreRejoinReason = "Fetch the task branch and read the corrected joined inputs. Keep your own commits; do not reset the branch."

// A second request for changes on C's pull request while C's rejoin still waits for its join, A
// still at its rework from the first: the second rejection returns nothing, and C, which reads its
// inputs' corrected work when its join ends, is not joined again: its wait, pass and join attempt
// stay as the first left them (R24: a return that lands on work still at its rework shares that
// rework). With C's own pull request open, the control, C waits for its attestation after the
// first, and the second changes nothing either.
func TestASecondRejectionWhileTheRejoinWaitsJoinsNoMore(t *testing.T) {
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
			rejection := func(body string) intake.PullRequestReview {
				return intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, State: "changes_requested",
					CommitID: "head-c", HeadSHA: "head-c", Author: "maintainer", AuthorCanWrite: true, Body: body}
			}
			apply := applyFactsRaw(t, f.pool, f.engine)
			mustTake(t, "the first rejection of A", apply("rejection-1", rejection("A fails.")))
			first := tasksOf(t, f.pool, f.engine, f.issue.Key)
			c1, a1 := first["c"], first["a"]
			apply("rejection-2", rejection("A still fails."))
			second := tasksOf(t, f.pool, f.engine, f.issue.Key)
			if c2, a2 := second["c"], second["a"]; c2.StepWait != c1.StepWait || c2.Counts.Pass != c1.Counts.Pass ||
				c2.JoinAttempt != c1.JoinAttempt || a2.Counts.Pass != a1.Counts.Pass {
				t.Fatalf("the second request for changes, A still at its rework, moved C: wait %q -> %q, pass %d -> %d, join attempt %d -> %d "+
					"(A pass %d -> %d); want C as the first left it", c1.StepWait, c2.StepWait, c1.Counts.Pass, c2.Counts.Pass,
					c1.JoinAttempt, c2.JoinAttempt, a1.Counts.Pass, a2.Counts.Pass)
			}
		})
	}
}

// C tests and then reviews A (both steps attest A) and implements nothing; C's own pull request
// merged; C runs at its reviewer. A maintainer requests changes: C rejoins at its first attesting
// step, its tester. The rejoin counts the pass alone, as the core's rejoin does (core/workflow
// rejoinAttester raises Pass; corerun/workflowcore save.go writes counts.Pass): it counts no
// backward pair, so no pair's work-back hook fires.
func TestTheRejoinCountsThePassAlone(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester", "reviewer"}, agents: []claim.Agent{"test-c", "rev-c"}, needs: []string{"a"},
			state: record.TaskRunning, place: stepPlace(2)})
	pr := f.pulls["c"]
	pr.State = record.PullRequestMerged
	seedPR(t, f.pool, pr)
	before := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
	rejection := intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, State: "changes_requested",
		CommitID: "head-c", HeadSHA: "head-c", Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}
	mustTake(t, "the rejection of A", applyFactsRaw(t, f.pool, f.engine)("rejection", rejection))
	c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
	if c.StepWait != record.StepWaitJoin || c.Place != stepPlace(1) || c.Counts.Pass != before.Counts.Pass+1 {
		t.Fatalf("premise: C after the rejection = place %+v, wait %q, pass %d (was %d); want it rejoined at its tester, one pass counted",
			c.Place, c.StepWait, c.Counts.Pass, before.Counts.Pass)
	}
	if len(c.Counts.BackwardMoves) != len(before.Counts.BackwardMoves) {
		t.Fatalf("C's counted pairs after the rejoin = %v (were %v); want the pass alone, as the core's rejoin counts it",
			c.Counts.BackwardMoves, before.Counts.BackwardMoves)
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
