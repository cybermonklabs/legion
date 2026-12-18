// as_of_cost_test.go holds the record of what a read at a cut costs at production's size (by the
// plan's departure D7). It sends the routes' own requests with as_of
// through the server, so each statement it times is the statement the route sends at a cut, bound
// by the store (asof.Bind) as every read at a cut is bound. The routes' statements are built in
// this package, which is why the test is here and not in internal/dispatch/asof.
package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// asOfCorpusURLEnv names the database that holds the copy of production's event log that
// TestAsOfCostOnACorpusCopy reads.
const asOfCorpusURLEnv = "DISPATCH_ASOF_CORPUS_URL"

// asOfCorpusDerived are the tables that testdata/asof_corpus_derive.test.sql writes from the
// copy of the event log, in the order it writes them.
var asOfCorpusDerived = []string{
	"projects", "issues", "artifacts", "artifact_versions", "document_search", "events", "issue_sessions",
	"asks", "comments", "messages", "agent_activity", "user_agent_unread",
}

// asOfCostCuts are the two fixed cuts that the plan names. The third cut is the copy's newest
// event.
var asOfCostCuts = []string{"2026-10-26T12:00:00Z", "2026-11-10T00:00:00Z"}

// asOfCostFixedCuts is asOfCostCuts parsed, with room for the newest event's cut after them.
func asOfCostFixedCuts(t *testing.T) []asof.Cut {
	t.Helper()
	cuts := make([]asof.Cut, 0, len(asOfCostCuts)+1)
	for _, raw := range asOfCostCuts {
		cut, err := asof.ParseCut(raw)
		if err != nil {
			t.Fatalf("parse the cut %s: %v", raw, err)
		}
		cuts = append(cuts, cut)
	}
	return cuts
}

// asOfCostSearches are the searches the test sends: two common words and a rare pair, the queries
// the plan measured the keyword table with.
var asOfCostSearches = []struct{ label, query string }{
	{label: "a common word", query: "dispatch"},
	{label: "the commonest word", query: "issue"},
	{label: "a rare pair", query: "snapshot token"},
}

const (
	// asOfCostRuns is how many times the test sends a read that its first run answers within its
	// bound: the first run is the cold one, and the table gives it and the median of the runs. A
	// read whose first run is over its bound is sent once.
	asOfCostRuns = 3
	// asOfCostCap is the longest the test waits for one read. A read still running then is
	// stopped, its statement cancelled, and its row says so: such a read is far over every bound,
	// and three cuts of reads that each run for many minutes would hold the pod for hours.
	asOfCostCap = 2 * time.Minute
	// asOfCostBound is the plan's bound on each read at a cut, on the pod.
	asOfCostBound = 2 * time.Second
	// asOfCostSearchMargin is how much longer than the present search the same search at a cut
	// may take.
	asOfCostSearchMargin = 3 * time.Second
	// asOfCostReader is the person the reads are sent as (headerIdentity).
	asOfCostReader = "alice"
	// asOfCostPage is the size of the event log page the test reads.
	asOfCostPage = 1000
)

// asOfCostRead is the key of the mark that the context of a timed read carries. The tracer times
// only the statements of a context that carries it.
type asOfCostRead struct{}

// asOfCostStarted is the key of the time that the tracer gives the context of a statement it
// times.
type asOfCostStarted struct{}

// asOfCostTracer times each statement and each batch that a timed read sends, from the start of
// its send to the end of its rows. A read's statements can overlap, so the tracer keeps each one's
// time and not a sum.
type asOfCostTracer struct {
	mu    sync.Mutex
	times []time.Duration
}

func (c *asOfCostTracer) start(ctx context.Context) context.Context {
	if ctx.Value(asOfCostRead{}) == nil {
		return ctx
	}
	return context.WithValue(ctx, asOfCostStarted{}, time.Now())
}

func (c *asOfCostTracer) end(ctx context.Context) {
	started, ok := ctx.Value(asOfCostStarted{}).(time.Time)
	if !ok {
		return
	}
	elapsed := time.Since(started)
	c.mu.Lock()
	c.times = append(c.times, elapsed)
	c.mu.Unlock()
}

func (c *asOfCostTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return c.start(ctx)
}

func (c *asOfCostTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	c.end(ctx)
}

func (c *asOfCostTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return c.start(ctx)
}

