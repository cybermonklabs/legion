//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func EditAdviceDocument(t *testing.T, handler http.Handler, artifactID, markdown string) *TestWriteAdvice {
	t.Helper()
	response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
		"actor": apitest.AdviceSessionActor("session-editor"),
		"ops":   []map[string]any{{"op": "insert", "markdown": markdown, "after": "end"}},
	})
	return AdviceFromResponse(t, response.Code, response.Body.String())
}
