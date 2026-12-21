// Package testsessionproxy serves local credential, certificate and PostgreSQL peers for connector tests.
package testsessionproxy

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	PodToken               = "pod-token"
	ImpersonatedAPIToken   = "impersonated-api-token"
	ImpersonatedLoginToken = "impersonated-login-token"
)

func UsePodCredentials(t testing.TB) {
	t.Helper()
	PodCredentialsServedBy(t, func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(t, w, map[string]any{"access_token": PodToken, "token_type": "Bearer", "expires_in": 3600})
	})
}

func PodCredentialsServedBy(t testing.TB, tokens http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(tokens)
	t.Cleanup(server.Close)

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate the pod's key: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("encode the pod's key: %v", err)
	}
	credentials, err := json.Marshal(map[string]string{
		"type":           "service_account",
		"project_id":     "example-project",
		"private_key_id": "pod-key",
		"private_key":    string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email":   "legion-pod@example-project.iam.gserviceaccount.com",
		"token_uri":      server.URL + "/token",
	})
	if err != nil {
		t.Fatalf("encode the pod's credentials: %v", err)
	}
	file := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(file, credentials, 0o600); err != nil {
		t.Fatalf("write the pod's credentials: %v", err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", file)
	return server
}

type TokenRequest struct {
	Account       string
	Scopes        []string
	Authorization string
}

type IAMCredentials struct {
	T          testing.TB
	Lifetime   time.Duration
	LoginToken func() string

	mu    sync.Mutex
	asked []TokenRequest
}

func (f *IAMCredentials) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	account, ok := strings.CutPrefix(r.URL.Path, "/v1/projects/-/serviceAccounts/")
	if ok {
		account, ok = strings.CutSuffix(account, ":generateAccessToken")
	}
	if !ok || r.Method != http.MethodPost {
		f.T.Errorf("the IAM Credentials fake was asked %s %s, which is no generateAccessToken request", r.Method, r.URL)
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	var body struct {
		Scope []string `json:"scope"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		f.T.Errorf("read the body of generateAccessToken: %v", err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.asked = append(f.asked, TokenRequest{Account: account, Scopes: body.Scope, Authorization: r.Header.Get("Authorization")})
	f.mu.Unlock()

	var token string
	switch {
	case slices.Equal(body.Scope, []string{"https://www.googleapis.com/auth/sqlservice.admin", "https://www.googleapis.com/auth/cloud-platform"}):
		token = ImpersonatedAPIToken
	case slices.Equal(body.Scope, []string{"https://www.googleapis.com/auth/sqlservice.login"}):
		token = ImpersonatedLoginToken
		if f.LoginToken != nil {
			token = f.LoginToken()
		}
	default:
		f.T.Errorf("the IAM Credentials fake was asked for a token as %s with the scopes %v, which no source has", account, body.Scope)
		http.Error(w, "unknown scopes", http.StatusBadRequest)
		return
	}
	lifetime := f.Lifetime
	if lifetime == 0 {
		lifetime = time.Hour
	}
	WriteJSON(f.T, w, map[string]string{"accessToken": token, "expireTime": time.Now().Add(lifetime).UTC().Format(time.RFC3339)})
}

func (f *IAMCredentials) Requests() []TokenRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked)
}

// Shutdown marks the server before Close can release a connection whose headers
// have arrived but whose handler has not started. Otherwise that handler can run
// on the closed connection and report a spurious request-body read failure.
func StopServing(server *httptest.Server) {
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	_ = server.Config.Shutdown(ended)
	server.Close()
}

func WriteJSON(t testing.TB, w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Errorf("write the answer: %v", err)
	}
}
