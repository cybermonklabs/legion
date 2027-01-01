//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type SettleRig struct {
	*BrokerTokenRig
	Issuer                     *apitest.ServiceTokenIssuer
	Issue                      apitest.SettleRigIssue
	Spec                       string
	AsAlice, AsFirst, AsSecond apitest.Sender
}

func NewSettleRig(t *testing.T) SettleRig {
	t.Helper()
	return newSettleRigOn(t, TestServerOptions{})
}

func newSettleRigOn(t *testing.T, options TestServerOptions) SettleRig {
	t.Helper()
	issuer := apitest.NewServiceTokenIssuer(t)
	options.Oidc = issuer.Verifier(t)
	rig := SettleRig{BrokerTokenRig: NewBrokerTokenRigOn(t, options), Issuer: issuer}
	if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": apitest.BrokerTestProject, "name": "Broker"}); created.Code != http.StatusCreated {
		t.Fatalf("create the project: status=%d body=%s", created.Code, created.Body.String())
	}
	created := rig.AsPerson(t, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": apitest.BrokerTestProject, "title": "Settled by whom", "spec": "An opening paragraph.\n",
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", created.Code, created.Body.String())
	}
	rig.Issue = apitest.DecodeBody[apitest.SettleRigIssue](t, created)
	rig.Spec = "dispatch://" + rig.Issue.Key + "/spec"
	rig.AsAlice = func(method, path string, body any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, method, path, body, "alice")
	}
	rig.AsFirst = rig.Agent(t, apitest.SettleFirstSession, apitest.SettleFirstPerson, "the-first-agent's-token")
	rig.AsSecond = rig.Agent(t, apitest.SettleSecondSession, apitest.SettleSecondPerson, "the-second-agent's-token")
	return rig
}

func (r SettleRig) Agent(t *testing.T, session, person, token string) apitest.Sender {
	t.Helper()
	caller := NewBrokerCaller(t)
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Session, answer.Person = session, person
	r.Broker.Says(token, answer)
	return func(method, path string, body any) *httptest.ResponseRecorder {
		return r.Serve(caller.Presenting(t, method, path, token, body))
	}
}

func (r SettleRig) Posted(t *testing.T, name, path string, as apitest.Sender, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	response := as(http.MethodPost, "/api/v1/issues/"+r.Issue.Key+path, body)
	if response.Code != http.StatusCreated {
		t.Fatalf("%s: status=%d body=%s", name, response.Code, response.Body.String())
	}
	return response
}

func (r SettleRig) Invoke(t *testing.T, name string, as apitest.Sender, body map[string]any) issues.LensInvokedForTest {
	t.Helper()
	return apitest.DecodeBody[issues.LensInvokedForTest](t, r.Posted(t, name, "/lenses", as, body))
}

func (r SettleRig) Risk(t *testing.T, name string, as apitest.Sender, lens string) issues.RiskWrittenForTest {
	t.Helper()
	return apitest.DecodeBody[issues.RiskWrittenForTest](t, r.Posted(t, name, "/risks", as, map[string]any{
		"lens": lens, "heading": name, "early_warning": "It shows early.", "prevention": "It is kept from happening.",
	}))
}

func StoredNodeOf(t *testing.T, database *store.Store, address string) graphstore.Node {
	t.Helper()
	kind, id, ok := graphkit.DecodeNodeAddressForTest(address)
	if !ok {
		t.Fatalf("decode the node address %s", address)
	}
	node, held, err := graphstore.ReadAnyNode(context.Background(), database.Pool, refs.StoredKindOf(kind), id)
	if err != nil || !held {
		t.Fatalf("read the row of %s: held %t, %v", address, held, err)
	}
	return node
}
