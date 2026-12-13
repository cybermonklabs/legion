//go:build !race

package api

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The meaning-scan catalog: the statements every transaction beginMeaningScan opens sends, each
// with the query id Postgres gives it, so that a reader of pg_stat_activity samples can tell a
// backend running one of them from every other backend by its query_id alone, and the statement
// bound each of those transactions runs its meaning statement under. The transaction recipe's
// analysis reads it (packages/envoy/scripts/short-transactions.ts, --meaning-catalog).
//
// The test below is its generator too. Run with none of the variables below set, it runs on its
// own database (storetest.Open) and writes the catalog of that database to a file of its own.
// Run with DISPATCH_MEANING_CATALOG_OUT set, it writes the catalog of the database
// DISPATCH_MEANING_CATALOG_DATABASE_URL names to that path, and needs the other three:
//
//	cd packages/envoy && go test -c -o "$out/api.test" ./internal/dispatch/api
//	DISPATCH_TEST_DATABASE_URL=<a server the login may create databases on> \
//	DISPATCH_MEANING_CATALOG_DATABASE_URL=<the run's own database> \
//	DISPATCH_MEANING_CATALOG_OUT="$out/meaning-catalog.json" \
//	DISPATCH_MEANING_CATALOG_COMMIT=<the tested commit, 40 hex> \
//	DISPATCH_MEANING_CATALOG_BINARY_SHA256=<sha256 of the tested envoy-dispatch binary> \
//	DISPATCH_MEANING_CATALOG_GENERATOR=<the generator's name and commit> \
//	"$out/api.test" -test.run '^TestTheMeaningCatalogTiesEveryMeaningStatementToItsLiveQueryID$' -test.v
//
// The callers run on a database of the test's own, on the server DISPATCH_TEST_DATABASE_URL
// names, never on the run's: a meaning statement walks the embeddings indexes, and the run's
// database must reach its measured load with them cold. The run's database is only planned on
// (EXPLAIN without ANALYZE), which is where a query id comes from: it depends on the identity of
// each relation a statement names, so it is computed on the database whose backends the samples
// read.
const (
	meaningCatalogOutEnv       = "DISPATCH_MEANING_CATALOG_OUT"
	meaningCatalogDatabaseEnv  = "DISPATCH_MEANING_CATALOG_DATABASE_URL"
	meaningCatalogCommitEnv    = "DISPATCH_MEANING_CATALOG_COMMIT"
	meaningCatalogBinaryEnv    = "DISPATCH_MEANING_CATALOG_BINARY_SHA256"
	meaningCatalogGeneratorEnv = "DISPATCH_MEANING_CATALOG_GENERATOR"
)

// meaningCatalogProject is the project the test's related-item checks run in.
const meaningCatalogProject = "MCAT"

// meaningCatalogEmbeddingsBound is the most blocks of embeddings and its indexes, hit or read,
// that planning every catalogued statement may fetch on the database the catalog is for. The
// planner reads an index's metapage to cost a path through it, and nothing of a relation's
// data; a statement that ran instead would fetch the HNSW graph it walks, far past this.
const meaningCatalogEmbeddingsBound = 2048

var (
	meaningCatalogCommitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
	meaningCatalogDigestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	meaningCatalogDecimal       = regexp.MustCompile(`^-?[0-9]+$`)
	// meaningCatalogSavepoint is the SQL of pgx's nested transaction, which
	// embeddingProjectKeysFilled opens on a meaning transaction for its read.
	meaningCatalogSavepoint = regexp.MustCompile(`^(?:savepoint|release savepoint|rollback to savepoint) sp_[0-9]+$`)
)

// The functions the catalog is about, by the names the runtime gives them: read from the methods
// themselves, so a rename breaks the build here rather than leaving a name that matches no frame.
// Both scans open their transaction through beginSearchRead, so a transaction is told apart by the
// frame that called it: beginMeaningScan for a meaning transaction, and runKeywordSearch, the one
// function that opens a keyword transaction, for a keyword one.
var (
	meaningCatalogOpener        = meaningCatalogFuncName((*server).beginMeaningScan)
	meaningCatalogKeywordOpener = meaningCatalogFuncName((*server).runKeywordSearch)
	meaningCatalogCallers       = []string{
		meaningCatalogFuncName((*server).runMeaningSearch),
		meaningCatalogFuncName((*server).relatedMeaningSearch),
		meaningCatalogFuncName((*server).relatedOtherProjects),
	}
	meaningCatalogSearch  = meaningCatalogShortName(meaningCatalogCallers[0])
	meaningCatalogRelated = meaningCatalogShortName(meaningCatalogCallers[1])
	meaningCatalogOthers  = meaningCatalogShortName(meaningCatalogCallers[2])
)

func meaningCatalogFuncName(method any) string {
	return runtime.FuncForPC(reflect.ValueOf(method).Pointer()).Name()
}

// meaningCatalogShortName is a method's name without its package and receiver, as the catalog's
// function and opened_by fields hold it.
func meaningCatalogShortName(function string) string {
	return function[strings.LastIndex(function, ".")+1:]
}

// meaningCatalogSettings is the statement beginSearchScan sends first on a transaction
// beginMeaningScan opens under bound for a search of the present or a related-item check:
// searchMeaningScan's settings after the bound's statement_timeout (searchScanSettings), joined
// into one Exec as beginSearchScan joins them. For a search of the present, beginSearchRead
// appends the bm25 read's plan settings and bound to them in that same Exec
// (meaningCatalogOwnSettings takes them off). It is what a transaction of the catalog is
// recognised by, beside the frames that opened it, and what says the bound its meaning statement
// ran under: readBM25 gives the meaning statement what the read left of it.
func meaningCatalogSettings(bound time.Duration) string {
	return strings.Join(searchScanSettings(searchMeaningScan, bound), "; ")
}

// meaningCatalogOwnSettings is first, the statement a scan's transaction starts with, less the
// bm25 read's settings where they end it: searchBM25ReadPlanSettings, then the read's bound
// (searchBM25ReadBound) where the scan's own bound is longer. beginSearchRead appends them to the
// scan's own settings for a search of the present, and to no other transaction's. Where anything
// else follows the scan's settings, first comes back whole, and so matches no scan's settings.
func meaningCatalogOwnSettings(first string) string {
	return strings.TrimSuffix(strings.TrimSuffix(first, "; "+searchBM25ReadBound()), "; "+searchBM25ReadPlanSettings)
}

// meaningCatalogBound is the statement bound beginMeaningScan applies to a meaning transaction of
// a search of the present, read from the code that applies it: searchBounds for a context with no
// cut, which is also the context of every related-item check. It fails unless that bound is
// SearchStatementBound, the bound every deployment runs, with no test's shortening of
// searchStatementBound in force (endSearchStatementsAt), so the catalog never records a bound a
// test set.
func meaningCatalogBound(t *testing.T, s *server) time.Duration {
	t.Helper()
	bound, _ := s.searchBounds(context.Background())
	if searchStatementBound != SearchStatementBound || bound != SearchStatementBound {
		t.Fatalf("beginMeaningScan bounds a search of the present at %v (searchStatementBound %v), want SearchStatementBound %v: "+
			"a test's bound is in force", bound, searchStatementBound, SearchStatementBound)
	}
	return bound
}

