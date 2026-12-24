package oauth_test

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const (
	pilotSession = "pilot-session"
	pilotUID     = "actor-uid"
	pilotOwner   = "theorem-session"
)

func pilotFixture(t *testing.T) *signInFixture {
	t.Helper()
	return newSignInFixtureWith(t, func(c *oauth.Config) {
		c.Exchange.ActorPilot = &exchange.ActorPilot{Account: signInMachine, Subject: "110" + signInMachine, ActorUID: pilotUID,
			Registrar: registrar, Owner: pilotOwner, Session: pilotSession, Person: person, Project: project}
	}, listing(nil, nil, google.GoogleEntry{
		Account: signInMachine, Service: signInFleet, Project: project, Person: person, Session: pilotSession,
	}))
}

func registerPilot(t *testing.T, f *signInFixture, key *ecdsa.PrivateKey, gen int64) oauthstore.ActorBinding {
	t.Helper()
	b := oauthstore.ActorBinding{ActorUID: pilotUID, Session: pilotSession, Generation: gen, Thumbprint: thumbprint(t, key)}
	b, err := f.provider.RegisterActorBinding(t.Context(), registrar, b)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPilotExchangeRequiresRegisteredKey(t *testing.T) {
	t.Parallel()
	f := pilotFixture(t)
	form := exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession)
	status, body := f.exchange(t, form, newKey(t))
	if status != http.StatusBadRequest || body["access_token"] != nil {
		t.Fatalf("unregistered key: status=%d, access token issued=%t; want refusal", status, body["access_token"] != nil)
	}
	key := newKey(t)
	registerPilot(t, f, key, 1)
	status, body = f.exchange(t, form, newKey(t))
	if status != http.StatusBadRequest || body["access_token"] != nil {
		t.Fatalf("different key: status=%d, access token issued=%t; want refusal", status, body["access_token"] != nil)
	}
	status, body = f.exchange(t, form, key)
	accessTokenOf(t, status, body)
	if body["credential_id"] != nil {
		t.Fatal("pilot exchange issued a machine launcher credential")
	}
}

func TestPilotEndBeforeRegistrationCannotBeUndone(t *testing.T) {
	t.Parallel()
	f := pilotFixture(t)
	key := newKey(t)
	binding := oauthstore.ActorBinding{Session: pilotSession, ActorUID: pilotUID, Generation: 1, Thumbprint: thumbprint(t, key)}
	if err := f.provider.EndActorBinding(t.Context(), registrar, binding); err != nil {
		t.Fatalf("end before registration: %v", err)
	}
	if _, err := f.provider.RegisterActorBinding(t.Context(), registrar, binding); !errors.Is(err, oauthstore.ErrActorBindingUnavailable) {
		t.Errorf("delayed registration: got %v, want binding unavailable", err)
	}
	form := exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession)
	status, body := f.exchange(t, form, key)
	if status != http.StatusBadRequest || body["access_token"] != nil {
		t.Fatalf("ended generation: status=%d, access token issued=%t; want refusal", status, body["access_token"] != nil)
	}
	registerPilot(t, f, key, 2)
	status, body = f.exchange(t, form, key)
	accessTokenOf(t, status, body)
}

func TestPilotRenewsThreeTimesWithOnlyTheBoundKey(t *testing.T) {
	t.Parallel()
	f := pilotFixture(t)
	key := newKey(t)
	b := registerPilot(t, f, key, 1)
	path := "/actor-bindings/" + b.ID + "/renew"
	if status, _, _ := f.post(t, path, nil, key); status != http.StatusBadRequest {
		t.Fatalf("renew before bootstrap = %d, want 400", status)
	}
	form := exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession)
	status, body := f.exchange(t, form, key)
	check := func(status int, body map[string]any, generation int64) string {
		t.Helper()
		token := accessTokenOf(t, status, body)
		if body["owner"] != pilotOwner || body["binding_generation"] != float64(generation) {
			t.Fatalf("mint returned owner=%v and binding_generation=%v, want %s and %d", body["owner"], body["binding_generation"], pilotOwner, generation)
		}
		answer := f.introspected(t, token)
		if !answer.Active || answer.Owner != pilotOwner || answer.BindingGeneration != generation || answer.ActorUID != pilotUID ||
			answer.Thumbprint != thumbprint(t, key) || answer.Session != pilotSession || answer.Person != person || len(answer.Projects) != 1 || answer.Projects[0] != project {
			t.Fatalf("actor token introspection: %+v", answer)
		}
		return token
	}
	tokens := []string{check(status, body, 1)}
	if status, _, _ := f.post(t, path, nil, newKey(t)); status != http.StatusBadRequest {
		t.Fatalf("renew with another key = %d, want 400", status)
	}
	for range 3 {
		status, _, body := f.post(t, path, nil, key)
		token := check(status, body, 1)
		if slices.Contains(tokens, token) {
			t.Fatalf("renewal %d reused an access token", len(tokens))
		}
		tokens = append(tokens, token)
	}
	if err := f.provider.EndActorBinding(t.Context(), registrar, b); err != nil {
		t.Fatal(err)
	}
	for i, token := range tokens {
		if answer := f.introspected(t, token); answer.Active {
			t.Errorf("token %d is still active after ending its binding", i)
		}
	}
	if status, _, _ := f.post(t, path, nil, key); status != http.StatusBadRequest {
		t.Fatalf("renew after end = %d, want 400", status)
	}
	next := registerPilot(t, f, key, 2)
	if next.ID == b.ID {
		t.Fatal("a new generation reused the old binding ID")
	}
	status, body = f.exchange(t, form, key)
	token := check(status, body, 2)
	if err := f.provider.EndActorBinding(t.Context(), registrar, b); err != nil {
		t.Fatal(err)
	}
	if answer := f.introspected(t, token); !answer.Active || answer.BindingGeneration != 2 {
		t.Fatalf("ending generation 1 touched the newer token: %+v", answer)
	}
}

