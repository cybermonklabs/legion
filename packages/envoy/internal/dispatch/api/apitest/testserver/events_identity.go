//go:build testhooks

package testserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func NewDocumentSocketRig(t *testing.T, check time.Duration, fake *clocktest.Fake) *apitest.DocumentSocketRig {
	t.Helper()
	rig, _ := NewDocumentSocketRigWithServer(t, check, fake)
	return rig
}

// NewDocumentSocketRigWithServer also returns the server whose heartbeat checks the rig runs.
func NewDocumentSocketRigWithServer(t *testing.T, check time.Duration, fake *clocktest.Fake) (*apitest.DocumentSocketRig, *api.ServerForTest) {
	t.Helper()
	ctx := context.Background()
	rig := &apitest.DocumentSocketRig{Pool: oidctest.New(t), Email: "alice@d.example"}
	const redirect = "https://dispatch.example/auth/callback"
	signing := apitest.DocumentSocketSigningKey(t)
	rig.Pool.Publish(signing)
	rig.Pool.EnableCodeFlow(signing, "dispatch-client", "dispatch-secret", redirect)
	flow := oidc.NewCodeFlow(rig.Pool.URL(), "dispatch-client", "dispatch-secret", "", oidc.WithWaitArm(testwait.BoundArm(t)))
	rig.Pool.SignInAs(map[string]any{
		"sub":              "person-subject",
		"cognito:username": "ExampleIdP_" + rig.Email,
		"cognito:groups":   []string{"dispatch-members"},
		"identities":       []map[string]any{{"providerName": "ExampleIdP"}},
	})
	authURL, err := flow.AuthURL(ctx, redirect, "state", "nonce")
	if err != nil {
		t.Fatalf("start the sign-in: %v", err)
	}
	code, _ := rig.Pool.Authorize(t, authURL)
	signIn, err := flow.Exchange(ctx, redirect, code, "nonce")
	if err != nil {
		t.Fatalf("exchange the sign-in code: %v", err)
	}

	database := storetest.Open(t)
	rig.Database = database
	rig.People = peoplestore.NewPgPeopleStore(database.Pool, apitest.TestSigningKey, nil)
	rig.Sessions = peoplestore.NewPgSessionStore(database.Pool)
	if err := rig.People.SignIn(ctx, rig.Email, signIn.RefreshToken, signIn.Claims.Name); err != nil {
		t.Fatalf("record the sign-in: %v", err)
	}
	if rig.Generation, err = rig.Sessions.EnsureSession(ctx, rig.Email); err != nil {
		t.Fatalf("establish the session: %v", err)
	}
	if rig.Cookie, err = http.ParseSetCookie(auth.IssueSessionCookie(rig.Email, rig.Generation, apitest.TestSigningKey, false)); err != nil {
		t.Fatalf("parse the session cookie: %v", err)
	}
	person := identity.CookieIdentity{
		SigningKey: apitest.TestSigningKey,
		Sessions:   rig.Sessions,
		Membership: &identity.Membership{
			People: rig.People, SignIn: flow, Rule: identity.GroupRule{Group: "dispatch-members"},
			Clock: clocktest.TimeoutsAtGiveUp(t, clock.Real()),
		},
	}
	broker := events.NewBroker()
	rig.Documents = docs.New(docs.Deps{Store: database, Events: broker, Identity: person, Settle: time.Hour})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), rig.Documents) })
	rig.Logins = &apitest.CountedLogins{Identity: person}
	deps, err := api.NewDeps(api.DepsInput{
		Store: database, Identity: rig.Logins, AgentTokens: apitest.SharedAgentTokens(t, "agent-token"), Docs: rig.Documents, Events: broker,
		CredentialCheck: check, Clock: fake,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	served := api.RegisterForTest(mux, t.Context(), deps)
	testcleanup.Add(t, func() { WaitBackgroundOf(t, served) })
	rig.Sockets = &apitest.ServedSockets{Finished: make(map[string]chan struct{})}
	rig.Server = httptest.NewServer(rig.Sockets.Serve(mux.ServeHTTP))
	testcleanup.Add(t, rig.Server.Close)

	signedIn := func(method, target string, body any) *httptest.ResponseRecorder {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode request: %v", err)
		}
		request := httptest.NewRequest(method, target, bytes.NewReader(encoded))
		request.AddCookie(rig.Cookie)
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		return response
	}
	if response := signedIn(http.MethodPost, "/api/v1/projects", map[string]string{"key": "TEST", "name": "Test"}); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := signedIn(http.MethodPost, "/api/v1/issues", map[string]string{"project": "TEST", "title": "Live document", "spec": "The spec."})
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	rig.ArtifactID = apitest.DecodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created).PrimaryArtifactID
	return rig, served
}