func (c *asOfCostTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (c *asOfCostTracer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	c.end(ctx)
}

// take answers how many statements and batches the tracer timed since the last take, and the
// longest of them, and forgets them.
func (c *asOfCostTracer) take() (int, time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	longest := time.Duration(0)
	for _, elapsed := range c.times {
		longest = max(longest, elapsed)
	}
	count := len(c.times)
	c.times = c.times[:0]
	return count, longest
}

// asOfCostRow is one row of the printed table: what the row times, at which cut, how many times it
// was sent, the first run's time and the median of the runs, how many statements the last run sent
// and the longest of them, the bound the median is held to, and the status each run answered, in
// the order of the runs. stopped is a read that the cap stopped. A row the copy cannot time holds
// why in note.
type asOfCostRow struct {
	statement, cut string
	runs           int
	first, median  time.Duration
	statements     int
	longest        time.Duration
	bound          time.Duration
	answers        []int
	stopped        bool
	note           string
}

// asOfCostRig sends the timed reads to the server, as asOfCostReader. The elapsed time includes
// any keyword fallback. A rig that records refusals keeps a non-200 run in its row and
// continues. Other rigs stop at that run.
type asOfCostRig struct {
	handler         http.Handler
	tracer          *asOfCostTracer
	recordsRefusals bool
}

// time sends target up to asOfCostRuns times (timeRuns).
func (r *asOfCostRig) time(t *testing.T, statement, cut, target string, bound time.Duration) asOfCostRow {
	t.Helper()
	return r.timeRuns(t, statement, cut, target, bound, asOfCostRuns)
}

// timeRuns sends target up to most times, each run for asOfCostCap at most, and answers its row.
// A run over the bound, or stopped at the cap, is the last. A read at a cut answered 200 must
// carry the cut in Dispatch-As-Of, or the test stops. A run answered other than 200 stops the test
// too, a time of a refusal being no time of the read, unless the rig records refusals.
func (r *asOfCostRig) timeRuns(t *testing.T, statement, cut, target string, bound time.Duration, most int) asOfCostRow {
	t.Helper()
	runs := make([]time.Duration, 0, most)
	row := asOfCostRow{statement: statement, cut: cut, bound: bound}
	for len(runs) < most {
		r.tracer.take()
		ctx, cancel := context.WithTimeout(context.WithValue(t.Context(), asOfCostRead{}, true), asOfCostCap)
		request := httptest.NewRequest(http.MethodGet, target, nil).WithContext(ctx)
		request.Header.Set("X-Dispatch-User", asOfCostReader)
		response := httptest.NewRecorder()
		started := time.Now()
		r.handler.ServeHTTP(response, request)
		elapsed := time.Since(started)
		expired := ctx.Err() != nil
		cancel()
		runs = append(runs, elapsed)
		row.answers = append(row.answers, response.Code)
		row.statements, row.longest = r.tracer.take()
		if response.Code != http.StatusOK && expired {
			row.stopped = true
			break
		}
		switch {
		case response.Code != http.StatusOK && !r.recordsRefusals:
			t.Fatalf("%s at %s: GET %s answered %d: %.600s", statement, cut, target, response.Code, response.Body.String())
		case response.Code != http.StatusOK:
			t.Logf("%s at %s: run %d of GET %s answered %d: %.600s", statement, cut, len(runs), target, response.Code,
				response.Body.String())
		case cut != "present" && response.Header().Get(contracts.DispatchAsOfHeader) == "":
			t.Fatalf("%s at %s: GET %s answered with no %s header, so it did not answer as of the cut",
				statement, cut, target, contracts.DispatchAsOfHeader)
		}
		if bound > 0 && elapsed > bound {
			break
		}
	}
	row.runs = len(runs)
	row.first = runs[0]
	slices.Sort(runs)
	row.median = runs[len(runs)/2]
	return row
}

// asOfCostTargets are the items that the reads at one cut name: the issue with the most events at
// the cut, the issue and the project with the most asks at the cut, the newest event id at the
// cut, and counts that the row labels give.
type asOfCostTargets struct {
	busiestIssue, askedIssue, askedProject string
	newestEventID                          int64
	issues, asks, events                   int64
}

// asOfCostTargetsAt reads the targets of cut from the present tables, which hold every item, with
// no cut on the context, so that no statement of the choice is a statement the test times.
func asOfCostTargetsAt(t *testing.T, database *store.Store, cut asof.Cut) asOfCostTargets {
	t.Helper()
	var targets asOfCostTargets
	err := database.Pool.QueryRow(t.Context(), `
		select (select e.issue_key from public.events e
		         where e.created_at <= $1 and e.issue_key is not null
		         group by e.issue_key order by count(*) desc, e.issue_key limit 1),
		       (select e.issue_key from public.events e
		         where e.type = 'ask.opened' and e.created_at <= $1 and e.issue_key is not null
		         group by e.issue_key order by count(*) desc, e.issue_key limit 1),
		       (select coalesce(i.project_key, a.project_key) from public.events e
		          left join public.issues i on i.key = e.issue_key
		          left join public.artifacts a on a.id = e.artifact_id
		         where e.type = 'ask.opened' and e.created_at <= $1
		         group by 1 order by count(*) desc, 1 limit 1),
		       (select coalesce(max(e.id), 0) from public.events e where e.created_at <= $1),
		       (select count(*) from public.events e where e.type = 'issue.created' and e.created_at <= $1),
		       (select count(*) from public.events e where e.type = 'ask.opened' and e.created_at <= $1),
		       (select count(*) from public.events e where e.created_at <= $1)`, cut.Time()).
		Scan(&targets.busiestIssue, &targets.askedIssue, &targets.askedProject, &targets.newestEventID,
			&targets.issues, &targets.asks, &targets.events)
	if err != nil {
		t.Fatalf("read the targets of the reads at %s: %v", cut, err)
	}
	return targets
}

// TestAsOfCostOnACorpusCopy times, on a copy of production's event log, the statements that the
// routes send at a cut: the issue read, the issue listing, an issue's asks, the inbox, open asks,
// pages of the event log, and whole searches at a past time, each at three cuts (2026-10-26
// 12:00Z, 2026-11-10 00:00Z and the copy's newest event), with each read at the present for
// comparison. It prints one table: what each row reads, its cut, how many runs it
// sent, the first run's time and the median of the runs (the whole request, the server's Go
// included), how many statements the request sent and the longest of them, the plan's bound the
// median is held to, and the status the runs answered. A read is sent three times, or once when
// its first run is over its bound, and a run is stopped at asOfCostCap. The test fails no bound:
// what a copy answers in depends on the machine, and the pull request records the figures. It is
// gated on DISPATCH_ASOF_CORPUS_URL, so CI never runs it.
//
// It is an opt-in measurement, outside INFRA-3149's R1 as internal/dispatch/benchtime's
// DISPATCH_BENCH_DATABASE_URL is (dispatch://INFRA-3149/comment/a7fdd745-bc3e-4680-aedb-0379debe979d):
// DISPATCH_ASOF_CORPUS_URL names a database the operator makes for it, this test alone reads the
// variable, no workflow or test command of the repository sets it, and a read stopped at
// asOfCostCap is a row of the record, never a failure.
//
// The database DISPATCH_ASOF_CORPUS_URL names is a new database of the test server (createdb, so
// that it holds the extensions the migrations need), and it holds the copy as the table
// corpus.events, with the columns of GET /api/v1/events/log, which a gzip CSV of the log's pages
// loads:
//
//	create schema corpus;
//	create table corpus.events (id bigint primary key, issue_key text, artifact_id uuid, project text,
//	    seq integer, type text not null, actor jsonb not null, payload jsonb not null, created_at timestamptz not null);
//	\copy corpus.events (id, issue_key, artifact_id, project, seq, type, actor, payload, created_at) from program 'gunzip -c events.csv.gz' csv
//
// events refers to its issue, its document and its project, which the log does not hold, so the
// copy is loaded beside it and not into it.
//
// The test migrates the database. The shadows read the present tables beside events, which the
// event log does not hold, so on its first run the test derives them from the copy and moves the
// copy into public.events (testdata/asof_corpus_derive.test.sql), and vacuums them. It then fills
// search_items, which the present searches read (fillAsOfSearchItems). Each run then fills the
// keyword table to the copy's newest event (textversions.FillToHorizon), which the first run does
// from the start of the log. What a copy derived from the event log cannot give, the output says:
// no event holds a document's text, so each document version is empty, and no event holds an
// embedding, so a search with meaning is not timed. A database that holds no corpus.events, such
// as a restored dump, is read as it stands, with no such notes, its search_items filled where it
// holds none (fillAsOfSearchItems).
func TestAsOfCostOnACorpusCopy(t *testing.T) {
	// Not parallel: it times reads with a wall clock and holds each run to its bound (asOfCostBound,
	// or a search's present median and asOfCostSearchMargin: a run over it is the last), and the
	// clock, the cores and Postgres's shared buffers are the whole process's and server's, which the
	// package's parallel tests use at the same time. It runs only where DISPATCH_ASOF_CORPUS_URL is
	// set, which CI never sets, and the marker holds all the same.
	databaseURL := os.Getenv(asOfCorpusURLEnv)
	if databaseURL == "" {
		t.Skip(asOfCorpusURLEnv + " must name a database that holds a copy of production's event log in corpus.events " +
			"(TestAsOfCostOnACorpusCopy's doc comment says how); the test times reads at a cut on it")
	}
	ctx := t.Context()
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open the corpus copy: %v", err)
	}
	testcleanup.Add(t, database.Pool.Close)
	database = storetest.Reopened(t, database, asOfJITOff)
	if !asOfCorpusHoldsTheCopy(t, database) {
		t.Skip("the database " + asOfCorpusURLEnv + " names holds no copy of the event log: corpus.events and public.events " +
			"are empty or missing (TestAsOfCostOnACorpusCopy's doc comment says how to load it)")
	}
	started := time.Now()
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate the corpus copy: %v", err)
	}
	t.Logf("migrated the copy in %v", time.Since(started).Round(time.Millisecond))
	derived, _ := deriveAsOfCorpus(t, database)
	t.Logf("search_items: %s", strings.Join(fillAsOfSearchItems(t, database).steps, "; "))

	var newest time.Time
	if err := database.Pool.QueryRow(ctx, `select max(created_at) from public.events`).Scan(&newest); err != nil {
		t.Fatalf("read the copy's newest event: %v", err)
	}
	cuts := append(asOfCostFixedCuts(t), asof.CutAt(newest))

	started = time.Now()
	fillTextVersionsPast(t, database, cuts[len(cuts)-1])
	if _, err := database.Pool.Exec(ctx, `vacuum analyze public.search_text_versions`); err != nil {
		t.Fatalf("vacuum the keyword table: %v", err)
	}
	t.Logf("filled the keyword table to the copy's newest event in %v", time.Since(started).Round(time.Millisecond))

	tracer := &asOfCostTracer{}
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, tracer: tracer})
	rig := &asOfCostRig{handler: handler, tracer: tracer}

	// Each read is timed at the present too, with the targets of the newest cut: what the same
	// read costs on this copy and machine with no cut, beside which a time at a cut is read.
	rows := []asOfCostRow{}
	for _, read := range asOfCostReads(asOfCostTargetsAt(t, database, cuts[len(cuts)-1])) {
		rows = append(rows, rig.time(t, "present "+read.statement, "present", read.target, 0))
	}
	present := map[string]time.Duration{}
	for _, search := range asOfCostSearches {
		row := rig.time(t, "present search, keyword only: "+search.label, "present",
			"/api/v1/search/results?"+url.Values{"q": {search.query}, "keywords_only": {"true"}}.Encode(), 0)
		present[search.query] = row.median
		rows = append(rows, row)
	}
	if derived {
		rows = append(rows, asOfCostRow{statement: "present search with meaning", cut: "present",
			note: "not timed: the copy holds no embedding (no event holds one), so the meaning legs would read no window"})
	}

	for _, cut := range cuts {
		for _, read := range asOfCostReads(asOfCostTargetsAt(t, database, cut)) {
			rows = append(rows, rig.time(t, read.statement, cut.String(), withAsOf(t, read.target, cut), asOfCostBound))
		}
		for _, search := range asOfCostSearches {
			rows = append(rows, rig.time(t, "search at the cut, keyword only, the document leg included: "+search.label, cut.String(),
				withAsOf(t, "/api/v1/search/results?"+url.Values{"q": {search.query}, "keywords_only": {"true"}}.Encode(), cut),
				present[search.query]+asOfCostSearchMargin))
		}
		if derived {
			rows = append(rows, asOfCostRow{statement: "search at the cut with meaning", cut: cut.String(),
				note: "not timed: the copy holds no embedding (no event holds one), so the meaning legs would read no window"})
		}
	}

	if derived {
		t.Logf("documents carry no text in the copy (no event holds it), so the document leg reads each document's version " +
			"at the cut and tests an empty vector")
	}
	t.Logf("the copy's newest event is at %s\n%s", cuts[len(cuts)-1], asOfCostTable(rows))
	t.Logf("sizes:\n%s", asOfCorpusSizes(t, database))
}

