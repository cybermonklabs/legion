package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// readBackMovesProjectKey is the project each row's issue is opened in: one project, an issue and
// a document of its own per row, so one row's blocks never stand beside another's.
const readBackMovesProjectKey = "RBACK"

// The edits route's read-back names every top-level change of the batch, in document order: each
// block the batch wrote, each block it moved, and each block it removed, named where it stood
// (docs/edits.go's editBatch.readBack). Which blocks moved is the rule over the document's own
// blocks, not the operation's kind, so a move reads as a move whether or not the fragment's child
// list changed with it.
//
// The rows are the shapes that rule must hold apart:
//
//   - a move across an untouched block, whose id stays where it was;
//   - a move of two same-type paragraphs, which the tree update writes in place - the same
//     paragraphs in the same places, with their ids and their contents rewritten - leaving the
//     fragment's child list as it was;
//   - an insert, which adds a block the document did not hold;
//   - a delete, which takes one away and is named in the place it stood;
//   - a replace that splits a paragraph in two, which writes one block and adds another.
//
// Each row holds the lines the base answers, so the test passes in both trees. The read-back's
// other two answers have their rows in edit_read_back_test.go: a block the batch emptied
// (TestDocumentEditReadBackNamesAnEmptiedBlock) and the 2,000 code point bound
// (TestDocumentEditReadBackStopsAtItsBound, TestDocumentEditReadBackBoundIsCharactersNotBytes).
func TestDocumentEditReadBackNamesEachTopLevelChange(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": readBackMovesProjectKey, "name": "Read-back project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create the rows' project: status=%d body=%s", response.Code, response.Body.String())
	}
	for _, row := range []struct {
		name     string
		markdown string
		blocks   int
		// ops is the batch, built from the document's blocks as it stood.
		ops func(blocks []model.ArtifactBlock) []map[string]any
		// want is the read-back the base answers for that batch.
		want func(blocks []model.ArtifactBlock) string
		// order is the document's block ids once the batch landed, where every block of it kept
		// its id; nil for a batch that wrote blocks of its own.
		order func(blocks []model.ArtifactBlock) []string
	}{
		{
			name:     "a move across an untouched block",
			markdown: "Alpha.\n\nBravo.\n\nCharlie.\n",
			blocks:   3,
			ops: func(blocks []model.ArtifactBlock) []map[string]any {
				return []map[string]any{{"op": "move", "block": blocks[2].ID, "before": "block:" + blocks[1].ID}}
			},
			want: func(blocks []model.ArtifactBlock) string {
				return blocks[2].ID + " paragraph: moved after " + blocks[0].ID
			},
			order: func(blocks []model.ArtifactBlock) []string {
				return []string{blocks[0].ID, blocks[2].ID, blocks[1].ID}
			},
		},
		{
			// Two paragraphs swapped: the tree update keeps the two same-type children it found
			// and rewrites their ids and contents in place, so the fragment's own child list is
			// the list it was and the move is read from the ids at their places.
			name:     "a move of two same-type paragraphs",
			markdown: "Alpha.\n\nBravo.\n",
			blocks:   2,
			ops: func(blocks []model.ArtifactBlock) []map[string]any {
				return []map[string]any{{"op": "move", "block": blocks[1].ID, "before": "block:" + blocks[0].ID}}
			},
			want: func(blocks []model.ArtifactBlock) string {
				return blocks[1].ID + " paragraph: moved to the start of the document"
			},
			order: func(blocks []model.ArtifactBlock) []string {
				return []string{blocks[1].ID, blocks[0].ID}
			},
		},
		{
			name:     "an insert",
			markdown: "Alpha.\n\nBravo.\n",
			blocks:   2,
			ops: func(blocks []model.ArtifactBlock) []map[string]any {
				return []map[string]any{{"op": "insert", "markdown": "Charlie.", "after": "block:" + blocks[0].ID}}
			},
			want: func([]model.ArtifactBlock) string { return "Charlie." },
		},
		{
			name:     "a delete",
			markdown: "Alpha.\n\nBravo.\n\nCharlie.\n",
			blocks:   3,
			ops: func(blocks []model.ArtifactBlock) []map[string]any {
				return []map[string]any{{"op": "delete", "block": blocks[1].ID}}
			},
			want: func(blocks []model.ArtifactBlock) string {
				return blocks[1].ID + " paragraph: removed"
			},
			order: func(blocks []model.ArtifactBlock) []string {
				return []string{blocks[0].ID, blocks[2].ID}
			},
		},
		{
			name:     "a replace that splits a paragraph in two",
			markdown: "Alpha one. Alpha two.\n\nBravo.\n",
			blocks:   2,
			ops: func([]model.ArtifactBlock) []map[string]any {
				return []map[string]any{{
					"op": "replace", "find": "Alpha one. Alpha two.", "with": "Alpha one.\n\nAlpha two.",
				}}
			},
			want: func([]model.ArtifactBlock) string { return "Alpha one.\n\nAlpha two." },
		},
	} {
		artifactID := readBackMovesDocument(t, handler, row.name, row.markdown)
		blocks := listedBlocks(t, handler, artifactID)
		if len(blocks) != row.blocks {
			t.Fatalf("%s: the document holds %d blocks, want %d: %#v", row.name, len(blocks), row.blocks, blocks)
		}
		edited := applyEdit(t, handler, artifactID, map[string]any{"ops": row.ops(blocks)})
		if !edited.Changed {
			t.Fatalf("%s: changed = false, want a changed document", row.name)
		}
		if want := row.want(blocks); edited.Written != want {
			t.Fatalf("%s: written = %q, want %q", row.name, edited.Written, want)
		}
		if row.order == nil {
			continue
		}
		written := listedBlocks(t, handler, artifactID)
		ids := make([]string, len(written))
		for index, block := range written {
			ids[index] = block.ID
		}
		if want := row.order(blocks); !slices.Equal(ids, want) {
			t.Fatalf("%s: the document reads %v, want %v", row.name, ids, want)
		}
	}
}

// readBackMovesDocument opens an issue of its own for a row, whose spec is the row's document,
// and answers that document's id. It carries `force`, which is what that field is for: the rows'
// titles are near copies of one another by construction - short titles about one document, filed
// seconds apart in one project - and without it the near-copy gate answers the second row 409
// POSSIBLE_DUPLICATE (writeBoundIssue carries it for the same reason).
func readBackMovesDocument(t *testing.T, handler http.Handler, title, markdown string) string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"force": true, "project": readBackMovesProjectKey, "title": "Read-back: " + title, "spec": markdown,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("open the row's issue: status=%d body=%s", response.Code, response.Body.String())
	}
	var issue struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &issue); err != nil {
		t.Fatalf("decode the row's issue: %v", err)
	}
	if issue.PrimaryArtifactID == "" {
		t.Fatalf("the row's issue carries no document: %s", response.Body.String())
	}
	return issue.PrimaryArtifactID
}
