//go:build switchharness

package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/oidc"
)

func TestPrivacyReaderFixtureMinterSignsChosenClaims(t *testing.T) {
	t.Parallel()
	var issuer *switchHarnessIssuer
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { issuer.handler().ServeHTTP(w, r) }))
	t.Cleanup(peer.Close)
	issuer = newSwitchHarnessIssuer(t, t.TempDir(), peer.URL)
	verifier, err := oidc.New(t.Context(), peer.URL, serviceTokenAudience)
	if err != nil {
		t.Fatal(err)
	}
	rig := &switchHarnessRig{issuer: issuer}
	now := time.Now().UTC().Truncate(time.Second)
	for _, test := range []struct {
		name    string
		fields  map[string]any
		subject string
		valid   bool
	}{
		{"default", map[string]any{}, privacyReaderSubject, true},
		{"alternateSubject", map[string]any{"subject": "system:serviceaccount:legion-priv-sessions:other-watch"}, "system:serviceaccount:legion-priv-sessions:other-watch", true},
		{"issuer", map[string]any{"issuer": "https://other-issuer.example.invalid"}, "", false},
		{"audience", map[string]any{"audience": "not-dispatch"}, "", false},
		{"expired", map[string]any{"iat": now.Add(-2 * time.Hour).Unix(), "exp": now.Add(-time.Hour).Unix()}, "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := map[string]any{"subject": privacyReaderSubject}
			for name, value := range test.fields {
				input[name] = value
			}
			raw, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodPost, "/v1/tokens", bytes.NewReader(raw))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			rig.mint(response, request)
			var answer struct {
				Token     string    `json:"token"`
				ExpiresAt time.Time `json:"expires_at"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != http.StatusOK || answer.Token == "" {
				t.Fatalf("minter = %d %s, %v", response.Code, response.Body.String(), err)
			}
			claims, err := verifier.Verify(t.Context(), answer.Token)
			if test.valid {
				if err != nil || claims.Subject != test.subject {
					t.Fatalf("fixture token verifies as %+v, %v, want subject %s", claims, err, test.subject)
				}
				if test.name == "default" && (answer.ExpiresAt.Before(now.Add(59*time.Minute)) || answer.ExpiresAt.After(time.Now().Add(time.Hour))) {
					t.Fatalf("the default minter changed its one-hour lifetime: %v", answer.ExpiresAt)
				}
			} else if err == nil {
				t.Fatalf("the production verifier accepted chosen invalid claims: %+v", claims)
			}
		})
	}
}
