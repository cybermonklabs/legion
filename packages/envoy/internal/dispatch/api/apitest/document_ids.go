//go:build testhooks

package apitest

import (
	"net/http"
	"net/url"
	"slices"
	"testing"
)

type addressedDocument struct {
	ID   string `json:"id"`
	Slug string `json:"slug"`
}

// IssueDocumentID is the id of the issue's document, file or image at slug, a deleted one included.
// As in a dispatch:// address, slug can be a document's file name.
func IssueDocumentID(t testing.TB, handler http.Handler, key, slug string) string {
	t.Helper()
	return documentIDIn(t, handler, "/api/v2/issues/"+key+"/artifacts?include_deleted=true", slug)
}

// ProjectDocumentID is the id of the document at slug that belongs to the project and to no issue, a
// deleted one included. As in a dispatch:// address, slug can be the document's file name.
func ProjectDocumentID(t testing.TB, handler http.Handler, key, slug string) string {
	t.Helper()
	return documentIDIn(t, handler, "/api/v2/projects/"+key+"/artifacts?issue=none&include_deleted=true", slug)
}

// ConversationFileID is the id of the file at slug in the conversation of the session.
func ConversationFileID(t testing.TB, handler http.Handler, sessionID, slug string) string {
	t.Helper()
	return documentIDIn(t, handler, "/api/v2/agents/"+sessionID+"/artifacts", slug)
}

func documentIDIn(t testing.TB, handler http.Handler, list, slug string) string {
	t.Helper()
	target := WithQuery(list, url.Values{"slug": {slug}}.Encode())
	response := DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	found := DecodeBody[struct {
		Items []addressedDocument `json:"items"`
	}](t, response).Items
	if at := slices.IndexFunc(found, func(document addressedDocument) bool { return document.Slug == slug }); at >= 0 {
		return found[at].ID
	}
	if len(found) != 1 {
		t.Fatalf("GET %s names %d documents %v, want one", target, len(found), found)
	}
	return found[0].ID
}