func TestActorBootstrapUsesRegisteredBinding(t *testing.T) {
	f := pilotFixture(t)
	key := newKey(t)
	const target = "https://bootstrap.example.test/v1/oauth/token"
	first := func(uid string, k *ecdsa.PrivateKey) (int, map[string]any) {
		r := httptest.NewRequest(http.MethodPost, target, nil)
		r.Header.Set("DPoP", dpopProof(t, k, target))
		r.Header.Set("X-Owner", "untrusted")
		w := httptest.NewRecorder()
		f.provider.MintActorBootstrap(w, r, target, uid)
		var answer map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		return w.Code, answer
	}
	refuse := func(uid string, k *ecdsa.PrivateKey) {
		t.Helper()
		if status, response := first(uid, k); status != 400 || response["access_token"] != nil {
			t.Fatalf("UID %q: status %d, issued a token: %t", uid, status, response["access_token"] != nil)
		}
	}
	refuse(pilotUID, key)
	b := registerPilot(t, f, key, 2)
	refuse("deleted-uid", key)
	refuse(pilotUID, newKey(t))
	status, response := first(pilotUID, key)
	tok := accessTokenOf(t, status, response)
	verify := func(token string, wantID string) {
		t.Helper()
		a := f.introspected(t, token)
		if !a.Active || a.BootstrapRoute != "actor" || a.Session != wantID || a.Owner != pilotOwner ||
			a.BindingGeneration != 2 || a.Thumbprint != thumbprint(t, key) || a.Service != "" || a.BindingKind != "" || a.PersonPod {
			t.Fatalf("unexpected introspection: %+v", a)
		}
	}
	verify(tok, pilotSession)
	refuse(pilotUID, key)
	path := "/actor-bindings/" + b.ID + "/renew"
	if status, _, _ := f.post(t, path, nil, newKey(t)); status != 400 {
		t.Fatalf("other key renewed: %d", status)
	}
	status, _, response = f.post(t, path, nil, key)
	verify(accessTokenOf(t, status, response), pilotSession)
	for _, tc := range []struct {
		session, kind, uid string
		expiry             *time.Time
	}{
		{session: "", kind: "session", uid: "empty-session"},
		{session: "expired-session", kind: "session", uid: "expired", expiry: new(time.Now().Add(-time.Minute))},
	} {
		_, err := f.store.RegisterActorBinding(t.Context(), oauthstore.ActorBinding{
			ActorUID: tc.uid, Session: tc.session, Owner: pilotOwner, Registrar: registrar,
			Generation: 2, Thumbprint: thumbprint(t, key), CredentialKind: tc.kind, CredentialPerson: person, ExpiresAt: tc.expiry,
		})
		if err != nil {
			t.Fatal(err)
		}
		refuse(tc.uid, key)
	}

	// The fixture writes the trusted record directly; this exercises issuance, not
	// the separate registrar authorization that decides which policy can be stored.
	for _, b := range []oauthstore.ActorBinding{
		{ActorUID: "session-uid", Session: "cohort-session", CredentialKind: "session", CredentialPerson: person, CredentialProjects: []string{project}},
		{ActorUID: "launcher-uid", Session: "launcher-record", CredentialKind: "launcher"},
	} {
		b.Owner, b.Registrar, b.Generation, b.Thumbprint = "fixture-registrar-owner", "fixture-registrar", 3, thumbprint(t, key)
		if _, err := f.store.RegisterActorBinding(t.Context(), b); err != nil {
			t.Fatal(err)
		}
		status, response := first(b.ActorUID, key)
		a := f.introspected(t, accessTokenOf(t, status, response))
		wantKind, wantSession := "", b.Session
		if b.CredentialKind == "launcher" {
			wantSession = ""
			wantKind = "launcher"
		}
		if !a.Active || a.Owner != b.Owner || a.Session != wantSession || a.BindingKind != wantKind ||
			a.Person != b.CredentialPerson || a.Service != "" || a.PersonPod || a.BootstrapRoute != "actor" {
			t.Fatalf("%s credential introspection: %+v", b.CredentialKind, a)
		}
	}
}