// meaningCatalogKept reports whether statement, sent on a meaning transaction after its settings,
// goes into the catalog. Two groups stay out, because their text, and with it their query id, is
// also sent outside a meaning transaction, so a sample of one would tie to beginMeaningScan a
// transaction it did not open: pgx's savepoints around embeddingProjectKeysFilled's read, the
// read's lock bound, and the read itself, which store.FillEmbeddingProjectKeys sends with the same
// text; and each statement of the bm25 read (meaningCatalogBM25Read), which the keyword statement
// of the present runs in its own transaction with the same texts. Leaving one out can only leave a
// meaning transaction untied: its meaning statement still ties it. Every other statement goes in,
// so a statement a later change sends on the transaction is planned here and fails the run where
// Postgres cannot plan it, rather than being passed over.
func meaningCatalogKept(statement string) bool {
	return !meaningCatalogSavepoint.MatchString(statement) &&
		statement != embeddingProjectKeysFilledLockWait && statement != embeddingProjectKeysFilledQuery &&
		!meaningCatalogBM25Read(statement)
}

// meaningCatalogBM25Texts is every text of the bm25 read (readBM25) for every set of kinds and each
// of its forms, the several-projects and Until ones.
var meaningCatalogBM25Texts = sync.OnceValue(func() map[string]bool {
	texts := map[string]bool{}
	for kinds := range searchStatementsByKinds {
		statements := searchKinds(kinds).statements()
		for _, text := range []string{statements.bm25Read, statements.bm25ReadSeveral, statements.bm25ReadUntil, statements.bm25ReadSeveralUntil} {
			texts[text] = true
		}
	}
	return texts
})

// meaningCatalogBM25Read reports whether statement is one readBM25 sends: the query's reading
// (readSearchEngine), the reset of the read's plan settings (meaningCatalogBM25Reset), or the
// read itself. The plan settings and the read's bound themselves end the transaction's first
// statement (meaningCatalogOwnSettings), which no check reads as a statement of the transaction.
func meaningCatalogBM25Read(statement string) bool {
	return statement == searchEngineReadingSQL || meaningCatalogBM25Reset(statement) || meaningCatalogBM25Texts()[statement]
}

// meaningCatalogBM25Reset reports whether statement is the reset of the bm25 read's plan settings
// with the bound the rest of the transaction keeps: statements of SET, which no plan answers.
func meaningCatalogBM25Reset(statement string) bool {
	return strings.HasPrefix(statement, searchBM25ReadPlanReset+"; ")
}

// meaningCatalogShapeKey marks the context of each request or check the test runs with the name
// of its shape, which the tracer reads from the context of the statements it sends.
type meaningCatalogShapeKey struct{}

func withMeaningCatalogShape(ctx context.Context, shape string) context.Context {
	return context.WithValue(ctx, meaningCatalogShapeKey{}, shape)
}

// meaningCatalogTransaction is one transaction beginMeaningScan or runKeywordSearch opened on a
// traced connection: the frame that opened it, the frame that called that one, the shape whose
// context it ran on, and every statement sent on it after its begin, in order.
type meaningCatalogTransaction struct {
	pid        uint32
	opener     string
	caller     string
	shape      string
	statements []string
	ended      bool
}

// meaningCatalogTracer is the pgx tracer of the test's pool (storetest.Traced). For each
// connection it follows the transaction a begin opens: where the begin's own frames hold
// beginMeaningScan or runKeywordSearch, it records the transaction and each statement sent on it
// until its commit or rollback, and nothing of any other transaction. It also keeps the statement
// each connection has in flight, which the live reading matches a waiting backend to.
type meaningCatalogTracer struct {
	mu       sync.Mutex
	open     map[*pgx.Conn]*meaningCatalogTransaction
	inflight map[*pgx.Conn]string
	ended    []*meaningCatalogTransaction
}

func newMeaningCatalogTracer() *meaningCatalogTracer {
	return &meaningCatalogTracer{open: map[*pgx.Conn]*meaningCatalogTransaction{}, inflight: map[*pgx.Conn]string{}}
}

func (r *meaningCatalogTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	word := strings.ToLower(strings.TrimSpace(data.SQL))
	begins := word == "begin" || strings.HasPrefix(word, "begin ")
	var opener, caller string
	if begins {
		opener, caller = meaningCatalogOpenerOf()
	}
	shape, _ := ctx.Value(meaningCatalogShapeKey{}).(string)
	r.mu.Lock()
	defer r.mu.Unlock()
	open := r.open[conn]
	switch {
	case begins:
		// A transaction whose end pgx never sent (its connection broke) ends here, unended.
		if open != nil {
			r.ended = append(r.ended, open)
		}
		delete(r.open, conn)
		if opener != "" {
			r.open[conn] = &meaningCatalogTransaction{pid: conn.PgConn().PID(), opener: opener, caller: caller, shape: shape}
		}
	case open == nil:
	case word == "commit" || word == "rollback":
		open.ended = true
		r.ended = append(r.ended, open)
		delete(r.open, conn)
	default:
		open.statements = append(open.statements, data.SQL)
		r.inflight[conn] = data.SQL
	}
	return ctx
}

func (r *meaningCatalogTracer) TraceQueryEnd(_ context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.inflight, conn)
}

// meaningCatalogOpenerOf reads the calling goroutine's frames for the function that opens the
// transaction a begin starts: beginMeaningScan or runKeywordSearch, the first of them out from the
// begin, and the frame that called it. Both are empty for any other transaction.
func meaningCatalogOpenerOf() (opener, caller string) {
	pcs := make([]uintptr, 512)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)])
	for {
		frame, more := frames.Next()
		if opener != "" {
			return opener, frame.Function
		}
		if frame.Function == meaningCatalogOpener || frame.Function == meaningCatalogKeywordOpener {
			opener = frame.Function
		}
		if !more {
			return opener, ""
		}
	}
}

// transactions is a copy of every transaction recorded, the ended ones first.
func (r *meaningCatalogTracer) transactions() []meaningCatalogTransaction {
	r.mu.Lock()
	defer r.mu.Unlock()
	all := make([]meaningCatalogTransaction, 0, len(r.ended)+len(r.open))
	for _, recorded := range r.ended {
		copied := *recorded
		copied.statements = slices.Clone(recorded.statements)
		all = append(all, copied)
	}
	for _, recorded := range r.open {
		copied := *recorded
		copied.statements = slices.Clone(recorded.statements)
		all = append(all, copied)
	}
	return all
}

// meaningCatalogFlight is a statement in flight on an open meaning transaction.
type meaningCatalogFlight struct {
	pid    uint32
	caller string
	text   string
}

// inflightOf is each statement in flight on an open meaning transaction of shape.
func (r *meaningCatalogTracer) inflightOf(shape string) []meaningCatalogFlight {
	r.mu.Lock()
	defer r.mu.Unlock()
	var flights []meaningCatalogFlight
	for conn, open := range r.open {
		text, flying := r.inflight[conn]
		if flying && open.opener == meaningCatalogOpener && open.shape == shape {
			flights = append(flights, meaningCatalogFlight{pid: open.pid, caller: open.caller, text: text})
		}
	}
	return flights
}

// endedKeywordScan reports whether a transaction runKeywordSearch opened for shape has ended.
func (r *meaningCatalogTracer) endedKeywordScan(shape string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.ContainsFunc(r.ended, func(recorded *meaningCatalogTransaction) bool {
		return recorded.opener == meaningCatalogKeywordOpener && recorded.shape == shape && recorded.ended
	})
}

