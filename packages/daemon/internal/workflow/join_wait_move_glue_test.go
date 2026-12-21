package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// joinWaitReviewersOwn is the reviewer's own review of pr, task's pull request, at head: the review
// App's review with the daemon's record of submitting it for the reviewer's claim on task (the
// task's reviewer worker, taskWorkerOf), naming no entry (submittedAt), as the review submission
// route applies it.
func joinWaitReviewersOwn(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string, pr record.PullRequest, id int64, state, head string) intake.PullRequestReview {
	t.Helper()
	var reviewer claim.Token
	onTask(t, pool, engine, key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		var err error
		reviewer, err = engine.taskWorkerOf(ctx, tx, s, claim.RoleReviewer)
		return err
	})
	if reviewer == "" {
		t.Fatalf("setup: task %s of %s records no reviewer's claim", task, key)
	}
	return intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, ID: id, SubmittedAt: stepClock.Add(time.Duration(id) * time.Minute),
		State: state, CommitID: head, HeadSHA: head, Author: testReviewApp, Body: "review " + state, Submitted: submittedAt(reviewer, head, 0)}
}
