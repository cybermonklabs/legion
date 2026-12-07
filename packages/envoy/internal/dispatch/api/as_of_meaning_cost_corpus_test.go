//go:build benchdb

// as_of_meaning_cost_corpus_test.go holds the record of what the meaning arms of a search at a past
// time cost at production's counts: TestAsOfMeaningCostOnASyntheticCorpus, on the database
// DISPATCH_ASOF_SYNTHETIC_URL names, which CI never starts. It builds only under the benchdb tag
// (go test -tags benchdb), so no CI target runs it; the corpus it builds is
// as_of_meaning_cost_test.go's, which the untagged tests build at a small scale too.
package api

import (
	"cmp"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The environment of TestAsOfMeaningCostOnASyntheticCorpus: the database it builds the corpus in
// and times it on, the factor of every count, the memory and the parallel workers of the builds of
// each index of asOfSyntheticVectorIndexes, and the one query and the one cut it times in place of
// every query and every cut.
const (
	asOfSyntheticURLEnv     = "DISPATCH_ASOF_SYNTHETIC_URL"
	asOfSyntheticScaleEnv   = "DISPATCH_ASOF_SYNTHETIC_SCALE"
	asOfSyntheticMemoryEnv  = "DISPATCH_ASOF_SYNTHETIC_MAINTENANCE_WORK_MEM"
	asOfSyntheticWorkersEnv = "DISPATCH_ASOF_SYNTHETIC_WORKERS"
	asOfSyntheticQueryEnv   = "DISPATCH_ASOF_SYNTHETIC_QUERY"
	asOfSyntheticCutEnv     = "DISPATCH_ASOF_SYNTHETIC_CUT"
)

// asOfProductionCounts are production's counts, read on 2026-11-24: the windows from GET
// /api/v1/search/coverage at 13:3xZ (current), every other count from a copy of production's event
// log, 1,116,567 events from 2026-10-16T05:50:24.691734Z to 2026-11-24T13:41:25.812227Z, by the
// type of its events. documents, files and images are the artifact.created events of each kind;
// versions the artifact.version events, over versionedDocuments documents; asks the ask.opened
// events; messageAnswers the message.answered events, each a reply message.
var asOfProductionCounts = asOfSyntheticCounts{
	projects: 22, issues: 13_493,
	documents: 30_417, files: 29_870, images: 5_377,
	versions: 321_077, versionedDocuments: 26_714,
	issueComments: 146_936, documentComments: 861,
	messages: 29_642, messageAnswers: 2_716,
	asks: 10_388, askAnswers: 6_647, askEdits: 5_268, askResolutions: 3_613,
	issueUpdates: 99_681, issueCloses: 10_585, issueClaims: 16_941, issueReleases: 7_222,
	results: 209_287, childStatuses: 70_343, handoffs: 46_995,
	issueWindows: 13_490, documentWindows: 1_280_668, commentWindows: 279_605,
	messageWindows: 56_166, askWindows: 17_717,
}

// asOfSyntheticQueries are the queries the timed searches send: the plan's three, which
// TestAsOfCostOnACorpusCopy sends too (asOfCostSearches), and a made-up word. The test refuses
// a query that shares a lexeme with a text of the corpus (asOfSyntheticCheckQueries), so the
// keyword legs of the searches match nothing and the time is the meaning arms'.
var asOfSyntheticQueries = []string{"issue", "dispatch", "snapshot token", "wibbleflorp"}

// TestAsOfMeaningCostOnASyntheticCorpus times the meaning arms of a search at a past time
// (searchAsOfMeaningQuery) at production's counts, on a corpus it makes up from end to end. It
// sends GET /api/v1/search/results with meaning (no keywords_only) through the server, with a
// stand-in embedder that answers a fixed random unit vector for each query, for each of the plan's
// three queries and a made-up word (asOfSyntheticQueries), none of which shares a lexeme with a
// text of the corpus, which the test checks before the build (asOfSyntheticCheckQueries): at the
// present, at the plan's two cuts (asOfCostCuts) and at the corpus's newest event, three runs
// each. It prints one table: the first run and the median of the runs (the whole request), how
// many statements the last run sent and the longest of them, and the status each run answered,
// including a 503 when a meaning timeout has no keyword fallback results. A successful
// fallback appears as a 200 whose elapsed time includes the timeout. The report gives the sizes
// of events, the keyword table, embeddings and each of its HNSW indexes, and the time of each
// build step.
//
// Why the data is synthetic: no text of production may leave production
// (dispatch://INFRA-5539/spec#b-rd4-copy), and production's own embeddings cannot be copied, as
// no dump of them exists. So every text of the corpus is made of a fixed vocabulary of made-up
// words, every key, id and actor is made up, and each vector is random. Random vectors of 1,536
// dimensions are near orthogonal: they spread pgvector's HNSW graph unlike production's
// embeddings, which cluster by meaning, and no window scores above searchMeaningFloor against a
// query. The figure is what these arms cost over a graph of production's size, and no measure of
// what production's arms cost. Nor does the corpus hold what the event log does not give: the
// graph's nodes, the blocks of a document and its text, as TestAsOfCostOnACorpusCopy's copy does
// not.
//
// The counts are production's, read on 2026-11-24 (asOfProductionCounts), and the events are
// spread over production's span as production's log grew (asOfProductionLog), so each cut holds
// about the share of the log it holds in production. What the counts do not give is a choice of
// this test, each named beside asOfSyntheticProjectShare, and the busy issues of
// asOfSyntheticCorpus.busyIssue. The corpus is written as production's log, into corpus.events,
// and the present tables are derived from it and the keyword table filled as
// TestAsOfCostOnACorpusCopy derives and fills its copy (deriveAsOfCorpus, fillTextVersionsPast).
// Each window of embeddings is one row, embedded after its item last changed, with every HNSW
// index of embeddings (asOfSyntheticVectorIndexes) dropped while the rows load and built again
// after.
//
// To run it: make an empty database on a server with pgvector (createdb, or create database
// through psql) and name it in DISPATCH_ASOF_SYNTHETIC_URL. DISPATCH_ASOF_SYNTHETIC_SCALE (a
// factor, default 1) multiplies every count: 0.01 proves the test end to end in minutes, where 1
// writes 1.65 million vectors of 6 KB each, which needs a machine with room for them and their
// indexes. DISPATCH_ASOF_SYNTHETIC_MAINTENANCE_WORK_MEM (default 1GB) and
// DISPATCH_ASOF_SYNTHETIC_WORKERS (default 2) are the maintenance_work_mem and the
// max_parallel_maintenance_workers of the indexes' builds. DISPATCH_ASOF_SYNTHETIC_QUERY, when set,
// is the one query the test times in place of asOfSyntheticQueries, embedded and checked as they
// are. DISPATCH_ASOF_SYNTHETIC_CUT, when set, is the one cut the test times: present times the
// present search alone, newest the search at the corpus's newest event alone, and an RFC 3339 time
// (asof.ParseCut) the search at that cut alone; any other value fails the test before the build.
// With the two, a job that restarts PostgreSQL between runs times one query at one cut in each
// process, its first run on cold shared buffers; the corpus's newest event is read only when it is
// timed. The test migrates the database. A database that holds the corpus already (its
// embeddings) is timed as it stands, with no build, so a second run after a restart of Postgres
// reads cold shared buffers; a database that holds an event log and no embedding is a build that
// stopped, which the test refuses: make a new one. It is gated on DISPATCH_ASOF_SYNTHETIC_URL and
// on the benchdb tag, so CI never runs it, and it fails no bound.
//
// It is an opt-in measurement, outside INFRA-3149's R1 as internal/dispatch/benchtime's
// DISPATCH_BENCH_DATABASE_URL is (dispatch://INFRA-3149/comment/a7fdd745-bc3e-4680-aedb-0379debe979d):
// DISPATCH_ASOF_SYNTHETIC_URL names a database the operator makes for it, this test alone reads
// the variable, no workflow or test command of the repository sets it, and a read stopped at
// asOfCostCap is a row of the record, never a failure.
func TestAsOfMeaningCostOnASyntheticCorpus(t *testing.T) {
	// Not parallel: it times reads with a wall clock, and the clock, the cores and Postgres's shared
	// buffers are the whole process's and server's, which the package's parallel tests use at the
	// same time. It runs only where DISPATCH_ASOF_SYNTHETIC_URL is set, which CI never sets, and the
	// marker holds all the same.
	databaseURL := os.Getenv(asOfSyntheticURLEnv)
	if databaseURL == "" {
		t.Skip(asOfSyntheticURLEnv + " must name an empty database on a server with pgvector " +
			"(TestAsOfMeaningCostOnASyntheticCorpus's doc comment says how to run it); the test builds a synthetic corpus " +
			"at production's counts there and times a search at a past time on it")
	}
	scale := asOfSyntheticSetting(t, asOfSyntheticScaleEnv, 1.0, func(value string) (float64, error) { return strconv.ParseFloat(value, 64) })
	workers := asOfSyntheticSetting(t, asOfSyntheticWorkersEnv, 2, strconv.Atoi)
	memory := cmp.Or(os.Getenv(asOfSyntheticMemoryEnv), "1GB")
	if scale <= 0 || workers < 0 {
		t.Fatalf("%s must be above 0 (it is %v) and %s at least 0 (it is %d)", asOfSyntheticScaleEnv, scale, asOfSyntheticWorkersEnv, workers)
	}
	queries := asOfSyntheticQueries
	// The route searches q with its surrounding space trimmed, and embeds what it searches.
	if query := strings.TrimSpace(os.Getenv(asOfSyntheticQueryEnv)); query != "" {
		queries = []string{query}
	}
	timed := asOfSyntheticSetting(t, asOfSyntheticCutEnv, asOfSyntheticEveryCut(t), asOfSyntheticOneCut)
	ctx := t.Context()
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open the synthetic corpus's database: %v", err)
	}
	t.Cleanup(database.Pool.Close)
	database = storetest.Reopened(t, database, asOfJITOff)
	asOfSyntheticCheckQueries(t, database, queries)
	started := time.Now()
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate the synthetic corpus's database: %v", err)
	}
	steps := []string{fmt.Sprintf("migration %v", time.Since(started).Round(time.Millisecond))}

	var embedded, logged, indexed bool
	if err := database.Pool.QueryRow(ctx, `
		select exists (select from public.embeddings),
		       exists (select from public.events) or to_regclass('corpus.events') is not null,
		       (select bool_and(to_regclass('public.' || n) is not null) from unnest($1::text[]) n)`,
		asOfSyntheticVectorIndexes).Scan(&embedded, &logged, &indexed); err != nil {
		t.Fatalf("read whether the database holds the synthetic corpus: %v", err)
	}
	switch {
	case embedded:
		var windows float64
		if err := database.Pool.QueryRow(ctx, `select reltuples from pg_class where oid = 'public.embeddings'::regclass`).Scan(&windows); err != nil {
			t.Fatalf("read how many windows the corpus holds: %v", err)
		}
		t.Logf("the database holds the synthetic corpus already (about %.0f windows embedded): no step of its build runs, "+
			"and the reads are timed on it as it stands", windows)
		steps = append(steps, "the corpus's build skipped: an earlier run built it")
		if !indexed {
			t.Logf("a vector index is missing (a build that stopped while it built the indexes): building each missing one")
			steps = append(steps, asOfSyntheticFinish(t, database, memory, workers)...)
		}
	case logged:
		t.Fatalf("the database %s names holds an event log and no embedding: a build of the corpus that stopped part way. "+
			"Make a new empty database and name it", asOfSyntheticURLEnv)
	default:
		counts := asOfProductionCounts.scaled(scale)
		t.Logf("building the synthetic corpus at scale %v: %+v", scale, counts)
		steps = append(steps, buildAsOfSyntheticCorpus(t, database, counts, memory, workers)...)
	}

	cuts, heading := timed.fixed, ""
	if timed.newest {
		var newest time.Time
		if err := database.Pool.QueryRow(ctx, `select max(created_at) from public.events`).Scan(&newest); err != nil {
			t.Fatalf("read the corpus's newest event: %v", err)
		}
		cuts = append(cuts, asof.CutAt(newest))
		heading = fmt.Sprintf("the corpus's newest event is at %s\n", cuts[len(cuts)-1])
	}

	tracer := &asOfCostTracer{}
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, tracer: tracer, embedder: asOfSyntheticEmbedder(queries)})
	searches := &asOfCostRig{handler: handler, tracer: tracer, recordsRefusals: true}
	search := func(query string) string {
		return "/api/v1/search/results?" + url.Values{"q": {query}}.Encode()
	}
	rows := []asOfCostRow{}
	if timed.present {
		for _, query := range queries {
			rows = append(rows, searches.time(t, "present search with meaning, q="+query, "present", search(query), 0))
		}
	}
	for _, cut := range cuts {
		for _, query := range queries {
			rows = append(rows, searches.time(t, "search at the cut with meaning, q="+query, cut.String(), withAsOf(t, search(query), cut), 0))
		}
	}
	t.Logf("%s%s", heading, asOfCostTable(rows))
	t.Logf("sizes:\n%s%s", asOfCorpusSizes(t, database), asOfSizes(t, database, `
		select 'embeddings, its indexes and its TOAST (pg_total_relation_size)', pg_total_relation_size('public.embeddings'), 0
		union all
		select 'embeddings heap (pg_relation_size)', pg_relation_size('public.embeddings'), 1
		union all
		select 'index ' || n, pg_relation_size(to_regclass('public.' || n)), 2
		  from unnest(array['`+strings.Join(asOfSyntheticVectorIndexes, "', '")+`']) n
		order by 3, 1`))
	t.Logf("steps: %s", strings.Join(steps, "; "))
}

