package workflow

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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
