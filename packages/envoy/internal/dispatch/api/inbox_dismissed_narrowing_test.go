package api

import (
	"context"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/explaintest"
)

// The plan TestScanRowsReadsEveryScanNodeOfAPlan reads (testdata/explain-scan-kinds.json) was
// captured from the pod's PostgreSQL 18. The database was one that seedDismissedNarrowing made,
// kept for the capture. The command was:
//
//	psql "<the seeded test database>" -X -A -t -q -c "set enable_seqscan = off" -c "explain (analyze, format json) with marks as materialized (select thread_id, read_through from user_threads where login = 'alice' and dismissed_at > now() - interval '30 minutes') select m.thread_id, (select count(*) from comments c where c.reply_to = m.thread_id) as replies, (select count(*) from marks) as total from marks m"
//
// The page's plans are read live, at 1,000 dismissed threads and at 250.

const (
	dismissedNarrowingReplies  = 960
	dismissedNarrowingAgents   = 40
	dismissedNarrowingTieFirst = 196
	dismissedNarrowingTieLast  = 205
	// Both piles keep the same 40 Agent roots and at least 200 Reply threads.
	dismissedNarrowingFewer = 250
	dismissedNarrowingQuery = "?kind=reply,agent&state=dismissed"
)

// The Dismissed view answers full pages until the cursor after the fifth page reads no row.
// A `limit` is not a query parameter of this state. The two SQL statements that cut the page
// are explained with the arguments the route sent: their generic plans must read no more rows
// at 1,000 dismissed threads than at 250.
func TestTheDismissedNarrowingAnswersAtMostOnePage(t *testing.T) {
	t.Parallel()
	shape := seedDismissedNarrowing(t)
	want := dismissedNarrowingOrder(t, shape)
	if len(want) != dismissedNarrowingReplies+dismissedNarrowingAgents {
		t.Fatalf("the seed dismissed %d threads, want %d", len(want), dismissedNarrowingReplies+dismissedNarrowingAgents)
	}

	for _, limit := range []string{"", "1", "200", "500"} {
		query := dismissedNarrowingQuery + "&limit=" + url.QueryEscape(limit)
		refused := dispatchRequest(t, shape.handler, http.MethodGet, "/api/v1/me/replies"+query, nil, dismissedScaleLogin)
		if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), `"code":"INVALID_QUERY"`) ||
			!strings.Contains(refused.Body.String(), "limit") {
			t.Fatalf("%s: status=%d body=%s, want 400 INVALID_QUERY naming limit", query, refused.Code, refused.Body.String())
		}
	}

	query := dismissedNarrowingQuery
	for start := 0; start <= len(want); start += myRepliesDismissedPage {
		page := getMyReplies(t, shape.handler, dismissedScaleLogin, query)
		number := start/myRepliesDismissedPage + 1
		end := min(start+myRepliesDismissedPage, len(want))
		if page.Limit != myRepliesDismissedPage || page.Total != end-start || len(page.Rows) != end-start {
			t.Fatalf("page %d answers %d rows, total %d and limit %d; want %d rows and total with limit %d",
				number, len(page.Rows), page.Total, page.Limit, end-start, myRepliesDismissedPage)
		}
		got := make([]string, len(page.Rows))
		for i, row := range page.Rows {
			got[i] = row.Kind + ":" + row.ThreadID
		}
		if !slices.Equal(got, want[start:end]) {
			t.Fatalf("page %d answers %v, want %v in dismissal order (ties by id)", number, got, want[start:end])
		}
		if start == len(want) {
			if page.NextCursor != "" {
				t.Fatalf("empty page %d names another cursor: %q", number, page.NextCursor)
			}
		} else if page.NextCursor == "" {
			t.Fatalf("full page %d names no next cursor", number)
		}
		query = dismissedNarrowingQuery + "&cursor=" + url.QueryEscape(page.NextCursor)
	}

	all := explainDismissedNarrowing(t, shape, "the first page with 1,000 dismissed")
	putBackOldestReplies(t, shape, len(want)-dismissedNarrowingFewer)
	if fewer := dismissedNarrowingOrder(t, shape); len(fewer) != dismissedNarrowingFewer {
		t.Fatalf("after the put-back %d threads stand dismissed, want %d", len(fewer), dismissedNarrowingFewer)
	}
	few := explainDismissedNarrowing(t, shape, "the first page with 250 dismissed")
	t.Logf("the first page's statements read %.0f rows with %d dismissed and %.0f with %d", all, len(want), few, dismissedNarrowingFewer)
	if all > few {
		t.Fatalf("the first page's statements read %.0f rows with %d dismissed threads and %.0f with %d, want no more with the larger pile",
			all, len(want), few, dismissedNarrowingFewer)
	}
}

