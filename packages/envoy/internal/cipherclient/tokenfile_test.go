package cipherclient

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func tokenFileEnv(t *testing.T) map[string]string {
	t.Helper()
	dir := t.TempDir()
	key, err := x509.MarshalPKCS8PrivateKey(testKey(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, RoleKeyFile), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0600); err != nil {
		t.Fatal(err)
	}
	return map[string]string{IdentityVar: "token-file", "CIPHER_TOKEN_FILE": filepath.Join(dir, "token"), KeyDirVar: dir, SessionVar: "session-one"}
}

func replaceTokenFile(t *testing.T, path, token, session string, expiry time.Time) {
	t.Helper()
	body, err := json.Marshal(map[string]string{"access_token": token, "token_type": "DPoP", "session": session, "expires_at": expiry.Format(time.RFC3339Nano)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".next", body, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".next", path); err != nil {
		t.Fatal(err)
	}
}

func tokenFileClient(t *testing.T, env map[string]string, read bool, cut string) *Client {
	t.Helper()
	client, err := NewTokenFileClient(func(name string) string { return env[name] }, read, cut)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestTokenFileSignsADPoPProofWithTheKeyInKeyDir(t *testing.T) {
	t.Parallel()
	env := tokenFileEnv(t)
	replaceTokenFile(t, env["CIPHER_TOKEN_FILE"], "fixture-token", env[SessionVar], time.Now().Add(time.Hour))
	presented := make(chan http.Header, 1)
	server := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		presented <- r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	})
	client := tokenFileClient(t, env, false, "")
	caller := &http.Client{Transport: NewTokenTransport(client, ownTransport(t))}
	if status, _ := presentTo(t, caller, server+"/resource"); status != http.StatusOK {
		t.Fatalf("request status = %d", status)
	}
	headers := <-presented
	if headers.Get("Authorization") != "DPoP fixture-token" {
		t.Fatal("request did not present the file's token")
	}
	parts := strings.Split(headers.Get("DPoP"), ".")
	if len(parts) != 3 {
		t.Fatal("request did not present a signed proof")
	}
	key, err := os.ReadFile(filepath.Join(env[KeyDirVar], RoleKeyFile))
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(key)
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	assertTokenFileProof(t, parsed, parts)
}

func TestTokenFileRereadsOnEveryUse(t *testing.T) {
	t.Parallel()
	env := tokenFileEnv(t)
	client := tokenFileClient(t, env, false, "")
	for _, want := range []string{"first-token", "replacement-token"} {
		replaceTokenFile(t, env["CIPHER_TOKEN_FILE"], want, env[SessionVar], time.Now().Add(time.Hour))
		got, err := client.Token(t.Context())
		if err != nil || got.AccessToken != want {
			t.Fatalf("token did not follow rename to %s: %v", want, err)
		}
	}
}

func TestTokenFileRefusesAnExpiredToken(t *testing.T) {
	t.Parallel()
	env := tokenFileEnv(t)
	client := tokenFileClient(t, env, false, "")
	refusal := func(session string, expiry time.Time) string {
		t.Helper()
		replaceTokenFile(t, env["CIPHER_TOKEN_FILE"], "expired-token", session, expiry)
		_, err := client.Token(t.Context())
		if err == nil || !strings.Contains(err.Error(), TokenFileVar) || strings.Contains(err.Error(), "expired-token") || strings.ContainsAny(err.Error(), "\r\n") {
			t.Fatalf("Token: %v; want a one-line refusal naming %s and not the token", err, TokenFileVar)
		}
		return err.Error()
	}
	expired := refusal(env[SessionVar], time.Now().Add(-time.Minute))
	if other := refusal("session-two", time.Now().Add(time.Hour)); expired == other {
		t.Fatalf("Token: %q, for an expired token and for another session's alike", expired)
	}
	replaceTokenFile(t, env["CIPHER_TOKEN_FILE"], "expired-token", env[SessionVar], time.Now().Add(time.Hour))
	if tok, err := client.Token(t.Context()); err != nil || tok.AccessToken != "expired-token" {
		t.Fatalf("control: the same token before its expiry: %v", err)
	}
}

