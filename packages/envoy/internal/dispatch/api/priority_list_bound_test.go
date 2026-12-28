//go:build !race

package api

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const priorityListPage = 50

type priorityListRequest struct {
	name    string
	query   string
	paged   bool
	v2      bool
	answers int
}

var priorityListRequests = []priorityListRequest{
	{name: "the list", answers: listCorpusLargest},
	{name: "the open list", query: "&open=true", answers: listCorpusLargestOpen},
	{name: "a page of 50", query: fmt.Sprintf("&limit=%d", priorityListPage), paged: true, answers: listCorpusLargest},
	{name: "a page of 50 on /api/v2", query: fmt.Sprintf("&limit=%d", priorityListPage), paged: true, v2: true, answers: listCorpusLargest},
}

func TestAPriorityListAnswersWithinItsBoundOnEveryPlan(t *testing.T) {
	t.Parallel()
	corpus := seedListCorpus(t)
	t.Log(corpus.String())
	for _, plan := range []struct{ name, mode string }{
		{"the generic plan", "force_generic_plan"},
		{"the plan made for its arguments", "force_custom_plan"},
	} {
		t.Run(plan.name, func(t *testing.T) {
			forced := newForcedPlan(t, corpus.database, plan.mode)
			for _, request := range priorityListRequests {
				if request.v2 && plan.mode == "force_generic_plan" {
					continue
				}
				t.Run(request.name, func(t *testing.T) {
					target := request.target(corpus)
					answer, statement := listingRequest(t, forced.handler, forced.trace, target)
					request.listed(t, target, answer)
					t.Run("buffers", func(t *testing.T) {
						warmed := forced.warm(t, target, time.Now(), time.Hour)
						reading := forced.explain(t, statement, warmed)
						t.Logf("EXPLAIN (ANALYZE, BUFFERS, SERIALIZE) of %s's statement under %s (plan_cache_mode = %s, jit = %s; %.0f shared buffers sending its rows):\n%s",
							request.name, plan.name, reading.mode, reading.jit, reading.serialized, reading.plan)
						if over := corpus.bufferViolations(t, reading, request.shape(), request.rows()); len(over) != 0 {
							t.Errorf("%s under %s reads more than its shape allows:\n%s", request.name, plan.name, strings.Join(over, "\n"))
						}
					})
				})
			}
		})
	}
}

func (request priorityListRequest) target(corpus listCorpus) string {
	if request.v2 {
		return "/api/v2/issues?advances=" + corpus.priorities[0] + request.query
	}
	return "/api/v1/issues?advances=" + corpus.priorities[0] + request.query
}

func (request priorityListRequest) listed(t *testing.T, target string, answer *httptest.ResponseRecorder) []displaymodel.IssueSummary {
	t.Helper()
	switch {
	case request.v2:
		listed := decodeBody[logPage[displaymodel.IssueSummary]](t, answer)
		if len(listed.Items) != priorityListPage || listed.Total == nil || *listed.Total != request.answers {
			t.Fatalf("%s answers %d issues of %v, want %d of %d", target, len(listed.Items), listed.Total, priorityListPage, request.answers)
		}
		return listed.Items
	case request.paged:
		page := decodeBody[displaymodel.IssueSummaryPage](t, answer)
		if len(page.Issues) != priorityListPage || page.Total != request.answers {
			t.Fatalf("%s answers %d issues of %d, want %d of %d", target, len(page.Issues), page.Total, priorityListPage, request.answers)
		}
		return page.Issues
	}
	issues := decodeBody[[]displaymodel.IssueSummary](t, answer)
	if len(issues) != request.answers {
		t.Fatalf("%s answers %d issues, want %d", target, len(issues), request.answers)
	}
	return issues
}

const priorityListProbeBlocks = 3

// viewerProjectsReads is how often one policy's dispatch_viewer_projects() reads projects: for whether one is private,
// and for their keys.
const viewerProjectsReads = 2

// viewerProjectsPlan finds what a policy asks first where it compares projects: whether everything is public to the
// reader. The hashed list or the lookup that follows it is not read while that holds, as it does for this corpus.
var viewerProjectsPlan = regexp.MustCompile(`\((InitPlan \d+)\)\.col1\)? OR \((?:ANY \([^()]* = \(hashed SubPlan |\(\(InitPlan \d+\)\.col1 \?& )`)

var initPlanName = regexp.MustCompile(`InitPlan \d+`)

type relationShape struct {
	full   int
	walks  []string
	ranges int
	probes int
}

