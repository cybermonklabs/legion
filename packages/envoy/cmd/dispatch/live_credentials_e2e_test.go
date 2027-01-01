//go:build e2e && testhooks

package main

import (
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
)

const (
	liveOpenAPIAudience = "dispatch-openapi-document-e2e"
	liveOpenAPISubject  = "system:serviceaccount:openapi-proof:reader"
	e2eCanonicalHost    = "a.example.test"
	liveProject         = "SRV"
)

func liveProjectScoped(rig *e2eRig) openAPILiveCredential {
	const token = "live-project-scoped"
	rig.broker.Says(token, ciphertoken.Introspection{
		Active: true, Session: "live-project-session", Person: e2ePerson,
		ProjectScope: cipheroauth.ProjectScopeNamed, Projects: []string{liveProject}, Scope: "dispatch.write",
		ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)), ClientID: cipheroauth.ExchangeClientID, Thumbprint: rig.agent.JKT(),
	})
	return openAPILiveCredential{name: "project-scoped", headers: func(t *testing.T, method, path string) http.Header {
		return openAPILiveProof(t, rig.agent, method, e2eCanonical+path, token)
	}}
}

func liveDelegated(rig *e2eRig) openAPILiveCredential {
	const token, session = "live-delegated", "live-delegated-session"
	rig.broker.Says(token, ciphertoken.Introspection{
		Active: true, Subject: session, Session: session, Person: e2ePerson,
		ProjectScope: cipheroauth.ProjectScopeDelegated, Projects: []string{liveProject},
		Act:       &cipheroauth.Actor{Subject: cipheroauth.LegionDaemonSessionPrefix + liveProject},
		ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)), ClientID: cipheroauth.ExchangeClientID, Thumbprint: rig.agent.JKT(),
	})
	return openAPILiveCredential{name: "delegated", headers: func(t *testing.T, method, path string) http.Header {
		return openAPILiveProof(t, rig.agent, method, e2eCanonical+path, token)
	}}
}

func liveSend(t *testing.T, client *http.Client, process *dispatchProcess, credential openAPILiveCredential, method, path, key, body string) serviceDescReply {
	t.Helper()
	headers := credential.headers(t, method, path)
	if headers.Get("Cookie") != "" {
		headers.Set("Origin", e2eCanonical)
	}
	if key != "" {
		headers.Set("Idempotency-Key", strconv.Quote(key))
	}
	return readOpenAPILive(t, client, method, process.url(path), e2eCanonicalHost, headers, body)
}

func liveCredentialNamed(t *testing.T, credentials []openAPILiveCredential, name string) openAPILiveCredential {
	t.Helper()
	for _, credential := range credentials {
		if credential.name == name {
			return credential
		}
	}
	t.Fatalf("no credential class %s", name)
	return openAPILiveCredential{}
}

type openAPILiveCredential struct {
	name    string
	headers func(*testing.T, string, string) http.Header
}

func openAPILiveCredentials(t *testing.T, rig *e2eRig, server *e2eServer, client *http.Client, cookie *http.Cookie) []openAPILiveCredential {
	t.Helper()
	bearer := func(token string) func(*testing.T, string, string) http.Header {
		return func(*testing.T, string, string) http.Header {
			return http.Header{"Authorization": {"Bearer " + token}}
		}
	}
	browser := func(*testing.T, string, string) http.Header {
		return http.Header{"Cookie": {openAPILiveCookie(cookie)}}
	}
	mintPersonal := func(scope string) string {
		headers := browser(t, "", "")
		headers.Set("Origin", e2eCanonical)
		answer := readOpenAPILive(t, client, http.MethodPost, server.process.url("/api/v1/me/agent-tokens"), e2eCanonicalHost,
			headers, fmt.Sprintf(`{"name":"OpenAPI %s proof","scopes":[%q]}`, scope, scope))
		answer.require(t, http.StatusCreated, "")
		minted := openAPILiveJSON[struct{ Token string }](t, answer)
		if minted.Token == "" {
			t.Fatalf("personal token mint for %s returned no token", scope)
		}
		return minted.Token
	}
	serviceAnswer := readOpenAPILive(t, client, http.MethodPost, rig.issuer+"/_dev/mint", "", nil,
		fmt.Sprintf(`{"subject":%q,"audience":%q}`, liveOpenAPISubject, liveOpenAPIAudience))
	serviceAnswer.require(t, http.StatusOK, "")
	serviceToken := openAPILiveJSON[struct{ Token string }](t, serviceAnswer).Token
	if serviceToken == "" {
		t.Fatal("issuer returned no service token")
	}
	const session = "openapi-document-proof-session"
	const brokerService = "openapi-broker-worker"
	expires := time.Now().Add(time.Hour).Unix()
	broker := func(token string, answer ciphertoken.Introspection) func(*testing.T, string, string) http.Header {
		answer.ValidFor = new(int64(8))
		rig.broker.Says(token, answer)
		return func(t *testing.T, method, path string) http.Header {
			return openAPILiveProof(t, rig.agent, method, e2eCanonical+path, token)
		}
	}
	person := ciphertoken.Introspection{
		Active: true, Session: session, Person: e2ePerson, ProjectScope: cipheroauth.ProjectScopePerson,
		Scope: "dispatch.write", ExpiresAt: expires, ClientID: cipheroauth.ExchangeClientID, Thumbprint: rig.agent.JKT(),
	}
	box := person
	box.Scope = "person approve"
	approve := person
	approve.Scope = cipheroauth.ScopeApprove
	service := person
	service.Person, service.Service = "", brokerService
	reader := service
	reader.ProjectScope, reader.Scope = cipheroauth.ProjectScopeNone, cipheroauth.ScopeRead
	cut := asof.CutAt(time.Now().Add(-time.Hour))
	cutToken := ciphertokentest.NarrowedAnswers(t, rig.agent.JKT(), session, expires)["machine-login-with-a-cut"]
	cutToken.AsOf, cutToken.Person = cut.String(), e2ePerson
	return []openAPILiveCredential{
		{name: "browser", headers: browser},
		{name: "person-broker", headers: broker("openapi-person", person)},
		{name: "service-broker", headers: broker("openapi-broker-service", service)},
		{name: "box-sign-in", headers: broker("openapi-box", box)},
		{name: "results-only", headers: broker("openapi-results", openAPIResultsToken(rig.agent.JKT()))},
		{name: "approve-only", headers: broker("openapi-approve", approve)},
		{name: "read-only-broker", headers: broker("openapi-read", reader)},
		{name: "read-with-a-cut", headers: broker("openapi-cut", cutToken)},
		{name: "read-only-personal", headers: bearer(mintPersonal("read"))},
		{name: "writing-personal", headers: bearer(mintPersonal("person"))},
		{name: "shared-agent", headers: bearer(dispatchTestAgentToken)},
		{name: "service-token", headers: bearer(serviceToken)},
	}
}
