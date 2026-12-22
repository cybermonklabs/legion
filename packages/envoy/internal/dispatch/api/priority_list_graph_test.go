package api

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	listGraphLargest          = "priority-01"
	listGraphSecond           = "priority-02"
	listGraphThird            = "priority-03"
	listGraphGone             = "priority-gone"
	listGraphParent           = "PRD01-5"
	listGraphUnadvancedParent = "PRD01-1"
	listGraphIssues           = 32
	listGraphAdvancing        = 24
	listGraphRankFilter       = "advances=" + listGraphLargest + "&open=true&status=in_progress"
	listGraphLargestTotal     = 16
	listGraphLargestOpen      = 13
)

// The graph and its query bounds are fixed across the three fill variants. Each variant clones
// the filled template before writing fill flags, archiving members or adding its deep chains.
var listGraphStart = time.Unix(1_700_000_000, 0).UTC()

func listGraphMoment(minute int) string {
	return url.QueryEscape(listGraphStart.Add(time.Duration(minute) * time.Minute).Format(time.RFC3339))
}

// Each expectation counts the graph's matching issues before pagination. In particular an
// ignored filter, a missing match or a retracted edge cannot pass because both sides agree.
var listGraphFilters = []struct {
	query string
	total int
}{
	{"", listGraphIssues},
	{"project=PRD02", 7},
	{"status=in_progress", 5},
	{"status=todo&status=backlog", 14},
	{"parent=" + listGraphParent, 7},
	{"parent=" + listGraphUnadvancedParent, 2},
	{"updated_since=" + listGraphMoment(20), 26},
	{"label=alpha", 8},
	{"label=alpha&label=beta", 1},
	{"open=true", 25},
	{"priority=1", 8},
	{"priority=none", 11},
	{"priority=0&priority=none", 19},
	{"closed_since=" + listGraphMoment(10) + "&closed_before=" + listGraphMoment(30), 4},
	{"advances=" + listGraphLargest, listGraphLargestTotal},
	{"advances=" + listGraphLargest + "&open=true", listGraphLargestOpen},
	{"advances=" + listGraphSecond, 3},
	{"advances=" + listGraphSecond + "&open=true", 2},
	{"advances=" + listGraphThird, 6},
	{"advances=" + listGraphThird + "&open=true", 5},
	{"advances=" + listGraphLargest + "&advances=" + listGraphSecond, listGraphLargestTotal + 2},
	{"advances=none", listGraphIssues - listGraphAdvancing},
	{"advances=any", listGraphAdvancing},
	{"advances=none&advances=" + listGraphThird, 14},
	{"advances=any&advances=" + listGraphThird, listGraphAdvancing},
	{"advances=none&advances=any", listGraphIssues},
	{"advances=" + listGraphGone, 0},
	{"advances=no-such-priority", 0},
	{listGraphRankFilter, 2},
	{"advances=none&project=PRD03", 3},
	{"advances=any&label=alpha&priority=2", 2},
	{"advances=" + listGraphLargest + "&parent=" + listGraphParent, 7},
	{"advances=none&parent=" + listGraphUnadvancedParent, 2},
	{"advances=" + listGraphLargest + "&updated_since=" + listGraphMoment(20), 14},
	{"advances=any&closed_since=" + listGraphMoment(10) + "&closed_before=" + listGraphMoment(30), 3},
	{"pinned=true", 2},
	{"pinned=true&advances=" + listGraphLargest, 1},
	{"pinned=true&advances=none", 1},
	{"moved=true&status=backlog&advances=" + listGraphLargest, 3},
	{"advances=" + listGraphLargest + "&own=true", 3},
	{"advances=any&own=true", 6},
	{"advances=none&own=true", 0},
	{"advances=any&own=true&status=backlog&status=icebox&moved=true", 2},
}

