package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	speedCorpusProjects   = 18
	speedCorpusIssues     = 2500
	speedCorpusPriorities = 20
	speedCorpusSpread     = 16
	speedCorpusRelations  = 400
	speedCorpusEvents     = 2 * speedCorpusIssues
	// (refuseParentTooDeep) and the deepest the inheritance walk climbs.
	speedCorpusChain         = refs.IssueDepthCap + 1
	speedCorpusFanout        = 4
	speedCorpusPage          = 250
	speedCorpusMoreRelations = speedCorpusRelations
)

var speedCorpusStatuses = []string{"triage", "icebox", "backlog", "todo", "in_progress", "testing", "needs_review", "retro"}

type speedCorpusShape struct {
	handler       http.Handler
	server        *server
	heaviest      string
	chain         []string
	priorities    []string
	database      *store.Store
	trace         *speedTrace
	moreRelations [][]any
}

func seedSpeedCorpus(t *testing.T) speedCorpusShape {
	t.Helper()
	database := storetest.Open(t)
	holdSpeedCorpusStill(t, database)
	at := time.Now().UTC().Add(-time.Hour)

	projectKeys := make([]string, speedCorpusProjects)
	projectCounts := make([]int, speedCorpusProjects)
	projectTrees := make([][]string, speedCorpusProjects)
	for index := range projectKeys {
		projectKeys[index] = fmt.Sprintf("SPD%02d", index+1)
	}

	issues := make([][]any, 0, speedCorpusIssues)
	events := make([][]any, 0, speedCorpusEvents)
	keys := make([]string, 0, speedCorpusIssues)
	statuses := make([]string, 0, speedCorpusIssues)
	parented := make(map[string]bool, speedCorpusIssues)
	chain := make([]string, 0, speedCorpusChain)
	for index := range speedCorpusIssues {
		project := 0
		if index >= speedCorpusChain {
			project = index % speedCorpusProjects
		}
		projectCounts[project]++
		key := seededIssueKey(projectKeys[project], projectCounts[project])
		var parent *string
		switch {
		case index > 0 && index < speedCorpusChain:
			above := keys[index-1]
			parent = &above
		case index >= speedCorpusChain:
			if ordinal := len(projectTrees[project]); ordinal > 0 {
				above := projectTrees[project][(ordinal-1)/speedCorpusFanout]
				parent = &above
			}
			projectTrees[project] = append(projectTrees[project], key)
		}
		status := "triage"
		if index >= speedCorpusPage {
			status = speedCorpusStatuses[index%len(speedCorpusStatuses)]
		}
		written := at.Add(time.Duration(index) * time.Second)
		issues = append(issues, seededIssueRow{
			key: key, project: projectKeys[project], number: projectCounts[project],
			title: fmt.Sprintf("Corpus work %04d", index), status: status, parent: parent,
			rank: seededRank(index), at: written, lastSeq: 2,
		}.values())
		events = append(events,
			seededEvent(key, 1, "issue.created", `{"seeded":true}`, written),
			seededEvent(key, 2, "comment.created", `{"seeded":true}`, written.Add(time.Second)))
		keys = append(keys, key)
		statuses = append(statuses, status)
		if parent != nil {
			parented[*parent] = true
		}
		if index < speedCorpusChain {
			chain = append(chain, key)
		}
	}

	priorities := make([][]any, 0, speedCorpusPriorities)
	priorityIDs := make([]string, 0, speedCorpusPriorities)
	for index := range speedCorpusPriorities {
		id := fmt.Sprintf("goal-%02d", index)
		priorityIDs = append(priorityIDs, id)
		priorities = append(priorities, seededPriorityNode(t, id, fmt.Sprintf("Goal %02d", index),
			"What this goal is for.", "alice", fmt.Sprintf("s%02d", index), at))
	}

	heaviest := chain[0]
	tuples := make([][]any, 0, speedCorpusRelations)
	for _, id := range priorityIDs {
		tuples = append(tuples, seededAdvancesTuple(heaviest, id, at))
	}
	stride := (speedCorpusIssues - speedCorpusChain) / (speedCorpusRelations - len(tuples))
	for spread := 0; len(tuples) < speedCorpusRelations; spread++ {
		tuples = append(tuples, seededAdvancesTuple(
			keys[speedCorpusChain+spread*stride], priorityIDs[spread%speedCorpusSpread], at))
	}

	holding := make(map[string]bool, speedCorpusRelations)
	for _, tuple := range tuples {
		holding[tuple[1].(string)] = true
	}
	leaves := []string{}
	for index, key := range keys {
		if index >= speedCorpusPage && statuses[index] == "triage" && !parented[key] && !holding[key] {
			leaves = append(leaves, key)
		}
	}
	if len(leaves)*speedCorpusPriorities < speedCorpusMoreRelations {
		t.Fatalf("the corpus has %d leaf issues in triage without a relation, too few for %d relations more over %d priorities",
			len(leaves), speedCorpusMoreRelations, speedCorpusPriorities)
	}
	more := make([][]any, 0, speedCorpusMoreRelations)
	for index := range speedCorpusMoreRelations {
		leaf, pass := index%len(leaves), index/len(leaves)
		more = append(more, seededAdvancesTuple(leaves[leaf], priorityIDs[(leaf+pass)%speedCorpusPriorities], at))
	}

	projects := make([][]any, 0, speedCorpusProjects)
	for index, key := range projectKeys {
		projects = append(projects, seededProject(key, projectCounts[index], at))
	}
	// The per-row triggers of priority_members and issue_resolved stand down while the COPY runs, as
	// writeListCorpus's do: row by row they recompute each issue's chain once for every issue and
	// tuple, most of the COPY's time. An AFTER trigger on a COPY runs once the rows are all in, so
	// one recompute of issue_resolved over every issue afterwards writes what the triggers would
	// have, and fillPriorityMembers below rebuilds priority_members from its sources either way.
	// Neither touches a fill's record, so the server reads the same fills done as with the triggers.
	ctx := context.Background()
	setTriggers := func(action string) {
		for _, statement := range []string{
			`alter table issues ` + action + ` trigger issues_priority_members_insert`,
			`alter table issues ` + action + ` trigger issues_issue_resolved_insert`,
			`alter table priority_tuples ` + action + ` trigger priority_tuples_priority_members`,
		} {
			if _, err := database.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
	}
	setTriggers("disable")
	copySeededRows(t, database, "projects", seededProjectColumns, projects)
	copySeededRows(t, database, "issues", seededIssueColumns, issues)
	copySeededRows(t, database, "events", seededEventColumns, events)
	copySeededRows(t, database, "priority_nodes", seededNodeColumns, priorities)
	copySeededRows(t, database, "priority_tuples", seededTupleColumns, tuples)
	setTriggers("enable")
	if _, err := database.Pool.Exec(ctx, `select issue_resolved_recompute(array(select key from issues), false)`); err != nil {
		t.Fatalf("recompute issue_resolved over the speed corpus: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(context.Background(), database.Pool, "ANALYZE projects, issues, events, priority_nodes, priority_tuples"); err != nil {
		t.Fatalf("analyze the speed corpus: %v", err)
	}
	assertSpeedCorpus(t, database)
	fillPriorityMembers(t, database)
	// The corpus's server records alice and bob in people once it is built (seedPeople), after
	// this settle, and each counted request's resolve reads its caller's row there: recorded here,
	// both are rows the settle holds still.
	seedPeople(t, database, "alice", "bob")
	settleSpeedCorpus(t, database)

	trace := &speedTrace{}
	handler, _, _, srv := newRegisteredTestServer(t, testServerOptions{store: database, tracer: trace, identity: headerIdentity(database)})
	requirePriorityMembersRead(t, srv, true, true, "the speed corpus")
	return speedCorpusShape{
		handler: handler, server: srv, heaviest: heaviest, chain: chain, priorities: priorityIDs,
		database: database, trace: trace, moreRelations: more,
	}
}

var speedCountedTables = []string{
	"access_group_members", "artifacts", "asks", "components", "delivery_rank_issue_revisions", "events",
	"issue_component_members", "issue_components", "issue_links", "issue_resolved", "issues", "people",
	"priority_members", "priority_nodes", "priority_tuples", "project_access", "projects",
}

func holdSpeedCorpusStill(t *testing.T, database *store.Store) {
	t.Helper()
	for _, table := range speedCountedTables {
		if _, err := database.Pool.Exec(context.Background(),
			"alter table "+table+" set (autovacuum_enabled = false, toast.autovacuum_enabled = false)"); err != nil {
			t.Fatalf("turn autovacuum off for %s: %v", table, err)
		}
	}
}

func bootFill(passes ...*store.CursorFill) func(testing.TB, *store.Store) {
	return func(t testing.TB, database *store.Store) {
		t.Helper()
		ctx := context.Background()
		for _, pass := range passes {
			if _, err := database.Pool.Exec(ctx, `update `+pass.Table()+` set migration_xid = '0'::xid8`); err != nil {
				t.Fatalf("set %s's migration_xid below every transaction: %v", pass.Table(), err)
			}
			if _, err := pass.Run(ctx, database); err != nil {
				t.Fatalf("run the %s fill: %v", pass.Name(), err)
			}
			if finished, err := pass.Done(ctx, database); err != nil || !finished {
				t.Fatalf("after the fill, %s reads done = %t (%v), want done", pass.Table(), finished, err)
			}
		}
	}
}

var (
	fillPriorityMembers = bootFill(&store.PriorityMembersFill, &store.PriorityMembersFieldsFill, &store.PriorityMembersOrderFill)
	fillIssueResolved   = bootFill(&store.IssueResolvedFill)
)

func requirePriorityMembersRead(t testing.TB, s *server, members, fields bool, over string) {
	t.Helper()
	if got := s.priorityMembersFilled(context.Background()); got != members {
		t.Fatalf("the server over %s reads the fill of priority_members done = %t, want %t", over, got, members)
	}
	if !members {
		return
	}
	if got := s.priorityMembersFieldsFilled(context.Background()); got != fields {
		t.Fatalf("the server over %s reads the fill of the fields of priority_members done = %t, want %t", over, got, fields)
	}
}

func settleSpeedCorpus(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	holdSpeedCorpusStill(t, database)
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "vacuum (analyze, index_cleanup on, disable_page_skipping on)"); err != nil {
		t.Fatalf("vacuum and analyze the corpus: %v", err)
	}
	vacuums := 1
	testwait.Until(t, "an index-only scan of each table the counts read to read no row from the heap, and none of their rows dead", func() (string, bool) {
		unsettled, reading := unsettledSpeedRelations(t, database)
		if len(unsettled) == 0 {
			return reading, true
		}
		if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "vacuum (index_cleanup on, disable_page_skipping on) "+strings.Join(unsettled, ", ")); err != nil {
			t.Fatalf("vacuum %s again: %v", strings.Join(unsettled, ", "), err)
		}
		vacuums++
		return reading, false
	})
	t.Logf("the tables the counts read settled after %d vacuums", vacuums)
}

