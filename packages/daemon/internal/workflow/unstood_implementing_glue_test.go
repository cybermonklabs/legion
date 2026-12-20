package workflow

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

// The workflow core's glue of unstood_implementing_test.go: how the reviewer's own review is known,
// how the core settles the issue, and what the core keeps owed for it.

// unstoodReviewersOwn is the reviewer's own review of task's own pull request at head, of state,
// with GitHub's review id: the review App's review with the daemon's record of submitting it for the
// reviewer's claim on task (reviewersClaim), naming no entry, as the review submission route applies
// it.
func unstoodReviewersOwn(t *testing.T, f *attestationFixture, task string, id int64, state, head string) intake.PullRequestReview {
	t.Helper()
	var reviewer claim.Token
	onTask(t, f.pool, f.engine, f.issue.Key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		var err error
		reviewer, err = f.engine.reviewersClaim(ctx, tx, s)
		return err
	})
	if reviewer == "" {
		t.Fatalf("setup: task %s of %s records no reviewer's claim", task, f.issue.Key)
	}
	pr := f.pulls[task]
	return intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, ID: id, SubmittedAt: stepClock.Add(time.Duration(id) * time.Minute),
		State: state, CommitID: head, HeadSHA: head, Author: testReviewApp, Body: "the reviewer's review: " + state,
		Submitted: submittedAt(reviewer, head, 0)}
}

// unstoodSettle has the workflow core settle the issue (CoreEvents.Settle), as the end of every
// fact's turn does (run_end.go).
func unstoodSettle(t *testing.T, f *attestationFixture) {
	t.Helper()
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:unstood:"+f.issue.Key)
	})
}

// unstoodObligations names the workflow core's live obligations of the issue and the effects it
// keeps for it (by id, and the task and role a kept owe names), and counts the obligations.
func unstoodObligations(t *testing.T, f *attestationFixture) (string, int) {
	t.Helper()
	var obligations, kept []string
	rows, err := f.pool.Query(context.Background(), `select kind, subject, episode from core_live_obligations where issue = $1 order by episode`, f.issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var kind, subject string
		var episode int64
		if err := rows.Scan(&kind, &subject, &episode); err != nil {
			t.Fatal(err)
		}
		obligations = append(obligations, fmt.Sprintf("%s/%s#%d", kind, subject, episode))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows, err = f.pool.Query(context.Background(), `select id, coalesce(effect->'Workflow'->'Owe'->>'Task', '') || '/' ||
		coalesce(effect->'Workflow'->'Owe'->>'Role', '') from core_effects where subject = $1 order by id`, f.issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		var owes string
		if err := rows.Scan(&id, &owes); err != nil {
			t.Fatal(err)
		}
		kept = append(kept, fmt.Sprintf("#%d owes %s", id, owes))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("core obligations %v; core kept effects %v", obligations, kept), len(obligations)
}
