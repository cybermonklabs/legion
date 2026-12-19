package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cipherclient"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// heldBrokerToken is the stand-in broker's access token, a fixture with no meaning outside the test.
const heldBrokerToken = "the-bridge-access-token"

func heldClientEnv(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

// requireHeldProof checks a DPoP proof as Dispatch and the broker judge one: signed ES256 by key,
// which it embeds, for method and target, and bound to token where a token is presented.
func requireHeldProof(t *testing.T, compact string, key *ecdsa.PrivateKey, method, target, token string) {
	t.Helper()
	parts := strings.Split(compact, ".")
	if len(parts) != 3 {
		t.Errorf("the DPoP proof %q has %d parts, want 3", compact, len(parts))
		return
	}
	decode := func(part string, into any) {
		raw, err := base64.RawURLEncoding.DecodeString(part)
		if err == nil {
			err = json.Unmarshal(raw, into)
		}
		if err != nil {
			t.Errorf("the DPoP proof's part %q: %v", part, err)
		}
	}
	var header struct {
		Alg, Typ string
		JWK      struct{ Kty, Crv, X, Y string }
	}
	decode(parts[0], &header)
	coordinate := func(n *big.Int) string { return base64.RawURLEncoding.EncodeToString(n.FillBytes(make([]byte, 32))) }
	if header.Alg != "ES256" || header.Typ != "dpop+jwt" || header.JWK.Kty != "EC" || header.JWK.Crv != "P-256" ||
		header.JWK.X != coordinate(key.X) || header.JWK.Y != coordinate(key.Y) {
		t.Errorf("the DPoP proof's header is %+v, want ES256 dpop+jwt embedding the role's key", header)
	}
	var claims struct{ Htm, Htu, Ath, Jti string }
	decode(parts[1], &claims)
	wantAth := ""
	if token != "" {
		sum := sha256.Sum256([]byte(token))
		wantAth = base64.RawURLEncoding.EncodeToString(sum[:])
	}
	if claims.Htm != method || claims.Htu != target || claims.Ath != wantAth || claims.Jti == "" {
		t.Errorf("the DPoP proof's claims are %+v, want htm %s, htu %s, ath %q and a jti", claims, method, target, wantAth)
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err != nil || len(signature) != 64 ||
		!ecdsa.Verify(&key.PublicKey, digest[:], new(big.Int).SetBytes(signature[:32]), new(big.Int).SetBytes(signature[32:])) {
		t.Errorf("the DPoP proof's signature does not verify under the role's key (%d bytes, %v)", len(signature), err)
	}
}

// In a pod under DISPATCH_TOKEN_BROKER=1 the client trades the pod's identity at the broker for
// a token naming the bridge's own Claude Code session — not AGENT_SECRETS_SESSION — proving the
// role's own key, and presents that token to Dispatch as DPoP with a proof of the same key. The
// pane's DISPATCH_TOKEN_FILE is not read on that route.
func TestHeldClientInAPodTradesForTheBridgeSessionWithTheRoleKey(t *testing.T) {
	t.Parallel()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, cipherclient.RoleKeyFile), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	subject := filepath.Join(dir, "pod-token")
	if err := os.WriteFile(subject, []byte("the-pod-identity-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	trades := make(chan string, 4)
	var broker *httptest.Server
	broker = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("the trade's form: %v", err)
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/oauth/token" {
			t.Errorf("the broker was sent %s %s", r.Method, r.URL.Path)
		}
		if got := r.PostForm.Get("subject_token"); got != "the-pod-identity-token" {
			t.Errorf("the trade's subject_token is %q, want the pod's identity token", got)
		}
		requireHeldProof(t, r.Header.Get("DPoP"), key, http.MethodPost, broker.URL+r.URL.Path, "")
		trades <- r.PostForm.Get("session")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": heldBrokerToken, "token_type": "DPoP", "expires_in": 900,
			"issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
		})
	}))
	t.Cleanup(broker.Close)
	presented := make(chan string, 4)
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requireHeldProof(t, r.Header.Get("DPoP"), key, http.MethodPost, "http://"+r.Host+r.URL.Path, heldBrokerToken)
		presented <- r.Header.Get("Authorization")
	}))
	t.Cleanup(dispatch.Close)
	var logged bytes.Buffer
	client := claudeBridgeHeldClient(heldClientEnv(map[string]string{
		"DISPATCH_URL":                   dispatch.URL,
		"DISPATCH_TOKEN_BROKER":          "1",
		"DISPATCH_TOKEN_FILE":            filepath.Join(dir, "no-such-bearer"),
		cipherclient.IdentityVar:         cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar: subject,
		cipherclient.KeyDirVar:           dir,
		cipherclient.BrokerURLVar:        broker.URL,
		cipherclient.SessionVar:          "the-deployment-s-session",
	}), "bridge-session", &logged)
	if client == nil {
		t.Fatalf("no client for a pod that trades; it logged %q", logged.String())
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, dispatch.URL+"/api/v2/agents/bridge-session/held-reports", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("the report through the pod's client: %v", err)
	}
	_ = response.Body.Close()
	if session := testwait.Receive(t, "the broker's trade", trades); session != "bridge-session" {
		t.Errorf("the trade named session %q, want the bridge's own Claude Code session", session)
	}
	if got := testwait.Receive(t, "Dispatch's request", presented); got != "DPoP "+heldBrokerToken {
		t.Errorf("Dispatch was presented %q, want the traded token as DPoP", got)
	}
	if logged.Len() != 0 {
		t.Errorf("a client that could be made logged %q", logged.String())
	}
}

