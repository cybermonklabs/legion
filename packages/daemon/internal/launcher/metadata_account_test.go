package launcher

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/oauth2"
)

type metadataTestTransport func(*http.Request) (*http.Response, error)

func (f metadataTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestMetadataImpersonatesOnlyItsConfiguredAccount(t *testing.T) {
	t.Parallel()
	const account = "guest-worker@example-project.iam.gserviceaccount.com"
	const mintPath = "/v1/projects/-/serviceAccounts/" + account + ":generateAccessToken"
	const projected = "fixture-projected-not-a-real-token"
	const federated = "fixture-federated-not-a-real-token"
	const minted = "fixture-minted-not-a-real-token"
	for _, deny := range []bool{true, false} {
		t.Run(fmt.Sprintf("mint denied: %t", deny), func(t *testing.T) {
			t.Parallel()
			file := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(file, []byte(projected), 0600); err != nil {
				t.Fatal(err)
			}
			var lines []string
			s := newMetadataServer(t.Context(), MetadataConfig{WorkloadPool: testWorkloadPool,
				IdentityProvider: testIdentityProvider, ServiceAccount: account, tokenFile: file}, nil,
				func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) })
			var exchanges, mints int
			s.ctx = context.WithValue(t.Context(), oauth2.HTTPClient, &http.Client{Transport: metadataTestTransport(func(r *http.Request) (*http.Response, error) {
				w := httptest.NewRecorder()
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Host {
				case "sts.googleapis.com":
					exchanges++
					if err := r.ParseForm(); err != nil || r.Form.Get("subject_token") != projected {
						t.Error("the exchange did not carry the projected credential")
					}
					fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer","expires_in":3600}`, federated)
				case "iamcredentials.googleapis.com":
					mints++
					if r.URL.Path != mintPath || r.Header.Get("Authorization") != "Bearer "+federated {
						t.Error("mint did not target the configured account with the federated credential")
					}
					if deny {
						w.WriteHeader(http.StatusForbidden)
						fmt.Fprintf(w, `{"error":{"message":%q}}`, federated)
					} else {
						fmt.Fprintf(w, `{"accessToken":%q,"expireTime":"2999-01-01T00:00:00Z"}`, minted)
					}
				default:
					return nil, fmt.Errorf("unexpected token endpoint host %s", r.URL.Host)
				}
				return w.Result(), nil
			})})
			request := func(path string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(http.MethodGet, path, nil)
				r.Header.Set("Metadata-Flavor", "Google")
				w := httptest.NewRecorder()
				s.ServeHTTP(w, r)
				return w
			}
			base := metadataPrefix + "instance/service-accounts/"
			if w := request(base + "default/email"); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != account {
				t.Error("metadata did not report the configured Google account")
			}
			if w := request(base + testWorkloadPool + "/token"); w.Code != http.StatusNotFound || exchanges+mints != 0 {
				t.Error("the old pool alias could still issue a token")
			}
			w := request(tokenPath)
			if exchanges != 1 || mints != 1 {
				t.Fatalf("expected one STS exchange and one mint, got %d and %d", exchanges, mints)
			}
			if deny {
				if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String()+strings.Join(lines, "\n"), federated) {
					t.Error("the denied mint returned or logged the federated token")
				}
				return
			}
			var body struct {
				AccessToken string `json:"access_token"`
			}
			if w.Code != http.StatusOK || json.NewDecoder(w.Body).Decode(&body) != nil || body.AccessToken != minted {
				t.Error("metadata did not return the impersonated access token")
			}
			if w := request(base + account + "/token"); w.Code != http.StatusOK || mints != 1 {
				t.Error("the account alias did not reuse the same Google token")
			}
		})
	}
}
