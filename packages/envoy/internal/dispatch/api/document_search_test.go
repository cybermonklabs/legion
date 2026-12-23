package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// documentSearchIndex is the GIN index migration 20261101182447 builds over
// document_search.search. Every statement that matches a tsquery on the document arm reads that
// table through it; before migration 20261101182447 each of them read every document's latest
// version through a lateral join over artifact_versions, whose search column has no index and
// can have none.
const documentSearchIndex = "document_search_vector"

// documentSearchChunkIndex is the GIN index migration 20261221070000 builds over the chunks of each
// document's lexemes, where a document read from its complete state takes its candidates.
const documentSearchChunkIndex = "search_chunks_document_lexemes"

const (
	// documentSearchWord is in the latest version of two of the project's documents, and in its
	// issue, a comment, an ask and a message, so every arm of the keyword union answers it.
	documentSearchWord = "zebra"
	// documentSearchDocumentWord is in documents alone, so a probe that answers it answered from
	// the document arm and no other.
	documentSearchDocumentWord = "plateau"
	// documentSearchOldWord is in one document's first version and nowhere else. Search reads
	// only the latest version of a document, so no statement may answer it.
	documentSearchOldWord = "quagga"
)

// documentSearchStatement is one of R1's five statements: the package's own text, the oracle it
// is held against (document_search_oracle_test.go, search_oracle_test.go), and the arguments
// each is run with. sorted says the statement declares no order of its own, so its rows are
// compared as a set; holds and lacks are what the rows must and must not name, which is what
// says the comparison decided something rather than comparing two empty answers. A statement the
// plan assertion alone reads (excludingStatements) carries no oracle and no holds: the equality
// test runs the statements that have one. present is the search of a statement of the present,
// which takes its keyword candidates from the bm25 read of that search (readBM25), and nil for the
// related-item check's and the probe's.
type documentSearchStatement struct {
	name      string
	statement string
	oracle    string
	arguments []any
	// oracleArguments is what the oracle takes where the statement under test binds other values
	// than it does: main's keyword text knows eight of search's parameters, and main's meaning text
	// at 497581c7 binds the broadened run's two (mainAt4975Arguments), all empty here, so both
	// sides answer over the same subject. Empty for a statement whose oracle takes its own.
	oracleArguments []any
	present         *searchParameters
	sorted          bool
	holds           []string
	lacks           []string
}

// oracleArgs is the arguments this statement's oracle is run with.
func (s documentSearchStatement) oracleArgs() []any {
	if s.oracleArguments != nil {
		return s.oracleArguments
	}
	return s.arguments
}

// documentSearchSeen is the acting credential, the caller's viewer and the snippet-origin flag and
// cut every statement of this build binds after its own parameters (refs.VisibilityArg,
// access.VisibilityArgument, appendSearchOrigins): these reads act for a credential that proves no
// author, which is what a read of a corpus holding no author-private node answers for anyone, for
// the server's viewer, which sees every project, and request no display trees. Search's own two
// statements take them from searchQueryArguments; the related-item check's four are bound by hand
// here, as the check binds them.
func documentSearchSeen() []any {
	return appendSearchOrigins(context.Background(),
		[]any{refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(everyProjectViewer)}, false)
}

// documentSearchFixture is the corpus of R1's plan and equality tests: one project whose
// documents, issue, comment, ask and message all hold documentSearchWord, a document whose first
// version alone holds documentSearchOldWord, and a second project holding the same word, which
// every statement's project filter must leave out.
type documentSearchFixture struct {
	handler  http.Handler
	database *store.Store
	embedder *fakeEmbedder
	project  string
	issueKey string
	spec     string
	notes    string
	atlas    string
}

const (
	documentSearchTitle     = "Zebra census plan"
	documentSearchSpec      = "The herd crosses the plateau in spring."
	documentSearchNotesOld  = "# Field notes\n\nQuagga sightings in the north.\n"
	documentSearchNotesNew  = "# Field notes\n\nZebra sightings in the north.\n"
	documentSearchAtlasText = "# Atlas\n\nZebra ranges of the plateau.\n"
)

