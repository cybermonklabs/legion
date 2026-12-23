// as_of_meaning_cost_test.go holds the record of what the meaning arms of a search at a past time
// cost at production's counts, on a corpus the test makes up from end to end. The searches are
// sent through the server, as TestAsOfCostOnACorpusCopy sends its reads (as_of_cost_test.go),
// whose helpers this test shares.
package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	asOfSyntheticURLEnv     = "DISPATCH_ASOF_SYNTHETIC_URL"
	asOfSyntheticScaleEnv   = "DISPATCH_ASOF_SYNTHETIC_SCALE"
	asOfSyntheticMemoryEnv  = "DISPATCH_ASOF_SYNTHETIC_MAINTENANCE_WORK_MEM"
	asOfSyntheticWorkersEnv = "DISPATCH_ASOF_SYNTHETIC_WORKERS"
	asOfSyntheticQueryEnv   = "DISPATCH_ASOF_SYNTHETIC_QUERY"
	asOfSyntheticCutEnv     = "DISPATCH_ASOF_SYNTHETIC_CUT"
)

type asOfSyntheticCounts struct {
	projects, issues                                      int
	documents, files, images                              int
	versions, versionedDocuments                          int
	issueComments, documentComments                       int
	messages, messageAnswers                              int
	asks, askAnswers, askEdits, askResolutions            int
	issueUpdates, issueCloses, issueClaims, issueReleases int
	results, childStatuses, handoffs                      int
	issueWindows, documentWindows, commentWindows         int
	messageWindows, askWindows                            int
}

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

func (c *asOfSyntheticCounts) all() []*int {
	return []*int{
		&c.projects, &c.issues, &c.documents, &c.files, &c.images, &c.versions, &c.versionedDocuments,
		&c.issueComments, &c.documentComments, &c.messages, &c.messageAnswers,
		&c.asks, &c.askAnswers, &c.askEdits, &c.askResolutions,
		&c.issueUpdates, &c.issueCloses, &c.issueClaims, &c.issueReleases, &c.results, &c.childStatuses, &c.handoffs,
		&c.issueWindows, &c.documentWindows, &c.commentWindows, &c.messageWindows, &c.askWindows,
	}
}

func (c asOfSyntheticCounts) events() int {
	return c.projects + c.issues + c.documents + c.files + c.images + c.versions + c.issueComments + c.documentComments +
		c.messages + c.messageAnswers + c.asks + c.askAnswers + c.askEdits + c.askResolutions + c.issueUpdates +
		c.issueCloses + c.issueClaims + c.issueReleases + c.results + c.childStatuses + c.handoffs
}

func (c asOfSyntheticCounts) scaled(scale float64) asOfSyntheticCounts {
	for _, count := range c.all() {
		*count = max(1, int(math.Round(float64(*count)*scale)))
	}
	c.versionedDocuments = min(c.versionedDocuments, c.documents+c.issues, c.versions)
	c.issueWindows = min(c.issueWindows, c.issues)
	c.issueCloses = min(c.issueCloses, c.issues)
	c.askAnswers = min(c.askAnswers, c.asks)
	c.askResolutions = min(c.askResolutions, c.asks-c.askAnswers)
	return c
}

var asOfProductionLog = []struct {
	at     string
	events int
}{
	{"2026-10-16T05:50:24.691734Z", 0},
	{"2026-10-17T07:00:52Z", 1_492},
	{"2026-10-18T06:26:29Z", 3_478},
	{"2026-10-19T00:54:05Z", 4_255},
	{"2026-10-20T16:42:00Z", 7_046},
	{"2026-10-22T01:14:26Z", 10_319},
	{"2026-10-23T22:13:51Z", 14_321},
	{"2026-10-24T01:38:21Z", 14_692},
	{"2026-10-25T18:03:46Z", 29_656},
	{"2026-10-26T15:49:41Z", 43_023},
	{"2026-10-27T01:16:35Z", 79_494},
	{"2026-10-28T08:36:44Z", 91_837},
	{"2026-10-29T08:25:20Z", 106_691},
	{"2026-10-30T00:32:25Z", 119_541},
	{"2026-10-31T03:47:16Z", 128_998},
	{"2026-11-01T16:59:30Z", 146_360},
	{"2026-11-02T03:11:09Z", 151_844},
	{"2026-11-03T16:49:05Z", 172_172},
	{"2026-11-04T06:48:26Z", 181_840},
	{"2026-11-05T00:47:16Z", 192_640},
	{"2026-11-06T00:19:45Z", 219_311},
	{"2026-11-09T22:28:53Z", 317_131},
	{"2026-11-10T00:07:27Z", 320_915},
	{"2026-11-11T10:13:52Z", 370_484},
	{"2026-11-12T01:04:08Z", 406_403},
	{"2026-11-13T04:51:13Z", 467_651},
	{"2026-11-14T00:56:37Z", 508_964},
	{"2026-11-15T00:39:12Z", 551_145},
	{"2026-11-16T04:22:49Z", 597_888},
	{"2026-11-17T00:32:59Z", 642_490},
	{"2026-11-18T16:44:09Z", 739_253},
	{"2026-11-19T00:18:30Z", 758_225},
	{"2026-11-24T13:41:25.812227Z", 1_116_567},
}

