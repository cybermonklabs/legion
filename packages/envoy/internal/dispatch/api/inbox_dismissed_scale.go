package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// INFRA-450's a14: what the Inbox's reads cost once a person has dismissed a very great many
// threads. A dismissal keeps the row rather than deleting it, so the pile only grows, and the
// question this measures is the one the person it is for asked - whether reading the Inbox, or
// reading a page of what he has dismissed, gets slower as it does.
//
// The seed is his own shape, an order of magnitude past where he is: 100,000 dismissed Reply
// threads, 10,000 dismissed Agent threads, 600 undismissed threads (300 of them unread) and 1,000
// more unread threads for Mark all read to work over - 1,000 rather than a token number because he
// had 804 unread replies the morning this was written.
//
// Six operations: the whole Inbox read (state=inbox), the Inbox count's read
// (state=unread&limit=1), the first Dismissed page, a Dismissed page 50,000 rows deep, a dismissal
// naming 120 threads, and one Mark all read. Each is held to the work of every statement its
// request sends, by Postgres's own count, and timed over 20 runs for the reader.
//
// # Three shapes, and which bound each number is held to
//
// Every shape is seeded by the same code and differs only in the pile:
//
//   - no dismissed: no dismissed row at all. The ratio baseline for the four operations whose
//     answer is identical in both shapes - state=inbox, the unread count, the 120-thread dismiss
//     and the Mark all read - since those four read the same 1,600 undismissed rows either way.
//   - one page dismissed: 200 dismissed threads, exactly one full Dismissed page. The ratio
//     baseline for the two Dismissed reads, because with no dismissed row at all those two answer
//     nothing: a ratio against an answer of 0 rows measures the empty case rather than the pile,
//     and reporting it as a pass would say nothing. What the person's worry actually asks is not
//     "is reading a page slow" but "does a pile make reading a page slower", which is one page at
//     200 against one page at 110,000.
//   - loaded: the whole pile, 100,000 + 10,000.
//
// Each operation's work at the pile is held against its baseline's - the no-dismissed shape for
// four of them, the one-page shape for the two Dismissed reads. Its request is sent once on each
// shape with every statement the server sends recorded as sent (dismissedScaleTrace): the reads
// are run again under EXPLAIN (ANALYZE, BUFFERS) with the arguments they were sent, for the rows
// every plan node produced or threw away and the shared buffers it accessed, under both plans a
// connection runs a statement with; the rest - writes, row and advisory locks, the transaction's
// own begin and commit - are counted in number and in the rows they changed or locked
// (dismissedScaleWork). See dismissedScaleBounds for why the operations have different bounds.
//
// # What these numbers are, and what they are not
//
// The counts are Postgres's own, taken under EXPLAIN (ANALYZE, BUFFERS) on one connection: the rows
// each plan node handled and the pages it read, cached or not, and neither is a time. A busy box
// makes the same plan do the same work more slowly, and each shape's plans are made from the
// statistics its own vacuum analyze wrote, so the counts do not move with the box's load. When
// the operations were held to times instead - 250 ms on the p95 and twice the baseline's p50 -
// the box decided the ratio: at main 6ef60ff0ce, at a load of 187, the first Dismissed page read
// 7.25 times its baseline's p50, and on a cluster pod of its own 5.73 times (2026-11-22). There,
// the plan of that page's Agent half at the pile printed 27.4 ms of JIT compilation in a 31.9 ms
// run, where at one page its estimate stays under jit_above_cost and nothing is compiled; the
// compilation is CPU work outside every count, which a busy box stretches. It is the test
// database's alone: CI's image runs with jit on, and production runs without it, since Cloud SQL
// does not support PostgreSQL's LLVM JIT (benchtime.Open turns it off for the same reason).
//
// The times are still printed, so a reader can see what the operations took on the box that ran
// them; no verdict reads them. The time of record is the server's own: the clock runs around
// handler.ServeHTTP alone, with the request body encoded before it starts, so no client, no socket
// and no JSON encoding of the caller's is on it.
//
// One more thing the seed is: every row of user_threads belongs to one login, because the
// measurement is one person's pile. That is the pessimistic case for the planner's choice between
// a state's partial index and a scan of the table, since the login this read narrows by rules out
// nothing here, where in production it rules out everyone else's rows. A plan that scans
// user_threads at this seed may still read the index at the same pile size on a table many people
// write in; a plan that reads the index here reads it there too.
//
// Each shape is a new database, dropped when the command ends.
const (
	// The pile, as the measurement asks for it.
	dismissedScaleReplyPile = 100_000
	dismissedScaleAgentPile = 10_000
	// One full Dismissed page, in the pile's own proportion of the two kinds: the second
	// baseline's whole pile.
	dismissedScalePageReplies = 180
	dismissedScalePageAgents  = 20
	// The Inbox every shape holds: 600 undismissed threads, 300 of them unread, of both kinds.
	dismissedScaleInboxReplies = 540
	dismissedScaleInboxAgents  = 60
	dismissedScaleReadReplies  = 270
	dismissedScaleReadAgents   = 30
	// The unread threads Mark all read works over, beside those 300.
	dismissedScaleMarkAll = 1_000
	// The measurement itself.
	dismissedScaleRuns        = 20
	dismissedScaleDismissRows = 120
	dismissedScaleCursorDepth = 50_000
	// The bounds verification.md v17 holds each operation to, on the work its reads do rather
	// than the time they take (dismissedScaleBounds): twice its baseline's rows and buffer
	// accesses, with the two Dismissed reads' buffer accesses held to 2.5 times.
	dismissedScaleWorkRatio      = 2.0
	dismissedScaleDismissedPages = 2.5
	// The session every seeded Agent thread is answered by, and the login every row belongs to.
	dismissedScaleSession = "01a1058e-f14f-7684-87eb-3dc885955552"
	dismissedScaleLogin   = "alice"
)