// speedCountedRelations reads each of the tables $1 names and its toast table: the table, the
// relation's name as a statement writes it, whether it is the toast table, whether autovacuum is
// off for it, its pages and those pg_class records all-visible, and the rows pg_stat_all_tables
// records dead in it.
const speedCountedRelations = `
	select counted.tablename, c.oid::regclass::text, c.relkind = 't',
		coalesce(c.reloptions @> array['autovacuum_enabled=false'], false),
		c.relpages, c.relallvisible, coalesce(s.n_dead_tup, 0)
	from unnest($1::text[]) counted(tablename)
	join pg_class h on h.oid = counted.tablename::regclass
	join pg_class c on c.oid in (h.oid, h.reltoastrelid)
	left join pg_stat_all_tables s on s.relid = c.oid
	order by counted.tablename, c.oid`

// unsettledSpeedRelations answers each of the counted tables (speedCountedTables) that is not
// settled, it or its toast table, for a vacuum to name (a vacuum of a table vacuums its toast
// table too, which the test's role may not name), with what was read of each: the rows an
// index-only scan of a table read from the heap (speedHeapFetches), the pages of a toast table
// pg_class does not record all-visible, and the rows pg_stat_all_tables records dead. It stops the
// test on a relation whose autovacuum is on, or a table no index-only scan reads, which no wait
// mends.
func unsettledSpeedRelations(t *testing.T, database *store.Store) ([]string, string) {
	t.Helper()
	type relationState struct {
		Table, Name    string
		Toast, Off     bool
		Pages, Visible int
		Dead           int64
	}
	rows, err := database.Pool.Query(context.Background(), speedCountedRelations, speedCountedTables)
	if err != nil {
		t.Fatalf("read the state of the tables the counts read: %v", err)
	}
	states, err := pgx.CollectRows(rows, pgx.RowToStructByPos[relationState])
	if err != nil {
		t.Fatalf("read the state of the tables the counts read: %v", err)
	}
	unsettled, readings := []string{}, []string{}
	for _, relation := range states {
		if !relation.Off {
			t.Fatalf("autovacuum is on for %s, which holdSpeedCorpusStill turns off", relation.Name)
		}
		var reading string
		if relation.Toast {
			if relation.Visible != relation.Pages || relation.Dead != 0 {
				reading = fmt.Sprintf("%s: %d of %d pages all-visible, %d rows dead", relation.Name, relation.Visible, relation.Pages, relation.Dead)
			}
		} else {
			scan, fetches := speedHeapFetches(t, database, relation.Name)
			if scan != "Index Only Scan" {
				t.Fatalf("a count of every row of %s reads it by a %s, so no index-only scan says whether its pages are all-visible", relation.Name, scan)
			}
			if fetches != 0 || relation.Dead != 0 {
				reading = fmt.Sprintf("%s: %.0f heap fetches, %d rows dead", relation.Name, fetches, relation.Dead)
			}
		}
		if reading == "" {
			continue
		}
		readings = append(readings, reading)
		if !slices.Contains(unsettled, relation.Table) {
			unsettled = append(unsettled, relation.Table)
		}
	}
	return unsettled, strings.Join(readings, "; ")
}

