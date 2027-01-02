package cipherclient_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // the rig uses http.DefaultTransport.
func TestRevokedDeviceLoginDropsARefusedKeptCredential(t *testing.T) {
	for _, kept := range []string{"memory", "disk"} {
		t.Run(kept, func(t *testing.T) {
			var grants deviceTokenGrants
			rig := ciphertest.NewRig(t, ciphertest.WithObserver(grants.observe))
			login := newDeviceLogin(t, rig)
			o := &origin{}
			var revoked atomic.Bool
			o.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				o.mu.Lock()
				o.seen = append(o.seen, presented{method: r.Method, path: r.URL.Path, authorization: r.Header.Get("Authorization"), proof: r.Header.Get("DPoP")})
				o.mu.Unlock()
				if revoked.Load() {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusUnauthorized)
					_ = json.NewEncoder(w).Encode(map[string]string{"code": oauthwire.TokenNotActiveCode})
				}
			}))
			t.Cleanup(o.server.Close)
			const session = "e2e-revoked-device-cache"
			env := environment{
				"AGENT_SECRETS_URL": rig.URL, "AGENT_SECRETS_MACHINE_IDENTITY": "device-login",
				"AGENT_SECRETS_DEVICE_LOGIN_FILE": login.path, "AGENT_SECRETS_SESSION": session,
				"HOME": t.TempDir(), "XDG_RUNTIME_DIR": cacheRigRuntimeDir(t),
			}
			credential, err := cipherclient.NewSessionCredential(cipherclient.SessionCredentialConfig{Getenv: env.getenv, Origin: o.server.URL})
			if err != nil {
				t.Fatal("could not construct the device credential")
			}
			transport := credential.Transport(ownTransport(t))
			if status, err := deviceRevocationRequest(t, transport, o.server.URL); err != nil || status != http.StatusOK {
				t.Fatal("the original device session did not reach the origin before revocation")
			}
			original := o.presentedOnce(t, rig, wantToken{session: session, person: rig.Operator, jkt: keyThumbprint(t, login.key)})
			if grants.exchanges.Load() == 0 || grants.unread.Load() {
				t.Fatal("the broker observer did not read the original token exchange")
			}
			if count := countCachedDeviceToken(t, env["XDG_RUNTIME_DIR"], original); count != 1 {
				t.Fatalf("the runtime directory held %d cached copies before rejection, want one", count)
			}
			status, _ := rig.UI(t, http.MethodPost, "/v1/launcher-credentials/"+login.credentialID+"/revoke-by-approver", map[string]string{"approver": rig.Operator})
			if status != http.StatusOK || rig.Introspect(t, original).Active {
				t.Fatalf("revoking the login answered HTTP %d or failed to deactivate the issued credential", status)
			}
			revoked.Store(true)

			before := grants.exchanges.Load()
			if kept == "memory" {
				requireRevokedDeviceRequest(t, transport, o.server.URL)
			} else {
				executable, err := os.Executable()
				if err != nil {
					t.Fatal(err)
				}
				run := runCommand(t, executable, env.with("TEST_REVOKED_DEVICE_ORIGIN", o.server.URL), "-test.run=^TestRevokedDeviceCacheChild$")
				run.checkSecrets(t, map[string]string{"revoked credential": original, "device refresh token": login.refreshToken}, nil)
				if run.code != 0 {
					t.Errorf("the process reading the disk cache did not return the final ended-login refusal (exit %d)", run.code)
				}
			}
			if seen := o.taken(); len(seen) != 1 || seen[0].authorization != "DPoP "+original {
				t.Errorf("the origin received %d requests after revocation, want one presentation of the kept token and no resend", len(seen))
			}
			if count := countCachedDeviceToken(t, env["XDG_RUNTIME_DIR"], original); count != 0 {
				t.Errorf("the runtime directory held %d cached copies after rejection, want zero", count)
			}
			if kept == "memory" {
				requireRevokedDeviceRequest(t, transport, o.server.URL)
				if seen := len(o.taken()); seen != 0 {
					t.Errorf("the same transport sent %d requests after discarding the refused token, want zero", seen)
				}
			}
			if grants.unread.Load() {
				t.Error("the broker observer could not read a request's grant type")
			}
			if got := grants.exchanges.Load() - before; got != 0 {
				t.Errorf("handling token_not_active made %d exchanges with the revoked login, want zero", got)
			}
			err = o.get(t, env.with("XDG_RUNTIME_DIR", ""), session)
			if !errors.Is(err, cipherclient.ErrDeviceLoginEnded) || !cipherclient.IsFinalRefusal(err) || len(o.taken()) != 0 {
				t.Error("a fresh trade with the revoked login did not end in a final refusal before reaching the origin")
			}
		})
	}
}

