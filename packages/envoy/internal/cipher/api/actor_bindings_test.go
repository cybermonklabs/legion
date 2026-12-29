package api_test

import (
	"crypto/ecdsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

var testPilot = exchange.ActorPilot{Account: "actor-pilot@example-project.iam.gserviceaccount.com", Subject: "123456", ActorUID: "actor-uid",
	Registrar: daemonAccount, Owner: "example-session", Session: "pilot-session", Person: "ada@example.com", Project: "ACME"}

type pilotRig struct {
	*testServer
	google    *oidctest.Issuer
	googleKey *oidctest.Key
	key       *ecdsa.PrivateKey
	registrar map[string]string
}

func newPilotRig(t *testing.T) *pilotRig {
	t.Helper()
	google := oidctest.New(t)
	googleKey := google.PublishKey(t, "google-key")
	ts := newProfiledTestServer(t, "", func(*api.Deps) {}, ciphertest.WithGoogleIssuer(google), ciphertest.WithActorPilot(testPilot))
	return &pilotRig{testServer: ts, google: google, googleKey: googleKey, key: newSigningKey(t),
		registrar: map[string]string{"Authorization": "Bearer " + ts.accountToken(t, daemonAccount, "", time.Hour)}}
}

func (r *pilotRig) register(t *testing.T, person string) (int, []byte) {
	t.Helper()
	jkt, err := proof.Thumbprint(&r.key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return r.req(t, http.MethodPost, "/v1/oauth/exchange/actor-bindings", r.registrar, map[string]any{
		"session": testPilot.Session, "actor_uid": testPilot.ActorUID, "binding_generation": 1, "thumbprint": jkt,
		"person": person, "project_scope": oauthwire.ProjectScopeNamed, "projects": []string{testPilot.Project},
	})
}

// The registration reply's fields a client reads are the row the broker stored, not the request.
func TestActorBindingRegistrationBeyondTheRegistrarsAuthorityIs403(t *testing.T) {
	t.Parallel()
	r := newPilotRig(t)
	if status, body := r.register(t, "mallory@example.com"); status != http.StatusForbidden || decode[wireError](t, body).Code != "ACTOR_GRANT_BEYOND_AUTHORITY" {
		t.Fatalf("a registration granting another person = %d %s, want 403 ACTOR_GRANT_BEYOND_AUTHORITY", status, body)
	}
	status, body := r.register(t, testPilot.Person)
	if status != http.StatusOK {
		t.Fatalf("the registration within the registrar's authority = %d %s, want 200", status, body)
	}
	row, err := oauthstore.New(r.Store.Pool).ActorBindingForSession(t.Context(), testPilot.Session)
	if err != nil {
		t.Fatalf("read the stored binding: %v", err)
	}
	var reply struct {
		ID           string   `json:"binding_id"`
		Session      string   `json:"session"`
		ActorUID     string   `json:"actor_uid"`
		Generation   int64    `json:"binding_generation"`
		Registrar    string   `json:"registrar"`
		Owner        string   `json:"owner"`
		Thumbprint   string   `json:"thumbprint"`
		Person       string   `json:"person"`
		ProjectScope string   `json:"project_scope"`
		Projects     []string `json:"projects"`
	}
	if err := json.Unmarshal(body, &reply); err != nil {
		t.Fatal(err)
	}
	if reply.ID != row.ID || reply.Session != row.Session || reply.ActorUID != row.ActorUID || reply.Generation != row.Generation ||
		reply.Registrar != row.Registrar || reply.Owner != row.Owner || reply.Thumbprint != row.Thumbprint || reply.Person != row.Person ||
		reply.ProjectScope != row.ProjectScope || !slices.Equal(reply.Projects, row.Projects) {
		t.Fatalf("the registration reply %s; want the stored row %+v", body, row)
	}
}

// TestThePilotTokensIntrospectionOmitsOtherCredentialKinds reads the pilot's token back through
// the introspection route, as a resource server does: it names the binding's session, owner,
// generation and key, and none of the fields that mark a service's, a person pod's or another
// binding kind's token.
func TestThePilotTokensIntrospectionOmitsOtherCredentialKinds(t *testing.T) {
	t.Parallel()
	r := newPilotRig(t)
	if status, body := r.register(t, testPilot.Person); status != http.StatusOK {
		t.Fatalf("register the pilot's binding = %d %s", status, body)
	}
	now := time.Now()
	googleToken := r.google.Mint(t, r.googleKey, map[string]any{
		"iss": r.google.URL(), "sub": testPilot.Subject, "aud": ciphertest.GoogleMachineAudience,
		"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(30 * time.Minute).Unix(),
		"email": testPilot.Account, "email_verified": true,
	})
	minted := tokenEndpointCall(t, r.URL, r.key, url.Values{
		"grant_type": {cipherclient.GrantTypeTokenExchange}, "client_id": {oauthwire.ExchangeClientID},
		"subject_token": {googleToken}, oauth.FormSubjectTokenType: {oauthwire.SubjectTokenTypeGoogle},
		oauthwire.FormSession: {testPilot.Session},
	})
	var token struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(minted.body, &token); minted.status != http.StatusOK || err != nil || token.AccessToken == "" {
		t.Fatalf("the pilot's exchange = %d %s, want 200 and an access token", minted.status, minted.body)
	}
	status, body := r.raw(t, http.MethodPost, "/v1/oauth/introspect",
		map[string]string{"Authorization": "Bearer " + r.uiToken, "Content-Type": "application/x-www-form-urlencoded"},
		strings.NewReader(url.Values{"token": {token.AccessToken}}.Encode()))
	var answer map[string]any
	if err := json.Unmarshal(body, &answer); status != http.StatusOK || err != nil || answer["active"] != true {
		t.Fatalf("introspection of the pilot's token = %d %s, want 200 and active", status, body)
	}
	row, err := oauthstore.New(r.Store.Pool).ActorBindingForSession(t.Context(), testPilot.Session)
	if err != nil {
		t.Fatalf("read the stored binding: %v", err)
	}
	for field, want := range map[string]any{"session": row.Session, "owner": row.Owner, "binding_generation": float64(row.Generation), "jkt": row.Thumbprint} {
		if answer[field] != want {
			t.Errorf("introspection's %s = %v, want the binding's %v", field, answer[field], want)
		}
	}
	for _, field := range []string{"binding_kind", "service", "person_pod"} {
		if value, present := answer[field]; present {
			t.Errorf("introspection of the pilot's token carries %s = %v; want it absent", field, value)
		}
	}
}

func TestTesterPilotHoldHTTP(t *testing.T) {
	r := newPilotRig(t)
	if status, body := r.register(t, testPilot.Person); status != http.StatusOK {
		t.Fatalf("register the pilot on the configured broker = %d %s, want 200", status, body)
	}
	token := r.machineToken(t, ciphertest.DaemonExchangeAccount, "mixed-settings-daemon")
	thumbprint := thumbprintOf(t, newSigningKey(t))
	status, body := r.registerPane(t, token, testPilot.Session, thumbprint, 1)
	if refusal := decode[wireError](t, body); status != http.StatusBadRequest || refusal.Code != "SESSION_INVALID" {
		t.Fatalf("configured broker's pane registration = %d %s, want 400 SESSION_INVALID", status, body)
	}

	deps := r.deps
	deps.OAuth = ciphertest.NewOAuthProvider(t, r.Store, r.podIssuer,
		ciphertest.WithPaneRegistrar(otherPersonPaneAccount, otherPerson, otherPersonSession))
	mux := http.NewServeMux()
	api.Register(mux, deps)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	replica := &testServer{URL: server.URL}
	otherToken := r.machineToken(t, otherPersonPaneAccount, "mixed-settings-other-person")
	status, body = replica.registerPane(t, otherToken, testPilot.Session, thumbprint, 1)
	if status != http.StatusConflict || decode[wireError](t, body).Code != "SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR" {
		t.Errorf("unconfigured replica's pane registration = %d %s, want 409 SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR", status, body)
	} else {
		t.Logf("unconfigured replica's pane registration = %d %s", status, body)
	}
	const paneCount = `select (select count(*) from oauth_pane_sessions where session = $1) + (select count(*) from pane_session_registrars where session_name = $1)`
	var rows int
	if err := r.Store.Pool.QueryRow(t.Context(), paneCount, testPilot.Session).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("unconfigured replica's registration left %d pane rows (%v), want 0", rows, err)
	} else {
		t.Logf("unconfigured replica's registration left %d pane rows", rows)
	}

	const finite = "tester-ordinary-unresolved-hold"
	if _, err := r.Store.Pool.Exec(t.Context(), `insert into oauth_session_bindings (session, principal, expires_at) values ($1, $2, now() + interval '1 hour')`, finite, kubernetes.Principal(unlistedAccount)); err != nil {
		t.Fatalf("set up an ordinary hold from an unknown pod: %v", err)
	}
	machine := kubernetes.Principal(otherPersonPaneAccount)
	for _, session := range []string{finite, "tester-no-hold"} {
		replica.registersPane(t, "pane registration of "+session, otherToken, session, thumbprint, 1,
			wirePaneSession{Machine: machine, Session: session, Thumbprint: thumbprint, Generation: 1})
		if err := r.Store.Pool.QueryRow(t.Context(), paneCount, session).Scan(&rows); err != nil || rows != 2 {
			t.Errorf("successful registration of %s wrote %d pane rows (%v), want 2", session, rows, err)
		}
	}
}

func TestTesterReservationReleasesEndedPilotHold(t *testing.T) {
	r := newPilotRig(t)
	if status, body := r.register(t, testPilot.Person); status != http.StatusOK {
		t.Fatalf("register the pilot = %d %s, want 200", status, body)
	}
	binding, err := r.sessions.ActorBindingForSession(t.Context(), testPilot.Session)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.sessions.EndActorBinding(t.Context(), binding); err != nil {
		t.Fatal(err)
	}
	const expiry = `select expires_at = 'infinity'::timestamptz,
		expires_at between now() + interval '89 days' and now() + interval '91 days'
		from oauth_session_bindings where session = $1`
	var infinite, near90Days bool
	if err := r.Store.Pool.QueryRow(t.Context(), expiry, testPilot.Session).Scan(&infinite, &near90Days); err != nil || !infinite {
		t.Fatalf("ended pilot name before the pass: no expiry=%t, %v; want no expiry", infinite, err)
	}
	if _, err := r.sessions.ReserveSessions(t.Context(), map[string]string{}); err != nil {
		t.Fatal(err)
	}
	if err := r.Store.Pool.QueryRow(t.Context(), expiry, testPilot.Session).Scan(&infinite, &near90Days); err != nil || infinite || !near90Days {
		t.Fatalf("ended pilot name after the pass: no expiry=%t, about 90 days=%t, %v; want 90-day expiry", infinite, near90Days, err)
	}
	t.Logf("ended pilot name went from no expiry to about 90 days")
}
