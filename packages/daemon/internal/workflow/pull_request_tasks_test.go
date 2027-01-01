package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func seedTaskBranch(t *testing.T, pool *pgxpool.Pool, key, task, branch string) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `update plan_tasks t set branch = $3 from issues i
		where i.key = t.issue and t.generation = i.generation and t.issue = $1 and t.task = $2`, key, task, branch)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("give task %s of %s the branch %s: %d rows, %v", task, key, branch, tag.RowsAffected(), err)
	}
}

func pullRequestsOf(t *testing.T, pool *pgxpool.Pool, key string) map[int]record.PullRequest {
	t.Helper()
	var prs []record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		prs, err = record.NewStore().TaskPullRequests(t.Context(), tx, key)
		return err
	})
	byNumber := make(map[int]record.PullRequest, len(prs))
	for _, pr := range prs {
		byNumber[pr.Number] = pr
	}
	return byNumber
}

func assertOpen(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, after string) {
	t.Helper()
	if issue := issueOf(t, pool, engine, key); issue.Phase == phase.Done || issue.Status == "done" {
		t.Fatalf("after %s %s stands in %s at status %s, want it open: no fact of a stopped task's pull request closes it", after, key, issue.Phase, issue.Status)
	}
}
