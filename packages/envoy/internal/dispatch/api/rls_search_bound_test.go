package api

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAFullMembersSearchAnswersWithinItsBoundWhileAProjectIsPrivate (INFRA-6168 R5): one private
// project that a search does not touch makes no full member's search outrun its bound. Bob, a full
// member, searches the deployment with no project filter for a word only two issues of PUBA hold,
// a full search with its meaning statement (the test embedder answers the word), while PUBA holds
// 1,200 documents, first with every project public and then once SHUT, which no search here names,
// is private. Each search answers 200 within searchStatementBound, not degraded, with the two
// issues, and the private phase answers the hits the public phase did.
//
// The bulk is written as SQL, as document_search_test.go writes its own, and the planner is left
// with no statistics, as on a database no ANALYZE has reached. The keyword statement's document
// arm took its candidate function's matches from a call in its FROM list, whose place among the
// arm's joins the planner chose: it put the 1,200 documents outside a nested loop and called
// dispatch_document_matches once for each, and with SHUT private each call ran the document
// rule on every document, so the statement ran 29 s and the search answered 503 SEARCH_TIMEOUT.
// The arm now takes them from a materialized CTE, run once for the statement (matchedOnce).
func TestAFullMembersSearchAnswersWithinItsBoundWhileAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	const word = "quillbbai"
	embedder := &fakeEmbedder{vectors: map[string][]float32{word: queryVector()}}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into people (email, member_kind) values ('bob', 'full') on conflict (email) do update set member_kind = excluded.member_kind`); err != nil {
		t.Fatalf("seed bob: %v", err)
	}
	for _, key := range []string{"SHUT", "PUBA"} {
		if created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": key, "name": "The " + key + " project"}, "alice"); created.Code != http.StatusCreated {
			t.Fatalf("create project %s: %d %s", key, created.Code, created.Body.String())
		}
	}
	var issues []string
	for _, topic := range []string{"harbour wall", "lamp oil"} {
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "PUBA", "title": "The " + word + " " + topic, "force": true,
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("file the %s issue: %d %s", topic, created.Code, created.Body.String())
		}
		issues = append(issues, decodeBody[model.Issue](t, created).Key)
	}
	for _, bulk := range []struct{ what, statement string }{
		{"the project's documents", `
			insert into artifacts (project_key, slug, name, kind, created_by)
			select 'PUBA', 'survey-' || n, 'Survey ' || n || '.md', 'doc', '{"kind":"user","id":"alice"}'
			from generate_series(1, 1200) n
		`},
		{"their versions", `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select a.id, 1, '# ' || a.name || chr(10) || chr(10) || 'Routine survey notes for the northern sector, sheet ' || a.slug || '.' || chr(10), '[]'
			from artifacts a where a.slug like 'survey-%'
		`},
	} {
		if _, err := database.Pool.Exec(ctx, bulk.statement); err != nil {
			t.Fatalf("seed %s: %v", bulk.what, err)
		}
	}
	processAllPending(t, database, embedder)
	slices.Sort(issues)

	type answer struct {
		status   int
		took     time.Duration
		degraded string
		hits     []string
	}
	search := func(t *testing.T, phase string) answer {
		t.Helper()
		began := time.Now()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/search-results?q="+word, nil, "bob")
		got := answer{status: response.Code, took: time.Since(began)}
		if response.Code != http.StatusOK {
			t.Fatalf("bob's search of %q with %s answered %d in %s: %s, want 200 within %s",
				word, phase, response.Code, got.took, cutBody(response.Body.String()), searchStatementBound)
		}
		page := decodeBody[searchResultsV2](t, response)
		got.degraded = page.Degraded
		for _, item := range page.Items {
			got.hits = append(got.hits, item.ID)
		}
		slices.Sort(got.hits)
		t.Logf("bob's search with %s answered 200 in %s, degraded %q, hits %v", phase, got.took, got.degraded, got.hits)
		if got.took >= searchStatementBound || got.degraded != "" || !slices.Equal(got.hits, issues) {
			t.Errorf("bob's search with %s answered in %s, degraded %q, with %v; want within %s, not degraded, with %v",
				phase, got.took, got.degraded, got.hits, searchStatementBound, issues)
		}
		return got
	}
	public := search(t, "every project public")
	makeRLSPrivate(t, database, deps.Events, "SHUT")
	private := search(t, "SHUT private")
	if !slices.Equal(private.hits, public.hits) || private.degraded != public.degraded {
		t.Errorf("bob's search with SHUT private answered %v (degraded %q), with every project public %v (degraded %q): want the same",
			private.hits, private.degraded, public.hits, public.degraded)
	}
}