func TestTokenFileRefusesAnotherSession(t *testing.T) {
	t.Parallel()
	env := tokenFileEnv(t)
	client := tokenFileClient(t, env, false, "")
	path, expiry := env["CIPHER_TOKEN_FILE"], time.Now().Add(time.Hour)
	replaceTokenFile(t, path, "other-token", "session-two", expiry)
	_, err := client.Token(t.Context())
	if err == nil || !strings.Contains(err.Error(), TokenFileVar) || strings.Contains(err.Error(), "session-two") || strings.Contains(err.Error(), env[SessionVar]) || strings.Contains(err.Error(), "other-token") {
		t.Fatalf("want a refusal naming %s and neither session; got %v", TokenFileVar, err)
	}
	replaceTokenFile(t, path, "other-token", env[SessionVar], time.Now().Add(-time.Minute))
	if _, expired := client.Token(t.Context()); expired == nil || expired.Error() == err.Error() {
		t.Fatalf("control: an expired token of this session gave %v; want a refusal other than %q", expired, err)
	}
	replaceTokenFile(t, path, "own-token", env[SessionVar], expiry)
	if tok, err := client.Token(t.Context()); err != nil || tok.AccessToken != "own-token" {
		t.Fatalf("own session refused: %v", err)
	}
}

func TestTokenFileNeverTrades(t *testing.T) {
	t.Parallel()
	var requests atomic.Int64
	broker := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/oauth/token" {
			requests.Add(1)
		}
		w.WriteHeader(http.StatusUnauthorized)
	})
	env := tokenFileEnv(t)
	env[BrokerURLVar] = broker
	replaceTokenFile(t, env["CIPHER_TOKEN_FILE"], "file-token", env[SessionVar], time.Now().Add(time.Hour))
	client := tokenFileClient(t, env, false, "")
	if _, err := client.Token(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := client.Run(t.Context(), func(_ context.Context, _ *Token) error {
		t.Fatal("file client must not start a renewal loop")
		return nil
	}); err == nil {
		t.Fatal("file client accepted a renewal loop")
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("token-file client made %d exchanges", got)
	}
}

func TestAKindWithNoFileFailsClosed(t *testing.T) {
	t.Parallel()
	env := tokenFileEnv(t)
	defaultPath := env["CIPHER_TOKEN_FILE"]
	replaceTokenFile(t, defaultPath, "write-token", env[SessionVar], time.Now().Add(time.Hour))
	for _, test := range []struct{ cut, name string }{{"", "read.json"}, {"2025-01-01T00:00:00Z", "read-as-of-2025-01-01T00:00:00Z.json"}} {
		client := tokenFileClient(t, env, true, test.cut)
		if _, err := client.Token(t.Context()); err == nil || !strings.Contains(err.Error(), test.name) {
			t.Fatalf("want missing %s refusal; got %v", test.name, err)
		}
		replaceTokenFile(t, filepath.Join(filepath.Dir(defaultPath), test.name), "restricted-token", env[SessionVar], time.Now().Add(time.Hour))
		if tok, err := client.Token(t.Context()); err != nil || tok.AccessToken != "restricted-token" {
			t.Fatalf("read-kind token refused: %v", err)
		}
	}
}

func TestTokenFileDefaultCannotStandInForRestrictedKind(t *testing.T) {
	t.Parallel()
	env := tokenFileEnv(t)
	dir := filepath.Dir(env["CIPHER_TOKEN_FILE"])
	for _, test := range []struct{ cut, name string }{{"", "read.json"}, {"2025-01-01T00:00:00Z", "read-as-of-2025-01-01T00:00:00Z.json"}} {
		path := filepath.Join(dir, test.name)
		replaceTokenFile(t, path, "write-token", env[SessionVar], time.Now().Add(time.Hour))
		env["CIPHER_TOKEN_FILE"] = path
		_, err := NewTokenFileClient(func(name string) string { return env[name] }, true, test.cut)
		if err == nil || !strings.HasPrefix(err.Error(), TokenFileVar+" ") || strings.Contains(err.Error(), dir) || strings.ContainsAny(err.Error(), "\r\n") {
			t.Fatalf("want a one-line refusal of reserved default basename %s, naming %s and not its directory; got %v", test.name, TokenFileVar, err)
		}
		env["CIPHER_TOKEN_FILE"] = filepath.Join(dir, "token.json")
		if _, err := NewTokenFileClient(func(name string) string { return env[name] }, true, test.cut); err != nil {
			t.Fatalf("control: the default basename token.json for the restricted kind %s: %v", test.name, err)
		}
	}
}

func assertTokenFileProof(t *testing.T, parsed any, parts []string) {
	t.Helper()
	key := parsed.(*ecdsa.PrivateKey)
	encoded, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(encoded) != 64 {
		t.Fatal("malformed proof signature")
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(&key.PublicKey, digest[:], new(big.Int).SetBytes(encoded[:32]), new(big.Int).SetBytes(encoded[32:])) {
		t.Fatal("proof was not signed by the configured key")
	}
}
