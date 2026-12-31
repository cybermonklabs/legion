//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func PostHandoff(t *testing.T, handler http.Handler, issueKey, phase, body string) *httptest.ResponseRecorder {
	t.Helper()
	return SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/handoffs/"+phase, map[string]any{
		"actor": SessionActor(), "body": body,
	})
}

func RecordedHandoff(t *testing.T, handler http.Handler, issueKey, phase, body string) model.HandoffSummary {
	t.Helper()
	response := PostHandoff(t, handler, issueKey, phase, body)
	if response.Code != http.StatusCreated {
		t.Fatalf("write %s handoff: status=%d body=%s", phase, response.Code, response.Body.String())
	}
	return DecodeBody[model.HandoffSummary](t, response)
}
