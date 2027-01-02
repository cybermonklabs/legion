package cipherclient

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/roundtrip"
)

// Not parallel: the metadata and federation fixtures set process-wide transport inputs.
func TestDiskPrincipalTracksEachMachineAndSignInRoute(t *testing.T) {
	requireSessionCacheOS(t)
	raw, err := os.ReadFile("testdata/machine-identities.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus machineIdentities
	if err := json.Unmarshal(raw, &corpus); err != nil || len(corpus.Identities) == 0 {
		t.Fatalf("read machine identity cases: %d cases, error %v", len(corpus.Identities), err)
	}
	for _, row := range corpus.Identities {
		if !slices.Contains(row.Clients, "go") {
			t.Fatalf("the corpus omitted the Go case for %s", row.Kind)
		}
		t.Run(row.Kind, func(t *testing.T) { checkDiskPrincipal(t, row.Kind) })
	}
	t.Run("github-actions token file", func(t *testing.T) { checkDiskPrincipal(t, "workflow-token-file") })
	t.Run("sign-in", func(t *testing.T) { checkDiskPrincipal(t, "sign-in") })
}

func checkDiskPrincipal(t *testing.T, kind string) {
	t.Helper()
	broker, trades := cacheAuditBroker(t, nil)
	env := sessionPodEnv(t, broker)
	env["HOME"], env["XDG_RUNTIME_DIR"] = t.TempDir(), privateRuntimeFixture(t)
	env[IdentityVar] = kind
	var change func()
	switch kind {
	case IdentityKubernetes, IdentityOIDC:
		change = func() { writeProjected(t, env[MachineTokenFileVar], "fixture.projected.replaced") }
	case IdentityMetadata:
		var replaced atomic.Bool
		server := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
			account := "first@example.iam.gserviceaccount.com"
			if replaced.Load() {
				account = "next@example.iam.gserviceaccount.com"
			}
			w.Header().Set("Metadata-Flavor", "Google")
			switch r.URL.Path {
			case "/computeMetadata/v1/instance/service-accounts/default/email":
				_, _ = io.WriteString(w, account)
			case "/computeMetadata/v1/instance/service-accounts/default/identity":
				claims, _ := json.Marshal(map[string]string{"email": account})
				_, _ = io.WriteString(w, "e30."+base64.RawURLEncoding.EncodeToString(claims)+".c2ln")
			default:
				http.NotFound(w, r)
			}
		})
		env[googleidentity.MetadataHostVar] = strings.TrimPrefix(server, "http://")
		t.Setenv(googleidentity.MetadataHostVar, env[googleidentity.MetadataHostVar])
		env[MachineAudienceVar] = "https://fixture-audience.example"
		change = func() { replaced.Store(true) }
	case IdentityPool:
		env[PoolAudienceVar], env[PoolAccountVar], env[MachineAudienceVar] = "fixture-pool", "fleet@example.iam.gserviceaccount.com", "fixture-audience"
		stubPoolPrincipalEndpoints(t)
		change = func() { writeProjected(t, env[MachineTokenFileVar], "fixture.federation.replaced") }
	case IdentityGitHubActions:
		const first = "https://first-audience.example"
		actions := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"value": "fixture." + r.URL.Query().Get("audience") + ".assertion"})
		})
		env[ActionsIDTokenRequestURLVar], env[ActionsIDTokenRequestTokenVar], env[MachineAudienceVar] = actions, "fixture-actions-request", first
		change = func() { env[MachineAudienceVar] = "https://next-audience.example" }
	case "workflow-token-file":
		env[IdentityVar] = IdentityGitHubActions
		change = func() { writeProjected(t, env[MachineTokenFileVar], "fixture.workflow.replaced") }
	case IdentityDeviceLogin:
		device := sessionDeviceEnv(t, broker, testKey(t))
		env[DeviceLoginFileVar] = device[DeviceLoginFileVar]
		change = func() {
			editDevicePrincipalFixture(t, env[DeviceLoginFileVar], "credential_id", "another-fixture-login")
		}
	case IdentityPane:
		env[PaneRegistrarVar] = "fixture-first-registrar"
		change = func() { env[PaneRegistrarVar] = "fixture-next-registrar" }
	case "sign-in":
		rig := newSignInRig(t, nil)
		first, second := rig.signIn(t, "first@example.com"), rig.signIn(t, "second@example.com")
		secret := filepath.Join(t.TempDir(), "issuer-secret")
		writeTradeFixture(t, secret, []byte(rig.flow.ClientSecret))
		env[IdentityVar], env[SignInDirVar], env[PersonVar] = IdentityKubernetes, rig.store.Dir, first.Person
		env[SignInIssuerVar], env[SignInClientIDVar], env[SignInClientSecretFileVar] = rig.flow.Issuer, rig.flow.ClientID, secret
		change = func() { env[PersonVar] = second.Person }
	default:
		t.Fatalf("no disk principal case for %s", kind)
	}
	cfg := SessionCredentialConfig{Origin: "https://example.test", Session: sessionTradeName, Getenv: getenvOf(env)}
	initial := cacheAuditRequest(t, cfg)
	entry := onlySessionEntry(t, env["XDG_RUNTIME_DIR"])
	if kind == IdentityKubernetes || kind == IdentityOIDC {
		env[MachineAudienceVar] = "https://unused-by-the-projected-route.example"
	}
	if next := cacheAuditRequest(t, cfg); next != initial || len(trades) != 1 {
		t.Errorf("equivalent inputs made %d trades or changed the token, want one trade and a cache hit", len(trades))
	}
	change()
	if next := cacheAuditRequest(t, cfg); next == initial || len(trades) != 2 {
		t.Errorf("after changing the principal, got %d trades and reused the initial token: %t, want two trades and a new token", len(trades), next == initial)
	}
	var count int
	for _, name := range directoryNames(t, filepath.Dir(entry)) {
		if len(name) == 64 {
			count++
		}
	}
	if count != 2 {
		t.Errorf("cache holds %d entries after two principals, want two", count)
	}
}