// The scale seed dismisses Reply threads one minute apart and Agent roots ten minutes apart.
// Give ranks 196 through 205 one timestamp, so paging must break a tie across the first edge.
func seedDismissedNarrowing(t *testing.T) *dismissedScaleShape {
	t.Helper()
	// Keep the regular Inbox threads alongside both dismissal piles. With only the
	// dismissed seed in this table, PostgreSQL can choose to scan the entire table
	// for the small pile instead of using the partial index the scale test holds.
	trace := &dismissedScaleTrace{}
	handler, database, _ := newTestServer(t, testServerOptions{tracer: trace})
	shape := &dismissedScaleShape{
		name: "one page", handler: handler, database: database, trace: trace,
		dismissedReplies: dismissedNarrowingReplies, dismissedAgents: dismissedNarrowingAgents,
	}
	if err := seedDismissedScale(t.Context(), io.Discard, shape); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	var tied, agents int
	if err := database.Pool.QueryRow(ctx, `
		with ordered as (
			select kind, id, at, row_number() over (order by at desc, id desc) as n
			from (`+dismissedNarrowingMarks+`) marked
		), tie as (
			select at from ordered where n = $2
		), threads as (
			update user_threads u set dismissed_at = (select at from tie)
			from ordered o
			where o.n between $2 and $3 and o.kind <> 'agent' and u.login = $1 and u.thread_id = o.id
			returning 1
		), roots as (
			update user_agent_thread_dismissed d set dismissed_at = (select at from tie)
			from ordered o
			where o.n between $2 and $3 and o.kind = 'agent' and d.login = $1 and d.message_id = o.id
			returning 1
		)
		select (select count(*) from threads) + (select count(*) from roots), (select count(*) from roots)
	`, dismissedScaleLogin, dismissedNarrowingTieFirst, dismissedNarrowingTieLast).Scan(&tied, &agents); err != nil {
		t.Fatalf("tie the threads across the first page's edge: %v", err)
	}
	if tied != dismissedNarrowingTieLast-dismissedNarrowingTieFirst+1 || agents == 0 || agents == tied {
		t.Fatalf("tied %d threads, %d of them Agent roots, want %d of both kinds", tied, agents, dismissedNarrowingTieLast-dismissedNarrowingTieFirst+1)
	}
	if _, err := database.Pool.Exec(ctx, "vacuum analyze"); err != nil {
		t.Fatalf("analyze the seed: %v", err)
	}
	return shape
}

const dismissedNarrowingMarks = `
	select dismissed_at as at, kind, thread_id as id from user_threads
	where login = $1 and dismissed_at is not null
	union all
	select dismissed_at, 'agent', message_id from user_agent_thread_dismissed where login = $1`

func dismissedNarrowingOrder(t *testing.T, shape *dismissedScaleShape) []string {
	t.Helper()
	order, err := dismissedScaleStrings(t.Context(), shape, `
		select kind || ':' || id::text from (`+dismissedNarrowingMarks+`) marked
		order by at desc, id desc`, dismissedScaleLogin)
	if err != nil {
		t.Fatal(err)
	}
	return order
}

func putBackOldestReplies(t *testing.T, shape *dismissedScaleShape, count int) {
	t.Helper()
	ctx := context.Background()
	tag, err := shape.database.Pool.Exec(ctx, `
		update user_threads set dismissed_at = null
		where login = $1 and thread_id in (
			select thread_id from user_threads
			where login = $1 and dismissed_at is not null
			order by dismissed_at, thread_id limit $2
		)`, dismissedScaleLogin, count)
	if err != nil {
		t.Fatalf("put back %d threads: %v", count, err)
	}
	if tag.RowsAffected() != int64(count) {
		t.Fatalf("put back %d threads, want %d", tag.RowsAffected(), count)
	}
	if _, err := shape.database.Pool.Exec(ctx, "vacuum analyze"); err != nil {
		t.Fatalf("analyze after the put-back: %v", err)
	}
}

