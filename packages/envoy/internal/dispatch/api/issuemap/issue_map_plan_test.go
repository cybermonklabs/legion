package issuemap

import (
	"context"
	"os"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/issuemaplayout"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	os.Exit(apitest.Run(func() int { return testwait.Run(m) }, storetest.Run))
}

func seedIssueMapPlan(t *testing.T) (*store.Store, string) {
	t.Helper()
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('MAP', 'Maps', 'alice')`,
		`insert into issues (key, project_key, number, title, status, parent_key, created_by, rank)
		 select 'MAP-' || n, 'MAP', n, title, status,
		        case when parent is not null then 'MAP-' || parent end,
		        '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
		 from (values (1, 'R', 'triage', null), (2, 'A', 'todo', 1), (3, 'B', 'in_progress', 1),
		              (4, 'C', 'backlog', 1), (5, 'B1', 'done', 3), (6, 'B2', 'in_progress', 3),
		              (7, 'B2a', 'triage', 6), (8, 'C1', 'todo', 4), (9, 'X', 'todo', null))
		      as seed(n, title, status, parent)`,
		`update issues set claimed_by = '{"kind":"user","id":"alice"}', claimed_at = now() where key = 'MAP-3'`,
		`insert into issue_links (issue_key, target_key, kind)
		 values ('MAP-6', 'MAP-5', 'blocked_by'), ('MAP-8', 'MAP-7', 'blocked_by'), ('MAP-2', 'MAP-9', 'blocked_by')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("seed issue map: %v", err)
		}
	}
	return database, "MAP-1"
}

var issueMapWalkPlanSettings = []string{
	"set local enable_seqscan = off",
	"set local enable_hashjoin = off",
	"set local enable_mergejoin = off",
}

// If this test fails because it is brittle, delete it.
func TestIssueMapWalksThroughTheParentIndex(t *testing.T) {
	t.Parallel()
	database, root := seedIssueMapPlan(t)
	ctx := context.Background()
	control := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, `select key from issues`, issueMapWalkPlanSettings)
	if len(explaintest.ScansWithoutIndexCond(t, control)) == 0 {
		t.Fatalf("index probe missed an unconditioned issues scan:\n%s", control)
	}
	plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, issueMapWalkStatement, issueMapWalkPlanSettings,
		root, 10001)
	if unkeyed := explaintest.ScansWithoutIndexCond(t, plan); len(unkeyed) > 0 {
		t.Errorf("map walk reads without an index condition: %v\n%s", unkeyed, plan)
	}
	explaintest.NewIndexKeys(database.Pool).RequireIndexKeyed(t, plan,
		explaintest.AnyIndex, "the map walk", explaintest.CondOptional)
	walked := false
	for _, scan := range explaintest.IndexScans(t, plan) {
		if scan.Index == "issues_parent_key" {
			walked = true
		} else if scan.Index == "issues_pkey" {
			t.Errorf("map walk reads an issue twice through %s:\n%s", scan, plan)
		}
	}
	if !walked {
		t.Errorf("map walk never reads issues_parent_key:\n%s", plan)
	}
}

var issueMapWalkPinnedStatistics = []string{`
	select pg_restore_relation_stats('schemaname', 'public', 'relname', 'issues',
	       'relpages', greatest(pg_relation_size('public.issues') / current_setting('block_size')::bigint, 1)::integer,
	       'reltuples', 3::real, 'relallvisible', 0::integer)`, `
	select pg_restore_relation_stats('schemaname', 'public', 'relname', 'issues_parent_key',
	       'relpages', greatest(pg_relation_size('public.issues_parent_key') / current_setting('block_size')::bigint, 2)::integer,
	       'reltuples', 2::real, 'relallvisible', 0::integer)`,
}

// If this test fails because it is brittle, delete it.
func TestIssueMapWalkKeepsTheParentIndexWithPinnedStats(t *testing.T) {
	t.Parallel()
	database, root := seedIssueMapPlan(t)
	ctx := context.Background()
	for _, statement := range issueMapWalkPinnedStatistics {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("state the issues table's statistics (%s): %v", statement, err)
		}
	}
	control := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, `select key from issues`, issueMapWalkPlanSettings)
	if len(explaintest.ScansWithoutIndexCond(t, control)) == 0 {
		t.Fatalf("index probe missed an unconditioned issues scan:\n%s", control)
	}
	plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, issueMapWalkStatement, issueMapWalkPlanSettings,
		root, issuemaplayout.IssueMapWalkBound+1)
	if unkeyed := explaintest.ScansWithoutIndexCond(t, plan); len(unkeyed) > 0 {
		t.Errorf("map walk under pinned statistics reads without an index condition: %v\n%s", unkeyed, plan)
	}
	explaintest.NewIndexKeys(database.Pool).RequireIndexKeyed(t, plan, "issues_parent_key",
		"the map walk under pinned statistics", explaintest.CondOptional)
	if !slices.ContainsFunc(explaintest.IndexScans(t, plan), func(scan explaintest.IndexScan) bool {
		return scan.Index == "issues_parent_key" && scan.Cond == "(parent_key = s.key)"
	}) {
		t.Errorf("map walk under pinned statistics never reads issues_parent_key by the walked issue's key:\n%s", plan)
	}
}
