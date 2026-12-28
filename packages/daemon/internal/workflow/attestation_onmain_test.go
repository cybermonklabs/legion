package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestALinkedRejectionReturnsNoImplementingTaskWhoseOwnWorkIsOnMain(t *testing.T) {
	t.Parallel()
	// The row where its own pull request merged is left out: a GitHub review does not decide a round (spec R27, INFRA-3570).
	for _, tc := range []struct {
		name  string
		state record.PullRequestState
	}{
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
			if c.Place != stepPlace(1) || c.Counts.Pass != before.Counts.Pass+1 || len(told) != 0 {
				t.Fatalf("its own pull request %s, after the rejection of %s C = place %+v, pass %d (was %d), told %+v; "+
					"want it sent back to its implementer, one pass counted, nothing told", tc.state, linkedPR, c.Place, c.Counts.Pass, before.Counts.Pass, told)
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
