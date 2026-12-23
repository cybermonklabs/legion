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
	"go/ast"
	"go/parser"
	"go/token"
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

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The meaning-scan catalog: every statement sent in a transaction that a search by meaning opens,
// whichever caller asks for it, each with the query id Postgres gives it, so that a reader of
// pg_stat_activity samples can tell which samples belong to such a transaction, and the
// statement bound its meaning statement runs under. Those transactions are the one beginMeaningRead
// opens for runMeaningSearch, or beginMeaningScan for relatedMeaningSearch or relatedOtherProjects,
// with its bm25 read, its meaning statement and a cancel after its bound, and the keyword fallback
// transaction runKeywordSearch opens for the same search, after the meaning statement's bound
// (runMeaningSearchWithFallback) or beside it (runHedgedMeaningSearch). An entry names the
// statement's kind, bm25-read, meaning, fallback or other (settings, savepoints, the fill's
// progress read and the read of the caller's projects), whether the keyword-only search sends
// the same query id (keyword_only_shared), whether any transaction outside that exclusion may
// send it (outside_exclusion_shared), and how the generator established that (sharing_evidence).
// The rule the catalog follows: a sampled query id ties a transaction to a search by meaning
// alone only where no transaction outside that exclusion sends the statement, so only an entry
// not shared outside the exclusion ties one, and only a meaning statement can be one, shown from
// the tested commit's code; where that evidence is missing, the entry is marked shared. The
// transaction recipe's analysis reads it (packages/envoy/scripts/short-transactions.ts,
// --meaning-catalog).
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
// read. A setting or a savepoint has no plan to EXPLAIN, so its query_id is null: no query id
// read on another database stands for the run's.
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
	// meaningCatalogSavepoint is the SQL of the savepoint embeddingProjectKeysFilled opens on a
	// meaning transaction for its read, and of its two ends (endEmbeddingProjectKeysFilledRead).
	meaningCatalogSavepoint = map[string]bool{
		embeddingProjectKeysFilledSavepoint: true,
		embeddingProjectKeysFilledUndo:      true,
		embeddingProjectKeysFilledRelease:   true,
	}
)

// The functions the catalog is about, by the names the runtime gives them: read from the methods
// themselves, so a rename breaks the build here rather than leaving a name that matches no frame.
// Every scan opens its transaction through beginSearchScan, so a transaction is told apart by the
// frame that called it: beginMeaningRead for a search's meaning transaction, beginMeaningScan for
// a related-item check's, and runKeywordSearch, the one function that opens a keyword transaction,
// for a keyword one, which is a search by meaning's keyword fallback where
// runMeaningSearchWithFallback or runHedgedMeaningSearch called it.
var (
	meaningCatalogSearchOpener  = meaningCatalogFuncName((*server).beginMeaningRead)
	meaningCatalogCheckOpener   = meaningCatalogFuncName((*server).beginMeaningScan)
	meaningCatalogKeywordOpener = meaningCatalogFuncName((*server).runKeywordSearch)
	meaningCatalogFallback      = meaningCatalogFuncName((*server).runMeaningSearchWithFallback)
	meaningCatalogHedge         = meaningCatalogFuncName((*server).runHedgedMeaningSearch)
	meaningCatalogCallers       = []string{
		meaningCatalogFuncName((*server).runMeaningSearch),
		meaningCatalogFuncName((*server).relatedMeaningSearch),
		meaningCatalogFuncName((*server).relatedOtherProjects),
	}
	meaningCatalogSearch  = meaningCatalogShortName(meaningCatalogCallers[0])
	meaningCatalogRelated = meaningCatalogShortName(meaningCatalogCallers[1])
	meaningCatalogOthers  = meaningCatalogShortName(meaningCatalogCallers[2])
)

// meaningCatalogOpenerFor is the function that opens the transactions of function, a caller the
// catalog names or, where fallback is true, the keyword fallback's: beginMeaningRead for a search's
// meaning transaction, beginMeaningScan for a related-item check's, runKeywordSearch for the
// fallback's.
func meaningCatalogOpenerFor(function string, fallback bool) string {
	switch {
	case fallback:
		return meaningCatalogKeywordOpener
	case function == meaningCatalogSearch:
		return meaningCatalogSearchOpener
	default:
		return meaningCatalogCheckOpener
	}
}

func meaningCatalogFuncName(method any) string {
	return runtime.FuncForPC(reflect.ValueOf(method).Pointer()).Name()
}

// meaningCatalogShortName is a method's name without its package and receiver, as the catalog's
// function and opened_by fields hold it.
func meaningCatalogShortName(function string) string {
	return function[strings.LastIndex(function, ".")+1:]
}

// meaningCatalogSettings is the statement beginSearchScan sends first on a meaning transaction
// opened under bound for a search of the present or a related-item check: searchMeaningScan's
// settings after the bounds (searchScanSettings), joined into one Exec as beginSearchScan joins
// them. For a search of the present, beginMeaningRead appends the walk's and the bm25 read's
// settings to them in that same Exec (meaningCatalogOwnSettings takes them off). It is what a
// transaction of the catalog is recognised by, beside the frames that opened it, and what says
// the bound its meaning statement ran under: readBM25 gives the meaning statement what the read
// left of it.
func meaningCatalogSettings(bound time.Duration) string {
	return strings.Join(searchScanSettings(searchMeaningScan, bound), "; ")
}

// meaningCatalogOwnSettings is first, the statement a scan's transaction starts with, less the
// settings a search of the present adds where they end it: the walk's settings
// (searchMeaningWalkScan), which beginMeaningRead appends, then searchBM25ReadPlanSettings, then
// searchCountWorkMem for a search that names a project or several, then the read's bound
// (searchBM25ReadBound) where the scan's own bound is longer, which searchReadScan appends. No
// other transaction carries them. Where anything else follows the scan's settings, first comes
// back whole, and so matches no scan's settings.
func meaningCatalogOwnSettings(first string) string {
	first = strings.TrimSuffix(first, "; "+(&server{}).searchBM25ReadBound())
	first = strings.TrimSuffix(strings.TrimSuffix(first, "; "+searchCountWorkMem), "; "+searchBM25ReadPlanSettings)
	return strings.TrimSuffix(first, "; "+strings.Join(searchMeaningWalkScan, "; "))
}

// meaningCatalogBound is the statement bound a meaning transaction of a search of the present
// opens under on s, read from the code that gives it to beginMeaningRead and beginMeaningScan:
// searchBounds for a context with no cut, which is also the context of every related-item check.
// It fails unless that bound is SearchStatementBound, the bound every deployment runs, with no
// test's shortening of s's bound in force (endSearchStatementsAt), so the catalog never records a
// bound a test set.
func meaningCatalogBound(t *testing.T, s *server) time.Duration {
	t.Helper()
	bound, _ := s.searchBounds(context.Background())
	if bound != SearchStatementBound {
		t.Fatalf("searchBounds bounds a search of the present at %v, want SearchStatementBound %v: a test's bound is in force",
			bound, SearchStatementBound)
	}
	return bound
}

