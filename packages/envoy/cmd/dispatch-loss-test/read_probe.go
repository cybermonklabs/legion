package main

// Scratch probe for PR #22554 (not for merge): two calls that let a broker test read an answered ask
// through Dispatch's production routes with a token the live broker minted.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func init() {
	calls["SeedAnsweredAsk"] = func(t testing.TB, d *Dispatch, a []string) any { return d.SeedAnsweredAsk(t, a[0], a[1]) }
	calls["ServeTokensAsDeployedOf"] = func(t testing.TB, d *Dispatch, a []string) any { return d.ServeTokensAsDeployedOf(t, a[0], a[1]) }
}

// mountWith mounts Dispatch's production API on mux with who as the browser identity, a document
// service on the same database, and callers as the other identities.
func (d *Dispatch) mountWith(t testing.TB, mux *http.ServeMux, who identity.Identity, callers apiaccess.IdentityDepsInput) {
	t.Helper()
	documents := docs.New(docs.Deps{Store: d.database, Events: d.events, Identity: who})
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), documents); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	deps, err := api.NewDeps(api.DepsInput{
		Store: d.database, Identity: who, Docs: documents, Events: d.events,
		IdentityDepsInput: callers,
		ProjectsDepsInput: apiaccess.ProjectsDepsInput{AccessAccounts: []core.ServiceSubject{{Subject: brokerAccount}}},
	})
	if err != nil {
		t.Fatalf("build the API's dependencies: %v", err)
	}
	testcleanup.Add(t, app.MountAPI(mux, t.Context(), deps).Wait)
}

// SeedAnsweredAsk has person, signed in through the header identity, open an issue on project, ask a
// question on it and answer it. It answers the issue's key and the ask's id.
func (d *Dispatch) SeedAnsweredAsk(t testing.TB, project, person string) map[string]string {
	t.Helper()
	mux := http.NewServeMux()
	people := peoplestore.NewPgPeopleStore(d.database.Pool, auth.SingleSigningKey("lossdispatchtest"), nil)
	d.mountWith(t, mux, identity.HeaderIdentity{People: people}, apiaccess.IdentityDepsInput{})
	send := func(method, path string, body any, want int, into any) {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode %s %s: %v", method, path, err)
		}
		request := httptest.NewRequest(method, path, bytes.NewReader(encoded))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(identity.UserHeader, person)
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		if response.Code != want {
			t.Fatalf("%s %s as %s = %d %s, want %d", method, path, person, response.Code, response.Body.String(), want)
		}
		if into != nil {
			if err := json.Unmarshal(response.Body.Bytes(), into); err != nil {
				t.Fatalf("read %s %s: %v: %s", method, path, err, response.Body.String())
			}
		}
	}
	var issue struct {
		Key string `json:"key"`
	}
	send(http.MethodPost, "/api/v2/issues", map[string]string{
		"project": project, "title": "Restart a session", "spec": "The runbook restarts a session once a person says yes.",
	}, http.StatusCreated, &issue)
	var ask struct {
		ID       string  `json:"id"`
		EditedAt *string `json:"edited_at"`
	}
	send(http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Restart the session?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}, http.StatusCreated, &ask)
	send(http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{
		"selected": []string{"Yes"}, "expected_edited_at": ask.EditedAt,
	}, http.StatusOK, nil)
	return map[string]string{"issue": issue.Key, "ask": ask.ID}
}

// ServeTokensAsDeployedOf is ServeTokensOf with the verifier options Dispatch deploys with
// (cmd/dispatch/startup_auth.go brokerTokenVerifier): it serves read-only, results, approve-only,
// delegation and deploys tokens, on the real clock.
func (d *Dispatch) ServeTokensAsDeployedOf(t testing.TB, baseURL, tokenFile string) string {
	t.Helper()
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: baseURL, Account: ciphertoken.NewAccountToken(cipher.TokenFileSetting, tokenFile),
		Origins: []string{server.URL}, Replay: dpopreplay.NewArmedDPoPProofs(d.database.Pool, testwait.BoundArm(t)),
		Address: auth.ForwardedAddress, WaitArm: brokerArm(t),
		ServesReadOnly: true, ServesResults: true, ServesApproveOnly: true, ServesDelegation: true, ServesDeploys: true,
	})
	if err != nil {
		t.Fatalf("build the verifier of the broker's tokens: %v", err)
	}
	d.mountWith(t, mux, identity.CookieIdentity{}, apiaccess.IdentityDepsInput{BrokerTokens: verifier})
	testcleanup.Add(t, server.Close)
	return server.URL
}
