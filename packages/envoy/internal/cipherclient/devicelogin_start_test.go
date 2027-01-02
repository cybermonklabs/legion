package cipherclient

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

func TestBrokerDeviceLoginKeepsOnlyApprovedScopes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, scope, responseScope string
		requested, approved        []string
		wantError                  string
	}{
		{name: "subset", scope: "dispatch", requested: []string{"issue-create", "p0", "person"}, approved: []string{"person"}, responseScope: "dispatch"},
		{name: "no scopes", scope: "dispatch", requested: []string{}, approved: []string{}, responseScope: "dispatch"},
		{name: "machine", scope: "machine", responseScope: "machine"},
		{name: "extra scope", scope: "dispatch", requested: []string{"person"}, approved: []string{"settings"}, responseScope: "dispatch", wantError: "scopes"},
		{name: "wrong scope kind", scope: "dispatch", requested: []string{"person"}, responseScope: "machine", wantError: "scopes"},
		{name: "denied", scope: "dispatch", requested: []string{"person"}, wantError: "denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clk := &brokerDeviceTestClock{now: time.Now()}
			var starts, polls atomic.Int32
			broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method != http.MethodPost || r.ParseForm() != nil || r.Form.Get("client_id") != "agent-secrets-helper" {
					t.Error("wanted a form POST with the device client ID")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				switch r.URL.Path {
				case "/v1/oauth/device_authorization":
					starts.Add(1)
					origin := "http://" + r.Host
					claims, err := record.VerifyRequestObject(r.Form.Get("request"), origin, time.Minute, time.Now())
					if err != nil || len(claims.Details) != 1 {
						t.Errorf("invalid signed device authorization request: %v", err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if claims.LoginHint != "ada@example.test" || claims.Details[0].Identifier != "fixture-host" || !slices.Equal(claims.Details[0].Actions, tc.requested) ||
						r.Form.Get("dpop_jkt") != claims.Thumbprint || r.Form.Get("scope") != tc.scope {
						t.Error("device authorization did not carry the requested sign-in identity and scopes")
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"device_code": "fixture-private-code", "user_code": "A1B2", "verification_uri": origin + "/device", "expires_in": 90, "interval": 2})
				case "/v1/oauth/token":
					poll := polls.Add(1)
					if r.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:device_code" || r.Form.Get("device_code") != "fixture-private-code" || r.Header.Get("DPoP") == "" {
						t.Error("the poll omitted the device grant, device code or proof")
					}
					if tc.name == "denied" {
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"error":"access_denied","error_description":"fixture-private-code"}`))
						return
					}
					if poll == 1 {
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"error":"slow_down"}`))
						return
					}
					answer := map[string]any{
						"credential_id": "login-fixture", "credential_expires_at": time.Now().Add(time.Hour).Format(time.RFC3339Nano),
						"refresh_token": "fixture-private-refresh", "access_token": "fixture-private-access", "expires_in": 120,
						"token_type": "DPoP", "scope": tc.responseScope,
					}
					if tc.approved != nil {
						answer["dispatch_scopes"] = tc.approved
					}
					_ = json.NewEncoder(w).Encode(answer)
				default:
					t.Errorf("unexpected request to %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(broker.Close)
			origin := broker.URL
			path := filepath.Join(t.TempDir(), "device-login.json")
			started, err := StartBrokerDeviceLogin(t.Context(), BrokerDeviceLoginOptions{
				Broker: cipheraddr.New(origin), Path: path, Person: "ada@example.test", Host: "fixture-host", Scopes: tc.requested,
				HTTP: broker.Client(), Clock: clk,
			})
			if err != nil {
				t.Fatal(err)
			}
			if started.UserCode != "A1B2" || started.VerificationURI != origin+"/device" || starts.Load() != 1 || polls.Load() != 0 {
				t.Fatalf("wrong public authorization or request counts: %d start, %d poll", starts.Load(), polls.Load())
			}
			result, err := started.Finish(t.Context())
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || strings.Contains(err.Error(), "fixture-private-code") {
					t.Fatal("wrong or unsafe device grant refusal")
				}
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("a failed grant created the login file: stat error %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if result.CredentialID != "login-fixture" || !slices.Equal(result.Scopes, tc.approved) || (result.Scopes == nil) != (tc.approved == nil) || !slices.Equal(clk.delays, []time.Duration{2 * time.Second, 7 * time.Second}) {
				t.Errorf("approved grant = %+v, poll waits = %v", result, clk.delays)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Errorf("login file mode = %04o, want 0600", info.Mode().Perm())
			}
			kept, err := readDeviceLogin(path)
			if err != nil {
				t.Fatal(err)
			}
			if kept.credentialID != "login-fixture" || kept.broker != origin || kept.refreshToken != "fixture-private-refresh" || !slices.Equal(kept.dispatchScopes, tc.approved) {
				t.Error("the shared device-login reader did not find the approved login")
			}
		})
	}
}

type brokerDeviceTestClock struct {
	now    time.Time
	delays []time.Duration
}

func (c *brokerDeviceTestClock) Now() time.Time { return c.now }

func (c *brokerDeviceTestClock) After(d time.Duration) <-chan time.Time {
	c.delays = append(c.delays, d)
	c.now = c.now.Add(d)
	ready := make(chan time.Time, 1)
	ready <- c.now
	return ready
}