var listGraphV2Requests = []struct {
	target  string
	indexed bool
}{
	{"/api/v2/issues?advances=" + listGraphLargest + "&limit=1", true},
	{"/api/v2/issues?advances=" + listGraphLargest + "&open=true&limit=1", true},
	{"/api/v2/issues?advances=" + listGraphLargest, true},
	{"/api/v2/issues?advances=" + listGraphSecond + "&limit=1", true},
	{"/api/v2/issues?advances=" + listGraphSecond + "&open=true&limit=1", true},
	{"/api/v2/issues?advances=" + listGraphThird + "&limit=1", true},
	{"/api/v2/issues?advances=" + listGraphThird + "&open=true&limit=1", true},
	{"/api/v2/issues?advances=" + listGraphThird + "&limit=50&offset=2", true}, // the last four
	// An explicitly named filter, even one with a zero value, keeps the general statement.
	{"/api/v2/issues?advances=" + listGraphLargest + "&status=in_progress&limit=50", false},
	{"/api/v2/issues?advances=" + listGraphLargest + "&status=&limit=50", false},
	{"/api/v2/issues?advances=" + listGraphLargest + "&parent=" + listGraphParent + "&limit=50", false},
	{"/api/v2/issues?advances=" + listGraphLargest + "&parent=&limit=50", false},
	{"/api/v2/issues?advances=" + listGraphLargest + "&label=alpha&limit=50", false},
	{"/api/v2/issues?advances=" + listGraphLargest + "&priority=1&limit=50", false},
	{"/api/v2/issues?advances=" + listGraphLargest + "&moved=true&limit=50", false},
	{"/api/v2/issues?advances=" + listGraphLargest + "&moved=false&limit=50", false},
	{"/api/v2/issues?advances=" + listGraphLargest + "&own=false&limit=50", false},
	{"/api/v2/issues?advances=" + listGraphLargest + "&pinned=false&limit=50", false},
	{"/api/v2/issues?advances=" + listGraphLargest + "&updated_from=" + listGraphMoment(20) + "&limit=50", false},
	{"/api/v2/issues?advances=" + listGraphLargest + "&updated_to=" + listGraphMoment(20) + "&limit=50", false},
	{"/api/v2/issues?advances=" + listGraphLargest + "&closed_from=" + listGraphMoment(10) + "&limit=50", false},
	{"/api/v2/issues?advances=" + listGraphLargest + "&closed_to=" + listGraphMoment(30) + "&limit=50", false},
	{"/api/v2/issues?advances=" + listGraphLargest + "&project=PRD02&limit=50", false},
	{"/api/v2/issues?advances=" + listGraphLargest + "&ref=" + listGraphParent + "&limit=50", false},
	{"/api/v2/issues?advances=" + listGraphLargest + "&session=&limit=50", false},
	{"/api/v2/issues?advances=" + listGraphLargest + "&own=true&limit=50", false},
	{"/api/v2/issues?advances=none&limit=1&offset=1", false},
	{"/api/v2/issues?advances=" + listGraphLargest + "&advances=" + listGraphSecond + "&limit=50", false},
}

// holdListGraphBoundaries checks concrete rows in the reference answer. Comparing current
// SQL with it would not protect these boundaries if the fixture no longer distinguished them.
func holdListGraphBoundaries(t *testing.T, body []byte) {
	t.Helper()
	var issues []displaymodel.IssueSummary
	if err := json.Unmarshal(body, &issues); err != nil {
		t.Fatalf("decode the complete listing: %v", err)
	}
	byKey := make(map[string]displaymodel.IssueSummary, len(issues))
	for _, issue := range issues {
		byKey[issue.Key] = issue
	}
	for _, check := range []struct {
		key, mode, from string
		ids, unknown    []string
	}{
		{"PRD01-5", "explicit", "", []string{"daemon", "webapp", "web-ui"}, nil},
		{"PRD01-7", "explicit", "PRD01-5", []string{"daemon", "webapp", "web-ui"}, nil},
		{"PRD01-11", "none", "PRD01-10", nil, nil},
		{"PRD01-15", "explicit", "", []string{"webapp"}, []string{"retired-part"}},
		{"PRD01-35", "explicit", "", nil, []string{"retired-part"}},
		{"PRD02-1", "inherit", "", nil, nil},
	} {
		got := byKey[check.key].Components
		var from string
		if got.InheritedFrom != nil {
			from = *got.InheritedFrom
		}
		if got.Mode != check.mode || from != check.from || !slices.Equal(got.IDs, check.ids) || !slices.Equal(got.Unknown, check.unknown) {
			t.Errorf("%s components: got mode %q from %q with IDs %v and unknown %v, want mode %q from %q with IDs %v and unknown %v",
				check.key, got.Mode, from, got.IDs, got.Unknown, check.mode, check.from, check.ids, check.unknown)
		}
	}
	for _, check := range []struct {
		key      string
		advances []model.IssueAdvance
	}{
		{"PRD01-2", nil}, // gone parent's edge
		{"PRD03-2", nil}, // retracted parent's edge
		{"PRD01-5", []model.IssueAdvance{{ID: listGraphLargest}}},
		{"PRD01-6", []model.IssueAdvance{{ID: listGraphLargest}}},
		{"PRD01-7", []model.IssueAdvance{{ID: listGraphLargest, Inherited: true}}},
		{"PRD02-1", []model.IssueAdvance{{ID: listGraphLargest, Inherited: true}}},
		{"PRD02-2", []model.IssueAdvance{{ID: listGraphLargest}, {ID: listGraphSecond, Inherited: true}}},
	} {
		got, found := byKey[check.key]
		if !found || !slices.Equal(got.Advances, check.advances) {
			t.Errorf("%s advances: found %t with advances %v, want %v", check.key, found, got.Advances, check.advances)
		}
	}
}

