package cipherclient

import (
	"bytes"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/dpopproof/dpopprooftest"
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

// Not parallel: the credential uses the shared HTTP client transport.
func TestSessionCacheAuditRotatingMachineIdentity(t *testing.T) {
	requireSessionCacheOS(t)
	for _, kind := range []string{"projected", "pane", "enrolled"} {
		t.Run(kind, func(t *testing.T) {
			broker, trades := cacheAuditBroker(t, nil)
			env := sessionPodEnv(t, broker)
			env[KeyDirVar] = t.TempDir()
			first := testKey(t)
			writeRoleKey(t, env[KeyDirVar], first)
			switch kind {
			case "pane":
				env[IdentityVar], env[PaneRegistrarVar] = "pane", "account:system:serviceaccount:example-ns:legion-daemon"
			case "enrolled":
				const account, audience = "fixture-box@example.iam.gserviceaccount.com", "https://broker.example"
				env[IdentityVar], env[MachineAudienceVar] = "metadata", audience
				issuer := oidctest.New(t)
				token := issuer.Mint(t, issuer.PublishKey(t, "metadata-key"), map[string]any{
					"iss": issuer.URL(), "sub": account, "email": account, "email_verified": true, "aud": audience,
					"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(),
				})
				metadata := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
					if r.Header.Get("Metadata-Flavor") != "Google" {
						http.Error(w, "no Metadata-Flavor header", http.StatusForbidden)
						return
					}
					w.Header().Set("Metadata-Flavor", "Google")
					switch r.URL.Path {
					case "/computeMetadata/v1/instance/service-accounts/default/email":
						_, _ = io.WriteString(w, account)
					case "/computeMetadata/v1/instance/service-accounts/default/identity":
						if r.URL.Query().Get("audience") != audience || r.URL.Query().Get("format") != "full" {
							http.Error(w, "invalid identity request", http.StatusBadRequest)
							return
						}
						_, _ = io.WriteString(w, token)
					default:
						http.NotFound(w, r)
					}
				})
				env[googleidentity.MetadataHostVar] = strings.TrimPrefix(metadata, "http://")
				writeTradeFixture(t, filepath.Join(env[KeyDirVar], "enrollment"), []byte("fixture-enrollment\n"))
			}
			cfg := cacheAuditConfig(t, env)
			before := cacheAuditRequest(t, cfg)
			oldTrade := <-trades
			if before != cacheAuditRequest(t, cfg) || len(trades) != 0 {
				t.Fatal("an unchanged identity did not reuse the cached token")
			}
			wantKey := first
			if kind == "projected" {
				writeTradeFixture(t, env[MachineTokenFileVar], []byte("fixture.other.projected\n"))
			} else {
				wantKey = testKey(t)
				writeRoleKey(t, env[KeyDirVar], wantKey)
			}
			after := cacheAuditRequest(t, cfg)
			if before == after || len(trades) != 1 {
				t.Fatalf("identity file replacement produced %d new trades, want one and a new token", len(trades))
			}
			newTrade := <-trades
			if newTrade.thumbprint != keyThumbprint(t, wantKey) || kind == "projected" && (newTrade.subject != "fixture.other.projected" || newTrade.subject == oldTrade.subject) {
				t.Error("the replacement trade did not use the new identity and expected key")
			}
		})
	}
}

