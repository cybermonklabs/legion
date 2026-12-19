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
// inputs' corrected work (LEGION 2026-12-19 01:28:29Z, the rejoin form of 2026-12-18 20:16Z): its
// step waits for its join at the next attempt, one pass counted, at its first attesting place, its
// own pull request still merged. The rejoin enters that step, so it clears its round as the core's
// rejoin does (core/workflow clearRejoinedRound, LEGION 2026-12-19 11:30:16Z): C's reviewer's row
// keeps its claim, its completion's time and verdict and its review history, and holds no decision,
// so the request for changes from before the rejoin decides no round of the new join. With C's own
// pull request open, C waits for its attestation, as before, and its reviewer's row holds the
// request for changes: the control that the rejection writes the decision the rejoin clears.
//
// The faults it catches are the plain wait: C, on main, waiting for an attestation at the passed
// head "" that nothing will ever end (the route ProgressProof's heads invariant found); and the
// rejoin that keeps the round it enters, whose request for changes rejects the new join's report
// again (the copy's Faults/EngineRejoinKeepsRound.lean).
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
