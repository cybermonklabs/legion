package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const (
	dismissedScaleReplyPile      = 100_000
	dismissedScaleAgentPile      = 10_000
	dismissedScalePageReplies    = 180
	dismissedScalePageAgents     = 20
	dismissedScaleInboxReplies   = 540
	dismissedScaleInboxAgents    = 60
	dismissedScaleReadReplies    = 270
	dismissedScaleReadAgents     = 30
	dismissedScaleMarkAll        = 1_000
	dismissedScaleRuns           = 20
	dismissedScaleDismissRows    = 120
	dismissedScaleCursorDepth    = 50_000
	dismissedScaleWorkRatio      = 2.0
	dismissedScaleDismissedPages = 2.5
	dismissedScaleSession        = "01a1058e-f14f-7684-87eb-3dc885955552"
	dismissedScaleLogin          = "alice"
	dismissedScaleEnv            = "LEGION_SCALE_TEST"
)

const (
	dismissedScalePileAge   = 100_000
	dismissedScaleMarkAge   = 2_000
	dismissedScaleInboxAge  = 0
	dismissedScaleAgentAge  = 100_000
	dismissedScaleAgentStep = 10
)

const (
	dismissedScalePileLabel       = "dismissed"
	dismissedScaleInboxLabel      = "inbox"
	dismissedScaleMarkLabel       = "markall"
	dismissedScaleAgentPileLabel  = "dismissed agent"
	dismissedScaleAgentInboxLabel = "inbox agent"
)

type dismissedScaleShape struct {
	name             string
	handler          http.Handler
	database         *store.Store
	trace            *dismissedScaleTrace
	issue            string
	dismissedReplies int
	dismissedAgents  int
	deepCursor       string
	dismissRows      []string
	unreadThreads    []string
	unreadReplies    []string
}

type dismissedScaleRun func(context.Context, *testing.T, *dismissedScaleShape) time.Duration

