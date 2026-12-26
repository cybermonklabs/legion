package api

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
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
	settleSpeedCorpus(t, database)

	trace := &speedTrace{}
	handler, _, _, srv := newRegisteredTestServer(t, testServerOptions{store: database, tracer: trace, identity: headerIdentity(database)})
	requirePriorityMembersRead(t, srv, true, true, "the speed corpus")
	return speedCorpusShape{
		handler: handler, server: srv, heaviest: heaviest, chain: chain, priorities: priorityIDs,
		database: database, trace: trace, moreRelations: more,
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
	ctx := withRequestViewer(s.requestContext(t.Context()), model.BrowserActor("alice"))
	if got := s.priorityMembersFilled(ctx); got != members {
		t.Fatalf("the server over %s reads the fill of priority_members done = %t, want %t", over, got, members)
	}
	if !members {
		return
	}
	if got := s.priorityMembersFieldsFilled(ctx); got != fields {
		t.Fatalf("the server over %s reads the fill of the fields of priority_members done = %t, want %t", over, got, fields)
	}
}

func settleSpeedCorpus(t *testing.T, database *store.Store) {
	t.Helper()
	if err := testdb.ExecSetupMaintenance(context.Background(), database.Pool, "vacuum (analyze)"); err != nil {
		t.Fatalf("vacuum and analyze the corpus: %v", err)
	}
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
