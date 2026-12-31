//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func (rig *PrivateProjectRig) Presenting(t *testing.T, token string) func(*http.Request) {
	return func(r *http.Request) {
		signed := rig.Caller.Caller.Signed(t, r.Method, apitest.TestServerURL+r.URL.RequestURI(), token)
		r.RemoteAddr = apitest.BrokerTestAddress
		r.Header.Set("Authorization", signed.Header.Get("Authorization"))
		r.Header.Set("DPoP", signed.Header.Get("DPoP"))
	}
}

func (rig *PrivateProjectRig) NamingTokenOf(person string) string {
	token := person + "'s token naming the private project"
	answer := apitest.LiveNamedToken(rig.Caller.Jkt)
	answer.Person, answer.Projects = person, []string{apitest.PrivateTestProject}
	rig.Broker.Says(token, answer)
	return token
}
