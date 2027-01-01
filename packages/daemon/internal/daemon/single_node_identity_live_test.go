//go:build e2e

package daemon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
)

const (
	singleNodeIssuerAudience    = "envoy-listener-e2e"
	singleNodeDispatchPrincipal = "system:serviceaccount:e2e:dispatch"
)

// Dispatch must prove its own principal for role steering. The development issuer binds loopback;
// this fixture serves discovery on the Docker bridge so a listener container can also verify it.
func (s *singleNodeServices) startIdentity(t *testing.T, host string) {
	t.Helper()
	listener, err := net.Listen("tcp4", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatalf("bind the single-node identity issuer: %v", err)
	}
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second}
	t.Cleanup(func() {
		_ = listener.Close()
		_ = server.Close()
	})
	s.issuerURL = "http://" + listener.Addr().String()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const keyID = "single-node-dispatch"
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: jose.JSONWebKey{Key: key, KeyID: keyID}}, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	serveJSON := func(path string, value any) {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(data)
		})
	}
	serveJSON("/.well-known/openid-configuration", map[string]any{
		"issuer": s.issuerURL, "jwks_uri": s.issuerURL + "/keys", "id_token_signing_alg_values_supported": []string{"ES256"},
	})
	serveJSON("/keys", jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: key.Public(), KeyID: keyID, Algorithm: "ES256", Use: "sig"}}})
	server.Handler = mux
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			t.Errorf("serve single-node identity discovery: %v", err)
		}
	}()

	dir := t.TempDir()
	s.accountFile = filepath.Join(dir, "dispatch-listener-token")
	podUID := deliverySecret(t)
	refresh := func() error {
		now := time.Now().UTC()
		claims, err := json.Marshal(map[string]any{
			"iss": s.issuerURL, "sub": singleNodeDispatchPrincipal, "aud": singleNodeIssuerAudience,
			"iat": now.Unix(), "nbf": now.Add(-time.Second).Unix(), "exp": now.Add(30 * time.Minute).Unix(),
			"kubernetes.io": map[string]any{"pod": map[string]string{"uid": podUID}},
		})
		if err != nil {
			return err
		}
		signed, err := signer.Sign(claims)
		if err != nil {
			return err
		}
		token, err := signed.CompactSerialize()
		if err != nil {
			return err
		}
		pending := filepath.Join(dir, "pending")
		if err := os.WriteFile(pending, []byte(token+"\n"), 0o600); err != nil {
			return err
		}
		return os.Rename(pending, s.accountFile)
	}
	if err := refresh(); err != nil {
		t.Fatalf("write private Dispatch identity token: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); <-done })
	go func() {
		defer close(done)
		ticker := time.NewTicker(15 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := refresh(); err != nil {
					t.Errorf("refresh private Dispatch identity token: %v", err)
					return
				}
			}
		}
	}()
}