// asOfCostTimed is one read of the table but a search: what it reads, and its path and query.
type asOfCostTimed struct{ statement, target string }

// asOfCostReads are the reads of the table but the searches, on targets.
func asOfCostReads(targets asOfCostTargets) []asOfCostTimed {
	return []asOfCostTimed{
		{"issue read GET /api/v1/issues/{key}: the issue with the most events", "/api/v1/issues/" + url.PathEscape(targets.busiestIssue)},
		{fmt.Sprintf("issue listing GET /api/v1/issues: every issue (%d)", targets.issues), "/api/v1/issues"},
		{"an issue's asks GET /api/v1/issues/{key}/asks?state=all&thread=1: the issue with the most asks",
			"/api/v1/issues/" + url.PathEscape(targets.askedIssue) + "/asks?state=all&thread=1"},
		{fmt.Sprintf("inbox GET /api/v1/inbox: every open ask (of %d asks)", targets.asks), "/api/v1/inbox"},
		{"open asks GET /api/v1/asks/open?project=: the project with the most asks",
			"/api/v1/asks/open?" + url.Values{"project": {targets.askedProject}}.Encode()},
		{fmt.Sprintf("event log GET /api/v1/events/log: the page that ends at the cut (of %d events)", targets.events),
			"/api/v1/events/log?after=" + strconv.FormatInt(max(targets.newestEventID-asOfCostPage, 0), 10)},
		{"event log GET /api/v1/events/log?after=0: the first page", "/api/v1/events/log?after=0"},
	}
}

// asOfJITOff is the change a measurement makes to its pool's configuration (storetest.Reopened): jit
// off on each connection, as production runs. Cloud SQL does not support PostgreSQL's LLVM JIT
// (benchtime.Open says the same), and under the default jit = on a measurement of these statements
// times their compilation, which production never pays. On TestAsOfMeaningCostOnASyntheticCorpus's
// corpus, with jit on, EXPLAIN ANALYZE of a search with meaning at a cut put 7.5 s of 8.3 s in
// compiling it. A URL that sets jit itself keeps it as it is. The map is never nil: pgx makes it
// when it parses the URL.
func asOfJITOff(config *pgxpool.Config) {
	if _, set := config.ConnConfig.RuntimeParams["jit"]; !set {
		config.ConnConfig.RuntimeParams["jit"] = "off"
	}
}

// asOfCorpusHoldsTheCopy reports whether database holds a copy of the event log: rows in
// corpus.events, which the test has not derived yet, or rows in public.events, which it has.
func asOfCorpusHoldsTheCopy(t *testing.T, database *store.Store) bool {
	t.Helper()
	for _, table := range []string{"corpus.events", "public.events"} {
		var exists, holds bool
		if err := database.Pool.QueryRow(t.Context(), `select to_regclass($1) is not null`, table).Scan(&exists); err != nil {
			t.Fatalf("read whether %s exists: %v", table, err)
		}
		if !exists {
			continue
		}
		if err := database.Pool.QueryRow(t.Context(), "select exists (select from "+table+")").Scan(&holds); err != nil {
			t.Fatalf("read whether %s holds rows: %v", table, err)
		}
		if holds {
			return true
		}
	}
	return false
}

