package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// C reviews A; C's reviewer completed with a verdict, and C's own pull request merged as the
// issue's work. A's is open. A maintainer requests changes on C's own pull request. The spec's work
// on main: a fail given after the task's own pull request merged to main returns nothing, and the
// step's agent is told once that the work is on main (the core's branch, core/workflow's
// rejectedAttestation and rejectionTell). So A is not returned and no fail of it is written, C
// neither waits for an attestation nor moves, its reviewer's row keeps its completion and verdict
// and holds the request for changes, and C's reviewer is told once, under the core's told record,
// that the failure of its pull request at the decision's head is main's. A second request for
// changes tells nothing more. With C's own pull request open, the control, A goes back to its
// implementation, C waits for its attestation, and nothing is told.
//
// The faults it catches are the rejoin, which sends A back and moves C to its join; the plain wait,
// which leaves C waiting for an attestation at the passed head "" that nothing will end; and a tell
// that names another pull request or head, or comes each time a rejection comes.
func TestARejectionOfAnAttesterWhoseOwnWorkIsOnMainReturnsNothing(t *testing.T) {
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
			seeded := reviewerRowOf(t, f.pool, f.issue.Key, "c")
			seeded.CompletedAt, seeded.Verdict = stepClock, "pass"
			seedPhase(t, f.pool, seeded)
			if row := reviewerRowOf(t, f.pool, f.issue.Key, "c"); !row.CompletedAt.Equal(stepClock) || row.Verdict != "pass" {
				t.Fatalf("premise: C's reviewer's row = completed %v, verdict %q; want completed at %v, verdict pass", row.CompletedAt, row.Verdict, stepClock)
			}
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)
			rejection := func(body string) intake.PullRequestReview {
				return intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, State: "changes_requested",
					CommitID: "head-c", HeadSHA: "head-c", Author: "maintainer", AuthorCanWrite: true, Body: body}
			}
			apply := applyFactsRaw(t, f.pool, f.engine)
			mustTake(t, "the rejection of A", apply("rejection", rejection("A fails.")))
			tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
			a, c := tasks["a"], tasks["c"]
			told := ownOnMainTells(t, f)
			if !merged {
				if a.State != record.TaskRunning || a.Counts.Pass != 1 || c.StepWait != record.StepWaitAttestation || len(told) != 0 {
					t.Fatalf("its own pull request open, after the rejection A = %+v, C waits %q, told %q; want A sent back, one pass counted, "+
						"C waiting for its attestation, nothing told", a, c.StepWait, told)
				}
				return
			}
			if a.State != record.TaskPassed || a.Place != before["a"].Place || a.Counts.Pass != before["a"].Counts.Pass {
				t.Fatalf("A after the rejection = state %s, place %+v, pass %d; want it as it was: passed at %+v, pass %d",
					a.State, a.Place, a.Counts.Pass, before["a"].Place, before["a"].Counts.Pass)
			}
			if fails := failsOf(t, f, "a", "c"); fails != 0 {
				t.Fatalf("the rejection wrote %d fails of A by C, want none", fails)
			}
			if c.StepWait != before["c"].StepWait || c.State != record.TaskRunning || c.Place != before["c"].Place ||
				c.JoinAttempt != before["c"].JoinAttempt || c.Counts.Pass != before["c"].Counts.Pass {
				t.Fatalf("C after the rejection waits %q (was %q), state %s, place %+v (was %+v), join attempt %d (was %d), pass %d (was %d); "+
					"want it as it was, waiting for no attestation", c.StepWait, before["c"].StepWait, c.State, c.Place, before["c"].Place,
					c.JoinAttempt, before["c"].JoinAttempt, c.Counts.Pass, before["c"].Counts.Pass)
			}
			if again := pullRequestsOf(t, f.pool, f.issue.Key)[pr.Number]; again.State != record.PullRequestMerged {
				t.Fatalf("C's own pull request after the rejection = %+v, want it still merged", again)
			}
			row := reviewerRowOf(t, f.pool, f.issue.Key, "c")
			if !row.CompletedAt.Equal(stepClock) || row.Verdict != "pass" || row.Decision == nil || row.Decision.State != "changes_requested" {
				t.Fatalf("C's reviewer's row after the rejection = completed %v, verdict %q, decision %s; want its completion at %v and its "+
					"verdict pass kept, and the request for changes", row.CompletedAt, row.Verdict, joinWaitDecision(row), stepClock)
			}
			if len(told) != 1 || !strings.Contains(told[0], "task c's pull request at head head-c") || !strings.Contains(told[0], "Nothing was sent back") {
				t.Fatalf("C's reviewer was told %q; want once that the failure of task c's pull request at head head-c is main's, nothing sent back", told)
			}
			prefix := fmt.Sprintf("%s:%d:c:", f.issue.Key, f.issue.Generation)
			if keys := processedKeys(t, f, "attestation-failure-on-main", prefix); len(keys) != 1 ||
				!strings.HasSuffix(keys[0], ":task c's pull request:head-c") || strings.Count(keys[0], ":") != 6 {
				t.Fatalf("the told records = %q, want one, the core's: %s<entry>:<join attempt>:task c's pull request:head-c", keys, prefix)
			}
			apply("rejection-2", rejection("A still fails."))
			if again := ownOnMainTells(t, f); len(again) != 1 {
				t.Fatalf("after a second request for changes C's reviewer was told %q, want once", again)
			}
			if c2 := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c2.StepWait != before["c"].StepWait || c2.JoinAttempt != before["c"].JoinAttempt {
				t.Fatalf("C after a second request for changes waits %q at join attempt %d; want it as it was", c2.StepWait, c2.JoinAttempt)
			}
		})
	}
}

