package workflow

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func headSettled(head string, id, generation int64, failing ...string) intake.PullRequestChecks {
	return intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: head, CheckRuns: []record.AttemptRun{{Name: "ci", ID: id}},
		Generation: generation, Snapshot: fmt.Sprintf("%s-%d", head, generation), Failing: append([]string{}, failing...), Cancelled: []string{}}
}

func settledHeadKinds(t *testing.T, pool *pgxpool.Pool) map[string]int {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select kind, count(*) from pull_request_settled_heads group by kind`)
	if err != nil {
		t.Fatalf("count the settled heads: %v", err)
	}
	defer rows.Close()
	kinds := map[string]int{}
	for rows.Next() {
		var kind string
		var count int
		if err := rows.Scan(&kind, &count); err != nil {
			t.Fatalf("count the settled heads: %v", err)
		}
		kinds[kind] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("count the settled heads: %v", err)
	}
	return kinds
}

func twoHeadsSettledAndARunOpen(t *testing.T) (*pgxpool.Pool, func(string, intake.Fact)) {
	t.Helper()
	const dev = "legion-implementer[bot]"
	pool := migratedPool(t)
	seedLateIssue(t, pool, phase.Testing, "testing", &record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", HeadSHA: "head", HeadUpdatedAt: lateApplied, Failing: []string{}})
	apply := githubFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
	apply("head-settled", headSettled("head", 5, 2))
	apply("pushed-head-2", sentPush("head", "head-2", dev))
	apply("moved-to-head-2", namedSync("head", "head-2", dev, lateApplied.Add(time.Minute)))
	apply("head-2-settled", headSettled("head-2", 7, 1))
	apply("moved-to-head-3", namedSync("head-2", "head-3", dev, lateApplied.Add(2*time.Minute)))
	if kinds := settledHeadKinds(t, pool); kinds["pull_request"] != 2 || kinds["head_run"] != 2 || len(kinds) != 2 {
		t.Fatalf("the store holds the settled heads %v, want two of the pull request's and two of its open head run's", kinds)
	}
	return pool, apply
}

func TestAReopenKeepsBothKindsOfStoredFences(t *testing.T) {
	t.Parallel()
	pool, apply := twoHeadsSettledAndARunOpen(t)
	apply("closed", closedAt("head-3", lateApplied.Add(3*time.Minute)))
	before := tablesText(t, pool, "pull_request_settled_heads")
	apply("reopened", readOpened("head-3", lateApplied.Add(4*time.Minute), true))
	if pr := latePullRequest(t, pool); pr.State != record.PullRequestOpen || pr.HeadSHA != "head-3" || pr.Run == nil {
		t.Fatalf("after the reopen the pull request is %s at %s, a head run open %v; want it open at head-3 with its run", pr.State, pr.HeadSHA, pr.Run != nil)
	}
	if after := tablesText(t, pool, "pull_request_settled_heads"); after != before {
		t.Errorf("the reopen changed the stored settled heads:\nbefore %s\nafter  %s", before, after)
	}
}