func newDocumentSearchFixture(t *testing.T) documentSearchFixture {
	t.Helper()
	// The issue and the newest field notes are the only embedded texts with a vector near the
	// query's, so the meaning arms of the two meaning statements answer rows rather than nothing.
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(documentSearchTitle, documentSearchSpec): angledVector(0.9, 2),
		documentSearchNotesNew: angledVector(0.8, 3),
	}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "DOCS", documentSearchTitle, documentSearchSpec)
	// The same name twice: the first call creates the document, the second writes a version of
	// it, so the word of the first version is in no version search reads.
	notes := uploadIssueDocument(t, handler, issue.Key, "field-notes.md", documentSearchNotesOld)
	uploadIssueDocument(t, handler, issue.Key, "field-notes.md", documentSearchNotesNew)
	atlas := createProjectDocument(t, handler, "DOCS", "atlas.md", documentSearchAtlasText)

	comment := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "The zebra count is stable.",
	}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("create the comment: status=%d body=%s", comment.Code, comment.Body.String())
	}
	ask := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Count the zebra herd again?",
	}, "alice")
	if ask.Code != http.StatusCreated {
		t.Fatalf("create the ask: status=%d body=%s", ask.Code, ask.Body.String())
	}
	createIssueMessage(t, handler, issue.Key, map[string]any{"body": "The zebra survey is booked."}, "alice")

	// A second project holding the same word, so every statement's project filter has something
	// to leave out.
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "OPS", "name": "Operations",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create the second project: status=%d body=%s", response.Code, response.Body.String())
	}
	createProjectDocument(t, handler, "OPS", "range-log.md", "# Range log\n\nZebra sightings on the plateau.\n")

	// The bulk the planner needs, which no read above returns: on a handful of documents every
	// plan costs about the same and the planner's choice says nothing, and production's shape is
	// a few matches in a table holding many. They are written as SQL, the only part of the
	// fixture that is not a writer's own work, and 20261101182454's trigger fills document_search
	// for them as it does for the rest.
	//
	// Two thousand, not the four hundred this started at: below about a thousand rows a full
	// scan of document_search's primary key is cheaper than its GIN index whatever the statement
	// says, so the probe's plan read document_search_pkey and the index assertion below decided
	// nothing about the statement. At two thousand the index wins on its own merits and the
	// assertion is about the statement again. The fixture costs about ten seconds more to build.
	ctx := context.Background()
	for _, bulk := range []struct{ what, statement string }{
		{"the other documents", `
			insert into artifacts (project_key, slug, name, kind, created_by)
			select 'DOCS', 'sheet-' || n, 'Sheet ' || n || '.md', 'doc', '{"kind":"user","id":"alice"}'
			from generate_series(1, 2000) n
		`},
		{"their versions", `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select a.id, 1, '# ' || a.name || chr(10) || chr(10) || 'Routine survey notes for the northern sector, sheet ' || a.slug || '.' || chr(10), '[]'
			from artifacts a where a.slug like 'sheet-%'
		`},
	} {
		if _, err := database.Pool.Exec(ctx, bulk.statement); err != nil {
			t.Fatalf("seed %s: %v", bulk.what, err)
		}
	}

	processAllPending(t, database, embedder)
	drainThenAnalyze(t, ctx, database, "analyze")
	return documentSearchFixture{
		handler: handler, database: database, embedder: embedder,
		project: "DOCS", issueKey: issue.Key, spec: issue.PrimaryArtifactID, notes: notes.ID, atlas: atlas.ID,
	}
}

