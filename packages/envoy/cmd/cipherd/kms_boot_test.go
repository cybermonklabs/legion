package main

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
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
// App 123456 to a Cloud KMS key version, which BROKER_KMS_APP_SECRETS binds to the secret, and a
// second secret, MALLORY, holding the very same value, which the setting binds to nothing: anyone
// who may write a secret may write that value. The first load refuses MALLORY value-malformed with
// no signature, and has Cloud KMS sign once for the bound secret and asks GitHub's GET /app. Where
// GitHub answers another App, the pod serves the bound secret not at all, refusing it as
// value-malformed with the App GitHub answered. Where it answers App 123456, the control, the
// secret is served, and the first release carries the token the boot signed: Cloud KMS signs nothing
// more and GET /app is not asked again; a release from MALLORY is refused as the deployment's
// binding, with no signature. Named revert: leave the loader's check out (policyLoader's
// CheckValue), and the other App's binding is served; sign on the value alone, and MALLORY is
// served and mints.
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
			cfg := config.Config{
				PolicyConfiguration: policy.Configuration{Prefix: policytest.Prefix}, Secrets: awsSecretsConfig(t, policytest.Prefix), AirlockTestGitHubAPIBase: github.serve(t).URL,
				KMSAppSecrets: map[string]string{"APP_KEY": policytest.FixtureKMSKeyVersion},
			}
			signer := &secrets.KMS{Signers: kms.Client()}
			reader := newGroupReader(cfg, "", oauth2.StaticTokenSource(&oauth2.Token{AccessToken: podBearer}))
			value := policytest.TypeValue(policy.TypeGitHubAppKMS)
			local := memory.New(
				policytest.TypeSecret("APP_KEY", policy.OwnerShared, policy.TierAgent, policy.TypeGitHubAppKMS, value),
				policytest.TypeSecret("MALLORY", policy.OwnerShared, policy.TierAgent, policy.TypeGitHubAppKMS, value),
			)
			profiles := policytest.Profiles(t, policytest.ProfilesFile(policytest.AppProfile("APP_KEY"), policytest.AppProfile("MALLORY")))

			current, err := loadFirstPolicy(t.Context(), policyLoader(cfg, nil, local, profiles, metrics.New(), reader, newGitHubApp(cfg, nil, signer)), reader, metrics.New(), firstGroupReadsWait)
			if err != nil {
				t.Fatalf("loadFirstPolicy: %v", err)
			}
			if asked, checked := len(kms.Asked()), github.count("GET /app"); asked != 1 || checked != 1 {
				t.Fatalf("the first load asked Cloud KMS %d times and GET /app %d times; want one signature and one GET /app, the bound secret's", asked, checked)
			}
			set := current.Get()
			if _, served := set.Secrets["MALLORY"]; served || set.Refused[policytest.ID("MALLORY")].Reason != policy.ReasonValueMalformed {
				t.Fatalf("MALLORY, which the deployment binds to no key version, is served %t and refused as %+v; want it refused %s", served, set.Refused[policytest.ID("MALLORY")], policy.ReasonValueMalformed)
			}
			_, served := set.Secrets["APP_KEY"]
			if served != row.served {
				t.Fatalf("after the first load APP_KEY is served %t; want %t (refused: %+v)", served, row.served, set.Refused)
			}
			if !row.served {
				refusal, refused := set.Refused[policytest.ID("APP_KEY")]
				if !refused || refusal.Reason != policy.ReasonValueMalformed || !strings.Contains(refusal.Detail, row.answered) {
					t.Fatalf("APP_KEY is refused as %+v; want %s naming the App GitHub answered", refusal, policy.ReasonValueMalformed)
				}
				return
			}
			machine := newRequestMachine(cfg, nil, current, nil, nil, nil, nil, signer, nil, reader)
			release := func(name string) (secrets.Minted, error) {
				return machine.Minters[policy.TypeGitHubAppKMS].Mint(t.Context(), secrets.MintRequest{
					Name: name, Source: name, Type: policy.TypeGitHubAppKMS, Value: value,
					GitHub: &secrets.GitHubScope{Accounts: []string{"acme"}, Permissions: map[string]string{"metadata": "read"}},
				})
			}
			minted, err := release("APP_KEY")
			if err != nil || !strings.Contains(minted.Value, "ghs_acme") {
				t.Fatalf("the first release = %q, %v; want acme's token", minted.Value, err)
			}
			if minted, err := release("MALLORY"); minted.Value != "" || !errors.Is(err, secrets.ErrMintNotBound) {
				t.Fatalf("a release from MALLORY = %q, %v; want no token and the deployment's binding refusal", minted.Value, err)
			}
			if asked, checked := len(kms.Asked()), github.count("GET /app"); asked != 1 || checked != 1 {
				t.Fatalf("after the releases Cloud KMS was asked %d times and GET /app %d times; want the boot's one each, its token reused", asked, checked)
			}
		})
	}
}

