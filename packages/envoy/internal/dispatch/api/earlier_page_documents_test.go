package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// documentReader is one caller of the reads a page makes of its documents: the words a failure
// names it by, the page build it names (contracts.DispatchWebBuildHeader) where it names one, and
// whether it sends the document-delete capability.
type documentReader struct {
	name       string
	build      string
	capability bool
}

// get reads target as reader, signed in as alice.
func (reader documentReader) get(t *testing.T, handler http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	request := newDispatchRequest(t, http.MethodGet, target, nil, "alice")
	if reader.build != "" {
		request.Header.Set(contracts.DispatchWebBuildHeader, reader.build)
	}
	if reader.capability {
		request.Header.Set(contracts.DispatchWebCapabilitiesHeader, contracts.WebCapabilityDocumentDelete)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// setSafeDeleteSwitchesForTest sets the server's safe-delete switches to settings, the hook's
// whole set, and fails the test where the hook refuses them.
func setSafeDeleteSwitchesForTest(t *testing.T, handler http.Handler, settings map[string]any) {
	t.Helper()
	answer := dispatchRequest(t, handler, http.MethodPut, "/api/v1/artifacts/_test/safe-delete", settings, "alice")
	if answer.Code != http.StatusNoContent {
		t.Fatalf("set the safe-delete switches to %v: status=%d body=%s, want 204", settings, answer.Code, answer.Body.String())
	}
}

// earlierPageRead is one read a page makes of its documents: the words a failure names it by, and
// its path.
type earlierPageRead struct{ name, target string }

// An earlier page cannot draw a deleted document, and it tears its editor down, losing what the
// person typed, when its lists stop naming the document it has open or its read of that document
// fails. So each read it makes of its documents answers a deleted one as it stood before the
// delete: the issue's list, the project's list, the conversation's list, the issue read, the read
// by id and a project document's read by slug all answer the bytes they answered before the mark,
// with no mark of their own, and include_deleted=true changes nothing for it. A page of this build,
// which sends the capability, and a caller that names no build get today's answers: no list names
// a deleted document, include_deleted=true lists it with its mark, and its read by id or by slug is
// 410. The text read is 410 for every caller, since the page of an earlier build deletes no saved
// row of a document whose text read is 410. A test that turns the rule off
// (earlier_page_lists_off) gets today's answers for the earlier page too.
func TestAnEarlierPageSeesADeletedDocumentAsItStoodBeforeTheDelete(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{testHooks: true})
	issue := createArtifactIssue(t, handler)
	document := createIssueDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nA line.\n")
	projectDocument := createProjectDocument(t, handler, "TEST", "Design notes", "# Design notes\n")
	if upload := multipartRequest(t, handler, "/api/v1/agents/"+agentSession+"/artifacts",
		map[string]string{"name": "shot.png"}, "shot.png", "image/png", pngBytes("pixels"), "alice"); upload.Code != http.StatusCreated {
		t.Fatalf("upload a file to the conversation: status=%d body=%s", upload.Code, upload.Body.String())
	}

	issueList := earlierPageRead{"the issue's documents", "/api/v1/issues/" + issue.Key + "/artifacts"}
	withDeleted := earlierPageRead{"the issue's documents with include_deleted=true", issueList.target + "?include_deleted=true"}
	conversation := earlierPageRead{"the conversation's files", "/api/v1/agents/" + agentSession + "/artifacts"}
	byID := earlierPageRead{"the document by id", "/api/v1/artifacts/" + document.ID}
	bySlug := earlierPageRead{"the project document by slug", "/api/v1/projects/TEST/artifacts/" + projectDocument.Slug}
	// lists are the reads that name the documents they hold: every caller but an earlier page finds
	// a deleted document left out of them.
	lists := []earlierPageRead{
		issueList,
		{"the project's documents", "/api/v1/projects/TEST/artifacts"},
		{"the issue", "/api/v1/issues/" + issue.Key},
	}
	// reads are every read an earlier page makes of its documents.
	reads := append(slices.Clone(lists), conversation, byID, bySlug)
	earlier := documentReader{name: "an earlier page", build: "/assets/index-earlier.js"}
	current := documentReader{name: "a page of this build", build: "/assets/index-current.js", capability: true}
	noBuild := documentReader{name: "a caller that names no build"}
	holdsADeletedDocument := func(body string) bool {
		return strings.Contains(body, document.ID) || strings.Contains(body, projectDocument.ID)
	}

	before := map[string]string{}
	for _, read := range reads {
		answer := earlier.get(t, handler, read.target)
		if answer.Code != http.StatusOK {
			t.Fatalf("before the delete %s answered %s %d %s, want 200", read.name, earlier.name, answer.Code, answer.Body.String())
		}
		before[read.name] = answer.Body.String()
	}
	// Before the delete the issue holds no deleted document, so include_deleted=true answers the
	// issue's list as it is.
	before[withDeleted.name] = before[issueList.name]

	for _, id := range []string{document.ID, projectDocument.ID} {
		marked := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/_test/delete-mark",
			map[string]string{"action": "mark"}, "alice")
		if marked.Code != http.StatusNoContent {
			t.Fatalf("mark document %s deleted: status=%d body=%s, want 204", id, marked.Code, marked.Body.String())
		}
	}

	for _, read := range append(slices.Clone(reads), withDeleted) {
		answer := earlier.get(t, handler, read.target)
		body := answer.Body.String()
		if answer.Code != http.StatusOK || body != before[read.name] {
			t.Errorf("after the delete %s answered %s %d %s, want 200 with the bytes it answered before the delete:\n%s",
				read.name, earlier.name, answer.Code, body, before[read.name])
		}
		if strings.Contains(body, "deleted_at") || strings.Contains(body, "deleted_by") {
			t.Errorf("after the delete %s answered %s a delete mark: %s", read.name, earlier.name, body)
		}
	}

	for _, reader := range []documentReader{current, noBuild} {
		for _, read := range lists {
			if answer := reader.get(t, handler, read.target); answer.Code != http.StatusOK || holdsADeletedDocument(answer.Body.String()) {
				t.Errorf("after the delete %s answered %s %d %s, want 200 without the deleted documents",
					read.name, reader.name, answer.Code, answer.Body.String())
			}
		}
		for _, read := range []earlierPageRead{byID, bySlug} {
			if answer := reader.get(t, handler, read.target); answer.Code != http.StatusGone {
				t.Errorf("after the delete %s answered %s %d %s, want 410", read.name, reader.name, answer.Code, answer.Body.String())
			}
		}
		if answer := reader.get(t, handler, withDeleted.target); answer.Code != http.StatusOK ||
			!strings.Contains(answer.Body.String(), document.ID) || !strings.Contains(answer.Body.String(), `"deleted_at"`) {
			t.Errorf("after the delete %s answered %s %d %s, want 200 naming the document with its delete mark",
				withDeleted.name, reader.name, answer.Code, answer.Body.String())
		}
		if answer := reader.get(t, handler, conversation.target); answer.Code != http.StatusOK || answer.Body.String() != before[conversation.name] {
			t.Errorf("after the delete %s answered %s %d %s, want the bytes of before the delete",
				conversation.name, reader.name, answer.Code, answer.Body.String())
		}
	}

	for _, reader := range []documentReader{earlier, current, noBuild} {
		text := reader.get(t, handler, byID.target+"/text")
		if text.Code != http.StatusGone || responseCode(t, text) != "ARTIFACT_DELETED" {
			t.Errorf("after the delete the document's text answered %s %d %s, want 410 ARTIFACT_DELETED",
				reader.name, text.Code, text.Body.String())
		}
	}

	setSafeDeleteSwitchesForTest(t, handler, map[string]any{"earlier_page_lists_off": true})
	for _, read := range lists {
		if answer := earlier.get(t, handler, read.target); answer.Code != http.StatusOK || holdsADeletedDocument(answer.Body.String()) {
			t.Errorf("with the rule off %s answered %s %d %s, want 200 without the deleted documents",
				read.name, earlier.name, answer.Code, answer.Body.String())
		}
	}
	for _, read := range []earlierPageRead{byID, bySlug} {
		if answer := earlier.get(t, handler, read.target); answer.Code != http.StatusGone {
			t.Errorf("with the rule off %s answered %s %d %s, want 410", read.name, earlier.name, answer.Code, answer.Body.String())
		}
	}

	setSafeDeleteSwitchesForTest(t, handler, map[string]any{})
	for _, read := range []earlierPageRead{byID, bySlug} {
		if answer := earlier.get(t, handler, read.target); answer.Code != http.StatusOK || answer.Body.String() != before[read.name] {
			t.Errorf("with the rule on again %s answered %s %d %s, want the bytes of before the delete",
				read.name, earlier.name, answer.Code, answer.Body.String())
		}
	}
}