// Under tmux the client presents the pane's DISPATCH_TOKEN_FILE as a bearer, read again for each
// request, so a rotated token is the one sent; a file it cannot read sends nothing.
func TestHeldClientUnderTmuxRereadsTheBearerFileForEachRequest(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "dispatch-token")
	presented := make(chan string, 4)
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if proof := r.Header.Get("DPoP"); proof != "" {
			t.Errorf("a bearer request carried a DPoP proof %q", proof)
		}
		presented <- r.Header.Get("Authorization")
	}))
	t.Cleanup(dispatch.Close)
	var logged bytes.Buffer
	client := claudeBridgeHeldClient(heldClientEnv(map[string]string{"DISPATCH_URL": dispatch.URL, "DISPATCH_TOKEN_FILE": file}), "bridge-session", &logged)
	if client == nil {
		t.Fatalf("no client for a pane with a bearer file; it logged %q", logged.String())
	}
	send := func() error {
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, dispatch.URL, strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err == nil {
			_ = response.Body.Close()
		}
		return err
	}
	for _, token := range []string{"the-first-token", "the-rotated-token"} {
		if err := os.WriteFile(file, []byte(token+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := send(); err != nil {
			t.Fatalf("a report under %s: %v", token, err)
		}
		if got := testwait.Receive(t, "Dispatch's request", presented); got != "Bearer "+token {
			t.Errorf("Dispatch was presented %q, want Bearer %s, the file's token now", got, token)
		}
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := send(); err == nil || !strings.Contains(err.Error(), "DISPATCH_TOKEN_FILE") {
		t.Errorf("a report with no bearer file answered %v, want an error naming DISPATCH_TOKEN_FILE", err)
	}
	if len(presented) != 0 {
		t.Errorf("a report with no bearer file reached Dispatch with %q", <-presented)
	}
	if logged.Len() != 0 {
		t.Errorf("a client that could be made logged %q", logged.String())
	}
}

// A pane that gives the bridge no Dispatch credential gets no client and one line naming what it
// lacks. A pod whose broker route cannot trade does not fall back to a bearer file.
func TestHeldClientWithoutACredentialIsNilAndSaysWhatIsMissing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		env     map[string]string
		session string
		says    []string
	}{
		{"neither the broker nor a bearer file", map[string]string{"DISPATCH_URL": "https://dispatch.example"}, "bridge-session", []string{"DISPATCH_TOKEN_BROKER", "DISPATCH_TOKEN_FILE"}},
		{"no Dispatch", map[string]string{"DISPATCH_TOKEN_FILE": "/run/dispatch-token"}, "bridge-session", []string{"DISPATCH_URL"}},
		{"no session to trade under", map[string]string{"DISPATCH_URL": "https://dispatch.example", "DISPATCH_TOKEN_BROKER": "1"}, "", []string{"session"}},
		{"the broker route with no identity", map[string]string{"DISPATCH_URL": "https://dispatch.example", "DISPATCH_TOKEN_BROKER": "1", "DISPATCH_TOKEN_FILE": "/run/dispatch-token"}, "bridge-session", []string{cipherclient.IdentityVar}},
		{"a broker setting other than 1", map[string]string{"DISPATCH_URL": "https://dispatch.example", "DISPATCH_TOKEN_BROKER": "true", "DISPATCH_TOKEN_FILE": "/run/dispatch-token"}, "bridge-session", []string{"DISPATCH_TOKEN_BROKER takes 1"}},
		{"the broker route with no broker", map[string]string{"DISPATCH_URL": "https://dispatch.example", "DISPATCH_TOKEN_BROKER": "1", cipherclient.IdentityVar: cipherclient.IdentityKubernetes, cipherclient.MachineTokenFileVar: "/run/pod-token"}, "bridge-session", []string{cipherclient.BrokerURLVar}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var logged bytes.Buffer
			if client := claudeBridgeHeldClient(heldClientEnv(row.env), row.session, &logged); client != nil {
				t.Errorf("a pane with %s got a client", row.name)
			}
			if lines := strings.Count(logged.String(), "\n"); lines != 1 {
				t.Errorf("logged %d lines, want one: %q", lines, logged.String())
			}
			for _, want := range row.says {
				if !strings.Contains(logged.String(), want) {
					t.Errorf("the line does not name %s: %q", want, logged.String())
				}
			}
		})
	}
}
