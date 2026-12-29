package api_test

import (
	"crypto/ecdsa"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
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

// TestActorBindingRegistrationUnderAnotherAccountsHoldIs409 registers the pilot's binding, names
// another pilot account on it, as a replica configured for that account registered it, and sends
// the same registration again. The store refuses it, since a registration never re-points a
// holder another registration recorded, and the route answers that refusal as a conflict the
// caller can read, not as a fault of the broker's.
func TestActorBindingRegistrationUnderAnotherAccountsHoldIs409(t *testing.T) {
	t.Parallel()
	r := newPilotRig(t)
	if status, body := r.register(t, testPilot.Person); status != http.StatusOK {
		t.Fatalf("register the pilot's binding = %d %s, want 200", status, body)
	}
	const other = "google:other-pilot@example.com"
	named, err := r.Store.Pool.Exec(t.Context(), `update oauth_actor_bindings set holder = $2 where session = $1 and ended_at is null`,
		testPilot.Session, other)
	if err != nil || named.RowsAffected() != 1 {
		t.Fatalf("name another pilot account on the binding: %d rows, %v", named.RowsAffected(), err)
	}
	status, body := r.register(t, testPilot.Person)
	if status != http.StatusConflict || decode[wireError](t, body).Code != "ACTOR_SESSION_HELD" {
		t.Fatalf("the registration under another account's hold = %d %s, want 409 ACTOR_SESSION_HELD", status, body)
	}
	if !strings.Contains(decode[wireError](t, body).Error, testPilot.Session) {
		t.Errorf("the refusal reads %s; want it to name the session %s", body, testPilot.Session)
	}
}