// meaningCatalogFixture is the test's database, the servers on it, and what the test has read.
// Every server shares one traced pool, so the tracer sees each statement any of them sends.
type meaningCatalogFixture struct {
	raw     *store.Store
	traced  *store.Store
	tracer  *meaningCatalogTracer
	handler http.Handler
	// hedged is a server that sets Deps.SearchHedgeAfter, so its searches of the present run the
	// keyword statement beside the meaning statement (runHedgedMeaningSearch).
	hedged http.Handler
	// checks runs the related-item check directly, with the shared wait's bound on its meaning
	// stage and its wait for the cross-project leg, as the servers' checks run.
	checks *server
	// heldIndex is the smallest index of embeddings: holding it ACCESS EXCLUSIVE (REINDEX) stops
	// a meaning statement in its planning, after Postgres has given its backend the statement's
	// query id, without stopping its parse or any statement that does not plan on embeddings.
	heldIndex string
	live      []meaningCatalogLive
}

// meaningCatalogLive is one meaning statement read while it ran: the backend's pg_stat_activity
// row while the statement waited in its planning for the held index.
type meaningCatalogLive struct {
	shape   string
	caller  string
	text    string
	pid     uint32
	state   string
	query   string
	queryID *int64
}

func newMeaningCatalogFixture(t *testing.T) *meaningCatalogFixture {
	t.Helper()
	raw := storetest.Open(t)
	tracer := newMeaningCatalogTracer()
	traced := &store.Store{Pool: storetest.Traced(t, raw.Pool, tracer, nil)}
	// Every text embeds to defaultVector, and no item holds a vector, since nothing embeds them:
	// each meaning statement finds nothing by meaning and reads next to nothing.
	embedder := &fakeEmbedder{}
	bound := meaningVerdictBound(t)
	handler, _, deps := newTestServer(t, testServerOptions{store: traced, embedder: embedder, relatedBound: bound})
	hedged, _, _ := newTestServer(t, testServerOptions{
		store: traced, embedder: embedder, relatedBound: bound, searchHedgeAfter: time.Millisecond,
	})
	f := &meaningCatalogFixture{
		raw: raw, traced: traced, tracer: tracer, handler: handler, hedged: hedged,
		checks: directServer(deps).withRelatedBound(bound),
	}
	if err := raw.Pool.QueryRow(context.Background(), `
		select i.indexrelid::regclass::text from pg_index i
		 where i.indrelid = 'embeddings'::regclass
		 order by pg_relation_size(i.indexrelid), i.indexrelid limit 1`).Scan(&f.heldIndex); err != nil {
		t.Fatalf("read the smallest index of embeddings: %v", err)
	}
	createSuggestionProject(t, handler, meaningCatalogProject)
	return f
}

// setFillDone sets the embeddings project_key fill's progress row, which each project-scoped
// meaning statement chooses its scope by (embeddingProjectKeysFilled).
func (f *meaningCatalogFixture) setFillDone(t *testing.T, done bool) {
	t.Helper()
	tag, err := f.raw.Pool.Exec(context.Background(), `update embeddings_project_key_backfill set done = $1`, done)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set the embeddings project_key fill's done to %t: %d rows, %v", done, tag.RowsAffected(), err)
	}
}

// send serves one request as alice on handler, its context marked with shape, and fails unless
// it answers want.
func (f *meaningCatalogFixture) send(t *testing.T, handler http.Handler, shape, method, target string, body any, want int) *httptest.ResponseRecorder {
	t.Helper()
	request := newDispatchRequest(t, method, target, body, "alice")
	request = request.WithContext(withMeaningCatalogShape(request.Context(), shape))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != want {
		t.Fatalf("%s: %s %s answered %d %s, want %d", shape, method, target, response.Code, response.Body.String(), want)
	}
	return response
}

// meaningCatalogShape is one request shape that reaches a caller of beginMeaningScan, or for the
// negative control one that reaches only runKeywordSearch, and where it comes from.
type meaningCatalogShape struct {
	name   string
	source string
	// want is the callers whose transactions the shape opens, and transactions how many meaning
	// transactions it opens in all.
	want         []string
	transactions int
	// keyword says the shape must open a keyword transaction (runKeywordSearch).
	keyword bool
}

// meaningCatalogSearchTarget is GET /api/v1/search for q as the recipe's search load sends it.
func meaningCatalogSearchTarget(q string, more url.Values) string {
	query := url.Values{"q": {q}, "limit": {"20"}}
	for name, values := range more {
		query[name] = values
	}
	return "/api/v1/search?" + query.Encode()
}

// runShapes runs every request shape through the server's routes, each related-item check's shape
// under both answers of the embeddings project_key fill, and answers the shapes it ran.
func (f *meaningCatalogFixture) runShapes(t *testing.T) []meaningCatalogShape {
	t.Helper()
	const query, unmatched = "zyzzyva", "zyzzyva wombat"
	searches := []struct {
		shape   meaningCatalogShape
		handler http.Handler
		target  string
	}{
		{meaningCatalogShape{
			name:   "search q=<one word>&limit=20",
			source: "short-transactions.ts search load and preflight: GET /api/v1/search?q=<fixture query>&limit=20",
			want:   []string{meaningCatalogSearch}, transactions: 1,
		}, f.handler, meaningCatalogSearchTarget(query, nil)},
		{meaningCatalogShape{
			name:   "search q=<two words matching nothing>&limit=20",
			source: "the same load with a query no item matches: runSearch runs the query as typed, in one transaction",
			want:   []string{meaningCatalogSearch}, transactions: 1,
		}, f.handler, meaningCatalogSearchTarget(unmatched, nil)},
		{meaningCatalogShape{
			name:   "search q=<one word>&limit=20 on a server with DISPATCH_SEARCH_HEDGE_AFTER",
			source: "the same load on a deployment that hedges: runHedgedMeaningSearch, its keyword read in a transaction of its own",
			want:   []string{meaningCatalogSearch}, transactions: 1,
		}, f.hedged, meaningCatalogSearchTarget(query, nil)},
		{meaningCatalogShape{
			name:    "search q=<one word>&keywords_only=true&limit=20 (negative control)",
			source:  "short-transactions.ts lock-wait setup's keyword search: runKeywordSearch alone",
			keyword: true,
		}, f.handler, meaningCatalogSearchTarget(query, url.Values{"keywords_only": {"true"}})},
	}
	shapes := make([]meaningCatalogShape, 0, len(searches)+10)
	for _, search := range searches {
		f.send(t, search.handler, search.shape.name, http.MethodGet, search.target, nil, http.StatusOK)
		shapes = append(shapes, search.shape)
	}
	const title, spec = "Quokka ledger reconciliation", "The quokka ledger closes late every month."
	const question = "Which quokka ledger closes first?"
	related := "/api/v1/projects/" + meaningCatalogProject + "/related"
	for _, state := range []struct {
		done bool
		name string
	}{{true, "fill done"}, {false, "fill running"}} {
		f.setFillDone(t, state.done)
		named := func(shape meaningCatalogShape) meaningCatalogShape {
			shape.name += " (" + state.name + ")"
			shapes = append(shapes, shape)
			return shape
		}
		create := named(meaningCatalogShape{
			name:   "issue create POST /api/v1/issues",
			source: "short-transactions.ts docs (the fixture's documents) and the lock-wait setups' issues: the check of the new issue, leaving it out",
			want:   []string{meaningCatalogRelated}, transactions: 1,
		})
		created := decodeBody[struct {
			Key               string `json:"key"`
			PrimaryArtifactID string `json:"primary_artifact_id"`
		}](t, f.send(t, f.handler, create.name, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": meaningCatalogProject, "title": title + " " + state.name, "spec": spec, "force": true,
		}, http.StatusCreated))
		ask := named(meaningCatalogShape{
			name:   "ask create POST /api/v1/issues/{key}/asks",
			source: "short-transactions.ts lock-wait setups' asks: a question's check, with the answered questions of other projects",
			want:   []string{meaningCatalogRelated, meaningCatalogOthers}, transactions: 2,
		})
		f.send(t, f.handler, ask.name, http.MethodPost, "/api/v1/issues/"+created.Key+"/asks", map[string]any{
			"question": question, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
		}, http.StatusCreated)
		block := named(meaningCatalogShape{
			name:   "ask block added by POST /api/v1/artifacts/{id}/edits",
			source: "decisionBlockChecks: no load kind of the recipe adds an ask block, which a document edit checks as a question",
			want:   []string{meaningCatalogRelated, meaningCatalogOthers}, transactions: 2,
		})
		edited := f.send(t, f.handler, block.name, http.MethodPost, "/api/v1/artifacts/"+created.PrimaryArtifactID+"/edits",
			insertAtEnd(":::ask{#mcat-"+strconv.FormatBool(state.done)+"}\n"+question+"\n:::"), http.StatusOK)
		if checks, present := decisionBlockChecksOf(t, edited); !present || len(checks) != 1 {
			t.Fatalf("%s: decision_block_checks = %+v (present %t), want the one block checked", block.name, checks, present)
		}
		lookup := named(meaningCatalogShape{
			name:   "GET /api/v1/projects/{key}/related",
			source: "the no-write route's GET form (no load kind of the recipe): the check leaving nothing out",
			want:   []string{meaningCatalogRelated}, transactions: 1,
		})
		f.send(t, f.handler, lookup.name, http.MethodGet, related+"?"+url.Values{"title": {title}, "text": {spec}}.Encode(), nil, http.StatusOK)
		asked := named(meaningCatalogShape{
			name:   "POST /api/v1/projects/{key}/related",
			source: "the no-write route's POST form, `dispatch related` (no load kind of the recipe): a question leaving nothing out",
			want:   []string{meaningCatalogRelated, meaningCatalogOthers}, transactions: 2,
		})
		f.send(t, f.handler, asked.name, http.MethodPost, related, map[string]string{"title": question, "text": spec}, http.StatusOK)
	}
	return shapes
}

