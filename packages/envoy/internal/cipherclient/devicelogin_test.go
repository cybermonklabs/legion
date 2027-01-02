package cipherclient

import (
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/jws"
	"github.com/sjawhar/envoy/roundtrip"
)

func TestDeviceLoginFileEnvironment(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		named, home, path string
		refused           bool
	}{
		{named: "  relative/login.json  ", home: "/unused", path: "relative/login.json"},
		{home: "  /example/home  ", path: "/example/home/.config/legion/device-login.json"},
		{refused: true},
	} {
		path, err := DeviceLoginFile(func(name string) string {
			return map[string]string{"HOME": row.home, "AGENT_SECRETS_DEVICE_LOGIN_FILE": row.named}[name]
		})
		if row.refused {
			if err == nil || path != "" || !strings.Contains(err.Error(), DeviceLoginFileVar) || !strings.Contains(err.Error(), "HOME") || strings.ContainsAny(err.Error(), "\r\n") {
				t.Errorf("login file = %q (%v), want a one-line refusal naming %s and HOME", path, err, DeviceLoginFileVar)
			}
		} else if err != nil || path != row.path {
			t.Errorf("login file = %q (%v), want %q", path, err, row.path)
		}
	}
}

func TestDeviceLoginBrokerURLAndSessionName(t *testing.T) {
	t.Parallel()
	for _, address := range []string{"https://broker.example///", "http://127.1.2.3:4000", "http://[::1]:4000", "http://LOCALHOST:4000"} {
		if _, err := NewDeviceLoginIdentity(filepath.Join(t.TempDir(), "missing.json"), cipheraddr.New(address), nil); err != nil {
			t.Errorf("constructor for %s reads no file: %v", address, err)
		}
	}
	for address, offLoopback := range map[string]bool{"http://broker.example": true, "file:///dev/null": false} {
		_, err := NewDeviceLoginIdentity("", cipheraddr.New(address), nil)
		var refusal brokerAddressError
		if !errors.As(err, &refusal) || !strings.HasPrefix(err.Error(), BrokerURLVar+" ") {
			t.Errorf("broker setting refusal for %s = %v, want a refusal of %s", address, err, BrokerURLVar)
			continue
		}
		if names := strings.Contains(err.Error(), "127.0.0.1") && strings.Contains(err.Error(), "::1"); names != offLoopback {
			t.Errorf("broker setting refusal for %s = %q; naming the loopback hosts it takes http to = %t, want %t", address, err, names, offLoopback)
		}
	}
	if got := DeviceLoginSessionName("abcdefghijklmnopqrst"); got != "device-login-abcdefghijkl" {
		t.Errorf("session name = %q", got)
	}
}