// settleKeywordTable waits until every page of the keyword table that holds a row is all-visible,
// vacuuming it again each time it is not. The cut's later-version check (TextVersions' not exists)
// reads search_text_versions_item_start index-only only while the planner finds the table's pages
// all-visible (relallvisible): with none, the primary key's probe costs the same, and it reads the
// heap row of every later version, 133 blocks more on this test's corpus, which takes the cut past
// cutReadsBound (TestAPhraseSearchAtACutReadsItsKeywordLegsWithinTheBoundOfThePresent). A vacuum
// marks a page all-visible only once the commit of each row's transaction, and of every
// transaction in that one's group of 32 in the commit log, is flushed, which on the test servers
// (synchronous_commit=off) is up to three of the WAL writer's rounds after the commit, and only
// past every older snapshot another session of the database holds (settleSpeedCorpus says more):
// so the one vacuum after the fill can mark none.
func settleKeywordTable(t *testing.T, database *store.Store) {
	t.Helper()
	vacuums := 0
	testwait.Until(t, "an index-only scan of search_text_versions to read no row from its heap", func() (float64, bool) {
		scan, fetches := speedHeapFetches(t, database, "public.search_text_versions")
		if scan != "Index Only Scan" {
			t.Fatalf("a count of every row of search_text_versions reads it by a %s, so no index-only scan says whether its pages are all-visible", scan)
		}
		if fetches == 0 {
			return fetches, true
		}
		if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, "vacuum (index_cleanup on, disable_page_skipping on) public.search_text_versions"); err != nil {
			t.Fatalf("vacuum search_text_versions again: %v", err)
		}
		vacuums++
		return fetches, false
	})
	t.Logf("an index-only count of search_text_versions read 0 heap fetches after %d more vacuums", vacuums)
}