// TestDismissedScaleHoldsTheInboxsReads is a14 itself: it seeds the three shapes, asserts each
// one's counts before it measures anything, sends each of the six operations' requests once and
// counts the work of every statement the request sent, explaining each at the pile's own size,
// times the six operations 20 runs each, and holds each operation's work to its bound
// (dismissedScaleBounds). The times are printed; no verdict reads them.
//
// It runs when LEGION_SCALE_TEST is 1, which is what a14's own command sets, and skips otherwise:
// seeding 110,000 rows three times over and taking 120 timed readings costs minutes, which no
// ordinary run of this package should pay.
func TestDismissedScaleHoldsTheInboxsReads(t *testing.T) {
	t.Parallel()
	if os.Getenv(dismissedScaleEnv) != "1" {
		t.Skipf("set %s=1 to run the dismissed-scale measurement", dismissedScaleEnv)
	}
	loaded := seedDismissedScale(t, "loaded", dismissedScaleReplyPile, dismissedScaleAgentPile)
	none := seedDismissedScale(t, "no dismissed", 0, 0)
	onePage := seedDismissedScale(t, "one page dismissed", dismissedScalePageReplies, dismissedScalePageAgents)

	operations := []struct {
		operation string
		run       dismissedScaleRun
		shapes    []*dismissedScaleShape
	}{
		{"state=inbox", runDismissedScaleInbox, []*dismissedScaleShape{loaded, none}},
		{"unread count", runDismissedScaleUnreadCount, []*dismissedScaleShape{loaded, none}},
		{"dismissed page 1", runDismissedScaleFirstPage, []*dismissedScaleShape{loaded, onePage}},
		{"dismissed page 50,000 deep", runDismissedScaleDeepPage, []*dismissedScaleShape{loaded}},
		{"120-thread dismiss", runDismissedScaleDismiss, []*dismissedScaleShape{loaded, none}},
		{"mark all read", runDismissedScaleMarkAll, []*dismissedScaleShape{loaded, none}},
	}
	sent := map[string][]dismissedScaleSent{}
	for _, measured := range operations {
		for _, shape := range measured.shapes {
			shape.trace.take()
			measured.run(context.WithValue(context.Background(), dismissedScaleTraced{}, true), t, shape)
			statements := shape.trace.take()
			if len(statements) == 0 {
				t.Fatalf("%s @ %s sent no statement the trace saw: nothing was measured", measured.operation, shape.name)
			}
			sent[measured.operation+" @ "+shape.name] = statements
		}
	}
	for _, shape := range []*dismissedScaleShape{loaded, none, onePage} {
		if _, err := shape.database.Pool.Exec(context.Background(), "vacuum analyze"); err != nil {
			t.Fatalf("vacuum %s after the recorded requests: %v", shape.name, err)
		}
	}

	work := map[string]dismissedScaleWork{}
	for _, measured := range operations {
		for _, shape := range measured.shapes {
			key := measured.operation + " @ " + shape.name
			work[key] = explainDismissedScale(t, shape, measured.operation, sent[key], shape == loaded)
		}
	}
	checkDismissedScaleUnreadPlan(t, loaded, sent["unread count @ loaded"], true)

	readings := map[string]dismissedScaleReading{}
	taken := []string{}
	record := func(operation string, shape *dismissedScaleShape, run dismissedScaleRun) {
		name := operation + " @ " + shape.name
		readings[name] = measureDismissedScale(t, shape, operation, run)
		taken = append(taken, name)
	}
	for _, shape := range []*dismissedScaleShape{loaded, none} {
		record("state=inbox", shape, runDismissedScaleInbox)
		record("unread count", shape, runDismissedScaleUnreadCount)
		record("dismissed page 1", shape, runDismissedScaleFirstPage)
		record("120-thread dismiss", shape, runDismissedScaleDismiss)
		record("mark all read", shape, runDismissedScaleMarkAll)
	}
	record("dismissed page 1", onePage, runDismissedScaleFirstPage)
	record("dismissed page 50,000 deep", loaded, runDismissedScaleDeepPage)

	t.Log("operation	plan	at the pile	at the baseline	rows x	buffer accesses x	statements	rows changed or locked	bound	p50 ms	p95 ms	baseline p50 ms")
	for _, held := range dismissedScaleBounds() {
		pile, ok := work[held.operation+" @ loaded"]
		if !ok {
			t.Fatalf("no count of %s", held.operation)
		}
		baseline := work[held.baselineOperation+" @ "+held.baselineShape]
		reading := readings[held.operation+" @ loaded"]
		against := readings[held.baselineOperation+" @ "+held.baselineShape]
		for _, plan := range held.plans(pile, baseline) {
			t.Logf("%s\t%s\t%s\t%s at %s\t%.2f\t%.2f\t%d against %d\t%d against %d\t%s\t%.1f\t%.1f\t%.1f",
				held.operation, plan.name, plan.pile, plan.baseline, held.baselineShape,
				plan.pile.rows/plan.baseline.rows, plan.pile.buffers/plan.baseline.buffers,
				pile.statements, baseline.statements, pile.effects, baseline.effects, held.bound(),
				msOf(reading.p50), msOf(reading.p95), msOf(against.p50))
		}
	}
	for _, name := range taken {
		reading := readings[name]
		t.Logf("%s\tp50 %.1f ms\tp95 %.1f ms\truns %v", name, msOf(reading.p50), msOf(reading.p95), reading.runs)
	}

	for _, held := range dismissedScaleBounds() {
		t.Run(held.operation, func(t *testing.T) {
			pile := work[held.operation+" @ loaded"]
			baseline := work[held.baselineOperation+" @ "+held.baselineShape]
			for _, plan := range held.plans(pile, baseline) {
				if plan.baseline.rows == 0 || plan.baseline.buffers == 0 || plan.pile.buffers == 0 {
					t.Fatalf("%s under %s counted %s at the pile and %s at %s: a count of nothing is a read this test could not see, so nothing was measured",
						held.operation, plan.name, plan.pile, plan.baseline, held.baselineShape)
				}
				rows, buffers := plan.pile.rows/plan.baseline.rows, plan.pile.buffers/plan.baseline.buffers
				if dismissedScaleOver(rows, held.rows) || dismissedScaleOver(buffers, held.buffers) {
					t.Errorf("%s under %s: %s at the pile against %s at %s (%s), %.2fx the rows and %.2fx the buffer accesses, want %s",
						held.operation, plan.name, plan.pile, plan.baseline, held.baselineShape, held.baselineOperation,
						rows, buffers, held.bound())
				}
			}
			if statements := float64(pile.statements) / float64(baseline.statements); dismissedScaleOver(statements, held.rows) {
				t.Errorf("%s sent %d statements at the pile against %d at %s (%s), %.2fx, want at most %.2fx",
					held.operation, pile.statements, baseline.statements, held.baselineShape, held.baselineOperation, statements, held.rows)
			}
			if pile.effects > int64(held.rows*float64(max(baseline.effects, 1))) {
				t.Errorf("%s's statements that are not reads changed or locked %d rows at the pile against %d at %s (%s), want at most %.2fx",
					held.operation, pile.effects, baseline.effects, held.baselineShape, held.baselineOperation, held.rows)
			}
		})
	}

	control, ok := dismissedScaleBoundOf("dismissed page 1")
	if !ok {
		t.Fatalf("no bound is named %q, so the negative control has nothing to be held against", "dismissed page 1")
	}
	dismissedScaleNegativeControl(t, loaded, work[control.operation+" @ loaded"].custom,
		work[control.baselineOperation+" @ "+control.baselineShape].custom, control)

	if _, err := loaded.database.Pool.Exec(t.Context(), `drop index user_threads_unread_covering`); err != nil {
		t.Fatalf("remove the covering index for the unread count control: %v", err)
	}
	checkDismissedScaleUnreadPlan(t, loaded, sent["unread count @ loaded"], false)
}

