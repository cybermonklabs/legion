package api

import (
	"cmp"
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

const (
	// documentSearchWord is in the latest version of two of the project's documents, and in its
	// issue, a comment, an ask and a message, so every arm of the keyword union answers it.
	documentSearchWord = "zebra"
	// documentSearchOldWord is in one document's first version and nowhere else. Search reads
	// only the latest version of a document, so no statement may answer it.
	documentSearchOldWord = "quagga"
)

// documentSearchStatement is one of R1's statements: the package's own text, the oracle it
// is held against (document_search_oracle_test.go, search_oracle_test.go), and the arguments
// each is run with. sorted says the statement declares no order of its own, so its rows are
// compared as a set; holds and lacks are what the rows must and must not name, which is what
// says the comparison decided something rather than comparing two empty answers. A statement the
// plan assertion alone reads (excludingStatements, matchStatements) carries no oracle and no
// holds: the equality test runs the statements that have one. present is the search of a
// statement of the present, which takes its keyword candidates from the bm25 read of that search
// (readBM25), and nil for the related-item check's and the probe's. searchItems says the
// statement is the related-item check's match (relatedKeywordMatchesQuery), which matches
// search_items (relatedKeywordMatches) and no
// document_search vector; boundMatches says it is one of the check's eight statements, whose
// keyword legs read the match's rows from their arguments (relatedOpener) and no table.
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
	searchItems     bool
	boundMatches    bool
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

// relatedMatchesOver is what the related-item check's match (relatedMatchKeywords) answers on
// database for a check of project, read for viewer, that chose picked: the rows each of the
// check's eight statements is bound with after its own parameters (relatedMatches.arguments).
func relatedMatchesOver(t testing.TB, database *store.Store, project string, viewer model.Viewer, picked relatedTerms) relatedMatches {
	t.Helper()
	matches, err := relatedMatchKeywords(context.Background(), database.Pool, project, viewer, picked)
	if err != nil {
		t.Fatalf("match %s in %q: %v", picked.TSQuery, project, err)
	}
	return matches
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

// statements is R1's statements, each with the arguments its caller passes: search's two of the
// present with runKeywordSearch's and runMeaningSearch's, the bm25 read's answer among them
// (presentSearchArguments), and the related-item check's two with relatedSearch's. The check's two
// are the shape a check leaving nothing out runs; the shape every write runs is
// excludingStatements below, which the plan assertion reads beside these.
func (f documentSearchFixture) statements(t *testing.T) []documentSearchStatement {
	t.Helper()
	word := documentSearchWord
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
	relatedKeyword, relatedMeaning := f.relatedArguments(t)
	mainRelatedKeyword, mainRelatedMeaning := f.relatedLexemeArgumentsFor(f.project)
	// The check's meaning statement binds the meaning vector choice of a check of the fixture's
	// project after every other argument (relatedMeaningSearch).
	checkScope := searchParameters{project: f.project, viewer: everyProjectViewer}
	relatedMeaningBound := withMeaningVectorChoice(t, ctx, f.database, checkScope, slices.Concat(relatedMeaning, documentSearchSeen()))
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
			arguments:       withMeaningVectorChoice(t, ctx, f.database, subject, presentSearchArguments(t, ctx, f.database, subject, meaningArguments)),
			oracleArguments: mainAt4975Arguments(meaningArguments, true),
			present:         &subject,
			holds:           documents,
		},
		{
			// Main's text matches the lexemes itself, where this build's statement reads the rows
			// its match answered (relatedOpener), so main's binds the lexemes and their idf.
			name:            "the related-item check's keyword stage",
			statement:       relatedKeywordQuery,
			oracle:          mainRelatedKeywordQuery,
			arguments:       slices.Concat(relatedKeyword, documentSearchSeen()),
			oracleArguments: mainRelatedKeyword,
			boundMatches:    true,
			holds:           documents,
		},
		{
			name:            "the related-item check's meaning stage",
			statement:       relatedMeaningScopedQuery,
			oracle:          mainAt4975RelatedMeaningScopedQuery,
			arguments:       relatedMeaningBound,
			oracleArguments: withoutViewer(searchArgumentsWithoutOrigins(slices.Concat(mainRelatedMeaning, documentSearchSeen()))),
			boundMatches:    true,
			holds:           documents,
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
func (f documentSearchFixture) relatedArguments(t testing.TB) (keyword, meaning []any) {
	return f.relatedArgumentsFor(t, f.project)
}

// relatedFixtureTerms is the one term every related-item check over this fixture chooses. The
// check's $1 is a tsquery already built (relatedQOpener), never re-stemmed, so it is written here
// as the picker writes it.
func relatedFixtureTerms() relatedTerms {
	return relatedTerms{
		Terms:   []relatedTerm{{Lexeme: documentSearchWord, IDF: 2.5}},
		TSQuery: "'" + documentSearchWord + "'",
	}
}

// relatedSearchArgumentsFor is search's own eight parameters as relatedSearch binds them for a
// check of project (every project when empty) that chose relatedFixtureTerms.
func relatedSearchArgumentsFor(project string) []any {
	word := documentSearchWord
	return []any{relatedFixtureTerms().TSQuery, project, suggestionSearchDepth, word, headlineOptions,
		0, contracts.SearchKindDepth, searchFusionK}
}

// relatedArgumentsFor is what relatedSearch passes the related-item check's keyword and meaning
// statements over this fixture for a check of project (every project when empty): search's own
// eight, the meaning stage's further three, and last the rows the check's match answers over the
// fixture for its one term (relatedMatchesOver). Both shapes of each statement are run with them,
// so the plain pair and the excluding pair differ in the filter and in nothing else.
func (f documentSearchFixture) relatedArgumentsFor(t testing.TB, project string) (keyword, meaning []any) {
	t.Helper()
	search := relatedSearchArgumentsFor(project)
	matches := relatedMatchesOver(t, f.database, project, everyProjectViewer, relatedFixtureTerms()).arguments()
	return slices.Concat(search, matches), slices.Concat(search, f.meaningArguments(), matches)
}

// relatedLexemeArgumentsFor is relatedArgumentsFor as main's texts of the check's statements take
// it: the chosen lexemes and their idf in place of the matched rows, since each of main's
// statements matches the lexemes itself.
func (f documentSearchFixture) relatedLexemeArgumentsFor(project string) (keyword, meaning []any) {
	search := relatedSearchArgumentsFor(project)
	lexemes, weights := []string{documentSearchWord}, []float64{2.5}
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
func (f documentSearchFixture) excludingStatements(t testing.TB) []documentSearchStatement {
	keyword, meaning := f.relatedArguments(t)
	owners := []any{[]string{"issue:" + f.issueKey}}
	// The meaning statement binds the meaning vector choice of a check of the fixture's project
	// after every other argument (relatedMeaningSearch).
	meaning = withMeaningVectorChoice(t, context.Background(), f.database,
		searchParameters{project: f.project, viewer: everyProjectViewer}, slices.Concat(meaning, owners, documentSearchSeen()))
	return []documentSearchStatement{
		{
			name:         "the related-item check's keyword stage, excluding its own issue",
			statement:    relatedKeywordExcludingQuery,
			arguments:    slices.Concat(keyword, owners, documentSearchSeen()),
			boundMatches: true,
		},
		{
			// The scoped shape, as the plain pair above is: these arguments bind the fixture's
			// project (relatedMeaningStatementFor).
			name:         "the related-item check's meaning stage, excluding its own issue",
			statement:    relatedMeaningScopedExcludingQuery,
			arguments:    meaning,
			boundMatches: true,
		},
	}
}

// matchStatements is the related-item check's match (relatedKeywordMatchesQuery), the one read of
// search_items both of its stages take their keyword rows from, bound as relatedMatchKeywords
// binds it for a check of the fixture's project.
func (f documentSearchFixture) matchStatements() []documentSearchStatement {
	return []documentSearchStatement{{
		name:        "the related-item check's match",
		statement:   relatedKeywordMatchesQuery,
		arguments:   relatedMatchArguments(f.project, everyProjectViewer, relatedFixtureTerms()),
		searchItems: true,
	}}
}

// A1. Each statement of R1 reaches its document arm through document_search's GIN index, and no
// read of artifact_versions in its plan tests a tsquery: that test is what the new table exists
// to move off a table no index can serve. Naming the index is the assertion, not merely the
// absence of a sequential scan - a scan can carry an index condition on a column its index does
// not lead with and still read the whole index - so the scan's condition is held to the index's
// own first key column too. Sequential scans are off for the plan: a fixture this small is read
// faster whole than through any index, so this says the statement's shape permits the index scan,
// which is the claim under test.
//
// A search of the present matches no document through document_search:
// its bm25 read ranks search_items, every kind's item in one table, and its statement joins the
// read's answer to artifacts. So search's three statements are held to that instead
// (requirePresentSearchReads): the bm25 read reaches search_items through an ordered scan of each
// of its bm25 indexes, the capped count through search_items_search alone, and the statement reads
// no search_items row but by key or word, and tests no tsquery against artifact_versions.
//
// The related-item check matches search_items too, through one match of its vector
// (relatedKeywordMatches) in a statement of its own, relatedKeywordMatchesQuery (matchStatements),
// so that statement is held to search_items' GIN index (searchBM25CountIndex) under the same
// first-key condition, in place of document_search's. The check's statements read the match's
// rows from their arguments, so each is held to reading no row of search_items at all: the match
// is the check's one read of that table. Each is read in both shapes, since both are statements
// production runs: the plain pair, and the pair whose kinds CTE filters the owners the check leaves
// out (excludingStatements), which is what every write runs.
func TestEveryDocumentArmSearchesTheDocumentSearchIndex(t *testing.T) {
	t.Parallel()
	fixture := newDocumentSearchFixture(t)
	firstKeys := explaintest.NewIndexKeys(fixture.database.Pool)
	for _, statement := range slices.Concat(fixture.statements(t), fixture.excludingStatements(t), fixture.matchStatements()) {
		t.Run(statement.name, func(t *testing.T) {
			plan := planWithoutSeqScans(t, fixture.database, statement.statement, statement.arguments...)
			switch {
			case statement.present != nil:
				requirePresentSearchReads(t, context.Background(), fixture.database, statement.name, *statement.present, plan,
					"set local enable_seqscan = off")
			case statement.searchItems:
				firstKeys.RequireIndexKeyed(t, plan, searchBM25CountIndex, statement.name, explaintest.CondRequired)
			case statement.boundMatches:
				requireNoSearchItemsRead(t, statement.name, plan)
			default:
				firstKeys.RequireIndexKeyed(t, plan, documentSearchIndex, statement.name, explaintest.CondRequired)
			}
			if matched := artifactVersionsTestingATSQuery(t, plan); len(matched) > 0 {
				t.Fatalf("%s still tests a tsquery against artifact_versions at %s:\n%s",
					statement.name, strings.Join(matched, ", "), plan)
			}
		})
	}
}

// requireNoSearchItemsRead holds plan, the plan of one of the related-item check's eight
// statements, to reading no row of search_items: the check's match (relatedKeywordMatchesQuery)
// read the rows the statement is bound with, and a second read of the table would be the match
// run again. A Bitmap Index Scan names no relation, but the Bitmap Heap Scan above it names the
// table it reads, so every read of the table names it.
func requireNoSearchItemsRead(t testing.TB, name string, plan json.RawMessage) {
	t.Helper()
	for _, scan := range explaintest.Scans(t, plan) {
		if scan.Relation == "search_items" {
			t.Fatalf("%s reads search_items (%s), which the check's match has already read for it:\n%s",
				name, cmp.Or(scan.Index, "no index"), explaintest.Outline(t, plan))
		}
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
	fixture := newDocumentSearchFixture(t)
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

// documentSearchPlanNode is what artifactVersionsTestingATSQuery reads of one plan node: the
// relation it reads and every condition the plan can write a match operator into. explaintest
// answers which index each scan reads and under which condition, which is the other half of the
// plan assertions above; the question here is a different one - whether any read of one named
// relation tests a tsquery - so it reads the conditions no index scan carries too.
type documentSearchPlanNode struct {
	NodeType    string                   `json:"Node Type"`
	Relation    string                   `json:"Relation Name"`
	IndexCond   string                   `json:"Index Cond"`
	RecheckCond string                   `json:"Recheck Cond"`
	Filter      string                   `json:"Filter"`
	JoinFilter  string                   `json:"Join Filter"`
	Plans       []documentSearchPlanNode `json:"Plans"`
}

// artifactVersionsTestingATSQuery names every node of the plan that tests a tsquery (@@) over a
// subtree reading artifact_versions. The test is not always written on the scan: main's document
// arm reads the latest version through the unique key and tests `v.search @@ q.tsq` as the join
// filter of the lateral's Nested Loop, which names no relation of its own, so the condition is
// matched against the relations below it rather than against the node's own. The page's lateral
// still reads artifact_versions for the snippet's markdown, and tests no tsquery there, so the
// assertion is about the match and not about the table. The meaning arms read no
// artifact_versions at all (TestEverySearchStatementReadsEachGrowingTableThroughAnIndex).
func artifactVersionsTestingATSQuery(t *testing.T, planJSON json.RawMessage) []string {
	t.Helper()
	var root documentSearchPlanNode
	if err := json.Unmarshal(planJSON, &root); err != nil {
		t.Fatalf("decode the plan tree: %v", err)
	}
	var matched []string
	var walk func(node documentSearchPlanNode)
	walk = func(node documentSearchPlanNode) {
		for _, condition := range []string{node.IndexCond, node.RecheckCond, node.Filter, node.JoinFilter} {
			if strings.Contains(condition, "@@") && readsRelation(node, "artifact_versions") {
				matched = append(matched, fmt.Sprintf("%s, `%s`", node.NodeType, condition))
			}
		}
		for _, child := range node.Plans {
			walk(child)
		}
	}
	walk(root)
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