// speedHeapFetches counts every row of relation through an index and answers the scan it read
// them by and that scan's heap fetches: the rows it read from the heap because the visibility map
// did not mark their page all-visible. With sequential and bitmap scans barred, the planner reads
// the count by an index-only scan of any btree index of the relation, each of which holds every
// row, so a count with no heap fetch is one whose every page that holds a row is all-visible.
func speedHeapFetches(t *testing.T, database *store.Store, relation string) (string, float64) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the count of %s: %v", relation, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range []string{"set local enable_seqscan = off", "set local enable_bitmapscan = off", "set local max_parallel_workers_per_gather = 0"} {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s to count %s: %v", setting, relation, err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (analyze, format json) select count(*) from "+relation).Scan(&raw); err != nil {
		t.Fatalf("count the rows of %s: %v", relation, err)
	}
	var plans []struct {
		Plan analyzedNode `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("read the plan of the count of %s: %d plans, %v", relation, len(plans), err)
	}
	scan := plans[0].Plan
	for len(scan.Plans) > 0 {
		scan = scan.Plans[0]
	}
	return scan.NodeType, scan.HeapFetches
}

func assertSpeedCorpus(t *testing.T, database *store.Store) {
	t.Helper()
	for _, counted := range []struct {
		what  string
		table string
		query string
		want  int
	}{
		{"projects", "projects", `select count(*) from projects`, speedCorpusProjects},
		{"open issues", "issues", `select count(*) from issues where closed_at is null`, speedCorpusIssues},
		{"events", "events", `select count(*) from events`, speedCorpusEvents},
		{"priorities", "priority_nodes", `select count(*) from priority_nodes`, speedCorpusPriorities},
		{"advances relations", "priority_tuples", `select count(*) from priority_tuples`, speedCorpusRelations},
	} {
		got := 0
		if err := database.Pool.QueryRow(context.Background(), counted.query).Scan(&got); err != nil {
			t.Fatalf("count the corpus's %s: %v", counted.what, err)
		}
		if got != counted.want {
			t.Fatalf("the corpus holds %d %s, want %d", got, counted.what, counted.want)
		}
		var estimated int64
		if err := database.Pool.QueryRow(context.Background(), `select reltuples::bigint from pg_class where oid = $1::regclass`, counted.table).Scan(&estimated); err != nil {
			t.Fatalf("read the corpus planner statistics for %s: %v", counted.what, err)
		}
		if estimated != int64(counted.want) {
			t.Fatalf("the planner sees %d of the corpus's %s, want %d; analyze the seeded corpus before timing it", estimated, counted.what, counted.want)
		}
	}
}
