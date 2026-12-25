package workflow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func recordTables(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	return tablesText(t, pool, "issues", "phases", "pull_requests", "pull_request_settled_heads", "production_checks", "outbox")
}

func tablesText(t *testing.T, pool *pgxpool.Pool, tables ...string) string {
	t.Helper()
	var texts []string
	for _, table := range tables {
		var rows string
		if err := pool.QueryRow(t.Context(), "select coalesce(json_agg(to_jsonb(t) order by to_jsonb(t)::text), '[]')::text from "+table+" t").Scan(&rows); err != nil {
			t.Fatalf("read the %s: %v", table, err)
		}
		texts = append(texts, table+": "+rows)
	}
	return strings.Join(texts, "\n")
}

func githubFacts(t *testing.T, pool *pgxpool.Pool, engine *Engine) func(id string, fact intake.Fact) {
	return func(id string, fact intake.Fact) {
		t.Helper()
		if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "github", id, fact, engine, admissionStub{}); err != nil {
			t.Fatalf("apply %s (%T): %v", id, fact, err)
		}
	}
}

func lateChangesNothing(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact), id string, fact intake.Fact) {
	t.Helper()
	before := recordTables(t, pool)
	apply(id, fact)
	if after := recordTables(t, pool); after != before {
		t.Fatalf("the late %T changed the record:\nbefore %s\nafter  %s", fact, before, after)
	}
}

func seedLateIssue(t *testing.T, pool *pgxpool.Pool, ph phase.Phase, status string, pr *record.PullRequest, rows ...record.PhaseRow) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
		Phase: ph, Generation: 1, Status: status, Rank: "U", LastDispatchSeq: 1}, ph)
	for _, row := range append([]record.PhaseRow{
		{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: "review-claim"},
		{Issue: "LEGION-208", Role: claim.RoleTester, Claim: "test-claim"},
		{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"},
	}, rows...) {
		seedPhase(t, pool, row)
	}
	if pr != nil {
		seedPR(t, pool, *pr)
	}
}

func redRecord(state record.PullRequestState, head string, at time.Time) *record.PullRequest {
	return &record.PullRequest{State: state, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208",
		HeadSHA: head, HeadUpdatedAt: at, CheckedHead: head, Failing: []string{"ci"},
		CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}}, Generation: 1, Snapshot: head + "-red"}
}

var lateMerged intake.Fact = intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge"}

func latePullRequest(t *testing.T, pool *pgxpool.Pool) record.PullRequest {
	t.Helper()
	var got *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		got, err = record.NewStore().PullRequestOnBranch(t.Context(), tx, "LEGION-208", claim.IssueBranch("LEGION-208"))
		return err
	})
	if got == nil {
		t.Fatal("LEGION-208 has no pull request")
	}
	return *got
}