const (
	asOfSyntheticSeed          = 4620
	asOfSyntheticWords         = 2_000
	asOfSyntheticPeople        = 8
	asOfSyntheticSessions      = 64
	asOfSyntheticProjectShare  = 10
	asOfSyntheticRetitleShare  = 10
	asOfSyntheticPersonShare   = 4
	asOfSyntheticAskReplyShare = 10
	asOfSyntheticWindowStream  = 1 << 32
	asOfSyntheticLoaders       = 4
)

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
// of events, the keyword table, embeddings and each of its HNSW indexes, and the time of each build step.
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
// TestAsOfCostOnACorpusCopy derives and fills its copy (deriveAsOfCorpus, fillTextVersionsPast),
// and so is search_items, which a search of the present reads (fillAsOfSearchItems).
// Each window of embeddings is one row, embedded after its item last changed, with every HNSW
// index of embeddings (asOfSyntheticVectorIndexes) dropped while the rows load and built again
// after.
//
// To run it: make an empty database on a server with pgvector (createdb, or create database
// through psql) and name it in DISPATCH_ASOF_SYNTHETIC_URL. DISPATCH_ASOF_SYNTHETIC_SCALE (a
// factor, default 1) multiplies every count: 0.01 proves the test end to end in minutes, where 1
// writes 1.65 million vectors of 6 KB each, which needs a machine with room for them and their
// index. DISPATCH_ASOF_SYNTHETIC_MAINTENANCE_WORK_MEM (default 1GB) and
// DISPATCH_ASOF_SYNTHETIC_WORKERS (default 2) are the maintenance_work_mem and the
// max_parallel_maintenance_workers of the indexes' builds. DISPATCH_ASOF_SYNTHETIC_QUERY, when set,
// is the one query the test times in place of asOfSyntheticQueries, embedded and checked as they
// are. DISPATCH_ASOF_SYNTHETIC_CUT, when set, is the one cut the test times: present times the
// present search alone, newest the search at the corpus's newest event alone, and an RFC 3339 time
// (asof.ParseCut) the search at that cut alone; any other value fails the test before the build.
// With the two, a job that restarts PostgreSQL between runs times one query at one cut in each
// process, its first run on cold shared buffers; the corpus's newest event is read only when it is
// timed. The test migrates the database. A database that holds the corpus already (its
// embeddings) is timed with no build of the corpus, so a second run after a restart of Postgres
// reads cold shared buffers; only fillAsOfSearchItems runs first, which fills and indexes
// search_items where an earlier run left it empty and otherwise leaves it as it stands. A database
// that holds an event log and no embedding is a build that
// stopped, which the test refuses: make a new one. It is gated on DISPATCH_ASOF_SYNTHETIC_URL, so
// CI never runs it, and it fails no bound.
//
// It is an opt-in measurement, outside INFRA-3149's R1 as internal/dispatch/benchtime's
// DISPATCH_BENCH_DATABASE_URL is (dispatch://INFRA-3149/comment/a7fdd745-bc3e-4680-aedb-0379debe979d):
// DISPATCH_ASOF_SYNTHETIC_URL names a database the operator makes for it, this test alone reads
// the variable, no workflow or test command of the repository sets it, and a read stopped at
// asOfCostCap is a row of the record, never a failure.
//
//nolint:paralleltest // it times reads with a wall clock, and the clock, the cores and Postgres's shared buffers are the whole process's and server's, which the package's parallel tests use at the same time. It runs only where DISPATCH_ASOF_SYNTHETIC_URL is set, which CI never sets, and the marker holds all the same.
func TestAsOfMeaningCostOnASyntheticCorpus(t *testing.T) {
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
	if query := strings.TrimSpace(os.Getenv(asOfSyntheticQueryEnv)); query != "" {
		queries = []string{query}
	}
	timed := asOfSyntheticSetting(t, asOfSyntheticCutEnv, asOfSyntheticEveryCut(t), asOfSyntheticOneCut)
	ctx := t.Context()
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open the synthetic corpus's database: %v", err)
	}
	testcleanup.Add(t, database.Pool.Close)
	database = storetest.Reopened(t, database, asOfJITOff)
	if err := asOfSyntheticCheckQueries(t.Context(), database, queries); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate the synthetic corpus's database: %v", err)
	}
	if _, err := database.RetireIndexes(ctx); err != nil {
		t.Fatalf("retire the retired indexes of the synthetic corpus's database: %v", err)
	}
	steps := []string{fmt.Sprintf("migration and retirement %v", time.Since(started).Round(time.Millisecond))}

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
			"and the reads are timed on it once fillAsOfSearchItems has checked its search_items", windows)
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
	steps = append(steps, fillAsOfSearchItems(t, database).steps...)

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

type asOfSyntheticCuts struct {
	present, newest bool
	fixed           []asof.Cut
}

func asOfSyntheticEveryCut(t *testing.T) asOfSyntheticCuts {
	t.Helper()
	return asOfSyntheticCuts{present: true, newest: true, fixed: asOfCostFixedCuts(t)}
}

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

func asOfSyntheticCheckQueries(ctx context.Context, database *store.Store, queries []string) error {
	_, words := asOfSyntheticItems()
	documents := []string{asOfSyntheticSpecName, asOfSyntheticSpecSlug, store.SearchNameOfDocument(asOfSyntheticSpecName, asOfSyntheticSpecSlug)}
	for _, word := range words {
		documents = append(documents, word+asOfSyntheticDocExtension)
	}
	text := strings.Join(slices.Concat(words, asOfSyntheticProjectKeys(words, len(words)), documents), " ")
	rows, err := database.Pool.Query(ctx, `
		with corpus as (select array(select l.lexeme from unnest(to_tsvector('english', $2::text)) l) as lexemes)
		select q.query, shared.lexemes
		  from unnest($1::text[]) with ordinality as q (query, n)
		 cross join corpus
		 cross join lateral (select array(select l.lexeme from unnest(to_tsvector('english', q.query)) l
		                                   where l.lexeme = any(corpus.lexemes) order by l.lexeme) as lexemes) shared
		 where cardinality(shared.lexemes) > 0
		 order by q.n`, queries, text)
	if err != nil {
		return fmt.Errorf("read the lexemes the queries share with the corpus: %w", err)
	}
	defer rows.Close()
	var shared []string
	for rows.Next() {
		var query string
		var lexemes []string
		if err := rows.Scan(&query, &lexemes); err != nil {
			return fmt.Errorf("scan the lexemes a query shares with the corpus: %w", err)
		}
		shared = append(shared, fmt.Sprintf("the query %q shares %s", query, strings.Join(lexemes, ", ")))
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the lexemes the queries share with the corpus: %w", err)
	}
	if len(shared) > 0 {
		return fmt.Errorf("a query shares a lexeme with a text of the corpus, so a keyword leg could match it: %s", strings.Join(shared, "; "))
	}
	return nil
}

// asOfSyntheticCheckQueries passes the measurement's own queries and refuses a query that shares a
// lexeme only with a document's name or slug, which search_items holds in its text and its name:
// a spec's name and slug, and another document of kind doc's name, a word of the vocabulary with
// asOfSyntheticDocExtension after it, which the parser reads as one lexeme. Each is a query a
// keyword leg of the present would match, so the measurement would not time the meaning arms alone.
func TestAsOfSyntheticCheckRefusesADocumentsNameAndSlug(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if err := asOfSyntheticCheckQueries(t.Context(), database, asOfSyntheticQueries); err != nil {
		t.Fatalf("the measurement's own queries: %v; want them passed", err)
	}
	_, words := asOfSyntheticItems()
	for _, query := range []string{asOfSyntheticSpecSlug, asOfSyntheticSpecName, words[0] + asOfSyntheticDocExtension} {
		err := asOfSyntheticCheckQueries(t.Context(), database, []string{query})
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("the query %q shares ", query)) {
			t.Errorf("q=%q answered %v; want the lexeme it shares with a document's name or slug", query, err)
		}
	}
}

