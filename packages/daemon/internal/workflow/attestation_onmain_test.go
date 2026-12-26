package workflow

import (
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
			if len(told) != 1 || !strings.Contains(told[0], "task c's pull request at head head-c") || !strings.Contains(told[0], "Nothing was sent back") ||
				!strings.Contains(told[0], "Complete this step with its failure, naming those tasks: Legion records a defect") {
				t.Fatalf("C's reviewer was told %q; want one notice naming the review at head-c, saying the work was not sent back "+
					"and telling it to complete the step with its failure, which records a defect (R7)", told)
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

func TestALinkedRejectionReturnsNoImplementingTaskWhoseOwnWorkIsOnMain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state record.PullRequestState
	}{
		{"its own pull request merged", record.PullRequestMerged},
		{"its own pull request open", record.PullRequestOpen},
		{"its own pull request closed without merging (control)", record.PullRequestClosed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "c", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-c", "rev-c"}, state: record.TaskRunning, place: stepPlace(2)})
			apply := applyFactsRaw(t, f.pool, f.engine)
			linkDeploy(t, f.pool, apply, f.issue.Key, "", 2, "fix/deploy")
			pr := f.pulls["c"]
			if tc.state != record.PullRequestOpen {
				pr.State = tc.state
				seedPR(t, f.pool, pr)
			}
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "c", pr.HeadSHA)
			})
			deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleReviewer)
			key := f.issue.Key
			before := tasksOf(t, f.pool, f.engine, key)["c"]
			rejectLinked := intake.PullRequestReview{Repo: deployLink.Repo, Number: deployLink.Number, ID: 1,
				SubmittedAt: stepClock.Add(time.Minute), State: "changes_requested", CommitID: "head-6990", HeadSHA: "head-6990",
				Author: "maintainer", AuthorCanWrite: true, Body: "The deploy fails."}
			observeTaskReview(t, f.pool, f.engine, key, "c", rejectLinked)
			wantNoOnMainReviewNotice(t, f.pool, key)
			if linked := storedPullRequest(t, f.pool, rejectLinked.Repo, rejectLinked.Number); linked.ReviewDecision != nil {
				t.Fatalf("GitHub wrote a decision on the linked pull request: %+v", linked.ReviewDecision)
			}
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				return f.engine.PutLinkedDecision(t.Context(), tx, rejectLinked.Repo, rejectLinked.Number, retainedOnMainReview(rejectLinked))
			})
			const report = "deploy-review"
			mustTake(t, "C's reviewer report with the retained linked rejection", f.complete("c", claim.RoleReviewer, "rev-c", "", report))
			row := reviewerRowOf(t, f.pool, key, "c")
			if row.Claim != agentClaim(t, key, "rev-c") || row.HandoffRecord != report ||
				row.HandoffCommit != "head-c" || row.HandoffVersion != 1 || row.Decision != nil {
				t.Fatalf("C's reviewer row = %+v, want its report %s at head-c and the rejection only on %s", row, report, linkedPR)
			}
			c := tasksOf(t, f.pool, f.engine, key)["c"]
			told := onMainReviewNotices(t, f.pool, key)
			if tc.state != record.PullRequestMerged {
				if c.Place != stepPlace(1) || c.Counts.Pass != before.Counts.Pass+1 || len(told) != 0 {
					t.Fatalf("its own pull request %s, after the rejection of %s C = place %+v, pass %d (was %d), told %+v; "+
						"want it sent back to its implementer, one pass counted, nothing told", tc.state, linkedPR, c.Place, c.Counts.Pass, before.Counts.Pass, told)
				}
				return
			}
			if c.Place != before.Place || c.State != before.State || c.StepWait != before.StepWait || c.Counts.Pass != before.Counts.Pass {
				t.Fatalf("C, its own work on main, after the rejection of %s = place %+v (was %+v), state %s (was %s), waits %q (was %q), "+
					"pass %d (was %d); want it as it was", linkedPR, c.Place, before.Place, c.State, before.State, c.StepWait, before.StepWait,
					c.Counts.Pass, before.Counts.Pass)
			}
			wantOnMainReviewNotice(t, told, agentClaim(t, key, "rev-c"), linkedPR, "head-6990", "c")
		})
	}
}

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
				if strings.Contains(message.Body, "counts as merged") && !strings.Contains(message.Body, "on main") {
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
				t.Fatalf("after a request for changes to merged work: phase %s, moves back %v, told %q; "+
					"want reviewing, no moves back, and one notice of the review at head %s", got, moves, told, headOne)
			}
		})
	}
}

