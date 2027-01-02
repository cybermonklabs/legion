package api_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestDaemonDelegationTrade(t *testing.T) {
	t.Parallel()
	f := ciphertest.NewDelegationRig(t, ciphertest.WithAccessLifetime(time.Hour))
	requireDaemonDelegationToken(t, f.Response)
	assertDaemonDelegationIdentity(t, f, f.Subject, f.Response, time.Now())
	var principal string
	if err := f.Broker.Store.Pool.QueryRow(testwait.Context(t),
		`select principal from oauth_session_bindings where session = $1`, f.Subject.Session).Scan(&principal); err != nil {
		t.Fatal(err)
	}
	if want := "account:" + f.Subject.Account; principal != want {
		t.Fatalf("subject-name claim belongs to %q, want subject principal %q, not the daemon", principal, want)
	}
	actor := decode[map[string]any](t, f.Broker.RawIntrospect(t, f.Daemon.AccessToken))
	if actor["session"] != "legion-daemon:ACME" || actor["project_scope"] != "named" || actor["scope"] != "legion-status" || actor["act"] != nil {
		t.Fatalf("delegation changed the actor token's authority: %v", actor)
	}
}

func requireDaemonDelegationToken(t *testing.T, response ciphertest.TokenResponse) {
	t.Helper()
	if response.Status != http.StatusOK || response.AccessToken == "" || response.TokenType != "DPoP" {
		t.Fatalf("registered-session exchange = %d %s, want 200 and a DPoP access token", response.Status, response.Body)
	}
	if response.RefreshToken != "" || response.ExpiresIn <= 0 || response.ExpiresIn > 900 {
		t.Fatalf("delegated token lifetime = %d seconds, refresh present = %t; want 1..900 seconds and no refresh", response.ExpiresIn, response.RefreshToken != "")
	}
	body := decode[map[string]any](t, response.Body)
	for _, field := range []string{"refresh_token", "credential_id", "launcher_credential", "proxy"} {
		if _, exists := body[field]; exists {
			t.Errorf("delegated token answer includes forbidden %s", field)
		}
	}
	if scope, _ := body["scope"].(string); scope != "" {
		t.Errorf("delegated OAuth scope = %q, want empty", scope)
	}
}

// TestDispatchHasADelegatedLoginWhenTheDaemonGetsIt tells Dispatch what the broker's introspection says of the login: the
// agent that the daemon acts for, and that agent's person.
func TestDispatchHasADelegatedLoginWhenTheDaemonGetsIt(t *testing.T) {
	t.Parallel()
	dispatch := projectaccesstest.NewLogins(t)
	f := ciphertest.NewDelegationRig(t, ciphertest.WithLogins(projectaccess.NewLogins(clock.Real(), projectaccess.New(dispatch.URL, dispatch.Account, nil))))
	requireDaemonDelegationToken(t, f.Response)
	want := []oauthwire.IssuedLogin{
		{Session: ciphertest.DelegationDaemonSession, Person: ciphertest.DelegationDaemonPerson, Projects: []string{ciphertest.DelegationProject}, ProjectScope: oauthwire.ProjectScopeNamed},
		{Session: f.Subject.Session, Person: f.Subject.Person, Projects: []string{ciphertest.DelegationProject}, ProjectScope: oauthwire.ProjectScopeNamed},
	}
	if got := dispatch.Recorded(); !reflect.DeepEqual(got, want) {
		t.Errorf("as the daemon gets the agent's login, Dispatch has the logins %+v, want %+v", got, want)
	}
}

// assertDaemonDelegationIdentity checks the delegated token's introspection. traded is a time read
// after the trade answered: the broker starts the token's 15 minutes when it trades, so a time read
// before the trade can fall in an earlier second than the trade and make a correct expiry look late.
func assertDaemonDelegationIdentity(t *testing.T, f *ciphertest.DelegationRig, subject ciphertest.DelegationSubject, response ciphertest.TokenResponse, traded time.Time) {
	t.Helper()
	raw := f.Broker.RawIntrospect(t, response.AccessToken)
	var got struct {
		Active       bool              `json:"active"`
		Subject      string            `json:"sub"`
		Session      string            `json:"session"`
		Actor        map[string]string `json:"act"`
		ProjectScope string            `json:"project_scope"`
		Projects     []string          `json:"projects"`
		Person       string            `json:"person"`
		Service      string            `json:"service"`
		Thumbprint   string            `json:"jkt"`
		ClientID     string            `json:"client_id"`
		ExpiresAt    int64             `json:"exp"`
		Scope        string            `json:"scope"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if !got.Active || got.Subject != subject.Session || got.Session != subject.Session ||
		!reflect.DeepEqual(got.Actor, map[string]string{"sub": "legion-daemon:ACME"}) ||
		got.ProjectScope != "delegated" || !reflect.DeepEqual(got.Projects, []string{"ACME"}) ||
		got.Person != subject.Person || got.Service != subject.Service || got.Scope != "" ||
		got.ClientID != oauthwire.ExchangeClientID || got.Thumbprint != thumbprintOf(t, f.Daemon.Key) {
		t.Fatalf("authenticated delegation introspection = %s; want subject %s, daemon act, one ACME project, subject identity and daemon-key binding", raw, subject.Session)
	}
	if got.ExpiresAt <= time.Now().Unix() || got.ExpiresAt > traded.Add(15*time.Minute).Unix() {
		t.Errorf("delegated expiry = %d, want live and no later than %d despite one-hour configuration", got.ExpiresAt, traded.Add(15*time.Minute).Unix())
	}
	claims := decode[map[string]any](t, raw)
	for _, name := range []string{"ci", "sign_in", "as_of", "machine", "credential_id"} {
		if _, exists := claims[name]; exists {
			t.Errorf("delegated introspection carries forbidden %s", name)
		}
	}
}