//nolint:paralleltest // the sign-in fixture uses HTTPClient.
func TestSessionCacheAuditSignInPassOverChangesPrincipal(t *testing.T) {
	requireSessionCacheOS(t)
	rig := newSignInRig(t, nil)
	rig.signIn(t, sessionTradePerson)
	broker, trades := cacheAuditBroker(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/enrollments/self" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"code":"ENROLLMENT_NOT_LIVE","error":"enrollment is not live"}`)
	}))
	env := sessionPodEnv(t, broker)
	env[SignInDirVar], env["HOME"] = rig.store.Dir, t.TempDir()
	env[SignInIssuerVar] = rig.flow.Issuer
	env[KeyDirVar] = t.TempDir()
	writeRoleKey(t, env[KeyDirVar], testKey(t))
	cfg := cacheAuditConfig(t, env)
	before := cacheAuditRequest(t, cfg)
	if len(trades) != 1 || (<-trades).kind != "urn:envoy:params:oauth:token-type:kubernetes-service-account" {
		t.Fatal("unrenewable sign-in did not trade as the machine")
	}
	secretFile := filepath.Join(t.TempDir(), "client-secret")
	writeTradeFixture(t, secretFile, []byte(rig.flow.ClientSecret+"\n"))
	configPath := filepath.Join(env["HOME"], ".config", "agent-secrets", "config")
	if err := os.MkdirAll(filepath.Dir(configPath), 0700); err != nil {
		t.Fatal("create sign-in settings directory")
	}
	writeTradeFixture(t, configPath, []byte(SignInClientIDVar+"="+rig.flow.ClientID+"\n"+SignInClientSecretFileVar+"="+secretFile+"\n"))
	if after := cacheAuditRequest(t, cfg); after == before || len(trades) != 1 {
		t.Fatalf("renewable sign-in produced %d new trades, want one and a new token", len(trades))
	}
	if trade := <-trades; trade.kind != "urn:envoy:params:oauth:token-type:person-google-identity" || trade.actor == "" {
		t.Error("renewable sign-in did not trade the person with the machine actor")
	}
}

//nolint:paralleltest // the cache fixture uses HTTPClient.
func TestSessionCacheAuditRejectsInconsistentAndOversizeEntries(t *testing.T) {
	requireSessionCacheOS(t)
	for _, name := range []string{"bound key", "trade session", "scope", "over limit"} {
		t.Run(name, func(t *testing.T) {
			broker, trades := cacheAuditBroker(t, nil)
			cfg := cacheAuditConfig(t, sessionPodEnv(t, broker))
			cfg.Read = true
			original := cacheAuditRequest(t, cfg)
			path := onlySessionEntry(t, cfg.Getenv("XDG_RUNTIME_DIR"))
			var entry sessionCacheEntry
			if err := json.Unmarshal(readCredentialFixture(t, path), &entry); err != nil {
				t.Fatal("decode seeded cache entry")
			}
			padding := 0
			switch name {
			case "bound key":
				var err error
				entry.Key, err = x509.MarshalPKCS8PrivateKey(testKey(t))
				if err != nil {
					t.Fatal("encode replacement proof key")
				}
			case "trade session":
				entry.TradeSession = "other-session"
			case "scope":
				entry.Token.Scope = "write"
			case "over limit":
				padding = 2 << 20
			}
			data, err := json.Marshal(entry)
			if err != nil {
				t.Fatal("encode changed cache entry")
			}
			writeTradeFixture(t, path, append(data, strings.Repeat(" ", padding)...))
			if latest := cacheAuditRequest(t, cfg); latest == original || len(trades) != 2 {
				t.Errorf("cache made %d trades after replacing the cached %s, want two and a fresh token", len(trades), name)
			}
		})
	}
}

//nolint:paralleltest // the cache fixture uses HTTPClient.
func TestSessionCacheAuditReclaimsInterruptedAndDeadEntries(t *testing.T) {
	requireSessionCacheOS(t)
	broker, _ := cacheAuditBroker(t, nil)
	cfg := cacheAuditConfig(t, sessionPodEnv(t, broker))
	cacheAuditRequest(t, cfg)
	path := onlySessionEntry(t, cfg.Getenv("XDG_RUNTIME_DIR"))
	var entry sessionCacheEntry
	if err := json.Unmarshal(readCredentialFixture(t, path), &entry); err != nil {
		t.Fatal("decode seeded cache entry")
	}
	stale := time.Now().Add(-time.Hour)
	entry.Token.RenewsAt, entry.Token.Expiry = stale, stale
	writeCacheAuditEntry(t, path, entry)
	temporary := filepath.Join(filepath.Dir(path), strings.Repeat("ab", 32)+".tmp")
	writeTradeFixture(t, temporary, []byte("incomplete"))
	if err := os.Chtimes(temporary, stale, stale); err != nil {
		t.Fatal("age the interrupted write")
	}
	if err := os.Chtimes(filepath.Join(filepath.Dir(path), ".sweep.lock"), stale, stale); err != nil && !os.IsNotExist(err) {
		t.Fatal("make the next reclamation pass due")
	}
	cfg.Session = "another-session"
	cacheAuditRequest(t, cfg)
	for _, name := range []string{path, temporary} {
		if _, err := os.Stat(name); !os.IsNotExist(err) {
			t.Error("an expired entry or interrupted write was left in the cache")
		}
	}
}