func stubPoolPrincipalEndpoints(t *testing.T) {
	t.Helper()
	endpoint := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/token" {
			_, _ = io.WriteString(w, `{"access_token":"fixture-federated"}`)
		} else {
			_, _ = io.WriteString(w, `{"token":"fixture.federated.subject"}`)
		}
	})
	peer, err := url.Parse(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	base, previous := ownTransport(t), clientTransport.Load()
	SetTransport(roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "sts.googleapis.com" || r.URL.Host == "iamcredentials.googleapis.com" {
			r = r.Clone(r.Context())
			r.URL.Scheme, r.URL.Host = peer.Scheme, peer.Host
		}
		return base.RoundTrip(r)
	}))
	t.Cleanup(func() { clientTransport.Store(previous) })
}

func TestDeviceLoginWithAnotherBrokerCannotReadTheSessionCache(t *testing.T) {
	t.Parallel()
	requireSessionCacheOS(t)
	broker, trades := cacheAuditBroker(t, nil)
	env := sessionDeviceEnv(t, broker, testKey(t))
	env["XDG_RUNTIME_DIR"] = privateRuntimeFixture(t)
	cfg := SessionCredentialConfig{Origin: "https://example.test", Session: sessionTradeName, Getenv: getenvOf(env)}
	cacheAuditRequest(t, cfg)
	onlySessionEntry(t, env["XDG_RUNTIME_DIR"])
	editDevicePrincipalFixture(t, env[DeviceLoginFileVar], "broker", "https://another-broker.example")
	for _, useDisk := range []bool{true, false} {
		if !useDisk {
			delete(env, "XDG_RUNTIME_DIR")
		}
		credential, err := NewSessionCredential(cfg)
		if err != nil {
			t.Fatal(err)
		}
		sent := 0
		base := roundtrip.Func(func(*http.Request) (*http.Response, error) {
			sent++
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		})
		if _, err := credentialCall(t.Context(), credential.Transport(base), cfg.Origin); err == nil || sent != 0 || len(trades) != 1 {
			t.Errorf("disk enabled: %t; foreign login gave an error (%t), %d sends and %d new trades, want an error and no sends or trades", useDisk, err != nil, sent, len(trades)-1)
		}
	}
}

func editDevicePrincipalFixture(t *testing.T, path, field, value string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("read device login fixture")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields[field] == nil {
		t.Fatal("decode device login fixture with the changed field")
	}
	fields[field], _ = json.Marshal(value)
	raw, err = json.Marshal(fields)
	if err != nil {
		t.Fatal("encode device login fixture")
	}
	writeTradeFixture(t, path, raw)
}