// C implements, and its reviewer reviews it; C merges, so it works the pull request the issue links
// (worksLinks). C's own pull request merged as the issue's work. A maintainer requests changes on
// the linked pull request. The spec's work on main: the fail returns nothing, whatever pull request
// the review rejected, as the core refuses a rejection of a task on main before it reads anything
// (core/workflow's rejectedAttestation). So C stays at its reviewer, no pass counted, and its reviewer
// is told once that the failure is main's, of the linked pull request at the head the review read.
// With C's own pull request open, the control, the rejection of the linked pull request is of other
// work and sends C back to its implementer, its pass counted, and nothing is told.
//
// The fault it catches is the rejection of a linked pull request applied to an implementing task
// whatever its own pull request, which sends merged work back.
func TestALinkedRejectionReturnsNoImplementingTaskWhoseOwnWorkIsOnMain(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{true, false} {
		name := "its own pull request merged"
		if !merged {
			name = "its own pull request open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "c", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-c", "rev-c"}, state: record.TaskRunning, place: stepPlace(2)})
			apply := applyFactsRaw(t, f.pool, f.engine)
			linkDeploy(t, f.pool, apply, f.issue.Key, "", 2, "fix/deploy")
			pr := f.pulls["c"]
			if merged {
				pr.State = record.PullRequestMerged
				seedPR(t, f.pool, pr)
			}
			// C's implementer passed at the pull request's head, so its reviewer's report has a recorded input.
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "c", pr.HeadSHA)
			})
			deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleReviewer)
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			rejectLinked := intake.PullRequestReview{Repo: deployLink.Repo, Number: deployLink.Number, State: "changes_requested",
				CommitID: "head-6990", HeadSHA: "head-6990", Author: "maintainer", AuthorCanWrite: true, Body: "The deploy fails."}
			mustTake(t, "the request for changes on "+linkedPR, apply("linked-rejection", rejectLinked))
			c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			told := ownOnMainTells(t, f)
			if !merged {
				if c.Place != stepPlace(1) || c.Counts.Pass != before.Counts.Pass+1 || len(told) != 0 {
					t.Fatalf("its own pull request open, after the rejection of %s C = place %+v, pass %d (was %d), told %q; "+
						"want it sent back to its implementer, one pass counted, nothing told", linkedPR, c.Place, c.Counts.Pass, before.Counts.Pass, told)
				}
				return
			}
			if c.Place != before.Place || c.State != before.State || c.StepWait != before.StepWait || c.Counts.Pass != before.Counts.Pass {
				t.Fatalf("C, its own work on main, after the rejection of %s = place %+v (was %+v), state %s (was %s), waits %q (was %q), "+
					"pass %d (was %d); want it as it was", linkedPR, c.Place, before.Place, c.State, before.State, c.StepWait, before.StepWait,
					c.Counts.Pass, before.Counts.Pass)
			}
			if len(told) != 1 || !strings.Contains(told[0], linkedPR+" at head head-6990") || !strings.Contains(told[0], "Nothing was sent back") {
				t.Fatalf("C's reviewer was told %q; want once that the failure of %s at head head-6990 is main's, nothing sent back", told, linkedPR)
			}
		})
	}
}