// The minute band each seed's threads are aged into, so the pile is older than the Inbox and no
// two bands overlap: the pile's newest reply is 100,003 minutes old, the mark-all's 2,003 and the
// Inbox's 3.
const (
	dismissedScalePileAge   = 100_000
	dismissedScaleMarkAge   = 2_000
	dismissedScaleInboxAge  = 0
	dismissedScaleAgentAge  = 100_000
	dismissedScaleAgentStep = 10
)

// The bodies each seed writes, which is also how a later statement finds its own rows.
const (
	dismissedScalePileLabel       = "dismissed"
	dismissedScaleInboxLabel      = "inbox"
	dismissedScaleMarkLabel       = "markall"
	dismissedScaleAgentPileLabel  = "dismissed agent"
	dismissedScaleAgentInboxLabel = "inbox agent"
)

// dismissedScaleShape is one seeded database and the server over it, with the rows the
// measurement needs to name: the cursor a page 50,000 deep resumes from, the 120 rows one
// dismissal names, and the unread rows a Mark all read marks, which the next run puts back. trace
// records what the server sends on a marked request (dismissedScaleTrace).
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

// dismissedScaleRun is one operation's request on one shape, on ctx, answering the server's own
// time for it (timeDismissedScaleRequest).
type dismissedScaleRun func(context.Context, *dismissedScaleShape) (time.Duration, error)

