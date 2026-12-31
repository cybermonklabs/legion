//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func PostEdits(t *testing.T, handler http.Handler, artifactID string, ops []map[string]any) (int, string, string) {
	t.Helper()
	response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
		"ops":   ops,
		"actor": apitest.SessionActor(),
	})
	body := apitest.DecodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, response)
	return response.Code, body.Code, body.Error
}