//nolint:paralleltest // the cache fixture uses HTTPClient.
func TestSessionCacheAuditReportsRenameFailureWithoutPaths(t *testing.T) {
	requireSessionCacheOS(t)
	broker, trades := cacheAuditBroker(t, nil)
	cfg := cacheAuditConfig(t, sessionPodEnv(t, broker))
	var logged bytes.Buffer
	cfg.Log = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	cacheAuditRequest(t, cfg)
	path := onlySessionEntry(t, cfg.Getenv("XDG_RUNTIME_DIR"))
	if err := os.Remove(path); err != nil {
		t.Fatal("remove the seeded cache entry")
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal("place a directory at the rename destination")
	}
	logged.Reset()
	cacheAuditRequest(t, cfg)
	if len(trades) != 2 || !strings.Contains(strings.ToLower(logged.String()), "rename") {
		t.Error("a failed cache rename did not log its operation while letting the trade succeed")
	}
	if strings.Contains(logged.String(), cfg.Getenv("XDG_RUNTIME_DIR")) {
		t.Error("cache failure log disclosed its runtime path")
	}
}

//nolint:paralleltest // the cache fixture uses HTTPClient.
func TestSessionCacheAuditFailedUnlinkCannotResurrectRefusedToken(t *testing.T) {
	requireSessionCacheOS(t)
	broker, trades := cacheAuditBroker(t, nil)
	cfg := cacheAuditConfig(t, sessionPodEnv(t, broker))
	var logged bytes.Buffer
	cfg.Log = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	rejected := cacheAuditRequest(t, cfg)
	path := onlySessionEntry(t, cfg.Getenv("XDG_RUNTIME_DIR"))
	dir := filepath.Dir(path)
	probe := filepath.Join(dir, "unlink-probe")
	writeTradeFixture(t, probe, []byte("probe"))
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal("make the cache directory read-only")
	}
	t.Cleanup(func() {
		if err := os.Chmod(dir, 0700); err != nil {
			t.Error("restore cache directory permissions")
		}
	})
	if err := os.Remove(probe); !os.IsPermission(err) {
		t.Skip("the filesystem did not refuse unlink in a read-only directory")
	}
	c, err := NewSessionCredential(cfg)
	if err != nil {
		t.Fatal("construct session credential")
	}
	rt := c.Transport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		_ = r.Body.Close()
		if r.Header.Get("Authorization") != rejected {
			t.Error("the refusing service did not receive the seeded cached token")
		}
		return &http.Response{
			StatusCode: 401, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"code":"BROKER_TOKEN_NOT_ACTIVE"}`)),
		}, nil
	}))
	r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, cfg.Origin, io.NopCloser(strings.NewReader("single send")))
	if err != nil {
		t.Fatal("construct single-send request")
	}
	if resp, err := rt.RoundTrip(r); err != nil || resp.StatusCode != 401 {
		t.Fatal("the origin did not return its original refusal")
	} else {
		_ = resp.Body.Close()
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("the valid cache fixture did not survive the failed unlink")
	}
	if fresh := cacheAuditRequest(t, cfg); fresh == rejected || len(trades) != 2 {
		t.Errorf("another credential made %d trades in total after unlink failed, want two and a fresh token", len(trades))
	}
	if !strings.Contains(strings.ToLower(logged.String()), "remove") || strings.Contains(logged.String(), dir) {
		t.Error("the cache did not log its failed remove without exposing the path")
	}
}

//nolint:paralleltest // the cache fixture uses HTTPClient.
func TestSessionCacheAuditPersistsNoUpstreamSettings(t *testing.T) {
	requireSessionCacheOS(t)
	broker, _ := cacheAuditBroker(t, nil)
	const upstream = "planted-upstream-cache-probe"
	const userinfo = "planted-userinfo-cache-probe"
	env := sessionPodEnv(t, strings.Replace(broker, "://", "://"+userinfo+":synthetic@", 1))
	env[ActionsIDTokenRequestTokenVar] = upstream
	cfg := cacheAuditConfig(t, env)
	cacheAuditRequest(t, cfg)
	path := onlySessionEntry(t, cfg.Getenv("XDG_RUNTIME_DIR"))
	for _, name := range directoryNames(t, filepath.Dir(path)) {
		data := readCredentialFixture(t, filepath.Join(filepath.Dir(path), name))
		for _, marker := range []string{upstream, userinfo} {
			if strings.Contains(name, marker) || bytes.Contains(data, []byte(marker)) {
				t.Error("cache filename or contents contained an upstream credential marker")
			}
		}
	}
}

func cacheAuditConfig(t *testing.T, env map[string]string) SessionCredentialConfig {
	t.Helper()
	env["XDG_RUNTIME_DIR"] = privateRuntimeFixture(t)
	return SessionCredentialConfig{Origin: "https://example.test", Session: "cache-audit-session", Getenv: getenvOf(env)}
}

func cacheAuditRequest(t *testing.T, cfg SessionCredentialConfig) string {
	t.Helper()
	credential, err := NewSessionCredential(cfg)
	if err != nil {
		t.Fatal("construct session credential")
	}
	var seen string
	base := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		seen = r.Header.Get("Authorization")
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	})
	if status, err := credentialCall(t.Context(), credential.Transport(base), cfg.Origin+"/service"); err != nil || status != 200 || !strings.HasPrefix(seen, "DPoP ") {
		t.Fatalf("credential request returned status %d with error %t, want a signed 200", status, err != nil)
	}
	return seen
}

func writeCacheAuditEntry(t *testing.T, path string, entry sessionCacheEntry) {
	t.Helper()
	data, err := json.Marshal(entry)
	if err != nil {
		t.Fatal("encode changed cache entry")
	}
	writeTradeFixture(t, path, data)
}

type cacheAuditTrade struct {
	kind, subject, actor, thumbprint string
}

func cacheAuditBroker(t *testing.T, other http.Handler) (string, chan cacheAuditTrade) {
	t.Helper()
	trades := make(chan cacheAuditTrade, 16)
	return newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != TokenPath {
			if other == nil {
				http.NotFound(w, r)
			} else {
				other.ServeHTTP(w, r)
			}
			return
		}
		proofHeader := r.Header.Get("DPoP-Holder")
		if proofHeader == "" {
			proofHeader = r.Header.Get("DPoP")
		}
		why, signer := dpopprooftest.TradeRefusal(proofHeader, "http://"+r.Host+TokenPath)
		if r.ParseForm() != nil || why != "" || signer == nil {
			http.Error(w, "invalid test exchange", http.StatusBadRequest)
			return
		}
		thumbprint, err := proof.Thumbprint(signer)
		if err != nil {
			http.Error(w, "invalid test proof", http.StatusBadRequest)
			return
		}
		form := r.PostForm
		n := len(trades)
		answer := mintedToken(n + 1)
		answer["scope"] = form.Get("scope")
		claims, _ := json.Marshal(map[string]any{
			"cnf": map[string]string{"jkt": thumbprint}, "session": form.Get("session"), "scope": form.Get("scope"),
			"jti": strconv.Itoa(n) + "-" + strconv.FormatInt(time.Now().UnixNano(), 10),
		})
		answer["access_token"] = "eyJhbGciOiJFUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(claims) + ".c2ln"
		trades <- cacheAuditTrade{form.Get("subject_token_type"), form.Get("subject_token"), form.Get("actor_token"), thumbprint}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	}), trades
}