// meaningCatalogUtility reports whether statement is one EXPLAIN cannot plan, so that it has no
// query id the catalog can give it on the catalog's own database: a `set local` setting, or a
// statement of the progress read's savepoint.
func meaningCatalogUtility(statement string) bool {
	return strings.HasPrefix(statement, "set local ") || meaningCatalogSavepoint[statement]
}

// meaningCatalogStatements is text, one Exec a transaction sent, as the statements Postgres runs
// of it. beginSearchScan and readBM25 join their settings with "; ", which none of them holds, and
// endEmbeddingProjectKeysFilledRead the two ends of the progress read's savepoint; a query stays
// whole, since its literals may hold that separator.
func meaningCatalogStatements(text string) []string {
	if strings.HasPrefix(text, "set local ") || text == embeddingProjectKeysFilledUndo+"; "+embeddingProjectKeysFilledRelease {
		return strings.Split(text, "; ")
	}
	return []string{text}
}

// meaningCatalogMeaning reports whether statement, sent on a meaning transaction, is its meaning
// statement: neither a setting, a savepoint, a statement of the bm25 read, the read of the
// embeddings project_key fill's progress (embeddingProjectKeysFilled) nor the read of the
// projects the request's caller sees, in the transaction's own snapshot (snapshotViewerOf).
func meaningCatalogMeaning(statement string) bool {
	return !meaningCatalogUtility(statement) && !meaningCatalogBoundSetting(statement) && !meaningCatalogBM25Read(statement) &&
		statement != embeddingProjectKeysFilledQuery && statement != access.VisibleProjectsSQL
}

// meaningCatalogBoundSetting reports whether statement is a setting of the transaction's bound
// that a select makes, which EXPLAIN plans as it plans any select: the record of the end of the
// bound (searchDeadlineSetting) or what is left of it (searchStatementLeft, searchReadLeft). Every
// search transaction sends them, keyword ones too.
func meaningCatalogBoundSetting(statement string) bool {
	return statement == searchStatementLeft || statement == searchReadLeft ||
		strings.HasPrefix(statement, "select set_config('"+searchDeadlineParameter+"', ")
}

// meaningCatalogBoundOf is the statement_timeout that first, the settings a scan's transaction
// starts with, sets first (searchScanSettings): the bound on the transaction's statements, which
// only the timeout shapes shorten, and of which the meaning statement ran under what was left
// (queryWithin).
func meaningCatalogBoundOf(first string) (time.Duration, bool) {
	const prefix = "set local statement_timeout = "
	setting, _, _ := strings.Cut(first, "; ")
	ms, err := strconv.ParseInt(strings.TrimPrefix(setting, prefix), 10, 64)
	if !strings.HasPrefix(setting, prefix) || err != nil {
		return 0, false
	}
	return time.Duration(ms) * time.Millisecond, true
}

// meaningCatalogNumbers takes the numbers out of a setting for the catalog's one entry of its
// form: the timeout shapes shorten the bounds their transactions set, so the milliseconds of one
// setting differ between transactions.
var meaningCatalogNumbers = regexp.MustCompile(`[0-9]+`)

// meaningCatalogBM25Texts is every text of the bm25 read (readBM25), in its exact form on each path
// and in its capped form, for every set of kinds and each of its forms, the several-projects and
// Until ones.
var meaningCatalogBM25Texts = sync.OnceValue(func() map[string]bool {
	texts := map[string]bool{}
	for kinds := range searchStatementsByKinds {
		statements := searchKinds(kinds).statements()
		for path := range searchBM25Paths {
			for _, text := range []string{statements.bm25Read[path], statements.bm25ReadSeveral[path], statements.bm25ReadUntil[path],
				statements.bm25ReadSeveralUntil[path]} {
				texts[text] = true
			}
		}
		for _, text := range []string{statements.bm25Capped, statements.bm25CappedSeveral, statements.bm25CappedUntil, statements.bm25CappedSeveralUntil} {
			texts[text] = true
		}
	}
	return texts
})

// meaningCatalogBM25Read reports whether statement is one readBM25 sends and a query: the query's
// reading (readSearchEngine), the read's share of its projects (searchBM25PathFor) or the read
// itself. Its plan settings and their reset are settings.
func meaningCatalogBM25Read(statement string) bool {
	return statement == searchEngineReadingSQL || statement == searchBM25ProjectShares || meaningCatalogBM25Texts()[statement]
}

// meaningCatalogSources is each meaning statement the server builds, by its text, with the names
// of the package-level values, or the searchStatements and relatedStatements fields, it is read
// from. The related-item check's page over its walks' rows is one text in each of its three
// meaning statements.
func meaningCatalogSources() map[string][]string {
	sources := map[string][]string{}
	add := func(text, source string) { sources[text] = append(sources[text], source) }
	for _, source := range []string{"meaningEvery", "meaningScoped", "meaningJoined"} {
		add(relatedMeaningQuery, source)
		add(relatedMeaningExcludingQuery, source)
	}
	add(relatedMeaningWalksQuery, "meaningEvery")
	add(relatedMeaningScopedWalksQuery, "meaningScoped")
	add(relatedMeaningJoinedWalksQuery, "meaningJoined")
	add(relatedOtherProjectsSQL, "relatedOtherProjectsSQL")
	for kinds := range searchStatementsByKinds {
		statements := searchKinds(kinds).statements()
		for source, text := range map[string]string{
			"meaningEvery": statements.meaningEvery, "meaningScoped": statements.meaningScoped,
			"meaningJoined": statements.meaningJoined, "meaningSeveral": statements.meaningSeveral,
			"meaningSeveralJoined": statements.meaningSeveralJoined, "meaningJoinedUntil": statements.meaningJoinedUntil,
			"meaningSeveralJoinedUntil": statements.meaningSeveralJoinedUntil,
		} {
			if !slices.Contains(sources[text], source) {
				add(text, source)
			}
		}
	}
	return sources
}

