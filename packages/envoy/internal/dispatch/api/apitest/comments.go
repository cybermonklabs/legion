//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func CreateThreadComment(t testing.TB, handler http.Handler, issueKey string, input map[string]any, login string) model.Comment {
	t.Helper()
	var response *httptest.ResponseRecorder
	if login == "" {
		response = SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", input)
	} else {
		response = DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", input, login)
	}
	if response.Code != http.StatusCreated {
		t.Fatalf("create comment: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[model.Comment](t, response)
}

func CreateDocumentComment(t testing.TB, handler http.Handler, artifactID string, input map[string]any, login string) model.Comment {
	t.Helper()
	var response *httptest.ResponseRecorder
	if login == "" {
		response = SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/comments", input)
	} else {
		response = DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/comments", input, login)
	}
	if response.Code != http.StatusCreated {
		t.Fatalf("create comment: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[model.Comment](t, response)
}

func CommentEventTypes(t *testing.T, handler http.Handler, issueKey string) []string {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/events", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list events: status=%d body=%s", response.Code, response.Body.String())
	}
	var events []struct {
		Type string `json:"type"`
	}
	if err := json.NewDecoder(response.Body).Decode(&events); err != nil {
		t.Fatalf("decode events: %v", err)
	}
	types := make([]string, 0, len(events))
	for _, event := range events {
		types = append(types, event.Type)
	}
	return types
}

func CountCommentRows(t *testing.T, handler http.Handler, issueKey string) int {
	t.Helper()
	return len(ListIssueComments(t, handler, issueKey))
}

func ResolveAskAs(kind string) func(t *testing.T, handler http.Handler, issueKey, askID string) {
	return func(t *testing.T, handler http.Handler, _, askID string) {
		t.Helper()
		if response := SessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/resolve", map[string]any{
			"kind": kind, "reason": "Settled elsewhere.", "actor": SessionActor(),
		}); response.Code != http.StatusOK {
			t.Fatalf("resolve the ask as %s: status=%d body=%s", kind, response.Code, response.Body.String())
		}
	}
}