// meaningCatalogLiveCase is one run the live reading holds while each of its meaning statements
// waits in its planning: want statements, and, where keyword is set, a keyword transaction of the
// same run ended meanwhile.
type meaningCatalogLiveCase struct {
	name    string
	want    int
	keyword bool
	run     func(ctx context.Context) error
}

// readLive runs every live case, the related-item check's under both answers of the fill, and
// reads each of their meaning statements while it runs.
func (f *meaningCatalogFixture) readLive(t *testing.T, issueKey string) {
	t.Helper()
	search := func(handler http.Handler) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			request := httptest.NewRequestWithContext(ctx, http.MethodGet, meaningCatalogSearchTarget("zyzzyva", nil), nil)
			request.Header.Set("X-Dispatch-User", "alice")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				return fmt.Errorf("answered %d %s", response.Code, response.Body.String())
			}
			return nil
		}
	}
	check := func(input relatedInput) func(ctx context.Context) error {
		input.viewer = fixedRelatedViewer(everyProjectViewer)
		return func(ctx context.Context) error {
			if suggestions := f.checks.relatedCheck(ctx, input); suggestions.Search != relatedMeaningAndKeywords {
				return fmt.Errorf("the check searched by %q (%s), want %q", suggestions.Search, suggestions.SearchNote, relatedMeaningAndKeywords)
			}
			return nil
		}
	}
	const title, text = "Quokka ledger reconciliation", "Which quokka ledger closes first?"
	f.observe(t, meaningCatalogLiveCase{name: "search", want: 1, run: search(f.handler)})
	f.observe(t, meaningCatalogLiveCase{name: "hedged search", want: 1, keyword: true, run: search(f.hedged)})
	for _, done := range []bool{true, false} {
		f.setFillDone(t, done)
		state := "fill done " + strconv.FormatBool(done)
		source := suggestionSource{kind: "issue", issueKey: issueKey}
		for _, live := range []meaningCatalogLiveCase{
			{name: "check leaving its issue out, " + state, want: 1,
				run: check(relatedInput{project: meaningCatalogProject, text: title + "\n" + text, title: title, source: source})},
			{name: "question leaving its issue out, " + state, want: 2,
				run: check(relatedInput{project: meaningCatalogProject, text: text, title: text, source: source, question: true})},
			{name: "check leaving nothing out, " + state, want: 1,
				run: check(relatedInput{project: meaningCatalogProject, text: title + "\n" + text, title: title})},
			{name: "question leaving nothing out, " + state, want: 2,
				run: check(relatedInput{project: meaningCatalogProject, text: text, title: text, question: true})},
		} {
			f.observe(t, live)
		}
	}
}

// observe holds the smallest index of embeddings ACCESS EXCLUSIVE in a transaction of its own,
// runs live, and reads, for each meaning statement of the run that queues behind that hold, its
// backend's pg_stat_activity row while it waits. A meaning statement takes its relations' locks in
// its parse and the locks of their indexes in its planning, and Postgres gives the backend the
// statement's query id between the two, so the row shows the id the statement runs under. It
// then lets the index go and waits for the run's answer.
func (f *meaningCatalogFixture) observe(t *testing.T, live meaningCatalogLiveCase) {
	t.Helper()
	ctx := context.Background()
	shape := "live: " + live.name
	holder, err := f.raw.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: begin the hold: %v", shape, err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := holder.Exec(ctx, "reindex index "+f.heldIndex); err != nil {
		t.Fatalf("%s: hold %s: %v", shape, f.heldIndex, err)
	}
	answered := make(chan error, 1)
	go func() { answered <- live.run(withMeaningCatalogShape(ctx, shape)) }()
	seen := map[uint32]meaningCatalogLive{}
	testwait.Until(t, fmt.Sprintf("%s: %d meaning statements to queue behind the held index of embeddings (how many had)", shape, live.want), func() (int, bool) {
		for _, flight := range f.tracer.inflightOf(shape) {
			if _, read := seen[flight.pid]; read || !meaningCatalogKept(flight.text) {
				continue
			}
			queued, err := storetest.QueuedBehind(ctx, holder, flight.pid)
			if err != nil {
				t.Fatalf("%s: %v", shape, err)
			}
			if !queued {
				continue
			}
			reading := meaningCatalogLive{shape: shape, caller: flight.caller, text: flight.text, pid: flight.pid}
			if err := f.raw.Pool.QueryRow(ctx, `select state, query, query_id from pg_stat_activity
				where pid = $1 and datname = current_database()`, int32(flight.pid)).Scan(&reading.state, &reading.query, &reading.queryID); err != nil {
				t.Fatalf("%s: read the pg_stat_activity row of backend %d: %v", shape, flight.pid, err)
			}
			seen[flight.pid] = reading
		}
		return len(seen), len(seen) >= live.want && (!live.keyword || f.tracer.endedKeywordScan(shape))
	})
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("%s: let %s go: %v", shape, f.heldIndex, err)
	}
	if err := testwait.Receive(t, shape+" to answer once the index was let go", answered); err != nil {
		t.Fatalf("%s: %v", shape, err)
	}
	if len(seen) != live.want {
		t.Fatalf("%s: %d meaning statements queued behind the held index, want %d", shape, len(seen), live.want)
	}
	for _, reading := range seen {
		f.live = append(f.live, reading)
	}
}

// meaningCatalogPlan is what planning a set of statements on one database read: each statement's
// query id, the shared buffers the planning fetched, and the blocks of embeddings and its indexes
// it fetched, against all the blocks they hold.
type meaningCatalogPlan struct {
	ids                              map[string]int64
	planningHit, planningRead        int64
	embeddingsFetched, embeddingsHit int64
	embeddingsBlocks                 int64
}

