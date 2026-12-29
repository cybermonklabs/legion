package api

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/speedcorpus"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	speedCorpusProjects      = 18
	speedCorpusIssues        = 2500
	speedCorpusPriorities    = 20
	speedCorpusSpread        = 16
	speedCorpusRelations     = 400
	speedCorpusEvents        = 2 * speedCorpusIssues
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
	// one recompute of each table over every issue afterwards writes what the triggers would have.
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
	recomputePriorityProjections(t, database)
	if err := testdb.ExecSetupMaintenance(context.Background(), database.Pool, "ANALYZE projects, issues, events, priority_nodes, priority_tuples"); err != nil {
		t.Fatalf("analyze the speed corpus: %v", err)
	}
	assertSpeedCorpus(t, database)
	seedPeople(t, database, testServerPeople...)
	settleSpeedCorpus(t, database)

	trace := &speedTrace{}
	handler, _, _, srv := newRegisteredTestServer(t, testServerOptions{store: database, tracer: trace, identity: headerIdentity(database)})
	return speedCorpusShape{
		handler: handler, server: srv, heaviest: heaviest, chain: chain, priorities: priorityIDs,
		database: database, trace: trace, moreRelations: more,
	}
}

<<<<<<< efa4a61fc4c3ef2139643aba5b0d6eae4329830c
var speedCountedTables = speedcorpus.CountedTables
=======
var speedCountedTables = []string{
	"access_group_members", "artifacts", "asks", "components", "delivery_rank_issue_revisions", "events",
	"issue_component_members", "issue_components", "issue_links", "issue_resolved", "issues",
	"merge_window_repositories", "people", "priority_members", "priority_nodes", "priority_tuples",
	"project_access", "projects", "pull_request_heads",
	"workflow_merge_inclusions", "workflow_run_launches", "workflow_run_reports",
	"workflow_task_carried_heads", "workflow_task_pull_requests", "workflow_task_slots",
}
>>>>>>> e513b78e3ce5e4e8634d380a7c1c4c6afdd88197

func holdSpeedCorpusStill(t *testing.T, database *store.Store) {
	t.Helper()
	if err := speedcorpus.HoldStill(context.Background(), database); err != nil {
		t.Fatal(err)
	}
}

func recomputePriorityProjections(t *testing.T, database *store.Store) {
	t.Helper()
	if err := speedcorpus.RecomputePriorityProjections(context.Background(), database); err != nil {
		t.Fatal(err)
	}
}

func settleSpeedCorpus(t *testing.T, database *store.Store) {
	t.Helper()
	vacuums, err := speedcorpus.Settle(context.Background(), database)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the tables the counts read settled after %d vacuums", vacuums)
}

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

func speedHeapFetches(t *testing.T, database *store.Store, relation string) (string, float64) {
	t.Helper()
	scan, fetches, err := speedcorpus.HeapFetches(context.Background(), database, relation)
	if err != nil {
		t.Fatal(err)
	}
	return scan, fetches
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
