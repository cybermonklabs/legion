package cipherclient

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestMachineKeyIsTheRolesKey(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	roleKey := testKey(t)
	writeRoleKey(t, dir, roleKey)
	pod := map[string]string{IdentityVar: IdentityKubernetes, KeyDirVar: dir}

	t.Run("a pod role trades with its own agent-secrets key", func(t *testing.T) {
		key, err := MachineKey(getenvOf(pod))
		if err != nil {
			t.Fatalf("MachineKey for a pod role with %s: %v", filepath.Join(dir, RoleKeyFile), err)
		}
		if got, want := tradeThumbprint(t, key), keyThumbprint(t, roleKey); got != want {
			t.Fatalf("the trade's DPoP proof embeds the key of thumbprint %s, want the role's own key.pem's %s", got, want)
		}
	})

	t.Run("an oidc identity beside a key directory trades with the role's own agent-secrets key", func(t *testing.T) {
		key, err := MachineKey(getenvOf(map[string]string{IdentityVar: IdentityOIDC, KeyDirVar: dir}))
		if err != nil {
			t.Fatalf("MachineKey for an oidc identity with %s: %v", filepath.Join(dir, RoleKeyFile), err)
		}
		if got, want := keyThumbprint(t, key), keyThumbprint(t, roleKey); got != want {
			t.Fatalf("MachineKey for an oidc identity answered the key of thumbprint %s, want the role's own key.pem's %s", got, want)
		}
		if _, err := MachineKey(getenvOf(map[string]string{IdentityVar: IdentityOIDC, KeyDirVar: t.TempDir()})); err == nil ||
			!strings.Contains(err.Error(), KeyDirVar) {
			t.Fatalf("MachineKey for an oidc identity beside a key directory with no key.pem = %v, want a refusal naming %s", err, KeyDirVar)
		}
	})

	t.Run("a role key that cannot be read or holds no key refuses the trade, naming the variable and not the path", func(t *testing.T) {
		const pasted = "madeUpKeyDirToken0123456789abcdef"
		root := t.TempDir()
		notPEM := filepath.Join(root, "not-pem-"+pasted)
		if err := os.Mkdir(notPEM, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(notPEM, RoleKeyFile), []byte("no key here\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		notPKCS8 := filepath.Join(root, "not-pkcs8")
		if err := os.Mkdir(notPKCS8, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(notPKCS8, RoleKeyFile), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("not a key")}), 0o600); err != nil {
			t.Fatal(err)
		}
		_, otherFault := MachineKey(getenvOf(map[string]string{IdentityVar: IdentityKubernetes, KeyDirVar: notPKCS8}))
		if otherFault == nil {
			t.Fatal("MachineKey accepted a PEM block that holds no PKCS#8 key")
		}
		missing := ": " + syscall.ENOENT.Error()
		for _, row := range []struct {
			name, dir string
			absent    bool
		}{
			{"a directory that does not exist, a token pasted in its place", filepath.Join(root, pasted), true},
			{"a key.pem that holds no PEM block", notPEM, false},
		} {
			key, err := MachineKey(getenvOf(map[string]string{IdentityVar: IdentityKubernetes, KeyDirVar: row.dir}))
			if err == nil {
				t.Fatalf("%s: MachineKey answered no refusal", row.name)
			}
			text := err.Error()
			if !strings.Contains(text, KeyDirVar) || strings.Contains(text, "\n") {
				t.Fatalf("%s: MachineKey = %q, want one line that names %s", row.name, text, KeyDirVar)
			}
			if strings.HasSuffix(text, missing) != row.absent {
				t.Fatalf("%s: MachineKey = %q, want it to end in the missing file's error: %t", row.name, text, row.absent)
			}
			if !row.absent && text == otherFault.Error() {
				t.Fatalf("%s: MachineKey = %q, the same refusal as for a PEM block that holds no PKCS#8 key", row.name, text)
			}
			for i := 0; i+10 <= len(pasted); i++ {
				if strings.Contains(err.Error(), pasted[i:i+10]) {
					t.Fatalf("%s: MachineKey = %q, which holds %q of the directory's path", row.name, err, pasted[i:i+10])
				}
			}
			if key != nil {
				t.Fatalf("%s: MachineKey answered a key beside its refusal: a fresh key stands in for the role's", row.name)
			}
		}
	})

	for name, env := range map[string]map[string]string{
		"a kubernetes identity with no key directory": {IdentityVar: IdentityKubernetes},
		"an oidc identity with no key directory":      {IdentityVar: IdentityOIDC},
		"another identity beside a key directory":     {IdentityVar: IdentityMetadata, KeyDirVar: dir},
		"no identity beside a key directory":          {KeyDirVar: dir},
	} {
		key, err := MachineKey(getenvOf(env))
		if err != nil {
			t.Fatalf("MachineKey for %s: %v", name, err)
		}
		if keyThumbprint(t, key) == keyThumbprint(t, roleKey) {
			t.Errorf("MachineKey for %s answered the key in %s, want a fresh key of this process's own", name, dir)
		}
	}
}

