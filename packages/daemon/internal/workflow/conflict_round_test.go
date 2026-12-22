package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// standsIn puts the issue back in the phase the next fact finds it in, as the work coming round
// again would (seedAt, on today's plan its first seed writes): the moves below are each made from a
// phase the one before it left, and nothing of the phases in between is what these tests are about.
// It keeps the generation the record holds, 1 before the first seed, so a test that raised the
// generation goes on in the new one.
func standsIn(t *testing.T, pool *pgxpool.Pool, at phase.Phase, status string) {
	t.Helper()
	root := standingRoot(at, status)
	if stored := issueRecord(t, pool, root.Key); stored != nil {
		root.Generation = stored.Generation
	}
	seedAt(t, pool, root, at)
}

// standsInOn records the issue standing in at on the plan rows ownPlan writes once the issue is
// recorded, the plan of a test of a line of other steps, which places its task itself, and writes
// the copy of where those rows put it (standAsRows), which is at.
func standsInOn(t *testing.T, pool *pgxpool.Pool, at phase.Phase, status string, ownPlan func()) {
	t.Helper()
	seedIssue(t, pool, standingRoot(at, status))
	ownPlan()
	standAsRows(t, pool, "LEGION-208")
	if got := storedIssue(t, pool, "LEGION-208"); got.Phase != at {
		t.Fatalf("the plan rows put LEGION-208 at %s, want %s", got.Phase, at)
	}
}

// standingRoot is the record of a root at generation 1, standing in at with Dispatch
// status status.
func standingRoot(at phase.Phase, status string) record.Issue {
	return record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: at, Generation: 1, Status: status, Rank: "U"}
}

// mergesForward is the implementer's answer to a conflicting head: the forward merge that moves
// the pull request's own recorded head off the head the record holds conflicting. The move names
// the head it came from, so the arrival chains onto the recorded one and the head moves on this
// fact alone (classify.AdvancePullRequestHead).
func mergesForward(t *testing.T, pool *pgxpool.Pool, engine *Engine, from, to string, at time.Time) {
	t.Helper()
	applyRefusingNothing(t, pool, engine, intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", Before: from, Sender: "implementer", HeadSHA: to, UpdatedAt: at})
}

// recordedHead is the pull request's own head as the record holds it.
func recordedHead(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var head string
	if err := pool.QueryRow(context.Background(), "select head_sha from pull_requests where issue = 'LEGION-208'").Scan(&head); err != nil {
		t.Fatalf("read the recorded head: %v", err)
	}
	return head
}