func checkDismissedScaleUnreadPlan(t *testing.T, shape *dismissedScaleShape, sent []dismissedScaleSent, wantCovered bool) {
	t.Helper()
	for _, statement := range sent {
		if statement.sql != myRepliesCountQuery {
			continue
		}
		connection, err := shape.database.Pool.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer connection.Release()
		for _, plan := range []struct {
			name    string
			generic bool
		}{{"custom", false}, {"generic", true}} {
			name := "unread Reply count, " + plan.name
			work, planJSON := countDismissedScale(t, connection.Conn(), name, statement.sql, statement.args, plan.generic)
			if work.answered != float64(statement.rows) || work.buffers <= 0 {
				t.Fatalf("%s: did not measure the route's count: %s, want %d answered rows", name, work, statement.rows)
			}
			found, covered := false, true
			for _, node := range explaintest.Nodes(t, planJSON) {
				if node.Relation == "user_threads" {
					found = true
					covered = covered && node.Type == "Index Only Scan" && node.Index == "user_threads_unread_covering"
				}
			}
			if !found || covered != wantCovered {
				t.Errorf("%s: reads user_threads=%t, uses only the covering index=%t, want a read with coverage=%t:\n%s",
					name, found, covered, wantCovered, planJSON)
			}
			t.Logf("%s: covering index only=%t, %.0f execution buffers", name, covered, work.buffers)
		}
		return
	}
	t.Fatal("the traced unread request did not send the Reply count")
}

func dismissedScaleBoundOf(operation string) (dismissedScaleHeld, bool) {
	for _, held := range dismissedScaleBounds() {
		if held.operation == operation {
			return held, true
		}
	}
	return dismissedScaleHeld{}, false
}

type dismissedScaleHeld struct {
	operation         string
	baselineOperation string
	baselineShape     string
	rows              float64
	buffers           float64
}

type dismissedScalePlanWork struct {
	name           string
	pile, baseline dismissedScaleCount
}

func (held dismissedScaleHeld) plans(pile, baseline dismissedScaleWork) []dismissedScalePlanWork {
	return []dismissedScalePlanWork{
		{"the plan made for its arguments", pile.custom, baseline.custom},
		{"the generic plan", pile.generic, baseline.generic},
	}
}

func (held dismissedScaleHeld) bound() string {
	limit := func(ratio float64) string {
		if ratio == 0 {
			return "recorded"
		}
		return fmt.Sprintf("at most %.2fx", ratio)
	}
	return fmt.Sprintf("rows %s, buffer accesses %s", limit(held.rows), limit(held.buffers))
}

func dismissedScaleOver(ratio, bound float64) bool {
	return bound > 0 && ratio > bound
}

func dismissedScaleBounds() []dismissedScaleHeld {
	return []dismissedScaleHeld{
		{"state=inbox", "state=inbox", "no dismissed", dismissedScaleWorkRatio, dismissedScaleWorkRatio},
		{"unread count", "unread count", "no dismissed", dismissedScaleWorkRatio, dismissedScaleWorkRatio},
		{"dismissed page 1", "dismissed page 1", "one page dismissed", dismissedScaleWorkRatio, dismissedScaleDismissedPages},
		{"dismissed page 50,000 deep", "dismissed page 1", "one page dismissed", dismissedScaleWorkRatio, dismissedScaleDismissedPages},
		{"120-thread dismiss", "120-thread dismiss", "no dismissed", dismissedScaleWorkRatio, 0},
		{"mark all read", "mark all read", "no dismissed", dismissedScaleWorkRatio, dismissedScaleWorkRatio},
	}
}