// On a plan that does not attest, a request for changes on the review of a task whose own pull
// request merged returns nothing too: the spec's work on main holds for any fail given after the
// task's own pull request merged, and the core refuses it on any plan (core/workflow's settleRound
// and rejectedAttestation). So the issue stays in reviewing, no move back is counted, and the
// reviewer is told once that the failure is main's. With the own pull request open, the control,
// the request sends the work back to implementing and tells nothing.
//
// The fault it catches is the own-merge refusal read only on a plan that attests.
func TestARejectionOfATaskWhoseOwnWorkIsOnMainReturnsNothingOnAPlanThatDoesNotAttest(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{true, false} {
		name := "its own pull request merged"
		if !merged {
			name = "its own pull request open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := workBackEngine()
			seedWorkBackIssue(t, pool, headOne)
			if merged {
				seedPR(t, pool, record.PullRequest{State: record.PullRequestMerged, Issue: "LEGION-208", Repo: "sjawhar/legion",
					Number: 42, Branch: "legion/LEGION-208", HeadSHA: headOne})
			}
			reviewerRequestsChanges(t, pool, engine, "1", headOne)
			var told []string
			for _, message := range attestationMessages(t, pool, "LEGION-208") {
				if strings.Contains(message.Body, "the failure is main's") {
					told = append(told, message.Body)
				}
			}
			got, moves := issuePhase(t, pool), backwardMoves(t, pool)
			if !merged {
				if got != phase.Implementing || moves["reviewing-implementing"] != 1 || len(told) != 0 {
					t.Fatalf("its own pull request open, after the request for changes the issue is in %s, moves back %v, told %q; "+
						"want it in implementing, one reviewing-implementing move, nothing told", got, moves, told)
				}
				return
			}
			if got != phase.Reviewing || len(moves) != 0 || len(told) != 1 ||
				!strings.Contains(told[0], "pull request at head "+headOne) || !strings.Contains(told[0], "Nothing was sent back") {
				t.Fatalf("its own pull request merged, after the request for changes the issue is in %s, moves back %v, told %q; "+
					"want it in reviewing, no move back, the reviewer told once that the failure at head %s is main's", got, moves, told, headOne)
			}
		})
	}
}

// The same request for changes, on a plan that does not attest, where the reviewer's run names no
// pull request: the task's own read (scopePullRequestRow) answers none, and the round takes the
// reviewed pull request, the task's own, in its place (roundPullsAt). The refusal reads that one
// pull request, the round's own, in settleReview's guard and in rejectedAttestation alike, so with
// it merged the issue stays in reviewing, no move back is counted, and the reviewer is told once.
// With it open, the control, the work goes back to implementing and nothing is told.
//
// The fault it catches is the check reading a second row that the guard does not: the run's,
// which names none, so the merged task is sent back.
func TestARejectionReadsTheRoundsOwnPullRequestWhereTheReviewersRunNamesNone(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{true, false} {
		name := "its own pull request merged"
		if !merged {
			name = "its own pull request open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := workBackEngine()
			seedWorkBackIssue(t, pool, headOne)
			if merged {
				seedPR(t, pool, record.PullRequest{State: record.PullRequestMerged, Issue: "LEGION-208", Repo: "sjawhar/legion",
					Number: 42, Branch: "legion/LEGION-208", HeadSHA: headOne})
			}
			standsIn(t, pool, phase.Reviewing, "needs_review")
			place := tasksOf(t, pool, engine, "LEGION-208")[defaultTask].Place
			seedRunAt(t, pool, "LEGION-208", 1, record.StepPlace{Task: defaultTask, Kind: record.PlaceStep, Place: place.Position},
				reviewClaim, record.RunEntry{Entry: 1}, stepClock, true)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, HandoffCommit: "review-1"})
			pr := recordedPR(t, pool, "LEGION-208")
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				s, ok, err := engine.issueOfPullRequest(ctx, tx, pr)
				if err != nil || !ok {
					return fmt.Errorf("premise: the scope of the pull request: ok %v, %v", ok, err)
				}
				own, err := engine.scopePullRequestRow(ctx, tx, s)
				if err == nil && own != nil {
					err = fmt.Errorf("premise: the task's own read answers %s#%d, want none: the reviewer's run names no pull request", own.Repo, own.Number)
				}
				return err
			})
			reviewAppRequestsChanges(t, pool, engine, "1", headOne)
			var told []string
			for _, message := range attestationMessages(t, pool, "LEGION-208") {
				if strings.Contains(message.Body, "the failure is main's") {
					told = append(told, message.Body)
				}
			}
			got, moves := issuePhase(t, pool), backwardMoves(t, pool)
			if !merged {
				if got != phase.Implementing || moves["reviewing-implementing"] != 1 || len(told) != 0 {
					t.Fatalf("its own pull request open, after the request for changes the issue is in %s, moves back %v, told %q; "+
						"want it in implementing, one reviewing-implementing move, nothing told", got, moves, told)
				}
				return
			}
			if got != phase.Reviewing || len(moves) != 0 || len(told) != 1 || !strings.Contains(told[0], "Nothing was sent back") {
				t.Fatalf("its own pull request merged, after the request for changes the issue is in %s, moves back %v, told %q; "+
					"want it in reviewing, no move back, the reviewer told once that the failure is main's", got, moves, told)
			}
		})
	}
}