// meaningCatalogExclusive is the evidence for outside_exclusion_shared false, for each meaning
// text the server builds: whether every source of the text is read, in the package's non-test
// code at the tested commit, only by code that the callers of beginMeaningRead and
// beginMeaningScan alone reach. It parses that code from the package's directory: the working
// directory, where go test and Bazel run the test, or else the directory this file was built from,
// where a generator's test binary runs elsewhere. A name read anywhere else, read from a function
// nothing names, or read in a cycle leaves the text shared. A source tree it cannot read is an
// error, and the caller then marks every meaning statement shared: missing evidence is no evidence
// of exclusivity.
func meaningCatalogExclusive() (map[string]meaningCatalogSourceEvidence, error) {
	dirs := []string{"."}
	if _, file, _, ok := runtime.Caller(0); ok {
		dirs = append(dirs, filepath.Dir(file))
	}
	dir := ""
	for _, candidate := range dirs {
		if _, err := os.Stat(filepath.Join(candidate, "search.go")); err == nil {
			dir = candidate
			break
		}
	}
	if dir == "" {
		return nil, fmt.Errorf("none of %q holds the api package's source", dirs)
	}
	listed, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read the api package's source at %s: %w", dir, err)
	}
	referrers := map[string]map[string]bool{}
	refer := func(node string, root ast.Node) {
		written := map[*ast.Ident]bool{}
		ast.Inspect(root, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				for _, left := range n.Lhs {
					if selector, isSelector := left.(*ast.SelectorExpr); isSelector {
						written[selector.Sel] = true
					}
				}
			case *ast.Ident:
				if !written[n] {
					if referrers[n.Name] == nil {
						referrers[n.Name] = map[string]bool{}
					}
					referrers[n.Name][node] = true
				}
			}
			return true
		})
	}
	files := token.NewFileSet()
	parsed := 0
	for _, entry := range listed {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		source, err := parser.ParseFile(files, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", name, err)
		}
		parsed++
		for _, decl := range source.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if decl.Body != nil {
					refer(decl.Name.Name, decl.Body)
				}
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					if value, isValue := spec.(*ast.ValueSpec); isValue {
						for _, name := range value.Names {
							for _, expression := range value.Values {
								refer(name.Name, expression)
							}
						}
					}
				}
			}
		}
	}
	if parsed == 0 || referrers["beginMeaningRead"] == nil || referrers["beginMeaningScan"] == nil {
		return nil, fmt.Errorf("%s holds no api package source that calls beginMeaningRead and beginMeaningScan", dir)
	}
	roots := map[string]bool{}
	for _, caller := range meaningCatalogCallers {
		roots[meaningCatalogShortName(caller)] = true
	}
	var contained func(name string, visiting map[string]bool) bool
	contained = func(name string, visiting map[string]bool) bool {
		if roots[name] {
			return true
		}
		if visiting[name] || len(referrers[name]) == 0 {
			return false
		}
		visiting[name] = true
		defer delete(visiting, name)
		for referrer := range referrers[name] {
			if !contained(referrer, visiting) {
				return false
			}
		}
		return true
	}
	// The walk's own control: runSearch reads the query's reading for every search, keyword-only
	// ones too, so a walk that calls its text exclusive proves nothing of any other.
	if contained("searchEngineReadingSQL", map[string]bool{}) {
		return nil, errors.New("the reference walk calls searchEngineReadingSQL, which every search reads, read only inside the exclusion")
	}
	callers := make([]string, 0, len(meaningCatalogCallers))
	for _, caller := range meaningCatalogCallers {
		callers = append(callers, meaningCatalogShortName(caller))
	}
	evidence := map[string]meaningCatalogSourceEvidence{}
	for text, sources := range meaningCatalogSources() {
		found := meaningCatalogSourceEvidence{exclusive: true, note: fmt.Sprintf(
			"the tested commit's api source reads %s only in code that only %s reach",
			strings.Join(sources, ", "), strings.Join(callers, ", "))}
		for _, source := range sources {
			if !contained(source, map[string]bool{}) {
				found = meaningCatalogSourceEvidence{note: fmt.Sprintf(
					"the tested commit's api source reads %s in code that not only %s reach", source, strings.Join(callers, ", "))}
				break
			}
		}
		evidence[text] = found
	}
	return evidence, nil
}

// meaningCatalogSourceEvidence is what meaningCatalogExclusive found of one meaning text: whether
// only the callers of beginMeaningRead and beginMeaningScan read its sources, and the sentence that
// says so.
type meaningCatalogSourceEvidence struct {
	exclusive bool
	note      string
}

// meaningCatalogShapeKey marks the context of each request or check the test runs with the name
// of its shape, which the tracer reads from the context of the statements it sends.
type meaningCatalogShapeKey struct{}

func withMeaningCatalogShape(ctx context.Context, shape string) context.Context {
	return context.WithValue(ctx, meaningCatalogShapeKey{}, shape)
}

// meaningCatalogTransaction is one transaction beginMeaningRead, beginMeaningScan or
// runKeywordSearch opened on a traced connection: the frame that opened it, the frame that called
// that one, the shape whose context it ran on, and every statement sent on it after its begin, in
// order.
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
// beginMeaningRead, beginMeaningScan or runKeywordSearch, it records the transaction and each
// statement sent on it, alone or in the pipeline of what is left of its bound (TraceBatchStart),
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

// TraceBatchStart records a batch's statements on the transaction its connection has open where
// the batch begins with the statement that transaction sent last: the setting of what is left of
// the transaction's bound, which queryWithin sends alone and then again in the pipeline of the
// statement it bounds, the batch's last, which is then in flight. Any other batch it leaves out:
// the capped count's (countBM25) is no meaning statement, and the keyword-only control's form of
// it, which counts the read's own candidates, no search by meaning sends.
func (r *meaningCatalogTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	open, queued := r.open[conn], data.Batch.QueuedQueries
	if open == nil || len(open.statements) == 0 || queued[0].SQL != open.statements[len(open.statements)-1] {
		return ctx
	}
	for _, statement := range queued {
		open.statements = append(open.statements, statement.SQL)
	}
	r.inflight[conn] = queued[len(queued)-1].SQL
	return ctx
}

func (r *meaningCatalogTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r *meaningCatalogTracer) TraceBatchEnd(_ context.Context, conn *pgx.Conn, _ pgx.TraceBatchEndData) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.inflight, conn)
}