// deriveAsOfCorpus writes, on the first run, the present tables the shadows join on from the copy
// in corpus.events, and the copy into public.events (testdata/asof_corpus_derive.test.sql), then
// vacuums them, as production's tables are (deriveAsOfCorpusWith); a later run finds public.events
// filled and skips the file, and fills issue_sessions where the copy owes that fill
// (fillReusedAsOfCorpus). It reports whether the present tables are derived from corpus.events,
// now or by an earlier run, and answers each with its rows, which it logs (countAsOfCorpus), the
// fill done. A database whose public.events is filled and that holds no corpus.events (a restored
// dump) is not derived: it reports false, answers no counts and logs nothing.
func deriveAsOfCorpus(t *testing.T, database *store.Store) (bool, map[string]int64) {
	t.Helper()
	var filled, copied bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select from public.events), to_regclass('corpus.events') is not null`).Scan(&filled, &copied); err != nil {
		t.Fatalf("read whether the copy is derived: %v", err)
	}
	if !copied {
		return false, nil
	}
	if filled {
		fillReusedAsOfCorpus(t, database)
	} else {
		deriveAsOfCorpusWith(t, database, asOfCorpusDerivation(t))
	}
	return true, countAsOfCorpus(t, database)
}

// asOfCorpusDerivation is the text of testdata/asof_corpus_derive.test.sql.
func asOfCorpusDerivation(t *testing.T) string {
	t.Helper()
	statements, err := os.ReadFile("testdata/asof_corpus_derive.test.sql")
	if err != nil {
		t.Fatalf("read the derivation: %v", err)
	}
	return string(statements)
}

// deriveAsOfCorpusWith runs statements, a derivation of the present tables from corpus.events, and
// vacuums the tables it writes: deriveAsOfCorpus's first run, with the file's text.
func deriveAsOfCorpusWith(t *testing.T, database *store.Store, statements string) {
	t.Helper()
	ctx := t.Context()
	started := time.Now()
	if _, err := database.Pool.Exec(ctx, statements); err != nil {
		t.Fatalf("derive the present tables from the copy: %v", err)
	}
	t.Logf("derived the present tables from corpus.events in %v", time.Since(started).Round(time.Millisecond))
	started = time.Now()
	for _, table := range asOfCorpusDerived {
		if _, err := database.Pool.Exec(ctx, "vacuum analyze public."+table); err != nil {
			t.Fatalf("vacuum public.%s: %v", table, err)
		}
	}
	t.Logf("vacuumed the derived tables in %v", time.Since(started).Round(time.Millisecond))
}

// fillReusedAsOfCorpus runs the boot's fills on a copy an earlier run derived, which
// deriveAsOfCorpus does not derive again, in the order a server's boot runs them before any reader
// of their tables (cmd/dispatch/startup_database.go). A copy that a build before 20261204124950
// derived holds its events and no (issue, session) pair, and the Migrate that brought it to this
// head found those events and wrote the fill's progress row (20261204124952), so issue_sessions
// answers main's group by over the events only once store.FillIssueSessions has run; such a copy
// likewise owes agent_activity, user_agent_unread and comments.anchor_artifact_id
// (20261218171501 through 20261218171515). On a copy this head derived each fill finds no progress
// row and writes nothing.
func fillReusedAsOfCorpus(t *testing.T, database *store.Store) {
	t.Helper()
	for _, fill := range []struct {
		table string
		run   func(context.Context) (int64, error)
	}{
		{"issue_sessions", database.FillIssueSessions},
		{"agent_activity", database.FillAgentProjection},
		{"user_agent_unread", database.FillUserAgentUnread},
		{"comments", database.FillCommentAnchorArtifacts},
	} {
		started := time.Now()
		written, err := fill.run(t.Context())
		if err != nil {
			t.Fatalf("fill %s on the copy an earlier run derived: %v", fill.table, err)
		}
		if _, err := database.Pool.Exec(t.Context(), "vacuum analyze public."+fill.table); err != nil {
			t.Fatalf("vacuum public.%s: %v", fill.table, err)
		}
		t.Logf("filled %s on the copy an earlier run derived: %d rows in %v", fill.table, written, time.Since(started).Round(time.Millisecond))
	}
}

// asOfSearchItemsPrepared is what fillAsOfSearchItems did: whether it ran the fill, the search
// indexes it built, and each step it took with its time.
type asOfSearchItemsPrepared struct {
	filled bool
	built  []string
	steps  []string
}

// fillAsOfSearchItems fills search_items on a corpus and builds the search indexes on the filled
// table, as a production database holds them. The migration that made the table found the corpus's
// public tables empty and so wrote the fill done (20261201082431), and the derivation writes the
// present tables with their triggers off (testdata/asof_corpus_derive.test.sql), so nothing queued
// a row: the table a search of the present reads is empty, and a present row would time a read of
// nothing. Where search_items holds no row and issues holds one, it resets the fill's progress to
// the start, as TestASearchOfThePresentWaitsForTheSearchItemsFill does. Where the fill is then not
// done, it drops the search indexes, which a build on the empty table may have made, and runs
// store.FillSearchItems, which loops to the end of the pass, so that store.BuildSearchIndexes
// builds each on the filled table, the order the migration's header gives: the fill does not keep
// an index up to date row by row only to have it dropped. A corpus an earlier run filled skips the
// fill. It then builds each missing index, and analyzes the table where it filled or built
// anything, so a corpus an earlier run filled and indexed is read as it stands.
func fillAsOfSearchItems(t *testing.T, database *store.Store) asOfSearchItemsPrepared {
	t.Helper()
	ctx := t.Context()
	var empty, items, done bool
	if err := database.Pool.QueryRow(ctx, `select not exists (select from public.search_items), exists (select from public.issues),
		(select done from public.search_items_fill)`).Scan(&empty, &items, &done); err != nil {
		t.Fatalf("read whether search_items is filled: %v", err)
	}
	var prepared asOfSearchItemsPrepared
	if empty && items {
		if _, err := database.Pool.Exec(ctx, `update public.search_items_fill set kind = '', id = '', done = false, completed_at = null`); err != nil {
			t.Fatalf("reset the search items fill: %v", err)
		}
		done = false
	}
	if !done {
		started := time.Now()
		for _, index := range store.SearchIndexes() {
			if _, err := database.Pool.Exec(ctx, "drop index if exists "+index.Name); err != nil {
				t.Fatalf("drop %s to build it on the filled table: %v", index.Name, err)
			}
		}
		written, err := database.FillSearchItems(ctx)
		if err != nil {
			t.Fatalf("fill search_items: %v", err)
		}
		prepared.filled = true
		prepared.steps = append(prepared.steps, fmt.Sprintf("fill %v (%d rows)", time.Since(started).Round(time.Millisecond), written))
	}
	started := time.Now()
	built, err := database.BuildSearchIndexes(ctx)
	if err != nil {
		t.Fatalf("build the search indexes: %v", err)
	}
	prepared.built = built
	if !prepared.filled && len(built) == 0 {
		return prepared
	}
	if _, err := database.Pool.Exec(ctx, `vacuum analyze public.search_items`); err != nil {
		t.Fatalf("vacuum search_items: %v", err)
	}
	prepared.steps = append(prepared.steps, fmt.Sprintf("search indexes built (%s) and the table analyzed in %v",
		strings.Join(built, ", "), time.Since(started).Round(time.Millisecond)))
	return prepared
}

// countAsOfCorpus counts the rows of each table of asOfCorpusDerived, logs them, and answers them by
// table.
func countAsOfCorpus(t *testing.T, database *store.Store) map[string]int64 {
	t.Helper()
	counts := make(map[string]int64, len(asOfCorpusDerived))
	lines := make([]string, 0, len(asOfCorpusDerived))
	for _, table := range asOfCorpusDerived {
		var rows int64
		if err := database.Pool.QueryRow(t.Context(), "select count(*) from public."+table).Scan(&rows); err != nil {
			t.Fatalf("count public.%s: %v", table, err)
		}
		counts[table] = rows
		lines = append(lines, fmt.Sprintf("%s %d", table, rows))
	}
	t.Logf("tables derived from the copy of the event log (testdata/asof_corpus_derive.test.sql), with their rows: %s",
		strings.Join(lines, ", "))
	return counts
}

// asOfCorpusFixture writes the small copy of an event log TestAsOfCorpusDerivePopulatesIssueSessions
// derives into corpus.events, which it creates as TestAsOfCostOnACorpusCopy's doc comment says: a
// project's own events, one by a person and one by a session, which name no issue; an issue's
// creation by its architect's session and a later comment of that session; two comments of its
// implementer's session, the earlier one logged after the later, so its first time is not its first
// event's; and a person's comment. main's group by reads two pairs from it, the architect's at its
// creation and the implementer's at its earlier comment.
func asOfCorpusFixture(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		create schema corpus;
		create table corpus.events (id bigint primary key, issue_key text, artifact_id uuid, project text,
		    seq integer, type text not null, actor jsonb not null, payload jsonb not null, created_at timestamptz not null);
		insert into corpus.events (id, issue_key, project, seq, type, actor, payload, created_at) values
		  (1, null, 'ACORP', 1, 'project.created', '{"kind":"user","id":"alice"}',
		   '{"key":"ACORP","name":"The corpus"}', '2026-11-02T09:00:00Z'),
		  (2, 'ACORP-1', 'ACORP', 1, 'issue.created', '{"kind":"session","id":"s-architect-ACORP-1"}',
		   '{"key":"ACORP-1","number":1,"title":"The corpus issue","status":"triage"}', '2026-11-02T09:05:00Z'),
		  (3, 'ACORP-1', 'ACORP', 2, 'comment.created', '{"kind":"session","id":"s-implementer-ACORP-1"}',
		   '{"id":"0b5c1a52-7a4e-4c1e-9f0e-1c1d2a3b4c01","body":"The later work"}', '2026-11-02T12:00:00Z'),
		  (4, 'ACORP-1', 'ACORP', 3, 'comment.created', '{"kind":"session","id":"s-implementer-ACORP-1"}',
		   '{"id":"0b5c1a52-7a4e-4c1e-9f0e-1c1d2a3b4c02","body":"The earlier work, logged after"}', '2026-11-02T11:00:00Z'),
		  (5, 'ACORP-1', 'ACORP', 4, 'comment.created', '{"kind":"session","id":"s-architect-ACORP-1"}',
		   '{"id":"0b5c1a52-7a4e-4c1e-9f0e-1c1d2a3b4c03","body":"A later word of the architect"}', '2026-11-02T13:00:00Z'),
		  (6, 'ACORP-1', 'ACORP', 5, 'comment.created', '{"kind":"user","id":"alice"}',
		   '{"id":"0b5c1a52-7a4e-4c1e-9f0e-1c1d2a3b4c04","body":"A person asks"}', '2026-11-02T14:00:00Z'),
		  (7, null, 'ACORP', 2, 'project.updated', '{"kind":"session","id":"s-architect-ACORP-1"}',
		   '{"key":"ACORP","name":"The corpus, renamed"}', '2026-11-02T15:00:00Z')`); err != nil {
		t.Fatalf("write the copy into corpus.events: %v", err)
	}
}