func asOfSyntheticEmbedder(queries []string) *fakeEmbedder {
	vectors := make(map[string][]float32, len(queries))
	for _, query := range queries {
		vectors[query] = asOfSyntheticQueryVector(query)
	}
	return &fakeEmbedder{vectors: vectors}
}

func asOfSyntheticQueryVector(query string) []float32 {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(query))
	components := make([]float64, embed.Dimension)
	asOfSyntheticUnit(rand.New(rand.NewPCG(asOfSyntheticSeed, hash.Sum64())), components)
	vector := make([]float32, embed.Dimension)
	for index, component := range components {
		vector[index] = float32(component)
	}
	return vector
}

func asOfSyntheticUnit(random *rand.Rand, components []float64) {
	length := 0.0
	for index := range components {
		component := random.NormFloat64()
		components[index] = component
		length += component * component
	}
	length = math.Sqrt(length)
	for index := range components {
		components[index] /= length
	}
}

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
	var windows int
	withMeaningVectorsFilledAfter(t, ctx, database, func() { windows = corpus.loadEmbeddings(t, database) })
	steps = append(steps, fmt.Sprintf("load %v (%d windows)", time.Since(started).Round(time.Millisecond), windows))
	return append(steps, asOfSyntheticFinish(t, database, memory, workers)...)
}

var asOfSyntheticVectorIndexes = []string{
	"embeddings_cosine_issue", "embeddings_cosine_ask_part", "embeddings_cosine_message_block",
}

func dropAsOfSyntheticVectorIndexes(t *testing.T, database *store.Store) {
	t.Helper()
	for _, index := range asOfSyntheticVectorIndexes {
		if _, err := database.Pool.Exec(t.Context(), `drop index if exists public.`+index); err != nil {
			t.Fatalf("drop %s before the load: %v", index, err)
		}
	}
}

func asOfSyntheticFinish(t *testing.T, database *store.Store, memory string, workers int) []string {
	t.Helper()
	ctx := t.Context()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take a connection for the builds of the vector indexes: %v", err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `select set_config('maintenance_work_mem', $1, false), set_config('max_parallel_maintenance_workers', $2, false)`,
		memory, strconv.Itoa(workers)); err != nil {
		t.Fatalf("set the memory and the workers of the builds of the vector indexes: %v", err)
	}
	var steps []string
	for _, index := range asOfSyntheticVectorIndexes {
		var present bool
		if err := conn.QueryRow(ctx, `select to_regclass('public.' || $1) is not null`, index).Scan(&present); err != nil {
			t.Fatalf("read whether %s exists: %v", index, err)
		}
		if present {
			continue
		}
		statement := asOfMigrationIndex(t, index)
		started := time.Now()
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("build %s: %v", index, err)
		}
		steps = append(steps, fmt.Sprintf("%s build %v (maintenance_work_mem %s, %d parallel maintenance workers)",
			index, time.Since(started).Round(time.Millisecond), memory, workers))
	}
	if _, err := conn.Exec(ctx, `reset maintenance_work_mem; reset max_parallel_maintenance_workers`); err != nil {
		t.Fatalf("reset the settings of the builds of the vector indexes: %v", err)
	}
	started := time.Now()
	if _, err := database.Pool.Exec(ctx, `vacuum analyze public.embeddings`); err != nil {
		t.Fatalf("vacuum embeddings: %v", err)
	}
	return append(steps, fmt.Sprintf("vacuum of embeddings %v", time.Since(started).Round(time.Millisecond)))
}

func asOfMigrationIndex(t *testing.T, name string) string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "store", "migrations", "*.up.sql"))
	if err != nil {
		t.Fatalf("list the migrations: %v", err)
	}
	slices.Sort(files)
	comment := regexp.MustCompile(`--[^\n]*`)
	creates := regexp.MustCompile(`(?is)create index (?:concurrently )?(?:if not exists )?` + regexp.QuoteMeta(name) + `\s.*?;`)
	statement := ""
	for _, file := range files {
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		if pgmigrate.IsBaselineText(string(body)) {
			continue
		}
		if found := creates.Find(comment.ReplaceAll(body, nil)); found != nil {
			statement = string(found)
		}
	}
	if statement == "" {
		t.Fatalf("no migration under ../store/migrations creates the index %s", name)
	}
	return statement
}

type asOfSyntheticClock struct {
	at    []int64
	share []float64
}

func newAsOfSyntheticClock(t *testing.T) asOfSyntheticClock {
	t.Helper()
	total := float64(asOfProductionLog[len(asOfProductionLog)-1].events)
	clock := asOfSyntheticClock{}
	for _, point := range asOfProductionLog {
		at, err := time.Parse(time.RFC3339Nano, point.at)
		if err != nil {
			t.Fatalf("parse %s: %v", point.at, err)
		}
		clock.at = append(clock.at, at.UnixMicro())
		clock.share = append(clock.share, float64(point.events)/total)
	}
	return clock
}

func (c asOfSyntheticClock) start() int64 { return c.at[0] }
func (c asOfSyntheticClock) end() int64   { return c.at[len(c.at)-1] }

func (c asOfSyntheticClock) shareAt(at int64) float64 {
	next := sort.Search(len(c.at), func(index int) bool { return c.at[index] > at })
	switch next {
	case 0:
		return 0
	case len(c.at):
		return 1
	}
	before := next - 1
	return c.share[before] + (c.share[next]-c.share[before])*float64(at-c.at[before])/float64(c.at[next]-c.at[before])
}

func (c asOfSyntheticClock) timeAt(share float64) int64 {
	next := sort.Search(len(c.share), func(index int) bool { return c.share[index] > share })
	switch next {
	case 0:
		return c.start()
	case len(c.share):
		return c.end()
	}
	before := next - 1
	return c.at[before] + int64(float64(c.at[next]-c.at[before])*(share-c.share[before])/(c.share[next]-c.share[before]))
}

type asOfSyntheticKind uint8

