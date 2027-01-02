package hooks

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestHookDispatchCredentials(t *testing.T) {
	row := fixtureRows(t, "answers-in-time")[0]
	var input event
	if err := json.Unmarshal(row.Input, &input); err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	const token = "fixture-dispatch-access"
	var trades atomic.Int32
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trades.Add(1)
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		if r.Method != http.MethodPost || r.Form.Get(oauthwire.FormSession) != input.Session || r.Form.Get("subject_token") != "fixture-login-access" || r.Header.Get("DPoP") == "" {
			t.Error("the broker did not receive the expected device-login trade for the hook session")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": token, "token_type": "DPoP", "expires_in": 3600})
	}))
	defer broker.Close()
	now := time.Now()
	device, err := json.Marshal(map[string]any{
		"key": base64.StdEncoding.EncodeToString(keyDER), "credential_id": "fixture-login", "refresh_token": "fixture-refresh",
		"broker": broker.URL, "expires_at": now.Add(24 * time.Hour), "access_token": "fixture-login-access",
		"access_expires_at": now.Add(time.Hour), "access_life_seconds": 3600,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		env    map[string]string
		files  map[string]string
		trades int32
	}{
		{"device-login", map[string]string{
			"DISPATCH_TOKEN_BROKER": "1", "AGENT_SECRETS_MACHINE_IDENTITY": "device-login",
			"AGENT_SECRETS_URL": broker.URL, "AGENT_SECRETS_DEVICE_LOGIN_FILE": "@ROOT@/device.json",
		}, map[string]string{"device.json": string(device)}, 1},
		{"token-files", map[string]string{
			"DISPATCH_BROKER_TOKEN_FILE": "@ROOT@/dispatch-token", "DISPATCH_BROKER_DPOP_KEY_FILE": "@ROOT@/dispatch-key",
		}, map[string]string{"dispatch-token": token + "\n", "dispatch-key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trades.Store(0)
			replay := row
			replay.Env = tc.env
			replay.Env["DISPATCH_URL"] = "@DISPATCH@"
			replay.Files = tc.files
			var reads atomic.Int32
			var response string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reads.Add(1)
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/agents/"+input.Session+"/answers" || r.Header.Get("Authorization") != "DPoP "+token || r.Header.Get("DPoP") == "" {
					t.Error("Dispatch did not receive the signed answers read")
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprint(w, response)
			}))
			defer server.Close()
			r := hookRig(t, replay, server.URL)
			response = r.expand(string(replay.Response))
			r.check(t)
			if reads.Load() != 1 || trades.Load() != tc.trades {
				t.Errorf("got %d Dispatch reads and %d trades, want one read and %d trades", reads.Load(), trades.Load(), tc.trades)
			}
		})
	}
}

func TestHookRefusesReflectedCredential(t *testing.T) {
	for _, body := range []string{`{"code":"hook-fixture"}`, `{"code":"h\u006fok-fixture"}`} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(400)
			_, _ = fmt.Fprint(w, body)
		}))
		d := dispatchTarget{base: server.URL, bearer: "hook-fixture"}
		_, err := d.read(t.Context(), "/api/v1/example", nil, new(json.RawMessage))
		server.Close()
		if err == nil || strings.Contains(err.Error(), "hook-fixture") {
			t.Fatal("the Dispatch error reflected its credential")
		}
	}
}

func TestHookRefusesCheckoutCredentialCommand(t *testing.T) {
	const marker = "project/.envoy/command-ran"
	r := hookRig(t, fixture{
		Host: agentsession.ClaudeCode,
		Args: []string{"session-hook", "open-asks"},
		Files: map[string]string{
			"project/.envoy/envoy.json": `{"dispatch":{"serverUrl":"http://127.0.0.1:1","token":"!touch command-ran; printf local-fixture"}}`,
		},
	}, "")
	out, _, code, _ := r.call(t, []byte(`{"hook_event_name":"SessionStart","session_id":"fixture","cwd":"@ROOT@/project"}`))
	if _, err := os.Stat(r.path(marker)); !os.IsNotExist(err) {
		t.Fatalf("executed a command held in the checkout (%v)", err)
	}
	if code != 0 || !strings.Contains(out, "dispatch.token is a command, which a checkout's envoy.json cannot run") {
		t.Fatalf("wanted the open-asks refusal with exit 0, got %q and exit %d", out, code)
	}
}