// MeasureDismissedScale counts the work of six Inbox operations under both PostgreSQL plan
// modes. It reports real request latency but gates only statement, row and buffer counts.
func MeasureDismissedScale(ctx context.Context, out io.Writer, databaseURL string) (err error) {
	if databaseURL == "" {
		return errors.New("dismissed-scale requires --database-url naming a disposable PostgreSQL server")
	}
	loaded := &dismissedScaleShape{name: "loaded", dismissedReplies: dismissedScaleReplyPile, dismissedAgents: dismissedScaleAgentPile}
	none := &dismissedScaleShape{name: "no dismissed"}
	onePage := &dismissedScaleShape{name: "one page dismissed", dismissedReplies: dismissedScalePageReplies, dismissedAgents: dismissedScalePageAgents}
	for _, shape := range []*dismissedScaleShape{loaded, none, onePage} {
		trace := &dismissedScaleTrace{}
		fixture, openErr := openMeasurementFixture(ctx, databaseURL, trace, 20*time.Millisecond)
		if openErr != nil {
			return openErr
		}
		defer func(closeFixture func() error) {
			err = errors.Join(err, closeFixture())
		}(fixture.close)
		shape.trace, shape.database, shape.handler = trace, fixture.database, fixture.handler
		if err := seedDismissedScale(ctx, out, shape); err != nil {
			return err
		}
	}

	// What each operation's request sends, recorded on one untimed request of each: every
	// statement the server ran for it, whatever sent it (dismissedScaleTrace). The two write
	// routes put back what they changed, as their timed runs do, and each shape is then vacuumed
	// and analysed once, so the counts below read each shape on the statistics and pages that one
	// vacuum left, which nothing changes until the timed runs; a count taken after those would read
	// whatever autovacuum chose to clear by then.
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
			if _, err := measured.run(context.WithValue(ctx, dismissedScaleTraced{}, true), shape); err != nil {
				return err
			}
			statements := shape.trace.take()
			if len(statements) == 0 {
				return fmt.Errorf("%s @ %s sent no statement the trace saw: nothing was measured", measured.operation, shape.name)
			}
			sent[measured.operation+" @ "+shape.name] = statements
		}
	}
	for _, shape := range []*dismissedScaleShape{loaded, none, onePage} {
		if _, err := shape.database.Pool.Exec(ctx, "vacuum analyze"); err != nil {
			return fmt.Errorf("vacuum %s after the recorded requests: %w", shape.name, err)
		}
	}

	// The work and the plans. The plans the test names are asserted on the loaded shape alone:
	// with no dismissed row at all a scan of an empty table is the right plan and says nothing
	// about scale, so the other two shapes' plans are printed and nothing is held to them.
	work := map[string]dismissedScaleWork{}
	var failures error
	for _, measured := range operations {
		for _, shape := range measured.shapes {
			key := measured.operation + " @ " + shape.name
			counted, err := explainDismissedScale(ctx, out, shape, measured.operation, sent[key], shape == loaded)
			work[key] = counted
			failures = errors.Join(failures, err)
		}
	}
	failures = errors.Join(failures, checkDismissedScaleUnreadPlan(ctx, out, loaded, sent["unread count @ loaded"], true))

	// The readings, each the p50 and p95 of 20 runs, for the reader: what the operations took on
	// this box while it ran, which is a reading of the box as much as of the reads, so nothing is
	// held to them. The two Dismissed reads are timed on the no-dismissed shape as well, where they
	// answer nothing, so a reader can see what the empty case costs and why it is nobody's
	// baseline.
	readings := map[string]dismissedScaleReading{}
	taken := []string{}
	record := func(operation string, shape *dismissedScaleShape, run dismissedScaleRun) {
		name := operation + " @ " + shape.name
		reading, err := measureDismissedScale(ctx, out, shape, operation, run)
		if err != nil {
			failures = errors.Join(failures, fmt.Errorf("%s: %w", name, err))
			return
		}
		readings[name] = reading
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

	// The table, in one block, which is what goes in the pull request's comment: each operation's
	// work at the pile against its baseline's under both plans, the statements it sent and the
	// rows those that are not reads changed or locked, the bound it is held to, and the two times
	// beside them.
	fmt.Fprintln(out, "operation\tplan\tat the pile\tat the baseline\trows x\tbuffer accesses x\tstatements\trows changed or locked\tbound\tp50 ms\tp95 ms\tbaseline p50 ms")
	for _, held := range dismissedScaleBounds() {
		pile, ok := work[held.operation+" @ loaded"]
		if !ok {
			return errors.Join(failures, fmt.Errorf("no count of %s", held.operation))
		}
		baseline := work[held.baselineOperation+" @ "+held.baselineShape]
		reading := readings[held.operation+" @ loaded"]
		against := readings[held.baselineOperation+" @ "+held.baselineShape]
		for _, plan := range held.plans(pile, baseline) {
			fmt.Fprintf(out, "%s\t%s\t%s\t%s at %s\t%.2f\t%.2f\t%d against %d\t%d against %d\t%s\t%.1f\t%.1f\t%.1f\n",
				held.operation, plan.name, plan.pile, plan.baseline, held.baselineShape,
				plan.pile.rows/plan.baseline.rows, plan.pile.buffers/plan.baseline.buffers,
				pile.statements, baseline.statements, pile.effects, baseline.effects, held.bound(),
				msOf(reading.p50), msOf(reading.p95), msOf(against.p50))
		}
	}
	for _, name := range taken {
		reading := readings[name]
		fmt.Fprintf(out, "%s\tp50 %.1f ms\tp95 %.1f ms\truns %v\n", name, msOf(reading.p50), msOf(reading.p95), reading.runs)
	}

	// Compare like plan modes. Report every bound violation before returning.
	for _, held := range dismissedScaleBounds() {
		pile := work[held.operation+" @ loaded"]
		baseline := work[held.baselineOperation+" @ "+held.baselineShape]
		for _, plan := range held.plans(pile, baseline) {
			if plan.baseline.rows == 0 || plan.baseline.buffers == 0 || plan.pile.buffers == 0 {
				failures = errors.Join(failures, fmt.Errorf("%s under %s counted %s at the pile and %s at %s: a count of nothing is a read this command could not see, so nothing was measured",
					held.operation, plan.name, plan.pile, plan.baseline, held.baselineShape))
				continue
			}
			rows, buffers := plan.pile.rows/plan.baseline.rows, plan.pile.buffers/plan.baseline.buffers
			if dismissedScaleOver(rows, held.rows) || dismissedScaleOver(buffers, held.buffers) {
				failures = errors.Join(failures, fmt.Errorf("%s under %s: %s at the pile against %s at %s (%s), %.2fx the rows and %.2fx the buffer accesses, want %s",
					held.operation, plan.name, plan.pile, plan.baseline, held.baselineShape, held.baselineOperation,
					rows, buffers, held.bound()))
			}
		}
		if statements := float64(pile.statements) / float64(baseline.statements); dismissedScaleOver(statements, held.rows) {
			failures = errors.Join(failures, fmt.Errorf("%s sent %d statements at the pile against %d at %s (%s), %.2fx, want at most %.2fx",
				held.operation, pile.statements, baseline.statements, held.baselineShape, held.baselineOperation, statements, held.rows))
		}
		if pile.effects > int64(held.rows*float64(max(baseline.effects, 1))) {
			failures = errors.Join(failures, fmt.Errorf("%s's statements that are not reads changed or locked %d rows at the pile against %d at %s (%s), want at most %.2fx",
				held.operation, pile.effects, baseline.effects, held.baselineShape, held.baselineOperation, held.rows))
		}
	}

	// The per-root Agent count must put the first Dismissed page outside its bound.
	control, ok := dismissedScaleBoundOf("dismissed page 1")
	if !ok {
		return errors.Join(failures, errors.New("no bound is named for dismissed page 1, so the negative control has nothing to be held against"))
	}
	failures = errors.Join(failures, dismissedScaleNegativeControl(ctx, out, loaded, work[control.operation+" @ loaded"].custom,
		work[control.baselineOperation+" @ "+control.baselineShape].custom, control))

	if _, err := loaded.database.Pool.Exec(ctx, `drop index user_threads_unread_covering`); err != nil {
		return errors.Join(failures, fmt.Errorf("remove the covering index for the unread count control: %w", err))
	}
	return errors.Join(failures, checkDismissedScaleUnreadPlan(ctx, out, loaded, sent["unread count @ loaded"], false))
}