const (
	asOfProjectCreated asOfSyntheticKind = iota
	asOfIssueCreated
	asOfArtifactCreated
	asOfAskOpened
	asOfCommentCreated
	asOfMessageCreated
	asOfMessageAnswered
	asOfIssueUpdated
	asOfIssueRetitled
	asOfIssueClosed
	asOfIssueClaimed
	asOfIssueReleased
	asOfResultRecorded
	asOfChildStatus
	asOfHandoffRecorded
	asOfArtifactVersion
	asOfAskEdited
	asOfAskAnswered
	asOfAskResolved
)

var asOfSyntheticTypes = [...]string{
	asOfProjectCreated:  "project.created",
	asOfIssueCreated:    "issue.created",
	asOfArtifactCreated: "artifact.created",
	asOfAskOpened:       "ask.opened",
	asOfCommentCreated:  "comment.created",
	asOfMessageCreated:  "message.created",
	asOfMessageAnswered: "message.answered",
	asOfIssueUpdated:    "issue.updated",
	asOfIssueRetitled:   "issue.updated",
	asOfIssueClosed:     "issue.closed",
	asOfIssueClaimed:    "issue.claimed",
	asOfIssueReleased:   "issue.released",
	asOfResultRecorded:  "result.recorded",
	asOfChildStatus:     "child.status",
	asOfHandoffRecorded: "handoff.recorded",
	asOfArtifactVersion: "artifact.version",
	asOfAskEdited:       "ask.edited",
	asOfAskAnswered:     "ask.answered",
	asOfAskResolved:     "ask.resolved",
}

type asOfSyntheticEvent struct {
	at   int64
	kind asOfSyntheticKind
	item int32
}

type asOfSyntheticActor struct {
	person bool
	index  int
}

type asOfSyntheticProject struct{ key, name string }

type asOfSyntheticIssue struct {
	key, spec        string
	project, number  int
	author, assignee int
	created, text    int64
	title, status    string
	closedAt, claim  any
}

type asOfSyntheticDocument struct {
	id, kind, name, slug string
	issue, project       int
	created, text        int64
	primary              bool
	version              int
}

type asOfSyntheticPost struct {
	id                            string
	issue, document, ask, replyTo int
	author                        asOfSyntheticActor
	created                       int64
}

type asOfSyntheticAsk struct {
	id                    string
	issue, author         int
	created, closed, text int64
	question, state       string
	options               []map[string]any
	answer, resolution    any
	editedAt              any
}

type asOfSyntheticCorpus struct {
	counts                asOfSyntheticCounts
	clock                 asOfSyntheticClock
	random                *rand.Rand
	words                 []string
	people, sessions      []json.RawMessage
	personIDs, sessionIDs []string
	projects              []asOfSyntheticProject
	issues                []asOfSyntheticIssue
	documents             []asOfSyntheticDocument
	comments, messages    []asOfSyntheticPost
	asks                  []asOfSyntheticAsk
	events                []asOfSyntheticEvent
	projectOrder          []int
	issueOrder            []int
	newest                int64
}

func newAsOfSyntheticCorpus(t *testing.T, counts asOfSyntheticCounts) *asOfSyntheticCorpus {
	t.Helper()
	c := &asOfSyntheticCorpus{counts: counts, clock: newAsOfSyntheticClock(t)}
	c.random, c.words = asOfSyntheticItems()
	for index := range asOfSyntheticPeople {
		c.personIDs = append(c.personIDs, c.words[index]+"@example.invalid")
		c.people = append(c.people, asOfSyntheticActorJSON(t, "user", c.personIDs[index]))
	}
	for range asOfSyntheticSessions {
		c.sessionIDs = append(c.sessionIDs, asOfSyntheticUUID(c.random))
		c.sessions = append(c.sessions, asOfSyntheticActorJSON(t, "session", c.sessionIDs[len(c.sessionIDs)-1]))
	}
	c.events = make([]asOfSyntheticEvent, 0, counts.events())
	c.makeProjects()
	c.makeIssues()
	c.makeDocuments()
	c.makeAsks()
	c.makePosts()
	c.makeIssueEvents()
	slices.SortFunc(c.events, func(a, b asOfSyntheticEvent) int {
		return cmp.Or(cmp.Compare(a.at, b.at), cmp.Compare(a.kind, b.kind), cmp.Compare(a.item, b.item))
	})
	c.newest = c.events[len(c.events)-1].at
	return c
}

func asOfSyntheticItems() (*rand.Rand, []string) {
	random := rand.New(rand.NewPCG(asOfSyntheticSeed, 1))
	return random, asOfSyntheticVocabulary(random)
}

func asOfSyntheticVocabulary(random *rand.Rand) []string {
	const consonants, vowels = "bdfgklmnprstvz", "aeiou"
	seen := make(map[string]bool, asOfSyntheticWords)
	words := make([]string, 0, asOfSyntheticWords)
	for len(words) < asOfSyntheticWords {
		word := make([]byte, 0, 9)
		for range 2 + random.IntN(3) {
			word = append(word, consonants[random.IntN(len(consonants))], vowels[random.IntN(len(vowels))])
		}
		word = append(word, consonants[random.IntN(len(consonants))])
		if !seen[string(word)] {
			seen[string(word)] = true
			words = append(words, string(word))
		}
	}
	return words
}

func asOfSyntheticPhrase(random *rand.Rand, words []string, least, most int) string {
	var phrase strings.Builder
	for index := range least + random.IntN(most-least+1) {
		if index > 0 {
			phrase.WriteByte(' ')
		}
		phrase.WriteString(words[random.IntN(len(words))])
	}
	return phrase.String()
}

func asOfSyntheticUUID(random *rand.Rand) string {
	var id uuid.UUID
	binary.BigEndian.PutUint64(id[:8], random.Uint64())
	binary.BigEndian.PutUint64(id[8:], random.Uint64())
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	return id.String()
}

func asOfSyntheticActorJSON(t *testing.T, kind, id string) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(map[string]string{"kind": kind, "id": id})
	if err != nil {
		t.Fatalf("encode the actor %s %s: %v", kind, id, err)
	}
	return encoded
}

func (c *asOfSyntheticCorpus) between(from, to int64) int64 {
	low, high := c.clock.shareAt(from), c.clock.shareAt(to)
	return min(max(c.clock.timeAt(low+c.random.Float64()*(high-low)), from+1), max(to, from+1))
}

func (c *asOfSyntheticCorpus) after(from int64) int64 { return c.between(from, c.clock.end()) }

func (c *asOfSyntheticCorpus) skewed(n int) int {
	u := c.random.Float64()
	return int(float64(n) * u * u)
}

func (c *asOfSyntheticCorpus) busyIssue() int { return c.issueOrder[c.skewed(len(c.issueOrder))] }

