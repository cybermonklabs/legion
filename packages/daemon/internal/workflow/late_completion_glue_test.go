package workflow

// The helpers late_completion_test.go reads that main holds nowhere else: #10082's cutover
// (INFRA-3570) declares the same names in its join_wait_move_test.go and
// join_wait_move_glue_test.go, so the one test body runs on both heads, and the cutover deletes
// this file. joinWaitReviewersOwn is main's: main reads the reviewer's own review by the session
// its Legion footer names, so it seeds that session on the reviewer's claim where none is recorded.

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func joinRowAttempts(t *testing.T, pool *pgxpool.Pool, key, task string) []int {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select coalesce(payload->>'attempt', '0') from outbox
		where kind = 'task_branch' and issue = $1 and payload->>'task' = $2
		and coalesce((payload->>'readAttestations')::boolean, false) = false order by id`, key, task)
	if err != nil {
		t.Fatalf("read the task_branch rows of task %s of %s: %v", task, key, err)
	}
	words, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the task_branch rows of task %s of %s: %v", task, key, err)
	}
	attempts := make([]int, len(words))
	for i, word := range words {
		if attempts[i], err = strconv.Atoi(word); err != nil {
			t.Fatalf("the attempt %q of a task_branch row of task %s of %s: %v", word, task, key, err)
		}
	}
	return attempts
}

func joinRowActs(task record.PlanTask, attempt int) bool {
	return task.State == record.TaskRunning && task.StepWait == record.StepWaitJoin && task.JoinAttempt == attempt
}

func reviewerRowOf(t *testing.T, pool *pgxpool.Pool, key, task string) record.PhaseRow {
	t.Helper()
	var found record.PhaseRow
	seedRecord(t, pool, func(tx pgx.Tx) error {
		rows, err := record.NewStore().Phases(t.Context(), tx, key)
		for _, row := range rows {
			if row.Role == claim.RoleReviewer && row.StepTask == task {
				found = row
			}
		}
		return err
	})
	return found
}

func joinWaitDecision(row record.PhaseRow) string {
	if row.Decision == nil {
		return "none"
	}
	return fmt.Sprintf("%s at %s (person %t)", row.Decision.State, row.Decision.Head, row.Decision.Person)
}

// joinWaitReviewersOwn on main: the review App's review of pr at head whose Legion footer names the
// session the reviewer's claim on task holds (reviewersClaim), as main reads the reviewer's own review.
func joinWaitReviewersOwn(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string, pr record.PullRequest, id int64, state, head string) intake.PullRequestReview {
	t.Helper()
	var reviewer claim.Token
	var session string
	onTask(t, pool, engine, key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		var err error
		reviewer, session, err = engine.reviewersClaim(ctx, tx, s)
		return err
	})
	if reviewer == "" {
		t.Fatalf("setup: task %s of %s records no reviewer's claim", task, key)
	}
	if session == "" {
		// newAttestationFixture records no session for the reviewer's claim, and main reads the
		// reviewer's own review by the session its footer names.
		session = "ses-" + string(reviewer)
		seedClaimSession(t, pool, reviewer, session)
	}
	return intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, ID: id, SubmittedAt: stepClock.Add(time.Duration(id) * time.Minute),
		State: state, CommitID: head, HeadSHA: head, Author: testReviewApp, Body: reviewBodyOfEntry("review "+state, session, head, 0)}
}
