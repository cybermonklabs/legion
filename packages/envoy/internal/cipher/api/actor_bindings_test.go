package api_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
)

func TestActorBindingRegistrationBeyondTheRegistrarsAuthorityIs403(t *testing.T) {
	t.Parallel()
	pilot := exchange.ActorPilot{Account: "actor-pilot@example-project.iam.gserviceaccount.com", Subject: "110", ActorUID: "actor-uid",
		Registrar: daemonAccount, Owner: "theorem-session", Session: "pilot-session", Person: "ada@example.com", Project: "ACME"}
	ts := newProfiledTestServer(t, "", func(*api.Deps) {}, ciphertest.WithExchange(func(c *oauth.ExchangeConfig) { c.ActorPilot = &pilot }))
	bearer := map[string]string{"Authorization": "Bearer " + ts.accountToken(t, daemonAccount, "", time.Hour)}
	register := func(person string) (int, []byte) {
		t.Helper()
		return ts.req(t, http.MethodPost, "/v1/oauth/exchange/actor-bindings", bearer, map[string]any{
			"session": pilot.Session, "actor_uid": pilot.ActorUID, "binding_generation": 1, "thumbprint": strings.Repeat("A", 43),
			"person": person, "project_scope": "named", "projects": []string{pilot.Project},
		})
	}
	if status, body := register("mallory@example.com"); status != http.StatusForbidden || decode[wireError](t, body).Code != "ACTOR_GRANT_BEYOND_AUTHORITY" {
		t.Fatalf("a registration granting another person = %d %s, want 403 ACTOR_GRANT_BEYOND_AUTHORITY", status, body)
	}
	if status, body := register(pilot.Person); status != http.StatusOK {
		t.Fatalf("the registration within the registrar's authority = %d %s, want 200", status, body)
	}
}