func checkDismissedScaleUnreadPlan(ctx context.Context, out io.Writer, shape *dismissedScaleShape, sent []dismissedScaleSent, wantCovered bool) error {
	for _, statement := range sent {
		if statement.sql != myRepliesCountQuery {
			continue
		}
		connection, err := shape.database.Pool.Acquire(ctx)
		if err != nil {
			return err
		}
		defer connection.Release()
		var failures error
		for _, plan := range []struct {
			name    string
			generic bool
		}{{"custom", false}, {"generic", true}} {
			name := "unread Reply count, " + plan.name
			work, planJSON, top, err := countDismissedScale(ctx, out, connection.Conn(), name, statement.sql, statement.args, plan.generic)
			if err != nil {
				return errors.Join(failures, err)
			}
			if work.answered != float64(statement.rows) || work.buffers <= 0 {
				return errors.Join(failures, fmt.Errorf("%s: did not measure the route's count: %s, want %d answered rows", name, work, statement.rows))
			}
			found, covered := false, true
			for _, node := range top.everyNode() {
				if node.RelationName == "user_threads" {
					found = true
					covered = covered && node.NodeType == "Index Only Scan" && node.IndexName == "user_threads_unread_covering"
				}
			}
			if !found || covered != wantCovered {
				failures = errors.Join(failures, fmt.Errorf("%s: reads user_threads=%t, uses only the covering index=%t, want a read with coverage=%t:\n%s",
					name, found, covered, wantCovered, planJSON))
			}
			fmt.Fprintf(out, "%s: covering index only=%t, %.0f execution buffers\n", name, covered, work.buffers)
		}
		return failures
	}
	return errors.New("the traced unread request did not send the Reply count")
}

