//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func AgentEdit(t *testing.T, handler http.Handler, artifactID string, number int, ops ...map[string]string) *TestWriteAdvice {
	t.Helper()
	edited := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifactID+"/edits", map[string]any{
		"actor":        apitest.SessionActor(),
		"ops":          ops,
		"precondition": apitest.UploadBase(t, handler, artifactID),
	})
	advice := AdviceFromResponse(t, edited.Code, edited.Body.String())
	apitest.WaitForArtifactVersion(t, handler, artifactID, number)
	return advice
}