// asOfCorpusPairsInsert is the derivation's statement that writes public.issue_sessions.
var asOfCorpusPairsInsert = regexp.MustCompile(`(?s)\ninsert into public\.issue_sessions .*?;\n`)

// withoutAsOfCorpusPairsInsert is statements, the derivation's text, with its one insert into
// public.issue_sessions removed.
func withoutAsOfCorpusPairsInsert(t *testing.T, statements string) string {
	t.Helper()
	if found := len(asOfCorpusPairsInsert.FindAllStringIndex(statements, -1)); found != 1 {
		t.Fatalf("the derivation holds %d inserts into public.issue_sessions, want 1", found)
	}
	return asOfCorpusPairsInsert.ReplaceAllString(statements, "\n")
}

// asOfCorpusListsWrites is the derivation's block that writes agent_activity and user_agent_unread
// and clears the three boot fills' cursor tables.
var asOfCorpusListsWrites = regexp.MustCompile(`(?s)\n-- The agents projection's activity counts:.*?\ndelete from public\.comments_anchor_artifact_fill;\n`)

// mainsAsOfCorpusDerivation is the derivation as a build before 20261204124950 ran it on its own
// schema, which holds no issue_sessions, no comments.anchor_artifact_id and no agent_activity or
// user_agent_unread (20261218171501 through 20261218171515 come after it): the file without its
// insert into issue_sessions, the anchor's artifact column, the lists' block and those three
// tables in its analyze.
func mainsAsOfCorpusDerivation(t *testing.T) string {
	t.Helper()
	statements := withoutAsOfCorpusPairsInsert(t, asOfCorpusDerivation(t))
	if found := len(asOfCorpusListsWrites.FindAllStringIndex(statements, -1)); found != 1 {
		t.Fatalf("the derivation holds %d blocks writing agent_activity and user_agent_unread, want 1", found)
	}
	statements = asOfCorpusListsWrites.ReplaceAllString(statements, "\n")
	for _, cut := range []struct{ from, to string }{
		{"public.issue_sessions, ", ""},
		{", public.agent_activity, public.user_agent_unread;", ";"},
		{"anchor, anchor_artifact_id, ", "anchor, "},
		{"       an.anchor->>'artifact_id',\n", ""},
	} {
		if found := strings.Count(statements, cut.from); found != 1 {
			t.Fatalf("the derivation holds %q %d times beside the writes cut above, want once", cut.from, found)
		}
		statements = strings.Replace(statements, cut.from, cut.to, 1)
	}
	return statements
}

// firstIssueSessionsMigration is the first migration of the issue_sessions table and its fill,
// 20261204124950_issue_sessions.up.sql.
const firstIssueSessionsMigration = 20261204124950

// openBeforeIssueSessions opens a test store this tree's runner migrated through the version that
// sorts immediately before firstIssueSessionsMigration and no further: `main`'s schema, on which a
// test writes what a database held before issue_sessions and then applies the rest with
// database.Migrate.
func openBeforeIssueSessions(t *testing.T) *store.Store {
	t.Helper()
	entries, err := os.ReadDir("../store/migrations")
	if err != nil {
		t.Fatalf("read the migrations directory: %v", err)
	}
	before := 0
	for _, entry := range entries {
		digits, _, _ := strings.Cut(entry.Name(), "_")
		number, err := strconv.Atoi(digits)
		if err != nil {
			t.Fatalf("%s: %v", entry.Name(), err)
		}
		if number < firstIssueSessionsMigration && number > before {
			before = number
		}
	}
	if before == 0 {
		t.Fatalf("no migration sorts before %d", firstIssueSessionsMigration)
	}
	return storetest.OpenFrom(t, fmt.Sprintf("this tree's runner through %d (openBeforeIssueSessions)", before), func(databaseURL string) error {
		ctx := context.Background()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the database: %w", err)
		}
		defer database.Pool.Close()
		return database.MigrateThrough(ctx, before)
	})
}

