package api

// A throwaway probe for the embeddings_cosine measurements (not for merge). It writes the text of
// each meaning statement that can read embeddings_cosine, as the server sends it, with a sidecar
// that names each parameter's Go source and type.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// cosineProbeSQLDirEnv names the directory TestCosineProbeWritesStatementTexts writes to.
const cosineProbeSQLDirEnv = "COSINE_PROBE_SQL_DIR"

// cosineProbeSQLCut is the cut the texts of the search at a cut are bound to: the later of the
// plan's two cuts (asOfCostCuts).
const cosineProbeSQLCut = "2026-11-10T00:00:00Z"

// cosineProbeText is one statement text the probe writes: its file name, where the server picks
// it, the text, the arguments the probe binds, each parameter's Go source, the transaction's
// settings before it and what else runs before it in that transaction.
type cosineProbeText struct {
	file, picked string
	sql          string
	arguments    []any
	sources      []string
	settings     []string
	before       string
	// kinds says which kinds the search names; empty is every kind, a search naming none.
	kinds string
}

// cosineProbeSearchSources is the Go source of each parameter of search's meaning statements
// (searchMeaningQueryArguments), with the date window's end where until, and the bm25 read's
// answer after them where present (searchBM25StatementArguments).
func cosineProbeSearchSources(until, present bool) []string {
	sources := []string{
		"parameters.text (searchQueryBase): the query as typed",
		"parameters.projectArgument() (searchQueryBase): one project's key, '' for a search naming no project, or the readable projects of a search naming several (a text[])",
		"parameters.limit (searchQueryBase): the page size, searchDefaultLimit by default",
		"parameters.queryReading().firstTerm() (searchQueryBase): the snippet's first term",
		"headlineOptions (searchQueryBase): constant 'MaxWords=24, MinWords=12, MaxFragments=1'",
		"parameters.offset (searchQueryBase)",
		"contracts.SearchKindDepth (searchQueryBase): constant 100",
		"searchFusionK (searchQueryBase): constant 60",
		"embed.Literal(vector) (searchMeaningQueryArguments): the query's embedding as a pgvector literal '[x,y,...]' of 1536 floats",
		"searchMeaningFloor (searchMeaningQueryArguments): constant 0.25",
		"s.deps.Embedder.Identity() (searchMeaningQueryArguments): the embedder's identity, the value of embeddings.model the walks keep",
		"parameters.ownKeys (searchQOpenerArguments): the issue keys the query names, '{}' when none",
		"parameters.status (searchQOpenerArguments): the status filter, '' for none",
		"parameters.author (searchQOpenerArguments): the author filter, '' for none",
		"parameters.since (searchQOpenerArguments): updated_since, null for none",
	}
	if until {
		sources = append(sources, "parameters.until (searchQOpenerArguments): the date window's end")
	}
	sources = append(sources,
		"refs.VisibilityArg(parameters.who) (searchMeaningQueryArguments): the acting credential (graphstore.ActingCredential), JSON",
		"access.VisibilityArgument(parameters.viewer) (searchMeaningQueryArguments): the caller's viewer, JSON")
	if present {
		sources = append(sources,
			"read.engine.ranked (searchBM25StatementArguments): the ranked words of the query (readSearchEngine)",
			"read.engine.conditions (searchBM25StatementArguments): the query's conditions (readSearchEngine)",
			"read.lists (searchBM25StatementArguments): column 1 of the bm25 read's rows, in its order",
			"read.kinds (searchBM25StatementArguments): column 2 of the bm25 read's rows",
			"read.ids (searchBM25StatementArguments): column 3 of the bm25 read's rows",
			"read.written (searchBM25StatementArguments): column 4 of the bm25 read's rows")
	}
	return sources
}

// cosineProbeBM25Sources is the Go source of each parameter of the bm25 read
// (searchBM25ReadArguments), with the date window's end where until.
func cosineProbeBM25Sources(until bool) []string {
	sources := []string{
		"engine.ranked (searchBM25ReadArguments): the ranked words of the query (readSearchEngine)",
		"parameters.projectArgument() (searchBM25ReadArguments): one project's key, '' for none, or the readable projects of several",
		"engine.conditions (searchBM25ReadArguments): the query's conditions (readSearchEngine)",
		"parameters.status (searchBM25ReadArguments)",
		"parameters.author (searchBM25ReadArguments)",
		"parameters.since (searchBM25ReadArguments)",
	}
	if until {
		sources = append(sources, "parameters.until (searchBM25ReadArguments)")
	}
	return append(sources,
		"refs.VisibilityArg(parameters.who) as a string (searchBM25ReadArguments): the acting credential, JSON",
		"store.SearchNameWords(engine.ranked) (searchBM25ReadArguments): the ranked words as a name writes them",
		"string(access.VisibilityArgument(parameters.viewer)) (searchBM25ReadArguments): the caller's viewer, JSON")
}