// dismissedScaleBoundOf is the bound of one operation, by its name.
func dismissedScaleBoundOf(operation string) (dismissedScaleHeld, bool) {
	for _, held := range dismissedScaleBounds() {
		if held.operation == operation {
			return held, true
		}
	}
	return dismissedScaleHeld{}, false
}

// dismissedScaleHeld is one operation, the baseline its work is held against, and the most rows
// and buffer accesses it may make at the pile, each as a multiple of the baseline's. A zero
// multiple is one that is recorded rather than bounded.
type dismissedScaleHeld struct {
	operation         string
	baselineOperation string
	baselineShape     string
	rows              float64
	buffers           float64
}

// dismissedScalePlanWork is one operation's work at the pile and at its baseline under one plan.
type dismissedScalePlanWork struct {
	name           string
	pile, baseline dismissedScaleCount
}

// plans pairs an operation's work at the pile with its baseline's under each of the two plans,
// each against the same plan: the plan made for the arguments against that plan, the generic
// against the generic.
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

// dismissedScaleOver is whether a multiple of the baseline is over the bound it is held to; a zero
// bound is recorded and holds nothing.
func dismissedScaleOver(ratio, bound float64) bool {
	return bound > 0 && ratio > bound
}

// dismissedScaleBounds names the six operations, the baseline each is held against and the bound
// each is held to (verification.md v17, where the bound was twice the baseline's time). The two
// Dismissed reads are taken against one full page at 200 dismissed threads rather than against a
// shape with none, where they would answer no rows at all, and the other four against the
// no-dismissed shape, which holds the same 1,600 undismissed rows they read at the pile. Each
// bound's rows multiple also holds the statements the request sent and the rows its statements
// that are not reads changed or locked.
//
// Buffer accesses are bounded as well as rows: two plans can visit the same rows, but a heap
// lookup for each one can cost more page accesses than an index-only scan.
// Dismissed reads have a larger buffer allowance because each of the Reply and Agent queries
// can fetch a full page before they are merged. A page with more threads of one kind can use
// more buffers without doing work proportional to the dismissal history.
// Named dismissal records buffers without bounding their ratio: the small baseline can use a
// bitmap scan or separate primary-key probes for the same set of IDs.
//
// The unread-count control drops only the covering index and checks that the Reply count loses
// its index-only plan. The whole route's buffer bound is measured separately, with the index.
// The Dismissed-page control counts Agent threads root by root, making each page read the
// whole dismissal history.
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

