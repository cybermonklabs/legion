package api

import (
	"cmp"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// asOfCorpusSQL derives the present tables from corpus.events.
//
//go:embed testdata/asof_corpus_derive.test.sql
var asOfCorpusSQL string

var asOfCorpusDerived = []string{
	"projects", "issues", "artifacts", "artifact_versions", "artifact_version_counts", "document_search", "events",
	"issue_sessions", "asks", "comments", "messages",
}

var asOfCostCuts = []string{"2026-10-26T12:00:00Z", "2026-11-10T00:00:00Z"}

func asOfCostFixedCuts() ([]asof.Cut, error) {
	cuts := make([]asof.Cut, 0, len(asOfCostCuts)+1)
	for _, raw := range asOfCostCuts {
		cut, err := asof.ParseCut(raw)
		if err != nil {
			return nil, fmt.Errorf("parse the cut %s: %w", raw, err)
		}
		cuts = append(cuts, cut)
	}
	return cuts, nil
}

var asOfCostSearches = []struct{ label, query string }{
	{label: "a common word", query: "dispatch"},
	{label: "the commonest word", query: "issue"},
	{label: "a rare pair", query: "snapshot token"},
}

const (
	asOfCostRuns         = 3
	asOfCostCap          = 2 * time.Minute
	asOfCostBound        = 2 * time.Second
	asOfCostSearchMargin = 3 * time.Second
	asOfCostReader       = "alice"
	asOfCostPage         = 1000
)

// MeasureAsOfCost times the issue read, issue listing, an issue's asks, the inbox, open asks,
// event log pages and keyword searches at the present and at three cuts: the two fixed cuts and
// the newest event. The report includes late and capped runs without failing on either.
//
// Use a disposable PostgreSQL database with a restored log in public.events or a copy in
// corpus.events. For a copy, create the table below, then load the event log CSV into it.
// The operation migrates the database, derives the present tables from the copy and fills search
// data. It cannot derive document text or embeddings from the log.
//
//	create schema corpus;
//	create table corpus.events (id bigint primary key, issue_key text, artifact_id uuid, project text,
//	    seq integer, type text not null, actor jsonb not null, payload jsonb not null, created_at timestamptz not null);
//	\copy corpus.events (id, issue_key, artifact_id, project, seq, type, actor, payload, created_at) from program 'gunzip -c events.csv.gz' csv
func MeasureAsOfCost(ctx context.Context, out io.Writer, databaseURL string) (err error) {
	if databaseURL == "" {
		return errors.New("as-of-cost requires --database-url for a disposable database with a copy of the event log")
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open the corpus copy: %w", err)
	}
	defer database.Pool.Close()
	holds, err := asOfCorpusHoldsTheCopy(ctx, database)
	if err != nil {
		return err
	}
	if !holds {
		return errors.New("the database has no event log: load corpus.events or restore a dump with public.events")
	}
	started := time.Now()
	if err := database.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate the corpus copy: %w", err)
	}
	if _, err := fmt.Fprintf(out, "migrated the copy in %v\n", time.Since(started).Round(time.Millisecond)); err != nil {
		return err
	}
	derived, _, err := prepareAsOfCorpus(ctx, out, database)
	if err != nil {
		return err
	}
	prepared, err := prepareAsOfSearchItems(ctx, database)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "search_items: %s\n", strings.Join(prepared.steps, "; ")); err != nil {
		return err
	}

	var newest time.Time
	if err := database.Pool.QueryRow(ctx, `select max(created_at) from public.events`).Scan(&newest); err != nil {
		return fmt.Errorf("read the copy's newest event: %w", err)
	}
	cuts, err := asOfCostFixedCuts()
	if err != nil {
		return err
	}
	newestCut := asof.CutAt(newest)
	cuts = append(cuts, newestCut)
	started = time.Now()
	if err := fillAsOfCostTextVersions(ctx, database, newestCut); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "filled the keyword table to the copy's newest event in %v\n", time.Since(started).Round(time.Millisecond)); err != nil {
		return err
	}

	rig, shutdown, err := newAsOfCostRig(ctx, database, nil)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, shutdown()) }()

	// The present reads use the last cut's targets and supply the keyword searches' bounds.
	var rows []asOfCostRow
	targets, err := asOfCostTargetsAt(ctx, database, newestCut)
	if err != nil {
		return err
	}
	for _, read := range asOfCostReads(targets) {
		row, err := rig.time(ctx, out, "present "+read.statement, "present", read.target, 0)
		if err != nil {
			return err
		}
		rows = append(rows, row)
	}
	present := map[string]time.Duration{}
	for _, search := range asOfCostSearches {
		target := "/api/v1/search/results?" + url.Values{"q": {search.query}, "keywords_only": {"true"}}.Encode()
		row, err := rig.time(ctx, out, "present search, keyword only: "+search.label, "present", target, 0)
		if err != nil {
			return err
		}
		present[search.query] = row.median
		rows = append(rows, row)
	}
	const noEmbedding = "not timed: the copy holds no embedding (no event holds one), so the meaning legs would read no window"
	if derived {
		rows = append(rows, asOfCostRow{statement: "present search with meaning", cut: "present", note: noEmbedding})
	}

	for _, cut := range cuts {
		targets, err := asOfCostTargetsAt(ctx, database, cut)
		if err != nil {
			return err
		}
		for _, read := range asOfCostReads(targets) {
			row, err := rig.time(ctx, out, read.statement, cut.String(), asOfCostTargetAt(read.target, cut), asOfCostBound)
			if err != nil {
				return err
			}
			rows = append(rows, row)
		}
		for _, search := range asOfCostSearches {
			target := "/api/v1/search/results?" + url.Values{"q": {search.query}, "keywords_only": {"true"}}.Encode()
			row, err := rig.time(ctx, out, "search at the cut, keyword only, the document leg included: "+search.label, cut.String(),
				asOfCostTargetAt(target, cut), present[search.query]+asOfCostSearchMargin)
			if err != nil {
				return err
			}
			rows = append(rows, row)
		}
		if derived {
			rows = append(rows, asOfCostRow{statement: "search at the cut with meaning", cut: cut.String(), note: noEmbedding})
		}
	}

	if derived {
		if _, err := fmt.Fprintln(out, "documents carry no text in the copy (no event holds it), so the document leg reads each document's version at the cut and tests an empty vector"); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(out, "the copy's newest event is at %s\n%s", newestCut, asOfCostTable(rows)); err != nil {
		return err
	}
	sizes, err := asOfCorpusSizes(ctx, database)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "sizes:\n%s", sizes)
	return err
}