// A run with no plan rows is its issue (noPlanScope), whose scope holds no plan. rejectedAttestation
// on it, with the round's own pull request merged, answers false and tells the reviewer once; with
// it open, it answers true: applied as before, reading no plan. Neither panics on the nil plan.
// Engine.review reaches such a scope through pullRequestScope (a generation not started, parked at
// done, or closing with no plan rows of its own), but its round is not open there, since no step
// of it runs, so settleReview's rejection does not reach this call; the call is made directly.
func TestARejectionOnARunWithNoPlanRowsReadsTheRoundsOwnPullRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := workBackEngine()
	seedWorkBackIssue(t, pool, headOne)
	row := record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, HandoffCommit: "review-1",
		Decision: &record.ReviewDecision{State: "changes_requested", Head: headOne}}
	seedPhase(t, pool, row)
	merged := record.PullRequest{State: record.PullRequestMerged, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", HeadSHA: headOne}
	open := merged
	open.State = record.PullRequestOpen
	var whenMerged, whenOpen bool
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, "LEGION-208")
		if err != nil || issue == nil {
			return fmt.Errorf("premise: the issue: %v", err)
		}
		s := noPlanScope(*issue)
		if s.plan != nil {
			return fmt.Errorf("premise: noPlanScope holds a plan")
		}
		if whenMerged, err = engine.rejectedAttestation(ctx, tx, s, row, &merged, nil); err != nil {
			return err
		}
		whenOpen, err = engine.rejectedAttestation(ctx, tx, s, row, &open, nil)
		return err
	})
	var told []string
	for _, message := range attestationMessages(t, pool, "LEGION-208") {
		if strings.Contains(message.Body, "the failure is main's") {
			told = append(told, message.Body)
		}
	}
	if whenMerged || !whenOpen || len(told) != 1 {
		t.Fatalf("on a run with no plan rows rejectedAttestation answered %v with the own pull request merged and %v with it open, "+
			"told %q; want false and true, told once", whenMerged, whenOpen, told)
	}
}

// ownOnMainTells is the bodies of the prompts to C's reviewer (agent rev-c) that say the failure is
// main's.
func ownOnMainTells(t *testing.T, f *attestationFixture) []string {
	t.Helper()
	var bodies []string
	for _, message := range attestationMessages(t, f.pool, f.issue.Key) {
		if message.Claim == agentClaim(t, f.issue.Key, "rev-c") && strings.Contains(message.Body, "the failure is main's") {
			bodies = append(bodies, message.Body)
		}
	}
	return bodies
}

// failsOf counts the fails of task by attester the record holds on the fixture's issue.
func failsOf(t *testing.T, f *attestationFixture, task, attester string) int {
	t.Helper()
	fails := 0
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		evidence, err := f.engine.store.Attestations(t.Context(), tx, f.issue.Key, f.issue.Generation)
		for _, a := range evidence {
			if a.Task == task && a.Attester == attester && a.Verdict == "fail" {
				fails++
			}
		}
		return err
	})
	return fails
}

// processedKeys is the event ids of the marks of source under prefix, in order (record.ProcessedUnder).
func processedKeys(t *testing.T, f *attestationFixture, source, prefix string) []string {
	t.Helper()
	var keys []string
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		var err error
		keys, err = record.ProcessedUnder(t.Context(), tx, source, prefix)
		return err
	})
	return keys
}
