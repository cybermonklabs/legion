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

const documentSearchIndex = "document_search_vector"

const (
	documentSearchWord         = "zebra"
	documentSearchDocumentWord = "plateau"
	documentSearchOldWord      = "quagga"
)

type documentSearchStatement struct {
	name            string
	statement       string
	oracle          string
	arguments       []any
	oracleArguments []any
	present         *searchParameters
	sorted          bool
	holds           []string
	lacks           []string
}

func (s documentSearchStatement) oracleArgs() []any {
	if s.oracleArguments != nil {
		return s.oracleArguments
	}
	return s.arguments
}

func documentSearchSeen() []any {
	return appendSearchOrigins(context.Background(),
		[]any{refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(everyProjectViewer)}, false)
}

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
	fixture := seedDocumentSearchFixture(t, "")
	drainThenAnalyze(t, t.Context(), fixture.database, "analyze")
	return fixture
}

func seedDocumentSearchFixture(t *testing.T, sheetMarkdown string) documentSearchFixture {
	t.Helper()
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(documentSearchTitle, documentSearchSpec): angledVector(0.9, 2),
		documentSearchNotesNew: angledVector(0.8, 3),
	}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "DOCS", documentSearchTitle, documentSearchSpec)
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

	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "OPS", "name": "Operations",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create the second project: status=%d body=%s", response.Code, response.Body.String())
	}
	createProjectDocument(t, handler, "OPS", "range-log.md", "# Range log\n\nZebra sightings on the plateau.\n")

	ctx := t.Context()
	const sheets = 2000
	if _, err := database.Pool.Exec(ctx, `
		insert into artifacts (project_key, slug, name, kind, created_by)
		select 'DOCS', 'sheet-' || n, 'Sheet ' || n || '.md', 'doc', '{"kind":"user","id":"alice"}'
		from generate_series(1, $1::integer) n`, sheets); err != nil {
		t.Fatalf("seed the other documents: %v", err)
	}
	batchSize := sheets
	if sheetMarkdown != "" {
		// Build the larger vectors in batches within the database's statement deadline.
		batchSize = 250
	}
	for first := 1; first <= sheets; first += batchSize {
		last := min(sheets, first+batchSize-1)
		written, err := database.Pool.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select a.id, 1, coalesce(nullif($1::text, ''),
			       '# ' || a.name || chr(10) || chr(10) || 'Routine survey notes for the northern sector, sheet ' || a.slug || '.' || chr(10)), '[]'
			from generate_series($2::integer, $3::integer) n
			join artifacts a on a.project_key = 'DOCS' and a.slug = 'sheet-' || n`,
			sheetMarkdown, first, last)
		if err != nil {
			t.Fatalf("seed sheet versions %d to %d: %v", first, last, err)
		}
		if want := int64(last - first + 1); written.RowsAffected() != want {
			t.Fatalf("seed sheet versions %d to %d: wrote %d versions, want %d", first, last, written.RowsAffected(), want)
		}
	}

	processAllPending(t, database, embedder)
	return documentSearchFixture{
		handler: handler, database: database, embedder: embedder,
		project: "DOCS", issueKey: issue.Key, spec: issue.PrimaryArtifactID, notes: notes.ID, atlas: atlas.ID,
	}
}

func (f documentSearchFixture) statements(t *testing.T) []documentSearchStatement {
	t.Helper()
	word := documentSearchWord
	probeLexemes := []string{word, documentSearchDocumentWord, documentSearchOldWord}
	mainSearchArguments := []any{word, f.project, searchDefaultLimit, firstTerm(word), headlineOptions,
		0, contracts.SearchKindDepth, searchFusionK}
	subject := searchParameters{text: word, project: f.project, limit: searchDefaultLimit, viewer: everyProjectViewer}
	ctx := context.Background()
	present := searchKinds(0).statements()
	searchArguments := presentKeywordArguments(t, ctx, f.database, subject)
	meaningArguments := searchMeaningQueryArguments(ctx, subject, queryVector(), f.embedder.Identity())
	relatedKeyword, relatedMeaning := f.relatedArguments()
	documents := []string{f.notes, f.atlas}
	return []documentSearchStatement{
		{
			name:            "search, keywords only",
			statement:       present.keyword,
			oracle:          mainSearchQuery,
			arguments:       searchArguments,
			oracleArguments: mainSearchArguments,
			present:         &subject,
			holds:           documents,
		},
		{
			name:            "search, meaning and keywords",
			statement:       present.meaningScoped,
			oracle:          mainAt4975SearchQueryMeaningScoped,
			arguments:       withMovedArguments(presentSearchArguments(t, ctx, f.database, subject, meaningArguments)),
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
			name:            "the related-item check's meaning stage",
			statement:       relatedMeaningScopedQuery,
			oracle:          mainAt4975RelatedMeaningScopedQuery,
			arguments:       slices.Concat(relatedMeaning, documentSearchSeen(), movedCommentArguments(nil)),
			oracleArguments: withoutViewer(searchArgumentsWithoutOrigins(slices.Concat(relatedMeaning, documentSearchSeen()))),
			holds:           documents,
		},
		{
			name:      "the related-terms probe",
			statement: relatedProbeSQL,
			oracle:    mainRelatedProbeSQL,
			arguments: []any{f.project, probeLexemes, "", (*string)(nil)},
			sorted:    true,
			holds:     []string{documentSearchWord, documentSearchDocumentWord},
			lacks:     []string{documentSearchOldWord},
		},
	}
}

func (f documentSearchFixture) meaningArguments() []any {
	return []any{embed.Literal(queryVector()), searchMeaningFloor, f.embedder.Identity()}
}

func (f documentSearchFixture) relatedArguments() (keyword, meaning []any) {
	return f.relatedArgumentsFor(f.project)
}

func (f documentSearchFixture) relatedArgumentsFor(project string) (keyword, meaning []any) {
	word := documentSearchWord
	search := []any{"'" + word + "'", project, suggestionSearchDepth, word, headlineOptions,
		0, contracts.SearchKindDepth, searchFusionK}
	lexemes, weights := []string{word}, []float64{2.5}
	return slices.Concat(search, []any{lexemes, weights}),
		slices.Concat(search, f.meaningArguments(), []any{lexemes, weights})
}

func (f documentSearchFixture) excludingStatements() []documentSearchStatement {
	keyword, meaning := f.relatedArguments()
	owners := []any{[]string{"issue:" + f.issueKey}}
	return []documentSearchStatement{
		{
			name:      "the related-item check's keyword stage, excluding its own issue",
			statement: relatedKeywordExcludingQuery,
			arguments: slices.Concat(keyword, owners, documentSearchSeen()),
		},
		{
			name:      "the related-item check's meaning stage, excluding its own issue",
			statement: relatedMeaningScopedExcludingQuery,
			arguments: slices.Concat(meaning, owners, documentSearchSeen(), movedCommentArguments(nil)),
		},
	}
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
// The related-item check's two statements are read in both shapes, since both are statements
// production runs: the plain pair, and the pair whose kinds CTE filters the owners the check
// leaves out (excludingStatements), which is what every write runs. The filter wraps the arms
// in a derived table, so it is the shape whose plan could stop reaching the index.
// If this test fails because it is brittle, delete it.
func TestEveryDocumentArmSearchesTheDocumentSearchIndex(t *testing.T) {
	t.Parallel()
	fixture := newDocumentSearchFixture(t)
	firstKeys := explaintest.NewIndexKeys(fixture.database.Pool)
	for _, statement := range slices.Concat(fixture.statements(t), fixture.excludingStatements()) {
		t.Run(statement.name, func(t *testing.T) {
			plan := planWithoutSeqScans(t, fixture.database, statement.statement, statement.arguments...)
			if statement.present != nil {
				requirePresentSearchReads(t, context.Background(), fixture.database, statement.name, *statement.present, plan,
					"set local enable_seqscan = off")
			} else {
				firstKeys.RequireIndexKeyed(t, plan, documentSearchIndex, statement.name, explaintest.CondRequired)
			}
			if matched := artifactVersionsTestingATSQuery(t, plan); len(matched) > 0 {
				t.Fatalf("%s still tests a tsquery against artifact_versions at %s:\n%s",
					statement.name, strings.Join(matched, ", "), plan)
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
// If this test fails because it is brittle, delete it.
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
				requirePresentAnswer(t, ctx, fixture.database, *statement.present, gotAnswer, wantAnswer, nil, false)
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
				want = readStatementAnswer(t, ctx, fixture.database, statement.oracle, statement.oracleArgs(), nil).rows
				got = pageRowsAsMain(t, ctx, fixture.database, statement.statement, statement.arguments, seqScansOff)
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

type documentSearchPlanNode struct {
	NodeType    string                   `json:"Node Type"`
	Relation    string                   `json:"Relation Name"`
	IndexCond   string                   `json:"Index Cond"`
	RecheckCond string                   `json:"Recheck Cond"`
	Filter      string                   `json:"Filter"`
	JoinFilter  string                   `json:"Join Filter"`
	Plans       []documentSearchPlanNode `json:"Plans"`
}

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

func pageRowsAsMain(t *testing.T, ctx context.Context, database *store.Store, statement string, arguments []any, settings []string) []string {
	t.Helper()
	read := []string{}
	runSearchStatement(t, ctx, database, statement, arguments, settings, func(row pgx.CollectableRow) error {
		values, err := row.Values()
		if err != nil {
			return err
		}
		fields := row.FieldDescriptions()
		kept := make([]any, 0, len(values))
		for at := range len(values) - 1 {
			if !slices.Contains(searchPageAddedColumns, fields[at].Name) {
				kept = append(kept, values[at])
			}
		}
		read = append(read, fmt.Sprint(kept...))
		return nil
	})
	return read
}

func runSearchStatement(t *testing.T, ctx context.Context, database *store.Store, statement string, arguments []any, settings []string, read func(pgx.CollectableRow) error) {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the statement's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	runSearchStatementIn(t, ctx, tx, statement, arguments, settings, read)
}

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