// cosineProbeRelatedSources is the Go source of each parameter of the related-item check's
// meaning statements (relatedSearch), with the excluded owners where excluding.
func cosineProbeRelatedSources(excluding bool) []string {
	sources := []string{
		"picked.TSQuery (relatedSearch): the chosen lexemes as a tsquery",
		"project (relatedSearch): the project of the check's write, '' for none",
		"suggestionSearchDepth (relatedSearch): constant 10",
		"snippetTerm (relatedSearch): the first chosen term's surface or lexeme",
		"headlineOptions (relatedSearch): constant 'MaxWords=24, MinWords=12, MaxFragments=1'",
		"0 (relatedSearch): the offset",
		"contracts.SearchKindDepth (relatedSearch): constant 100",
		"searchFusionK (relatedSearch): constant 60",
		"embed.Literal(vector) (relatedMeaningSearch): the text's embedding as a pgvector literal of 1536 floats",
		"searchMeaningFloor (relatedMeaningSearch): constant 0.25",
		"s.deps.Embedder.Identity() (relatedMeaningSearch): the embedder's identity, embeddings.model",
		"lexemes (relatedSearch): the chosen lexemes",
		"weights (relatedSearch): their idf",
	}
	if excluding {
		sources = append(sources, "excluded (relatedSearch): the owners the check leaves out")
	}
	return append(sources,
		"refs.VisibilityArg(model.Actor{}) (relatedSearch): an acting credential that proves no author, JSON",
		"access.VisibilityArgument(viewer) (relatedSearch): the caller's viewer, JSON")
}

// cosineProbeOtherProjectsSources is the Go source of each parameter of relatedOtherProjectsSQL
// (relatedOtherProjectsArguments).
var cosineProbeOtherProjectsSources = []string{
	"embed.Literal(vector) (relatedOtherProjectsArguments): the question's embedding as a pgvector literal of 1536 floats",
	"project (relatedOtherProjectsArguments): the project that asks",
	"identity (relatedOtherProjectsArguments): the embedder's identity, embeddings.model",
	"searchMeaningFloor (relatedOtherProjectsArguments): constant 0.25",
	"contracts.SearchKindDepth (relatedOtherProjectsArguments): constant 100",
	"refs.VisibilityArg(model.Actor{}) (relatedOtherProjectsArguments): an acting credential that proves no author, JSON",
	"access.VisibilityArgument(viewer) (relatedOtherProjectsArguments): the caller's viewer, JSON",
}

