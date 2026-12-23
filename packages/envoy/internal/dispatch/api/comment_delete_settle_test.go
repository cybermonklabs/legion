package api

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The architect's ruling of 2026-11-20 22:18Z on dispatch://INFRA-1523, census class V (a): the
// delete of a comment whose pending insert suggestion it rejects writes the document's next
// version in its own transaction, as the document's settlement would (docs.SettleVersion), so no
// store built from the latest version gives the insert's words once the delete has committed.
// Before it, those stores held them until the settlement wrote that version a settle delay later.

// insertedWords is the text the insert suggestions of these rows put in a document.
const insertedWords = "zarquoninserted"

// The stores built from the document's latest version, read straight after the deletes commit
// and with no wait: the block's latest text (an unpinned block reference), the spec's blocks with
// their excerpts (its part_of edges), the block's name and text tree (the names read), search, and
// the related-item check. None gives the words of the deleted inserts. Each read is the dashboard's
// own, with the display trees it asks for.
//
// The issue's spec holds insertedWords, under alice's insert suggestion on a browser's insert mark
// around them, from its first version, which every one of these stores is built from before the
// delete, so each read gives them then: the positive control. The related-item check lists an
// issue's spec as the issue itself, whose snippet is its title (fillRelatedItems), so the check is
// read over a project document too, which holds the same words under an insert suggestion of its
// own and is listed as itself. The service settles nothing on its own here (Settle is an hour), so
// only the delete can have written the stores without the words.
func TestTheLatestVersionsStoresHoldNoWordOfAPendingInsertOnceItsDeleteCommits(t *testing.T) {
	t.Parallel()
	documentService, handler, database := browserDocumentService(t)
	issue := createInteractionIssue(t, handler, "TEST", "An insert's words", "The "+insertedWords+" brown fox jumps")
	writeBrowserMark(t, database, documentService, issue.PrimaryArtifactID, docs.MarkSpec{
		Kind:  docs.MarkSuggestion,
		ID:    "m-insert",
		Attrs: browserSuggestionAttrs("m-insert", "user:alice", "insert"),
	}, insertedWords+" ")
	specInsert := createThreadComment(t, handler, issue.Key, map[string]any{
		"body":       "Add this word.",
		"anchor":     map[string]any{"artifact": "spec", "mark_id": "m-insert"},
		"suggestion": map[string]string{"replace_with": insertedWords + " "},
	}, "alice")
	notes := createProjectDocument(t, handler, "TEST", "Design notes", "The "+insertedWords+" brown fox jumps\n")
	writeBrowserMark(t, database, documentService, notes.ID, docs.MarkSpec{
		Kind:  docs.MarkSuggestion,
		ID:    "m-notes-insert",
		Attrs: browserSuggestionAttrs("m-notes-insert", "user:alice", "insert"),
	}, insertedWords+" ")
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+notes.ID+"/comments", map[string]any{
		"body":       "Add this word.",
		"anchor":     map[string]any{"artifact": notes.Slug, "mark_id": "m-notes-insert"},
		"suggestion": map[string]string{"replace_with": insertedWords + " "},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("suggest the insert on the project document: status=%d body=%s", created.Code, created.Body.String())
	}
	notesInsert := decodeBody[model.Comment](t, created)
	refreshTermStats(t, database, "TEST")

	specRef := "dispatch://" + issue.Key + "/spec"
	blocks := decodeBody[[]model.ArtifactBlock](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"))
	if len(blocks) != 1 {
		t.Fatalf("the spec lists the blocks %#v, want its one paragraph", blocks)
	}
	blockRef := specRef + "#b-" + text.EncodeBlockID(blocks[0].ID)
	reads := []struct{ name, target string }{
		{"the block's latest text", "/api/v1/references?" + url.Values{"to": {blockRef}}.Encode()},
		{"the spec's blocks and their excerpts", "/api/v1/references?" + url.Values{"to": {specRef}, "kind": {"part_of"}}.Encode()},
		{"the block's name", referenceTargetsOf(blockRef)},
		{"search", "/api/v1/search?" + url.Values{"q": {"brown"}}.Encode()},
		{"the related-item check", "/api/v1/projects/TEST/related?" + url.Values{"title": {"brown fox jumps"}}.Encode()},
	}
	// The positive control: before the deletes, every read gives the words, so each check below
	// can fail.
	for _, read := range reads {
		if body := treesRequest(t, handler, read.target, true).Body.String(); !strings.Contains(body, insertedWords) {
			t.Fatalf("%s before the deletes gives no %q, so its check after them cannot fail: %s", read.name, insertedWords, body)
		}
	}

	deleteThreadComment(t, handler, specInsert.ID, "alice")
	deleteThreadComment(t, handler, notesInsert.ID, "alice")
	for _, read := range reads {
		if body := treesRequest(t, handler, read.target, true).Body.String(); strings.Contains(body, insertedWords) {
			t.Errorf("%s straight after the deletes gives the deleted inserts' words %q: %s", read.name, insertedWords, body)
		}
	}
}
