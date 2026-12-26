//go:build !race

package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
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
		listed := decodeBody[page[displaymodel.IssueSummary]](t, answer)
		if len(listed.Items) != priorityListPage || listed.Total != request.answers {
			t.Fatalf("%s answers %d issues of %d, want %d of %d", target, len(listed.Items), listed.Total, priorityListPage, request.answers)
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

func (request priorityListRequest) shape() map[string]relationShape {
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
	touched, scanned := c.tableBlocks(t, reading)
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

func (c listCorpus) tableBlocks(t *testing.T, reading forcedPlanReading) (map[string]float64, float64) {
	t.Helper()
	touched, scanned := map[string]float64{}, 0.0
	indexes := []string{}
	for _, node := range reading.top.everyNode() {
		if node.IndexName != "" && node.RelationName == "" {
			indexes = append(indexes, node.IndexName)
		}
	}
	tableOf := c.indexTables(t, indexes)
	for _, node := range reading.top.everyNode() {
		table := node.RelationName
		if table == "" && node.IndexName != "" {
			table = tableOf[node.IndexName]
		}
		if table == "" {
			continue
		}
		own := node.SharedHitBlocks + node.SharedReadBlocks
		for _, child := range node.Plans {
			own -= child.SharedHitBlocks + child.SharedReadBlocks
		}
		touched[table] += own
		scanned += own
	}
	return touched, scanned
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

			serverRequest := newDispatchRequest(t, http.MethodGet, target, nil, "alice")
			run := func() error {
				response := httptest.NewRecorder()
				forced.handler.ServeHTTP(response, serverRequest)
				if response.Code != http.StatusOK {
					return fmt.Errorf("read %s: status %d: %.300s", target, response.Code, response.Body.String())
				}
				return nil
			}
			if blocked := corpus.readWhileAWriterHolds(t, forced, tables, listed[0].Key, run); blocked != "" {
				t.Errorf("%s waits while a writer holds the tables its plan reads (%v): it waits on %s", request.name, tables, blocked)
			}
		})
	}
}

func (c listCorpus) planTables(t *testing.T, reading forcedPlanReading) []string {
	t.Helper()
	touched, _ := c.tableBlocks(t, reading)
	return slices.Sorted(maps.Keys(touched))
}

func (c listCorpus) readWhileAWriterHolds(t *testing.T, forced forcedPlan, tables []string, key string, read func() error) string {
	t.Helper()
	ctx := context.Background()
	var reader uint32
	if err := forced.store.Pool.QueryRow(ctx, "select pg_backend_pid()").Scan(&reader); err != nil {
		t.Fatalf("read the forced plan's backend: %v", err)
	}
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
