package cipherclient

import (
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // SetTransport changes the process-wide HTTP transport.
func TestSessionCredentialRenewsWithRotatedSignInClientSecret(t *testing.T) {
	requireSessionCacheOS(t)
	base := ownTransport(t)
	previous := clientTransport.Load()
	SetTransport(base)
	t.Cleanup(func() { clientTransport.Store(previous) })

	const (
		firstSecret = "fixture-first-secret"
		newSecret   = "fixture-new-secret"
		idToken     = "fixture-person-identity"
	)
	record := signedIn(t, "ada@example.com")
	var rotated atomic.Bool
	var refreshes, accepted atomic.Int32
	issuer := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			origin := "http://" + r.Host
			_ = json.NewEncoder(w).Encode(map[string]string{"issuer": origin, "token_endpoint": origin + "/token", "jwks_uri": origin + "/keys"})
		case "/token":
			refreshes.Add(1)
			secret := firstSecret
			if rotated.Load() {
				secret = newSecret
			}
			if r.Method != http.MethodPost || r.ParseForm() != nil || r.PostForm.Get("grant_type") != "refresh_token" ||
				r.PostForm.Get("client_id") != record.ClientID || r.PostForm.Get("refresh_token") != record.RefreshToken ||
				r.PostForm.Get("client_secret") != secret {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"invalid_client"}`))
				return
			}
			accepted.Add(1)
			_, _ = w.Write([]byte(`{"access_token":"issuer-access","token_type":"Bearer","id_token":"` + idToken + `"}`))
		default:
			http.NotFound(w, r)
		}
	})
	broker := newStubBroker(t, func(n int, form url.Values) (int, map[string]any) {
		if form.Get("subject_token") != idToken || form.Get("subject_token_type") != oauthwire.SubjectTokenTypePerson {
			return http.StatusBadRequest, map[string]any{"error": "invalid_grant"}
		}
		return credentialAnswer(n, form)
	})
	env := sessionPodEnv(t, broker.URL())
	env["XDG_RUNTIME_DIR"] = privateRuntimeFixture(t)
	secretFile := filepath.Join(t.TempDir(), "client-secret")
	writeTradeFixture(t, secretFile, []byte(firstSecret+"\n"))
	env[SignInIssuerVar], env[SignInClientIDVar], env[SignInClientSecretFileVar] = issuer, record.ClientID, secretFile
	stored := record
	stored.Issuer = issuer
	if err := SignIns(getenvOf(env)).Write(stored); err != nil {
		t.Fatal(err)
	}

	var inactive atomic.Bool
	var oldRequests, newRequests atomic.Int32
	origin := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "DPoP fixture-0":
			oldRequests.Add(1)
			if inactive.Load() {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"code":"BROKER_TOKEN_NOT_ACTIVE"}`))
				return
			}
		case "DPoP fixture-1":
			newRequests.Add(1)
		default:
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	cfg := SessionCredentialConfig{Origin: origin, Getenv: getenvOf(env)}
	makeTransport := func() http.RoundTripper {
		credential, err := NewSessionCredential(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return credential.Transport(base)
	}
	ctx := testwait.Context(t)
	call := func(stage string, transport http.RoundTripper) {
		t.Helper()
		if status, err := credentialCall(ctx, transport, origin); err != nil || status != http.StatusNoContent {
			t.Errorf("%s status = %d, error = %v; want %d", stage, status, err, http.StatusNoContent)
		}
	}
	transport := makeTransport()
	call("initial trade", transport)
	if refreshes.Load() != 1 || accepted.Load() != 1 || len(broker.Requests()) != 1 || oldRequests.Load() != 1 {
		t.Fatal("the initial secret did not get one refresh, trade and origin request")
	}

	writeTradeFixture(t, secretFile, []byte(newSecret+"\n"))
	rotated.Store(true)
	call("live token after rotation", transport)
	call("live token from a new credential after rotation", makeTransport())
	if refreshes.Load() != 1 || len(broker.Requests()) != 1 || oldRequests.Load() != 3 {
		t.Fatal("changing the secret made a live token unusable or changed its cache identity")
	}

	inactive.Store(true)
	call("retry with the replacement secret", transport)
	if attempts := refreshes.Load(); attempts != 2 || accepted.Load() != 2 {
		t.Errorf("issuer accepted %d of %d refreshes; want one accepted refresh before rotation and one after", accepted.Load(), attempts)
	}
	if trades := len(broker.Requests()); trades != 2 || oldRequests.Load() != 4 || newRequests.Load() != 1 {
		t.Errorf("broker got %d trades and the origin got %d old and %d new token requests; want 2, 4, 1", trades, oldRequests.Load(), newRequests.Load())
	}
}
