//go:build e2e

package daemon

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testport"
)

// startFirstMessageRig is the rig a first-message proof runs on (scripts/e2e/first-message-*.sh):
// startRig on script with the model stand-in, scratch Dispatch, this checkout's listener and the
// identity Dispatch presents to it (firstMessageIdentity), which the listener trusts as Dispatch's
// principal, as a role publish that names a Dispatch post needs. more changes the options before
// the rig starts; nil changes none. Scratch Dispatch then holds the daemon's project, named name.
func startFirstMessageRig(t *testing.T, script, name string, more func(*rigOptions)) *rig {
	t.Helper()
	issuer, identity := firstMessageIdentity(t)
	opts := rigOptions{script: script, model: rigModelStandin, dispatch: true,
		listenerBinary: testbuild.EnvoyBinary(t, "./cmd/listener"), dispatchTokenFile: identity,
		listenerEnv: []string{"ENVOY_OIDC_ISSUER=" + issuer, "ENVOY_OIDC_AUDIENCE=" + firstMessageAudience,
			"ENVOY_OIDC_ACCOUNTS=" + firstMessageDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL=" + firstMessageDispatchPrincipal}}
	if more != nil {
		more(&opts)
	}
	r := startRig(t, opts)
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": name}, nil)
	return r
}

// firstMessageIssue creates an issue titled title in scratch Dispatch's copy of the daemon's
// project, labelled legion where legion is set, and answers its key, failing t when that is no
// issue of the daemon's project.
func firstMessageIssue(t *testing.T, r *rig, title string, legion bool) string {
	t.Helper()
	fields := map[string]any{"project": r.cfg.Project, "title": title}
	if legion {
		fields["labels"] = []string{"legion"}
	}
	var created struct {
		Key string `json:"key"`
	}
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/issues", fields, &created)
	if created.Key == "" || !claim.KeyOfProject(r.cfg.Project, created.Key) {
		t.Fatalf("scratch issue %q is not in daemon project %s", created.Key, r.cfg.Project)
	}
	return created.Key
}

// firstMessagePauseRuntime gives r the Kubernetes runtime the operator's pause needs, while the
// rig's workers still run as local processes, at the shipped wake pacing of eight a minute in
// bursts of one, and fails t when the pause is still unavailable on it.
func firstMessagePauseRuntime(t *testing.T, r *rig) {
	t.Helper()
	r.cfg.Runtime = config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{
		Namespace: "legion", Image: idleRigImage, StorageClass: "standard", IssueVolume: "1Gi",
		Kubeconfig: writeKubeconfig(t, "https://127.0.0.1:1", "test"), Resources: config.DefaultResources(),
		RepositoryCache: config.DefaultRepositoryCache(),
		IdleRelease:     config.IdleReleaseConfig{IdleMinutes: pauseRigIdleMinutes, BackstopMinutes: pauseRigBackstopMinutes},
	}}
	r.cfg.WorkerWakesPerMinute, r.cfg.WorkerWakeBurst = 8, 1
	if setting, unavailable := pause.Unavailable(r.cfg); unavailable {
		t.Fatalf("the proof's pause configuration is unavailable: %s", setting)
	}
}

const firstMessageDispatchPrincipal = "system:serviceaccount:dispatch:first-message"
const firstMessageAudience = "first-message-listener"

// firstMessageIdentity gives the real Dispatch and listener a test-owned OIDC identity.
func firstMessageIdentity(t *testing.T) (string, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("create the proof's signing key: %v", err)
	}
	mux := http.NewServeMux()
	server := httptest.NewUnstartedServer(mux)
	_ = server.Listener.Close()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the proof's issuer: %v", err)
	}
	server.Listener = listener
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": server.URL, "jwks_uri": server.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{"kty": "RSA", "use": "sig", "kid": "first-message", "alg": "RS256", "n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()), "e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes())}}})
	})
	server.Start()
	t.Cleanup(server.Close)
	encode := func(value any) string {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encode the proof's identity: %v", err)
		}
		return base64.RawURLEncoding.EncodeToString(data)
	}
	now := time.Now()
	unsigned := encode(map[string]string{"alg": "RS256", "kid": "first-message", "typ": "JWT"}) + "." +
		encode(map[string]any{"iss": server.URL, "sub": firstMessageDispatchPrincipal, "aud": firstMessageAudience, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()})
	digest := sha256.Sum256([]byte(unsigned))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatalf("sign the proof's identity: %v", err)
	}
	path := filepath.Join(t.TempDir(), "dispatch-identity")
	writeProofFile(t, path, unsigned+"."+base64.RawURLEncoding.EncodeToString(signature))
	return server.URL, path
}
