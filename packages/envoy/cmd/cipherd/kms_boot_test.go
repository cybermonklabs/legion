package main

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/kmssign/kmssigntest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/metrics"
)

// bootGitHub is a stub GitHub whose GET /app answers the App id appID, whose one installation is on
// acme, and which mints that installation a token holding metadata at read. It counts each call it
// receives by "<method> <path>".
type bootGitHub struct {
	appID string

	mu    sync.Mutex
	calls map[string]int
}

func (g *bootGitHub) serve(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.calls[r.Method+" "+r.URL.Path]++
		g.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/app":
			_, _ = fmt.Fprintf(w, `{"id": %s, "slug": "widgets-app"}`, g.appID)
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 7, "account": map[string]string{"login": "acme"}, "permissions": map[string]string{"metadata": "read"}}})
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/7/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_acme", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339), "permissions": map[string]string{"metadata": "read"}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func (g *bootGitHub) count(call string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls[call]
}

// TestBootRefusesAKMSSourceOfAnotherApp boots the broker's policy as main wires it (policyLoader,
// loadFirstPolicy, newGitHubApp, newRequestMachine) over a github-app-kms secret whose value binds
// App 123456 to a Cloud KMS key version: the first load has Cloud KMS sign once and asks GitHub's
// GET /app. Where GitHub answers another App, the pod serves the secret not at all, refusing it as
// value-malformed with the App GitHub answered. Where it answers App 123456, the control, the
// secret is served, and the first release carries the token the boot signed: Cloud KMS signs nothing
// more and GET /app is not asked again. Named revert: leave the loader's check out (policyLoader's
// CheckValue), and the other App's binding is served.
func TestBootRefusesAKMSSourceOfAnotherApp(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name     string
		answered string
		served   bool
	}{
		{"GitHub answers another App", "654321", false},
		{"GitHub answers the value's App", "123456", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			kms := kmssigntest.Start(t)
			kms.AddVersion(policytest.FixtureKMSKeyVersion, key)
			github := &bootGitHub{appID: row.answered, calls: map[string]int{}}
			cfg := config.Config{Secrets: awsSecretsConfig(t, policytest.Prefix), AirlockTestGitHubAPIBase: github.serve(t).URL}
			signer := &secrets.KMS{Signers: kms.Client()}
			reader := newGroupReader(cfg, "", oauth2.StaticTokenSource(&oauth2.Token{AccessToken: podBearer}))
			local := memory.New(policytest.TypeSecret("APP_KEY", policy.OwnerShared, policy.TierAgent, policy.TypeGitHubAppKMS, policytest.TypeValue(policy.TypeGitHubAppKMS)))
			profiles := policytest.Profiles(t, policytest.ProfilesFile(policytest.AppProfile("APP_KEY")))

			current, err := loadFirstPolicy(t.Context(), policyLoader(cfg, local, profiles, metrics.New(), reader, newGitHubApp(cfg, nil, signer)), reader, metrics.New(), firstGroupReadsWait)
			if err != nil {
				t.Fatalf("loadFirstPolicy: %v", err)
			}
			if asked, checked := len(kms.Asked()), github.count("GET /app"); asked != 1 || checked != 1 {
				t.Fatalf("the first load asked Cloud KMS %d times and GET /app %d times; want one signature and one GET /app", asked, checked)
			}
			set := current.Get()
			_, served := set.Secrets["APP_KEY"]
			if served != row.served {
				t.Fatalf("after the first load APP_KEY is served %t; want %t (refused: %+v)", served, row.served, set.Refused)
			}
			if !row.served {
				refusal, refused := set.Refused[policytest.ID("APP_KEY")]
				if !refused || refusal.Reason != policy.ReasonValueMalformed || !strings.Contains(refusal.Detail, "GitHub answers App 654321") {
					t.Fatalf("APP_KEY is refused as %+v; want %s naming the App GitHub answered", refusal, policy.ReasonValueMalformed)
				}
				return
			}
			machine := newRequestMachine(cfg, nil, current, nil, nil, nil, nil, signer, nil, reader)
			minted, err := machine.Minters[policy.TypeGitHubAppKMS](t.Context(), secrets.MintRequest{
				Name: "APP_KEY", Source: "APP_KEY", Type: policy.TypeGitHubAppKMS, Value: policytest.TypeValue(policy.TypeGitHubAppKMS),
				GitHub: &secrets.GitHubScope{Accounts: []string{"acme"}, Permissions: map[string]string{"metadata": "read"}},
			})
			if err != nil || !strings.Contains(minted.Value, "ghs_acme") {
				t.Fatalf("the first release = %q, %v; want acme's token", minted.Value, err)
			}
			if asked, checked := len(kms.Asked()), github.count("GET /app"); asked != 1 || checked != 1 {
				t.Fatalf("after the first release Cloud KMS was asked %d times and GET /app %d times; want the boot's one each, its token reused", asked, checked)
			}
		})
	}
}
