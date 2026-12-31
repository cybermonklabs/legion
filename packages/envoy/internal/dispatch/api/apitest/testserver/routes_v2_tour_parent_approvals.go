//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func ParentApprovalCreateRequest(t *testing.T, handler http.Handler, parent string, brokerSays func(string, ciphertoken.Introspection)) (TourRequest, string) {
	t.Helper()
	project := core.LegionProjectOfForTest(parent)
	child := apitest.AsOfIssue(t, handler, map[string]any{
		"project": project, "parent": parent, "title": "Describe the child's context",
		"spec": "# Context\n\nNo requirement here.\n",
	})
	caller := NewBrokerCaller(t)
	architect := apitest.PersonScopedTokenAnswer(caller.Jkt)
	architectToken := "a-parent-approval-architect-token-" + child.Key
	brokerSays(architectToken, architect)
	daemonToken := "a-parent-approval-daemon-token-" + child.Key
	brokerSays(daemonToken, LiveDaemonTokenOf(caller.Jkt, project))

	published := httptest.NewRecorder()
	handler.ServeHTTP(published, caller.Presenting(t, http.MethodPut, "/api/v2/issues/"+parent+"/role-holder-session-set", daemonToken,
		map[string]any{"holders": ParentApprovalArchitectHolder(parent, architect.Session)}))
	apitest.RequireTaken(t, "publish the parent architect of "+parent, published, http.StatusOK)

	return TourRequest{
		Path: map[string]string{"key": child.Key},
		Body: map[string]any{"spec_version": 1},
		As:   TourCaller{Token: architectToken, Broker: caller},
	}, child.PrimaryArtifactID
}