// cosineProbeTexts is every statement text the probe writes, bound for an example search of
// text over vector, of project where it names one and of projects where it names several, by
// viewer: present search's every meaning shape and the bm25 read each runs after, the related
// check's six meaning statements, relatedOtherProjectsSQL, and both statements of a search at a
// cut in both their readings of the posts, bound to cut.
func cosineProbeTexts(t *testing.T, ctx context.Context, database *store.Store, text, project string, projects []string,
	vector []float32, identity string, viewer model.Viewer, cut asof.Cut) []cosineProbeText {
	t.Helper()
	statements := searchKinds(0).statements()
	end := cut.Time()
	present := searchScanSettings(append(append([]string{}, searchMeaningScan...), searchBM25ReadPlanSettings), searchStatementBound)
	meaningSettings := searchScanSettings(searchMeaningScan, searchStatementBound)
	who := model.Actor{Kind: "user", ID: "probe@example.invalid"}
	engine, err := readSearchEngine(ctx, database.Pool, text)
	if err != nil {
		t.Fatal(err)
	}
	var texts []cosineProbeText
	type form struct {
		name, picked string
		sql          string
		scope        func(*searchParameters)
		bm25         string
	}
	one := func(p *searchParameters) { p.project = project }
	several := func(p *searchParameters) { p.projects = projects }
	filtered := func(p *searchParameters) { p.project, p.status = project, "todo" }
	until := func(p *searchParameters) { p.project, p.until = project, &end }
	severalUntil := func(p *searchParameters) { p.projects, p.until = projects, &end }
	forms := []form{
		{"meaningEvery", "meaningStatementFor: no project named, no filter", statements.meaningEvery, nil, "one"},
		{"meaningScoped", "meaningStatementFor: one project named, embeddings.project_key fill done, no filter", statements.meaningScoped, one, "one"},
		{"meaningJoined", "meaningStatementFor: a status, author or updated_since filter, or one project named before the fill is done", statements.meaningJoined, filtered, "one"},
		{"meaningSeveral", "meaningStatementForSeveral: several projects named, fill done, no filter", statements.meaningSeveral, several, "several"},
		{"meaningSeveralJoined", "meaningStatementForSeveral: several projects named, a filter or the fill not done", statements.meaningSeveralJoined, several, "several"},
		{"meaningJoinedUntil", "runMeaningSearch: a search naming an end of the date window (until), one project or none", statements.meaningJoinedUntil, until, "until"},
		{"meaningSeveralJoinedUntil", "runMeaningSearch: several projects and an end of the date window", statements.meaningSeveralJoinedUntil, severalUntil, "severalUntil"},
	}
	bm25Texts := map[string]string{"one": statements.bm25Read, "several": statements.bm25ReadSeveral, "until": statements.bm25ReadUntil, "severalUntil": statements.bm25ReadSeveralUntil}
	bm25Scopes := map[string]func(*searchParameters){"one": one, "several": several, "until": until, "severalUntil": severalUntil}
	for _, name := range []string{"one", "several", "until", "severalUntil"} {
		parameters := searchParameters{text: text, limit: searchDefaultLimit, who: who, viewer: viewer}
		bm25Scopes[name](&parameters)
		arguments := searchBM25ReadArguments(parameters, engine)[1:]
		texts = append(texts, cosineProbeText{
			file:   "present-search-bm25Read-" + name,
			picked: "readBM25: the bm25 read a search of the present runs first in its meaning transaction, over pgx's simple protocol (the client writes each value into the text as a literal); its answer is the last four parameters of the meaning statement",
			sql:    bm25Texts[name], arguments: arguments, sources: cosineProbeBM25Sources(parameters.until != nil),
			settings: present,
		})
	}
	for _, f := range forms {
		parameters := searchParameters{text: text, limit: searchDefaultLimit, who: who, viewer: viewer}
		if f.scope != nil {
			f.scope(&parameters)
		}
		arguments := presentSearchArguments(t, ctx, database, parameters, searchMeaningQueryArguments(parameters, vector, identity))
		texts = append(texts, cosineProbeText{
			file: "present-search-" + f.name, picked: f.picked, sql: f.sql, arguments: arguments,
			sources: cosineProbeSearchSources(parameters.until != nil, true), settings: present,
			before: "present-search-bm25Read-" + f.bm25 + ".sql, then in one message: " + searchBM25ReadPlanReset + "; " +
				"set local statement_timeout = <what the read left of the 15 s bound> (readBM25)",
		})
	}
	// The search naming one kind alone, of the kinds whose meaning arm a statement of the present
	// runs: that kind set's own statements (searchKinds.statements), and the bm25 read over it.
	for index, kind := range searchIndexedKinds {
		if kind != "issue" && kind != "ask" && kind != "message" {
			continue
		}
		kinds := searchNoKind &^ (1 << index)
		own := kinds.statements()
		named := "searchNoKind &^ (1 << " + fmt.Sprint(index) + "), the search names the kind " + kind + " alone"
		parameters := searchParameters{text: text, limit: searchDefaultLimit, who: who, viewer: viewer, kinds: kinds}
		texts = append(texts, cosineProbeText{
			file:   "present-search-bm25Read-one-kinds-" + kind,
			picked: "readBM25 for the kind set " + kind + " alone: the bm25 read a search of the present runs first in its meaning transaction, over pgx's simple protocol; its answer is the last four parameters of the meaning statement",
			sql:    own.bm25Read, arguments: searchBM25ReadArguments(parameters, engine)[1:], sources: cosineProbeBM25Sources(false),
			settings: present, kinds: named,
		})
		for _, f := range []form{
			{"meaningEvery", "meaningStatementFor: no project named, no filter", own.meaningEvery, nil, ""},
			{"meaningScoped", "meaningStatementFor: one project named, embeddings.project_key fill done, no filter", own.meaningScoped, one, ""},
		} {
			parameters := searchParameters{text: text, limit: searchDefaultLimit, who: who, viewer: viewer, kinds: kinds}
			if f.scope != nil {
				f.scope(&parameters)
			}
			texts = append(texts, cosineProbeText{
				file: "present-search-" + f.name + "-kinds-" + kind, picked: f.picked, sql: f.sql,
				arguments: presentSearchArguments(t, ctx, database, parameters, searchMeaningQueryArguments(parameters, vector, identity)),
				sources:   cosineProbeSearchSources(false, true), settings: present, kinds: named,
				before: "present-search-bm25Read-one-kinds-" + kind + ".sql, then in one message: " + searchBM25ReadPlanReset + "; " +
					"set local statement_timeout = <what the read left of the 15 s bound> (readBM25)",
			})
		}
	}
	related := func(name, picked, sql, project string, excluding bool) cosineProbeText {
		arguments := []any{"'" + text + "'", project, suggestionSearchDepth, text, headlineOptions, 0, contracts.SearchKindDepth, searchFusionK,
			embed.Literal(vector), searchMeaningFloor, identity, []string{text}, []float64{2.5}}
		if excluding {
			arguments = append(arguments, []string{project + "-1"})
		}
		arguments = append(arguments, refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(viewer))
		return cosineProbeText{file: name, picked: picked, sql: sql, arguments: arguments,
			sources: cosineProbeRelatedSources(excluding), settings: meaningSettings}
	}
	texts = append(texts,
		related("related-meaning-plain", "relatedMeaningStatementFor: a check naming no project, nothing excluded", relatedMeaningQuery, "", false),
		related("related-meaning-excluding", "relatedMeaningStatementFor: a check naming no project, owners excluded", relatedMeaningExcludingQuery, "", true),
		related("related-meaningScoped-plain", "relatedMeaningStatementFor: a project named, fill done, nothing excluded", relatedMeaningScopedQuery, project, false),
		related("related-meaningScoped-excluding", "relatedMeaningStatementFor: a project named, fill done, owners excluded", relatedMeaningScopedExcludingQuery, project, true),
		related("related-meaningJoined-plain", "relatedMeaningStatementFor: a project named, fill not done, nothing excluded", relatedMeaningJoinedQuery, project, false),
		related("related-meaningJoined-excluding", "relatedMeaningStatementFor: a project named, fill not done, owners excluded", relatedMeaningJoinedExcludingQuery, project, true),
		cosineProbeText{file: "relatedOtherProjects-plain", picked: "relatedOtherProjects: the cross-project leg of a check whose write is a question",
			sql: relatedOtherProjectsSQL, arguments: relatedOtherProjectsArguments(vector, project, identity, viewer),
			sources: cosineProbeOtherProjectsSources, settings: meaningSettings},
	)
	versions := store.TextVersions{Cut: cut.Time()}
	// Every kind, and the search that leaves documents and comments out: the kinds issue, ask and
	// message alone (searchKinds holds the kinds a search leaves out).
	for _, set := range []struct {
		kinds        searchKinds
		suffix, name string
	}{
		{0, "", ""},
		{searchKinds(1<<1 | 1<<2), "-kinds-issue-ask-message", "searchKinds(1<<1 | 1<<2) = searchNoKind &^ (1<<0 | 1<<3 | 1<<4), the search names the kinds issue, ask and message (document and comment left out)"},
	} {
		for _, at := range []struct {
			name, picked string
			scoped       bool
			ranksFirst   bool
		}{
			{"search-at-a-cut-meaning-ranksFirst", "meaningStatementAtACut: no project named, or one before the fill is done; the search narrows by no status, author or time (ranksFirstAtACut)", false, true},
			{"search-at-a-cut-meaning-readWhole", "meaningStatementAtACut: no project named, or one before the fill is done; the search narrows by a status, author or time", false, false},
			{"search-at-a-cut-meaningScoped-ranksFirst", "meaningStatementAtACut: one project named, fill done; no status, author or time filter", true, true},
			{"search-at-a-cut-meaningScoped-readWhole", "meaningStatementAtACut: one project named, fill done; a status, author or time filter", true, false},
		} {
			sql := searchAsOfMeaningQuery(versions, at.ranksFirst, set.kinds)
			parameters := searchParameters{text: text, limit: searchDefaultLimit, who: who, viewer: viewer, kinds: set.kinds}
			if at.scoped {
				sql = searchAsOfMeaningScopedQuery(versions, at.ranksFirst, set.kinds)
				parameters.project = project
			}
			if !at.ranksFirst {
				parameters.status = "todo"
			}
			bound, err := asof.Bind(sql, cut)
			if err != nil {
				t.Fatal(err)
			}
			settings := []string{store.StatementTimeoutSetting(searchStatementBound - searchKeywordBudgetAtACut)}
			texts = append(texts, cosineProbeText{
				file: at.name + set.suffix, picked: at.picked, sql: bound, arguments: searchMeaningQueryArguments(parameters, vector, identity),
				sources: cosineProbeSearchSources(false, false), settings: append(settings, searchMeaningScan...), kinds: set.name,
				before: "each setting in an Exec of its own (beginSearchScan at a cut), in a READ COMMITTED transaction; the store binds the text to the cut (asof.Bind): " +
					"the cut is written into the text as the literal " + cut.Literal() + " (" + fmt.Sprint(strings.Count(bound, cut.Literal())) +
					" times) and the shadows' WITH list is put in front, so a text for another cut replaces that literal",
			})
		}
	}
	return texts
}