func runDismissedScaleInbox(ctx context.Context, t *testing.T, shape *dismissedScaleShape) time.Duration {
	t.Helper()
	taken, response := timeDismissedScaleRequest(ctx, t, shape, http.MethodGet,
		"/api/v1/me/replies?kind=reply,agent&state=inbox", nil)
	page := decodeDismissedScaleReplies(t, response)
	if len(page.Rows) != dismissedScaleInboxRows() {
		t.Fatalf("state=inbox answered %d rows, want the %d the seed holds", len(page.Rows), dismissedScaleInboxRows())
	}
	return taken
}

func runDismissedScaleUnreadCount(ctx context.Context, t *testing.T, shape *dismissedScaleShape) time.Duration {
	t.Helper()
	taken, response := timeDismissedScaleRequest(ctx, t, shape, http.MethodGet,
		"/api/v1/me/replies?kind=reply,agent&state=unread&limit=1", nil)
	page := decodeDismissedScaleReplies(t, response)
	if page.Total != dismissedScaleUnreadRows() {
		t.Fatalf("the Inbox count read answered total=%d, want %d", page.Total, dismissedScaleUnreadRows())
	}
	return taken
}

func runDismissedScaleFirstPage(ctx context.Context, t *testing.T, shape *dismissedScaleShape) time.Duration {
	t.Helper()
	taken, response := timeDismissedScaleRequest(ctx, t, shape, http.MethodGet,
		"/api/v1/me/replies?kind=reply,agent&state=dismissed", nil)
	page := decodeDismissedScaleReplies(t, response)
	want := min(shape.dismissedReplies+shape.dismissedAgents, myRepliesDismissedPage)
	if len(page.Rows) != want {
		t.Fatalf("the first Dismissed page answered %d rows, want %d", len(page.Rows), want)
	}
	return taken
}

func runDismissedScaleDeepPage(ctx context.Context, t *testing.T, shape *dismissedScaleShape) time.Duration {
	t.Helper()
	taken, response := timeDismissedScaleRequest(ctx, t, shape, http.MethodGet,
		"/api/v1/me/replies?kind=reply,agent&state=dismissed&cursor="+shape.deepCursor, nil)
	page := decodeDismissedScaleReplies(t, response)
	if len(page.Rows) != myRepliesDismissedPage {
		t.Fatalf("the page %d deep answered %d rows, want a full page",
			dismissedScaleCursorDepth, len(page.Rows))
	}
	return taken
}

func runDismissedScaleDismiss(ctx context.Context, t *testing.T, shape *dismissedScaleShape) time.Duration {
	t.Helper()
	rows := make([]string, 0, len(shape.dismissRows))
	for _, thread := range shape.dismissRows {
		rows = append(rows, inboxDismissReplyPrefix+thread)
	}
	body := dismissBody(t, shape.database, dismissedScaleLogin, rows)
	taken, response := timeDismissedScaleRequest(ctx, t, shape, http.MethodPost, "/api/v1/me/inbox/dismiss", body)
	if dismissed := decodeBody[inboxDismissResponse](t, response).Dismissed; dismissed != dismissedScaleDismissRows {
		t.Fatalf("the dismissal answered %d threads, want the %d it named", dismissed, dismissedScaleDismissRows)
	}
	restore := dismissDismissedScaleRestore(t, shape, rows)
	if restore != dismissedScaleDismissRows {
		t.Fatalf("the restore put back %d threads, want %d", restore, dismissedScaleDismissRows)
	}
	return taken
}

func runDismissedScaleMarkAll(ctx context.Context, t *testing.T, shape *dismissedScaleShape) time.Duration {
	t.Helper()
	asOf := dismissedScaleAsOf(t, shape)
	taken, response := timeDismissedScaleRequest(ctx, t, shape, http.MethodPost, "/api/v1/me/inbox/read",
		map[string]any{"read_through": asOf, "kind": []string{"reply", "agent"}})
	marked := decodeBody[inboxReadResponse](t, response).Marked
	if marked != dismissedScaleUnreadRows() {
		t.Fatalf("Mark all read marked %d threads, want the %d unread the seed holds",
			marked, dismissedScaleUnreadRows())
	}
	unmarkDismissedScale(t, shape)
	return taken
}

func dismissedScaleInboxRows() int {
	return dismissedScaleInboxReplies + dismissedScaleInboxAgents + dismissedScaleMarkAll
}

func dismissedScaleUnreadRows() int {
	return dismissedScaleInboxReplies - dismissedScaleReadReplies +
		dismissedScaleInboxAgents - dismissedScaleReadAgents + dismissedScaleMarkAll
}

