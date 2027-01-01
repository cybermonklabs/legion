//go:build testhooks

package testserver

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func SayCutToken(t *testing.T, rig *BrokerTokenRig, caller *BrokerCaller, token string, cut asof.Cut) *model.Credential {
	t.Helper()
	rig.Broker.Says(token, apitest.CutTokenAnswer(t, caller.Jkt, cut))
	actor, _, err := api.ServerBrokerTokenActorForTest(rig.Served, caller.Presenting(t, http.MethodGet, "/api/v1/whoami", token, nil))
	if credential := actor.Credential; err != nil || credential == nil || !credential.ReadOnly ||
		!credential.Holds(model.ScopePerson) || !credential.Cut.Equal(cut.Time()) {
		t.Fatalf("the token cut at %s: Dispatch's actor is %+v (%v), want a read-only credential holding person and carrying the cut", cut, actor, err)
	}
	return actor.Credential
}

func CutTokenRefusal(cut asof.Cut, name string) string {
	return "this token reads Dispatch as of " + core.CutTextForTest(cut.Time()) + "; " + name + " holds no past answer"
}

func CutTokenRefusalDifference(response *httptest.ResponseRecorder, cut asof.Cut, name string) string {
	refusal := apitest.GateRefusalOf(response)
	switch {
	case response.Code != http.StatusForbidden || refusal.Code != contracts.DispatchAsOfTokenNotServed:
		return "answered " + http.StatusText(response.Code) + " " + strings.TrimSpace(response.Body.String())
	case response.Header().Get("WWW-Authenticate") != "":
		return "carries the challenge " + response.Header().Get("WWW-Authenticate")
	case refusal.Error != CutTokenRefusal(cut, name):
		return fmt.Sprintf("refused with the message %q, want %q", refusal.Error, CutTokenRefusal(cut, name))
	}
	return ""
}