// newAsOfCostRig registers the real routes without opening a network listener. Its separate pool
// traces the routes' statements and inherits the store's session settings, including jit = off.
func newAsOfCostRig(ctx context.Context, database *store.Store, embedder embed.Embedder) (*asOfCostRig, func() error, error) {
	tracer := &asOfCostTracer{}
	config := database.Pool.Config()
	config.ConnConfig.Tracer = tracer
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, nil, fmt.Errorf("open the traced pool: %w", err)
	}
	traced := &store.Store{Pool: store.NewPool(pool)}
	keys := auth.SingleSigningKey("as-of-corpus-measurement")
	people := peoplestore.NewPgPeopleStore(traced.Pool, keys, nil)
	for _, person := range []string{asOfCostReader, "bob"} {
		if err := people.Record(ctx, person); err != nil {
			traced.Pool.Close()
			return nil, nil, fmt.Errorf("seed person %q: %w", person, err)
		}
	}
	const origin = "https://dispatch.example"
	broker := events.NewBroker()
	service := docs.New(docs.Deps{Store: traced, Events: broker, Origins: text.ServerOrigins(origin, nil, nil)})
	deps, err := NewDeps(DepsInput{
		Store: traced, Identity: identity.HeaderIdentity{People: people}, ServerURL: origin,
		Docs: service, Events: broker, Embedder: embedder,
	})
	if err != nil {
		shutdownErr := service.Shutdown(context.WithoutCancel(ctx))
		traced.Pool.Close()
		return nil, nil, errors.Join(fmt.Errorf("build API dependencies: %w", err), shutdownErr)
	}
	mux := http.NewServeMux()
	lifetime, stop := context.WithCancel(ctx)
	background := Register(mux, lifetime, deps)
	return &asOfCostRig{handler: mux, tracer: tracer, recordsRefusals: embedder != nil}, func() error {
		stop()
		background.Wait()
		defer traced.Pool.Close()
		return service.Shutdown(context.WithoutCancel(ctx))
	}, nil
}

// asOfCostTargetAt adds a cut to a target already constructed from escaped path and query values.
func asOfCostTargetAt(target string, cut asof.Cut) string {
	separator := "?"
	if strings.Contains(target, "?") {
		separator = "&"
	}
	return target + separator + asOfParameter + "=" + url.QueryEscape(cut.String())
}