// openReusedAsOfCorpus is a copy an earlier build derived, as TestAsOfCostOnACorpusCopy reuses
// one: on `main`'s schema (openBeforeIssueSessions), asOfCorpusFixture in corpus.events and the
// present tables and public.events that build's derivation wrote (mainsAsOfCorpusDerivation), then
// Migrate to this head, whose 20261204124952 found the events and wrote the fill's progress row. It
// fails t unless the fill is owed and issue_sessions holds no pair, the state a fill must end.
func openReusedAsOfCorpus(t *testing.T) *store.Store {
	t.Helper()
	ctx := t.Context()
	database := openBeforeIssueSessions(t)
	asOfCorpusFixture(t, database)
	if _, err := database.Pool.Exec(ctx, mainsAsOfCorpusDerivation(t)); err != nil {
		t.Fatalf("derive the present tables from the copy as main's derivation does: %v", err)
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate the copy main's derivation wrote to this head: %v", err)
	}
	var owed, pairs int
	if err := database.Pool.QueryRow(ctx, `select (select count(*) from issue_sessions_fill), (select count(*) from issue_sessions)`).Scan(&owed, &pairs); err != nil {
		t.Fatalf("read the fill the migrated copy owes: %v", err)
	}
	if owed != 1 || pairs != 0 {
		t.Fatalf("the copy main's derivation wrote, migrated to this head, holds %d progress rows of the fill and %d pairs, want 1 and 0", owed, pairs)
	}
	return database
}

// asOfCorpusPairs reads a derived copy: how many (issue, session) pairs main's group by answers over
// public.events (legion's sessionWrote), how many rows public.issue_sessions holds that the group by
// does not and how many of the group by's it lacks, first times compared, and how many rows
// issue_sessions_fill holds.
const asOfCorpusPairs = `
	with stored as (select issue_key, session_id, first_at from public.issue_sessions),
	     logged as (select issue_key, actor->>'id' as session_id, min(created_at) as first_at
	                  from public.events
	                 where issue_key is not null and actor->>'kind' = 'session' and actor->>'id' is not null
	                 group by 1, 2)
	select (select count(*) from logged),
	       (select count(*) from (select * from stored except all select * from logged) extra),
	       (select count(*) from (select * from logged except all select * from stored) missing),
	       (select count(*) from issue_sessions_fill)`

// checkAsOfCorpusPairs fails t where public.issue_sessions differs from main's group by over
// public.events, or holds no pair, where issue_sessions_fill holds a row, or where counts, which
// deriveAsOfCorpus answered, does not hold issue_sessions with the group by's number of pairs. Each
// failure is an Errorf, so a control's run of it can be held to failing it
// (explaintest.RequireControlFails).
func checkAsOfCorpusPairs(t testing.TB, database *store.Store, counts map[string]int64) {
	t.Helper()
	var logged, extra, missing, owed int64
	if err := database.Pool.QueryRow(t.Context(), asOfCorpusPairs).Scan(&logged, &extra, &missing, &owed); err != nil {
		t.Fatalf("read the derived pairs: %v", err)
	}
	if logged == 0 {
		t.Fatalf("public.events holds no session event of an issue, so main's group by names no pair to hold issue_sessions to")
	}
	if extra+missing > 0 {
		t.Errorf("public.issue_sessions differs from main's group by over public.events: it holds %d rows the group by does not, and lacks %d of the group by's %d",
			extra, missing, logged)
	}
	if owed != 0 {
		t.Errorf("issue_sessions_fill holds %d rows after the derivation, want none: the copy still owes its fill", owed)
	}
	if counts["issue_sessions"] != logged {
		t.Errorf("deriveAsOfCorpus counts issue_sessions %d, want main's group by's %d pairs", counts["issue_sessions"], logged)
	}
}

// TestAsOfCorpusDerivePopulatesIssueSessions derives asOfCorpusFixture's copy twice.
//
// (i) A fresh derivation, on a database migrated to this head whose public.events is empty, so
// 20261204124952 wrote no progress row: deriveAsOfCorpus runs testdata/asof_corpus_derive.test.sql
// whole, which turns the events' triggers off while it copies the log into public.events, and so
// writes the (issue, session) pairs itself. public.issue_sessions must equal main's group by over
// public.events, with more than 0 pairs, issue_sessions_fill must hold no row, and the counts
// deriveAsOfCorpus answers must hold issue_sessions with the pairs' number (checkAsOfCorpusPairs).
// Control: the file with its insert into public.issue_sessions removed leaves no pair, and the
// check must fail it.
//
// (ii) A reused corpus (openReusedAsOfCorpus): a copy main's derivation wrote on main's schema,
// migrated to this head, which owes the fill. deriveAsOfCorpus finds public.events filled, skips the
// file, fills issue_sessions and then counts, so the same check holds. Two controls must fail it:
// one that skips the fill, which leaves the progress row and counts 0 pairs, and one that counts
// before it fills, which counts 0 pairs.
func TestAsOfCorpusDerivePopulatesIssueSessions(t *testing.T) {
	t.Parallel()
	t.Run("(i) a fresh derivation", func(t *testing.T) {
		t.Parallel()
		database, control := storetest.Open(t), storetest.Open(t)
		asOfCorpusFixture(t, database)
		asOfCorpusFixture(t, control)

		derived, counts := deriveAsOfCorpus(t, database)
		if !derived {
			t.Fatalf("deriveAsOfCorpus derived no present table from corpus.events")
		}
		checkAsOfCorpusPairs(t, database, counts)

		deriveAsOfCorpusWith(t, control, withoutAsOfCorpusPairsInsert(t, asOfCorpusDerivation(t)))
		controlCounts := countAsOfCorpus(t, control)
		explaintest.RequireControlFails(t, "the derivation without its insert into public.issue_sessions", "the control",
			"a derivation that writes the pairs from one that leaves them to the events' disabled triggers", nil,
			func(tb testing.TB) { checkAsOfCorpusPairs(tb, control, controlCounts) })
	})
	t.Run("(ii) a reused corpus", func(t *testing.T) {
		t.Parallel()
		database, skipped, early := openReusedAsOfCorpus(t), openReusedAsOfCorpus(t), openReusedAsOfCorpus(t)

		derived, counts := deriveAsOfCorpus(t, database)
		if !derived {
			t.Fatalf("deriveAsOfCorpus finds the copy main's derivation wrote not derived")
		}
		checkAsOfCorpusPairs(t, database, counts)

		skippedCounts := countAsOfCorpus(t, skipped)
		explaintest.RequireControlFails(t, "a deriveAsOfCorpus that skips the fill on a reused corpus", "a control",
			"a reused corpus filled before it is counted from one never filled", nil,
			func(tb testing.TB) { checkAsOfCorpusPairs(tb, skipped, skippedCounts) })

		earlyCounts := countAsOfCorpus(t, early)
		fillReusedAsOfCorpus(t, early)
		explaintest.RequireControlFails(t, "a deriveAsOfCorpus that counts a reused corpus before it fills it", "a control",
			"a reused corpus filled before it is counted from one counted before it is filled", nil,
			func(tb testing.TB) { checkAsOfCorpusPairs(tb, early, earlyCounts) })
	})
}

