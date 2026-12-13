package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// The Inbox opens one comment thread through GET /api/v1/comments/{id} and one issue conversation
// through GET /api/v1/issues/{key}/messages/{id}, where it read the owner's whole list before. A
// reader who loses the project must get from the focused read what the owner's list answers them,
// so opening a thread shows nobody more, or less, than the list would.
func TestAFocusedThreadReadAnswersAReaderAsItsOwnerListDoes(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{})
	created := func(what string, response *httptest.ResponseRecorder) string {
		t.Helper()
		if response.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
	}
	issue := rig.issue(t, privateTestProject, "An issue whose project turns private", map[string]any{"spec": "# Spec"})
	document := createProjectDocument(t, rig.handler, privateTestProject, "Notes that turn private", "# Notes\n\nDesign.\n")
	issueComment := created("comment on the issue", rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A remark."}))
	documentComment := created("comment on the document", rig.asPerson(t, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments", map[string]any{
		"body": "Use Plan.", "anchor": map[string]string{"artifact": document.Slug, "quote": "Design"},
	}))
	message := created("message on the issue", rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "A note."}))
	pairs := []struct{ name, list, focused string }{
		{"an issue comment", "/api/v1/issues/" + issue + "/comments", "/api/v1/comments/" + issueComment},
		{"a document comment", "/api/v1/artifacts/" + document.ID + "/comments", "/api/v1/comments/" + documentComment},
		{"an issue message", "/api/v1/issues/" + issue + "/messages", "/api/v1/issues/" + issue + "/messages/" + message},
	}
	read := func(path, login string) *httptest.ResponseRecorder {
		t.Helper()
		return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
	}
	same := func(state, login string) {
		t.Helper()
		for _, pair := range pairs {
			list, focused := read(pair.list, login), read(pair.focused, login)
			t.Logf("%s, %s as %s: list %d, focused %d", state, pair.name, login, list.Code, focused.Code)
			if list.Code != focused.Code {
				t.Errorf("%s, %s as %s: the list answers %d (%s) but the focused read answers %d (%s)",
					state, pair.name, login, list.Code, list.Body.String(), focused.Code, focused.Body.String())
			}
		}
	}
	same("public", "bob")
	rig.makePrivate(t)
	same("private", brokerTestPerson)
	same("private", "bob")
}