func (c *asOfSyntheticCorpus) busyProject() int { return c.projectOrder[c.skewed(len(c.projectOrder))] }

func (c *asOfSyntheticCorpus) add(at int64, kind asOfSyntheticKind, item int) {
	c.events = append(c.events, asOfSyntheticEvent{at: at, kind: kind, item: int32(item)})
}

func (c *asOfSyntheticCorpus) postAuthor() asOfSyntheticActor {
	if c.random.IntN(asOfSyntheticPersonShare) == 0 {
		return asOfSyntheticActor{person: true, index: c.random.IntN(len(c.people))}
	}
	return asOfSyntheticActor{index: c.random.IntN(len(c.sessions))}
}

func (c *asOfSyntheticCorpus) makeProjects() {
	for index, key := range asOfSyntheticProjectKeys(c.words, c.counts.projects) {
		c.add(c.clock.start()+int64(index), asOfProjectCreated, index)
		c.projects = append(c.projects, asOfSyntheticProject{key: key, name: asOfSyntheticPhrase(c.random, c.words, 2, 4)})
	}
	c.projectOrder = c.random.Perm(len(c.projects))
}

func asOfSyntheticProjectKeys(words []string, projects int) []string {
	seen := map[string]bool{}
	keys := make([]string, 0, projects)
	for _, word := range words {
		if len(keys) == projects {
			break
		}
		key := strings.ToUpper(word[:min(len(word), 6)])
		if seen[key] {
			continue
		}
		seen[key] = true
		keys = append(keys, key)
	}
	return keys
}

func (c *asOfSyntheticCorpus) projectsMade() int64 { return c.clock.start() + int64(len(c.projects)) }

func (c *asOfSyntheticCorpus) makeIssues() {
	for range c.counts.issues {
		c.issues = append(c.issues, asOfSyntheticIssue{
			project: c.busyProject(), created: c.after(c.projectsMade()), spec: asOfSyntheticUUID(c.random),
			author: c.random.IntN(len(c.sessions)), assignee: c.random.IntN(len(c.people)),
		})
	}
	slices.SortStableFunc(c.issues, func(a, b asOfSyntheticIssue) int { return cmp.Compare(a.created, b.created) })
	numbers := make([]int, len(c.projects))
	for index := range c.issues {
		issue := &c.issues[index]
		numbers[issue.project]++
		issue.number = numbers[issue.project]
		issue.key = c.projects[issue.project].key + "-" + strconv.Itoa(issue.number)
		issue.text = issue.created
		c.add(issue.created, asOfIssueCreated, index)
	}
	c.issueOrder = c.random.Perm(len(c.issues))
}

const (
	asOfSyntheticSpecName     = "spec.md"
	asOfSyntheticSpecSlug     = "spec"
	asOfSyntheticDocExtension = ".md"
)

func (c *asOfSyntheticCorpus) makeDocuments() {
	for index, issue := range c.issues {
		c.documents = append(c.documents, asOfSyntheticDocument{
			id: issue.spec, kind: "doc", name: asOfSyntheticSpecName, slug: asOfSyntheticSpecSlug, issue: index, project: issue.project,
			created: issue.created, text: issue.created, primary: true, version: 1,
		})
	}
	for _, made := range []struct {
		kind, extension string
		count           int
	}{{"doc", asOfSyntheticDocExtension, c.counts.documents}, {"file", ".pdf", c.counts.files}, {"image", ".png", c.counts.images}} {
		for number := range made.count {
			base := asOfSyntheticPhrase(c.random, c.words, 1, 3)
			document := asOfSyntheticDocument{
				id: asOfSyntheticUUID(c.random), kind: made.kind, name: base + made.extension,
				slug: strings.ReplaceAll(base, " ", "-"), issue: -1, version: 1,
			}
			if number%asOfSyntheticProjectShare == 0 {
				document.project, document.created = c.busyProject(), c.after(c.projectsMade())
			} else {
				document.issue = c.busyIssue()
				document.project, document.created = c.issues[document.issue].project, c.after(c.issues[document.issue].created)
			}
			document.text = document.created
			c.add(document.created, asOfArtifactCreated, len(c.documents))
			c.documents = append(c.documents, document)
		}
	}
	versioned := c.documentsOfKindDoc()
	c.random.Shuffle(len(versioned), func(i, j int) { versioned[i], versioned[j] = versioned[j], versioned[i] })
	versioned = versioned[:c.counts.versionedDocuments]
	for number := range c.counts.versions {
		index := versioned[c.skewed(len(versioned))]
		if number < len(versioned) {
			index = versioned[number]
		}
		document := &c.documents[index]
		at := c.after(document.created)
		document.text = max(document.text, at)
		if document.primary {
			c.issues[document.issue].text = max(c.issues[document.issue].text, at)
		}
		c.add(at, asOfArtifactVersion, index)
	}
}

func (c *asOfSyntheticCorpus) documentsOfKindDoc() []int {
	var documents []int
	for index, document := range c.documents {
		if document.kind == "doc" {
			documents = append(documents, index)
		}
	}
	return documents
}

func (c *asOfSyntheticCorpus) makeAsks() {
	for range c.counts.asks {
		issue := c.busyIssue()
		created := c.after(c.issues[issue].created)
		c.add(created, asOfAskOpened, len(c.asks))
		c.asks = append(c.asks, asOfSyntheticAsk{
			id: asOfSyntheticUUID(c.random), issue: issue, author: c.random.IntN(len(c.sessions)),
			created: created, closed: c.clock.end(), text: created,
		})
	}
	order := c.random.Perm(len(c.asks))
	for number, index := range order[:c.counts.askAnswers+c.counts.askResolutions] {
		ask := &c.asks[index]
		ask.closed = c.after(ask.created)
		if number < c.counts.askAnswers {
			ask.text = ask.closed
			c.add(ask.closed, asOfAskAnswered, index)
		} else {
			c.add(ask.closed, asOfAskResolved, index)
		}
	}
	for range c.counts.askEdits {
		index := c.random.IntN(len(c.asks))
		ask := &c.asks[index]
		at := c.between(ask.created, ask.closed)
		ask.text = max(ask.text, at)
		c.add(at, asOfAskEdited, index)
	}
}

