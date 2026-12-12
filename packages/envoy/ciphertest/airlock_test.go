package ciphertest_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/testwait"
)

const rigProfiles = `{
  "kinds": [{"name":"github","hosts":["api.github.test"],"ways":["mint"],
    "allow":[{"method":"GET","pathPrefix":"/"},{"method":"HEAD","pathPrefix":"/"}]}],
  "profiles": [
    {"name":"RIG_READ","source":"RIG_APP","github":{"accounts":["acme"],
      "permissions":{"contents":"read","metadata":"read"},"value":"token"}},
    {"name":"RIG_DELIVERIES","source":"RIG_APP","github":{"accounts":["acme"],
      "permissions":{"metadata":"read"},"value":"app"}}
  ]
}`

func airlockRig(t *testing.T, opts ...ciphertest.Option) *ciphertest.Rig {
	t.Helper()
	opts = append([]ciphertest.Option{ciphertest.WithProfiles(rigProfiles), ciphertest.WithAirlockProxy("")}, opts...)
	rig := ciphertest.NewRig(t, opts...)
	rig.Secrets.Put(policytest.Proxied(policytest.TypeSecret("RIG_APP", rig.Operator, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)), "github"))
	if err := rig.Policy.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	return rig
}

type grantRelease struct {
	Values    map[string]string         `json:"values"`
	ExpiresAt *time.Time                `json:"expires_at"`
	Airlock   *oauthwire.AirlockRelease `json:"airlock"`
}

func grant(t *testing.T, rig *ciphertest.Rig, name string) (string, string, *ecdsa.PrivateKey, grantRelease) {
	t.Helper()
	enrollment, key := rig.NewSession(t, rig.Operator)
	signed, err := record.Sign(key, rig.URL, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}}}, "exercise the real rig proxy", "", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	status, body := sessionCall(t, rig, enrollment, key, http.MethodPost, "/v1/requests", map[string]any{"request": signed})
	var created struct {
		State   string `json:"state"`
		GrantID string `json:"grant_id"`
	}
	if err := json.Unmarshal(body, &created); err != nil || status != http.StatusOK || created.State != "granted" || created.GrantID == "" {
		t.Fatalf("create grant: status %d, body %s", status, body)
	}
	status, body = sessionCall(t, rig, enrollment, key, http.MethodPost, "/v1/grants/"+created.GrantID+"/values", nil)
	var released grantRelease
	if err := json.Unmarshal(body, &released); err != nil || status != http.StatusOK {
		t.Fatalf("release grant: status %d", status)
	}
	return created.GrantID, enrollment, key, released
}

func sessionCall(t *testing.T, rig *ciphertest.Rig, enrollment string, key *ecdsa.PrivateKey, method, path string, body any) (int, []byte) {
	t.Helper()
	signed, err := proof.Sign(key, enrollment, method, rig.URL+path, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return rig.Req(t, method, path, map[string]string{"Proof": signed}, body)
}

func proxyClient(t *testing.T, released *oauthwire.AirlockRelease) *http.Client {
	t.Helper()
	proxyURL, err := url.Parse(released.ProxyURL)
	if err != nil {
		t.Fatal(err)
	}
	proxyURL.User = url.UserPassword(cipheraddr.AirlockProxyUser, released.ProxyPassword)
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(released.CACertificate)) {
		t.Fatal("release holds no proxy CA")
	}
	transport := &http.Transport{Proxy: http.ProxyURL(proxyURL), TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport}
}

func githubCall(t *testing.T, client *http.Client, method, target, credential string) (int, http.Header) {
	t.Helper()
	req, err := http.NewRequestWithContext(testwait.Context(t), method, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+credential)
	answer, err := client.Do(req)
	if err != nil {
		t.Fatalf("GitHub call failed (method %s): %v", method, err)
	}
	defer answer.Body.Close()
	if _, err := io.Copy(io.Discard, answer.Body); err != nil {
		t.Fatal(err)
	}
	return answer.StatusCode, answer.Header
}

