//go:build testhooks

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const application = "single-searches"

var kinds = []string{"every", "one-large", "one-small"}

// standIn answers the vector of the search that runs, after the time that the model takes.
type standIn struct {
	identity string
	waits    time.Duration
	vector   []float32
}

func (s *standIn) Embed(ctx context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(s.waits):
	}
	out := make([][]float32, len(texts))
	for i := range out {
		out[i] = s.vector
	}
	return out, nil
}
func (s *standIn) Identity() string     { return s.identity }
func (s *standIn) Limits() embed.Limits { return new(embed.BedrockClient).Limits() }

type search struct {
	n              int
	kind           string
	project, words string
	lexemes        int
	vector         []float32
}

// took is one search that ran. Each part but hit and read is in milliseconds.
type took struct {
	search                                       *search
	form, way, state                             string
	round                                        int
	words, embed, walks, slowest, second, page   float64
	whole, cpu, busy, io, hit, read, workers, at float64
	total, listed, broadened                     int
	partNames                                    map[string]bool
}

// used is what the database counted of its own work so far.
type used struct {
	sessions                     map[int32]float64
	busy, io, hit, read, workers float64
}

type counts struct {
	watch *pgx.Conn
	// proc says that the role may read how long each process ran on a processor.
	proc, workers bool
	// own is what one reading of these counts adds to the next one.
	own float64
}

// now waits until the pool has every connection back, as each hands in its counts then.
func (c *counts) now(ctx context.Context, pool *store.Pool) (used, error) {
	for pool.Stat().AcquiredConns() > 0 {
		time.Sleep(200 * time.Microsecond)
	}
	workers := "0::float8"
	if c.workers {
		workers = "d.parallel_workers_launched::float8"
	}
	u := used{sessions: map[int32]float64{}}
	if err := c.watch.QueryRow(ctx, `select d.active_time, d.blk_read_time, d.blks_hit::float8, d.blks_read::float8, `+workers+`, pg_stat_force_next_flush()::text from pg_stat_database d where d.datname = current_database()`).Scan(&u.busy, &u.io, &u.hit, &u.read, &u.workers, new(*string)); err != nil || !c.proc {
		return u, err
	}
	rows, err := c.watch.Query(ctx, `select pid, split_part(coalesce(nullif(pg_read_file('/proc/' || pid || '/schedstat', true), ''), '0'), ' ', 1)::float8 / 1e6 from pg_stat_activity where application_name = $1`, application)
	if err != nil {
		return u, err
	}
	var backend int32
	var ms float64
	_, err = pgx.ForEachRow(rows, []any{&backend, &ms}, func() error { u.sessions[backend] = ms; return nil })
	return u, err
}

func (c *counts) since(from, now used, one *took) {
	for backend, ms := range now.sessions {
		one.cpu += ms - from.sessions[backend]
	}
	one.busy, one.io = max(0, now.busy-from.busy-c.own), now.io-from.io
	one.hit, one.read, one.workers = now.hit-from.hit, now.read-from.read, now.workers-from.workers
}

// state names what an answer lacks. canceled: a statement ran into its limit, and no answer came. by_words: the half by meaning did, and
// the search by words answered. no_embedding: the server waited no longer for the embedding, and answered by words. in_part: a part of the
// half by meaning is left out. marked: another mark of the server.
func state(degraded string, err error) string {
	switch {
	case core.SearchStatementEnded(err) || errors.Is(err, core.ErrSearchTimedOut) || errors.Is(err, core.ErrSearchDeadlinePassed):
		return "canceled"
	case err != nil:
		return "failed"
	case degraded == contracts.SearchDegradedMeaningTimeout:
		return "by_words"
	case degraded == contracts.SearchDegradedEmbedderUnavailable:
		return "no_embedding"
	case degraded == contracts.SearchDegradedMeaningPartial:
		return "in_part"
	case degraded != "":
		return "marked"
	}
	return "ok"
}

