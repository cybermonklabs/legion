package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func standsIn(t *testing.T, pool *pgxpool.Pool, at phase.Phase, status string) {
	t.Helper()
	root := standingRoot(at, status)
	if stored := issueRecord(t, pool, root.Key); stored != nil {
		root.Generation = stored.Generation
	}
	seedAt(t, pool, root, at)
}

func standsInOn(t *testing.T, pool *pgxpool.Pool, at phase.Phase, status string, ownPlan func()) {
	t.Helper()
	seedIssue(t, pool, standingRoot(at, status))
	ownPlan()
	standAsRows(t, pool, "LEGION-208")
	if got := storedIssue(t, pool, "LEGION-208"); got.Phase != at {
		t.Fatalf("the plan rows put LEGION-208 at %s, want %s", got.Phase, at)
	}
}

func standingRoot(at phase.Phase, status string) record.Issue {
	return record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: at, Generation: 1, Status: status, Rank: "U"}
}

func mergesForward(t *testing.T, pool *pgxpool.Pool, engine *Engine, from, to string, at time.Time) {
	t.Helper()
	applyRefusingNothing(t, pool, engine, intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", Before: from, Sender: "implementer", HeadSHA: to, UpdatedAt: at})
}

func recordedHead(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var head string
	if err := pool.QueryRow(context.Background(), "select head_sha from pull_requests where issue = 'LEGION-208'").Scan(&head); err != nil {
		t.Fatalf("read the recorded head: %v", err)
	}
	return head
}
