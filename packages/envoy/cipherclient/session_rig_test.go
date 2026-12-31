package cipherclient_test

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const originPath = "/v1/e2e/whoami"

type environment map[string]string

func (e environment) getenv(name string) string { return e[name] }

func (e environment) with(name, value string) environment {
	copied := make(environment, len(e)+1)
	for k, v := range e {
		copied[k] = v
	}
	copied[name] = value
	return copied
}

func (e environment) list() []string {
	pairs := make([]string, 0, len(e))
	for name, value := range e {
		pairs = append(pairs, name+"="+value)
	}
	slices.Sort(pairs)
	return pairs
}

type presented struct {
	method, path, authorization, proof string
}

type origin struct {
	server *httptest.Server
	mu     sync.Mutex
	seen   []presented
}

func newOrigin(t *testing.T) *origin {
	t.Helper()
	o := &origin{}
	o.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		o.mu.Lock()
		o.seen = append(o.seen, presented{method: r.Method, path: r.URL.Path, authorization: r.Header.Get("Authorization"), proof: r.Header.Get("DPoP")})
		o.mu.Unlock()
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "served "+r.Header.Get("Authorization")+"\n")
	}))
	t.Cleanup(o.server.Close)
	return o
}

func (o *origin) taken() []presented {
	o.mu.Lock()
	defer o.mu.Unlock()
	seen := o.seen
	o.seen = nil
	return seen
}

type wantToken struct {
	session, person, jkt string
}

type proofClaims struct {
	HTM string `json:"htm"`
	HTU string `json:"htu"`
	ATH string `json:"ath"`
	JTI string `json:"jti"`
	IAT int64  `json:"iat"`
}

func (o *origin) presentedOnce(t *testing.T, rig *ciphertest.Rig, want wantToken) string {
	t.Helper()
	seen := o.taken()
	if len(seen) != 1 {
		t.Fatalf("the origin saw %d requests, want 1", len(seen))
	}
	got := seen[0]
	scheme, token, found := strings.Cut(got.authorization, " ")
	if !found || scheme != "DPoP" || token == "" || strings.ContainsAny(token, " \t") {
		t.Fatalf("the origin's request carried an Authorization header of scheme %q, want DPoP and one token", scheme)
	}
	claims, jkt := verifiedProof(t, got.proof)
	if claims.HTM != got.method || got.method != http.MethodGet {
		t.Errorf("the proof's htm is %q for a %s request, want GET", claims.HTM, got.method)
	}
	if want := o.server.URL + originPath; claims.HTU != want || got.path != originPath {
		t.Errorf("the proof's htu is %q for a request to %s, want %s", claims.HTU, got.path, want)
	}
	if claims.ATH != tokenHash(token) {
		t.Errorf("the proof's ath is %q, want the base64url SHA-256 of the presented token", claims.ATH)
	}
	if claims.JTI == "" || time.Since(time.Unix(claims.IAT, 0)).Abs() > time.Minute {
		t.Errorf("the proof's jti is %q and its iat %d, want a jti and an iat within a minute of now", claims.JTI, claims.IAT)
	}
	read := rig.Introspect(t, token)
	if !read.Active || read.Session != want.session || read.Person != want.person || read.Service != "" || read.Thumbprint != jkt {
		t.Errorf("the rig introspects the presented token as active %t, session %q, person %q, service %q, bound to %q; want active, session %q, person %q, no service, bound to the proof's key %q",
			read.Active, read.Session, read.Person, read.Service, read.Thumbprint, want.session, want.person, jkt)
	}
	if want.jkt != "" && jkt != want.jkt {
		t.Errorf("the proof is signed by the key %q, want %q", jkt, want.jkt)
	}
	return token
}