// planMeaningStatements reads each of texts' query id on conn's database from EXPLAIN (GENERIC_PLAN,
// VERBOSE), which prints it as Postgres computes pg_stat_activity.query_id, the parameters typed
// as the server's prepared statements type them, by Postgres. It plans and never runs a statement,
// in one transaction it rolls back, and reads the blocks of embeddings and its indexes this
// backend fetched while planning (pg_stat_get_xact_blocks_fetched). It fails where Postgres prints
// no identifier: that server computes none (compute_query_id), so its pg_stat_activity.query_id
// is empty and no catalog can tie a backend to a statement.
func planMeaningStatements(t *testing.T, conn *pgx.Conn, texts []string, where string) meaningCatalogPlan {
	t.Helper()
	ctx := context.Background()
	var computeQueryID, preloaded string
	if err := conn.QueryRow(ctx, `select current_setting('compute_query_id'), current_setting('shared_preload_libraries')`).Scan(&computeQueryID, &preloaded); err != nil {
		t.Fatalf("%s: read compute_query_id: %v", where, err)
	}
	const embeddingsFetched = `
		select coalesce(sum(pg_stat_get_xact_blocks_fetched(r.oid)), 0)::bigint,
		       coalesce(sum(pg_stat_get_xact_blocks_hit(r.oid)), 0)::bigint
		  from (select 'embeddings'::regclass::oid as oid
		        union all select indexrelid from pg_index where indrelid = 'embeddings'::regclass) r`
	plan := meaningCatalogPlan{ids: map[string]int64{}}
	for _, statement := range []string{"begin", "set local statement_timeout = '60s'", "set local lock_timeout = '10s'"} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %s: %v", where, statement, err)
		}
	}
	defer func() { _, _ = conn.Exec(context.WithoutCancel(ctx), "rollback") }()
	if err := conn.QueryRow(ctx, `select (pg_relation_size('embeddings'::regclass)
		+ (select coalesce(sum(pg_relation_size(indexrelid)), 0) from pg_index where indrelid = 'embeddings'::regclass))::bigint
		/ current_setting('block_size')::bigint`).Scan(&plan.embeddingsBlocks); err != nil {
		t.Fatalf("%s: read the size of embeddings: %v", where, err)
	}
	var fetchedBefore, hitBefore int64
	if err := conn.QueryRow(ctx, embeddingsFetched).Scan(&fetchedBefore, &hitBefore); err != nil {
		t.Fatalf("%s: read the blocks of embeddings fetched: %v", where, err)
	}
	for _, text := range texts {
		// The simple protocol carries the text and its placeholders as they are, where a
		// prepared EXPLAIN would take them for its own parameters.
		results, err := conn.PgConn().Exec(ctx, "explain (generic_plan, verbose, buffers, format json) "+text).ReadAll()
		if err != nil || len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 1 {
			t.Fatalf("%s: explain a meaning statement for its query id: %d results, %v\n%s", where, len(results), err, text)
		}
		var plans []struct {
			QueryID  *int64 `json:"Query Identifier"`
			Planning struct {
				SharedHit  int64 `json:"Shared Hit Blocks"`
				SharedRead int64 `json:"Shared Read Blocks"`
			} `json:"Planning"`
		}
		if err := json.Unmarshal(results[0].Rows[0][0], &plans); err != nil || len(plans) != 1 {
			t.Fatalf("%s: decode the plan of a meaning statement: %v: %.300s", where, err, results[0].Rows[0][0])
		}
		if plans[0].QueryID == nil {
			t.Fatalf("%s: EXPLAIN (VERBOSE) printed no Query Identifier, so this server computes no query id "+
				"(compute_query_id = %s, shared_preload_libraries = %q) and pg_stat_activity.query_id is empty for "+
				"every statement: no catalog can tie a backend to one. Set compute_query_id = on, or preload "+
				"pg_stat_statements under compute_query_id = auto", where, computeQueryID, preloaded)
		}
		plan.ids[text] = *plans[0].QueryID
		plan.planningHit += plans[0].Planning.SharedHit
		plan.planningRead += plans[0].Planning.SharedRead
	}
	var fetchedAfter, hitAfter int64
	if err := conn.QueryRow(ctx, embeddingsFetched).Scan(&fetchedAfter, &hitAfter); err != nil {
		t.Fatalf("%s: read the blocks of embeddings fetched: %v", where, err)
	}
	plan.embeddingsFetched, plan.embeddingsHit = fetchedAfter-fetchedBefore, hitAfter-hitBefore
	if plan.embeddingsFetched > meaningCatalogEmbeddingsBound {
		t.Fatalf("%s: planning %d meaning statements fetched %d blocks of embeddings and its indexes (%d hit), "+
			"over the %d planning may fetch: the catalog would warm the indexes the run's load reads cold",
			where, len(texts), plan.embeddingsFetched, plan.embeddingsHit, meaningCatalogEmbeddingsBound)
	}
	return plan
}

// meaningCatalog is the catalog file, in the shape the recipe's analysis reads.
// MeaningStatementBoundMS is the statement_timeout, in milliseconds, under which every catalogued
// transaction ran its meaning statement: the bound beginMeaningScan applies to a search of the
// present and to a related-item check (meaningCatalogBound), which each transaction's settings
// statement set (meaningCatalogSettings).
type meaningCatalog struct {
	Commit                  string                 `json:"commit"`
	BinarySHA256            string                 `json:"binary_sha256"`
	Generator               string                 `json:"generator"`
	Database                meaningCatalogDatabase `json:"database"`
	MeaningStatementBoundMS int64                  `json:"meaning_statement_bound_ms"`
	Entries                 []meaningCatalogEntry  `json:"entries"`
}

// meaningCatalogFields is each top-level field of the catalog, each of which a catalog read back
// must name, so that a field left out is not read as its zero value.
var meaningCatalogFields = []string{"commit", "binary_sha256", "generator", "database", "meaning_statement_bound_ms", "entries"}

// meaningCatalogDatabase is the database the catalog's query ids belong to: its name, its oid and
// its cluster's system identifier, each as decimal text. A query id depends on the relations'
// identities, so a reader refuses a catalog of any other database.
type meaningCatalogDatabase struct {
	Name             string `json:"name"`
	OID              string `json:"oid"`
	SystemIdentifier string `json:"system_identifier"`
}

type meaningCatalogEntry struct {
	Function   string `json:"function"`
	OpenedBy   string `json:"opened_by"`
	QueryID    string `json:"query_id"`
	TextSHA256 string `json:"text_sha256"`
	Text       string `json:"text"`
}

func meaningCatalogDatabaseOf(t *testing.T, conn *pgx.Conn) meaningCatalogDatabase {
	t.Helper()
	var database meaningCatalogDatabase
	if err := conn.QueryRow(context.Background(), `
		select current_database()::text, d.oid::text, (select system_identifier::text from pg_control_system())
		  from pg_database d where d.datname = current_database()`).Scan(&database.Name, &database.OID, &database.SystemIdentifier); err != nil {
		t.Fatalf("read the identity of the catalog's database (pg_control_system needs a superuser or pg_monitor): %v", err)
	}
	return database
}

