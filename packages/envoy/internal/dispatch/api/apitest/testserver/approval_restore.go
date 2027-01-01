//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func AgentEdit(t *testing.T, handler http.Handler, artifactID string, number int, ops ...map[string]string) *TestWriteAdvice {
	t.Helper()
	edited := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
		"actor": apitest.SessionActor(),
		"ops":   ops,
	})
	advice := AdviceFromResponse(t, edited.Code, edited.Body.String())
	apitest.WaitForArtifactVersion(t, handler, artifactID, number)
	return advice
}