// statements is R1's five, each with the arguments its caller passes: search's two of the present
// with runKeywordSearch's and runMeaningSearch's, the bm25 read's answer among them
// (presentSearchArguments), the related-item check's two with relatedSearch's, and the
// related-terms probe with probeRelatedCandidates'. The check's two are the shape a check leaving
// nothing out runs; the shape every write runs is excludingStatements below, which the plan
// assertion reads beside these.
func (f documentSearchFixture) statements(t *testing.T) []documentSearchStatement {
	t.Helper()
	word := documentSearchWord
	probeLexemes := []string{word, documentSearchDocumentWord, documentSearchOldWord}
	mainSearchArguments := []any{word, f.project, searchDefaultLimit, firstTerm(word), headlineOptions,
		0, contracts.SearchKindDepth, searchFusionK}
	// Search's own two statements bind the search bar's filters and the issues a query names by
	// key beside the parameters main's text knows; this subject names no issue and no filter, so
	// both sides of each comparison read the same rows.
	subject := searchParameters{text: word, project: f.project, limit: searchDefaultLimit, viewer: everyProjectViewer}
	ctx := context.Background()
	present := searchKinds(0).statements()
	searchArguments := presentKeywordArguments(t, ctx, f.database, subject)
	meaningArguments := searchMeaningQueryArguments(ctx, subject, queryVector(), f.embedder.Identity())
	relatedKeyword, relatedMeaning := f.relatedArguments()
	relatedMeaningPlain := slices.Concat(relatedMeaning, documentSearchSeen())
	walked := relatedWalked(t, ctx, f.database.Pool, relatedOverPostIndex.meaningScoped.walks, relatedMeaningPlain)
	documents := []string{f.notes, f.atlas}
	return []documentSearchStatement{
		{
			name:      "search, keywords only",
			statement: present.keyword,
			oracle:    mainSearchQuery,
			arguments: searchArguments,
			// main's text takes the eight parameters it knew.
			oracleArguments: mainSearchArguments,
			present:         &subject,
			holds:           documents,
		},
		{
			// Both sides are the scoped shape: subject binds the fixture's project, and that is
			// what the route sends for one (runMeaningSearch).
			name:      "search, meaning and keywords",
			statement: present.meaningScoped,
			// Main's own meaning statement at 497581c7, written out whole (search_oracle_test.go):
			// the older main's meaning arms read the whole-text rows this release deletes, for the
			// reason document_search_oracle_test.go gives. It binds main's own eighteen parameters,
			// without the caller's viewer or the snippet-origin flag and cut.
			oracle:          mainAt4975SearchQueryMeaningScoped,
			arguments:       presentSearchArguments(t, ctx, f.database, subject, meaningArguments),
			oracleArguments: mainAt4975Arguments(meaningArguments, true),
			present:         &subject,
			holds:           documents,
		},
		{
			name:            "the related-item check's keyword stage",
			statement:       relatedKeywordQuery,
			oracle:          mainRelatedKeywordQuery,
			arguments:       slices.Concat(relatedKeyword, documentSearchSeen()),
			oracleArguments: relatedKeyword,
			holds:           documents,
		},
		{
			name:            "the related-item check's meaning stage, over its walks' rows",
			statement:       relatedMeaningQuery,
			oracle:          mainAt4975RelatedMeaningScopedQuery,
			arguments:       append(slices.Clone(relatedMeaningPlain), walked),
			oracleArguments: withoutViewer(searchArgumentsWithoutOrigins(slices.Concat(relatedMeaning, documentSearchSeen()))),
			holds:           documents,
		},
		{
			name:      "the related-terms probe",
			statement: relatedProbeSQL,
			oracle:    mainRelatedProbeSQL,
			arguments: []any{f.project, probeLexemes, "", (*string)(nil)},
			// The probe declares no order, so its answer is a set.
			sorted: true,
			// Only documents hold documentSearchDocumentWord, so answering it is the document
			// arm's own work; documentSearchOldWord is in an old version alone.
			holds: []string{documentSearchWord, documentSearchDocumentWord},
			lacks: []string{documentSearchOldWord},
		},
	}
}

// meaningArguments are the three parameters a meaning statement reads beyond search's own: the
// query's vector, the floor a meaning arm's row must clear, and the embedder whose vectors it
// reads.
func (f documentSearchFixture) meaningArguments() []any {
	return []any{embed.Literal(queryVector()), searchMeaningFloor, f.embedder.Identity()}
}

// relatedArguments is relatedArgumentsFor's pair for a check of the fixture's project.
func (f documentSearchFixture) relatedArguments() (keyword, meaning []any) {
	return f.relatedArgumentsFor(f.project)
}

// relatedArgumentsFor is what relatedSearch passes the related-item check's keyword and meaning
// statements over this fixture for a check of project (every project when empty): search's own
// eight, the meaning stage's further three, and the chosen lexemes and their idf last. Both
// shapes of each statement are run with them, so the plain pair and the excluding pair differ in
// the filter and in nothing else. The check's $1 is a tsquery already built (relatedQOpener),
// never re-stemmed, so it is written here as the picker writes it.
func (f documentSearchFixture) relatedArgumentsFor(project string) (keyword, meaning []any) {
	word := documentSearchWord
	search := []any{"'" + word + "'", project, suggestionSearchDepth, word, headlineOptions,
		0, contracts.SearchKindDepth, searchFusionK}
	lexemes, weights := []string{word}, []float64{2.5}
	return slices.Concat(search, []any{lexemes, weights}),
		slices.Concat(search, f.meaningArguments(), []any{lexemes, weights})
}