var priorityListShapes = map[bool]map[string]relationShape{
	false: {
		"issues":                        {full: 1},
		"priority_members":              {full: 2, ranges: 1},
		"artifacts":                     {full: 1},
		"issue_resolved":                {full: 1},
		"priority_tuples":               {full: 1},
		"issue_links":                   {full: 1},
		"priority_nodes":                {full: 2},
		"projects":                      {full: 1},
		"delivery_rank_issue_revisions": {probes: 1},
	},
	true: {
		"issues":                        {probes: 2},
		"priority_members":              {walks: []string{"priority_members_order", "priority_members_pkey"}, ranges: 1, probes: 1},
		"artifacts":                     {probes: 1},
		"issue_resolved":                {probes: 1},
		"priority_tuples":               {full: 1},
		"issue_links":                   {full: 1},
		"priority_nodes":                {full: 3, probes: 1},
		"projects":                      {probes: 1},
		"delivery_rank_issue_revisions": {probes: 1},
	},
}

var priorityListV2PageShape = func() map[string]relationShape {
	shape := maps.Clone(priorityListShapes[true])
	shape["issues"] = relationShape{walks: []string{"issues_list_order"}, probes: 2}
	return shape
}()

func (request priorityListRequest) shape() map[string]relationShape {
	if request.v2 {
		return priorityListV2PageShape
	}
	return priorityListShapes[request.paged]
}

func (request priorityListRequest) rows() int {
	if request.paged {
		return priorityListPage
	}
	return request.answers
}

func (c listCorpus) bufferViolations(t *testing.T, reading forcedPlanReading, shape map[string]relationShape, rows int) []string {
	t.Helper()
	touched, scanned, viewerLists := c.tableBlocks(t, reading)
	named := map[string]bool{}
	for table := range touched {
		named[table] = true
	}
	for table := range shape {
		named[table] = true
	}
	tables := slices.Sorted(maps.Keys(named))
	for _, row := range shape {
		for _, index := range row.walks {
			named[index] = true
		}
	}
	pages := c.pagesOf(t, slices.Collect(maps.Keys(named)))
	over := []string{}
	for _, table := range tables {
		row := shape[table]
		bound := int64(row.full)*pages[table] + int64((row.ranges+row.probes)*priorityListProbeBlocks*rows)
		if table == "projects" {
			bound += int64(viewerLists*viewerProjectsReads) * pages[table]
		}
		widest := int64(0)
		for _, index := range row.walks {
			widest = max(widest, pages[index])
		}
		bound += widest
		if touched[table] > float64(bound) {
			over = append(over, fmt.Sprintf("%s: %.0f blocks, over its bound of %d (%d full scans of its %d pages, a whole walk of the largest of %v (%d pages), %d range walks and %d probe nodes of %d rows at %d blocks each)",
				table, touched[table], bound, row.full, pages[table], row.walks, widest, row.ranges, row.probes, rows, priorityListProbeBlocks))
		}
	}
	if outside := reading.buffers() + reading.serialized - scanned; outside > 0 {
		over = append(over, fmt.Sprintf("outside every scan of a table: %.0f blocks, over its bound of 0 (%.0f sending the rows read; the rest a node above every scan read: the TOAST of the values it reads, among them)", outside, reading.serialized))
	}
	return over
}

// tableBlocks answers the blocks a plan reads of each table, their sum, and how many policies list the viewer's
// projects. PostgreSQL shows what a function reads on the node that calls it, which names no table.
func (c listCorpus) tableBlocks(t *testing.T, reading forcedPlanReading) (map[string]float64, float64, int) {
	t.Helper()
	touched, scanned := map[string]float64{}, 0.0
	indexes := []string{}
	for _, node := range reading.top.everyNode() {
		if node.IndexName != "" && node.RelationName == "" {
			indexes = append(indexes, node.IndexName)
		}
	}
	tableOf := c.indexTables(t, indexes)
	viewerProjects := map[string]bool{}
	conditions := func(node analyzedNode) string { return node.Filter + " " + node.IndexCond + " " + node.OneTimeFilter }
	for _, node := range reading.top.everyNode() {
		for _, named := range viewerProjectsPlan.FindAllStringSubmatch(conditions(node), -1) {
			viewerProjects[cmp.Or(named[1], named[2])] = true
		}
	}
	tableRead := func(node analyzedNode) string {
		switch {
		case node.NodeType == "Result" && viewerProjects[node.SubplanName], strings.Contains(node.OneTimeFilter, "dispatch_projects_cover_all("):
			return "projects"
		case node.FunctionName == "dispatch_issue_rank_revisions":
			return "delivery_rank_issue_revisions"
		case node.RelationName == "" && node.IndexName != "":
			return tableOf[node.IndexName]
		}
		return node.RelationName
	}
	type initPlan struct {
		blocks float64
		holder string
	}
	initPlans := map[string]initPlan{}
	for _, node := range reading.top.everyNode() {
		for _, child := range node.Plans {
			if name := initPlanName.FindString(child.SubplanName); name != "" {
				initPlans[name] = initPlan{child.SharedHitBlocks + child.SharedReadBlocks, tableRead(node)}
			}
		}
	}
	book := func(table string, blocks float64) {
		touched[table] += blocks
		scanned += blocks
	}
	for _, node := range reading.top.everyNode() {
		table := tableRead(node)
		if table == "" {
			continue
		}
		book(table, ownBuffers(node))
		// EXPLAIN counts an init plan's blocks in the node that first asks for its value too, and
		// ownBuffers takes them off the node that holds it.
		for _, name := range initPlanName.FindAllString(conditions(node), -1) {
			plan, unread := initPlans[name]
			if !unread || slices.ContainsFunc(node.Plans, func(child analyzedNode) bool { return child.SubplanName == name }) {
				continue
			}
			book(table, -plan.blocks)
			if plan.holder != "" {
				book(plan.holder, plan.blocks)
			}
			delete(initPlans, name)
		}
	}
	return touched, scanned, len(viewerProjects)
}

