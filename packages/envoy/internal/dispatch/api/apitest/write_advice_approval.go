//go:build testhooks

package apitest

import (
	"net/http"
	"testing"
)

func ApproveAdviceDocument(t *testing.T, handler http.Handler, artifactID string) int {
	t.Helper()
	return ReviewAdviceDocument(t, handler, artifactID, map[string]any{"state": "approved"})
}

func ReviewAdviceDocument(t *testing.T, handler http.Handler, artifactID string, body map[string]any) int {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/reviews", body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("review document: status=%d body=%s", response.Code, response.Body.String())
	}
	review := DecodeBody[struct {
		Version int `json:"version"`
	}](t, response)
	return review.Version
}

func EditAdviceDocument(t *testing.T, handler http.Handler, artifactID, markdown string) *TestWriteAdvice {
	t.Helper()
	response := SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
		"actor": AdviceSessionActor("session-editor"),
		"ops":   []map[string]any{{"op": "insert", "markdown": markdown, "after": "end"}},
	})
	return AdviceFromResponse(t, response.Code, response.Body.String())
}