func (c *asOfSyntheticCorpus) makePosts() {
	for number := range c.counts.issueComments {
		post := asOfSyntheticPost{id: asOfSyntheticUUID(c.random), document: -1, ask: -1, replyTo: -1, author: c.postAuthor()}
		if len(c.asks) > 0 && number%asOfSyntheticAskReplyShare == 0 {
			post.ask = c.random.IntN(len(c.asks))
			post.issue, post.created = c.asks[post.ask].issue, c.after(c.asks[post.ask].created)
		} else {
			post.issue = c.busyIssue()
			post.created = c.after(c.issues[post.issue].created)
		}
		c.add(post.created, asOfCommentCreated, len(c.comments))
		c.comments = append(c.comments, post)
	}
	var projectDocuments []int
	for _, index := range c.documentsOfKindDoc() {
		if c.documents[index].issue < 0 {
			projectDocuments = append(projectDocuments, index)
		}
	}
	for range c.counts.documentComments {
		document := projectDocuments[c.random.IntN(len(projectDocuments))]
		created := c.after(c.documents[document].created)
		c.add(created, asOfCommentCreated, len(c.comments))
		c.comments = append(c.comments, asOfSyntheticPost{
			id: asOfSyntheticUUID(c.random), issue: -1, document: document, ask: -1, replyTo: -1, author: c.postAuthor(), created: created,
		})
	}
	for range c.counts.messages {
		issue := c.busyIssue()
		created := c.after(c.issues[issue].created)
		c.add(created, asOfMessageCreated, len(c.messages))
		c.messages = append(c.messages, asOfSyntheticPost{
			id: asOfSyntheticUUID(c.random), issue: issue, document: -1, ask: -1, replyTo: -1, author: c.postAuthor(), created: created,
		})
	}
	firsts := len(c.messages)
	for range c.counts.messageAnswers {
		parent := c.random.IntN(firsts)
		created := c.after(c.messages[parent].created)
		c.add(created, asOfMessageAnswered, len(c.messages))
		c.messages = append(c.messages, asOfSyntheticPost{
			id: asOfSyntheticUUID(c.random), issue: c.messages[parent].issue, document: -1, ask: -1, replyTo: parent,
			author: c.postAuthor(), created: created,
		})
	}
}

func (c *asOfSyntheticCorpus) makeIssueEvents() {
	for range c.counts.issueUpdates {
		index := c.busyIssue()
		at := c.after(c.issues[index].created)
		kind := asOfIssueUpdated
		if c.random.IntN(asOfSyntheticRetitleShare) == 0 {
			kind = asOfIssueRetitled
			c.issues[index].text = max(c.issues[index].text, at)
		}
		c.add(at, kind, index)
	}
	for _, index := range c.random.Perm(len(c.issues))[:c.counts.issueCloses] {
		c.add(c.after(c.issues[index].created), asOfIssueClosed, index)
	}
	for _, others := range []struct {
		kind  asOfSyntheticKind
		count int
	}{
		{asOfIssueClaimed, c.counts.issueClaims}, {asOfIssueReleased, c.counts.issueReleases},
		{asOfResultRecorded, c.counts.results}, {asOfChildStatus, c.counts.childStatuses}, {asOfHandoffRecorded, c.counts.handoffs},
	} {
		for range others.count {
			index := c.busyIssue()
			c.add(c.after(c.issues[index].created), others.kind, index)
		}
	}
}

func (c *asOfSyntheticCorpus) copyEvents(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `
		create schema corpus;
		create table corpus.events (id bigint primary key, issue_key text, artifact_id uuid, project text,
		    seq integer, type text not null, actor jsonb not null, payload jsonb not null, created_at timestamptz not null)`); err != nil {
		t.Fatalf("create corpus.events: %v", err)
	}
	stream := &asOfSyntheticStream{
		c: c, random: rand.New(rand.NewPCG(asOfSyntheticSeed, 2)),
		issueSeq: make([]int32, len(c.issues)), documentSeq: make([]int32, len(c.documents)), projectSeq: make([]int32, len(c.projects)),
	}
	next := 0
	rows := pgx.CopyFromFunc(func() ([]any, error) {
		if next == len(c.events) {
			return nil, nil
		}
		next++
		return stream.row(int64(next), c.events[next-1])
	})
	copied, err := database.Pool.CopyFrom(ctx, pgx.Identifier{"corpus", "events"},
		[]string{"id", "issue_key", "artifact_id", "project", "seq", "type", "actor", "payload", "created_at"}, rows)
	if err != nil {
		t.Fatalf("write corpus.events: %v", err)
	}
	if copied != int64(len(c.events)) {
		t.Fatalf("wrote %d events into corpus.events, want %d", copied, len(c.events))
	}
}

type asOfSyntheticStream struct {
	c                                 *asOfSyntheticCorpus
	random                            *rand.Rand
	issueSeq, documentSeq, projectSeq []int32
}

func (s *asOfSyntheticStream) phrase(least, most int) string {
	return asOfSyntheticPhrase(s.random, s.c.words, least, most)
}

func (s *asOfSyntheticStream) actor(actor asOfSyntheticActor) json.RawMessage {
	if actor.person {
		return s.c.people[actor.index]
	}
	return s.c.sessions[actor.index]
}

func (s *asOfSyntheticStream) session() json.RawMessage {
	return s.c.sessions[s.random.IntN(len(s.c.sessions))]
}

func asOfSyntheticStamp(at int64) string { return time.UnixMicro(at).UTC().Format(time.RFC3339Nano) }

func (s *asOfSyntheticStream) owner(issue, document int) (issueKey, artifactID any, project string, seq int32) {
	if issue >= 0 {
		s.issueSeq[issue]++
		return s.c.issues[issue].key, nil, s.c.projects[s.c.issues[issue].project].key, s.issueSeq[issue]
	}
	s.documentSeq[document]++
	return nil, s.c.documents[document].id, s.c.projects[s.c.documents[document].project].key, s.documentSeq[document]
}