// asOfCorpusSearchItems is what search_items holds of asOfCorpusFixture's issue and its comments:
// each row's kind, id and name, in that order, a row to a line.
const asOfCorpusSearchItems = `select coalesce(string_agg(kind || ' ' || id || ' ' || name, E'\n' order by kind, id), '')
	from public.search_items where issue_key = 'ACORP-1' and kind in ('issue', 'comment')`

// checkAsOfSearchItems fails t unless search_items holds asOfCorpusFixture's issue, named by its key
// and the title its creation gives it, and its four comments, and the fill is recorded done. Each
// failure is an Errorf, so a control's run of it can be held to failing it
// (explaintest.RequireControlFails).
func checkAsOfSearchItems(t testing.TB, database *store.Store) {
	t.Helper()
	var held string
	var done bool
	if err := database.Pool.QueryRow(t.Context(), asOfCorpusSearchItems).Scan(&held); err != nil {
		t.Fatalf("read search_items: %v", err)
	}
	if err := database.Pool.QueryRow(t.Context(), `select done from public.search_items_fill`).Scan(&done); err != nil {
		t.Fatalf("read the search items fill: %v", err)
	}
	want := strings.Join([]string{
		"comment 0b5c1a52-7a4e-4c1e-9f0e-1c1d2a3b4c01 ",
		"comment 0b5c1a52-7a4e-4c1e-9f0e-1c1d2a3b4c02 ",
		"comment 0b5c1a52-7a4e-4c1e-9f0e-1c1d2a3b4c03 ",
		"comment 0b5c1a52-7a4e-4c1e-9f0e-1c1d2a3b4c04 ",
		"issue ACORP-1 " + store.SearchNameOfIssue("ACORP-1", "The corpus issue"),
	}, "\n")
	if held != want {
		t.Errorf("search_items holds of the derived issue and its comments:\n%s\nwant:\n%s", held, want)
	}
	if !done {
		t.Errorf("the search items fill is not recorded done, so a search of the present refuses the corpus")
	}
}

// TestAsOfCorpusFillsSearchItemsAfterTheDerivation derives asOfCorpusFixture's copy on a database
// migrated to this head and fills search_items after it (fillAsOfSearchItems): the table must hold
// the issue and its four comments, the rows a search of the present reads, with the fill recorded
// done (checkAsOfSearchItems). A second call on the filled corpus runs no fill and builds no index:
// the fill's completed_at is unchanged. Control: the same derivation without the fill, which the
// check must fail.
func TestAsOfCorpusFillsSearchItemsAfterTheDerivation(t *testing.T) {
	t.Parallel()
	database, control := storetest.Open(t), storetest.Open(t)
	for _, corpus := range []*store.Store{database, control} {
		asOfCorpusFixture(t, corpus)
		if derived, _ := deriveAsOfCorpus(t, corpus); !derived {
			t.Fatalf("deriveAsOfCorpus derived no present table from corpus.events")
		}
	}
	fillAsOfSearchItems(t, database)
	checkAsOfSearchItems(t, database)
	completed := func() time.Time {
		t.Helper()
		var at time.Time
		if err := database.Pool.QueryRow(t.Context(), `select completed_at from public.search_items_fill`).Scan(&at); err != nil {
			t.Fatalf("read when the search items fill finished: %v", err)
		}
		return at
	}
	first := completed()
	if again := fillAsOfSearchItems(t, database); again.filled || len(again.built) != 0 {
		t.Errorf("a second fillAsOfSearchItems on the filled corpus filled: %t and built %q; want no fill and no index built", again.filled, again.built)
	}
	if now := completed(); !now.Equal(first) {
		t.Errorf("after a second fillAsOfSearchItems the fill finished at %s; want %s, unchanged, since the filled corpus needs no fill", now, first)
	}
	explaintest.RequireControlFails(t, "the derivation without fillAsOfSearchItems", "the control",
		"a corpus whose search_items is filled after the derivation from one left as the derivation leaves it", nil,
		func(tb testing.TB) { checkAsOfSearchItems(tb, control) })
}

// asOfCorpusDeriveRowName is the subtest name the kept-value equality tests share for the row
// that derives a small corpus.events through testdata/asof_corpus_derive.test.sql.
const asOfCorpusDeriveRowName = "the as-of corpus derivation (testdata/asof_corpus_derive.test.sql)"

