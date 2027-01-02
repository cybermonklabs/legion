//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/explaintest"
)

func TestIssueTimelineChildSpansPlan(t *testing.T) {
	t.Parallel()
	const (
		children        = 100
		marksPerIssue   = 20
		unrelatedIssues = 900
		noisePerChild   = 40
		wantRows        = children * marksPerIssue
		unrelatedMarks  = unrelatedIssues * marksPerIssue
		irrelevantRows  = children * noisePerChild
		marker          = "/* timeline child status marks */"
		index           = "events_issue_status_marks"
	)
	recorder := &storetest.StatementArgsRecorder{}
	tour := testserver.NewRouteTourTracing(t, recorder)
	parent := tour.Issue(t)
	project := tour.ProjectOf(t, parent)
	apitest.SeedExec(t, tour.Database, "seed timeline children and unrelated issues", `
		insert into issues (key, project_key, number, title, status, parent_key, created_by, rank)
		select $1 || '-' || n, $1, n, 'Fixture issue ' || n, 'in_progress',
		       case when n <= $3 + 1 then $2 end, '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
		from generate_series(2, 1 + $3::int + $4::int) n`, project, parent.Key, children, unrelatedIssues)
	apitest.SeedExec(t, tour.Database, "seed status marks and irrelevant events", `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select i.key, n,
		       case when n <= $3 or n % 2 <> 0 then 'issue.updated' else 'comment.created' end,
		       '{"kind":"user","id":"alice"}',
		       case when n <= $3 or n % 2 = 0 then '{"status":"in_progress"}'::jsonb else '{}'::jsonb end,
		       false, now() - interval '1 day' + n * interval '1 second'
		from issues i
		cross join lateral generate_series(1, $3::int + case when i.parent_key = $2 then $4::int else 0 end) n
		where i.project_key = $1 and i.key <> $2`, project, parent.Key, marksPerIssue, noisePerChild)
	apitest.SeedExec(t, tour.Database, "collect history fixture statistics", `analyze events, issues`)

	ctx := t.Context()
	var childCount, fewestMarks, mostMarks, otherMarks, irrelevant int
	if err := tour.Database.Pool.QueryRow(ctx, `
		with counts as (
		    select i.parent_key = $1 as child,
		           count(*) filter (where e.type like 'issue.%' and e.payload->>'status' is not null) as marks,
		           count(e.id) as events
		    from issues i left join events e on e.issue_key = i.key
		    where i.project_key = $2 and i.key <> $1
		    group by i.key
		)
		select count(*) filter (where child),
		       coalesce(min(marks) filter (where child), 0), coalesce(max(marks) filter (where child), 0),
		       coalesce(sum(marks) filter (where child is not true), 0)::bigint, coalesce(sum(events - marks), 0)::bigint
		from counts`, parent.Key, project).Scan(&childCount, &fewestMarks, &mostMarks, &otherMarks, &irrelevant); err != nil {
		t.Fatalf("count timeline history fixture: %v", err)
	}
	if childCount != children || fewestMarks != marksPerIssue || mostMarks != marksPerIssue || otherMarks != unrelatedMarks || irrelevant != irrelevantRows {
		t.Fatalf("history fixture has %d children with %d–%d marks each, %d unrelated marks and %d irrelevant events, want %d children with %d marks each, %d unrelated marks and %d irrelevant events",
			childCount, fewestMarks, mostMarks, otherMarks, irrelevant, children, marksPerIssue, unrelatedMarks, irrelevantRows)
	}

	request := timelineRequest(t, parent.Key, "alice")
	start := time.Now()
	response := tour.Serve(request)
	t.Logf("issue timeline request wall time (one request through the HTTP handler) = %v", time.Since(start))
	body := apitest.WantStatus(t, "read the timeline for the child history plan", response, http.StatusOK)
	sent := recorder.Matching(marker)
	if len(sent) != 1 {
		t.Fatalf("issue timeline sent %d child status history statements containing %q, want exactly one", len(sent), marker)
	}
	history := explaintest.Statement(sent[0])
	answer := timelineOf[struct {
		Children []struct {
			Spans []struct {
				Status  string     `json:"status"`
				EndedAt *time.Time `json:"ended_at"`
			} `json:"spans"`
		} `json:"child_issues"`
		Omitted int `json:"omitted_child_issues"`
	}](t, body)
	if len(answer.Children) != children || answer.Omitted != 0 {
		t.Fatalf("timeline returned %d children and omitted %d, want %d and 0", len(answer.Children), answer.Omitted, children)
	}
	for i, child := range answer.Children {
		if len(child.Spans) != 1 || child.Spans[0].Status != "in_progress" || child.Spans[0].EndedAt != nil {
			t.Fatalf("child %d history = %+v, want one ongoing in_progress span", i, child.Spans)
		}
	}
	if len(history.Args) != 1 {
		t.Fatalf("child status history has %d arguments, want one array of child keys", len(history.Args))
	}
	keys, ok := history.Args[0].([]string)
	if !ok {
		t.Fatalf("child status history argument has type %T, want []string", history.Args[0])
	}
	wantKeys := make([]string, children)
	for i := range wantKeys {
		wantKeys[i] = fmt.Sprintf("%s-%d", project, i+2)
	}
	slices.Sort(wantKeys)
	if !slices.Equal(slices.Sorted(slices.Values(keys)), wantKeys) {
		t.Fatalf("child status history argument has %d keys, want exactly the %d fixture children", len(keys), children)
	}

	checkRows := func(tb testing.TB, plan []byte, expected float64) {
		tb.Helper()
		reads := timelineChildSpanPlanReads(tb, plan)
		if reads.scans == 0 || reads.rows != expected || reads.matched != expected || reads.bitmap > expected {
			tb.Errorf("history plan ran %d event table scans, read %.0f event rows including filters and rechecks, matched %.0f, and read %.0f bitmap entries, want %.0f event rows through at least one scan with no discarded rows or extra bitmap entries:\n%s",
				reads.scans, reads.rows, reads.matched, reads.bitmap, expected, explaintest.Outline(tb, plan))
		}
	}
	pool := tour.Database.Pool
	oneChild := explaintest.Statement{SQL: history.SQL, Args: []any{keys[:1]}}
	control := explaintest.ExplainAfter(t, ctx, pool, []explaintest.Statement{
		{SQL: "set local enable_indexscan = off"},
		{SQL: "set local enable_indexonlyscan = off"},
		{SQL: "set local enable_bitmapscan = off"},
		{SQL: "set local enable_seqscan = on"},
		{SQL: "set local max_parallel_workers_per_gather = 0"},
	}, oneChild, "force_custom_plan", "json")
	controlReads := timelineChildSpanPlanReads(t, control)
	if !explaintest.SeqScansRelation(t, control, "events") || controlReads.rows < wantRows+unrelatedMarks+irrelevantRows || controlReads.matched != marksPerIssue {
		t.Fatalf("control for one child read %.0f events and matched %.0f, want a sequential scan reading all %d fixture events and matching %d:\n%s",
			controlReads.rows, controlReads.matched, wantRows+unrelatedMarks+irrelevantRows, marksPerIssue, explaintest.Outline(t, control))
	}
	explaintest.RequireControlFails(t, "the history query with index access disabled", "the control", "the bounded read from a scan of unrelated events", control, func(tb testing.TB) {
		checkRows(tb, control, marksPerIssue)
	})

	indexKeys := explaintest.NewIndexKeys(pool)
	for _, mode := range explaintest.PlanCacheModes {
		t.Run(mode, func(t *testing.T) {
			plan := explaintest.ExplainBuffered(t, t.Context(), pool, history, mode, "json")
			checkRows(t, plan, wantRows)
			if forbidden, _ := explaintest.UnprobedReads(t, indexKeys, plan, map[string]string{"events": index}); len(forbidden) != 0 {
				t.Errorf("history must probe %s by issue key: %v\n%s", index, forbidden, explaintest.Outline(t, plan))
			}
			if !t.Failed() {
				t.Logf("read %d history events through %s", wantRows, index)
			}
		})
	}

	var samples [5]time.Duration
	for trial := 0; trial <= len(samples); trial++ {
		start := time.Now()
		rows, err := pool.Query(ctx, history.SQL, history.Args...)
		if err != nil {
			t.Fatalf("replay captured history query: %v", err)
		}
		count := 0
		for rows.Next() {
			count++
		}
		elapsed := time.Since(start)
		if err := rows.Err(); err != nil || count != wantRows {
			t.Fatalf("drain captured history query: %d rows, want %d, error %v", count, wantRows, err)
		}
		if trial > 0 {
			samples[trial-1] = elapsed
		}
	}
	slices.Sort(samples[:])
	t.Logf("history SQL median wall time = %v (%d warm replays of the captured query, including row transfer and drain)", samples[len(samples)/2], len(samples))

	var httpSamples [5]time.Duration
	for trial := range httpSamples {
		request := timelineRequest(t, parent.Key, "alice")
		start := time.Now()
		response := tour.Serve(request)
		httpSamples[trial] = time.Since(start)
		apitest.WantStatus(t, "read the warmed child timeline", response, http.StatusOK)
	}
	slices.Sort(httpSamples[:])
	t.Logf("timeline HTTP median wall time = %v (%d warm requests)", httpSamples[len(httpSamples)/2], len(httpSamples))
}

type childSpanPlanReads struct {
	scans                 int
	rows, matched, bitmap float64
}

func timelineChildSpanPlanReads(t testing.TB, plan []byte) childSpanPlanReads {
	t.Helper()
	var reads childSpanPlanReads
	for _, scan := range explaintest.ScanReads(t, plan) {
		if scan.Node.Loops == 0 {
			continue
		}
		if scan.Relation != "events" {
			t.Errorf("history plan scanned an unrelated relation: %v", scan)
			continue
		}
		if scan.Node.Type == "Bitmap Index Scan" {
			reads.bitmap += scan.RowsRead
			continue
		}
		reads.scans++
		reads.rows += scan.RowsRead
		reads.matched += scan.Node.Rows * scan.Node.Loops
	}
	return reads
}
