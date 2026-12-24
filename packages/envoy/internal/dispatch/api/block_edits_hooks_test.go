//go:build testhooks

package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// A document whose stored tree already holds a task item emptied above a list of its own, as the
// test hook writes one with no editor, takes an edit of a paragraph outside that list: the list is
// stored as it was, the plain item over the task under it, and the room's live tree keeps both
// items' boxes, the emptied item's included.
func TestDocumentEditsBesideAStoredEmptiedTaskAreTaken(t *testing.T) {
	t.Parallel()
	handler, _, deps := newTestServer(t, testServerOptions{testHooks: true, browserPeers: true})
	documentService := deps.Docs.(*docs.Service)
	issue := createInteractionIssue(t, handler, "TEST", "A stored emptied task", "Intro.\n")
	hook := "/api/v1/artifacts/" + issue.PrimaryArtifactID + "/_test/emptied-task"
	if injected := dispatchRequest(t, handler, http.MethodPost, hook, nil, "alice"); injected.Code != http.StatusNoContent {
		t.Fatalf("the emptied-task hook: status=%d body=%s, want 204", injected.Code, injected.Body.String())
	}
	const list = "- - [ ] B\n"
	if stored, want := documentMarkdown(t, handler, issue.PrimaryArtifactID), "Intro.\n\n"+list; stored != want {
		t.Fatalf("after the hook the document is stored as %q, want %q", stored, want)
	}
	peer := connectBrowserPeer(t, documentService, issue.PrimaryArtifactID)
	testcleanup.Add(t, peer.close)
	edited := editDocument(t, handler, issue.PrimaryArtifactID, map[string]any{
		"ops": []map[string]any{{"op": "replace", "find": "Intro.", "with": "Changed."}},
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("replace beside the stored emptied task: status=%d body=%s, want 200", edited.Code, edited.Body.String())
	}
	if stored, want := documentMarkdown(t, handler, issue.PrimaryArtifactID), "Changed.\n\n"+list; stored != want {
		t.Fatalf("the edit stored %q, want %q", stored, want)
	}
	peer.barrier(t)
	live, err := pmdoc.Read(peer.doc.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatalf("read the browser peer's tree: %v", err)
	}
	if items, want := listItemBoxes(live), []string{"[ ] ", "[ ] B"}; !slices.Equal(items, want) {
		t.Errorf("the live tree holds the list items %q, want %q", items, want)
	}
}
