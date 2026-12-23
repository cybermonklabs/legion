package api

import (
	"context"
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
)

const (
	// documentSearchWord is in the latest version of two of the project's documents, and in its
	// issue, a comment, an ask and a message, so every arm of the keyword union answers it.
	documentSearchWord = "zebra"
	// documentSearchOldWord is in one document's first version and nowhere else. Search reads
	// only the latest version of a document, so no statement may answer it.
	documentSearchOldWord = "quagga"
)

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
			holds:           documents,
		},
		{
			name:            "the related-item check's meaning stage",
			statement:       relatedMeaningScopedBeforeFillStatement.plain,
			oracle:          mainAt4975RelatedMeaningScopedQuery,
			arguments:       relatedMeaningBound,
			oracleArguments: withoutViewer(searchArgumentsWithoutOrigins(slices.Concat(mainRelatedMeaning, documentSearchSeen()))),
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