func verifiedProof(t *testing.T, compact string) (proofClaims, string) {
	t.Helper()
	signed, err := jose.ParseSigned(compact, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil || len(signed.Signatures) != 1 {
		t.Fatalf("the origin's request carried no DPoP proof that parses as one ES256 JWS: %v", err)
	}
	header := signed.Signatures[0].Protected
	if typ, _ := header.ExtraHeaders[jose.HeaderType].(string); typ != "dpop+jwt" {
		t.Fatalf("the proof's typ is %q, want dpop+jwt", typ)
	}
	if header.JSONWebKey == nil || !header.JSONWebKey.IsPublic() {
		t.Fatal("the proof embeds no public JWK")
	}
	payload, err := signed.Verify(header.JSONWebKey.Key)
	if err != nil {
		t.Fatalf("the proof's signature does not verify with its own JWK: %v", err)
	}
	var claims proofClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatalf("the proof's claims are not JSON: %v", err)
	}
	return claims, jwkThumbprint(t, header.JSONWebKey)
}

func jwkThumbprint(t *testing.T, key *jose.JSONWebKey) string {
	t.Helper()
	raw, err := key.Thumbprint(crypto.SHA256)
	if err != nil {
		t.Fatalf("the RFC 7638 thumbprint of a key: %v", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func keyThumbprint(t *testing.T, key *ecdsa.PrivateKey) string {
	t.Helper()
	return jwkThumbprint(t, &jose.JSONWebKey{Key: &key.PublicKey})
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func ownTransport(t *testing.T) http.RoundTripper {
	t.Helper()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(transport.CloseIdleConnections)
	return transport
}

func (o *origin) get(t *testing.T, env environment, session string) error {
	t.Helper()
	credential, err := cipherclient.NewSessionCredential(cipherclient.SessionCredentialConfig{
		Getenv: env.getenv, Origin: o.server.URL, Session: session, UserAgent: "cipherclient-e2e",
	})
	if err != nil {
		t.Fatalf("NewSessionCredential: %v", err)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, o.server.URL+originPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := (&http.Client{Transport: credential.Transport(ownTransport(t))}).Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the origin answered HTTP %d, want 200", response.StatusCode)
	}
	return nil
}

func writeKeyDir(t *testing.T) (string, *ecdsa.PrivateKey, string) {
	t.Helper()
	key := ciphertest.NewSigningKey(t)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	dir := filepath.Join(t.TempDir(), "agent-secrets")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "key.pem"), []byte(pemText), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, key, pemText
}

func writeSecretFile(t *testing.T, name, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type deviceLoginFixture struct {
	path, credentialID, refreshToken, accessToken string
	key                                           *ecdsa.PrivateKey
}

func newDeviceLogin(t *testing.T, rig *ciphertest.Rig) deviceLoginFixture {
	t.Helper()
	parsed, err := url.Parse(rig.URL)
	if err != nil {
		t.Fatal(err)
	}
	key := ciphertest.NewSigningKey(t)
	client := ciphertest.NewClient(t, rig.URL, parsed.Host)
	client.DPoP, client.UIToken = cipherclient.NewDPoPTransport, rig.UIToken
	authorization := client.DeviceLogin(t, key, rig.Operator, "e2e-devbox")
	credentialID := rig.DecideMachineLogin(t, authorization.UserCode, true)
	token, err := client.DeviceToken(t, key, authorization)
	if err != nil {
		t.Fatalf("redeem the approved device code: %v", err)
	}
	expires, _ := token.Extra("credential_expires_at").(string)
	answered, _ := token.Extra("credential_id").(string)
	life, _ := token.Extra("expires_in").(float64)
	if token.AccessToken == "" || token.RefreshToken == "" || expires == "" || answered != credentialID || life <= 0 {
		t.Fatalf("the device token answer holds credential_id %q (approved %q), credential_expires_at %q and expires_in %v, an access token %t and a refresh token %t; want all of them",
			answered, credentialID, expires, life, token.AccessToken != "", token.RefreshToken != "")
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	file, err := json.Marshal(struct {
		Key               string `json:"key"`
		CredentialID      string `json:"credential_id"`
		RefreshToken      string `json:"refresh_token"`
		ExpiresAt         string `json:"expires_at"`
		Broker            string `json:"broker"`
		AccessToken       string `json:"access_token"`
		AccessExpiresAt   string `json:"access_expires_at"`
		AccessLifeSeconds int64  `json:"access_life_seconds"`
	}{
		Key: base64.StdEncoding.EncodeToString(der), CredentialID: credentialID, RefreshToken: token.RefreshToken,
		ExpiresAt: expires, Broker: rig.URL, AccessToken: token.AccessToken,
		AccessExpiresAt: token.Expiry.UTC().Format("2006-01-02T15:04:05.000Z"), AccessLifeSeconds: int64(life),
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "legion")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "device-login.json")
	if err := os.WriteFile(path, file, 0o600); err != nil {
		t.Fatal(err)
	}
	return deviceLoginFixture{path: path, credentialID: credentialID, refreshToken: token.RefreshToken, accessToken: token.AccessToken, key: key}
}

func requireNoSecret(t *testing.T, what, text string, secrets map[string]string) {
	t.Helper()
	for name, value := range secrets {
		if value != "" && strings.Contains(text, value) {
			t.Errorf("%s holds the %s", what, name)
		}
	}
}

func keySecrets(t *testing.T, name string, key *ecdsa.PrivateKey) map[string]string {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(der)
	secrets := map[string]string{name + " in base64": encoded, name + " in base64url": base64.RawURLEncoding.EncodeToString(der)}
	for i := 0; i < len(encoded); i += 64 {
		secrets[fmt.Sprintf("%s PEM line %d", name, i/64+1)] = encoded[i:min(i+64, len(encoded))]
	}
	return secrets
}

//nolint:paralleltest // the trade sends on http.DefaultTransport, whose idle connections another test's httptest.Server.Close closes
func TestADeviceLoginTradesForTheOriginWithAndWithoutASession(t *testing.T) {
	rig := ciphertest.NewRig(t)
	login := newDeviceLogin(t, rig)
	o := newOrigin(t)
	thumbprint := keyThumbprint(t, login.key)
	env := environment{
		"AGENT_SECRETS_URL": rig.URL, "AGENT_SECRETS_MACHINE_IDENTITY": "device-login",
		"AGENT_SECRETS_DEVICE_LOGIN_FILE": login.path, "HOME": t.TempDir(),
	}

	t.Run("with a session", func(t *testing.T) {
		const session = "e2e-device-session"
		if err := o.get(t, env, ""); err != nil {
			t.Fatalf("the request: %v", err)
		}
		o.presentedOnce(t, rig, wantToken{session: session, person: rig.Operator, jkt: thumbprint})
	})

	t.Run("without a session", func(t *testing.T) {
		if err := o.get(t, env.with("AGENT_SECRETS_SESSION", "e2e-env-session"), ""); err != nil {
			t.Fatalf("the request: %v", err)
		}
		o.presentedOnce(t, rig, wantToken{session: "device-login-" + thumbprint[:12], person: rig.Operator, jkt: thumbprint})
	})

	t.Run("once the login is revoked", func(t *testing.T) {
		const revoke = false
		if revoke {
			status, body := rig.UI(t, http.MethodPost, "/v1/launcher-credentials/"+login.credentialID+"/revoke-by-approver", map[string]any{"approver": rig.Operator})
			if status != http.StatusOK {
				t.Fatalf("revoke the machine login = %d %s, want 200", status, body)
			}
		}
		err := o.get(t, env, "e2e-device-session")
		if err == nil {
			t.Fatal("the request with a fresh credential of the revoked login succeeded, want a final refusal")
		}
		if !cipherclient.IsFinalRefusal(err) || !errors.Is(err, cipherclient.ErrDeviceLoginEnded) {
			t.Errorf("the request with a fresh credential of the revoked login failed with %q, final %t, want a final refusal that is ErrDeviceLoginEnded", err, cipherclient.IsFinalRefusal(err))
		}
		requireNoSecret(t, "the refusal", err.Error(), map[string]string{"refresh token": login.refreshToken, "access token": login.accessToken})
		if seen := o.taken(); len(seen) != 0 {
			t.Errorf("the origin saw %d requests from the revoked login, want none", len(seen))
		}
	})
}

type tradeCounter struct{ trades atomic.Int64 }

func (c *tradeCounter) option() ciphertest.Option {
	return ciphertest.WithObserver(func(r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/oauth/token" {
			c.trades.Add(1)
		}
	})
}

func registerPodSession(t *testing.T, rig *ciphertest.Rig, pod, session, thumbprint string) {
	t.Helper()
	status, body := rig.Req(t, http.MethodPost, "/v1/oauth/exchange/pod-sessions",
		map[string]string{"Authorization": "Bearer " + rig.MintAccountToken(t, ciphertest.DaemonAccount, time.Hour)},
		map[string]any{
			"pod_token": rig.MintAccountPodToken(t, ciphertest.ExchangeRolesAccount, pod, time.Hour),
			"session":   session, "thumbprint": thumbprint, "generation": 1,
		})
	if status != http.StatusOK {
		t.Fatalf("the daemon registers pod %s under %s = %d %s, want 200", pod, session, status, body)
	}
}

//nolint:paralleltest // the trade sends on http.DefaultTransport, whose idle connections another test's httptest.Server.Close closes
func TestAPodTokenTradesForTheOriginUnderTheSessionItsEntryAllows(t *testing.T) {
	counter := &tradeCounter{}
	rig := ciphertest.NewRig(t, counter.option())
	o := newOrigin(t)
	keyDir, key, _ := writeKeyDir(t)
	thumbprint := keyThumbprint(t, key)
	pod := uuid.NewString()
	rolesToken := writeSecretFile(t, "roles-token", rig.MintSubjectToken(t, ciphertest.ExchangeRolesAccount, pod))
	env := environment{
		"AGENT_SECRETS_URL": rig.URL, "AGENT_SECRETS_MACHINE_IDENTITY": "kubernetes",
		"AGENT_SECRETS_MACHINE_TOKEN_FILE": rolesToken, "AGENT_SECRETS_KEY_DIR": keyDir, "HOME": t.TempDir(),
	}

	t.Run("an entry that fixes no session, with a session", func(t *testing.T) {
		const session = "e2e-pod-session"
		registerPodSession(t, rig, pod, session, thumbprint)
		other := newOrigin(t)
		if err := other.get(t, env, session); err != nil {
			t.Fatalf("the request: %v", err)
		}
		o.presentedOnce(t, rig, wantToken{session: session, person: ciphertest.ExchangePerson, jkt: thumbprint})
	})

	t.Run("an entry that fixes no session, without a session", func(t *testing.T) {
		before := counter.trades.Load()
		err := o.get(t, env.with("AGENT_SECRETS_MACHINE_TOKEN_FILE", writeSecretFile(t, "worker-token", rig.MintSubjectToken(t, ciphertest.ExchangeAccount, uuid.NewString()))), "")
		var refused *cipherclient.RefusedError
		if !errors.As(err, &refused) || refused.Status != http.StatusBadRequest || refused.Code != "invalid_request" || !cipherclient.IsFinalRefusal(err) {
			t.Fatalf("the request with no session for an entry that fixes none ended with %v, want the broker's final 400 invalid_request", err)
		}
		if trades := counter.trades.Load() - before; trades != 1 {
			t.Errorf("the refused request sent %d token requests to the broker, want the one trade it refused", trades)
		}
		if seen := o.taken(); len(seen) != 0 {
			t.Errorf("the origin saw %d requests with no token traded, want none", len(seen))
		}
	})

	t.Run("an entry that fixes a session, without a session", func(t *testing.T) {
		fixed := env.with("AGENT_SECRETS_MACHINE_TOKEN_FILE",
			writeSecretFile(t, "worker-token", rig.MintSubjectToken(t, ciphertest.ExchangeAccount, uuid.NewString())))
		_ = fixed
		if err := o.get(t, env, ""); err != nil {
			t.Fatalf("the request: %v", err)
		}
		o.presentedOnce(t, rig, wantToken{session: ciphertest.ExchangeSession, person: ciphertest.ExchangePerson, jkt: thumbprint})
	})
}

type paneFixture struct {
	registrar, session, keyDir, keyPEM string
	key                                *ecdsa.PrivateKey
}

func registerPane(t *testing.T, rig *ciphertest.Rig) paneFixture {
	t.Helper()
	keyDir, key, keyPEM := writeKeyDir(t)
	session := "e2e-pane-" + uuid.NewString()
	machineToken := rig.MintSubjectToken(t, ciphertest.DaemonExchangeAccount, uuid.NewString())
	status, body := rig.Req(t, http.MethodPost, "/v1/oauth/exchange/pane-sessions",
		map[string]string{"Authorization": "Bearer " + machineToken, "X-Subject-Token-Type": "urn:envoy:params:oauth:token-type:kubernetes-service-account"},
		map[string]any{"session": session, "thumbprint": keyThumbprint(t, key), "generation": 1})
	var registered struct {
		Machine string `json:"machine"`
		Session string `json:"session"`
	}
	if err := json.Unmarshal(body, &registered); status != http.StatusOK || err != nil || registered.Machine == "" || registered.Session != session {
		t.Fatalf("the daemon registers the pane's session %s = %d %s, want 200 naming the machine and the session", session, status, body)
	}
	return paneFixture{registrar: registered.Machine, session: session, keyDir: keyDir, keyPEM: keyPEM, key: key}
}

func (p paneFixture) environment(t *testing.T, rig *ciphertest.Rig) environment {
	t.Helper()
	return environment{
		"AGENT_SECRETS_URL": rig.URL, "AGENT_SECRETS_MACHINE_IDENTITY": "pane",
		"AGENT_SECRETS_PANE_REGISTRAR": p.registrar, "AGENT_SECRETS_KEY_DIR": p.keyDir, "HOME": t.TempDir(),
	}
}

//nolint:paralleltest // the trade sends on http.DefaultTransport, whose idle connections another test's httptest.Server.Close closes
func TestAPaneTradesForTheOriginUnderItsRegisteredSession(t *testing.T) {
	counter := &tradeCounter{}
	rig := ciphertest.NewRig(t, counter.option())
	o := newOrigin(t)
	pane := registerPane(t, rig)
	env := pane.environment(t, rig)

	t.Run("with its session", func(t *testing.T) {
		otherDir, _, _ := writeKeyDir(t)
		if err := o.get(t, env.with("AGENT_SECRETS_KEY_DIR", otherDir), pane.session); err != nil {
			t.Fatalf("the request: %v", err)
		}
		o.presentedOnce(t, rig, wantToken{session: pane.session, person: ciphertest.ExchangePerson, jkt: keyThumbprint(t, pane.key)})
	})

	t.Run("without a session", func(t *testing.T) {
		before := counter.trades.Load()
		err := o.get(t, env.with("AGENT_SECRETS_SESSION", pane.session), "")
		var refused *cipherclient.RefusedError
		if !errors.As(err, &refused) || refused.Status != http.StatusBadRequest || refused.Code != "invalid_grant" || !cipherclient.IsFinalRefusal(err) {
			t.Fatalf("the pane's request with no session ended with %v, want the broker's final 400 invalid_grant", err)
		}
		if trades := counter.trades.Load() - before; trades != 1 {
			t.Errorf("the refused request sent %d token requests to the broker, want the one trade it refused", trades)
		}
		requireNoSecret(t, "the refusal", err.Error(), keySecrets(t, "pane key", pane.key))
		if seen := o.taken(); len(seen) != 0 {
			t.Errorf("the origin saw %d requests with no token traded, want none", len(seen))
		}
	})
}