// Explain both page statements exactly as sent. The Reply half reads the partial Dismissed
// index under either plan; sum the actual rows of the two generic plans as scanRowsOf counts them.
func explainDismissedNarrowing(t *testing.T, shape *dismissedScaleShape, name string) float64 {
	t.Helper()
	ctx := t.Context()
	if _, err := runDismissedScaleFirstPage(context.WithValue(ctx, dismissedScaleTraced{}, true), shape); err != nil {
		t.Fatal(err)
	}
	sent := shape.trace.take()
	connection, err := shape.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for %s: %v", name, err)
	}
	defer connection.Release()

	var rows float64
	for _, arm := range []struct{ name, sql string }{
		{"Reply", myRepliesDismissedPageQuery},
		{"Agent", myAgentDismissedRowsQuery},
	} {
		index := slices.IndexFunc(sent, func(statement dismissedScaleSent) bool { return statement.sql == arm.sql })
		if index == -1 {
			t.Fatalf("%s did not send the %s page statement", name, arm.name)
		}
		statement := sent[index]
		if statement.err != nil {
			t.Fatalf("%s's %s page statement failed: %v", name, arm.name, statement.err)
		}
		for _, plan := range []struct {
			name    string
			generic bool
		}{
			{"custom", false},
			{"generic", true},
		} {
			label := name + " / " + arm.name + " / " + plan.name
			work, explained, _, err := countDismissedScale(ctx, io.Discard, connection.Conn(), label, statement.sql, statement.args, plan.generic)
			if err != nil {
				t.Fatal(err)
			}
			if int64(work.answered) != statement.rows {
				t.Fatalf("%s answers %.0f rows, want %d from the route's trace", label, work.answered, statement.rows)
			}
			if arm.sql == myRepliesDismissedPageQuery {
				if !planReadsIndex(t, explained, "user_threads_dismissed_covering") || explaintest.SeqScansRelation(t, explained, "user_threads") {
					t.Errorf("%s must read the covering dismissal index and not scan user_threads:\n%s", label, explained)
				}
			}
			nodes := explaintest.Nodes(t, explained)
			scanned := scanRowsOf(nodes)
			t.Logf("%s: %.0f rows visited by scan nodes", label, scanned)
			for _, node := range nodes {
				if strings.HasSuffix(node.Type, " Scan") && (node.RowsRemovedByFilter != 0 || node.RowsRemovedByIndexRecheck != 0) {
					t.Logf("%s: %s rejected %.0f by filter and %.0f by recheck per loop, in %.0f loops",
						label, node, node.RowsRemovedByFilter, node.RowsRemovedByIndexRecheck, node.Loops)
				}
			}
			if plan.generic {
				rows += scanned
			}
		}
	}
	return rows
}

// scanRowsOf counts the rows each scan node of an analyzed plan visited, including the rows
// it rejected, over every loop and at any depth. PostgreSQL reports each count per loop.
func scanRowsOf(nodes []explaintest.Node) float64 {
	rows := 0.0
	for _, node := range nodes {
		if strings.HasSuffix(node.Type, " Scan") {
			rows += rowsVisitedByScan(node)
		}
	}
	return math.Round(rows)
}

func rowsVisitedByScan(node explaintest.Node) float64 {
	return (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck) * node.Loops
}

// F1: scanRowsOf over a plan PostgreSQL 18 wrote (the command at the top of this file). The plan
// holds every kind of node the walk must reach: an InitPlan and a SubPlan under the top node, a
// CTE scan, a bitmap heap scan over a bitmap index scan, and an index-only scan. The SubPlan runs
// once a row, so its loops count. The count was read off the fixture by hand, scan by scan:
//
//	CTE Scan on marks m                                28 rows x 1 loop    28
//	Bitmap Heap Scan on user_threads (CTE marks)       28 rows x 1 loop    28
//	Bitmap Index Scan on user_threads_dismissed        28 rows x 1 loop    28
//	CTE Scan on marks (InitPlan 3)                     28 rows x 1 loop    28
//	Index Only Scan using comments_reply_to (SubPlan)   1 row  x 28 loops  28
//
// The two Aggregate nodes read no rows of their own, so they are not counted.
// The explaintest captures also hold real rejected rows: a CTE scan filters out 3,532 rows
// in verbose_buffers.json, and the lossy heap scan rechecks and rejects 934,983 in bitmap_recheck.json.
func TestScanRowsReadsEveryScanNodeOfAPlan(t *testing.T) {
	t.Parallel()
	for _, fixture := range []struct {
		file string
		rows float64
	}{
		{filepath.Join("testdata", "explain-scan-kinds.json"), 140},
		{filepath.Join("..", "..", "explaintest", "testdata", "verbose_buffers.json"), 11841},
		{filepath.Join("..", "..", "explaintest", "testdata", "bitmap_recheck.json"), 2933781},
	} {
		raw, err := os.ReadFile(fixture.file)
		if err != nil {
			t.Fatalf("read %s: %v", fixture.file, err)
		}
		if rows := scanRowsOf(explaintest.Nodes(t, explaintest.OnePlan(t, raw))); rows != fixture.rows {
			t.Errorf("%s: scanRowsOf = %.0f, want %.0f", fixture.file, rows, fixture.rows)
		}
	}
}