func (s *asOfSyntheticStream) row(id int64, e asOfSyntheticEvent) ([]any, error) {
	c := s.c
	var (
		issueKey, artifactID any
		project              string
		seq                  int32
		actor                json.RawMessage
		payload              any
	)
	item := int(e.item)
	switch e.kind {
	case asOfProjectCreated:
		s.projectSeq[item]++
		project, seq, actor = c.projects[item].key, s.projectSeq[item], c.people[0]
		payload = map[string]any{"key": project, "name": c.projects[item].name, "created_at": asOfSyntheticStamp(e.at), "gated_steps": []string{}}
	case asOfIssueCreated, asOfIssueUpdated, asOfIssueRetitled, asOfIssueClosed:
		issue := &c.issues[item]
		issueKey, artifactID, project, seq = s.owner(item, -1)
		actor = s.session()
		switch e.kind {
		case asOfIssueCreated:
			issue.title, issue.status, actor = s.phrase(4, 9), model.IssueStatusTriage, c.sessions[issue.author]
		case asOfIssueRetitled:
			issue.title = s.phrase(4, 9)
		case asOfIssueClosed:
			issue.status, issue.closedAt = "done", asOfSyntheticStamp(e.at)
		}
		if issue.closedAt == nil && e.kind != asOfIssueCreated {
			issue.status = model.IssueStatuses[1+s.random.IntN(len(model.IssueStatuses)-2)]
		}
		payload = map[string]any{
			"key": issue.key, "number": issue.number, "project": project, "title": issue.title, "status": issue.status,
			"labels": []string{}, "parent": nil, "route": nil, "rank": "", "priority": nil, "repo": nil,
			"assignee": c.personIDs[issue.assignee], "claim": issue.claim, "created_at": asOfSyntheticStamp(issue.created),
			"created_by": c.sessions[issue.author], "updated_at": asOfSyntheticStamp(e.at), "closed_at": issue.closedAt,
			"primary_artifact_id": issue.spec,
		}
	case asOfIssueClaimed, asOfIssueReleased, asOfResultRecorded, asOfChildStatus, asOfHandoffRecorded:
		issueKey, artifactID, project, seq = s.owner(item, -1)
		actor = s.session()
		switch e.kind {
		case asOfIssueClaimed:
			c.issues[item].claim = map[string]any{"at": asOfSyntheticStamp(e.at), "actor": actor}
			payload = map[string]any{"claim": c.issues[item].claim}
		case asOfIssueReleased:
			c.issues[item].claim = nil
			payload = map[string]any{"claim": nil}
		default:
			payload = map[string]any{}
		}
	case asOfArtifactCreated, asOfArtifactVersion:
		document := &c.documents[item]
		issueKey, artifactID, project, seq = s.owner(document.issue, item)
		actor = s.session()
		version := map[string]any{
			"number": document.version, "named": false, "summary": nil, "authors": []json.RawMessage{actor},
			"created_at": asOfSyntheticStamp(e.at), "size": 200 + s.random.IntN(20_000),
		}
		if e.kind == asOfArtifactVersion {
			document.version++
			version["number"] = document.version
			payload = map[string]any{"artifact_id": document.id, "name": document.name, "version": version}
			break
		}
		if document.kind != "doc" {
			sum := sha256.Sum256([]byte(document.id))
			version["mime"], version["sha256"] = "application/pdf", hex.EncodeToString(sum[:])
			if document.kind == "image" {
				version["mime"] = "image/png"
			}
		}
		payload = map[string]any{"artifact": map[string]any{
			"id": document.id, "issue_key": issueKey, "project": project, "session_id": nil, "slug": document.slug,
			"name": document.name, "kind": document.kind, "primary": false, "created_by": actor, "created_at": asOfSyntheticStamp(e.at),
			"versions": []any{version},
		}}
	case asOfCommentCreated:
		post := &c.comments[item]
		issueKey, artifactID, project, seq = s.owner(post.issue, post.document)
		actor = s.actor(post.author)
		var askID, turn any
		if post.ask >= 0 {
			askID, turn = c.asks[post.ask].id, "agent"
			if post.author.person {
				turn = "human"
			}
		}
		payload = map[string]any{
			"id": post.id, "issue_key": issueKey, "artifact_id": artifactID, "author": actor, "body": s.phrase(20, 200),
			"anchor": nil, "reply_to": nil, "ask_id": askID, "turn": turn, "resolved": false, "suggestion": nil,
			"created_at": asOfSyntheticStamp(e.at), "edited_at": nil, "body_truncated": false,
		}
	case asOfMessageCreated, asOfMessageAnswered:
		post := &c.messages[item]
		issueKey, artifactID, project, seq = s.owner(post.issue, -1)
		actor = s.actor(post.author)
		var inReplyTo any
		if post.replyTo >= 0 {
			inReplyTo = c.messages[post.replyTo].id
		}
		payload = map[string]any{
			"id": post.id, "issue_key": issueKey, "author": actor, "body": s.phrase(10, 120), "target": nil,
			"created_at": asOfSyntheticStamp(e.at), "in_reply_to": inReplyTo, "edited_at": nil, "body_truncated": false,
		}
	case asOfAskOpened, asOfAskEdited, asOfAskAnswered, asOfAskResolved:
		payload, actor = s.askEvent(e)
		issueKey, artifactID, project, seq = s.owner(c.asks[item].issue, -1)
	default:
		return nil, fmt.Errorf("event %d is of no kind the corpus writes (%d)", id, e.kind)
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode the payload of event %d: %w", id, err)
	}
	return []any{id, issueKey, artifactID, project, seq, asOfSyntheticTypes[e.kind], []byte(actor), encoded,
		time.UnixMicro(e.at).UTC()}, nil
}

func (s *asOfSyntheticStream) askEvent(e asOfSyntheticEvent) (map[string]any, json.RawMessage) {
	ask := &s.c.asks[e.item]
	actor := s.c.sessions[ask.author]
	var previous map[string]any
	switch e.kind {
	case asOfAskOpened:
		ask.question, ask.state = s.phrase(8, 30)+"?", "open"
		ask.options = s.options()
	case asOfAskEdited:
		previous = map[string]any{"question": ask.question, "options": ask.options, "multiple": false, "urgency": "med"}
		ask.question, ask.options, ask.editedAt = s.phrase(8, 30)+"?", s.options(), asOfSyntheticStamp(e.at)
	case asOfAskAnswered:
		person := s.random.IntN(len(s.c.people))
		actor = s.c.people[person]
		ask.state = "answered"
		ask.answer = map[string]any{
			"id": "b" + strconv.Itoa(len(ask.options)+2), "user": s.c.personIDs[person],
			"selected": []any{ask.options[0]["label"]}, "text": s.phrase(5, 40), "at": asOfSyntheticStamp(e.at),
		}
	case asOfAskResolved:
		ask.state = "resolved"
		ask.resolution = map[string]any{"kind": "resolved", "reason": s.phrase(5, 20), "at": asOfSyntheticStamp(e.at), "actor": actor}
	}
	payload := map[string]any{
		"id": ask.id, "issue_key": s.c.issues[ask.issue].key, "artifact_id": nil, "author": s.c.sessions[ask.author],
		"question": ask.question, "options": ask.options, "multiple": false, "urgency": "med", "anchor": nil,
		"state": ask.state, "answer": ask.answer, "resolution": ask.resolution, "created_at": asOfSyntheticStamp(ask.created),
		"edited_at": ask.editedAt, "kind": "question", "block_id": nil, "asked_of": nil, "asked_of_by": nil, "asked_of_at": nil,
	}
	if previous != nil {
		payload["previous"], payload["edited_by"] = previous, actor
	}
	return payload, actor
}

