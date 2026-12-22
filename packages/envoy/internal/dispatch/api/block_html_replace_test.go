package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// A replace of a whole paragraph's text, or a list item's, with `<div>x</div>` writes the HTML
// `<div>`, the text `x` and the HTML `</div>`, which no markdown spells: written on its line, it
// opens a block of HTML that a document's read takes as one paragraph holding all of it as one
// html node. The edit is refused, 400 INVALID_OP, and stores no version, as the release before
// refuses it; the file runs unchanged at that release.
func TestAReplaceOpeningABlockOfHTMLBesideItsTextIsRefused(t *testing.T) {
	t.Parallel()
	for _, document := range []string{"Intro.\n\nBody.\n", "Intro.\n\n- Body.\n"} {
		t.Run(document, func(t *testing.T) {
			t.Parallel()
			_, handler, database := browserDocumentService(t)
			issue := createInteractionIssue(t, handler, "TEST", "Block HTML replace", document)
			versions := func() int {
				t.Helper()
				var count int
				if err := database.Pool.QueryRow(context.Background(), `select count(*) from artifact_versions where artifact_id = $1`, issue.PrimaryArtifactID).Scan(&count); err != nil {
					t.Fatal(err)
				}
				return count
			}
			before, stored := documentMarkdown(t, handler, issue.PrimaryArtifactID), versions()
			response := editDocument(t, handler, issue.PrimaryArtifactID, map[string]any{
				"ops": []map[string]any{{"op": "replace", "find": "Body.", "with": "<div>x</div>"}},
			})
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_OP"`) {
				t.Fatalf("replace: status=%d body=%s, want 400 INVALID_OP", response.Code, response.Body.String())
			}
			if after := documentMarkdown(t, handler, issue.PrimaryArtifactID); after != before {
				t.Fatalf("the refused replace left %q, want %q", after, before)
			}
			if after := versions(); after != stored {
				t.Fatalf("the refused replace left %d versions, want %d", after, stored)
			}
		})
	}
}