// quiet waits at most 16 seconds, one more than a statement's limit, until no session of the server runs a statement.
func quiet(ctx context.Context, watch *pgx.Conn) error {
	for range 160 {
		var busy bool
		if err := watch.QueryRow(ctx, `select exists (select from pg_stat_activity where application_name = $1 and state = 'active')`, application).Scan(&busy); err != nil || !busy {
			return err
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil
}

// member is what the server reads for a full member whose login no row of people names: every project that is not private.
func member(ctx context.Context, q store.Queryer) (model.Viewer, error) {
	full, err := access.Resolve(ctx, q, model.Actor{Kind: "user", ID: "single-searches-nobody", Credential: &model.Credential{}})
	if err != nil {
		return full, err
	}
	return full, q.QueryRow(ctx, `select coalesce(array_agg(key order by key collate "C"), '{}') from public.projects where visibility = 'public'`).Scan(&full.Sees)
}

// draw reads the searches and gives each the stored vector of an issue: of its own project, or of a project that the seed chooses.
func draw(t *testing.T, ctx context.Context, watch *pgx.Conn, seed, each int) (searches []*search, identity string) {
	began := time.Now()
	rows, err := watch.Query(ctx, drawSQL, int64(seed), each)
	if err != nil {
		t.Fatalf("draw the searches: %s", code(err))
	}
	var n int
	var kind, words string
	var project *string
	if _, err := pgx.ForEachRow(rows, []any{&n, &kind, &project, &words}, func() error {
		one := &search{n: n, kind: kind, words: words}
		if project != nil {
			one.project = *project
		}
		searches = append(searches, one)
		return nil
	}); err != nil {
		t.Fatalf("draw the searches: %s", code(err))
	}
	if len(searches) == 0 {
		t.Fatal("draw the searches: none came")
	}
	var homes []string
	if err := watch.QueryRow(ctx, `select array_agg(p.project_key order by md5(p.project_key || $1::text)) from public.search_word_projects p where p.items > 0`, fmt.Sprint(seed)).Scan(&homes); err != nil {
		t.Fatalf("read the projects: %s", code(err))
	}
	if err := watch.QueryRow(ctx, `select model from public.embeddings where kind = 'issue' and embedding is not null order by id limit 1`).Scan(&identity); err != nil {
		t.Fatalf("read a stored vector: %s", code(err))
	}
	different := map[string]bool{}
	for _, one := range searches {
		if err := watch.QueryRow(ctx, `select cardinality(tsvector_to_array(to_tsvector('english', $1)))`, one.words).Scan(&one.lexemes); err != nil {
			t.Fatalf("count the words: %s", code(err))
		}
		var id, text string
		home := cmp.Or(one.project, homes[one.n%len(homes)])
		for _, from := range []string{fmt.Sprintf("%s-%d", home, 1+(one.n*7)%97), ""} {
			err = watch.QueryRow(ctx, `select id, embedding::text from public.embeddings where kind = 'issue' and id >= $1 and embedding is not null and model = $2 order by id limit 1`, from, identity).Scan(&id, &text)
			if !errors.Is(err, pgx.ErrNoRows) {
				break
			}
		}
		if err == nil {
			err = json.Unmarshal([]byte(text), &one.vector)
		}
		if err != nil {
			t.Fatalf("read a stored vector: %s", code(err))
		}
		different[id] = true
	}
	for _, kind := range kinds {
		of := 0
		for _, one := range searches {
			of += flagged(one.kind == kind)
		}
		say("draw", "kind", kind, "searches", of)
	}
	say("draw", "kind", "all", "searches", len(searches), "different_vectors", len(different), "seconds", time.Since(began).Seconds())
	return searches, identity
}

type program struct {
	t       *testing.T
	ctx     context.Context
	pool    *store.Pool
	counts  *counts
	servers map[string]*api.ServerForTest
	embed   *standIn
	viewer  model.Viewer
	origin  searchorigin.Origin
	started time.Time
	until   time.Time
}

// warming is the round of a search that runs while the other connections are held: the counts wait for every connection, so it has none.
const warming = -1

// run sends one search to the server of a form and says what it took.
func (p *program) run(one *search, form string, round int) *took {
	p.embed.vector = one.vector
	parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: one.words, Project: one.project, Limit: 20, KeywordsOnly: os.Getenv("SINGLE_WORDS_ONLY") != "", Viewer: p.viewer, Who: model.Actor{Kind: "user", ID: "single-searches-nobody"}})
	trace := core.NewSearchTrace()
	var from used
	if round != warming {
		var err error
		if from, err = p.counts.now(p.ctx, p.pool); err != nil {
			p.t.Fatalf("read the database's counts: %s", code(err))
		}
	}
	began := time.Now()
	response, err := api.ServerRunSearchForTest(p.servers[form], core.WithSearchTrace(core.WithHeldViewerForTest(p.ctx, p.viewer), trace), p.origin, parameters)
	it := &took{search: one, form: form, way: "none", round: round, whole: float64(time.Since(began).Microseconds()) / 1000, at: began.Sub(p.started).Seconds(),
		state: state(string(response.Degraded), err), total: response.Total, listed: len(response.Results), broadened: flagged(response.Query.Broadened), partNames: map[string]bool{}}
	api.ServerDetachedForTest(p.servers[form]).Wait()
	if it.state != "ok" {
		if err := quiet(p.ctx, p.counts.watch); err != nil {
			p.t.Fatalf("wait for the server's sessions: %s", code(err))
		}
	}
	if round != warming {
		now, err := p.counts.now(p.ctx, p.pool)
		if err != nil {
			p.t.Fatalf("read the database's counts: %s", code(err))
		}
		p.counts.since(from, now, it)
	}
	parts := map[string]*float64{"bm25_read": &it.words, "embed": &it.embed, "statement_round_1": &it.walks, "statement_slowest_walk": &it.slowest, "statement_round_2": &it.second, "statement_page": &it.page}
	for _, step := range core.SearchStepsForTest(trace) {
		if part := parts[step.Name]; part != nil {
			*part += float64(step.US) / 1000
			it.partNames[step.Name] = true
		}
		if step.Path != "" && step.Name == "bm25_read" {
			it.way = step.Path
		}
	}
	part := func(name string) any {
		if !it.partNames[name] {
			return "-"
		}
		return *parts[name]
	}
	processor := any("-")
	if p.counts.proc {
		processor = it.cpu
	}
	say("search", "kind", one.kind, "n", one.n, "form", form, "round", round, "way", it.way, "lexemes", one.lexemes, "state", it.state, "whole", it.whole,
		"words", part("bm25_read"), "embed", part("embed"), "walks", part("statement_round_1"), "slowest_walk", part("statement_slowest_walk"), "second", part("statement_round_2"), "page", part("statement_page"),
		"cpu", processor, "busy", it.busy, "io", it.io, "workers", int(it.workers), "pages_hit", int(it.hit), "pages_read", int(it.read), "total", it.total, "listed", it.listed, "broadened", it.broadened, "at", it.at)
	if it.state == "failed" {
		fmt.Printf("failed: %s\n", code(err))
	}
	return it
}