// The requests record only handler.ServeHTTP, not preparation, decoding or restoration.
func runDismissedScaleInbox(ctx context.Context, shape *dismissedScaleShape) (time.Duration, error) {
	taken, page, err := readDismissedScalePage(ctx, shape, "?kind=reply,agent&state=inbox")
	if err != nil {
		return 0, err
	}
	if len(page.Rows) != dismissedScaleInboxRows() {
		return 0, fmt.Errorf("state=inbox answered %d rows, want the %d the seed holds", len(page.Rows), dismissedScaleInboxRows())
	}
	return taken, nil
}

func runDismissedScaleUnreadCount(ctx context.Context, shape *dismissedScaleShape) (time.Duration, error) {
	taken, page, err := readDismissedScalePage(ctx, shape, "?kind=reply,agent&state=unread&limit=1")
	if err != nil {
		return 0, err
	}
	if page.Total != dismissedScaleUnreadRows() {
		return 0, fmt.Errorf("the Inbox count read answered total=%d, want %d", page.Total, dismissedScaleUnreadRows())
	}
	return taken, nil
}

func runDismissedScaleFirstPage(ctx context.Context, shape *dismissedScaleShape) (time.Duration, error) {
	taken, page, err := readDismissedScalePage(ctx, shape, "?kind=reply,agent&state=dismissed")
	if err != nil {
		return 0, err
	}
	want := min(shape.dismissedReplies+shape.dismissedAgents, myRepliesDismissedPage)
	if len(page.Rows) != want {
		return 0, fmt.Errorf("the first Dismissed page answered %d rows, want %d", len(page.Rows), want)
	}
	return taken, nil
}

func runDismissedScaleDeepPage(ctx context.Context, shape *dismissedScaleShape) (time.Duration, error) {
	taken, page, err := readDismissedScalePage(ctx, shape, "?kind=reply,agent&state=dismissed&cursor="+shape.deepCursor)
	if err != nil {
		return 0, err
	}
	if len(page.Rows) != myRepliesDismissedPage {
		return 0, fmt.Errorf("the page %d deep answered %d rows, want a full page",
			dismissedScaleCursorDepth, len(page.Rows))
	}
	return taken, nil
}

// Dismiss the same read rows each time, with the versions a client would have seen.
func runDismissedScaleDismiss(ctx context.Context, shape *dismissedScaleShape) (time.Duration, error) {
	untraced := withoutDismissalTrace(ctx)
	rows := make([]string, len(shape.dismissRows))
	seen := make(map[string]any, len(shape.dismissRows))
	for i, thread := range shape.dismissRows {
		rows[i] = inboxDismissReplyPrefix + thread
		seen[rows[i]] = map[string]any{"version": int64(0)}
	}
	read, err := shape.database.Pool.Query(untraced, seenReplyVersions, dismissedScaleLogin, shape.dismissRows)
	if err != nil {
		return 0, fmt.Errorf("read dismissal versions: %w", err)
	}
	defer read.Close()
	for read.Next() {
		var thread string
		var version int64
		if err := read.Scan(&thread, &version); err != nil {
			return 0, fmt.Errorf("scan a thread's version: %w", err)
		}
		seen[inboxDismissReplyPrefix+thread] = map[string]any{"version": version}
	}
	if err := read.Err(); err != nil {
		return 0, fmt.Errorf("read dismissal versions: %w", err)
	}
	body := map[string]any{"threads": rows, "seen_replies": seen}
	taken, changed, err := timedDismissedScaleJSON[inboxDismissResponse](ctx, shape, http.MethodPost, "/api/v1/me/inbox/dismiss", body)
	if err != nil {
		return 0, err
	}
	if changed.Dismissed != dismissedScaleDismissRows {
		return 0, fmt.Errorf("the dismissal answered %d threads, want the %d it named", changed.Dismissed, dismissedScaleDismissRows)
	}
	_, restored, err := timedDismissedScaleJSON[inboxDismissResponse](untraced, shape, http.MethodPost, "/api/v1/me/inbox/dismiss",
		map[string]any{"threads": rows, "restore": true})
	if err != nil {
		return 0, err
	}
	if restored.Dismissed != dismissedScaleDismissRows {
		return 0, fmt.Errorf("the restore put back %d threads, want %d", restored.Dismissed, dismissedScaleDismissRows)
	}
	return taken, nil
}