// asOfSyntheticSetting is the value of the environment variable name, parsed by parse, or
// otherwise when it is unset.
func asOfSyntheticSetting[T any](t *testing.T, name string, otherwise T, parse func(string) (T, error)) T {
	t.Helper()
	raw := os.Getenv(name)
	if raw == "" {
		return otherwise
	}
	value, err := parse(raw)
	if err != nil {
		t.Fatalf("read %s=%q: %v", name, raw, err)
	}
	return value
}

// asOfSyntheticCuts is what the test times each query at, in this order: the present when present
// is set, each cut of fixed, and the corpus's newest event when newest is set.
type asOfSyntheticCuts struct {
	present, newest bool
	fixed           []asof.Cut
}

// asOfSyntheticEveryCut is what the test times each query at when asOfSyntheticCutEnv is unset:
// the present, the plan's two cuts (asOfCostCuts) and the corpus's newest event.
func asOfSyntheticEveryCut(t *testing.T) asOfSyntheticCuts {
	t.Helper()
	return asOfSyntheticCuts{present: true, newest: true, fixed: asOfCostFixedCuts(t)}
}

// asOfSyntheticOneCut reads a value of asOfSyntheticCutEnv, the one cut the test times: present,
// the present search alone; newest, the search at the corpus's newest event alone; an RFC 3339
// time (asof.ParseCut), the search at that cut alone. Any other value is an error that says so.
func asOfSyntheticOneCut(value string) (asOfSyntheticCuts, error) {
	switch value {
	case "present":
		return asOfSyntheticCuts{present: true}, nil
	case "newest":
		return asOfSyntheticCuts{newest: true}, nil
	}
	cut, err := asof.ParseCut(value)
	if err != nil {
		return asOfSyntheticCuts{}, fmt.Errorf("it is not present, newest or an RFC 3339 time: %w", err)
	}
	return asOfSyntheticCuts{fixed: []asof.Cut{cut}}, nil
}