func (c listCorpus) pagesOf(t *testing.T, names []string) map[string]int64 {
	t.Helper()
	rows, err := c.database.Pool.Query(context.Background(),
		"select relname, pg_relation_size(oid) / current_setting('block_size')::bigint from pg_class where relname = any($1) and relkind in ('r', 'i')", names)
	if err != nil {
		t.Fatalf("read the pages of %v: %v", names, err)
	}
	defer rows.Close()
	pages := map[string]int64{}
	for rows.Next() {
		var name string
		var held int64
		if err := rows.Scan(&name, &held); err != nil {
			t.Fatalf("read the pages of %v: %v", names, err)
		}
		pages[name] = held
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the pages of %v: %v", names, err)
	}
	return pages
}

func (c listCorpus) indexTables(t *testing.T, indexes []string) map[string]string {
	t.Helper()
	rows, err := c.database.Pool.Query(context.Background(),
		"select i.relname, r.relname from pg_index x join pg_class i on i.oid = x.indexrelid join pg_class r on r.oid = x.indrelid where i.relname = any($1)", indexes)
	if err != nil {
		t.Fatalf("read the tables of %v: %v", indexes, err)
	}
	defer rows.Close()
	tables := map[string]string{}
	for rows.Next() {
		var index, table string
		if err := rows.Scan(&index, &table); err != nil {
			t.Fatalf("read the tables of %v: %v", indexes, err)
		}
		tables[index] = table
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the tables of %v: %v", indexes, err)
	}
	return tables
}

// If this test fails because it is brittle, delete it.
func TestTheListsBufferBoundFailsEachPlantedRead(t *testing.T) {
	t.Parallel()
	corpus := seedListCorpus(t)
	forced := newForcedPlan(t, corpus.database, "force_custom_plan")
	for _, plant := range []struct {
		name       string
		request    priorityListRequest
		wrap       string
		names      string
		serialized bool
	}{
		{"a second pass over the issues heap", priorityListRequests[0],
			"select listed.*, planted.read from (%s) listed cross join (select sum(length(title)) as read from issues) planted", "issues: ", false},
		{"a read of every issue's TOAST above every scan", priorityListRequests[0],
			"select listed.*, planted.read from (%s) listed cross join (select sum(length(search)) as read from issues) planted", "outside every scan of a table: ", false},
		{"a list that returns every issue's TOAST", priorityListRequests[0],
			"select listed.*, returned.search from (%s) listed join issues returned on returned.key = listed.key", "outside every scan of a table: ", true},
		{"a page that reads every issue", priorityListRequests[2],
			"select listed.*, planted.read from (%s) listed cross join (select sum(length(title)) as read from issues) planted", "issues: ", false},
		{"a list that asks for the rank revision of one issue at a time", priorityListRequests[0],
			"select listed.*, public.dispatch_issue_rank_revision(listed.key) as planted from (%s) listed", "outside every scan of a table: ", false},
		{"a list that calls the rank revisions' reader once for each issue", priorityListRequests[0],
			"select listed.*, planted.revision as planted from (%s) listed cross join lateral public.dispatch_issue_rank_revisions(array[listed.key]) planted",
			"delivery_rank_issue_revisions: ", false},
	} {
		t.Run(plant.name, func(t *testing.T) {
			target := plant.request.target(corpus)
			answer, statement := listingRequest(t, forced.handler, forced.trace, target)
			plant.request.listed(t, target, answer)
			planted := speedStatement{sql: fmt.Sprintf(plant.wrap, statement.sql), arguments: statement.arguments}
			reading := forced.explainPlanted(t, planted)
			over := corpus.bufferViolations(t, reading, plant.request.shape(), plant.request.rows())
			if !slices.ContainsFunc(over, func(line string) bool { return strings.HasPrefix(line, plant.names) }) {
				t.Errorf("the planted read %q is not caught by the buffer arm by %q: its violations are %q; the plan:\n%s",
					plant.name, strings.TrimSuffix(plant.names, ": "), over, reading.plan)
			}
			if plant.serialized && reading.serialized == 0 {
				t.Errorf("the planted read %q returns every issue's search vector, and sending its rows read no shared buffer: the arm does not see the TOAST a read returns", plant.name)
			}
			t.Logf("%s is caught: %s", plant.name, strings.Join(over, "; "))
		})
	}
}

