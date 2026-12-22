package workflow

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAReviewFailureDoesNotReturnInputsOfAnAttesterOnMain(t *testing.T) {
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
			key := f.issue.Key
			pr := f.pulls["c"]
			if merged {
				pr.State = record.PullRequestMerged
				seedPR(t, f.pool, pr)
			}
			before := tasksOf(t, f.pool, f.engine, key)
			deliverStart(t, f.pool, key, "c", claim.RoleReviewer)
			report := reviewCompletion(t, f.pool, key, pr.HeadSHA, "fail")
			report.FailedTasks = []string{"a"}
			report.Report = "A fails."
			result := completeRaw(t, f.pool, f.engine, "review-failed-a", report)
			tasks := tasksOf(t, f.pool, f.engine, key)
			a, c := tasks["a"], tasks["c"]
			if !merged {
				mustTake(t, "the failure of an input to C's open pull request", result)
				if a.State != record.TaskRunning || a.Counts.Pass != 1 || c.StepWait != record.StepWaitAttestation {
					t.Fatalf("with C open, A = %+v and C = %+v after the failure; want A sent back once and C waiting for its attestation", a, c)
				}
				return
			}
			mustTake(t, "the failure of C's merged work", result)
			if a.State != record.TaskPassed || a.Place != before["a"].Place || a.Counts.Pass != before["a"].Counts.Pass ||
				c.JoinAttempt != before["c"].JoinAttempt || c.Counts.Pass != before["c"].Counts.Pass {
				t.Fatalf("the completion returned A or C: before = %+v, after = %+v", before, tasks)
			}
			if fails := failsOf(t, f, "a", "c"); fails != 0 {
				t.Fatalf("the review of C's merged work wrote %d failures of A, want none", fails)
			}
			if row := reviewerRowOf(t, f.pool, key, "c"); !row.Completed() || row.HandoffCommit != "head-c" ||
				row.Decision == nil || row.Decision.State != "changes_requested" {
				t.Fatalf("C's completed review did not retain the failure and its head: %+v", row)
			}
			messages := onMainReviewMessages(t, f.pool, key)
			if len(messages) != 1 || messages[0].Role != string(report.Claim) ||
				!strings.Contains(messages[0].Body, "task c's pull request at head head-c") ||
				!strings.Contains(messages[0].Body, "Nothing was sent back") {
				t.Fatalf("after C's merged review the reviewer %s got %+v; want one message naming C's head and explaining why nothing returned", report.Claim, messages)
			}
			if again := pullRequestsOf(t, f.pool, key)[pr.Number]; again.State != record.PullRequestMerged {
				t.Fatalf("C's own pull request after completion = %+v, want it still merged", again)
			}
		})
	}
}

func TestALateLinkedGitHubRejectionDoesNotReturnAnImplementingTask(t *testing.T) {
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
			key := f.issue.Key
			apply := applyFactsRaw(t, f.pool, f.engine)
			linkDeploy(t, f.pool, apply, key, "", 2, "fix/deploy")
			if merged {
				pr := f.pulls["c"]
				pr.State = record.PullRequestMerged
				seedPR(t, f.pool, pr)
			}
			// A completed row from before the cutover is still readable, but no GitHub event can amend it.
			seeded := reviewerRowOf(t, f.pool, key, "c")
			seeded.CompletedAt, seeded.HandoffCommit, seeded.Verdict = stepClock, "head-c", "pass"
			seedPhase(t, f.pool, seeded)
			before := tasksOf(t, f.pool, f.engine, key)["c"]
			rejectLinked := intake.PullRequestReview{Repo: deployLink.Repo, Number: deployLink.Number, State: "changes_requested",
				CommitID: "head-6990", HeadSHA: "head-6990", Author: "maintainer", AuthorCanWrite: true, Body: "The deploy fails."}
			if row := storedPullRequest(t, f.pool, deployLink.Repo, deployLink.Number); row == nil || row.ReviewDecision != nil {
				t.Fatalf("setup: want the linked pull request with no workflow decision, got %+v", row)
			}
			for _, id := range []string{"linked-rejection", "another-linked-rejection"} {
				apply(id, rejectLinked)
				if c := tasksOf(t, f.pool, f.engine, key)["c"]; c.Place != before.Place || c.State != before.State ||
					c.StepWait != before.StepWait || c.Counts.Pass != before.Counts.Pass {
					t.Fatalf("late rejection of %s moved C: before %+v, after %+v", linkedPR, before, c)
				}
				row := reviewerRowOf(t, f.pool, key, "c")
				if !row.CompletedAt.Equal(stepClock) || row.HandoffCommit != "head-c" || row.Verdict != "pass" || row.Decision != nil {
					t.Fatalf("late rejection of %s changed C's completed review row: %+v", linkedPR, row)
				}
				if pr := storedPullRequest(t, f.pool, deployLink.Repo, deployLink.Number); pr == nil || pr.ReviewDecision != nil {
					t.Fatalf("late rejection did not leave %s undecided: %+v", linkedPR, pr)
				}
				if len(startsOfTask(t, f.pool, key, claim.RoleImplementer, "c")) != 0 {
					t.Fatalf("late rejection of %s started C's implementer", linkedPR)
				}
				if messages := onMainReviewMessages(t, f.pool, key); len(messages) != 0 {
					t.Fatalf("late rejection of %s sent a workflow decision: %+v", linkedPR, messages)
				}
				for _, prompt := range attestationMessages(t, f.pool, key) {
					if strings.Contains(prompt.Body, "the failure is main's") {
						t.Fatalf("late rejection of %s sent a failure prompt: %+v", linkedPR, prompt)
					}
				}
			}
		})
	}
}