// Not parallel: it times the trade against a 100 ms budget, which a parallel run's load can stretch.
func TestDeviceLoginTradeStopsWhileAnotherProcessHoldsTheLock(t *testing.T) {
	const budget = 100 * time.Millisecond

	broker := newStubBroker(t, func(int, url.Values) (int, map[string]any) {
		return http.StatusOK, map[string]any{"access_token": "fixture-exchanged", "token_type": "DPoP", "expires_in": 3600}
	})
	path := filepath.Join(t.TempDir(), "device-login.json")
	key := testKey(t)
	now := time.Now()
	writeDeviceLoginSpendFile(t, path, key, deviceLoginCorpusFields{
		CredentialID: "fixture-login", RefreshToken: "fixture-refresh", Broker: broker.URL(),
		ExpiresAt: now.Add(time.Hour), AccessToken: "fixture-device-access", AccessExpiresAt: now.Add(time.Hour),
	})
	lock := path + ".lock"
	if err := os.WriteFile(lock, []byte("1 01234567-89ab-4cde-8fab-0123456789ab\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fresh := now.Add(time.Minute)
	if err := os.Chtimes(lock, fresh, fresh); err != nil {
		t.Fatal(err)
	}
	login, err := deviceLoginSource(getenvOf(map[string]string{BrokerURLVar: broker.URL(), DeviceLoginFileVar: path, tradeAttemptVar: "100"}), ownHTTPClient(t))
	if err != nil {
		t.Fatal(err)
	}
	client, err := New(Config{BrokerURL: broker.Address(), Key: key, Subject: login, HTTP: ownHTTPClient(t)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	watchdog := time.AfterFunc(8*budget, cancel)
	defer watchdog.Stop()
	started := time.Now()
	token, err := client.Token(ctx)
	elapsed := time.Since(started)
	if token != nil || !errors.Is(err, context.DeadlineExceeded) || elapsed > 5*budget {
		t.Errorf("the client waited %s on the held lock with a %s budget, timed out: %t", elapsed, budget, errors.Is(err, context.DeadlineExceeded))
	}
	if got := len(broker.Requests()); got != 0 {
		t.Errorf("the broker received %d requests while the lock was held, want none", got)
	}
}

func TestDeviceLoginSpend(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		accessLife     time.Duration
		least          time.Duration
		refusals       int
		refusalCode    string
		refusalHint    string
		refreshEnded   bool
		wrongBroker    bool
		replacedKey    bool
		nonce          bool
		loseRequest    bool
		named          string
		approved       []string
		returnedScopes []string
		wantRefresh    int32
		wantTrade      int32
		wantRefusal    bool
		wantIs         error
		wantNames      []string
	}{
		{name: "live without refresh or session", accessLife: 15 * time.Minute, wantTrade: 1},
		{name: "missing with a session and a nonce challenge", named: "fixture-session", nonce: true, wantRefresh: 2, wantTrade: 1},
		{name: "near ending", accessLife: 30 * time.Second, wantRefresh: 1, wantTrade: 1},
		{name: "half of a short life still covers read", accessLife: 2 * time.Minute, least: 5*time.Minute + time.Second, wantTrade: 1},
		{name: "read asks for more access life", accessLife: 75 * time.Second, least: 5*time.Minute + time.Second, wantRefresh: 1, wantTrade: 1},
		{name: "subject expired", accessLife: 10 * time.Minute, refusals: 1, refusalCode: "invalid_request", refusalHint: "Token is not valid or has expired.", wantRefresh: 1, wantTrade: 2},
		{name: "second refusal returned", accessLife: 10 * time.Minute, refusals: 2, refusalCode: "invalid_grant", refusalHint: "The machine login the subject token belongs to has ended.", wantRefresh: 1, wantTrade: 2, wantRefusal: true},
		{name: "session required returned", accessLife: 10 * time.Minute, refusals: 1, refusalCode: "invalid_request", refusalHint: refusalBody, wantTrade: 1, wantRefusal: true},
		{name: "no second refresh", refusals: 1, refusalCode: "invalid_request", refusalHint: "Token is not valid or has expired.", wantRefresh: 1, wantTrade: 1, wantRefusal: true},
		{name: "refresh network failure resends", loseRequest: true, wantRefresh: 1, wantTrade: 1},
		{name: "wrong broker", accessLife: 10 * time.Minute, wrongBroker: true, wantNames: []string{DeviceLoginFileVar, BrokerURLVar, deviceLoginCommand}},
		{name: "login changed keys", accessLife: 10 * time.Minute, replacedKey: true, wantIs: ErrDeviceLoginReplaced, wantNames: []string{DeviceLoginFileVar}},
		{name: "refresh grant ended", refreshEnded: true, wantRefresh: 1, wantIs: ErrDeviceLoginEnded, wantNames: []string{DeviceLoginFileVar, deviceLoginCommand}},
		{name: "approved scopes retained", approved: []string{"p0", "person"}, returnedScopes: []string{"person", "p0"}, wantRefresh: 1, wantTrade: 1},
		{name: "empty approved scopes retained", approved: []string{}, returnedScopes: []string{}, wantRefresh: 1, wantTrade: 1},
		{name: "scope substitution refused", approved: []string{"p0", "person"}, returnedScopes: []string{"p0", "p0"}, wantRefresh: 1, wantNames: []string{"(p0, person)", deviceLoginCommandFor([]string{"p0", "person"})}},
		{name: "older file learns approved scopes", returnedScopes: []string{"person"}, wantRefresh: 1, wantTrade: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const oldRefresh = "fixture-previous-refresh"
			const oldAccess = "fixture-previous-access"
			const newRefresh = "fixture-rotated-refresh"
			const newAccess = "fixture-rotated-access"
			key := testKey(t)
			var refreshes, trades, missed atomic.Int32
			var server *httptest.Server
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method != "POST" || r.URL.Path != "/v1/oauth/token" || r.ParseForm() != nil {
					t.Error("wrong token request method, path or form")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if r.PostForm.Get("grant_type") == "refresh_token" {
					n := refreshes.Add(1)
					wantNonce := ""
					if row.nonce && n == 2 {
						wantNonce = "fixture-nonce"
					}
					checkDeviceLoginRefreshProof(t, r, key, server.URL+r.URL.Path, wantNonce)
					if len(r.PostForm) != 3 || r.PostForm.Get("client_id") != "agent-secrets-helper" || r.PostForm.Get("refresh_token") != oldRefresh {
						t.Error("refresh request sent the wrong grant fields")
					}
					if row.nonce && n == 1 {
						w.Header().Set("DPoP-Nonce", "fixture-nonce")
						w.WriteHeader(http.StatusBadRequest)
						_ = json.NewEncoder(w).Encode(map[string]string{"error": "use_dpop_nonce"})
						return
					}
					if row.refreshEnded {
						w.WriteHeader(http.StatusBadRequest)
						_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_description": oldRefresh + " " + oldAccess})
						return
					}
					answer := map[string]any{
						"token_type": "DPoP", "refresh_token": newRefresh, "access_token": newAccess,
						"credential_id": "fixture-rotated-login", "credential_expires_at": "2040-01-03T00:00:00Z",
						"expires_in": 600, "scope": "machine",
					}
					if row.returnedScopes != nil {
						answer["scope"], answer["dispatch_scopes"] = "dispatch", row.returnedScopes
					}
					_ = json.NewEncoder(w).Encode(answer)
					return
				}
				wantAccess := oldAccess
				if refreshes.Load() > 0 {
					wantAccess = newAccess
				}
				if r.PostForm.Get("grant_type") != "urn:ietf:params:oauth:grant-type:token-exchange" ||
					r.PostForm.Get("subject_token_type") != "urn:ietf:params:oauth:token-type:access_token" ||
					r.PostForm.Get("subject_token") != wantAccess || r.PostForm.Get("session") != row.named ||
					r.PostForm.Has("session") != (row.named != "") {
					t.Error("trade sent the wrong subject or session")
				}
				if trades.Add(1) <= int32(row.refusals) {
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]string{"error": row.refusalCode, "error_description": row.refusalHint})
				}
			}))
			t.Cleanup(server.Close)
			client := server.Client()
			if row.loseRequest {
				base := client.Transport
				client.Transport = roundtrip.Func(func(r *http.Request) (*http.Response, error) {
					if r.Header.Get("DPoP") != "" && missed.Add(1) == 1 {
						r.Body.Close()
						return nil, errors.New(oldRefresh)
					}
					return base.RoundTrip(r)
				})
			}

			path := filepath.Join(t.TempDir(), "device-login.json")
			broker := server.URL + "/"
			if row.wrongBroker {
				broker = "https://another.example"
			}
			fields := deviceLoginCorpusFields{CredentialID: "fixture-login", RefreshToken: oldRefresh, ExpiresAt: time.Now().Add(time.Hour), Broker: broker, DispatchScopes: row.approved}
			if row.accessLife != 0 {
				fields.AccessToken, fields.AccessExpiresAt, fields.AccessLifeSeconds = oldAccess, time.Now().Add(row.accessLife), 180
			}
			fields.Key = writeDeviceLoginSpendFile(t, path, key, fields)
			identity, err := NewDeviceLoginIdentity(path, cipheraddr.New(server.URL), client)
			if err != nil {
				t.Fatalf("prepare valid device login: %v", err)
			}
			if row.replacedKey {
				if _, err := identity.Thumbprint(); err != nil {
					t.Fatalf("load original key: %v", err)
				}
				writeDeviceLoginSpendFile(t, path, testKey(t), fields)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err = identity.Spend(ctx, row.least, func(token, tokenType string) error {
				return postDeviceLoginTestTrade(ctx, server.Client(), server.URL, token, tokenType, row.named)
			})
			if err != nil {
				for _, secret := range []string{fields.Key, oldRefresh, oldAccess, newRefresh, newAccess} {
					if strings.Contains(err.Error(), secret) {
						t.Fatal("the device login error disclosed a fixture credential")
					}
				}
			}
			if row.wantRefusal {
				var refused *RefusedError
				if !errors.As(err, &refused) || refused.Status != http.StatusBadRequest ||
					refused.Code != row.refusalCode || refused.Description != row.refusalHint {
					t.Error("spend did not return the broker's refusal")
				}
			} else if row.wantNames == nil {
				if err != nil {
					t.Errorf("spend valid login: %v", err)
				}
			} else {
				if err == nil || strings.ContainsAny(err.Error(), "\r\n") {
					t.Fatalf("spend = %v, want a one-line refusal", err)
				}
				for _, over := range []error{ErrDeviceLoginEnded, ErrDeviceLoginReplaced} {
					if errors.Is(err, over) != (over == row.wantIs) {
						t.Errorf("spend refusal %q: errors.Is %v = %t, want %t", err, over, errors.Is(err, over), over == row.wantIs)
					}
				}
				for _, name := range row.wantNames {
					if !strings.Contains(err.Error(), name) {
						t.Errorf("spend refusal = %q, which does not name %q", err, name)
					}
				}
			}
			if refreshes.Load() != row.wantRefresh || trades.Load() != row.wantTrade {
				t.Fatalf("sent %d refreshes and %d trades, want %d and %d", refreshes.Load(), trades.Load(), row.wantRefresh, row.wantTrade)
			}
			if row.loseRequest && missed.Load() != 2 {
				t.Errorf("network failure took %d attempts, want 2", missed.Load())
			}
			if row.wantRefresh == 0 || row.wantNames != nil {
				return
			}
			kept, err := readDeviceLogin(path)
			if err != nil || kept.accessToken != newAccess || kept.refreshToken != newRefresh || kept.credentialID != "fixture-rotated-login" ||
				kept.accessLifeSeconds != 600 || !slices.Equal(kept.dispatchScopes, row.returnedScopes) ||
				(kept.dispatchScopes == nil) != (row.returnedScopes == nil) ||
				time.Until(kept.accessExpiresAt) < 9*time.Minute {
				t.Fatalf("the file does not hold the refreshed login: %v", err)
			}
		})
	}
}

