//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func DocumentSearchSeen() []any {
	return searchkit.AppendSearchOriginsForTest(context.Background(),
		[]any{refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(apitest.EveryProjectViewer)}, false)
}

func RelatedMatchesOver(t testing.TB, database *store.Store, project string, viewer model.Viewer, picked searchkit.RelatedTerms) searchkit.RelatedMatches {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the match of %s in %q: %v", picked.TSQuery, project, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	matches, err := searchkit.RelatedMatchKeywordsForTest(ctx, tx, project, viewer, picked)
	if err != nil {
		t.Fatalf("match %s in %q: %v", picked.TSQuery, project, err)
	}
	return matches
}

type DocumentSearchFixture struct {
	Database *store.Store
	Embedder *apitest.FakeEmbedder
	Project  string
}

func SeedDocumentSearchFixture(t *testing.T, sheetMarkdown string) DocumentSearchFixture {
	t.Helper()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		apitest.IssueEmbeddingText(apitest.DocumentSearchTitle, apitest.DocumentSearchSpec): apitest.AngledVector(0.9, 2),
		apitest.DocumentSearchNotesNew: apitest.AngledVector(0.8, 3),
	}}
	handler, database, _ := NewTestServer(t, TestServerOptions{Embedder: embedder})
	issue := apitest.CreateInteractionIssue(t, handler, "DOCS", apitest.DocumentSearchTitle, apitest.DocumentSearchSpec)
	UploadIssueDocument(t, handler, issue.Key, "field-notes.md", apitest.DocumentSearchNotesOld)
	UploadIssueDocument(t, handler, issue.Key, "field-notes.md", apitest.DocumentSearchNotesNew)
	CreateProjectDocument(t, handler, "DOCS", "atlas.md", apitest.DocumentSearchAtlasText)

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
	const sheetsPerStatement = 250
	for first := 1; first <= sheets; first += sheetsPerStatement {
		last := min(sheets, first+sheetsPerStatement-1)
		written, err := database.Pool.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select a.id, 1, $1::text, '[]'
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

	storetest.MakeVersionWords(t, database)
	apitest.ProcessAllPending(t, database, embedder)
	return DocumentSearchFixture{Database: database, Embedder: embedder, Project: "DOCS"}
}