func measure(t *testing.T, databaseURL string, try bool, until time.Time) {
	ctx := context.Background()
	at, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal("DATABASE_URL cannot be read")
	}
	query := at.Query()
	query.Set("application_name", application)
	query.Set("default_transaction_read_only", "on")
	at.RawQuery = query.Encode()
	opened, err := store.Open(ctx, at.String())
	if err != nil {
		t.Fatalf("open the store: %s", code(err))
	}
	database := storetest.Reopened(t, opened, func(config *pgxpool.Config) {
		keepConnections(config, connections)
		before := config.AfterRelease
		config.AfterRelease = func(connection *pgx.Conn) bool {
			_, err := connection.Exec(ctx, "select pg_stat_force_next_flush()")
			return err == nil && (before == nil || before(connection))
		}
	})
	opened.Pool.Close()
	watch, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open the watching session: %s", code(err))
	}
	for _, setting := range []string{"set default_transaction_read_only = on", "set statement_timeout = '5min'", "set client_connection_check_interval = '1s'", "set max_parallel_workers_per_gather = 0"} {
		if _, err := watch.Exec(ctx, setting); err != nil {
			t.Fatalf("open the watching session: %s", code(err))
		}
	}
	count := &counts{watch: watch}
	var version int
	if err := watch.QueryRow(ctx, `select current_setting('server_version_num')::int`).Scan(&version); err != nil {
		t.Fatalf("read the version: %s", code(err))
	}
	count.workers = version >= 180000
	count.proc = watch.QueryRow(ctx, `select split_part(pg_read_file('/proc/self/schedstat'), ' ', 1)::float8`).Scan(new(float64)) == nil
	say("processor_time", "cpu_from_proc", flagged(count.proc), "workers_counted", flagged(count.workers))
	each, rounds := number("SINGLE_EACH", 100), number("SINGLE_ROUNDS", 2)
	if try {
		each, rounds = 1, 1
	}
	searches, identity := draw(t, ctx, watch, number("SINGLE_SEED", 9502), each)
	viewer, err := member(ctx, watch)
	if err != nil {
		t.Fatalf("read what a full member sees: %s", code(err))
	}
	say("reader", "projects", len(viewer.Sees), "sees_every_row", flagged(access.SeesEveryRow(viewer)))
	p := &program{t: t, ctx: ctx, pool: database.Pool, counts: count, servers: map[string]*api.ServerForTest{}, viewer: viewer, started: time.Now(), until: until,
		embed:  &standIn{identity: identity, waits: time.Duration(number("SINGLE_EMBED_MS", 400)) * time.Millisecond, vector: searches[0].vector},
		origin: searchorigin.FromRoute(httptest.NewRequest(http.MethodGet, searchorigin.V1Search.String(), nil), searchorigin.V1Search)}
	asked := os.Getenv("SINGLE_FORMS")
	var run []string
	for _, form := range forms {
		runs := (asked == "" || slices.Contains(strings.Split(asked, ","), form.name)) && (!form.graphs || number("SINGLE_GRAPHS", 0) > 0)
		say("form", "name", form.name, "runs", flagged(runs))
		if !runs {
			continue
		}
		options := testserver.TestServerOptions{Store: database, SearchTestOptions: apitest.SearchTestOptions{Embedder: p.embed, SearchOneKeywordList: true, SearchItemsWorkerRuns: true}}
		if bound := number("SINGLE_EXACT_BOUND", 0); bound > 0 { // a rehearsal's few rows would all be compared one by one
			options.MeaningGraphTuning = func(kind store.MeaningGraphKind) store.MeaningGraphKind {
				kind.ExactBound = bound
				return kind
			}
		}
		form.set(&options.SearchTestOptions)
		_, _, _, served := testserver.NewRegisteredTestServer(t, options)
		*api.ServerEmbedBudgetForTest(served) = 0
		if short := number("SINGLE_LIMIT_MS", 0); short > 0 {
			*api.ServerSearchBoundForTest(served) = time.Duration(short) * time.Millisecond
		}
		p.servers[form.name] = served
		run = append(run, form.name)
	}
	if len(run) == 0 {
		t.Fatal("no form can run")
	}
	var readings []float64
	last, err := count.now(ctx, database.Pool)
	for range 11 {
		if err != nil {
			t.Fatalf("read the database's counts: %s", code(err))
		}
		var next used
		next, err = count.now(ctx, database.Pool)
		readings, last = append(readings, next.busy-last.busy), next
	}
	slices.Sort(readings)
	count.own = readings[len(readings)/2]
	say("watch", "busy_of_one_reading", fmt.Sprintf("%.3f", count.own))
	if !try {
		var first []func()
		for _, form := range run {
			first = append(first, func() { p.run(searches[0], form, warming) })
		}
		warmed, served := warm(t, ctx, watch, database.Pool, first, until)
		say("warm", "connections", len(warmed), "searches_on_each", len(first), "served", served)
	}
	var all []*took
	left := 0
	one := func(s *search, form string, round int) {
		if time.Now().After(until) {
			left++
			return
		}
		all = append(all, p.run(s, form, round))
	}
	for _, kind := range kinds {
		var of []*search
		for _, s := range searches {
			if s.kind == kind {
				of = append(of, s)
			}
		}
		if len(of) == 0 {
			continue
		}
		for i, s := range of {
			for turn := range run {
				one(s, run[(turn+i)%len(run)], 0)
			}
		}
		for round := 1; round <= rounds; round++ {
			for turn := range run {
				if round%2 == 0 {
					turn = len(run) - 1 - turn
				}
				from := time.Now().UTC()
				for _, s := range of {
					one(s, run[turn], round)
				}
				say("block", "kind", kind, "form", run[turn], "round", round, "from", from.Format(time.RFC3339), "to", time.Now().UTC().Format(time.RFC3339), "searches", len(of))
			}
		}
	}
	tables(all, run, count.proc)
	broken := 0
	for _, it := range all {
		broken += flagged(it.state != "ok")
	}
	say("end", "state", "ran", "searches", len(all), "not_ok", broken, "not_reached", left, "seconds", time.Since(p.started).Seconds())
	if broken+left > 0 {
		os.Exit(3)
	}
	os.Exit(0)
}
