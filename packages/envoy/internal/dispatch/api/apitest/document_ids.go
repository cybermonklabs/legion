//go:build testhooks

package apitest

import (
	"net/http"
	"net/url"
	"testing"
)

type addressedDocuments struct {
	Items []struct {
		ID   string `json:"id"`
		Slug string `json:"slug"`
		Name string `json:"name"`
	} `json:"items"`
}

func (listed addressedDocuments) at(slug string) string {
	var named []string
	for _, document := range listed.Items {
		switch slug {
		case document.Slug:
			return document.ID
		case document.Name:
			named = append(named, document.ID)
		}
	}
	if len(named) != 1 {
		return ""
	}
	return named[0]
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
	id := DecodeBody[addressedDocuments](t, response).at(slug)
	if response.Code != http.StatusOK || id == "" {
		t.Fatalf("GET %s: status=%d body=%s, want 200 with one document at %s", target, response.Code, response.Body.String(), slug)
	}
	return id
}
