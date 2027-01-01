//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func UnseenCredentialClass(t *testing.T, project string, rigs ...*BrokerTokenRig) apitest.CredentialClass {
	t.Helper()
	caller := NewBrokerCaller(t)
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Person, answer.Projects = apitest.UnlistedPerson, []string{project}
	for _, rig := range rigs {
		rig.Broker.Says("unseen", answer)
	}
	return apitest.CredentialClass{Name: "project-scoped-unseen", Session: apitest.BrokerTestSession, Request: func(t *testing.T, method, path string, body any) *http.Request {
		return caller.Presenting(t, method, path, "unseen", body)
	}}
}
