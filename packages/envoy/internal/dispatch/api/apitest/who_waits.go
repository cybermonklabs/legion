//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func SpecIssue(t *testing.T, handler http.Handler, project, title, spec string) model.Issue {
	t.Helper()
	response := AgentRequest(t, handler, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": project, "title": title, "spec": spec, "actor": SessionActor(),
	}, "agent-token")
	if response.Code != http.StatusCreated {
		t.Fatalf("create %s: status=%d body=%s", title, response.Code, response.Body.String())
	}
	return UnassignIssue(t, handler, DecodeBody[model.Issue](t, response).Key)
}