// writeCosineProbeTexts writes each of texts to dir as <file>.sql, the text alone, and
// <file>.args.txt, which names where the server picks it, the transaction it runs in, and for
// each parameter its number, the type Postgres gives it, its Go source, the Go type the probe
// bound and the probe's value as a literal.
func writeCosineProbeTexts(t *testing.T, connection *pgxpool.Conn, dir string, texts []cosineProbeText) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, text := range texts {
		types, literals := statementLiterals(t, connection, text.sql, text.arguments)
		if len(text.sources) != len(types) {
			t.Fatalf("%s: %d parameters and %d sources", text.file, len(types), len(text.sources))
		}
		var sidecar strings.Builder
		fmt.Fprintf(&sidecar, "statement: %s\npicked: %s\nkinds: %s\n", text.file, text.picked,
			cosineProbeOr(text.kinds, "every kind (searchKinds(0)), a search naming no kind"))
		fmt.Fprintf(&sidecar, "source build: cybermonklabs/legion main 398b70c60159, as the server sends it\n\ntransaction settings, in order, before the statement:\n")
		for _, setting := range text.settings {
			fmt.Fprintf(&sidecar, "  %s\n", setting)
		}
		if text.before != "" {
			fmt.Fprintf(&sidecar, "\nbefore it in the same transaction: %s\n", text.before)
		}
		fmt.Fprintf(&sidecar, "\nparameters (the probe's values are synthetic; long ones are cut):\n")
		for index, typeName := range types {
			literal := literals[index]
			if len(literal) > 160 {
				literal = literal[:120] + fmt.Sprintf(" ... (%d characters in all)", len(literal))
			}
			fmt.Fprintf(&sidecar, "$%d\t%s\tGo %T\t%s\n\texample: %s\n", index+1, typeName, text.arguments[index], text.sources[index], literal)
		}
		for name, body := range map[string]string{text.file + ".sql": text.sql + "\n", text.file + ".args.txt": sidecar.String()} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// TestCosineProbeWritesStatementTexts writes, to the directory COSINE_PROBE_SQL_DIR names, the
// text of every statement cosineProbeTexts lists, and its sidecar (writeCosineProbeTexts).
func TestCosineProbeWritesStatementTexts(t *testing.T) {
	dir := os.Getenv(cosineProbeSQLDirEnv)
	if dir == "" {
		t.Skip(cosineProbeSQLDirEnv + " names no directory")
	}
	ctx := context.Background()
	database := storetest.Open(t)
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()
	cut, err := asof.ParseCut(cosineProbeSQLCut)
	if err != nil {
		t.Fatal(err)
	}
	texts := cosineProbeTexts(t, ctx, database, "wibbleflorp", "PROJA", []string{"PROJA", "PROJB"}, queryVector(),
		(&fakeEmbedder{}).Identity(), everyProjectViewer, cut)
	writeCosineProbeTexts(t, connection, dir, texts)
	t.Logf("wrote %d statement texts to %s at %s", len(texts), dir, time.Now().UTC().Format(time.RFC3339))
}
