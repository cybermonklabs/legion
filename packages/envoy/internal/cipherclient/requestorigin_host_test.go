package cipherclient

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/roundtrip"
)

func TestCredentialTransportRequestHost(t *testing.T) {
	t.Parallel()
	const token = "fixture-origin-token"
	for _, transport := range []struct {
		name, origin, defaultHost string
		newTransport              func(*testing.T, string, http.RoundTripper) http.RoundTripper
	}{
		{"session", "https://example.test", "example.test:443", func(t *testing.T, origin string, base http.RoundTripper) http.RoundTripper {
			t.Helper()
			env := tokenFileEnv(t)
			replaceTokenFile(t, env[TokenFileVar], token, env[SessionVar], time.Now().Add(time.Hour))
			credential, err := NewSessionCredential(SessionCredentialConfig{Origin: origin, Getenv: getenvOf(env)})
			if err != nil {
				t.Fatal("construct session credential")
			}
			return credential.Transport(base)
		}},
		{"dispatch files", "http://example.test", "example.test:80", func(t *testing.T, origin string, base http.RoundTripper) http.RoundTripper {
			t.Helper()
			dir := t.TempDir()
			files := TokenFiles{TokenFile: filepath.Join(dir, "token"), KeyFile: filepath.Join(dir, "key.pem"), URL: origin}
			credentialFileWrite(t, files.TokenFile, []byte(token))
			credentialFileWrite(t, files.KeyFile, credentialPEM(t, testKey(t)))
			rt, err := NewTokenFilesTransport(files, base)
			if err != nil {
				t.Fatal("the transport refused valid settings")
			}
			return rt
		}},
	} {
		t.Run(transport.name, func(t *testing.T) {
			for _, request := range []struct {
				name, host string
				wantCalls  int
			}{
				{"other host", "other.example", 0},
				{"explicit default port", transport.defaultHost, 1},
			} {
				t.Run(request.name, func(t *testing.T) {
					calls := 0
					base := roundtrip.Func(func(r *http.Request) (*http.Response, error) {
						calls++
						if r.Host != request.host || r.Header.Get("Authorization") != "DPoP "+token || r.Header.Get("DPoP") == "" {
							t.Error("base transport did not receive the expected Host and signed credential")
						}
						return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
					})
					rt := transport.newTransport(t, transport.origin, base)
					r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, transport.origin+"/service", nil)
					if err != nil {
						t.Fatal("construct the request fixture")
					}
					r.Host = request.host
					resp, err := rt.RoundTrip(r)
					status := 0
					if resp != nil {
						status = resp.StatusCode
						_ = resp.Body.Close()
					}
					if request.wantCalls == 0 && (err == nil || resp != nil) {
						t.Errorf("request with another Host returned status %d with error %t, want a refusal", status, err != nil)
					}
					if request.wantCalls == 1 && (err != nil || status != http.StatusOK) {
						t.Errorf("request with an explicit default port returned status %d with error %t, want 200", status, err != nil)
					}
					if calls != request.wantCalls {
						t.Errorf("base transport received %d requests, want %d", calls, request.wantCalls)
					}
				})
			}
		})
	}
}