func TestTheRigsProxiedEntryReleasesNoValue(t *testing.T) {
	directory := t.TempDir()
	capture, err := filepath.Abs("../internal/intake/github/testdata/head-open-check-runs.txt")
	if err != nil {
		t.Fatal(err)
	}
	routes, err := json.Marshal([]map[string]string{{"method": "GET", "path": "/repos/acme/proofs/commits/head/check-runs", "file": capture}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "routes.json"), routes, 0o600); err != nil {
		t.Fatal(err)
	}
	rig := airlockRig(t, ciphertest.WithAirlockProxy(directory))
	_, _, _, released := grant(t, rig, "RIG_READ")
	if _, handed := released.Values["RIG_READ"]; handed {
		t.Fatal("the caller received the proxied value")
	}
	if released.Airlock == nil {
		t.Fatal("release holds no airlock")
	}
	entry := released.Airlock.Names["RIG_READ"]
	if !strings.HasPrefix(entry.Value, "agent-secrets-placeholder-") || len(entry.Slots) != 1 || entry.Slots["value"] != entry.Value {
		t.Fatal("release did not give one placeholder instead of the value")
	}
	if released.Airlock.ProxyURL != rig.ProxyURL() || released.Airlock.CACertificate != rig.ProxyCA() || rig.ProxyURL() == "" {
		t.Fatal("release does not name this rig's proxy and CA")
	}
	client := proxyClient(t, released.Airlock)
	if status, _ := githubCall(t, client, http.MethodGet, "https://api.github.test/repos/acme/proofs", entry.Value); status != http.StatusOK {
		t.Fatalf("proxied GitHub read = %d; want 200 from the stand recognizing its minted token", status)
	}
	calls := rig.GitHubCalls()
	last := calls[len(calls)-1]
	if last.Method != http.MethodGet || last.Path != "/repos/acme/proofs" || last.InstallationID != 1 || last.AppID != "123456" || last.Status != http.StatusOK {
		t.Fatalf("proxied call's credential identity = %+v", last)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(rig.GitHubCA())) {
		t.Fatal("no stand CA")
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	t.Cleanup(transport.CloseIdleConnections)
	if status, _ := githubCall(t, &http.Client{Transport: transport}, http.MethodGet, rig.GitHubURL()+"/repos/acme/proofs", entry.Value); status != http.StatusUnauthorized {
		t.Fatalf("call around proxy = %d; want 401", status)
	}
	calls = rig.GitHubCalls()
	last = calls[len(calls)-1]
	if last.Status != http.StatusUnauthorized || last.InstallationID != 0 || last.AppID != "" {
		t.Fatalf("bypass was authenticated: %+v", last)
	}
	encoded, err := json.Marshal(calls)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), entry.Value) || strings.Contains(string(encoded), "ghs_") || strings.Contains(string(encoded), "Authorization") {
		t.Fatal("recorded-call accessor disclosed a credential")
	}
	if status, _ := githubCall(t, client, http.MethodGet, "https://api.github.test/repos/acme/proofs/commits/head/check-runs", entry.Value); status != http.StatusOK {
		t.Fatalf("captured CI-head response through the rig = %d", status)
	}

	// The broker at this head only carries App JWTs on GET/HEAD under /app. An allow row
	// cannot widen that rule, so a redelivery POST must reach no upstream stand.
	_, _, _, app := grant(t, rig, "RIG_DELIVERIES")
	appClient := proxyClient(t, app.Airlock)
	before := len(rig.GitHubCalls())
	status, header := githubCall(t, appClient, http.MethodPost, "https://api.github.test/app/hook/deliveries/12345678/attempts", app.Airlock.Names["RIG_DELIVERIES"].Value)
	if status != http.StatusForbidden || header.Get("Cipher-Proxy-Code") != "APP_TOKEN_REFUSED" {
		t.Fatalf("App POST = %d, code %s", status, header.Get("Cipher-Proxy-Code"))
	}
	if len(rig.GitHubCalls()) != before {
		t.Fatal("refused App POST reached the stand")
	}
}

func TestTheRigsGrantEndsAtItsLifetime(t *testing.T) {
	// Not parallel: this row measures the grant's short lifetime on the database's wall clock.
	const lifetime = 3 * time.Second
	rig := airlockRig(t, ciphertest.WithGrantLifetime(lifetime))
	before := time.Now()
	id, enrollment, key, released := grant(t, rig, "RIG_READ")
	if released.ExpiresAt == nil || released.ExpiresAt.Before(before) || released.ExpiresAt.After(time.Now().Add(lifetime)) {
		t.Fatal("grant did not end at the rig's configured lifetime")
	}
	var seconds float64
	if err := rig.Store.Pool.QueryRow(t.Context(), "select extract(epoch from (expires_at-created_at))::float8 from grants where id=$1", id).Scan(&seconds); err != nil {
		t.Fatal(err)
	}
	if seconds != lifetime.Seconds() {
		t.Fatalf("grant lifetime = %gs; want %s", seconds, lifetime)
	}
	client := proxyClient(t, released.Airlock)
	if status, _ := githubCall(t, client, http.MethodGet, "https://api.github.test/repos/acme/proofs", released.Airlock.Names["RIG_READ"].Value); status != http.StatusOK {
		t.Fatalf("live grant call = %d", status)
	}
	testwait.Eventually(t, "the database clock passes this grant's expiry", func() bool {
		var expired bool
		if err := rig.Store.Pool.QueryRow(t.Context(), "select expires_at <= now() from grants where id=$1", id).Scan(&expired); err != nil {
			t.Fatal(err)
		}
		return expired
	})
	status, body := sessionCall(t, rig, enrollment, key, http.MethodPost, "/v1/grants/"+id+"/values", nil)
	if status != http.StatusForbidden || !strings.Contains(string(body), "GRANT_NOT_LIVE") {
		t.Fatalf("expired grant release = %d %s", status, body)
	}
	// A new CONNECT using the same placeholder must be refused before reaching GitHub.
	count := len(rig.GitHubCalls())
	expiredClient := proxyClient(t, released.Airlock)
	proxyStatus := 0
	expiredClient.Transport.(*http.Transport).OnProxyConnectResponse = func(_ context.Context, _ *url.URL, _ *http.Request, response *http.Response) error {
		proxyStatus = response.StatusCode
		return nil
	}
	req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, "https://api.github.test/repos/acme/proofs", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := expiredClient.Do(req)
	if response != nil {
		response.Body.Close()
	}
	if err == nil || proxyStatus != http.StatusProxyAuthRequired {
		t.Fatalf("expired proxy CONNECT = %d; want 407", proxyStatus)
	}
	if len(rig.GitHubCalls()) != count {
		t.Fatal("expired grant reached the stand")
	}

	plain := ciphertest.NewRig(t)
	_, _, _, defaults := grant(t, plain, "TEST_AUTO_SECRET")
	if defaults.Airlock != nil || defaults.Values["TEST_AUTO_SECRET"] != "test-auto-secret-v1" || defaults.ExpiresAt == nil || time.Until(*defaults.ExpiresAt) < 11*time.Hour {
		t.Fatal("no-option rig no longer releases its ordinary value with the default grant lifetime")
	}
}