// Mark all read uses the as-of time from a list read, then puts the marks back off the clock.
func runDismissedScaleMarkAll(ctx context.Context, shape *dismissedScaleShape) (time.Duration, error) {
	untraced := withoutDismissalTrace(ctx)
	_, page, err := readDismissedScalePage(untraced, shape, "?kind=reply,agent&state=unread&limit=1")
	if err != nil {
		return 0, err
	}
	taken, marked, err := timedDismissedScaleJSON[inboxReadResponse](ctx, shape, http.MethodPost, "/api/v1/me/inbox/read",
		map[string]any{"read_through": page.AsOf.UTC().Format(time.RFC3339Nano), "kind": []string{"reply", "agent"}})
	if err != nil {
		return 0, err
	}
	if marked.Marked != dismissedScaleUnreadRows() {
		return 0, fmt.Errorf("Mark all read marked %d threads, want the %d unread the seed holds",
			marked.Marked, dismissedScaleUnreadRows())
	}
	return taken, unmarkDismissedScale(untraced, shape)
}

const seenReplyVersions = `
	select t.thread_id::text, t.version from user_threads t
	where t.login = $1 and t.thread_id = any($2::uuid[])`

func withoutDismissalTrace(ctx context.Context) context.Context {
	if ctx.Value(dismissedScaleTraced{}) == nil {
		return ctx
	}
	return context.WithValue(ctx, dismissedScaleTraced{}, nil)
}

// dismissedScaleInboxRows and dismissedScaleUnreadRows are what every shape's Inbox holds: the
// 600 undismissed threads plus the 1,000 the mark-all works over, and the unread among them.
func dismissedScaleInboxRows() int {
	return dismissedScaleInboxReplies + dismissedScaleInboxAgents + dismissedScaleMarkAll
}

func dismissedScaleUnreadRows() int {
	return dismissedScaleInboxReplies - dismissedScaleReadReplies +
		dismissedScaleInboxAgents - dismissedScaleReadAgents + dismissedScaleMarkAll
}

func readDismissedScalePage(ctx context.Context, shape *dismissedScaleShape, query string) (time.Duration, displaymodel.MyRepliesResponse, error) {
	return timedDismissedScaleJSON[displaymodel.MyRepliesResponse](ctx, shape, http.MethodGet, "/api/v1/me/replies"+query, nil)
}

func timedDismissedScaleJSON[T any](ctx context.Context, shape *dismissedScaleShape, method, target string, body any) (time.Duration, T, error) {
	var value T
	request, err := measurementRequest(ctx, method, target, dismissedScaleLogin, body)
	if err != nil {
		return 0, value, err
	}
	response := httptest.NewRecorder()
	started := time.Now()
	shape.handler.ServeHTTP(response, request)
	taken := time.Since(started)
	if response.Code != http.StatusOK {
		return 0, value, fmt.Errorf("%s %s on %s: status=%d body=%s", method, target, shape.name, response.Code, response.Body.String())
	}
	if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
		return 0, value, fmt.Errorf("decode %s %s on %s: %w", method, target, shape.name, err)
	}
	return taken, value, nil
}

