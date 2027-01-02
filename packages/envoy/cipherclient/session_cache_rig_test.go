package cipherclient_test

import (
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // the rig uses http.DefaultTransport.
func TestSessionCacheRigSharesTradeAndFollowsProjectedIdentity(t *testing.T) {
	counter := &tradeCounter{}
	rig := ciphertest.NewRig(t, counter.option())
	o := newOrigin(t)
	keyDir, key, _ := writeKeyDir(t)
	path := writeSecretFile(t, "projected-token", rig.MintSubjectToken(t, ciphertest.ExchangeAccount, uuid.NewString()))
	env := environment{
		"AGENT_SECRETS_URL": rig.URL, "AGENT_SECRETS_MACHINE_IDENTITY": "kubernetes",
		"AGENT_SECRETS_MACHINE_TOKEN_FILE": path, "AGENT_SECRETS_KEY_DIR": keyDir,
		"HOME": t.TempDir(), "XDG_RUNTIME_DIR": cacheRigRuntimeDir(t), "CACHE_RIG_ORIGIN": o.server.URL,
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal("locate credential subprocess executable")
	}
	child := func() *exec.Cmd {
		cmd := exec.CommandContext(testwait.Context(t), binary, "-test.run=^TestSessionCacheRigChild$")
		cmd.Env = env.list()
		return cmd
	}
	if err := child().Run(); err != nil {
		t.Fatal("first credential subprocess request failed")
	}
	if trades := counter.trades.Load(); trades != 1 {
		t.Fatalf("the first process made %d trades, want one", trades)
	}
	if err := child().Run(); err != nil {
		t.Fatal("second credential subprocess request failed")
	}
	if trades := counter.trades.Load(); trades != 1 {
		t.Fatalf("the broker saw %d trades after the second process, want the first process's one: the second must use the cached token", trades)
	}
	want := wantToken{session: ciphertest.ExchangeSession, person: ciphertest.ExchangePerson, jkt: keyThumbprint(t, key)}
	seen := o.taken()
	if len(seen) != 2 {
		t.Fatalf("two processes made %d origin requests, want two", len(seen))
	}
	o.seen = seen[:1]
	original := o.presentedOnce(t, rig, want)
	o.seen = seen[1:]
	if shared := o.presentedOnce(t, rig, want); shared != original {
		t.Error("the second process presented a different token")
	}

	if err := os.WriteFile(path, []byte(rig.MintSubjectToken(t, ciphertest.ExchangeAccount, uuid.NewString())), 0600); err != nil {
		t.Fatal("replace projected identity at its original path")
	}
	if err := child().Run(); err != nil {
		t.Fatal("credential subprocess with replacement identity failed")
	}
	if renewed := o.presentedOnce(t, rig, want); renewed == original {
		t.Error("the replacement identity presented the previous identity's token")
	}
	if trades := counter.trades.Load(); trades != 2 {
		t.Errorf("after replacing the projected identity the broker saw %d trades, want two", trades)
	}
}

//nolint:paralleltest // invoked in a subprocess only.
func TestSessionCacheRigChild(t *testing.T) {
	target := os.Getenv("CACHE_RIG_ORIGIN")
	if target == "" {
		t.Fatal("CACHE_RIG_ORIGIN is unset: this child runs only in the copy its parent test starts")
	}
	credential, err := cipherclient.NewSessionCredential(cipherclient.SessionCredentialConfig{Getenv: os.Getenv, Origin: target})
	if err != nil {
		t.Fatal("construct public session credential")
	}
	if _, err := cacheRigRequest(t, credential.Transport(nil), target); err != nil {
		t.Fatal("send public session credential")
	}
}

//nolint:paralleltest // the rig uses http.DefaultTransport.
func TestSessionCacheRigRefusesReplacedDeviceLogin(t *testing.T) {
	counter := &tradeCounter{}
	rig := ciphertest.NewRig(t, counter.option())
	original, replacement := newDeviceLogin(t, rig), newDeviceLogin(t, rig)
	o := newOrigin(t)
	env := environment{
		"AGENT_SECRETS_URL": rig.URL, "AGENT_SECRETS_MACHINE_IDENTITY": "device-login",
		"AGENT_SECRETS_DEVICE_LOGIN_FILE": original.path, "HOME": t.TempDir(), "XDG_RUNTIME_DIR": cacheRigRuntimeDir(t),
	}
	credential, err := cipherclient.NewSessionCredential(cipherclient.SessionCredentialConfig{Getenv: env.getenv, Origin: o.server.URL})
	if err != nil {
		t.Fatal("construct public session credential")
	}
	var inactive bool
	base := ownTransport(t)
	transport := credential.Transport(cacheRigTransport(func(r *http.Request) (*http.Response, error) {
		if inactive {
			return cacheRigInactive(), nil
		}
		return base.RoundTrip(r)
	}))
	before := counter.trades.Load()
	if _, err := cacheRigRequest(t, transport, o.server.URL); err != nil {
		t.Fatal("send first device-backed request")
	}
	thumbprint := keyThumbprint(t, original.key)
	o.presentedOnce(t, rig, wantToken{session: "device-login-" + thumbprint[:12], person: rig.Operator, jkt: thumbprint})
	if err := os.Rename(replacement.path, original.path); err != nil {
		t.Fatal("replace device login file")
	}
	if _, err := cacheRigRequest(t, transport, o.server.URL); err != nil {
		t.Error("a fresh held token was refused before refill")
	} else {
		o.presentedOnce(t, rig, wantToken{session: "device-login-" + thumbprint[:12], person: rig.Operator, jkt: thumbprint})
	}
	inactive = true
	_, err = cacheRigRequest(t, transport, o.server.URL)
	if !errors.Is(err, cipherclient.ErrDeviceLoginReplaced) || !cipherclient.IsFinalRefusal(err) {
		t.Errorf("replaced login produced typed refusal %t and final refusal %t, want both", errors.Is(err, cipherclient.ErrDeviceLoginReplaced), cipherclient.IsFinalRefusal(err))
	}
	if trades := counter.trades.Load() - before; trades != 1 {
		t.Errorf("the credential made %d trades across both requests, want one", trades)
	}
	if seen := o.taken(); len(seen) != 0 {
		t.Errorf("origin saw %d requests after login replacement, want none", len(seen))
	}
}

type cacheRigTransport func(*http.Request) (*http.Response, error)

func (f cacheRigTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func cacheRigInactive() *http.Response {
	return &http.Response{
		StatusCode: http.StatusUnauthorized,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"code":"` + oauthwire.TokenNotActiveCode + `"}`)),
	}
}

func cacheRigRuntimeDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp(t.TempDir(), "runtime-")
	if err != nil {
		t.Fatal("create owner-only session runtime directory")
	}
	return dir
}

func cacheRigRequest(t *testing.T, transport http.RoundTripper, origin string) (int, error) {
	t.Helper()
	r, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, origin+originPath, nil)
	if err != nil {
		t.Fatal("construct credential request")
	}
	resp, err := transport.RoundTrip(r)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("origin answered HTTP %d, want 200 and a readable response", resp.StatusCode)
	}
	return resp.StatusCode, nil
}
