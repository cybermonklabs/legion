//go:build e2e

package daemon

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testnats"
)

const firstMessageDispatchPrincipal = "system:serviceaccount:dispatch:first-message"
const firstMessageAudience = "first-message-listener"

// firstMessageIdentity gives the real Dispatch and listener a test-owned OIDC identity.
func firstMessageIdentity(t *testing.T) (string, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("create the proof's signing key: %v", err)
	}
	mux := http.NewServeMux()
	server := httptest.NewUnstartedServer(mux)
	_ = server.Listener.Close()
	listener, err := testnats.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the proof's issuer: %v", err)
	}
	server.Listener = listener
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": server.URL, "jwks_uri": server.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{"kty": "RSA", "use": "sig", "kid": "first-message", "alg": "RS256", "n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()), "e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes())}}})
	})
	server.Start()
	t.Cleanup(server.Close)
	encode := func(value any) string {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encode the proof's identity: %v", err)
		}
		return base64.RawURLEncoding.EncodeToString(data)
	}
	now := time.Now()
	unsigned := encode(map[string]string{"alg": "RS256", "kid": "first-message", "typ": "JWT"}) + "." +
		encode(map[string]any{"iss": server.URL, "sub": firstMessageDispatchPrincipal, "aud": firstMessageAudience, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()})
	digest := sha256.Sum256([]byte(unsigned))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatalf("sign the proof's identity: %v", err)
	}
	path := filepath.Join(t.TempDir(), "dispatch-identity")
	writeProofFile(t, path, unsigned+"."+base64.RawURLEncoding.EncodeToString(signature))
	return server.URL, path
}