// unmarkDismissedScale puts every read mark one Mark all read moved back where it was, off the
// clock: each Reply thread's mark to the minute before its newest reply, which is where the
// trigger left it, and the Agent threads' replies unread by deleting the rows the mark-all wrote
// by id. The dismissed pile's own read rows are named here one by one, so they stay.
func unmarkDismissedScale(ctx context.Context, shape *dismissedScaleShape) error {
	tag, err := shape.database.Pool.Exec(ctx, `
		update user_threads set read_through = replied_at - interval '1 minute'
		where login = $1 and thread_id = any($2::uuid[])
	`, dismissedScaleLogin, shape.unreadThreads)
	if err != nil {
		return fmt.Errorf("put the thread marks back: %w", err)
	}
	if tag.RowsAffected() != int64(len(shape.unreadThreads)) {
		return fmt.Errorf("put back %d thread marks, want %d", tag.RowsAffected(), len(shape.unreadThreads))
	}
	deleted, err := shape.database.Pool.Exec(ctx, `
		delete from user_agent_reply_read where login = $1 and reply_id = any($2::uuid[])
	`, dismissedScaleLogin, shape.unreadReplies)
	if err != nil {
		return fmt.Errorf("put the agent marks back: %w", err)
	}
	if deleted.RowsAffected() != int64(len(shape.unreadReplies)) {
		return fmt.Errorf("put back %d agent marks, want %d", deleted.RowsAffected(), len(shape.unreadReplies))
	}
	return nil
}

// dismissedScaleReading is one operation's 20 runs: the two percentiles and every reading, so a
// number in the table can be read against the spread it came from.
type dismissedScaleReading struct {
	p50  time.Duration
	p95  time.Duration
	runs []time.Duration
}

// measureDismissedScale runs one operation 20 times and answers its percentiles, with one warm-up
// run that is not counted: the first run of a statement on a fresh connection pays for the pages
// every run after it finds cached, and a measurement of the pile is not a measurement of a cold
// cache.
func measureDismissedScale(
	ctx context.Context, out io.Writer, shape *dismissedScaleShape, operation string, run dismissedScaleRun,
) (dismissedScaleReading, error) {
	if _, err := run(ctx, shape); err != nil {
		return dismissedScaleReading{}, err
	}
	taken := make([]time.Duration, 0, dismissedScaleRuns)
	for range dismissedScaleRuns {
		duration, err := run(ctx, shape)
		if err != nil {
			return dismissedScaleReading{}, err
		}
		taken = append(taken, duration)
	}
	sorted := slices.Clone(taken)
	slices.Sort(sorted)
	reading := dismissedScaleReading{
		p50:  nearestRank(sorted, 0.50),
		p95:  nearestRank(sorted, 0.95),
		runs: taken,
	}
	fmt.Fprintf(out, "%s @ %s: p50 %.1f ms, p95 %.1f ms over %d runs\n",
		operation, shape.name, msOf(reading.p50), msOf(reading.p95), dismissedScaleRuns)
	return reading, nil
}

// nearestRank is the nearest-rank percentile of sorted readings: the ceil(q*n)th, the smallest
// reading that at least q of the readings are at or under, so p50 of 20 is the tenth and p95 the
// nineteenth. No interpolation, so every number printed is a run that happened. The Inbox's
// dismissed-scale readings, the priorities read's (priority_read_bound_test.go) and the priority
// list's (priority_list_bound_test.go) all take it.
func nearestRank(sorted []time.Duration, quantile float64) time.Duration {
	rank := int(math.Ceil(quantile*float64(len(sorted)))) - 1
	return sorted[max(rank, 0)]
}

func msOf(taken time.Duration) float64 {
	return float64(taken.Microseconds()) / 1000
}
