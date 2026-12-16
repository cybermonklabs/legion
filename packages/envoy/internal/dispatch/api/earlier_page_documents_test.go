package api

import (
	"net/http"
	"net/http/httptest"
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

// An earlier page cannot draw a deleted document and tears its editor down, losing what the person
// typed, when its lists stop naming the document it has open. So each read it makes of its
// documents answers a deleted one as it stood before the delete: the issue's list, the project's
// list, the conversation's list, the issue read and the read by id all answer the bytes they
// answered before the mark, with no mark of their own. A page of this build, which sends the
// capability, and a caller that names no build get today's answers: the document is in no list and
// its read by id is 410. The text read is 410 for every caller, since the page of an earlier build
// deletes no saved row of a document whose text read is 410. A test that turns the rule off
// (earlier_page_lists_off) gets today's answers for the earlier page too.
func TestAnEarlierPageSeesADeletedDocumentAsItStoodBeforeTheDelete(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{testHooks: true})
	issue := createArtifactIssue(t, handler)
	document := createIssueDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nA line.\n")
	createProjectDocument(t, handler, "TEST", "Design notes", "# Design notes\n")
	if upload := multipartRequest(t, handler, "/api/v1/agents/"+agentSession+"/artifacts",
		map[string]string{"name": "shot.png"}, "shot.png", "image/png", pngBytes("pixels"), "alice"); upload.Code != http.StatusCreated {
		t.Fatalf("upload a file to the conversation: status=%d body=%s", upload.Code, upload.Body.String())
	}

	reads := []struct{ name, target string }{
		{"the issue's documents", "/api/v1/issues/" + issue.Key + "/artifacts"},
		{"the project's documents", "/api/v1/projects/TEST/artifacts"},
		{"the document by id", "/api/v1/artifacts/" + document.ID},
		{"the issue", "/api/v1/issues/" + issue.Key},
		{"the conversation's files", "/api/v1/agents/" + agentSession + "/artifacts"},
	}
	earlier := documentReader{name: "an earlier page", build: "/assets/index-earlier.js"}
	current := documentReader{name: "a page of this build", build: "/assets/index-current.js", capability: true}
	noBuild := documentReader{name: "a caller that names no build"}

	before := map[string]string{}
	for _, read := range reads {
		answer := earlier.get(t, handler, read.target)
		if answer.Code != http.StatusOK {
			t.Fatalf("before the delete %s answered %s %d %s, want 200", read.name, earlier.name, answer.Code, answer.Body.String())
		}
		before[read.name] = answer.Body.String()
	}

	marked := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/_test/delete-mark",
		map[string]string{"action": "mark"}, "alice")
	if marked.Code != http.StatusNoContent {
		t.Fatalf("mark the document deleted: status=%d body=%s, want 204", marked.Code, marked.Body.String())
	}

	for _, read := range reads {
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
		for _, read := range reads[:2] {
			answer := reader.get(t, handler, read.target)
			if answer.Code != http.StatusOK || strings.Contains(answer.Body.String(), document.ID) {
				t.Errorf("after the delete %s answered %s %d %s, want 200 without the deleted document",
					read.name, reader.name, answer.Code, answer.Body.String())
			}
		}
		if answer := reader.get(t, handler, "/api/v1/issues/"+issue.Key); answer.Code != http.StatusOK ||
			strings.Contains(answer.Body.String(), document.ID) {
			t.Errorf("after the delete the issue answered %s %d %s, want 200 without the deleted document",
				reader.name, answer.Code, answer.Body.String())
		}
		if answer := reader.get(t, handler, "/api/v1/artifacts/"+document.ID); answer.Code != http.StatusGone {
			t.Errorf("after the delete the document by id answered %s %d %s, want 410", reader.name, answer.Code, answer.Body.String())
		}
		if answer := reader.get(t, handler, "/api/v1/agents/"+agentSession+"/artifacts"); answer.Code != http.StatusOK ||
			answer.Body.String() != before["the conversation's files"] {
			t.Errorf("after the delete the conversation's files answered %s %d %s, want the bytes of before the delete",
				reader.name, answer.Code, answer.Body.String())
		}
	}

	for _, reader := range []documentReader{earlier, current, noBuild} {
		text := reader.get(t, handler, "/api/v1/artifacts/"+document.ID+"/text")
		if text.Code != http.StatusGone || responseCode(t, text) != "ARTIFACT_DELETED" {
			t.Errorf("after the delete the document's text answered %s %d %s, want 410 ARTIFACT_DELETED",
				reader.name, text.Code, text.Body.String())
		}
	}

	setSafeDeleteSwitchesForTest(t, handler, map[string]any{"earlier_page_lists_off": true})
	for _, read := range reads[:2] {
		answer := earlier.get(t, handler, read.target)
		if answer.Code != http.StatusOK || strings.Contains(answer.Body.String(), document.ID) {
			t.Errorf("with the rule off %s answered %s %d %s, want 200 without the deleted document",
				read.name, earlier.name, answer.Code, answer.Body.String())
		}
	}
	if answer := earlier.get(t, handler, "/api/v1/issues/"+issue.Key); answer.Code != http.StatusOK ||
		strings.Contains(answer.Body.String(), document.ID) {
		t.Errorf("with the rule off the issue answered %s %d %s, want 200 without the deleted document",
			earlier.name, answer.Code, answer.Body.String())
	}
	if answer := earlier.get(t, handler, "/api/v1/artifacts/"+document.ID); answer.Code != http.StatusGone {
		t.Errorf("with the rule off the document by id answered %s %d %s, want 410", earlier.name, answer.Code, answer.Body.String())
	}

	setSafeDeleteSwitchesForTest(t, handler, map[string]any{})
	if answer := earlier.get(t, handler, "/api/v1/artifacts/"+document.ID); answer.Code != http.StatusOK ||
		answer.Body.String() != before["the document by id"] {
		t.Errorf("with the rule on again the document by id answered %s %d %s, want the bytes of before the delete",
			earlier.name, answer.Code, answer.Body.String())
	}
}