// meaningCatalogEntries is one entry for each caller's statement, with its query id from plan,
// sorted by function and then by query id as a number, one entry for each (function, query id).
func meaningCatalogEntries(t *testing.T, statements map[string][]string, plan meaningCatalogPlan) []meaningCatalogEntry {
	t.Helper()
	byKey := map[[2]string]meaningCatalogEntry{}
	for function, texts := range statements {
		for _, text := range texts {
			id, planned := plan.ids[text]
			if !planned {
				t.Fatalf("%s's statement has no query id:\n%s", function, text)
			}
			sum := sha256.Sum256([]byte(text))
			entry := meaningCatalogEntry{
				Function: function, OpenedBy: meaningCatalogShortName(meaningCatalogOpener), QueryID: strconv.FormatInt(id, 10),
				TextSHA256: hex.EncodeToString(sum[:]), Text: text,
			}
			key := [2]string{function, entry.QueryID}
			if kept, found := byKey[key]; found && kept.Text != entry.Text {
				t.Logf("%s sends two texts under query id %s; the catalog keeps the first in byte order", function, entry.QueryID)
				if kept.Text < entry.Text {
					continue
				}
			}
			byKey[key] = entry
		}
	}
	entries := make([]meaningCatalogEntry, 0, len(byKey))
	for _, entry := range byKey {
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, compareMeaningCatalogEntries)
	return entries
}

func compareMeaningCatalogEntries(a, b meaningCatalogEntry) int {
	if order := cmp.Compare(a.Function, b.Function); order != 0 {
		return order
	}
	left, _ := strconv.ParseInt(a.QueryID, 10, 64)
	right, _ := strconv.ParseInt(b.QueryID, 10, 64)
	return cmp.Compare(left, right)
}

// writeMeaningCatalog writes catalog to path whole: to a file beside it, renamed over path.
func writeMeaningCatalog(t *testing.T, path string, catalog meaningCatalog) {
	t.Helper()
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(catalog); err != nil {
		t.Fatalf("encode the catalog: %v", err)
	}
	partial := path + ".partial"
	if err := os.WriteFile(partial, encoded.Bytes(), 0o644); err != nil {
		t.Fatalf("write the catalog: %v", err)
	}
	if err := os.Rename(partial, path); err != nil {
		t.Fatalf("write the catalog: %v", err)
	}
}

