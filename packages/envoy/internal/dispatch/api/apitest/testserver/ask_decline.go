//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func OpenApprovalAsk(t *testing.T, handler http.Handler, artifactID string) string {
	t.Helper()
	requested := apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+artifactID+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval: status=%d body=%s", requested.Code, requested.Body.String())
	}
	return apitest.DecodeBody[struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}](t, requested).Ask.ID
}
