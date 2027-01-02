//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func PostEdits(t *testing.T, handler http.Handler, artifactID string, ops []map[string]any) (int, string, string) {
	t.Helper()
	return PostEditsFrom(t, handler, artifactID, nil, ops)
}

// PostEditsFrom is PostEdits with the precondition that the caller read.
func PostEditsFrom(t *testing.T, handler http.Handler, artifactID string, precondition map[string]string, ops []map[string]any) (int, string, string) {
	t.Helper()
	sent := map[string]any{"ops": ops, "actor": apitest.SessionActor()}
	if precondition != nil {
		sent["precondition"] = precondition
	}
	response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifactID+"/edits", sent)
	body := apitest.DecodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, response)
	return response.Code, body.Code, body.Error
}
