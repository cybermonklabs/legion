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

	"github.com/sjawhar/envoy/internal/cipher/approval"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/kmssign/kmssigntest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
	line := testwait.Until(t, "the boot's "+bindingLine+" line", func() (string, bool) {
		for candidate := range strings.Lines(logged.String()) {
			if strings.Contains(candidate, bindingLine) {
				return candidate, true
			}
		}
		return "", false
	})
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

func TestGoogleSessionMinterUsesTheSharedClientAndItsOwnBindings(t *testing.T) {
	t.Parallel()
	const name = "SESSION"
	const version = policytest.FixtureGoogleSessionKeyVersion
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	stub := kmssigntest.Start(t)
	stub.AddVersion(version, key)
	kms := &secrets.KMS{Signers: stub.Client()}
	applied := []config.GoogleSessionAppliedKey{{Kid: "sessions-1", KeyVersion: version, Thumbprint: "thumbprint"}}
	cfg := config.Config{
		Secrets:       awsSecretsConfig(t, policytest.Prefix),
		KMSAppSecrets: map[string]string{name: version},
	}
	m := newRequestMachine(cfg, nil, nil, nil, nil, nil, nil, kms, nil, nil)
	req := secrets.MintRequest{
		Name: name, Source: name, Type: policy.TypeGoogleSession, Value: policytest.TypeValue(policy.TypeGoogleSession),
		Session: "Enrolled-42", Runtime: "dev-box-acme-dev", Service: "fleet", GrantEnd: time.Now().Add(time.Minute),
	}
	// A secret BROKER_GOOGLE_SESSION_ISSUE does not name issues nothing, whatever else is bound:
	// the gate is the outermost refusal, so this is the state of every secret until a reviewed
	// change names it.
	result, err := m.Minters[policy.TypeGoogleSession].Mint(t.Context(), req)
	if result.Value != "" || secrets.MintErrorClass(err) != "issuance" || len(stub.Asked()) != 0 {
		t.Fatalf("an unnamed secret returned token %t, class %s and calls %v", result.Value != "", secrets.MintErrorClass(err), stub.Asked())
	}
	cfg.GoogleSessionIssue = map[string]config.GoogleSessionIssuance{name: {Pin: "1", Keys: applied}}
	m = newRequestMachine(cfg, nil, nil, nil, nil, nil, nil, kms, nil, nil)
	result, err = m.Minters[policy.TypeGoogleSession].Mint(t.Context(), req)
	if result.Value != "" || secrets.MintErrorClass(err) != "binding" || len(stub.Asked()) != 0 {
		t.Fatalf("GitHub-only binding returned token %t, class %s and calls %v", result.Value != "", secrets.MintErrorClass(err), stub.Asked())
	}
	cfg.GoogleSessionSecrets = map[string]string{name: version}
	m = newRequestMachine(cfg, nil, nil, nil, nil, nil, nil, kms, nil, nil)
	result, err = m.Minters[policy.TypeGoogleSession].Mint(t.Context(), req)
	if calls := stub.Asked(); err != nil || result.Value == "" || len(calls) != 1 || calls[0] != version {
		t.Fatalf("Google binding returned token %t, calls %v and error %v", result.Value != "", calls, err)
	}
	// The applied set, not the pin number, is what admits the signer: a set holding another key
	// version refuses, though the pin and the binding are unchanged.
	cfg.GoogleSessionIssue = map[string]config.GoogleSessionIssuance{name: {Pin: "1", Keys: []config.GoogleSessionAppliedKey{
		{Kid: "sessions-1", KeyVersion: strings.TrimSuffix(version, "1") + "2", Thumbprint: "thumbprint"},
	}}}
	m = newRequestMachine(cfg, nil, nil, nil, nil, nil, nil, kms, nil, nil)
	signatures := len(stub.Asked())
	elsewhere, err := m.Minters[policy.TypeGoogleSession].Mint(t.Context(), req)
	if elsewhere.Value != "" || secrets.MintErrorClass(err) != "issuance" || len(stub.Asked()) != signatures {
		t.Fatalf("a signer outside the applied keys returned token %t, class %s (%v) and %d new signatures", elsewhere.Value != "", secrets.MintErrorClass(err), err, len(stub.Asked())-signatures)
	}
}

// Controls: build the minter with no PersonDomain, with another setting's domain, or with any
// domain hardcoded. A person's owner is the local part of their email, so the domain the boot
// gives the minter is the whole of what keeps one person's subject from being asserted for a
// person of another domain. Two configurations, each minting for its own domain and refusing the
// other's, so no fixed domain in the boot can satisfy both rows.
func TestGoogleSessionMinterTakesItsSignInDomainFromTheConfiguration(t *testing.T) {
	t.Parallel()
	const name = "SESSION"
	const version = policytest.FixtureGoogleSessionKeyVersion
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	stub := kmssigntest.Start(t)
	stub.AddVersion(version, key)
	for _, row := range []struct{ domain, mints, refused string }{
		{"example.com", "ada@example.com", "ada@other.example"},
		{"other.example", "ada@other.example", "ada@example.com"},
	} {
		t.Run(row.domain, func(t *testing.T) {
			cfg := config.Config{
				Secrets:              awsSecretsConfig(t, policytest.Prefix),
				GoogleSessionSecrets: map[string]string{name: version},
				GoogleSessionIssue: map[string]config.GoogleSessionIssuance{name: {Pin: "1", Keys: []config.GoogleSessionAppliedKey{
					{Kid: "sessions-1", KeyVersion: version, Thumbprint: "thumbprint"},
				}}},
				SignIn: approval.SignIn{Domain: row.domain},
			}
			m := newRequestMachine(cfg, nil, nil, nil, nil, nil, nil, &secrets.KMS{Signers: stub.Client()}, nil, nil)
			req := secrets.MintRequest{
				Name: name, Source: name, Type: policy.TypeGoogleSession, Value: policytest.TypeValue(policy.TypeGoogleSession),
				Session: "Enrolled-42", Runtime: "dev-box-acme-dev", Service: "fleet", GrantEnd: time.Now().Add(time.Minute),
			}
			req.Person = row.mints
			minted, err := m.Minters[policy.TypeGoogleSession].Mint(t.Context(), req)
			if err != nil || minted.Value == "" {
				t.Fatalf("%s, a person of the configured sign-in domain, returned token %t and error %v", row.mints, minted.Value != "", err)
			}
			signatures := len(stub.Asked())
			req.Person = row.refused
			refused, err := m.Minters[policy.TypeGoogleSession].Mint(t.Context(), req)
			if refused.Value != "" || secrets.MintErrorClass(err) != "refused" || len(stub.Asked()) != signatures {
				t.Fatalf("%s, a person of another domain, returned token %t, class %s (%v) and %d new signatures", row.refused, refused.Value != "", secrets.MintErrorClass(err), err, len(stub.Asked())-signatures)
			}
		})
	}
}