//nolint:paralleltest // the rig uses http.DefaultTransport.
func TestLiveDeviceLoginRefreshesAfterAnInactiveSessionToken(t *testing.T) {
	var grants deviceTokenGrants
	rig := ciphertest.NewRig(t, ciphertest.WithObserver(grants.observe))
	login := newDeviceLogin(t, rig)
	o := newOrigin(t)
	const session = "e2e-live-device-cache"
	env := environment{
		"AGENT_SECRETS_URL": rig.URL, "AGENT_SECRETS_MACHINE_IDENTITY": "device-login",
		"AGENT_SECRETS_DEVICE_LOGIN_FILE": login.path, "AGENT_SECRETS_SESSION": session,
		"HOME": t.TempDir(), "XDG_RUNTIME_DIR": cacheRigRuntimeDir(t),
	}
	credential, err := cipherclient.NewSessionCredential(cipherclient.SessionCredentialConfig{Getenv: env.getenv, Origin: o.server.URL})
	if err != nil {
		t.Fatal("could not construct the device credential")
	}
	var rejected string
	refusals := 0
	base := ownTransport(t)
	transport := credential.Transport(cacheRigTransport(func(r *http.Request) (*http.Response, error) {
		if rejected != "" && r.Header.Get("Authorization") == "DPoP "+rejected {
			refusals++
			return cacheRigInactive(), nil
		}
		return base.RoundTrip(r)
	}))
	if status, err := deviceRevocationRequest(t, transport, o.server.URL); err != nil || status != http.StatusOK {
		t.Fatal("the original device session did not reach the origin")
	}
	want := wantToken{session: session, person: rig.Operator, jkt: keyThumbprint(t, login.key)}
	rejected = o.presentedOnce(t, rig, want)
	refreshes, exchanges := grants.refreshes.Load(), grants.exchanges.Load()
	if status, err := deviceRevocationRequest(t, transport, o.server.URL); err != nil || status != http.StatusOK {
		t.Fatal("the live device login did not recover from an inactive session token")
	}
	if replacement := o.presentedOnce(t, rig, want); replacement == rejected || refusals != 1 {
		t.Errorf("the origin refused the original credential %d times or received it again, want one refusal and a replacement", refusals)
	}
	if gotRefreshes, gotExchanges := grants.refreshes.Load()-refreshes, grants.exchanges.Load()-exchanges; grants.unread.Load() || gotRefreshes != 1 || gotExchanges != 1 {
		t.Errorf("recovery made %d refreshes and %d exchanges, want one of each", gotRefreshes, gotExchanges)
	}
}

type deviceTokenGrants struct {
	exchanges, refreshes atomic.Int64
	unread               atomic.Bool
}

func (g *deviceTokenGrants) observe(r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/oauth/token" {
		return
	}
	body, err := io.ReadAll(r.Body)
	_ = r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(body))
	form, parseErr := url.ParseQuery(string(body))
	if err != nil || parseErr != nil {
		g.unread.Store(true)
		return
	}
	switch form.Get("grant_type") {
	case cipherclient.GrantTypeTokenExchange:
		g.exchanges.Add(1)
	case "refresh_token":
		g.refreshes.Add(1)
	}
}

func TestRevokedDeviceCacheChild(t *testing.T) {
	t.Parallel()
	target := os.Getenv("TEST_REVOKED_DEVICE_ORIGIN")
	if target == "" {
		t.Fatal("TEST_REVOKED_DEVICE_ORIGIN is unset: this child runs only in the copy its parent test starts")
	}
	credential, err := cipherclient.NewSessionCredential(cipherclient.SessionCredentialConfig{Getenv: os.Getenv, Origin: target})
	if err != nil {
		t.Fatal("could not construct the device credential in the disk-cache process")
	}
	requireRevokedDeviceRequest(t, credential.Transport(ownTransport(t)), target)
}

func requireRevokedDeviceRequest(t *testing.T, transport http.RoundTripper, target string) {
	t.Helper()
	status, err := deviceRevocationRequest(t, transport, target)
	if ended, final := errors.Is(err, cipherclient.ErrDeviceLoginEnded), cipherclient.IsFinalRefusal(err); !ended || !final {
		t.Errorf("the revoked-device request returned HTTP %d with ended login %t and final refusal %t, want both", status, ended, final)
	}
}

func deviceRevocationRequest(t *testing.T, transport http.RoundTripper, target string) (int, error) {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, target+originPath, nil)
	if err != nil {
		t.Fatal("could not construct origin request")
	}
	response, err := transport.RoundTrip(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	return response.StatusCode, nil
}

func countCachedDeviceToken(t *testing.T, runtime, token string) int {
	t.Helper()
	dir := filepath.Join(runtime, "legion", "tokens")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal("could not enumerate the device session cache")
	}
	count := 0
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal("could not read a device session cache file")
		}
		if bytes.Contains(data, []byte(token)) {
			count++
		}
	}
	return count
}