// TestBootLogsTheBoundVersionsFingerprintInGitHubsForm boots the broker's policy as main wires it
// over a github-app-kms secret that BROKER_KMS_APP_SECRETS binds to its key version, and reads the
// one `github app kms binding` line the boot writes: the App id, the bound version's name and the
// fingerprint of its public key as GitHub's App settings page shows a key, SHA256: and the standard
// base64 of the SHA-256 of the key's DER SubjectPublicKeyInfo, computed here from the key itself,
// and no key material. The message is matched as written, not through secrets.KMSBindingMessage:
// the deployment's import instructions read the line by that literal text. Named revert: log no
// binding line, under another message, or the fingerprint in another form, and the line is missing
// or differs.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (main.captureLog, logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestBootLogsTheBoundVersionsFingerprintInGitHubsForm(t *testing.T) {
	const bindingLine = `msg="github app kms binding"`
	logged := captureLog(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(der)
	fingerprint := "SHA256:" + base64.StdEncoding.EncodeToString(sum[:])
	kms := kmssigntest.Start(t)
	kms.AddVersion(policytest.FixtureKMSKeyVersion, key)
	github := &bootGitHub{appID: "123456", calls: map[string]int{}}
	cfg := config.Config{
		PolicyConfiguration: policy.Configuration{Prefix: policytest.Prefix}, Secrets: awsSecretsConfig(t, policytest.Prefix), AirlockTestGitHubAPIBase: github.serve(t).URL,
		KMSAppSecrets: map[string]string{"APP_KEY": policytest.FixtureKMSKeyVersion},
	}
	reader := newGroupReader(cfg, "", oauth2.StaticTokenSource(&oauth2.Token{AccessToken: podBearer}))
	local := memory.New(policytest.TypeSecret("APP_KEY", policy.OwnerShared, policy.TierAgent, policy.TypeGitHubAppKMS, policytest.TypeValue(policy.TypeGitHubAppKMS)))
	profiles := policytest.Profiles(t, policytest.ProfilesFile(policytest.AppProfile("APP_KEY")))
	if _, err := loadFirstPolicy(t.Context(), policyLoader(cfg, nil, local, profiles, metrics.New(), reader, newGitHubApp(cfg, nil, &secrets.KMS{Signers: kms.Client()})), reader, metrics.New(), firstGroupReadsWait); err != nil {
		t.Fatalf("loadFirstPolicy: %v", err)
	}
	var line string
	for deadline := time.Now().Add(10 * time.Second); line == ""; time.Sleep(10 * time.Millisecond) {
		for candidate := range strings.Lines(logged.String()) {
			if strings.Contains(candidate, bindingLine) {
				line = candidate
			}
		}
		if line == "" && time.Now().After(deadline) {
			t.Fatalf("the boot logged no %s line within 10 s; the log reads:\n%s", bindingLine, logged.String())
		}
	}
	// The text handler quotes a value that holds '=', as base64's padding does.
	for _, want := range []string{"level=INFO", "app=123456", "kms_key_version=" + policytest.FixtureKMSKeyVersion, "public_key_fingerprint=" + strconv.Quote(fingerprint)} {
		if !strings.Contains(line, want) {
			t.Fatalf("the binding line is %q; want it to carry %s", line, want)
		}
	}
	if strings.Contains(line, "BEGIN") || strings.Contains(line, base64.StdEncoding.EncodeToString(der)[:40]) {
		t.Fatalf("the binding line %q carries key material", line)
	}
	if count := strings.Count(logged.String(), bindingLine); count != 1 {
		t.Fatalf("the boot logged %d binding lines; want one", count)
	}
}