// asOfSyntheticCheckQueries fails the test when one of queries shares a lexeme with a text of the
// corpus, as a keyword leg could then match it and the time would not be the meaning arms' alone.
// One statement, which reads no table, asks PostgreSQL for the lexemes of each query's
// to_tsvector('english', ...) that to_tsvector('english', ...) of the corpus's words holds: each
// word of the vocabulary (asOfSyntheticItems, the words the corpus is drawn with) and the key of
// every project a build at any scale can make (asOfSyntheticProjectKeys over the whole vocabulary,
// whose first keys are a build's).
//
// What the keyword legs read of the corpus is an issue's key, its title and its spec, a comment's
// or a message's body, and an ask's question, its options and its answer, in the present tables
// and in search_text_versions alike. Every title, body, question, option and answer is words of
// the vocabulary joined by spaces, a question ending in a question mark, and every spec is empty,
// as no event holds a document's text. An issue's key is its project's key, a hyphen and its
// number. A project's key is the first six letters of a word of the vocabulary upper-cased, the
// whole word for a word of five letters: made of the vocabulary's letters, as token of the plan's
// snapshot token is, so a plan query could share its lexeme, and the check covers the keys.
// It does not cover an issue's number, nor its key and number together, which only a query that
// holds a digit can share. The rest of what the corpus writes, the names of its projects and
// documents, its people's ids, its uuids and hashes, and the text of its windows, no keyword leg
// reads.
func asOfSyntheticCheckQueries(t *testing.T, database *store.Store, queries []string) {
	t.Helper()
	_, words := asOfSyntheticItems()
	text := strings.Join(slices.Concat(words, asOfSyntheticProjectKeys(words, len(words))), " ")
	rows, err := database.Pool.Query(t.Context(), `
		with corpus as (select array(select l.lexeme from unnest(to_tsvector('english', $2::text)) l) as lexemes)
		select q.query, shared.lexemes
		  from unnest($1::text[]) with ordinality as q (query, n)
		 cross join corpus
		 cross join lateral (select array(select l.lexeme from unnest(to_tsvector('english', q.query)) l
		                                   where l.lexeme = any(corpus.lexemes) order by l.lexeme) as lexemes) shared
		 where cardinality(shared.lexemes) > 0
		 order by q.n`, queries, text)
	if err != nil {
		t.Fatalf("read the lexemes the queries share with the corpus: %v", err)
	}
	defer rows.Close()
	var shared []string
	for rows.Next() {
		var query string
		var lexemes []string
		if err := rows.Scan(&query, &lexemes); err != nil {
			t.Fatalf("scan the lexemes a query shares with the corpus: %v", err)
		}
		shared = append(shared, fmt.Sprintf("the query %q shares %s", query, strings.Join(lexemes, ", ")))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the lexemes the queries share with the corpus: %v", err)
	}
	if len(shared) > 0 {
		t.Fatalf("a query shares a lexeme with a text of the corpus, so a keyword leg could match it: %s", strings.Join(shared, "; "))
	}
}