// excludingStatements is the related-item check's two statements in the shape every write runs:
// the same text with relatedExcludedOwners in its kinds CTE, over one further parameter holding
// the owners the check leaves out. relatedSearch runs that shape whenever a check excludes
// anything, and every recording source names an owner - a new issue's key, an ask's id, the
// document a block sits on - so a create, an ask and an ask block all run these two, and
// the plain pair above is the no-write route's alone (INFRA-1160).
//
// The owners are the fixture's own issue, as an issue create leaves its own issue out, and the
// slice is never nil: over a NULL array the filter is null of every row, and `where not` then
// drops the lot, which would make a plan of nothing.
func (f documentSearchFixture) excludingStatements(t *testing.T) []documentSearchStatement {
	t.Helper()
	keyword, meaning := f.relatedArguments()
	walked := relatedWalked(t, context.Background(), f.database.Pool, relatedOverPostIndex.meaningScoped.walks, slices.Concat(meaning, documentSearchSeen()))
	owners := []any{[]string{"issue:" + f.issueKey}}
	return []documentSearchStatement{
		{
			name:      "the related-item check's keyword stage, excluding its own issue",
			statement: relatedKeywordExcludingQuery,
			arguments: slices.Concat(keyword, owners, documentSearchSeen()),
		},
		{
			// The scoped walks, as the plain pair above runs them: these arguments bind the
			// fixture's project (relatedMeaningStatementFor).
			name:      "the related-item check's meaning stage, excluding its own issue, over its walks' rows",
			statement: relatedMeaningExcludingQuery,
			arguments: slices.Concat(meaning, owners, documentSearchSeen(), []any{walked}),
		},
	}
}