func (s *asOfSyntheticStream) options() []map[string]any {
	options := make([]map[string]any, 2+s.random.IntN(2))
	for index := range options {
		options[index] = map[string]any{"id": "b" + strconv.Itoa(index+2), "label": s.phrase(1, 3), "description": s.phrase(4, 12)}
	}
	return options
}

type asOfSyntheticWindow struct {
	id      string
	covers  []string
	project int
	text    int64
}

type asOfSyntheticWindowKind struct {
	kind   string
	count  int
	owners int
	window func(owner, number int, random *rand.Rand) asOfSyntheticWindow
}

func (c *asOfSyntheticCorpus) windowKinds() []asOfSyntheticWindowKind {
	documents := c.documentsOfKindDoc()
	item := func(kind refs.ItemKind, post asOfSyntheticPost, number int) asOfSyntheticWindow {
		block := "b" + strconv.Itoa(number)
		var project int
		if post.issue >= 0 {
			project = c.issues[post.issue].project
		} else {
			project = c.documents[post.document].project
		}
		return asOfSyntheticWindow{id: kind.WindowOwnerKey(post.id) + "#" + block, covers: []string{block}, project: project, text: post.created}
	}
	return []asOfSyntheticWindowKind{
		{kind: "issue", count: c.counts.issueWindows, owners: len(c.issues), window: func(owner, _ int, _ *rand.Rand) asOfSyntheticWindow {
			issue := &c.issues[owner]
			return asOfSyntheticWindow{id: issue.key, project: issue.project, text: issue.text}
		}},
		{kind: "document_block", count: c.counts.documentWindows, owners: len(documents), window: func(owner, _ int, random *rand.Rand) asOfSyntheticWindow {
			document := &c.documents[documents[owner]]
			block := asOfSyntheticUUID(random)
			return asOfSyntheticWindow{id: document.id + "#" + block, covers: []string{block}, project: document.project, text: document.text}
		}},
		{kind: refs.ItemComment.WindowKind(), count: c.counts.commentWindows, owners: len(c.comments), window: func(owner, number int, _ *rand.Rand) asOfSyntheticWindow {
			return item(refs.ItemComment, c.comments[owner], number)
		}},
		{kind: refs.ItemMessage.WindowKind(), count: c.counts.messageWindows, owners: len(c.messages), window: func(owner, number int, _ *rand.Rand) asOfSyntheticWindow {
			return item(refs.ItemMessage, c.messages[owner], number)
		}},
		{kind: refs.ItemAsk.WindowKind(), count: c.counts.askWindows, owners: len(c.asks), window: func(owner, number int, _ *rand.Rand) asOfSyntheticWindow {
			ask := &c.asks[owner]
			block := "b" + strconv.Itoa(number)
			return asOfSyntheticWindow{id: refs.ItemAsk.WindowOwnerKey(ask.id) + "#" + block, covers: []string{block},
				project: c.issues[ask.issue].project, text: ask.text}
		}},
	}
}

func (c *asOfSyntheticCorpus) loadEmbeddings(t *testing.T, database *store.Store) int {
	t.Helper()
	kinds := c.windowKinds()
	total := 0
	for _, kind := range kinds {
		total += kind.count
	}
	loaders := min(asOfSyntheticLoaders, runtime.GOMAXPROCS(0))
	failures := make([]error, loaders)
	var loading sync.WaitGroup
	for loader := range loaders {
		loading.Go(func() {
			failures[loader] = c.copyWindows(t.Context(), database, kinds, total*loader/loaders, total*(loader+1)/loaders)
		})
	}
	loading.Wait()
	if err := errors.Join(failures...); err != nil {
		t.Fatalf("load the embeddings: %v", err)
	}
	return total
}

func (c *asOfSyntheticCorpus) copyWindows(ctx context.Context, database *store.Store, kinds []asOfSyntheticWindowKind, from, to int) error {
	source := rand.NewPCG(0, 0)
	random := rand.New(source)
	components := make([]float64, embed.Dimension)
	vector := make([]byte, 4+4*embed.Dimension)
	binary.BigEndian.PutUint16(vector, embed.Dimension)
	identity := asOfSyntheticEmbedder(nil).Identity()
	next := from
	rows := pgx.CopyFromFunc(func() ([]any, error) {
		if next == to {
			return nil, nil
		}
		place := next
		next++
		source.Seed(asOfSyntheticSeed, asOfSyntheticWindowStream+uint64(place))
		index := place
		kind := kinds[0]
		for _, kind = range kinds {
			if index < kind.count {
				break
			}
			index -= kind.count
		}
		window := kind.window(index%kind.owners, index/kind.owners+1, random)
		row := c.windowRow(random, kind.kind, window, identity, vector)
		asOfSyntheticUnit(random, components)
		for component, value := range components {
			binary.BigEndian.PutUint32(vector[4+4*component:], math.Float32bits(float32(value)))
		}
		return row, nil
	})
	_, err := database.Pool.CopyFrom(ctx, pgx.Identifier{"public", "embeddings"}, asOfSyntheticWindowColumns, rows)
	if err != nil {
		return fmt.Errorf("copy windows %d to %d: %w", from, to, err)
	}
	return nil
}

var asOfSyntheticWindowColumns = []string{"kind", "id", "text_snapshot", "content_hash", "embedded_hash", "model", "embedding",
	"embedded_at", "created_at", "pending_since", "covers", "project_key"}

func (c *asOfSyntheticCorpus) windowRow(random *rand.Rand, kind string, window asOfSyntheticWindow, identity string, vector []byte) []any {
	text := asOfSyntheticPhrase(random, c.words, 6, 12)
	sum := sha256.Sum256([]byte(text))
	hash := hex.EncodeToString(sum[:])
	written := time.UnixMicro(window.text).UTC()
	embedded := written.Add(time.Duration(1+random.IntN(120)) * time.Second)
	return []any{kind, window.id, text, hash, hash, identity, vector, embedded, written, written, window.covers, c.projects[window.project].key}
}
