//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	apiMoveSearch "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type documentSearchStatement struct {
	Name            string
	Statement       string
	Oracle          string
	Arguments       []any
	oracleArguments []any
	Present         *core.SearchParametersForTest
	Holds           []string
}

func (s documentSearchStatement) OracleArgs() []any {
	if s.oracleArguments != nil {
		return s.oracleArguments
	}
	return s.Arguments
}

func DocumentSearchSeen() []any {
	return core.AppendSearchOriginsForTest(context.Background(),
		[]any{refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(apitest.EveryProjectViewer)}, false)
}

func RelatedMatchesOver(t testing.TB, database *store.Store, project string, viewer model.Viewer, picked core.RelatedTermsForTest) core.RelatedMatchesForTest {
	t.Helper()
	matches, err := core.RelatedMatchKeywordsForTest(context.Background(), database.Pool, project, viewer, picked)
	if err != nil {
		t.Fatalf("match %s in %q: %v", picked.TSQuery, project, err)
	}
	return matches
}

type DocumentSearchFixture struct {
	handler  http.Handler
	Database *store.Store
	Embedder *apitest.FakeEmbedder
	Project  string
	IssueKey string
	spec     string
	notes    string
	atlas    string
}

func NewDocumentSearchFixture(t *testing.T) DocumentSearchFixture {
	t.Helper()
	fixture := SeedDocumentSearchFixture(t, "")
	apitest.DrainThenAnalyze(t, t.Context(), fixture.Database, "analyze")
	return fixture
}

func SeedDocumentSearchFixture(t *testing.T, sheetMarkdown string) DocumentSearchFixture {
	t.Helper()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		apitest.IssueEmbeddingText(apitest.DocumentSearchTitle, apitest.DocumentSearchSpec): apitest.AngledVector(0.9, 2),
		apitest.DocumentSearchNotesNew: apitest.AngledVector(0.8, 3),
	}}
	handler, database, _ := NewTestServer(t, TestServerOptions{Embedder: embedder})
	issue := apitest.CreateInteractionIssue(t, handler, "DOCS", apitest.DocumentSearchTitle, apitest.DocumentSearchSpec)
	notes := UploadIssueDocument(t, handler, issue.Key, "field-notes.md", apitest.DocumentSearchNotesOld)
	UploadIssueDocument(t, handler, issue.Key, "field-notes.md", apitest.DocumentSearchNotesNew)
	atlas := CreateProjectDocument(t, handler, "DOCS", "atlas.md", apitest.DocumentSearchAtlasText)

	comment := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "The zebra count is stable.",
	}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("create the comment: status=%d body=%s", comment.Code, comment.Body.String())
	}
	ask := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Count the zebra herd again?",
	}, "alice")
	if ask.Code != http.StatusCreated {
		t.Fatalf("create the ask: status=%d body=%s", ask.Code, ask.Body.String())
	}
	apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "The zebra survey is booked."}, "alice")

	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "OPS", "name": "Operations",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create the second project: status=%d body=%s", response.Code, response.Body.String())
	}
	CreateProjectDocument(t, handler, "OPS", "range-log.md", "# Range log\n\nZebra sightings on the plateau.\n")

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

	apitest.ProcessAllPending(t, database, embedder)
	return DocumentSearchFixture{
		handler: handler, Database: database, Embedder: embedder,
		Project: "DOCS", IssueKey: issue.Key, spec: issue.PrimaryArtifactID, notes: notes.ID, atlas: atlas.ID,
	}
}