func writeDeviceLoginSpendFile(t *testing.T, path string, key *ecdsa.PrivateKey, fields deviceLoginCorpusFields) string {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal("could not marshal the fixture key")
	}
	fields.Key = base64.StdEncoding.EncodeToString(der)
	text, err := json.Marshal(fields)
	if err != nil {
		t.Fatal("could not marshal the fixture login")
	}
	if fields.DispatchScopes == nil {
		var object map[string]json.RawMessage
		if err := json.Unmarshal(text, &object); err != nil {
			t.Fatal("could not read the fixture fields")
		}
		delete(object, "dispatch_scopes")
		text, err = json.Marshal(object)
		if err != nil {
			t.Fatal("could not omit the fixture scopes")
		}
	}
	writeDeviceLoginTestFile(t, path, string(text))
	return fields.Key
}

func checkDeviceLoginRefreshProof(t *testing.T, r *http.Request, key *ecdsa.PrivateKey, endpoint, wantNonce string) {
	t.Helper()
	var claims struct {
		Method string `json:"htm"`
		URI    string `json:"htu"`
		Nonce  string `json:"nonce"`
		Hash   string `json:"ath"`
		ID     string `json:"jti"`
	}
	jwk, err := jws.Verify(r.Header.Get("DPoP"), "dpop+jwt", &claims, &claims.ID)
	if err != nil {
		t.Error("refresh did not send a valid DPoP proof")
		return
	}
	if !key.PublicKey.Equal(jwk.Key) || claims.Method != "POST" || claims.URI != endpoint || claims.Nonce != wantNonce || claims.Hash != "" || claims.ID == "" {
		t.Error("refresh proof did not bind the login key, token endpoint and nonce")
	}
}

func postDeviceLoginTestTrade(ctx context.Context, client *http.Client, broker, token, tokenType, name string) error {
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:token-exchange"}, "subject_token": {token}, "subject_token_type": {tokenType}}
	if name != "" {
		form.Set("session", name)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", broker+"/v1/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusOK {
		return nil
	}
	var refused struct {
		Code        string `json:"error"`
		Description string `json:"error_description"`
	}
	if err := json.NewDecoder(res.Body).Decode(&refused); err != nil {
		return err
	}
	return newRefusedError("the test trade", res.StatusCode, refused.Code, refused.Description)
}