func TestAPriorityListAnswersWhileAWriterHoldsItsTables(t *testing.T) {
	t.Parallel()
	corpus := seedListCorpus(t)
	forced := newForcedPlan(t, corpus.database, "force_custom_plan")
	for _, request := range priorityListRequests {
		t.Run(request.name, func(t *testing.T) {
			target := request.target(corpus)
			answer, statement := listingRequest(t, forced.handler, forced.trace, target)
			listed := request.listed(t, target, answer)
			warmed := forced.warm(t, target, time.Now(), time.Hour)
			tables := corpus.planTables(t, forced.explain(t, statement, warmed))
			for _, read := range []struct {
				name    string
				planted bool
			}{
				{"the server's read", false},
				{"a read that first takes SHARE on issues", true},
			} {
				t.Run(read.name, func(t *testing.T) {
					serverRequest := newDispatchRequest(t, http.MethodGet, target, nil, "alice")
					run := func() error {
						response := httptest.NewRecorder()
						forced.handler.ServeHTTP(response, serverRequest)
						if response.Code != http.StatusOK {
							return fmt.Errorf("read %s: status %d: %.300s", target, response.Code, response.Body.String())
						}
						return nil
					}
					if read.planted {
						run = forced.readTakingShare(statement)
					}
					blocked := corpus.readWhileAWriterHolds(t, forced, tables, listed[0].Key, run)
					switch {
					case read.planted && !strings.Contains(blocked, "ShareLock on issues"):
						t.Errorf("the planted read waits on %q, want the lock arm to name its ShareLock on issues", blocked)
					case !read.planted && blocked != "":
						t.Errorf("%s waits while a writer holds the tables its plan reads (%v): it waits on %s", request.name, tables, blocked)
					}
				})
			}
		})
	}
}

func (c listCorpus) planTables(t *testing.T, reading forcedPlanReading) []string {
	t.Helper()
	touched, _, _ := c.tableBlocks(t, reading)
	return slices.Sorted(maps.Keys(touched))
}

func (p forcedPlan) readTakingShare(statement speedStatement) func() error {
	return func() error {
		ctx := context.Background()
		tx, err := beginAsRequest(p.server)
		if err != nil {
			return fmt.Errorf("begin the planted read: %w", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, "lock table issues in share mode"); err != nil {
			return fmt.Errorf("take SHARE on issues: %w", err)
		}
		rows, err := tx.Query(ctx, statement.sql, statement.arguments...)
		if err != nil {
			return fmt.Errorf("run the planted read: %w", err)
		}
		rows.Close()
		return rows.Err()
	}
}

func (c listCorpus) readWhileAWriterHolds(t *testing.T, forced forcedPlan, tables []string, key string, read func() error) string {
	t.Helper()
	ctx := context.Background()
	reader := requestBackend(t, forced.server)
	writer, err := c.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the writer: %v", err)
	}
	ended := false
	end := func() {
		if !ended {
			ended = true
			if err := writer.Rollback(ctx); err != nil {
				t.Errorf("end the writer: %v", err)
			}
		}
	}
	defer end()
	for _, table := range tables {
		if _, err := writer.Exec(ctx, "lock table "+pgIdentifier(table)+" in row exclusive mode"); err != nil {
			t.Fatalf("take ROW EXCLUSIVE on %s: %v", table, err)
		}
	}
	var held int
	if err := writer.QueryRow(ctx, "select 1 from issues where key = $1 for no key update", key).Scan(&held); err != nil {
		t.Fatalf("take the row lock of issue %s: %v", key, err)
	}

	done := make(chan error, 1)
	go func() { done <- read() }()
	answered, early := storetest.WaitForQueuedBehind(t, writer, reader, done)
	if early {
		if answered != nil {
			t.Errorf("the read while a writer held its tables failed: %v", answered)
		}
		return ""
	}
	var blocked string
	if err := writer.QueryRow(ctx, `select coalesce(string_agg(mode || ' on ' || coalesce(relation::regclass::text, locktype), ', '), 'no lock')
		from pg_locks where pid = $1 and not granted`, reader).Scan(&blocked); err != nil {
		t.Fatalf("name what backend %d waits on: %v", reader, err)
	}
	end()
	if err := testwait.Receive(t, "the read's end once the writer ended", done); err != nil {
		t.Errorf("the read while a writer held its tables failed once the writer ended: %v", err)
	}
	return blocked
}

func pgIdentifier(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}