func (f DocumentSearchFixture) Statements(t *testing.T) []documentSearchStatement {
	t.Helper()
	word := apitest.DocumentSearchWord
	mainSearchArguments := []any{word, f.Project, core.SearchDefaultLimitForTest, apiMoveSearch.FirstTermForTest(word), core.HeadlineOptionsForTest,
		0, contracts.SearchKindDepth, core.SearchFusionKForTest}
	subject := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: word, Project: f.Project, Limit: core.SearchDefaultLimitForTest, Viewer: apitest.EveryProjectViewer})
	ctx := context.Background()
	present := core.SearchKindsStatementsForTest(core.SearchKindsForTest(0))
	searchArguments := PresentKeywordArguments(t, ctx, f.Database, subject)
	meaningArguments := core.SearchMeaningQueryArgumentsForTest(ctx, subject, apitest.QueryVector(), f.Embedder.Identity())
	relatedKeyword, relatedMeaning := f.relatedArguments(t)
	mainRelatedKeyword, mainRelatedMeaning := f.relatedLexemeArgumentsFor(f.Project)
	documents := []string{f.notes, f.atlas}
	return []documentSearchStatement{
		{
			Name:            "search, keywords only",
			Statement:       core.SearchStatementsKeywordForTest(present),
			Oracle:          apitest.MainSearchQuery,
			Arguments:       searchArguments,
			oracleArguments: mainSearchArguments,
			Present:         &subject,
			Holds:           documents,
		},
		{
			Name:            "search, meaning and keywords",
			Statement:       core.SearchStatementsMeaningScopedForTest(present),
			Oracle:          apitest.MainAt4975SearchQueryMeaningScoped,
			Arguments:       PresentSearchArguments(t, ctx, f.Database, subject, meaningArguments),
			oracleArguments: apitest.MainAt4975Arguments(meaningArguments, true),
			Present:         &subject,
			Holds:           documents,
		},
		{
			Name:            "the related-item check's keyword stage",
			Statement:       core.RelatedKeywordQueryForTest,
			Oracle:          apitest.MainRelatedKeywordQuery,
			Arguments:       slices.Concat(relatedKeyword, DocumentSearchSeen()),
			oracleArguments: mainRelatedKeyword,
			Holds:           documents,
		},
		{
			Name:            "the related-item check's meaning stage",
			Statement:       core.RelatedMeaningScopedQueryForTest,
			Oracle:          apitest.MainAt4975RelatedMeaningScopedQuery,
			Arguments:       slices.Concat(relatedMeaning, DocumentSearchSeen()),
			oracleArguments: apitest.WithoutViewer(apitest.SearchArgumentsWithoutOrigins(slices.Concat(mainRelatedMeaning, DocumentSearchSeen()))),
			Holds:           documents,
		},
	}
}

func (f DocumentSearchFixture) meaningArguments() []any {
	return []any{embed.Literal(apitest.QueryVector()), core.SearchMeaningFloorForTest, f.Embedder.Identity()}
}

func (f DocumentSearchFixture) relatedArguments(t testing.TB) (keyword, meaning []any) {
	return f.RelatedArgumentsFor(t, f.Project)
}

func relatedFixtureTerms() core.RelatedTermsForTest {
	return core.RelatedTermsForTest{
		Terms:   []core.RelatedTermForTest{{Lexeme: apitest.DocumentSearchWord, IDF: 2.5}},
		TSQuery: "'" + apitest.DocumentSearchWord + "'",
	}
}

func relatedSearchArgumentsFor(project string) []any {
	word := apitest.DocumentSearchWord
	return []any{relatedFixtureTerms().TSQuery, project, core.SuggestionSearchDepthForTest, word, core.HeadlineOptionsForTest,
		0, contracts.SearchKindDepth, core.SearchFusionKForTest}
}

func (f DocumentSearchFixture) RelatedArgumentsFor(t testing.TB, project string) (keyword, meaning []any) {
	t.Helper()
	search := relatedSearchArgumentsFor(project)
	matches := core.RelatedMatchesArgumentsForTest(RelatedMatchesOver(t, f.Database, project, apitest.EveryProjectViewer, relatedFixtureTerms()))
	return slices.Concat(search, matches), slices.Concat(search, f.meaningArguments(), matches)
}

func (f DocumentSearchFixture) relatedLexemeArgumentsFor(project string) (keyword, meaning []any) {
	search := relatedSearchArgumentsFor(project)
	lexemes, weights := []string{apitest.DocumentSearchWord}, []float64{2.5}
	return slices.Concat(search, []any{lexemes, weights}),
		slices.Concat(search, f.meaningArguments(), []any{lexemes, weights})
}