// readMeaningCatalog reads the catalog at path back and holds it to the shape the recipe reads:
// every field named and none of any other name, every field filled and well formed, each text's
// digest its own, the entries sorted and unique by (function, query id), and an entry for every
// caller.
func readMeaningCatalog(t *testing.T, path string) meaningCatalog {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the catalog back: %v", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var catalog meaningCatalog
	if err := decoder.Decode(&catalog); err != nil {
		t.Fatalf("decode the catalog: %v", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		t.Fatalf("the catalog holds more than one JSON value: %v", err)
	}
	var named map[string]json.RawMessage
	if err := json.Unmarshal(data, &named); err != nil {
		t.Fatalf("decode the catalog's fields: %v", err)
	}
	var faults []string
	for _, field := range meaningCatalogFields {
		if _, found := named[field]; !found {
			faults = append(faults, "the catalog names no "+field)
		}
	}
	if catalog.MeaningStatementBoundMS <= 0 {
		faults = append(faults, fmt.Sprintf("meaning_statement_bound_ms %d is no bound", catalog.MeaningStatementBoundMS))
	}
	if !meaningCatalogCommitPattern.MatchString(catalog.Commit) {
		faults = append(faults, "commit "+strconv.Quote(catalog.Commit)+" is not 40 lower-case hex")
	}
	if !meaningCatalogDigestPattern.MatchString(catalog.BinarySHA256) {
		faults = append(faults, "binary_sha256 "+strconv.Quote(catalog.BinarySHA256)+" is not 64 lower-case hex")
	}
	if strings.TrimSpace(catalog.Generator) == "" {
		faults = append(faults, "generator is empty")
	}
	if catalog.Database.Name == "" || !meaningCatalogDecimal.MatchString(catalog.Database.OID) || !meaningCatalogDecimal.MatchString(catalog.Database.SystemIdentifier) {
		faults = append(faults, fmt.Sprintf("database %+v is not a name, an oid and a system identifier", catalog.Database))
	}
	for index, entry := range catalog.Entries {
		sum := sha256.Sum256([]byte(entry.Text))
		_, idErr := strconv.ParseInt(entry.QueryID, 10, 64)
		switch {
		case !slices.ContainsFunc(meaningCatalogCallers, func(caller string) bool { return meaningCatalogShortName(caller) == entry.Function }):
			faults = append(faults, fmt.Sprintf("entry %d names function %q, no caller of beginMeaningScan", index, entry.Function))
		case entry.OpenedBy != meaningCatalogShortName(meaningCatalogOpener):
			faults = append(faults, fmt.Sprintf("entry %d is opened_by %q", index, entry.OpenedBy))
		case idErr != nil:
			faults = append(faults, fmt.Sprintf("entry %d's query_id %q is not an int64: %v", index, entry.QueryID, idErr))
		case entry.Text == "" || entry.TextSHA256 != hex.EncodeToString(sum[:]):
			faults = append(faults, fmt.Sprintf("entry %d's text_sha256 %q is not its text's", index, entry.TextSHA256))
		case index > 0 && compareMeaningCatalogEntries(catalog.Entries[index-1], entry) >= 0:
			faults = append(faults, fmt.Sprintf("entry %d (%s %s) does not sort after the one before it", index, entry.Function, entry.QueryID))
		}
	}
	for _, caller := range meaningCatalogCallers {
		name := meaningCatalogShortName(caller)
		if !slices.ContainsFunc(catalog.Entries, func(entry meaningCatalogEntry) bool { return entry.Function == name }) {
			faults = append(faults, "no entry names "+name)
		}
	}
	if len(faults) > 0 {
		t.Fatalf("the catalog at %s is not the shape the recipe reads:\n%s", path, strings.Join(faults, "\n"))
	}
	return catalog
}

// meaningCatalogRun is the generator's run, read from the environment: where out is empty, the
// test writes the catalog of its own database to a file of its own.
type meaningCatalogRun struct {
	out, databaseURL, commit, binarySHA256, generator string
}

func meaningCatalogRunOf(t *testing.T) meaningCatalogRun {
	t.Helper()
	run := meaningCatalogRun{
		out: os.Getenv(meaningCatalogOutEnv), databaseURL: os.Getenv(meaningCatalogDatabaseEnv),
		commit: os.Getenv(meaningCatalogCommitEnv), binarySHA256: os.Getenv(meaningCatalogBinaryEnv),
		generator: os.Getenv(meaningCatalogGeneratorEnv),
	}
	named := map[string]string{
		meaningCatalogDatabaseEnv: run.databaseURL, meaningCatalogCommitEnv: run.commit,
		meaningCatalogBinaryEnv: run.binarySHA256, meaningCatalogGeneratorEnv: run.generator,
	}
	if run.out == "" {
		for name, value := range named {
			if value != "" {
				t.Fatalf("%s is set but %s is not: the generator writes only to the path %s names", name, meaningCatalogOutEnv, meaningCatalogOutEnv)
			}
		}
		return run
	}
	var missing []string
	for name, value := range named {
		if value == "" {
			missing = append(missing, name)
		}
	}
	slices.Sort(missing)
	if len(missing) > 0 {
		t.Fatalf("%s is set, so this run writes a catalog, but %s unset", meaningCatalogOutEnv, strings.Join(missing, ", "))
	}
	if !meaningCatalogCommitPattern.MatchString(run.commit) {
		t.Fatalf("%s %q is not a commit of 40 lower-case hex", meaningCatalogCommitEnv, run.commit)
	}
	if !meaningCatalogDigestPattern.MatchString(run.binarySHA256) {
		t.Fatalf("%s %q is not a sha256 of 64 lower-case hex", meaningCatalogBinaryEnv, run.binarySHA256)
	}
	// storetest skips a test where its server's variable is unset; a generator that skipped would
	// write nothing and answer ok, so the run fails here instead.
	server := storetest.DatabaseURLEnv
	if from := os.Getenv(storetest.DatabaseURLFromEnv); from != "" && os.Getenv(from) != "" {
		server = from
	}
	if os.Getenv(server) == "" {
		t.Fatalf("%s is unset: the generator runs the callers of beginMeaningScan on a database of its own on the server it names", server)
	}
	if info, err := os.Stat(filepath.Dir(run.out)); err != nil || !info.IsDir() {
		t.Fatalf("%s %s: its directory is not there (%v)", meaningCatalogOutEnv, run.out, err)
	}
	return run
}

// TestTheMeaningCatalogTiesEveryMeaningStatementToItsLiveQueryID builds the catalog of the
// statements the transactions beginMeaningScan opens send, and proves what the catalog claims.
//
// It runs the real code of every caller of beginMeaningScan (runMeaningSearch,
// relatedMeaningSearch, relatedOtherProjects) for each request shape that reaches one: the
// recipe's search load, of one word and of two words matching nothing, plain and hedged, and every
// route that runs the related-item check, each of the check's under both answers of the embeddings
// project_key fill, since each answer picks another statement. A tracer on the servers' pool
// records each transaction whose begin beginMeaningScan's frame sent, by the caller in the frame
// above it, every statement sent on it, and nothing of any other transaction. Each such
// transaction must start with exactly the settings beginSearchScan sends for searchMeaningScan
// under the bound searchBounds gives a search of the present (meaningCatalogBound,
// SearchStatementBound), followed in that statement by nothing or by exactly the bm25 read's plan
// settings beginSearchRead appends for a search of the present (meaningCatalogOwnSettings), so its
// meaning statement ran under that statement_timeout, or the test fails; the catalog records that
// bound. The statements a meaning transaction shares with other transactions stay out
// (meaningCatalogKept).
//
// It then runs each caller again while the smallest index of embeddings is held, so that every
// meaning statement waits in its planning, and reads each waiting backend's
// pg_stat_activity.query_id: each must equal the query id EXPLAIN (GENERIC_PLAN, VERBOSE) gives the
// same text, and every catalogued text must have been read so. A keyword search, alone and
// beside a hedged meaning statement in one request, is the negative control: its transactions are
// recorded as runKeywordSearch's, and neither their texts nor their query ids are in the catalog.
//
// Last it plans every catalogued statement on the catalog's database, with the blocks of
// embeddings that planning fetched held under meaningCatalogEmbeddingsBound, and writes the
// catalog, which it reads back and holds to the shape the recipe reads, its database identity
// equal to that database's and its bound SearchStatementBound. With DISPATCH_MEANING_CATALOG_OUT
// set, the catalog's database is the one DISPATCH_MEANING_CATALOG_DATABASE_URL names (the file's
// own comment above gives the run).
func TestTheMeaningCatalogTiesEveryMeaningStatementToItsLiveQueryID(t *testing.T) {
	t.Parallel()
	run := meaningCatalogRunOf(t)
	ctx := context.Background()
	f := newMeaningCatalogFixture(t)
	bound := meaningCatalogBound(t, f.checks)

	shapes := f.runShapes(t)
	issueKey := ""
	{
		created := f.send(t, f.handler, "live setup", http.MethodPost, "/api/v1/issues", map[string]any{
			"project": meaningCatalogProject, "title": "Quokka ledger reconciliation held", "spec": "The quokka ledger closes late.", "force": true,
		}, http.StatusCreated)
		issueKey = decodeBody[model.Issue](t, created).Key
	}
	awaitQuietDatabase(t, f.traced, true)
	f.readLive(t, issueKey)

	// Every transaction recorded, sorted into the catalog's statements and the control's.
	settings := meaningCatalogSettings(bound)
	keywordSettings := "; " + strings.Join(searchKeywordScan, "; ")
	statements := map[string][]string{}
	kept := map[string]bool{}
	byShape := map[string][]meaningCatalogTransaction{}
	var keyword []meaningCatalogTransaction
	var faults []string
	for _, recorded := range f.tracer.transactions() {
		if recorded.opener == meaningCatalogKeywordOpener {
			// A keyword read the hedge cancels ends with its connection, before pgx sends its
			// rollback, so a keyword transaction may be unended; its statements still count for the
			// control.
			if len(recorded.statements) > 0 && !strings.HasSuffix(meaningCatalogOwnSettings(recorded.statements[0]), keywordSettings) {
				faults = append(faults, fmt.Sprintf("a keyword transaction for %q did not start with searchKeywordScan's settings, followed by nothing or by searchBM25ReadPlanSettings: %q", recorded.shape, recorded.statements))
			}
			byShape[recorded.shape] = append(byShape[recorded.shape], recorded)
			keyword = append(keyword, recorded)
			continue
		}
		if !recorded.ended {
			faults = append(faults, fmt.Sprintf("a meaning transaction %s opened for %q on backend %d never ended", meaningCatalogShortName(recorded.caller), recorded.shape, recorded.pid))
			continue
		}
		byShape[recorded.shape] = append(byShape[recorded.shape], recorded)
		switch {
		case recorded.shape == "":
			faults = append(faults, fmt.Sprintf("%s opened a meaning transaction outside every shape the test ran", meaningCatalogShortName(recorded.caller)))
		case !slices.Contains(meaningCatalogCallers, recorded.caller):
			faults = append(faults, fmt.Sprintf("%q: beginMeaningScan was called by %s, which the catalog does not name", recorded.shape, recorded.caller))
		case len(recorded.statements) == 0 || meaningCatalogOwnSettings(recorded.statements[0]) != settings:
			faults = append(faults, fmt.Sprintf("%q: a transaction beginMeaningScan opened did not start with searchMeaningScan's settings under the %v bound, %q, followed by nothing or by searchBM25ReadPlanSettings: %q", recorded.shape, bound, settings, recorded.statements))
		}
		function := meaningCatalogShortName(recorded.caller)
		catalogued := 0
		for _, statement := range recorded.statements[min(1, len(recorded.statements)):] {
			if !meaningCatalogKept(statement) {
				continue
			}
			catalogued++
			if !slices.Contains(statements[function], statement) {
				statements[function] = append(statements[function], statement)
			}
			kept[statement] = true
		}
		if catalogued == 0 {
			faults = append(faults, fmt.Sprintf("%q: a transaction %s opened sent no statement to catalogue: %q", recorded.shape, function, recorded.statements))
		}
	}
	for _, shape := range shapes {
		var callers []string
		meaning := 0
		keywordScans := 0
		for _, recorded := range byShape[shape.name] {
			if recorded.opener == meaningCatalogKeywordOpener {
				keywordScans++
				continue
			}
			meaning++
			if name := meaningCatalogShortName(recorded.caller); !slices.Contains(callers, name) {
				callers = append(callers, name)
			}
		}
		slices.Sort(callers)
		want := slices.Sorted(slices.Values(shape.want))
		if !slices.Equal(callers, want) || meaning != shape.transactions || (shape.keyword && keywordScans == 0) {
			faults = append(faults, fmt.Sprintf("%q opened %d meaning transactions by %v and %d keyword ones, want %d by %v%s",
				shape.name, meaning, callers, keywordScans, shape.transactions, want, map[bool]string{true: " and a keyword one"}[shape.keyword]))
		}
	}
	if len(keyword) == 0 {
		faults = append(faults, "no keyword transaction was recorded, so the negative control controls nothing")
	}
	if len(faults) > 0 {
		t.Fatalf("the transactions recorded do not make a catalog:\n%s", strings.Join(faults, "\n"))
	}

	// The query id of each text on the test's own database, which every live reading was of.
	texts := slices.Sorted(maps.Keys(kept))
	var keywordTexts []string
	for _, recorded := range keyword {
		for _, statement := range recorded.statements[min(1, len(recorded.statements)):] {
			if kept[statement] {
				t.Fatalf("the keyword statement of %q is catalogued:\n%s", recorded.shape, statement)
			}
			// The reset of the bm25 read's plan settings is a statement no plan answers, so the
			// negative control, which plans each keyword text, plans its read and not the reset.
			if meaningCatalogBM25Reset(statement) {
				continue
			}
			if !slices.Contains(keywordTexts, statement) {
				keywordTexts = append(keywordTexts, statement)
			}
		}
	}
	if len(keywordTexts) == 0 {
		t.Fatalf("no keyword transaction sent a statement past its settings, so the negative control controls nothing")
	}
	scratch, err := f.raw.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take a connection of the test's database: %v", err)
	}
	defer scratch.Release()
	own := planMeaningStatements(t, scratch.Conn(), append(slices.Clone(texts), keywordTexts...), "the test's database")
	observed := map[string]bool{}
	for _, reading := range f.live {
		want := own.ids[reading.text]
		switch {
		case reading.state != "active":
			t.Fatalf("%s: backend %d waited in state %q, want active", reading.shape, reading.pid, reading.state)
		case !strings.HasPrefix(reading.text, reading.query):
			t.Fatalf("%s: backend %d's pg_stat_activity.query is not the statement it had in flight:\n%s", reading.shape, reading.pid, reading.query)
		case reading.queryID == nil:
			t.Fatalf("%s: backend %d's pg_stat_activity.query_id is empty while its statement runs, so no sample can tie it", reading.shape, reading.pid)
		case *reading.queryID != want:
			t.Fatalf("%s: %s's statement runs under query id %d, but EXPLAIN gives its text %d", reading.shape, meaningCatalogShortName(reading.caller), *reading.queryID, want)
		}
		observed[reading.text] = true
		fmt.Printf("meaning-catalog: live: %s: %s query_id=%d, as EXPLAIN gives it, on backend %d while it ran\n",
			reading.shape, meaningCatalogShortName(reading.caller), *reading.queryID, reading.pid)
	}
	for _, text := range texts {
		if !observed[text] {
			t.Fatalf("no catalogued statement of this text was read while it ran, so its query id is unproven:\n%s", text)
		}
	}
	catalogued := map[int64]bool{}
	for _, text := range texts {
		catalogued[own.ids[text]] = true
	}
	for _, text := range keywordTexts {
		if catalogued[own.ids[text]] {
			t.Fatalf("a keyword statement shares query id %d with a catalogued one:\n%s", own.ids[text], text)
		}
		fmt.Printf("meaning-catalog: control: keyword statement query_id=%d, in no entry\n", own.ids[text])
	}

	// The catalog, of the run's database where the generator names one and of the test's own
	// otherwise.
	target := scratch.Conn()
	plan := own
	path := filepath.Join(t.TempDir(), "meaning-catalog.json")
	commit, binary, generator := strings.Repeat("0", 40), strings.Repeat("0", 64), "meaning catalog test (not a run's catalog)"
	if run.out != "" {
		connection, err := pgx.Connect(ctx, run.databaseURL)
		if err != nil {
			t.Fatalf("connect to %s's database: %v", meaningCatalogDatabaseEnv, err)
		}
		defer func() { _ = connection.Close(context.WithoutCancel(ctx)) }()
		target = connection
		plan = planMeaningStatements(t, target, texts, "the catalog's database")
		path, commit, binary, generator = run.out, run.commit, run.binarySHA256, run.generator
	}
	database := meaningCatalogDatabaseOf(t, target)
	entries := meaningCatalogEntries(t, statements, plan)
	if again := meaningCatalogBound(t, f.checks); again != bound {
		t.Fatalf("beginMeaningScan's bound moved from %v to %v while the test ran", bound, again)
	}
	writeMeaningCatalog(t, path, meaningCatalog{
		Commit: commit, BinarySHA256: binary, Generator: generator, Database: database,
		MeaningStatementBoundMS: bound.Milliseconds(), Entries: entries,
	})
	written := readMeaningCatalog(t, path)
	var name, oid, system string
	if err := target.QueryRow(ctx, `select current_database()::text`).Scan(&name); err != nil {
		t.Fatalf("read the catalog's database name: %v", err)
	}
	if err := target.QueryRow(ctx, `select oid::text from pg_database where datname = $1`, written.Database.Name).Scan(&oid); err != nil {
		t.Fatalf("read the oid of the catalog's database %q: %v", written.Database.Name, err)
	}
	if err := target.QueryRow(ctx, `select system_identifier::text from pg_control_system()`).Scan(&system); err != nil {
		t.Fatalf("read the catalog's cluster's system identifier: %v", err)
	}
	if got := (meaningCatalogDatabase{Name: name, OID: oid, SystemIdentifier: system}); written.Database != got || oid == "0" || system == "0" {
		t.Fatalf("the catalog names database %+v, but the database it was planned on is %+v", written.Database, got)
	}
	if !slices.Equal(written.Entries, entries) {
		t.Fatalf("the catalog read back holds other entries than were written")
	}
	if written.MeaningStatementBoundMS != SearchStatementBound.Milliseconds() {
		t.Fatalf("the catalog's meaning_statement_bound_ms is %d, want SearchStatementBound, %d", written.MeaningStatementBoundMS, SearchStatementBound.Milliseconds())
	}

	for _, shape := range shapes {
		var ids []string
		for _, recorded := range byShape[shape.name] {
			if recorded.opener != meaningCatalogOpener {
				continue
			}
			for _, statement := range recorded.statements[1:] {
				if entry := meaningCatalogShortName(recorded.caller) + "=" + strconv.FormatInt(plan.ids[statement], 10); kept[statement] && !slices.Contains(ids, entry) {
					ids = append(ids, entry)
				}
			}
		}
		fmt.Printf("meaning-catalog: shape: %s [%s]: %s\n", shape.name, shape.source, strings.Join(ids, " "))
	}
	counts := map[string]int{}
	for _, entry := range written.Entries {
		counts[entry.Function]++
		fmt.Printf("meaning-catalog: entry: function=%s query_id=%s text_sha256=%s bytes=%d\n", entry.Function, entry.QueryID, entry.TextSHA256, len(entry.Text))
	}
	fmt.Printf("meaning-catalog: database: name=%s oid=%s system_identifier=%s\n", written.Database.Name, written.Database.OID, written.Database.SystemIdentifier)
	fmt.Printf("meaning-catalog: meaning_statement_bound_ms=%d: searchBounds of a search of the present, SearchStatementBound, which every catalogued transaction's settings set\n",
		written.MeaningStatementBoundMS)
	fmt.Printf("meaning-catalog: planning on the catalog's database: %d statements fetched %d blocks of embeddings and its indexes (%d hit, %d read) of the %d they hold; %d shared buffers hit and %d read in all\n",
		len(plan.ids), plan.embeddingsFetched, plan.embeddingsHit, plan.embeddingsFetched-plan.embeddingsHit, plan.embeddingsBlocks, plan.planningHit, plan.planningRead)
	fmt.Printf("meaning-catalog: wrote %s: %d entries (%s %d, %s %d, %s %d)\n", path, len(written.Entries),
		meaningCatalogSearch, counts[meaningCatalogSearch], meaningCatalogRelated, counts[meaningCatalogRelated], meaningCatalogOthers, counts[meaningCatalogOthers])
}