// A1. Each statement of R1 reaches its document arm through document_search's GIN index and the
// chunk GIN (migration 20261221070000), and a read of artifact_versions in its plan tests a tsquery
// only on a version a complete state names, over the candidates the chunk GIN gave or, for a query
// no index can answer, every state: the state's version's own vector is the one the match and the
// rank read, and its candidates are what the chunk GIN exists to give from a table no index can
// serve. Naming the index is the assertion, not merely the absence of a sequential scan -
// a scan can carry an index condition on a column its index does not lead with and still read the
// whole index - so the scan's condition is held to the index's own first key column too. Sequential
// scans are off for the plan: a fixture this small is read faster whole than through any index, so
// this says the statement's shape permits the index scan, which is the claim under test.
//
// A search of the present matches no document through document_search:
// its bm25 read ranks search_items, every kind's item in one table, and its statement joins the
// read's answer to artifacts. So search's three statements are held to that instead
// (requirePresentSearchReads): the bm25 read reaches search_items through an ordered scan of each
// of its bm25 indexes, the capped count through the GINs of its row arms and its owners' keys alone,
// and the statement reads no search_items row but by key or word, and tests no tsquery against
// artifact_versions.
//
// The related-item check's two statements are read in both shapes, since both are statements
// production runs: the plain pair, and the pair whose kinds CTE filters the owners the check
// leaves out (excludingStatements), which is what every write runs. The filter wraps the arms
// in a derived table, so it is the shape whose plan could stop reaching the index.
//
// Half the documents are read from their complete chunk states and half from their document_search
// rows, as mid-fill, so each arm of the reading rule has rows for the plan to read.
func TestEveryDocumentArmSearchesTheDocumentSearchIndex(t *testing.T) {
	t.Parallel()
	fixture := newDocumentSearchFixture(t)
	buildOwedDocumentSearch(t, fixture.database)
	for _, statement := range []string{
		`update search_chunk_state set number = -number
			where kind = 'document' and id in (select id from search_chunk_state where kind = 'document' order by id
				limit (select count(*) / 2 from search_chunk_state where kind = 'document'))`,
		`analyze document_search, search_chunk_state, search_chunks`,
	} {
		if _, err := fixture.database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	firstKeys := explaintest.NewIndexKeys(fixture.database.Pool)
	for _, statement := range slices.Concat(fixture.statements(t), fixture.excludingStatements(t)) {
		t.Run(statement.name, func(t *testing.T) {
			plan := planWithoutSeqScans(t, fixture.database, statement.statement, statement.arguments...)
			if statement.present != nil {
				requirePresentSearchReads(t, context.Background(), fixture.database, statement.name, *statement.present, plan,
					"set local enable_seqscan = off")
			} else {
				firstKeys.RequireIndexKeyed(t, plan, documentSearchIndex, statement.name, explaintest.CondRequired)
				firstKeys.RequireIndexKeyed(t, plan, documentSearchChunkIndex, statement.name, explaintest.CondRequired)
			}
			if matched := artifactVersionsTestingATSQuery(t, plan); len(matched) > 0 {
				t.Fatalf("%s still tests a tsquery against artifact_versions at %s:\n%s",
					statement.name, strings.Join(matched, ", "), plan)
			}
		})
	}
}

// The negative control of the test above: main's own statement, over the same rows and the same
// arguments, searches no document_search index and does test a tsquery against artifact_versions.
// Without it a plan assertion that happened to hold for any statement would pass unnoticed.
func TestMainsDocumentArmSearchesNoDocumentSearchIndex(t *testing.T) {
	t.Parallel()
	fixture := newDocumentSearchFixture(t)
	statement := fixture.statements(t)[0]
	plan := planWithoutSeqScans(t, fixture.database, statement.oracle, statement.oracleArgs()...)
	for _, scan := range explaintest.IndexScans(t, plan) {
		if scan.Index == documentSearchIndex {
			t.Fatalf("main's keyword search reads %s, a table it does not know:\n%s", documentSearchIndex, plan)
		}
	}
	if matched := artifactVersionsTestingATSQuery(t, plan); len(matched) == 0 {
		t.Fatalf("main's keyword search tests no tsquery against artifact_versions, so the assertion it is the control for decides nothing:\n%s", plan)
	}
}

func TestDocumentSearchPlanTracksVersionSubplans(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		plan string
		want int
	}{
		{"parent reading subplan", `{"Node Type":"Result","Filter":"(SubPlan 1) @@ q","Plans":[{"Parent Relationship":"SubPlan","Node Type":"Index Scan","Relation Name":"artifact_versions","Subplan Name":"SubPlan 1"}]}`, 1},
		{"parent reading initplan", `{"Node Type":"Result","Filter":"$0 @@ q","Plans":[{"Parent Relationship":"InitPlan","Node Type":"Index Scan","Relation Name":"artifact_versions","Subplan Name":"InitPlan 1 (returns $0)"}]}`, 1},
		{"other relation", `{"Node Type":"Bitmap Heap Scan","Relation Name":"search_items","Recheck Cond":"search @@ q","Plans":[{"Parent Relationship":"SubPlan","Node Type":"Index Scan","Relation Name":"documents"}]}`, 0},
		{"version scan inside subplan", `{"Node Type":"Seq Scan","Relation Name":"search_items","Plans":[{"Parent Relationship":"SubPlan","Node Type":"Seq Scan","Relation Name":"artifact_versions","Filter":"search @@ q"}]}`, 1},
		{"version scan", `{"Node Type":"Seq Scan","Relation Name":"artifact_versions","Filter":"search @@ q"}`, 1},
		{"version join", `{"Node Type":"Nested Loop","Join Filter":"v.search @@ q","Plans":[{"Parent Relationship":"Inner","Node Type":"Index Scan","Relation Name":"artifact_versions"}]}`, 1},
		{"version join over chunk candidates", `{"Node Type":"Nested Loop","Join Filter":"v.search @@ q","Plans":[{"Parent Relationship":"Outer","Node Type":"Bitmap Index Scan","Index Name":"search_chunks_document_lexemes","Index Cond":"lexemes @@ q"},{"Parent Relationship":"Inner","Node Type":"Index Scan","Relation Name":"artifact_versions"}]}`, 0},
		{"version scan beside a state's", `{"Node Type":"Nested Loop","Plans":[{"Parent Relationship":"Outer","Node Type":"Index Scan","Relation Name":"search_chunk_state"},{"Parent Relationship":"Inner","Node Type":"Index Scan","Relation Name":"artifact_versions","Filter":"search @@ q"}]}`, 0},
		{"version scan beside an artifact's", `{"Node Type":"Nested Loop","Plans":[{"Parent Relationship":"Outer","Node Type":"Index Scan","Relation Name":"artifacts"},{"Parent Relationship":"Inner","Node Type":"Index Scan","Relation Name":"artifact_versions","Filter":"search @@ q"}]}`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := artifactVersionsTestingATSQuery(t, json.RawMessage(tc.plan)); len(got) != tc.want {
				t.Errorf("matched %v, want %d nodes", got, tc.want)
			}
		})
	}
}

