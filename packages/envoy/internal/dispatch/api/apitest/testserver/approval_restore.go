//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func AgentEdit(t *testing.T, handler http.Handler, artifactID string, number int, ops ...map[string]string) *TestWriteAdvice {
	t.Helper()
	return AgentEditFrom(t, handler, artifactID, number, nil, ops...)
}

// AgentEditFrom is AgentEdit with the precondition that the caller read.
func AgentEditFrom(t *testing.T, handler http.Handler, artifactID string, number int, precondition map[string]string, ops ...map[string]string) *TestWriteAdvice {
	t.Helper()
	body := map[string]any{"actor": apitest.SessionActor(), "ops": ops}
	if precondition != nil {
		body["precondition"] = precondition
	}
	edited := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifactID+"/edits", body)
	advice := AdviceFromResponse(t, edited.Code, edited.Body.String())
	apitest.WaitForArtifactVersion(t, handler, artifactID, number)
	return advice
}