// buildAsOfSyntheticCorpus builds the corpus of counts in an empty, migrated database: it writes
// the event log into corpus.events, derives the present tables from it, fills the keyword table to
// its newest event, loads the embeddings and builds each index of asOfSyntheticVectorIndexes. It
// answers the time of each step.
func buildAsOfSyntheticCorpus(t *testing.T, database *store.Store, counts asOfSyntheticCounts, memory string, workers int) []string {
	t.Helper()
	ctx := t.Context()
	started := time.Now()
	corpus := newAsOfSyntheticCorpus(t, counts)
	corpus.copyEvents(t, database)
	steps := []string{fmt.Sprintf("generation %v (%d events into corpus.events)", time.Since(started).Round(time.Millisecond), len(corpus.events))}

	started = time.Now()
	if derived, _ := deriveAsOfCorpus(t, database); !derived {
		t.Fatalf("derived no present table from corpus.events")
	}
	// A session's answers are the ask.answered events whose published_destinations hold its
	// topic, which the outbox records as it publishes each event to the ask's followers, of whom
	// the session that opened the ask is one. No event of the log holds them, and the derivation
	// writes none.
	tag, err := database.Pool.Exec(ctx, `
		update public.events e
		   set published_destinations = array[$1 || (a.author->>'id')]
		  from public.asks a
		 where e.type = 'ask.answered' and e.payload->>'id' = a.id::text and a.author->>'kind' = 'session'`,
		contracts.LegacyAgentSubject(""))
	if err != nil {
		t.Fatalf("record the destinations of the answers: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `vacuum analyze public.events`); err != nil {
		t.Fatalf("vacuum the events: %v", err)
	}
	t.Logf("recorded the topic of the session that opened each ask as the published destination of its answer (%d events)",
		tag.RowsAffected())
	steps = append(steps, fmt.Sprintf("derivation %v", time.Since(started).Round(time.Millisecond)))

	started = time.Now()
	fillTextVersionsPast(t, database, asof.CutAt(time.UnixMicro(corpus.newest)))
	if _, err := database.Pool.Exec(ctx, `vacuum analyze public.search_text_versions`); err != nil {
		t.Fatalf("vacuum the keyword table: %v", err)
	}
	steps = append(steps, fmt.Sprintf("fill %v", time.Since(started).Round(time.Millisecond)))

	started = time.Now()
	dropAsOfSyntheticVectorIndexes(t, database)
	windows := corpus.loadEmbeddings(t, database)
	steps = append(steps, fmt.Sprintf("load %v (%d windows)", time.Since(started).Round(time.Millisecond), windows))
	return append(steps, asOfSyntheticFinish(t, database, memory, workers)...)
}