// A2. Each statement of R1 answers exactly what its oracle answers over the same rows. For the
// three whose text the older main ran - search's keyword query, the related-item check's
// keyword stage and the related-terms probe - the oracle is that release's text, held in the
// test rather than built from this package's helpers, so an edit that changed what the document
// arm returns would move one side and not the other. For the two meaning statements it is
// main's text at 497581c7, written out whole in the test as well (search_oracle_test.go): the
// older main's meaning arms read whole-text vectors this release no longer writes, so its
// meaning text answers nothing over these rows and would decide nothing.
//
// Search's two statements of the present rank by BM25 and reciprocal rank fusion, so the order and
// the scores of their rows are their own and not main's: each is held to main's answer as far as
// requirePresentAnswer says a search of the present still answers it, and the row-and-order
// equality is dropped for those two alone.
func TestEveryDocumentArmAnswersWhatMainsStatementDoes(t *testing.T) {
	t.Parallel()
	requireDocumentArmsAnswerMains(t, newDocumentSearchFixture(t))
}

// Every document arm answers main's rows, ranks and counts in each state of the document search
// chunks (migration 20261221070000): every document read from its document_search row; half of them
// from a state behind that row, as mid-fill; and every one from its complete state, with the cutover
// set.
func TestEveryDocumentArmAnswersWhatMainsStatementDoesInEachChunkState(t *testing.T) {
	t.Parallel()
	fixture := newDocumentSearchFixture(t)
	ctx := context.Background()
	exec := func(what, statement string) {
		t.Helper()
		if _, err := fixture.database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	t.Run("every document read from document_search", func(t *testing.T) {
		requireDocumentArmsAnswerMains(t, fixture)
		requireMatchingAnswersMains(t, fixture)
	})
	for {
		build, err := fixture.database.BuildOwedSearchChunks(ctx)
		if err != nil {
			t.Fatalf("build the owed document search: %v", err)
		}
		if !build.Claimed {
			break
		}
	}
	exec("put half the states behind their document_search rows", `update search_chunk_state set number = -number
		where kind = 'document' and id in (select id from search_chunk_state where kind = 'document' order by id
			limit (select count(*) / 2 from search_chunk_state where kind = 'document'))`)
	t.Run("half the documents read from a state", func(t *testing.T) {
		requireDocumentArmsAnswerMains(t, fixture)
		requireMatchingAnswersMains(t, fixture)
	})
	exec("put every state back at its version", `update search_chunk_state set number = -number where kind = 'document' and number < 0`)
	exec("set the cutover", `update search_chunk_cutover set cut_at = now() where family = 'document'`)
	var legacy int
	if err := fixture.database.Pool.QueryRow(ctx, `select count(*) from document_search d
		where not exists (select from search_chunk_state s where s.kind = 'document' and s.artifact_id = d.artifact_id and s.number >= d.number)`).Scan(&legacy); err != nil || legacy != 0 {
		t.Fatalf("%d documents are still read from document_search (%v); want every one from its state", legacy, err)
	}
	t.Run("every document read from its state", func(t *testing.T) {
		requireDocumentArmsAnswerMains(t, fixture)
		requireMatchingAnswersMains(t, fixture)
	})
}

// requireDocumentArmsAnswerMains holds each document arm of fixture to main's statement's answer.
func requireDocumentArmsAnswerMains(t *testing.T, fixture documentSearchFixture) {
	ctx := context.Background()
	for _, statement := range fixture.statements(t) {
		t.Run(statement.name, func(t *testing.T) {
			seqScansOff := []string{"set local enable_seqscan = off"}
			var want, got []string
			if statement.present != nil {
				wantAnswer := readStatementAnswer(t, ctx, fixture.database, statement.oracle, statement.oracleArgs(), nil)
				gotAnswer := readStatementAnswer(t, ctx, fixture.database, statement.statement, statement.arguments, seqScansOff)
				requirePresentAnswer(t, ctx, fixture.database, *statement.present, gotAnswer, wantAnswer)
				want, got = wantAnswer.rows, gotAnswer.rows
			} else if statement.sorted {
				want = documentSearchRows(t, ctx, fixture.database, statement.oracle, statement.oracleArgs(), nil)
				got = documentSearchRows(t, ctx, fixture.database, statement.statement, statement.arguments, seqScansOff)
				slices.Sort(want)
				slices.Sort(got)
				if !slices.Equal(got, want) {
					t.Fatalf("%s answered\n%v\nwant main's rows\n%v", statement.name, got, want)
				}
			} else {
				// This build's page carries total_capped last (searchPageAndTailReading), which
				// main's text predates, so its rows are compared without it.
				wantAnswer := readStatementAnswer(t, ctx, fixture.database, statement.oracle, statement.oracleArgs(), nil)
				gotAnswer := readStatementAnswer(t, ctx, fixture.database, statement.statement, statement.arguments, seqScansOff)
				want, got = wantAnswer.rows, gotAnswer.uncapped
				if !slices.Equal(got, want) {
					t.Fatalf("%s answered\n%v\nwant main's rows\n%v", statement.name, got, want)
				}
			}
			answer := strings.Join(want, "\n")
			for _, held := range statement.holds {
				if !strings.Contains(answer, held) {
					t.Fatalf("%s named nothing of %q, so the comparison decided nothing:\n%v", statement.name, held, want)
				}
			}
			for _, lacked := range statement.lacks {
				if strings.Contains(answer, lacked) || strings.Contains(strings.Join(got, "\n"), lacked) {
					t.Fatalf("%s named %q, which only an old version of a document holds:\n%v", statement.name, lacked, got)
				}
			}
		})
	}
}

// documentSearchQueries is a query of each shape documentSearchMatching reads differently: one
// lexeme, a conjunction and a disjunction of plain lexemes, which the chunks alone decide; a phrase,
// a negation, a weight, a prefix, a disjunction of conjunctions and a conjunction holding a
// disjunction, whose candidates are tested on their versions; a query with no word an index can
// answer; a word of an old version alone; and a query of no lexeme.
var documentSearchQueries = []string{
	`'zebra'`,
	`'zebra' & 'plateau'`,
	`'note' & 'zebra'`,
	`'herd' | 'quagga' | 'atlas'`,
	`'zebra' <-> 'sight'`,
	`'zebra' & !'plateau'`,
	`'zebra':D & 'sight'`,
	`'zeb':* & 'sight'`,
	`( 'zebra' & 'north' ) | 'herd'`,
	`'plateau' & ( 'zebra' | 'herd' )`,
	`!'survey'`,
	`'quagga'`,
	``,
}

// requireMatchingAnswersMains holds documentSearchMatching to main's read of document_search for each
// of documentSearchQueries: the same documents at the same versions, created_at and vectors, and the
// same count where its reader reads no vector.
func requireMatchingAnswersMains(t *testing.T, fixture documentSearchFixture) {
	t.Helper()
	ctx := context.Background()
	columns := `artifact_id::text, number, created_at, md5(search::text)`
	for _, query := range documentSearchQueries {
		want := documentSearchRows(t, ctx, fixture.database, `select `+columns+` from document_search where search @@ $1::tsquery order by 1`, []any{query}, nil)
		got := documentSearchRows(t, ctx, fixture.database, `select `+columns+` from `+documentSearchMatching("$1::tsquery")+` m order by 1`, []any{query}, nil)
		if !slices.Equal(got, want) {
			t.Errorf("documentSearchMatching(%q) answered\n%v\nwant main's rows\n%v", query, got, want)
		}
		var count int
		if err := fixture.database.Pool.QueryRow(ctx, `select count(*) from `+documentSearchMatching("$1::tsquery")+` m`, query).Scan(&count); err != nil {
			t.Fatalf("count documentSearchMatching(%q): %v", query, err)
		}
		if count != len(want) {
			t.Errorf("documentSearchMatching(%q) counted %d documents; want main's %d", query, count, len(want))
		}
	}
}

// documentSearchPlanNode is what artifactVersionsTestingATSQuery reads of one plan node: the
// relation and the index it reads and every condition the plan can write a match operator into.
// explaintest answers which index each scan reads and under which condition, which is the other
// half of the plan assertions above; the question here is a different one - whether any read of one
// named relation tests a tsquery - so it reads the conditions no index scan carries too.
type documentSearchPlanNode struct {
	NodeType    string                   `json:"Node Type"`
	Relation    string                   `json:"Relation Name"`
	Index       string                   `json:"Index Name"`
	IndexCond   string                   `json:"Index Cond"`
	RecheckCond string                   `json:"Recheck Cond"`
	Filter      string                   `json:"Filter"`
	JoinFilter  string                   `json:"Join Filter"`
	Plans       []documentSearchPlanNode `json:"Plans"`
}

// artifactVersionsTestingATSQuery names every node of the plan that tests a tsquery (@@) over a
// subtree reading artifact_versions that is not a read of a version a complete state names. The
// test is not always written on the scan: main's document arm reads the latest version through the
// unique key and tests `v.search @@ q.tsq` as the join filter of the lateral's Nested Loop, which
// names no relation of its own, so the condition is matched against the relations below it rather
// than against the node's own. A document read from its complete state is tested on its version's
// vector over the candidates the chunk GIN gave, or over every state for a query whose querytree is
// T, as the legacy GIN reads every row for it: the version is read beside, or below, a read of
// search_chunk_state or of the chunk GIN. The page's lateral still reads artifact_versions for
// the snippet's markdown, and tests no tsquery there, so the assertion is about the match and not
// about the table. The meaning arms read no artifact_versions at all
// (TestEverySearchStatementReadsEachGrowingTableThroughAnIndex).
func artifactVersionsTestingATSQuery(t *testing.T, planJSON json.RawMessage) []string {
	t.Helper()
	var root documentSearchPlanNode
	if err := json.Unmarshal(planJSON, &root); err != nil {
		t.Fatalf("decode the plan tree: %v", err)
	}
	stateKeyed := func(node documentSearchPlanNode) bool {
		return readsIndex(node, documentSearchChunkIndex) || readsRelation(node, "search_chunk_state")
	}
	var matched []string
	var walk func(node documentSearchPlanNode, keyed bool)
	walk = func(node documentSearchPlanNode, keyed bool) {
		for _, condition := range []string{node.IndexCond, node.RecheckCond, node.Filter, node.JoinFilter} {
			if strings.Contains(condition, "@@") && readsRelation(node, "artifact_versions") && !keyed && !stateKeyed(node) {
				matched = append(matched, fmt.Sprintf("%s, `%s`", node.NodeType, condition))
			}
		}
		for at, child := range node.Plans {
			besideAState := keyed
			for other, sibling := range node.Plans {
				besideAState = besideAState || (other != at && stateKeyed(sibling))
			}
			walk(child, besideAState)
		}
	}
	walk(root, false)
	return matched
}

// readsRelation reports whether node or its input tree reads relation.
func readsRelation(node documentSearchPlanNode, relation string) bool {
	if node.Relation == relation {
		return true
	}
	for _, child := range node.Plans {
		if readsRelation(child, relation) {
			return true
		}
	}
	return false
}

// readsIndex reports whether node or its input tree reads index.
func readsIndex(node documentSearchPlanNode, index string) bool {
	if node.Index == index {
		return true
	}
	for _, child := range node.Plans {
		if readsIndex(child, index) {
			return true
		}
	}
	return false
}

// documentSearchRows runs statement under settings and returns one string per row, in the order
// the statement answers them.
func documentSearchRows(t *testing.T, ctx context.Context, database *store.Store, statement string, arguments []any, settings []string) []string {
	t.Helper()
	read := []string{}
	runSearchStatement(t, ctx, database, statement, arguments, settings, func(row pgx.CollectableRow) error {
		values, err := row.Values()
		if err != nil {
			return err
		}
		read = append(read, fmt.Sprint(values...))
		return nil
	})
	return read
}

// runSearchStatement runs statement bound to arguments in a transaction of its own under
// settings, as the route runs a search's statement in the scan it opens (beginKeywordRead, beginMeaningRead), and
// hands each row to read, in the order the statement answers them.
func runSearchStatement(t *testing.T, ctx context.Context, database *store.Store, statement string, arguments []any, settings []string, read func(pgx.CollectableRow) error) {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the statement's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	runSearchStatementIn(t, ctx, tx, statement, arguments, settings, read)
}

// runSearchStatementIn is runSearchStatement's work in tx, a transaction its caller holds: it runs
// settings, then statement bound to arguments, and hands each row to read.
func runSearchStatementIn(t *testing.T, ctx context.Context, tx pgx.Tx, statement string, arguments []any, settings []string, read func(pgx.CollectableRow) error) {
	t.Helper()
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	rows, err := tx.Query(ctx, statement, arguments...)
	if err != nil {
		t.Fatalf("run the statement: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := read(rows); err != nil {
			t.Fatalf("read a row: %v", err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the statement's rows: %v", err)
	}
}