func TestARequestForChangesOnMergedWorkWhoseRunNamesNoPullRequestReturnsNothing(t *testing.T) {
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
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
			seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
			engine := testEngine(config.DesignGateRootIssues, nil)
			task := tasksOf(t, pool, engine, "LEGION-208")["default"]
			var runs int
			if err := pool.QueryRow(t.Context(), `select count(*) from retained_runs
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
			if _, err := pool.Exec(t.Context(), `update retained_runs set pr_repo = $3, pr_number = $4
				where issue = 'LEGION-208' and generation = 1 and task = 'default' and kind = $1 and place = $2`,
				string(task.Place.Kind), task.Place.Position, repo, number); err != nil {
				t.Fatal(err)
			}
			applyFacts(t, pool, engine)("rejection", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "changes_requested",
				CommitID: headOne, HeadSHA: headOne, Author: "maintainer", AuthorCanWrite: true, Body: "The widget fails."})
			var told []string
			for _, message := range attestationMessages(t, pool, "LEGION-208") {
				if strings.Contains(message.Body, "counts as merged") && !strings.Contains(message.Body, "on main") {
					told = append(told, message.Body)
				}
			}
			got, pass := issuePhase(t, pool), implementerPass(t, pool)
			if !tc.merged {
				if got != phase.Implementing || pass != 1 || len(told) != 0 {
					t.Fatalf("with #42 open, after the request for changes the issue is in %s with %d implementer passes, told %q; "+
						"want implementing, one pass, nothing told", got, pass, told)
				}
				return
			}
			if got != phase.Reviewing || pass != 0 || len(told) != 1 || !strings.Contains(told[0], "Nothing was sent back") {
				t.Fatalf("after the request for changes on merged #42 the issue is in %s with %d implementer passes, told %q; "+
					"want reviewing, none, and one notice telling the reviewer the work counts as merged", got, pass, told)
			}
		})
	}
}

func ownOnMainTells(t *testing.T, f *attestationFixture) []string {
	t.Helper()
	var bodies []string
	for _, message := range attestationMessages(t, f.pool, f.issue.Key) {
		if message.Claim == agentClaim(t, f.issue.Key, "rev-c") && strings.Contains(message.Body, "counts as merged") && !strings.Contains(message.Body, "on main") {
			bodies = append(bodies, message.Body)
		}
	}
	return bodies
}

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

func retainedOnMainReview(review intake.PullRequestReview) *record.ReviewDecision {
	return &record.ReviewDecision{State: review.State, Head: review.CommitID, Body: review.Body, ReviewID: review.ID, Person: review.AuthorCanWrite,
		PullRequest: &record.StepPullRequest{Repo: review.Repo, Number: review.Number}}
}

func onMainReviewNotices(t *testing.T, pool *pgxpool.Pool, key string) []record.RoleMessage {
	t.Helper()
	var notices []record.RoleMessage
	collect := func(message record.RoleMessage) {
		if strings.Contains(message.Body, "counts as merged") && !strings.Contains(message.Body, "on main") {
			notices = append(notices, message)
		}
	}
	for _, message := range roleMessagesOf(t, pool, key) {
		collect(message)
	}
	for _, message := range attestationMessages(t, pool, key) {
		collect(record.RoleMessage{Role: string(message.Claim), Body: message.Body})
	}
	return notices
}

func wantNoOnMainReviewNotice(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	if notices := onMainReviewNotices(t, pool, key); len(notices) != 0 {
		t.Fatalf("GitHub observations produced review notices before the retained decision: %+v", notices)
	}
}

func wantOnMainReviewNotice(t *testing.T, told []record.RoleMessage, reviewer claim.Token, pull, head, task string) {
	t.Helper()
	body := fmt.Sprintf("A review of %s at head %s requested changes in task %s's step, and every task that step fails, [%s], "+
		"counts as merged, so no return can take that work back. Nothing was sent back. "+
		"Complete this step with its failure, naming those tasks: Legion records a defect of the issue for each, "+
		"which the issue's next change carries, and the step goes on as after a pass.", pull, head, task, task)
	if len(told) != 1 || told[0].Role != string(reviewer) || told[0].Body != body {
		t.Fatalf("the review notices = %+v, want one to %s with body %q", told, reviewer, body)
	}
}