func timeDismissedScaleRequest(
	ctx context.Context, t *testing.T, shape *dismissedScaleShape, method, target string, body any,
) (time.Duration, *httptest.ResponseRecorder) {
	t.Helper()
	var reader *strings.Reader
	if body == nil {
		reader = strings.NewReader("")
	} else {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode %s %s: %v", method, target, err)
		}
		reader = strings.NewReader(string(encoded))
	}
	request := httptest.NewRequestWithContext(ctx, method, target, reader)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", dismissedScaleLogin)
	response := httptest.NewRecorder()
	started := time.Now()
	shape.handler.ServeHTTP(response, request)
	taken := time.Since(started)
	if response.Code != http.StatusOK {
		t.Fatalf("%s %s on %s: status=%d body=%s", method, target, shape.name, response.Code, response.Body.String())
	}
	return taken, response
}

func decodeDismissedScaleReplies(t *testing.T, response *httptest.ResponseRecorder) displaymodel.MyRepliesResponse {
	t.Helper()
	var page displaymodel.MyRepliesResponse
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode the Inbox read: %v", err)
	}
	return page
}

func dismissedScaleAsOf(t *testing.T, shape *dismissedScaleShape) string {
	t.Helper()
	response := dispatchRequest(t, shape.handler, http.MethodGet,
		"/api/v1/me/replies?kind=reply,agent&state=unread&limit=1", nil, dismissedScaleLogin)
	if response.Code != http.StatusOK {
		t.Fatalf("read as_of on %s: status=%d body=%s", shape.name, response.Code, response.Body.String())
	}
	return decodeDismissedScaleReplies(t, response).AsOf.UTC().Format(time.RFC3339Nano)
}

func dismissDismissedScaleRestore(t *testing.T, shape *dismissedScaleShape, rows []string) int {
	t.Helper()
	response := dispatchRequest(t, shape.handler, http.MethodPost, "/api/v1/me/inbox/dismiss",
		map[string]any{"threads": rows, "restore": true}, dismissedScaleLogin)
	if response.Code != http.StatusOK {
		t.Fatalf("restore on %s: status=%d body=%s", shape.name, response.Code, response.Body.String())
	}
	return decodeBody[inboxDismissResponse](t, response).Dismissed
}

func unmarkDismissedScale(t *testing.T, shape *dismissedScaleShape) {
	t.Helper()
	ctx := context.Background()
	tag, err := shape.database.Pool.Exec(ctx, `
		update user_threads set read_through = replied_at - interval '1 minute'
		where login = $1 and thread_id = any($2::uuid[])
	`, dismissedScaleLogin, shape.unreadThreads)
	if err != nil {
		t.Fatalf("put the thread marks back: %v", err)
	}
	if tag.RowsAffected() != int64(len(shape.unreadThreads)) {
		t.Fatalf("put back %d thread marks, want %d", tag.RowsAffected(), len(shape.unreadThreads))
	}
	deleted, err := shape.database.Pool.Exec(ctx, `
		delete from user_agent_reply_read where login = $1 and reply_id = any($2::uuid[])
	`, dismissedScaleLogin, shape.unreadReplies)
	if err != nil {
		t.Fatalf("put the agent marks back: %v", err)
	}
	if deleted.RowsAffected() != int64(len(shape.unreadReplies)) {
		t.Fatalf("put back %d agent marks, want %d", deleted.RowsAffected(), len(shape.unreadReplies))
	}
}

type dismissedScaleReading struct {
	p50  time.Duration
	p95  time.Duration
	runs []time.Duration
}

func measureDismissedScale(
	t *testing.T, shape *dismissedScaleShape, operation string,
	run dismissedScaleRun,
) dismissedScaleReading {
	t.Helper()
	ctx := context.Background()
	run(ctx, t, shape)
	taken := make([]time.Duration, 0, dismissedScaleRuns)
	for range dismissedScaleRuns {
		taken = append(taken, run(ctx, t, shape))
	}
	sorted := slices.Clone(taken)
	slices.Sort(sorted)
	reading := dismissedScaleReading{
		p50:  nearestRank(sorted, 0.50),
		p95:  nearestRank(sorted, 0.95),
		runs: taken,
	}
	t.Logf("%s @ %s: p50 %.1f ms, p95 %.1f ms over %d runs",
		operation, shape.name, msOf(reading.p50), msOf(reading.p95), dismissedScaleRuns)
	return reading
}

func nearestRank(sorted []time.Duration, quantile float64) time.Duration {
	rank := int(math.Ceil(quantile*float64(len(sorted)))) - 1
	return sorted[max(rank, 0)]
}

func msOf(taken time.Duration) float64 {
	return float64(taken.Microseconds()) / 1000
}