// deriveSmallAsOfCorpus opens a migrated database with an empty public.events, seeds a small
// corpus.events holding a session's comment, an open ask, an anchored comment, a direct message
// with a session's reply and an unanswered direct message, and runs deriveAsOfCorpus
// (testdata/asof_corpus_derive.test.sql) on it. The equality tests for agent_activity,
// user_agent_unread and comments.anchor_artifact_id share it so the derivation, which turns user
// triggers off while writing, is held to each kept value's live read.
func deriveSmallAsOfCorpus(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `
		create schema corpus;
		create table corpus.events (
			id bigint primary key,
			issue_key text,
			artifact_id uuid,
			project text,
			seq integer,
			type text not null,
			actor jsonb not null,
			payload jsonb not null,
			created_at timestamptz not null
		)`); err != nil {
		t.Fatalf("create corpus.events: %v", err)
	}
	const (
		specID     = "11111111-1111-4111-8111-111111111111"
		commentID  = "22222222-2222-4222-8222-222222222222"
		anchoredID = "33333333-3333-4333-8333-333333333333"
		askID      = "44444444-4444-4444-8444-444444444444"
		rootMsgID  = "55555555-5555-4555-8555-555555555555"
		replyMsgID = "66666666-6666-4666-8666-666666666666"
		quietMsgID = "77777777-7777-4777-8777-777777777777"
	)
	base := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	type corpusEvent struct {
		id        int64
		issueKey  any
		project   any
		seq       int
		eventType string
		actor     string
		payload   string
		at        time.Time
	}
	seed := []corpusEvent{
		{
			id: 1, project: "TEST", seq: 1, eventType: "project.created",
			actor:   `{"kind":"user","id":"alice"}`,
			payload: `{"key":"TEST","name":"Test"}`,
			at:      base,
		},
		{
			id: 2, issueKey: "TEST-1", project: "TEST", seq: 1, eventType: "issue.created",
			actor:   `{"kind":"user","id":"alice"}`,
			payload: `{"key":"TEST-1","number":1,"title":"Corpus issue","status":"open","primary_artifact_id":"` + specID + `"}`,
			at:      base.Add(time.Minute),
		},
		{
			id: 3, issueKey: "TEST-1", project: "TEST", seq: 2, eventType: "comment.created",
			actor:   `{"kind":"session","id":"ses-corpus-1"}`,
			payload: `{"id":"` + commentID + `","author":{"kind":"session","id":"ses-corpus-1"},"body":"Session note"}`,
			at:      base.Add(2 * time.Minute),
		},
		{
			id: 4, issueKey: "TEST-1", project: "TEST", seq: 3, eventType: "comment.created",
			actor:   `{"kind":"user","id":"alice"}`,
			payload: `{"id":"` + anchoredID + `","author":{"kind":"user","id":"alice"},"body":"Anchored note","anchor":{"artifact_id":"` + specID + `","quote":"Context","version":1}}`,
			at:      base.Add(3 * time.Minute),
		},
		{
			id: 5, issueKey: "TEST-1", project: "TEST", seq: 4, eventType: "ask.opened",
			actor:   `{"kind":"session","id":"ses-corpus-1"}`,
			payload: `{"id":"` + askID + `","author":{"kind":"session","id":"ses-corpus-1"},"question":"Proceed?","state":"open"}`,
			at:      base.Add(4 * time.Minute),
		},
		{
			id: 6, seq: 0, eventType: "message.created",
			actor:   `{"kind":"user","id":"alice"}`,
			payload: `{"id":"` + rootMsgID + `","author":{"kind":"user","id":"alice"},"body":"Status?","target":"session:ses-corpus-2"}`,
			at:      base.Add(5 * time.Minute),
		},
		{
			id: 7, seq: 0, eventType: "message.answered",
			actor:   `{"kind":"session","id":"ses-corpus-2"}`,
			payload: `{"id":"` + replyMsgID + `","author":{"kind":"session","id":"ses-corpus-2"},"body":"All clear","target":"session:ses-corpus-2","in_reply_to":"` + rootMsgID + `"}`,
			at:      base.Add(6 * time.Minute),
		},
		{
			id: 8, seq: 0, eventType: "message.created",
			actor:   `{"kind":"user","id":"bob"}`,
			payload: `{"id":"` + quietMsgID + `","author":{"kind":"user","id":"bob"},"body":"Ping","target":"session:ses-corpus-1"}`,
			at:      base.Add(7 * time.Minute),
		},
	}
	for _, event := range seed {
		if _, err := database.Pool.Exec(ctx, `
			insert into corpus.events (id, issue_key, artifact_id, project, seq, type, actor, payload, created_at)
			values ($1, $2, null, $3, $4, $5, $6::jsonb, $7::jsonb, $8)
		`, event.id, event.issueKey, event.project, event.seq, event.eventType, event.actor, event.payload, event.at); err != nil {
			t.Fatalf("seed corpus.events row %d (%s): %v", event.id, event.eventType, err)
		}
	}
	if derived, _ := deriveAsOfCorpus(t, database); !derived {
		t.Fatalf("deriveAsOfCorpus reported false on a database holding corpus.events")
	}
	return database
}

// requireFillCursorEmpty fails t if table still holds a fill cursor row: a derivation that writes
// every kept value itself owes no boot fill.
func requireFillCursorEmpty(t *testing.T, database *store.Store, table string) {
	t.Helper()
	var rows int
	if err := database.Pool.QueryRow(t.Context(), "select count(*) from public."+table).Scan(&rows); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	if rows != 0 {
		t.Fatalf("%s holds %d cursor row(s), want 0 after the derivation filled its kept value", table, rows)
	}
}

// asOfCostTable is rows as a table of aligned columns.
func asOfCostTable(rows []asOfCostRow) string {
	var table strings.Builder
	writer := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	fmt.Fprintln(writer, "statement\tcut\truns\tfirst ms\tmedian ms\tstatements\tlongest statement ms\tbound ms\twithin\tanswered")
	for _, row := range rows {
		if row.note != "" {
			fmt.Fprintf(writer, "%s\t%s\t0\t-\t-\t-\t-\t-\t%s\t-\n", row.statement, row.cut, row.note)
			continue
		}
		bound, within := "-", "-"
		if row.bound > 0 {
			bound = strconv.FormatInt(row.bound.Milliseconds(), 10)
			within = "yes"
			if row.median > row.bound {
				within = "OVER"
			}
		}
		first, median := strconv.FormatInt(row.first.Milliseconds(), 10), strconv.FormatInt(row.median.Milliseconds(), 10)
		if row.stopped {
			first, median = ">"+first, "-"
			within = fmt.Sprintf("OVER: stopped at the cap of %v, its statement cancelled", asOfCostCap)
		}
		fmt.Fprintf(writer, "%s\t%s\t%d\t%s\t%s\t%d\t%d\t%s\t%s\t%s\n", row.statement, row.cut, row.runs, first, median,
			row.statements, row.longest.Milliseconds(), bound, within, asOfCostAnswers(row.answers))
	}
	_ = writer.Flush()
	return table.String()
}

// asOfCostAnswers is the statuses the runs of a row answered: the one status when every run
// answered it, else each run's in the order of the runs.
func asOfCostAnswers(answers []int) string {
	statuses := make([]string, len(answers))
	for index, answer := range answers {
		statuses[index] = strconv.Itoa(answer)
	}
	if len(statuses) > 0 && !slices.ContainsFunc(statuses, func(status string) bool { return status != statuses[0] }) {
		return statuses[0]
	}
	return strings.Join(statuses, ", ")
}

// asOfCorpusSizes is the size of events with its indexes, of each index of events, of the keyword
// table with its indexes, and of search_items, which a search of the present reads, with its
// indexes.
func asOfCorpusSizes(t *testing.T, database *store.Store) string {
	t.Helper()
	return asOfSizes(t, database, `
		select 'events, its indexes and its TOAST (pg_total_relation_size)', pg_total_relation_size('public.events'), 0
		union all
		select 'events heap (pg_relation_size)', pg_relation_size('public.events'), 1
		union all
		select 'index ' || c.relname, pg_relation_size(c.oid), 2
		  from pg_index x join pg_class c on c.oid = x.indexrelid
		 where x.indrelid = 'public.events'::regclass
		union all
		select 'search_text_versions, its indexes and its TOAST (pg_total_relation_size)', pg_total_relation_size('public.search_text_versions'), 3
		union all
		select 'search_items, its indexes and its TOAST (pg_total_relation_size)', pg_total_relation_size('public.search_items'), 4
		order by 3, 1`)
}

// asOfSizes is the sizes that query reads, as aligned lines of a name and its size in MB: each row
// of query is a name, a size in bytes and an order, by which query sorts its rows.
func asOfSizes(t *testing.T, database *store.Store, query string) string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), query)
	if err != nil {
		t.Fatalf("read the corpus's sizes: %v", err)
	}
	defer rows.Close()
	var sizes strings.Builder
	writer := tabwriter.NewWriter(&sizes, 0, 0, 2, ' ', 0)
	for rows.Next() {
		var name string
		var bytes int64
		var order int
		if err := rows.Scan(&name, &bytes, &order); err != nil {
			t.Fatalf("scan the corpus's sizes: %v", err)
		}
		fmt.Fprintf(writer, "%s\t%.1f MB\n", name, float64(bytes)/(1<<20))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the corpus's sizes: %v", err)
	}
	_ = writer.Flush()
	return sizes.String()
}
