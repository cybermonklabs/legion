//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func PublishRoleHolderSessionSet(t *testing.T, handler http.Handler, issueKey string, holders []core.IssueRoleHolderSetEntryForTest) core.IssueRoleHolderSetForTest {
	t.Helper()
	response := apitest.BearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issueKey+"/role-holder-session-set",
		map[string]any{"holders": holders, "actor": apitest.DaemonSessionOf(core.LegionProjectOfForTest(issueKey))})
	if response.Code != http.StatusOK {
		t.Fatalf("publish %v on %s: status=%d body=%s", holders, issueKey, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[core.IssueRoleHolderSetForTest](t, response)
}

func ReadRoleHolderSessionSet(t *testing.T, handler http.Handler, issueKey string) core.IssueRoleHolderSetForTest {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issueKey+"/role-holder-session-set", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the role-holder set of %s: status=%d body=%s", issueKey, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[core.IssueRoleHolderSetForTest](t, response)
}
