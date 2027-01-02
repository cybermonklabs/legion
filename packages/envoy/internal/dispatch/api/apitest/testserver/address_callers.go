//go:build testhooks

package testserver

import (
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// AddressCaller sends requests as one kind of caller, so a test can compare the answers of two addresses.
type AddressCaller struct {
	Name   string
	Bearer bool
	Send   func(t *testing.T, method, path string, body any, key string) *httptest.ResponseRecorder
}

func (r *BrokerTokenRig) PersonCaller(name, login string) AddressCaller {
	return AddressCaller{Name: name, Send: func(t *testing.T, method, path string, body any, key string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.KeyedRequest(t, r.Handler, method, path, body, login, key)
	}}
}

func (r *BrokerTokenRig) BearerCaller(name, token string) AddressCaller {
	return AddressCaller{Name: name, Bearer: true, Send: func(t *testing.T, method, path string, body any, key string) *httptest.ResponseRecorder {
		t.Helper()
		request := apitest.NewAgentRequest(t, method, path, body, token)
		if key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		return r.Serve(request)
	}}
}

func (r *BrokerTokenRig) PersonalTokenCaller(t *testing.T, name, owner string, scopes ...string) AddressCaller {
	t.Helper()
	return r.BearerCaller(name, PersonalTokenOwnedBy(t, r.Database, owner, scopes...))
}

func (r *BrokerTokenRig) ProvenCaller(t *testing.T, name string, token func(jkt string) ciphertoken.Introspection) AddressCaller {
	t.Helper()
	caller := NewBrokerCaller(t)
	spoken := name + " " + caller.Jkt
	r.Broker.Says(spoken, token(caller.Jkt))
	return AddressCaller{Name: name, Bearer: true, Send: func(t *testing.T, method, path string, body any, key string) *httptest.ResponseRecorder {
		t.Helper()
		request := caller.Presenting(t, method, path, spoken, body)
		if key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		return r.Serve(request)
	}}
}

// AddressCallers is a caller of each kind: full and limited members, nobody, each scope of person's own tokens, and each
// narrow token of the secrets broker.
func (r *BrokerTokenRig) AddressCallers(t *testing.T, person, restricted, project string) []AddressCaller {
	t.Helper()
	listed := func(who string) func(string) ciphertoken.Introspection {
		return func(jkt string) ciphertoken.Introspection {
			answer := apitest.LiveNamedToken(jkt)
			answer.Person, answer.Projects = who, []string{project}
			return answer
		}
	}
	return []AddressCaller{
		r.PersonCaller("a full member", person),
		r.PersonCaller("a limited member", restricted),
		r.PersonCaller("nobody", ""),
		r.PersonalTokenCaller(t, "a token with no scope", person),
		r.PersonalTokenCaller(t, "a token with the person scope", person, model.ScopePerson),
		r.PersonalTokenCaller(t, "a token with the settings scope", person, model.ScopeSettings),
		r.PersonalTokenCaller(t, "a token with the person and approve scopes", person, model.ScopePerson, model.ScopeApprove),
		r.PersonalTokenCaller(t, "a token with every scope of the settings", person, model.ScopePerson, model.ScopeApprove, model.ScopeSettings),
		r.PersonalTokenCaller(t, "a limited member's token", restricted, model.ScopePerson, model.ScopeSettings),
		r.BearerCaller("the shared token", "agent-token"),
		r.BearerCaller("a token that nobody made", "dsp_unknown"),
		r.ProvenCaller(t, "an agent whose token lists one project", listed(person)),
		r.ProvenCaller(t, "a limited member's agent", listed(restricted)),
		r.ProvenCaller(t, "a daemon", func(jkt string) ciphertoken.Introspection { return LiveDaemonTokenOf(jkt, project) }),
		r.ProvenCaller(t, "a service that acts for no person", apitest.PersonlessAccountToken),
		r.ProvenCaller(t, "a read-only token", apitest.ReadOnlyToken),
		r.ProvenCaller(t, "an approve-only token", apitest.ApproveOnlyAnswer),
		r.ProvenCaller(t, "a token for deploys", apitest.DeploysOnlyToken),
		r.ProvenCaller(t, "a token for the results of CI", func(jkt string) ciphertoken.Introspection { return apitest.ResultsOnlyToken(jkt, project) }),
	}
}
