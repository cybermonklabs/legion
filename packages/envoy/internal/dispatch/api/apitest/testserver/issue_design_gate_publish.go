//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

func RecordedDesignGates(t *testing.T, handler http.Handler, issueKey string) []core.IssueDesignGateForTest {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issueKey+"?include=design_gates", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", issueKey, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		DesignGates []core.IssueDesignGateForTest `json:"design_gates"`
	}](t, response).DesignGates
}

func SupersededByEdit(t *testing.T, handler http.Handler, artifactID, markdown string, approved int) *displaymodel.SupersededApproval {
	t.Helper()
	superseded := EditAdviceDocument(t, handler, artifactID, markdown).SupersededApproval
	if superseded == nil || superseded.ApprovedVersion != approved || superseded.Version != approved+1 {
		t.Fatalf("superseded_approval = %#v, want version %d superseding the approval of %d",
			superseded, approved+1, approved)
	}
	return superseded
}
