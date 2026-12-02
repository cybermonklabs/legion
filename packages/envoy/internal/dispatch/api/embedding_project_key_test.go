package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// embeddingProjectKinds is every kind of embeddings row this release writes: the four window
// kinds the block-index tick's window arm writes (refs.WriteItemWindows,
// refs.WriteDocumentWindows) and the whole-text row the issue arm reads, which 0140's two
// triggers write. Each is read by a meaning arm under `e.project_key = $2` when the search
// names a project (searchQueryMeaningScoped), so a row of any of them left unlabelled is a row
// no project-scoped meaning search can return.
var embeddingProjectKinds = []string{"comment_block", "document_block", "message_block", "ask_part", "issue"}

// A write of each kind, and then no row of any of them carries a null project_key. This is what
// holds every write path to the column: the two enqueue functions migration 20261109120000
// replaced (embeddings_enqueue and embeddings_enqueue_window, which every window and every
// issue row goes through) and the coverage pass's own insert (embedqueue's insertMissingIssues).
// A path added later that writes a row by hand, or an enqueue that stops setting the column,
// fails here with the kind it left behind.
//
// It also reads the value, not merely its presence: a window labelled with another project's
// key would be as invisible to the project that owns it as a null one, and no count of nulls
// would say so.
func TestEveryWrittenEmbeddingRowCarriesItsProject(t *testing.T) {
	t.Parallel()
	const project = "LABL"
	embedder := &fakeEmbedder{vectors: map[string][]float32{}}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, project, "A labelled issue", "Body text.")
	createThreadComment(t, handler, issue.Key, map[string]any{"body": "A remark to window."}, "alice")
	createIssueMessage(t, handler, issue.Key, map[string]any{"body": "A message to window."}, "alice")
	createIssueAsk(t, handler, issue.Key, "A question to window?")
	uploadSearchDocument(t, handler, issue.Key, "notes.md", "A document to window.\n")
	// A project document and a comment on it: both stand on no issue, so their project is the
	// document's own rather than an issue's, which is the other half of
	// embeddings_owner_project_key's rule for each of those two kinds.
	loose := createProjectDocument(t, handler, project, "Design notes", "# Design notes\n\nA passage to window.\n")
	onDocument := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+loose.ID+"/comments", map[string]any{
		"body":   "A remark on the document, standing on no issue.",
		"anchor": map[string]string{"artifact": loose.Slug, "quote": "passage"},
		"actor":  sessionActor(),
	})
	if onDocument.Code != http.StatusCreated {
		t.Fatalf("comment on the project document: status=%d body=%s", onDocument.Code, onDocument.Body.String())
	}
	documentComment := decodeBody[model.Comment](t, onDocument)
	// The writes record each owner's blocks; the windows of those blocks are the tick's.
	windowOwedOwners(t, deps)

	ctx := context.Background()
	for _, kind := range embeddingProjectKinds {
		var rows, labelled int
		if err := database.Pool.QueryRow(ctx, `
			select count(*), count(*) filter (where project_key = $2) from embeddings where kind = $1
		`, kind, project).Scan(&rows, &labelled); err != nil {
			t.Fatalf("read the %s rows: %v", kind, err)
		}
		if rows == 0 {
			t.Fatalf("no %s row was written, so this test proves nothing about that kind", kind)
		}
		if labelled != rows {
			t.Errorf("%d of the %d %s rows carry project_key %q; the rest carry another project or none",
				labelled, rows, kind, project)
		}
	}
	// Named on their own, so a rule that labelled only the owners reached through an issue
	// would fail here rather than passing on the counts above.
	for _, owner := range []struct{ kind, key string }{
		{"document_block", loose.ID},
		{"comment_block", "comment/" + documentComment.ID},
	} {
		var windows, labelled int
		if err := database.Pool.QueryRow(ctx, `
			select count(*), count(*) filter (where project_key = $3) from embeddings
			where kind = $1 and split_part(id, '#', 1) = $2
		`, owner.kind, owner.key, project).Scan(&windows, &labelled); err != nil {
			t.Fatalf("read the %s windows of %s: %v", owner.kind, owner.key, err)
		}
		if windows == 0 || labelled != windows {
			t.Errorf("%s %s holds %d windows, %d of them labelled %q; it stands on no issue, so its project is the document's",
				owner.kind, owner.key, windows, labelled, project)
		}
	}
}