func TestAReviewFailureDoesNotReturnMergedWorkOnAPlanThatDoesNotAttest(t *testing.T) {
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
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim})
			seedEntry(t, pool, "LEGION-208", claim.RoleReviewer, record.RunEntry{Entry: 1, Task: "Review #42."}, stepClock)
			seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
			report := reviewCompletion(t, pool, "LEGION-208", headOne, "fail")
			report.Report = "The widget fails."
			result := complete(t, pool, engine, "review-failed", report)
			got, moves := issuePhase(t, pool), backwardMoves(t, pool)
			if !merged {
				mustTake(t, "the failure of the open pull request", result)
				if got != phase.Implementing || moves["reviewing-implementing"] != 1 {
					t.Fatalf("with the pull request open the issue is in %s, moves back %v; want implementing and one reviewing-implementing move", got, moves)
				}
				return
			}
			mustTake(t, "the failure of the merged pull request", result)
			messages := onMainReviewMessages(t, pool, "LEGION-208")
			if got != phase.Accepting || len(moves) != 0 || len(messages) != 1 ||
				messages[0].Role != string(report.Claim) || !strings.Contains(messages[0].Body, "at head "+headOne) {
				t.Fatalf("with the pull request merged the issue is in %s, moves back %v, messages %+v; want accepting, no return and one message to %s naming %s",
					got, moves, messages, report.Claim, headOne)
			}
		})
	}
}

// A run with no pull request still has to check the task's work for a merge. The default task, on
// a plan that does not attest, stands in reviewing, and its reviewer's completion fails its own pull
// request #42 while the task's run at its place names no pull request (step_starts pr_repo and
// pr_number null, as a start that read none leaves it). With #42 merged the issue goes to accepting,
// no implementer pass is counted, and the reviewer is told once that nothing was sent back. The
// controls: the run naming #42, merged, ends the same; and the run naming none with #42 open, where
// the work goes back to implementing.
//
// The fault it catches is a check that reads a second row the guard does not: the run's, which
// names none, so the merged work goes back (the deep reviewer's probe, Job daemon-go-h5pcm).
func TestAReviewFailureCannotReturnMergedWorkWhenTheRunNamesNoPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                 string
		runNamesNone, merged bool
	}{
		{name: "the run names no pull request, #42 merged", runNamesNone: true, merged: true},
		{name: "the run names #42, merged (control)", merged: true},
		{name: "the run names no pull request, #42 open (control)", runNamesNone: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "U"},
				phase.Reviewing)
			state := record.PullRequestOpen
			if tc.merged {
				state = record.PullRequestMerged
			}
			seedPR(t, pool, record.PullRequest{State: state, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208",
				Base: "main", HeadSHA: headOne, MergeSHA: "merge", Failing: []string{}, Cancelled: []string{}, CheckRuns: []record.AttemptRun{},
				Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateBlocked})
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: "review-claim"})
			seedEntry(t, pool, "LEGION-208", claim.RoleReviewer, record.RunEntry{Entry: 1, Task: "Review the default task."}, stepClock)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
			seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
			engine := testEngine(config.DesignGateRootIssues, nil)
			task := tasksOf(t, pool, engine, "LEGION-208")["default"]
			var runs int
			if err := pool.QueryRow(t.Context(), `select count(*) from step_starts
				where issue = 'LEGION-208' and generation = 1 and task = 'default' and kind = $1 and place = $2`,
				string(task.Place.Kind), task.Place.Position).Scan(&runs); err != nil {
				t.Fatal(err)
			}
			if runs == 0 {
				t.Fatalf("UNKNOWN: the task's place %+v has no run, so the case cannot make the run name no pull request", task.Place)
			}
			repo, number := any("sjawhar/legion"), any(42)
			if tc.runNamesNone {
				repo, number = nil, nil
			}
			if _, err := pool.Exec(t.Context(), `update step_starts set pr_repo = $3, pr_number = $4
				where issue = 'LEGION-208' and generation = 1 and task = 'default' and kind = $1 and place = $2`,
				string(task.Place.Kind), task.Place.Position, repo, number); err != nil {
				t.Fatal(err)
			}
			report := reviewCompletion(t, pool, "LEGION-208", headOne, "fail")
			report.Report = "The widget fails."
			result := complete(t, pool, engine, "review-failed", report)
			got, pass := issuePhase(t, pool), implementerPass(t, pool)
			if !tc.merged {
				mustTake(t, "the failure of the open pull request on a run naming none", result)
				if got != phase.Implementing || pass != 1 {
					t.Fatalf("with #42 open the issue is in %s with %d implementer passes; want implementing, one pass", got, pass)
				}
				return
			}
			mustTake(t, "the failure of the merged pull request", result)
			messages := onMainReviewMessages(t, pool, "LEGION-208")
			if got != phase.Accepting || pass != 0 || len(messages) != 1 || messages[0].Role != string(report.Claim) ||
				!strings.Contains(messages[0].Body, "Nothing was sent back") {
				t.Fatalf("with #42 merged the issue is in %s with %d implementer passes, messages %+v; want accepting with no return and one message to %s",
					got, pass, messages, report.Claim)
			}
		})
	}
}

func onMainReviewMessages(t *testing.T, pool *pgxpool.Pool, key string) []record.RoleMessage {
	t.Helper()
	var found []record.RoleMessage
	for _, message := range roleMessagesOf(t, pool, key) {
		if strings.Contains(message.Body, "the failure is main's") {
			found = append(found, message)
		}
	}
	return found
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