// meaningCatalogOpenerOf reads the calling goroutine's frames for the function that opens the
// transaction a begin starts: beginMeaningRead, beginMeaningScan or runKeywordSearch, the first of
// them out from the begin, and the frame that called it. A hedged search runs its keyword read in a
// goroutine of a closure of runHedgedMeaningSearch, which is named its caller. Both are empty for
// any other transaction.
func meaningCatalogOpenerOf() (opener, caller string) {
	pcs := make([]uintptr, 512)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)])
	for {
		frame, more := frames.Next()
		if opener != "" {
			if opener == meaningCatalogKeywordOpener && strings.HasPrefix(frame.Function, meaningCatalogHedge+".") {
				return opener, meaningCatalogHedge
			}
			return opener, frame.Function
		}
		if frame.Function == meaningCatalogSearchOpener || frame.Function == meaningCatalogCheckOpener || frame.Function == meaningCatalogKeywordOpener {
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
		if flying && open.opener != meaningCatalogKeywordOpener && open.shape == shape {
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
	// searchServers are the servers handler and hedged serve, whose statement bound the meaning
	// timeouts shorten (endSearchStatementsAt).
	searchServers []*server
	// checks runs the related-item check directly, with the shared wait's bound on its meaning
	// stage and its wait for the cross-project leg, as the servers' checks run.
	checks *server
	// heldIndex is the smallest index of embeddings: holding it ACCESS EXCLUSIVE (REINDEX) stops
	// a meaning statement in its planning, after Postgres has given its backend the statement's
	// query id, without stopping its parse or any statement that does not plan on embeddings.
	heldIndex string
	// pageIndex is the smallest index of document_search_chunks, which the related-item check's
	// page over its walks' rows plans on and its walks do not: the walks keep every index of
	// embeddings locked to their transaction's end, so heldIndex never stops the page.
	pageIndex string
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
	handler, _, deps, served := newRegisteredTestServer(t, testServerOptions{store: traced, embedder: embedder, relatedBound: bound})
	hedged, _, _, hedgedServed := newRegisteredTestServer(t, testServerOptions{
		store: traced, embedder: embedder, relatedBound: bound, searchHedgeAfter: time.Millisecond,
	})
	f := &meaningCatalogFixture{
		raw: raw, traced: traced, tracer: tracer, handler: handler, hedged: hedged,
		searchServers: []*server{served, hedgedServed},
		checks:        directServer(deps).withRelatedBound(bound),
	}
	if err := raw.Pool.QueryRow(context.Background(), `
		select i.indexrelid::regclass::text from pg_index i
		 where i.indrelid = 'embeddings'::regclass
		 order by pg_relation_size(i.indexrelid), i.indexrelid limit 1`).Scan(&f.heldIndex); err != nil {
		t.Fatalf("read the smallest index of embeddings: %v", err)
	}
	if err := raw.Pool.QueryRow(context.Background(), `
		select i.indexrelid::regclass::text from pg_index i
		 where i.indrelid = 'document_search_chunks'::regclass
		 order by pg_relation_size(i.indexrelid), i.indexrelid limit 1`).Scan(&f.pageIndex); err != nil {
		t.Fatalf("read the smallest index of document_search_chunks: %v", err)
	}
	createSuggestionProject(t, handler, meaningCatalogProject)
	// A keyword hit for the search load's word, so that a keyword fallback of that search answers
	// its hits, marked meaning_timeout, rather than the 503 a fallback that finds nothing answers.
	f.send(t, handler, "search fixture", http.MethodPost, "/api/v1/issues", map[string]any{
		"project": meaningCatalogProject, "title": "zyzzyva", "spec": "A catalog keyword hit.", "force": true,
	}, http.StatusCreated)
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

// meaningCatalogShape is one request shape that reaches a caller of beginMeaningRead or
// beginMeaningScan, or for the negative control one that reaches only runKeywordSearch, and where
// it comes from.
type meaningCatalogShape struct {
	name   string
	source string
	// want is the callers whose transactions the shape opens, and transactions how many meaning
	// transactions it opens in all.
	want         []string
	transactions int
	// keyword says the shape must open a keyword transaction (runKeywordSearch). fallback says its
	// meaning statement runs past its bound, so the search's keyword fallback must run.
	keyword  bool
	fallback bool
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
// under both answers of the embeddings project_key fill, then the search load's shapes, plain and
// hedged, whose meaning statement its bound ends, and answers the shapes it ran.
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
			name:   "search q=<two words>&limit=20",
			source: "the same load with a query of two words, which no item matches as typed: runSearch runs the query as typed, in one transaction",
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
	if !t.Run("meaning timeouts", func(t *testing.T) {
		// The bound is shortened so the held meaning statement, not its planning speed, ends at it,
		// and it is 2 s so the bm25 read before the meaning statement fits in it
		// (endSearchStatementsAt says why); the subtest's cleanup gives the bound back.
		for _, served := range f.searchServers {
			endSearchStatementsAt(t, served, 2*time.Second)
		}
		release := holdMeaningStatements(t, f.raw)
		defer release()
		for _, deployment := range []struct {
			name    string
			handler http.Handler
		}{{"plain", f.handler}, {"hedged", f.hedged}} {
			// The keyword fallback broadens a query of two words to either word, so both find the
			// fixture's keyword hit and answer it marked meaning_timeout.
			for _, words := range []struct{ name, query string }{{"one word", query}, {"two words", unmatched}} {
				shape := meaningCatalogShape{
					name:   fmt.Sprintf("search q=<%s>&limit=20 after its meaning budget (%s)", words.name, deployment.name),
					source: "the recipe's search load after a meaning timeout: runMeaningSearchWithFallback or runHedgedMeaningSearch calls runKeywordSearch",
					want:   []string{meaningCatalogSearch}, transactions: 1, keyword: true, fallback: true,
				}
				answer := f.send(t, deployment.handler, shape.name, http.MethodGet, meaningCatalogSearchTarget(words.query, nil), nil, http.StatusOK)
				response := decodeBody[struct {
					Degraded string `json:"degraded"`
				}](t, answer)
				if response.Degraded != "meaning_timeout" {
					t.Fatalf("%s answered degraded=%q, want meaning_timeout", shape.name, response.Degraded)
				}
				shapes = append(shapes, shape)
			}
		}
	}) {
		t.FailNow()
	}
	return shapes
}

// meaningCatalogLiveCase is one run the live reading holds while each of its meaning statements
// waits in its planning: want statements behind the held index of embeddings, then pages behind
// the held index of document_search_chunks, and, where keyword is set, a keyword transaction of
// the same run ended meanwhile.
type meaningCatalogLiveCase struct {
	name    string
	want    int
	pages   int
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
			if suggestions := f.checks.relatedCheck(withHeldViewer(ctx, everyProjectViewer), input); suggestions.Search != relatedMeaningAndKeywords {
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
			{name: "check leaving its issue out, " + state, want: 1, pages: 1,
				run: check(relatedInput{project: meaningCatalogProject, text: title + "\n" + text, title: title, source: source})},
			{name: "question leaving its issue out, " + state, want: 2, pages: 1,
				run: check(relatedInput{project: meaningCatalogProject, text: text, title: text, source: source, question: true})},
			{name: "check leaving nothing out, " + state, want: 1, pages: 1,
				run: check(relatedInput{project: meaningCatalogProject, text: title + "\n" + text, title: title})},
			{name: "question leaving nothing out, " + state, want: 2, pages: 1,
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
// statement's query id between the two, so the row shows the id the statement runs under. Where
// live has pages, once those statements have queued it holds the smallest index of
// document_search_chunks too, in a second transaction, lets the first index go, and reads the
// statements that queue behind the second hold, the related-item check's pages over its walks'
// rows. Not sooner: the check's probe of its words reads that table before its walks start. It
// then lets the index go and waits for the run's answer. A run that answers before its statements
// have queued fails the case with its answer at once: it sent none to queue, and the wait would
// otherwise last to the binary's deadline.
func (f *meaningCatalogFixture) observe(t *testing.T, live meaningCatalogLiveCase) {
	t.Helper()
	ctx := context.Background()
	shape := "live: " + live.name
	hold := func(index string) pgx.Tx {
		holder, err := f.raw.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("%s: begin the hold of %s: %v", shape, index, err)
		}
		if _, err := holder.Exec(ctx, "reindex index "+index); err != nil {
			_ = holder.Rollback(context.WithoutCancel(ctx))
			t.Fatalf("%s: hold %s: %v", shape, index, err)
		}
		return holder
	}
	holder := hold(f.heldIndex)
	defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
	answered := make(chan error, 1)
	go func() { answered <- live.run(withMeaningCatalogShape(ctx, shape)) }()
	// A check's walks and its page run on one backend, so a reading is a backend's statement.
	type statement struct {
		pid  uint32
		text string
	}
	seen := map[statement]meaningCatalogLive{}
	queue := func(behind pgx.Tx, index string, want int, done func() bool) {
		testwait.Until(t, fmt.Sprintf("%s: %d meaning statements in all to queue behind the held index %s (how many had)", shape, want, index), func() (int, bool) {
			select {
			case err := <-answered:
				t.Fatalf("%s: the run answered before %d meaning statements queued behind %s (%d had): %v", shape, want, index, len(seen), err)
			default:
			}
			for _, flight := range f.tracer.inflightOf(shape) {
				key := statement{flight.pid, flight.text}
				if _, read := seen[key]; read || !meaningCatalogMeaning(flight.text) {
					continue
				}
				queued, err := storetest.QueuedBehind(ctx, behind, flight.pid)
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
				seen[key] = reading
			}
			return len(seen), len(seen) >= want && done()
		})
	}
	letGo := func(holder pgx.Tx, index string) {
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("%s: let %s go: %v", shape, index, err)
		}
	}
	queue(holder, f.heldIndex, live.want, func() bool { return !live.keyword || f.tracer.endedKeywordScan(shape) })
	if live.pages > 0 {
		pager := hold(f.pageIndex)
		defer func() { _ = pager.Rollback(context.WithoutCancel(ctx)) }()
		letGo(holder, f.heldIndex)
		queue(pager, f.pageIndex, live.want+live.pages, func() bool { return true })
		letGo(pager, f.pageIndex)
	} else {
		letGo(holder, f.heldIndex)
	}
	if err := testwait.Receive(t, shape+" to answer once the index was let go", answered); err != nil {
		t.Fatalf("%s: %v", shape, err)
	}
	if len(seen) != live.want+live.pages {
		t.Fatalf("%s: %d meaning statements queued behind the held indexes, want %d", shape, len(seen), live.want+live.pages)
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
		if meaningCatalogUtility(text) {
			continue
		}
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
// MeaningStatementBoundMS is the statement_timeout, in milliseconds, under which a deployment's
// meaning transactions run their meaning statement: the bound searchBounds gives the meaning
// transaction of a search of the present and of a related-item check (meaningCatalogBound). Every
// catalogued meaning transaction's settings set it, but those of the timeout shapes, which a test's
// shorter bound ends and which send the same texts.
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

// meaningCatalogEntry is one statement a search by meaning sends, by the function whose
// transaction sends it: a caller of beginMeaningRead or beginMeaningScan, or for the keyword
// fallback the search's runMeaningSearchWithFallback or runHedgedMeaningSearch, whose transaction
// runKeywordSearch opens. Statement is one of meaningCatalogKinds. QueryID is its query id on the catalog's
// database as decimal text, and null for a `set local` setting or a savepoint, which EXPLAIN cannot plan.
// KeywordOnlyShared says the keyword-only negative control sends the same query id.
// OutsideExclusionShared says a transaction outside the exclusion of a search by meaning may send
// it, so a sample of it ties no transaction alone: true for every statement but a meaning
// statement that the keyword-only control does not send and whose every source only callers of
// beginMeaningRead and beginMeaningScan read at the tested commit (meaningCatalogExclusive), and
// true wherever that evidence is missing. SharingEvidence says how OutsideExclusionShared was
// established.
type meaningCatalogEntry struct {
	Function               string  `json:"function"`
	OpenedBy               string  `json:"opened_by"`
	QueryID                *string `json:"query_id"`
	TextSHA256             string  `json:"text_sha256"`
	Text                   string  `json:"text"`
	Statement              string  `json:"statement"`
	KeywordOnlyShared      bool    `json:"keyword_only_shared"`
	OutsideExclusionShared bool    `json:"outside_exclusion_shared"`
	SharingEvidence        string  `json:"sharing_evidence"`
}

// meaningCatalogKinds is each statement kind an entry names: a statement of the bm25 read, the
// meaning statement, a statement of the keyword fallback, and every other statement (settings,
// savepoints, the fill's progress read and a meaning transaction's read of the caller's projects).
var meaningCatalogKinds = []string{"bm25-read", "meaning", "fallback", "other"}

// meaningCatalogEntryFields is each field of an entry, each of which an entry read back must name.
var meaningCatalogEntryFields = []string{
	"function", "opened_by", "query_id", "text_sha256", "text", "statement", "keyword_only_shared", "outside_exclusion_shared",
	"sharing_evidence",
}

// meaningCatalogKeywordOnlyEvidence is the sharing evidence of a query id the keyword-only
// control sent.
const meaningCatalogKeywordOnlyEvidence = "the keywords_only=true search sent this query_id"

// meaningCatalogFallsBack reports whether function, as an entry names it, is the keyword fallback
// of a search by meaning, whose transaction runKeywordSearch opens.
func meaningCatalogFallsBack(function string) bool {
	return function == meaningCatalogShortName(meaningCatalogFallback) || function == meaningCatalogShortName(meaningCatalogHedge)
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

// meaningCatalogEntries is one entry for each function's statement, with its query id from plan,
// sorted by function and then by query id as a number, the settings and savepoints first by text.
// An entry with a query id is unique by (function, query id); one without is unique by
// (function, text less its numbers), keeping the first text in byte order. keywordTexts are the
// keyword-only control's statements, and evidence is meaningCatalogExclusive's, or missing, the
// error that kept it from being read.
func meaningCatalogEntries(
	t *testing.T, statements map[string][]string, keywordTexts []string,
	evidence map[string]meaningCatalogSourceEvidence, missing error, plan meaningCatalogPlan,
) []meaningCatalogEntry {
	t.Helper()
	keywordIDs := map[int64]bool{}
	for _, text := range keywordTexts {
		id, planned := plan.ids[text]
		if !planned {
			t.Fatalf("the keyword-only control's statement has no query id:\n%s", text)
		}
		keywordIDs[id] = true
	}
	byKey := map[[2]string]meaningCatalogEntry{}
	for function, texts := range statements {
		fallback := meaningCatalogFallsBack(function)
		opener := meaningCatalogOpenerFor(function, fallback)
		for _, text := range texts {
			sum := sha256.Sum256([]byte(text))
			entry := meaningCatalogEntry{
				Function: function, OpenedBy: meaningCatalogShortName(opener),
				TextSHA256: hex.EncodeToString(sum[:]), Text: text, Statement: "other", OutsideExclusionShared: true,
			}
			switch {
			case meaningCatalogBoundSetting(text):
				entry.SharingEvidence = "a setting of the bound on the transaction's statements, which every search transaction sends"
			case meaningCatalogUtility(text):
				entry.SharingEvidence = "a setting or a savepoint: EXPLAIN plans none, and transactions outside a search by meaning send the same ones"
			case text == embeddingProjectKeysFilledQuery:
				entry.SharingEvidence = "the background embeddings project_key fill's completion read sends the same statement"
			case meaningCatalogBM25Read(text):
				entry.Statement = "bm25-read"
				entry.SharingEvidence = "runKeywordSearch sends the same bm25 read for every keyword search"
			case fallback:
				entry.Statement = "fallback"
				entry.SharingEvidence = "runKeywordSearch's own transaction, which every keyword search opens"
			case text == access.VisibleProjectsSQL:
				entry.SharingEvidence = "the read of the projects a request's caller sees (access.Resolve), which transactions outside a search by meaning send too"
			default:
				entry.Statement = "meaning"
			}
			key := [2]string{function, "setting " + meaningCatalogNumbers.ReplaceAllString(text, "N")}
			if !meaningCatalogUtility(text) {
				id, planned := plan.ids[text]
				if !planned {
					t.Fatalf("%s's statement has no query id:\n%s", function, text)
				}
				decimal := strconv.FormatInt(id, 10)
				entry.QueryID = &decimal
				entry.KeywordOnlyShared = keywordIDs[id]
				key[1] = "query id " + decimal
			}
			source, known := evidence[text]
			switch {
			case entry.Statement != "meaning":
				if entry.KeywordOnlyShared {
					entry.SharingEvidence += "; " + meaningCatalogKeywordOnlyEvidence
				}
			case entry.KeywordOnlyShared:
				entry.SharingEvidence = meaningCatalogKeywordOnlyEvidence
			case missing != nil:
				entry.SharingEvidence = "no evidence from the tested commit's source: " + missing.Error()
			case !known:
				entry.SharingEvidence = "its text is no meaning statement the tested commit's api source builds from a known source"
			case !source.exclusive:
				entry.SharingEvidence = source.note
			default:
				entry.OutsideExclusionShared = false
				entry.SharingEvidence = "the keywords_only=true search sent no such query_id, and " + source.note
			}
			if kept, found := byKey[key]; found && kept.Text != entry.Text {
				if kept.Statement != entry.Statement || kept.OutsideExclusionShared != entry.OutsideExclusionShared {
					t.Fatalf("%s sends two texts under %s, a %s statement and a %s one, shared outside the exclusion %t and %t",
						function, key[1], kept.Statement, entry.Statement, kept.OutsideExclusionShared, entry.OutsideExclusionShared)
				}
				if entry.QueryID != nil {
					t.Logf("%s sends two texts under %s; the catalog keeps the first in byte order", function, key[1])
				}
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
	if a.QueryID == nil && b.QueryID == nil {
		return cmp.Compare(a.Text, b.Text)
	}
	if a.QueryID == nil {
		return -1
	}
	if b.QueryID == nil {
		return 1
	}
	left, _ := strconv.ParseInt(*a.QueryID, 10, 64)
	right, _ := strconv.ParseInt(*b.QueryID, 10, 64)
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
// digest its own, each entry's kind, opener and sharing consistent with its function and its
// query id, which only a setting or a savepoint lacks, the entries sorted, and an entry for every
// caller of beginMeaningRead or beginMeaningScan and for each keyword fallback.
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
	var entryFields []map[string]json.RawMessage
	if err := json.Unmarshal(named["entries"], &entryFields); err != nil {
		t.Fatalf("decode the catalog's entry fields: %v", err)
	}
	for index, entry := range catalog.Entries {
		for _, field := range meaningCatalogEntryFields {
			if _, found := entryFields[index][field]; !found {
				faults = append(faults, fmt.Sprintf("entry %d names no %s", index, field))
			}
		}
		sum := sha256.Sum256([]byte(entry.Text))
		fallback := meaningCatalogFallsBack(entry.Function)
		opener := meaningCatalogShortName(meaningCatalogOpenerFor(entry.Function, fallback))
		if entry.QueryID != nil {
			if _, err := strconv.ParseInt(*entry.QueryID, 10, 64); err != nil {
				faults = append(faults, fmt.Sprintf("entry %d's query_id %q is not an int64: %v", index, *entry.QueryID, err))
			}
		}
		switch {
		case !fallback && !slices.ContainsFunc(meaningCatalogCallers, func(caller string) bool { return meaningCatalogShortName(caller) == entry.Function }):
			faults = append(faults, fmt.Sprintf("entry %d names unknown function %q", index, entry.Function))
		case entry.OpenedBy != opener:
			faults = append(faults, fmt.Sprintf("entry %d is opened_by %q, want %q", index, entry.OpenedBy, opener))
		case !slices.Contains(meaningCatalogKinds, entry.Statement):
			faults = append(faults, fmt.Sprintf("entry %d has unknown statement kind %q", index, entry.Statement))
		case (entry.Statement == "fallback") != (fallback && entry.Statement != "other" && entry.Statement != "bm25-read"):
			faults = append(faults, fmt.Sprintf("entry %d is a %s statement of %s", index, entry.Statement, entry.Function))
		case entry.QueryID == nil && (entry.Statement != "other" || !meaningCatalogUtility(entry.Text) || entry.KeywordOnlyShared):
			faults = append(faults, fmt.Sprintf("entry %d has no query id but is no setting or savepoint", index))
		case !entry.OutsideExclusionShared && (entry.Statement != "meaning" || entry.KeywordOnlyShared):
			faults = append(faults, fmt.Sprintf("entry %d, a %s statement shared with the keyword-only search %t, is not marked shared outside the exclusion",
				index, entry.Statement, entry.KeywordOnlyShared))
		case strings.TrimSpace(entry.SharingEvidence) == "":
			faults = append(faults, fmt.Sprintf("entry %d names no evidence for its sharing", index))
		case entry.Text == "" || entry.TextSHA256 != hex.EncodeToString(sum[:]):
			faults = append(faults, fmt.Sprintf("entry %d's text_sha256 %q is not its text's", index, entry.TextSHA256))
		case index > 0 && compareMeaningCatalogEntries(catalog.Entries[index-1], entry) >= 0:
			faults = append(faults, fmt.Sprintf("entry %d does not sort after the one before it", index))
		}
	}
	for _, function := range append(slices.Clone(meaningCatalogCallers), meaningCatalogFallback, meaningCatalogHedge) {
		name := meaningCatalogShortName(function)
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
		t.Fatalf("%s is unset: the generator runs the callers of beginMeaningRead and beginMeaningScan on a database of its own on the server it names", server)
	}
	if info, err := os.Stat(filepath.Dir(run.out)); err != nil || !info.IsDir() {
		t.Fatalf("%s %s: its directory is not there (%v)", meaningCatalogOutEnv, run.out, err)
	}
	return run
}

// TestTheMeaningCatalogTiesEveryMeaningStatementToItsLiveQueryID builds the catalog of the
// statements the transactions a search by meaning opens send, and proves what the catalog claims.
//
// It runs the real code of every caller of beginMeaningRead and beginMeaningScan (runMeaningSearch,
// relatedMeaningSearch, relatedOtherProjects) for each request shape that reaches one: the
// recipe's search load, of one word and of two words, plain and hedged, every
// route that runs the related-item check, each under both answers of the embeddings project_key
// fill, and the search load, plain and hedged, with its meaning statement held past a shortened
// bound, so that runMeaningSearchWithFallback and runHedgedMeaningSearch run their keyword
// fallback. A tracer on the servers' pool records each transaction whose begin beginMeaningRead's,
// beginMeaningScan's or runKeywordSearch's frame sent, by the caller in the frame above it, and
// every statement sent on it. Each meaning transaction must start with exactly the settings
// beginSearchScan sends for searchMeaningScan under its bound, SearchStatementBound outside the
// timeout shapes, followed by nothing or by the bm25 read's settings, or the test fails.
//
// It then runs each caller again while the smallest index of embeddings is held, so that every
// meaning statement waits in its planning, and reads each waiting backend's
// pg_stat_activity.query_id: each must equal the query id EXPLAIN (GENERIC_PLAN, VERBOSE) gives
// the same text, and every meaning statement's text must have been read so. The keyword-only
// search (keywords_only=true) is the sharing control: each of its query ids must be in an entry
// marked keyword_only_shared, which a search by meaning's bm25 read and keyword fallback are,
// and no meaning statement may be. Each meaning statement must also be shown sent only inside the
// exclusion (meaningCatalogExclusive), and each fallback shape's keyword statement must be
// catalogued as a fallback statement of its search.
//
// Last it plans every catalogued query on the catalog's database, with the blocks of embeddings
// that planning fetched held under meaningCatalogEmbeddingsBound, and writes the catalog, which
// it reads back and holds to the shape the recipe reads, its database identity equal to that
// database's and its bound SearchStatementBound. With DISPATCH_MEANING_CATALOG_OUT set, the
// catalog's database is the one DISPATCH_MEANING_CATALOG_DATABASE_URL names (the file's own
// comment above gives the run).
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

	keywordSettings := "; " + strings.Join(searchKeywordScan, "; ")
	statements := map[string][]string{}
	kept, meaningTexts := map[string]bool{}, map[string]bool{}
	byShape := map[string][]meaningCatalogTransaction{}
	controlShapes, fallbackShapes := map[string]bool{}, map[string]bool{}
	for _, shape := range shapes {
		controlShapes[shape.name] = shape.keyword && shape.transactions == 0
		fallbackShapes[shape.name] = shape.fallback
	}
	var keyword []meaningCatalogTransaction
	var faults []string
	for _, recorded := range f.tracer.transactions() {
		byShape[recorded.shape] = append(byShape[recorded.shape], recorded)
		isKeyword := recorded.opener == meaningCatalogKeywordOpener
		if isKeyword {
			// A keyword read the hedge cancels ends with its connection, before pgx sends its
			// rollback, so a keyword transaction may be unended or hold no statement; what it sent
			// still counts.
			if len(recorded.statements) > 0 && !strings.HasSuffix(meaningCatalogOwnSettings(recorded.statements[0]), keywordSettings) {
				faults = append(faults, fmt.Sprintf("a keyword transaction for %q did not start with searchKeywordScan's settings, followed by nothing or by searchBM25ReadPlanSettings: %q", recorded.shape, recorded.statements))
			}
			if controlShapes[recorded.shape] {
				keyword = append(keyword, recorded)
				continue
			}
			if recorded.caller != meaningCatalogFallback && recorded.caller != meaningCatalogHedge {
				faults = append(faults, fmt.Sprintf("%q: a keyword transaction has no meaning-search caller: %s", recorded.shape, recorded.caller))
			}
		} else {
			var transactionBound time.Duration
			bounded := false
			if len(recorded.statements) > 0 {
				transactionBound, bounded = meaningCatalogBoundOf(recorded.statements[0])
			}
			switch {
			case !recorded.ended:
				faults = append(faults, fmt.Sprintf("a meaning transaction %s opened for %q on backend %d never ended", meaningCatalogShortName(recorded.caller), recorded.shape, recorded.pid))
			case recorded.shape == "":
				faults = append(faults, fmt.Sprintf("%s opened a meaning transaction outside every shape the test ran", meaningCatalogShortName(recorded.caller)))
			case !slices.Contains(meaningCatalogCallers, recorded.caller):
				faults = append(faults, fmt.Sprintf("%q: %s was called by %s, which the catalog does not name", recorded.shape, meaningCatalogShortName(recorded.opener), recorded.caller))
			case recorded.opener != meaningCatalogOpenerFor(meaningCatalogShortName(recorded.caller), false):
				faults = append(faults, fmt.Sprintf("%q: %s opened its meaning transaction through %s, want %s", recorded.shape, meaningCatalogShortName(recorded.caller),
					meaningCatalogShortName(recorded.opener), meaningCatalogShortName(meaningCatalogOpenerFor(meaningCatalogShortName(recorded.caller), false))))
			case !bounded || (transactionBound != bound && !fallbackShapes[recorded.shape]):
				faults = append(faults, fmt.Sprintf("%q: a transaction %s opened set no statement_timeout of %v, the bound searchBounds gives it: %q", recorded.shape, meaningCatalogShortName(recorded.opener), bound, recorded.statements))
			case meaningCatalogOwnSettings(recorded.statements[0]) != meaningCatalogSettings(transactionBound):
				faults = append(faults, fmt.Sprintf("%q: a transaction %s opened did not start with searchMeaningScan's settings under its %v bound, %q, followed by nothing or by the bm25 read's settings: %q",
					recorded.shape, meaningCatalogShortName(recorded.opener), transactionBound, meaningCatalogSettings(transactionBound), recorded.statements))
			}
		}
		function := meaningCatalogShortName(recorded.caller)
		for _, batch := range recorded.statements {
			for _, statement := range meaningCatalogStatements(batch) {
				if !slices.Contains(statements[function], statement) {
					statements[function] = append(statements[function], statement)
				}
				kept[statement] = true
				if !isKeyword && meaningCatalogMeaning(statement) {
					meaningTexts[statement] = true
				}
			}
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
		for _, batch := range recorded.statements {
			for _, statement := range meaningCatalogStatements(batch) {
				if !meaningCatalogUtility(statement) && !slices.Contains(keywordTexts, statement) {
					keywordTexts = append(keywordTexts, statement)
				}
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
	for text := range meaningTexts {
		if !observed[text] {
			t.Fatalf("no meaning statement of this text was read while it ran, so its query id is unproven:\n%s", text)
		}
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
		plan = planMeaningStatements(t, target, append(slices.Clone(texts), keywordTexts...), "the catalog's database")
		path, commit, binary, generator = run.out, run.commit, run.binarySHA256, run.generator
	}
	database := meaningCatalogDatabaseOf(t, target)
	evidence, evidenceErr := meaningCatalogExclusive()
	if evidenceErr != nil {
		if run.out == "" {
			t.Fatalf("no evidence that a meaning statement is sent only inside the exclusion: %v", evidenceErr)
		}
		fmt.Printf("meaning-catalog: every statement is marked outside_exclusion_shared, since no evidence says otherwise: %v\n", evidenceErr)
	}
	entries := meaningCatalogEntries(t, statements, keywordTexts, evidence, evidenceErr, plan)

	// The keyword fallback of both kinds of search by meaning is catalogued as such, the
	// keyword-only control's query ids are the shared ones, and the meaning statement is the one
	// statement a sample can tie a transaction by.
	for _, function := range []string{meaningCatalogFallback, meaningCatalogHedge} {
		name := meaningCatalogShortName(function)
		if !slices.ContainsFunc(entries, func(entry meaningCatalogEntry) bool {
			return entry.Function == name && entry.Statement == "fallback" && entry.QueryID != nil
		}) {
			t.Fatalf("no fallback statement of %s was catalogued: its keyword fallback, runKeywordSearch's transaction, is missing", name)
		}
	}
	keywordIDs := map[string]bool{}
	for _, text := range keywordTexts {
		keywordIDs[strconv.FormatInt(plan.ids[text], 10)] = true
	}
	shared, kinds := map[string]bool{}, map[string]bool{}
	for _, entry := range entries {
		kinds[entry.Statement] = true
		if entry.QueryID == nil {
			continue
		}
		switch {
		case entry.KeywordOnlyShared != keywordIDs[*entry.QueryID]:
			t.Fatalf("%s's %s statement query_id=%s is keyword_only_shared %t, but the keyword-only search sends that query id %t",
				entry.Function, entry.Statement, *entry.QueryID, entry.KeywordOnlyShared, keywordIDs[*entry.QueryID])
		case entry.Statement == "meaning" && entry.KeywordOnlyShared:
			t.Fatalf("%s's meaning statement query_id=%s is one the keyword-only search sends too", entry.Function, *entry.QueryID)
		case entry.Statement == "meaning" && entry.OutsideExclusionShared && run.out == "":
			t.Fatalf("%s's meaning statement query_id=%s is marked shared outside the exclusion: %s", entry.Function, *entry.QueryID, entry.SharingEvidence)
		}
		if entry.KeywordOnlyShared {
			shared[*entry.QueryID] = true
		}
	}
	for id := range keywordIDs {
		if !shared[id] {
			t.Fatalf("the keyword-only search's query_id=%s is in no entry marked keyword_only_shared, though a search by meaning sends it too", id)
		}
	}
	for _, kind := range meaningCatalogKinds {
		if !kinds[kind] {
			t.Fatalf("no %s statement was catalogued", kind)
		}
	}
	for _, shape := range shapes {
		if !shape.fallback {
			continue
		}
		ran := false
		for _, recorded := range byShape[shape.name] {
			if recorded.opener != meaningCatalogKeywordOpener {
				continue
			}
			for _, statement := range recorded.statements {
				if meaningCatalogUtility(statement) || meaningCatalogBoundSetting(statement) || meaningCatalogBM25Read(statement) {
					continue
				}
				id := strconv.FormatInt(plan.ids[statement], 10)
				function := meaningCatalogShortName(recorded.caller)
				if !slices.ContainsFunc(entries, func(entry meaningCatalogEntry) bool {
					return entry.Function == function && entry.Statement == "fallback" && entry.QueryID != nil && *entry.QueryID == id
				}) {
					t.Fatalf("%s: the keyword fallback's statement query_id=%s is not catalogued as a fallback statement of %s", shape.name, id, function)
				}
				ran = true
			}
		}
		if !ran {
			t.Fatalf("%s: no keyword fallback statement ran after its meaning statement's bound", shape.name)
		}
	}
	if again := meaningCatalogBound(t, f.checks); again != bound {
		t.Fatalf("the meaning transactions' bound moved from %v to %v while the test ran", bound, again)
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
	if !reflect.DeepEqual(written.Entries, entries) {
		t.Fatalf("the catalog read back holds other entries than were written")
	}
	if written.MeaningStatementBoundMS != SearchStatementBound.Milliseconds() {
		t.Fatalf("the catalog's meaning_statement_bound_ms is %d, want SearchStatementBound, %d", written.MeaningStatementBoundMS, SearchStatementBound.Milliseconds())
	}

	for _, shape := range shapes {
		var ids []string
		for _, recorded := range byShape[shape.name] {
			for _, batch := range recorded.statements {
				for _, statement := range meaningCatalogStatements(batch) {
					if id, planned := plan.ids[statement]; planned {
						entry := meaningCatalogShortName(recorded.caller) + "=" + strconv.FormatInt(id, 10)
						if !slices.Contains(ids, entry) {
							ids = append(ids, entry)
						}
					}
				}
			}
		}
		fmt.Printf("meaning-catalog: shape: %s [%s]: %s\n", shape.name, shape.source, strings.Join(ids, " "))
	}
	counts := map[string]int{}
	for _, entry := range written.Entries {
		counts[entry.Function]++
		id := "null"
		if entry.QueryID != nil {
			id = *entry.QueryID
		}
		fmt.Printf("meaning-catalog: entry: function=%s opened_by=%s statement=%s query_id=%s keyword_only_shared=%t outside_exclusion_shared=%t sharing_evidence=%q text_sha256=%s bytes=%d text=%.100q\n",
			entry.Function, entry.OpenedBy, entry.Statement, id, entry.KeywordOnlyShared, entry.OutsideExclusionShared, entry.SharingEvidence,
			entry.TextSHA256, len(entry.Text), entry.Text)
	}
	fmt.Printf("meaning-catalog: database: name=%s oid=%s system_identifier=%s\n", written.Database.Name, written.Database.OID, written.Database.SystemIdentifier)
	fmt.Printf("meaning-catalog: meaning_statement_bound_ms=%d: production searchBounds, restored after the timeout shapes\n",
		written.MeaningStatementBoundMS)
	fmt.Printf("meaning-catalog: planning on the catalog's database: %d statements fetched %d blocks of embeddings and its indexes (%d hit, %d read) of the %d they hold; %d shared buffers hit and %d read in all\n",
		len(plan.ids), plan.embeddingsFetched, plan.embeddingsHit, plan.embeddingsFetched-plan.embeddingsHit, plan.embeddingsBlocks, plan.planningHit, plan.planningRead)
	fmt.Printf("meaning-catalog: wrote %s: %d entries (%s %d, %s %d, %s %d, %s %d, %s %d)\n", path, len(written.Entries),
		meaningCatalogSearch, counts[meaningCatalogSearch], meaningCatalogRelated, counts[meaningCatalogRelated], meaningCatalogOthers, counts[meaningCatalogOthers],
		meaningCatalogShortName(meaningCatalogFallback), counts[meaningCatalogShortName(meaningCatalogFallback)],
		meaningCatalogShortName(meaningCatalogHedge), counts[meaningCatalogShortName(meaningCatalogHedge)])
}