func writeRoleKey(t *testing.T, dir string, key *ecdsa.PrivateKey) {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, RoleKeyFile), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
}

func getenvOf(env map[string]string) func(string) string {
	return func(name string) string { return env[name] }
}

func TestTheMachineClientFollowsNoRedirectOfTheBrokerAndSendsItsUserAgent(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "token")
	writeProjected(t, path, "machine.kubernetes.token")
	for _, status := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		var followed atomic.Int32
		elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			followed.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"redirected-token-not-a-secret","token_type":"DPoP","expires_in":600}`))
		}))
		t.Cleanup(elsewhere.Close)
		var agents atomic.Pointer[[]string]
		agents.Store(&[]string{})
		broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen := append(append([]string{}, *agents.Load()...), r.UserAgent())
			agents.Store(&seen)
			http.Redirect(w, r, elsewhere.URL+r.URL.Path, status)
		}))
		t.Cleanup(broker.Close)
		client, err := NewMachineClient(getenvOf(map[string]string{IdentityVar: IdentityKubernetes, MachineTokenFileVar: path, BrokerURLVar: broker.URL}), "ses_agent", "envoy-agent/test")
		if err != nil {
			t.Fatalf("HTTP %d: NewMachineClient: %v", status, err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		_, err = client.Token(ctx)
		cancel()
		t.Logf("HTTP %d: Token: %v", status, err)
		seen := *agents.Load()
		switch {
		case len(seen) == 0:
			t.Errorf("HTTP %d: the broker saw no request", status)
		case followed.Load() != 0 || err == nil:
			t.Errorf("HTTP %d: the machine client followed the broker's redirect: %d requests reached its target", status, followed.Load())
		}
		for _, agent := range seen {
			if agent != "envoy-agent/test" {
				t.Errorf("HTTP %d: the broker saw the user agent %q, want envoy-agent/test", status, agent)
			}
		}
	}
}

func TestEachFailedStepOfTheMachineClientKeepsItsErrorText(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "token")
	writeProjected(t, path, "machine.kubernetes.token")
	for _, row := range []struct {
		name string
		env  map[string]string
		step MachineStep
		want string
	}{
		{"an identity it cannot prove", map[string]string{IdentityVar: "paper"}, MachineStepIdentity, IdentityVar + " names no identity this machine can prove"},
		{"no identity", map[string]string{}, MachineStepNoIdentity, IdentityVar + " names no identity, so the agent has no login at Envoy"},
		{"projects that are no list", map[string]string{IdentityVar: IdentityKubernetes, MachineTokenFileVar: path, ProjectsVar: "PRIV PRIV"}, MachineStepProjects, ProjectsVar + " is not a list of project keys"},
		{"a key directory with no key", map[string]string{IdentityVar: IdentityKubernetes, MachineTokenFileVar: path, KeyDirVar: t.TempDir()}, MachineStepKey, "read this role's agent-secrets key"},
		{"no broker URL", map[string]string{IdentityVar: IdentityKubernetes, MachineTokenFileVar: path}, MachineStepClient, "brokerclient: no broker URL"},
	} {
		_, err := NewMachineClient(getenvOf(row.env), "ses_agent", "envoy-agent/test")
		var failed *MachineClientError
		if !errors.As(err, &failed) || failed.Step != row.step || !strings.HasPrefix(err.Error(), row.want) || err.Error() != failed.Err.Error() {
			t.Errorf("%s: NewMachineClient = %#v, want step %d with the text of its own error, starting %q", row.name, err, row.step, row.want)
		}
	}
}

func tradeThumbprint(t *testing.T, key *ecdsa.PrivateKey) string {
	t.Helper()
	broker := newStubBroker(t, func(int, url.Values) (int, map[string]any) {
		return 200, map[string]any{"access_token": "role-token-not-a-secret", "token_type": "DPoP", "expires_in": 600}
	})
	client, err := New(Config{
		BrokerURL: broker.Address(), Key: key,
		Subject: &scriptedSource{token: "projected.role.token", tokenType: oauthwire.SubjectTokenTypeKubernetes, describe: "the role's projected token"},
		HTTP:    &http.Client{Transport: ownTransport(t)},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := client.Token(context.Background()); err != nil {
		t.Fatalf("Token: %v", err)
	}
	requests := broker.Requests()
	if len(requests) != 1 {
		t.Fatalf("the broker saw %d trades, want one", len(requests))
	}
	raw, err := json.Marshal(requests[0].ProofHeader["jwk"])
	if err != nil {
		t.Fatal(err)
	}
	var embedded jose.JSONWebKey
	if err := embedded.UnmarshalJSON(raw); err != nil {
		t.Fatalf("the trade's DPoP proof embeds no key that parses (%s): %v", raw, err)
	}
	return jwkThumbprint(t, embedded)
}

func keyThumbprint(t *testing.T, key *ecdsa.PrivateKey) string {
	t.Helper()
	return jwkThumbprint(t, jose.JSONWebKey{Key: key.Public()})
}

func jwkThumbprint(t *testing.T, jwk jose.JSONWebKey) string {
	t.Helper()
	sum, err := jwk.Thumbprint(crypto.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(sum)
}

// Not parallel: t.Setenv changes the process metadata host.
func TestMetadataIdentityUsesOnlyTheCallersMetadataHost(t *testing.T) {
	const hostSetting = "GCE_METADATA_HOST"
	t.Setenv(hostSetting, "process-metadata.example")

	t.Run("no caller lookup", func(t *testing.T) {
		identity := &MetadataIdentity{Audience: "example-audience"}
		if got := identity.Describe(); strings.Contains(got, hostSetting) {
			t.Errorf("Describe() = %q, want no metadata host override", got)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, _, err := identity.Token(ctx); err == nil || !strings.Contains(err.Error(), "metadata.google.internal") {
			t.Errorf("Token() error = %v, want the default metadata host", err)
		}
	})

	t.Run("caller lookup", func(t *testing.T) {
		const audience = "example-audience"
		const token = "metadata-fixture-token"
		host := newStubMetadata(t, audience, token)
		identity, err := MachineIdentity(getenvOf(map[string]string{
			IdentityVar: IdentityMetadata, MachineAudienceVar: audience, hostSetting: host,
		}))
		if err != nil {
			t.Fatal(err)
		}
		if got := identity.Describe(); !strings.Contains(got, hostSetting) {
			t.Errorf("Describe() = %q, want it to name the metadata host setting", got)
		}
		got, kind, err := identity.Token(t.Context())
		if err != nil || got != token || kind != oauthwire.SubjectTokenTypeGoogle {
			t.Errorf("Token() got fixture token: %t, type: %q, error: %v", got == token, kind, err)
		}
	})
}