// Only statements marked by the timed request enter the report. Overlapping statements count
// individually, and the report takes the longest, not their sum.
type asOfCostRead struct{}
type asOfCostStarted struct{}

type asOfCostTracer struct {
	mu      sync.Mutex
	count   int
	longest time.Duration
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
	c.count++
	c.longest = max(c.longest, elapsed)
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

func (c *asOfCostTracer) take() (int, time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	count, longest := c.count, c.longest
	c.count, c.longest = 0, 0
	return count, longest
}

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

type asOfCostRig struct {
	handler         http.Handler
	tracer          *asOfCostTracer
	recordsRefusals bool
}

// asOfCostResponse saves only the body prefix a non-200 diagnostic can print.
type asOfCostResponse struct {
	header http.Header
	code   int
	body   []byte
}

func (r *asOfCostResponse) Header() http.Header { return r.header }

func (r *asOfCostResponse) WriteHeader(code int) {
	if r.code == 0 {
		r.code = code
	}
}

func (r *asOfCostResponse) Write(body []byte) (int, error) {
	r.WriteHeader(http.StatusOK)
	if r.code != http.StatusOK {
		r.body = append(r.body, body[:min(len(body), 600*4-len(r.body))]...)
	}
	return len(body), nil
}

// time stops after the first run that exceeds its bound or is cancelled by the per-read cap.
// A successful historical read must acknowledge its cut. The meaning measurement also reports
// refusals, including the elapsed time of a timeout with no keyword fallback.
func (r *asOfCostRig) time(ctx context.Context, out io.Writer, statement, cut, target string, bound time.Duration) (asOfCostRow, error) {
	var runs [asOfCostRuns]time.Duration
	row := asOfCostRow{statement: statement, cut: cut, bound: bound}
	for i := range runs {
		r.tracer.take()
		readCtx, cancel := context.WithTimeout(context.WithValue(ctx, asOfCostRead{}, true), asOfCostCap)
		request, err := http.NewRequestWithContext(readCtx, http.MethodGet, target, nil)
		if err != nil {
			cancel()
			return row, fmt.Errorf("construct request for %s: %w", target, err)
		}
		request.Host = "example.com"
		request.RemoteAddr = "192.0.2.1:1234"
		request.RequestURI = target
		request.Header.Set(identity.UserHeader, asOfCostReader)
		response := &asOfCostResponse{header: make(http.Header)}
		started := time.Now()
		r.handler.ServeHTTP(response, request)
		elapsed := time.Since(started)
		expired := readCtx.Err() != nil
		cancel()
		if err := ctx.Err(); err != nil {
			return row, err
		}
		response.WriteHeader(http.StatusOK)
		runs[i] = elapsed
		row.runs++
		row.answers = append(row.answers, response.code)
		row.statements, row.longest = r.tracer.take()
		if response.code != http.StatusOK && expired {
			row.stopped = true
			break
		}
		switch {
		case response.code != http.StatusOK && !r.recordsRefusals:
			return row, fmt.Errorf("%s at %s: GET %s answered %d: %.600s", statement, cut, target, response.code, response.body)
		case response.code != http.StatusOK:
			if _, err := fmt.Fprintf(out, "%s at %s: run %d of GET %s answered %d: %.600s\n", statement, cut, row.runs, target, response.code, response.body); err != nil {
				return row, err
			}
		case cut != "present" && response.Header().Get(contracts.DispatchAsOfHeader) == "":
			return row, fmt.Errorf("%s at %s: GET %s answered with no %s header, so it did not answer as of the cut",
				statement, cut, target, contracts.DispatchAsOfHeader)
		}
		if bound > 0 && elapsed > bound {
			break
		}
	}
	row.first = runs[0]
	slices.Sort(runs[:row.runs])
	row.median = runs[row.runs/2]
	return row, nil
}

type asOfCostTargets struct {
	busiestIssue, askedIssue, askedProject string
	newestEventID                          int64
	issues, asks, events                   int64
}

// asOfCostTargetsAt selects the targets without an as-of context or time trace.
func asOfCostTargetsAt(ctx context.Context, database *store.Store, cut asof.Cut) (asOfCostTargets, error) {
	var targets asOfCostTargets
	err := database.Pool.QueryRow(ctx, `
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
		return targets, fmt.Errorf("read the targets of the reads at %s: %w", cut, err)
	}
	return targets, nil
}

type asOfCostTimed struct{ statement, target string }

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

func asOfCorpusHoldsTheCopy(ctx context.Context, database *store.Store) (bool, error) {
	for _, table := range []string{"corpus.events", "public.events"} {
		var exists, holds bool
		if err := database.Pool.QueryRow(ctx, `select to_regclass($1) is not null`, table).Scan(&exists); err != nil {
			return false, fmt.Errorf("read whether %s exists: %w", table, err)
		}
		if !exists {
			continue
		}
		if err := database.Pool.QueryRow(ctx, "select exists (select from "+table+")").Scan(&holds); err != nil {
			return false, fmt.Errorf("read whether %s holds rows: %w", table, err)
		}
		if holds {
			return true, nil
		}
	}
	return false, nil
}

// prepareAsOfCorpus derives a new copy, or completes a reused copy's issue_sessions fill before
// counting its rows. A restored dump without corpus.events is not derived or counted.
func prepareAsOfCorpus(ctx context.Context, out io.Writer, database *store.Store) (bool, map[string]int64, error) {
	var filled, copied bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from public.events), to_regclass('corpus.events') is not null`).Scan(&filled, &copied); err != nil {
		return false, nil, fmt.Errorf("read whether the copy is derived: %w", err)
	}
	if !copied {
		return false, nil, nil
	}
	if filled {
		if err := refillAsOfCorpusIssueSessions(ctx, out, database); err != nil {
			return false, nil, err
		}
	} else if err := applyAsOfCorpusDerivation(ctx, out, database, asOfCorpusSQL); err != nil {
		return false, nil, err
	}
	counts, err := measureAsOfCorpusCounts(ctx, out, database)
	return true, counts, err
}

func applyAsOfCorpusDerivation(ctx context.Context, out io.Writer, database *store.Store, statements string) error {
	started := time.Now()
	if _, err := database.Pool.Exec(ctx, statements); err != nil {
		return fmt.Errorf("derive the present tables from the copy: %w", err)
	}
	if _, err := fmt.Fprintf(out, "derived the present tables from corpus.events in %v\n", time.Since(started).Round(time.Millisecond)); err != nil {
		return err
	}
	started = time.Now()
	for _, table := range asOfCorpusDerived {
		if _, err := database.Pool.Exec(ctx, "vacuum analyze public."+table); err != nil {
			return fmt.Errorf("vacuum public.%s: %w", table, err)
		}
	}
	_, err := fmt.Fprintf(out, "vacuumed the derived tables in %v\n", time.Since(started).Round(time.Millisecond))
	return err
}

func refillAsOfCorpusIssueSessions(ctx context.Context, out io.Writer, database *store.Store) error {
	started := time.Now()
	written, err := database.FillIssueSessions(ctx)
	if err != nil {
		return fmt.Errorf("fill issue_sessions on the copy an earlier run derived: %w", err)
	}
	if _, err := database.Pool.Exec(ctx, "vacuum analyze public.issue_sessions"); err != nil {
		return fmt.Errorf("vacuum public.issue_sessions: %w", err)
	}
	_, err = fmt.Fprintf(out, "filled issue_sessions on the copy an earlier run derived: %d rows in %v\n", written, time.Since(started).Round(time.Millisecond))
	return err
}

type asOfSearchItemsPrepared struct {
	filled bool
	built  []string
	steps  []string
}

// prepareAsOfSearchItems fills the present search table before building missing indexes.
// The derivation writes with triggers disabled, so the migrated progress row can say done while
// the table is still empty. A corpus already filled and indexed needs no work.
func prepareAsOfSearchItems(ctx context.Context, database *store.Store) (asOfSearchItemsPrepared, error) {
	var empty, items, done bool
	var prepared asOfSearchItemsPrepared
	if err := database.Pool.QueryRow(ctx, `select not exists (select from public.search_items), exists (select from public.issues),
		(select done from public.search_items_fill)`).Scan(&empty, &items, &done); err != nil {
		return prepared, fmt.Errorf("read whether search_items is filled: %w", err)
	}
	if empty && items {
		if _, err := database.Pool.Exec(ctx, `update public.search_items_fill set kind = '', id = '', done = false, completed_at = null`); err != nil {
			return prepared, fmt.Errorf("reset the search items fill: %w", err)
		}
		done = false
	}
	if !done {
		started := time.Now()
		for _, index := range store.SearchIndexes() {
			if _, err := database.Pool.Exec(ctx, "drop index if exists "+index.Name); err != nil {
				return prepared, fmt.Errorf("drop %s to build it on the filled table: %w", index.Name, err)
			}
		}
		written, err := database.FillSearchItems(ctx)
		if err != nil {
			return prepared, fmt.Errorf("fill search_items: %w", err)
		}
		prepared.filled = true
		prepared.steps = append(prepared.steps, fmt.Sprintf("fill %v (%d rows)", time.Since(started).Round(time.Millisecond), written))
	}
	started := time.Now()
	built, err := database.BuildSearchIndexes(ctx)
	if err != nil {
		return prepared, fmt.Errorf("build the search indexes: %w", err)
	}
	prepared.built = built
	if !prepared.filled && len(built) == 0 {
		return prepared, nil
	}
	if _, err := database.Pool.Exec(ctx, `vacuum analyze public.search_items`); err != nil {
		return prepared, fmt.Errorf("vacuum search_items: %w", err)
	}
	prepared.steps = append(prepared.steps, fmt.Sprintf("search indexes built (%s) and the table analyzed in %v",
		strings.Join(built, ", "), time.Since(started).Round(time.Millisecond)))
	return prepared, nil
}

func measureAsOfCorpusCounts(ctx context.Context, out io.Writer, database *store.Store) (map[string]int64, error) {
	counts := make(map[string]int64, len(asOfCorpusDerived))
	lines := make([]string, 0, len(asOfCorpusDerived))
	for _, table := range asOfCorpusDerived {
		var rows int64
		if err := database.Pool.QueryRow(ctx, "select count(*) from public."+table).Scan(&rows); err != nil {
			return nil, fmt.Errorf("count public.%s: %w", table, err)
		}
		counts[table] = rows
		lines = append(lines, fmt.Sprintf("%s %d", table, rows))
	}
	_, err := fmt.Fprintf(out, "tables derived from the copy of the event log (testdata/asof_corpus_derive.test.sql), with their rows: %s\n",
		strings.Join(lines, ", "))
	return counts, err
}

// fillAsOfCostTextVersions waits for the database clock and then for the keyword fill's stored
// reach to cover the cut. Timed reads can use that stored reach without recomputing it.
func fillAsOfCostTextVersions(ctx context.Context, database *store.Store, cut asof.Cut) error {
	past := cut.Time().Add(cmp.Or(database.TextVersionsReachMargin, time.Second))
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	for {
		var ready bool
		if err := database.Pool.QueryRow(ctx, `select clock_timestamp() > $1`, past).Scan(&ready); err != nil {
			return fmt.Errorf("read the database's clock: %w", err)
		}
		if ready {
			break
		}
		select {
		case <-poll.C:
		case <-ctx.Done():
			return fmt.Errorf("wait for the database clock to pass %s: %w", past, ctx.Err())
		}
	}
	horizon := events.NewHorizon(database.Pool)
	for {
		if err := textversions.FillToHorizon(ctx, database, horizon, versions.HeadForm); err != nil {
			return fmt.Errorf("fill the keyword table: %w", err)
		}
		var stored *time.Time
		if err := database.Pool.QueryRow(ctx, `
			select (select reach from public.search_text_versions_fill where id = 1 and rules >= $1)
		`, store.TextVersionsRules).Scan(&stored); err != nil {
			return fmt.Errorf("read the keyword table's stored reach: %w", err)
		}
		if stored != nil && !stored.Before(cut.Time()) {
			break
		}
		select {
		case <-poll.C:
		case <-ctx.Done():
			return fmt.Errorf("wait for the keyword table's stored reach to cover %s: %w", cut, ctx.Err())
		}
	}
	if _, err := database.Pool.Exec(ctx, `vacuum analyze public.search_text_versions`); err != nil {
		return fmt.Errorf("vacuum the keyword table: %w", err)
	}
	return nil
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
func asOfCorpusSizes(ctx context.Context, database *store.Store) (string, error) {
	return asOfSizes(ctx, database, `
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
func asOfSizes(ctx context.Context, database *store.Store, query string) (string, error) {
	rows, err := database.Pool.Query(ctx, query)
	if err != nil {
		return "", fmt.Errorf("read the corpus's sizes: %w", err)
	}
	defer rows.Close()
	var sizes strings.Builder
	writer := tabwriter.NewWriter(&sizes, 0, 0, 2, ' ', 0)
	for rows.Next() {
		var name string
		var bytes int64
		var order int
		if err := rows.Scan(&name, &bytes, &order); err != nil {
			return "", fmt.Errorf("scan the corpus's sizes: %w", err)
		}
		fmt.Fprintf(writer, "%s\t%.1f MB\n", name, float64(bytes)/(1<<20))
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("read the corpus's sizes: %w", err)
	}
	_ = writer.Flush()
	return sizes.String(), nil
}
