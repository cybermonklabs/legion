package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
)

func mintedTokensValue(t *testing.T, life time.Duration) string {
	t.Helper()
	installations := map[string]any{}
	for i, account := range []string{"acme", "ada"} {
		installations[account] = map[string]any{
			"installation_id": 41 + i, "token": "ghs_stored_" + account,
			"expires_at":  time.Now().Add(life).UTC().Format(time.RFC3339),
			"permissions": map[string]string{"contents": "read", "metadata": "read"}, "repository_selection": "all",
		}
	}
	value, err := json.Marshal(map[string]any{"shapeVersion": 1, "installations": installations})
	if err != nil {
		t.Fatal(err)
	}
	return string(value)
}

func newMintedServer(t *testing.T) *profileServer {
	t.Helper()
	file := policytest.ProfilesFile(`{"name": "TOKENS_READ", "source": "APP_TOKENS", "github": {"accounts": ["acme", "ada"], "permissions": {"contents": "read", "metadata": "read"}, "value": "token"}}`)
	s := &profileServer{}
	s.testServer = newProfiledTestServer(t, file, func(d *api.Deps) {
		d.Machine.Minters = map[string]requests.TypeMinter{policy.TypeGitHubInstallations: {Mint: secrets.GitHubInstallations{}.Mint, Metadata: secrets.GitHubInstallations{}.Metadata}}
	})
	s.Secrets.Put(policytest.TypeSecret("APP_TOKENS", testApprover, policy.TierAgent, policy.TypeGitHubInstallations, mintedTokensValue(t, 50*time.Minute)))
	if status, body := s.sessionReread(t, "TOKENS_READ"); status != http.StatusOK {
		t.Fatalf("reread TOKENS_READ = %d %s", status, body)
	}
	s.enrollmentID, s.key = s.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
	return s
}

// If this test fails because it is brittle, delete it.
func TestATargetNamingRepositoriesOfAMintedInstallationsProfileIs400TargetRepositoriesRefused(t *testing.T) {
	t.Parallel()
	served := time.Now().Add(50*time.Minute - secrets.MintedTokenMargin)
	s := newMintedServer(t)
	status, reply, body := s.askTargeted(t, "TOKENS_READ", "https://github.com/ada/proofs")
	if status != http.StatusBadRequest || reply.Code != "TARGET_REPOSITORIES_REFUSED" || !strings.Contains(reply.Error, "--target ada") {
		t.Fatalf("POST /v1/requests for TOKENS_READ --target ada/proofs = %d %s; want 400 TARGET_REPOSITORIES_REFUSED telling the caller --target ada", status, body)
	}
	if rows, records := s.pendingRows(t); rows != 0 || records != 0 {
		t.Fatalf("the refused target left %d request rows and %d records; want none", rows, records)
	}

	status, body = s.request(t, "TOKENS_READ", map[string]any{"request": signTargetRequest(t, s.key, s.URL, "TOKENS_READ", "https://github.com/ada")})
	created := decode[wireCreateRequestResponse](t, body)
	if status != http.StatusOK || created.GrantID == nil {
		t.Fatalf("POST /v1/requests for TOKENS_READ --target ada = %d %s; want an automatic grant", status, body)
	}
	grantEnd := s.grantEnd(t, *created.GrantID)
	status, body = s.values(t, *created.GrantID, nil)
	var released struct {
		Values         map[string]string    `json:"values"`
		ExpiresAt      *time.Time           `json:"expires_at"`
		ValueExpiresAt map[string]time.Time `json:"value_expires_at"`
	}
	if err := json.Unmarshal(body, &released); err != nil || status != http.StatusOK || released.Values["TOKENS_READ"] != "ghs_stored_ada" {
		t.Fatalf("POST values = %d %s; want ada's stored token", status, body)
	}
	if end, named := released.ValueExpiresAt["TOKENS_READ"]; len(released.ValueExpiresAt) != 1 || !named || end.After(served.Add(time.Minute)) || end.Before(served.Add(-time.Second)) {
		t.Errorf("value_expires_at = %v, want the end of the stored token's serving, about %s, under TOKENS_READ alone", released.ValueExpiresAt, served)
	}
	if !sameEnd(released.ExpiresAt, grantEnd) {
		t.Errorf("expires_at = %v, want the grant's own end, %v", released.ExpiresAt, grantEnd)
	}
}

// If this test fails because it is brittle, delete it.
func TestAReleaseOfAStoredTokenWithinTheMarginOfItsExpiryIs502MintFailed(t *testing.T) {
	t.Parallel()
	s := newMintedServer(t)
	status, body := s.request(t, "TOKENS_READ", map[string]any{"request": signTargetRequest(t, s.key, s.URL, "TOKENS_READ", "https://github.com/ada")})
	created := decode[wireCreateRequestResponse](t, body)
	if status != http.StatusOK || created.GrantID == nil {
		t.Fatalf("POST /v1/requests for TOKENS_READ --target ada = %d %s; want an automatic grant", status, body)
	}
	s.Secrets.Put(policytest.TypeSecret("APP_TOKENS", testApprover, policy.TierAgent, policy.TypeGitHubInstallations, mintedTokensValue(t, 10*time.Minute)))
	status, body = s.values(t, *created.GrantID, nil)
	reply := decode[wireError](t, body)
	if status != http.StatusBadGateway || reply.Code != "MINT_FAILED" || !strings.Contains(reply.Error, "expires at") || strings.Contains(string(body), "ghs_stored_ada") {
		t.Fatalf("POST values over a token of ten minutes left = %d %s; want 502 MINT_FAILED naming its expiry and not the token", status, body)
	}
}