func seedListGraph(t *testing.T) *store.Store {
	t.Helper()
	return storetest.OpenFilled(t, storetest.Filled{
		Key: "priority listing equality graph",
		Fill: func(ctx context.Context, database *store.Store) error {
			return writeListGraph(ctx, t, database)
		},
	})
}

func writeListGraph(ctx context.Context, t *testing.T, database *store.Store) error {
	t.Helper()
	copySeededRows(t, database, "projects", seededProjectColumns, [][]any{
		seededProject("PRD01", 35, listGraphStart), seededProject("PRD02", 8, listGraphStart), seededProject("PRD03", 8, listGraphStart),
	})

	// Roots, children and grandchildren. PRD01-6 restates its parent's priority; PRD02-2
	// states another while inheriting PRD02-3's. PRD02-1 has a parent in another project:
	// priority membership crosses that edge, but component ownership stops there.
	// The in-progress pair PRD01-5 and PRD01-10 must sort by rank, not key or creation time.
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, status, parent_key, labels, priority,
		                    repo, created_by, created_at, updated_at, closed_at, rank, last_seq)
		select k, split_part(k, '-', 1), split_part(k, '-', 2)::int, k, status, parent, labels, priority,
		       repo, $2::jsonb, $1::timestamptz + case when k = 'PRD01-5' then interval '1 minute' else interval '0' end,
		       $1 + updated * interval '1 minute', $1 + closed * interval '1 minute',
		       case k when 'PRD01-5' then '00000001' when 'PRD01-10' then '00000002' else k end,
		       case when k = 'PRD01-12' then 1 else 0 end
		from (values
		  ('PRD01-1', 'todo', null, array[]::text[], null::int, null::text, 5, null::int),
		  ('PRD01-2', 'backlog', 'PRD01-1', array['Alpha'], 0, null, 15, null),
		  ('PRD01-3', 'done', 'PRD01-1', array['beta'], null, null, 25, 20),
		  ('PRD01-5', 'in_progress', null, array['Alpha'], 1, 'acme/parent', 5, null),
		  ('PRD01-6', 'todo', 'PRD01-5', array['beta','ALPHA'], 2, null, 20, null),
		  ('PRD01-7', 'backlog', 'PRD01-6', array['Alpha'], null, null, 25, null),
		  ('PRD01-8', 'done', 'PRD01-5', array['Alpha'], null, null, 25, 10),
		  ('PRD01-9', 'done', 'PRD01-5', array['beta'], 0, null, 25, 5),
		  ('PRD01-10', 'in_progress', 'PRD01-5', array[]::text[], null, null, 19, null),
		  ('PRD01-11', 'done', 'PRD01-10', array[]::text[], null, null, 35, 30),
		  ('PRD01-12', 'backlog', null, array['Alpha'], 0, 'acme/parked', 35, null),
		  ('PRD01-16', 'triage', 'PRD01-12', array[]::text[], null, null, 25, null),
		  ('PRD01-17', 'needs_review', 'PRD01-12', array[]::text[], null, null, 25, null),
		  ('PRD01-18', 'testing', 'PRD01-12', array[]::text[], null, null, 25, null),
		  ('PRD01-19', 'retro', 'PRD01-12', array[]::text[], null, null, 25, null),
		  ('PRD01-15', 'icebox', 'PRD01-5', array[]::text[], null, null, 25, null),
		  ('PRD01-35', 'todo', 'PRD01-5', array[]::text[], null, null, 25, null),
		  ('PRD02-1', 'todo', 'PRD01-5', array['ALPHA'], null, null, 25, null),
		  ('PRD02-3', 'in_progress', null, array['beta'], 2, null, 10, null),
		  ('PRD02-2', 'backlog', 'PRD02-3', array[]::text[], null, null, 25, null),
		  ('PRD02-4', 'done', null, array[]::text[], null, null, 25, 20),
		  ('PRD02-5', 'todo', null, array['Alpha'], 1, null, 25, null),
		  ('PRD02-6', 'done', null, array[]::text[], 0, null, 35, 35),
		  ('PRD02-8', 'done', 'PRD02-3', array[]::text[], null, null, 25, 25),
		  ('PRD03-1', 'in_progress', null, array[]::text[], null, null, 5, null),
		  ('PRD03-2', 'backlog', 'PRD03-1', array['beta'], null, null, 25, null),
		  ('PRD03-3', 'in_progress', null, array[]::text[], null, null, 25, null),
		  ('PRD03-4', 'backlog', 'PRD03-3', array[]::text[], null, null, 25, null),
		  ('PRD03-5', 'todo', 'PRD03-3', array[]::text[], null, null, 25, null),
		  ('PRD03-6', 'todo', 'PRD03-3', array[]::text[], null, null, 25, null),
		  ('PRD03-7', 'icebox', 'PRD03-3', array[]::text[], null, null, 25, null),
		  ('PRD03-8', 'todo', null, array[]::text[], null, null, 25, null)
		) as rows(k, status, parent, labels, priority, repo, updated, closed)`, listGraphStart, seededWriter); err != nil {
		return err
	}

	var nodes [][]any
	for _, id := range []string{listGraphLargest, listGraphSecond, listGraphThird, listGraphGone} {
		node := seededPriorityNode(t, id, id, "Listing comparison", "alice", id, listGraphStart)
		if id == listGraphGone {
			node[slices.Index(seededNodeColumns, "state")] = prioritystore.StateGone
		}
		nodes = append(nodes, node)
	}
	copySeededRows(t, database, "priority_nodes", seededNodeColumns, nodes)
	var tuples [][]any
	for _, edge := range [][2]string{
		{"PRD01-5", listGraphLargest}, {"PRD01-6", listGraphLargest}, {"PRD01-12", listGraphLargest},
		{"PRD02-3", listGraphSecond}, {"PRD02-2", listGraphLargest},
		{"PRD03-3", listGraphThird}, {"PRD02-4", listGraphThird},
		{"PRD01-1", listGraphGone}, {"PRD03-1", listGraphLargest},
	} {
		tuples = append(tuples, seededAdvancesTuple(edge[0], edge[1], listGraphStart))
	}
	tuples = append(tuples, retractedAdvancesTuple("PRD03-1", listGraphLargest, listGraphStart.Add(time.Second)))
	copySeededRows(t, database, "priority_tuples", seededTupleColumns, tuples)
	copySeededRows(t, database, "events", seededEventColumns, [][]any{
		seededEvent("PRD01-12", 1, "issue.updated", seededIssuePayload(t, "backlog", "status"), listGraphStart.Add(time.Minute)),
	})
	for _, query := range []string{
		`insert into artifacts (id, project_key, issue_key, slug, name, kind, is_primary, created_by, created_at)
			select md5(key)::uuid, project_key, key, 'spec', 'spec.md', 'doc', true, created_by, created_at
			from issues where key in ('PRD01-5', 'PRD01-6', 'PRD01-12')`,
		`insert into user_issue_state (login, issue_key, pinned)
			values ('alice', 'PRD01-5', true), ('alice', 'PRD01-6', false), ('bob', 'PRD01-6', true), ('alice', 'PRD03-2', true)`,
		`insert into issue_links (issue_key, kind, target_key) values ('PRD01-6', 'blocked_by', 'PRD01-5')`,
		`update issues set claimed_by = '{"kind":"user","id":"bob"}'::jsonb, claimed_at = updated_at where key = 'PRD01-6'`,
		`update priority_members_fields_fill set done = true`,
		`update priority_members_order_fill set done = true`,
	} {
		if _, err := database.Pool.Exec(ctx, query); err != nil {
			return err
		}
	}
	attachListGraphComponents(t, database)
	return nil
}
