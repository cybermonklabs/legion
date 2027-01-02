package cipherclient

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/roundtrip"
)

// Not parallel: the credential uses the shared HTTP client transport.
func TestHeldTokenDuringLauncherEnrollment(t *testing.T) {
	const (
		origin   = "https://example.test"
		audience = "https://broker.example"
		account  = "fixture-box@example.iam.gserviceaccount.com"
		wait     = 3 * time.Second
	)
	issuer := oidctest.New(t)
	assertion := issuer.Mint(t, issuer.PublishKey(t, "metadata-key"), map[string]any{
		"iss": issuer.URL(), "sub": account, "email": account, "email_verified": true, "aud": audience,
		"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(),
	})
	var changedAccount atomic.Bool
	metadata := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Metadata-Flavor") != "Google" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Metadata-Flavor", "Google")
		switch r.URL.Path {
		case "/computeMetadata/v1/instance/service-accounts/default/email":
			if changedAccount.Load() {
				_, _ = io.WriteString(w, "replacement@example.iam.gserviceaccount.com")
			} else {
				_, _ = io.WriteString(w, account)
			}
		case "/computeMetadata/v1/instance/service-accounts/default/identity":
			if r.URL.Query().Get("audience") != audience || r.URL.Query().Get("format") != "full" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = io.WriteString(w, assertion)
		default:
			http.NotFound(w, r)
		}
	})
	broker, trades := cacheAuditBroker(t, nil)
	dir, key := t.TempDir(), testKey(t)
	roleKey := filepath.Join(dir, RoleKeyFile)
	enrollment := filepath.Join(dir, "enrollment")
	writeRoleKey(t, dir, key)
	writeTradeFixture(t, enrollment, []byte("fixture-enrollment\n"))
	env := map[string]string{
		BrokerURLVar: broker, IdentityVar: "metadata", MachineAudienceVar: audience,
		googleidentity.MetadataHostVar: strings.TrimPrefix(metadata, "http://"),
		KeyDirVar:                      dir, EnrollWaitVar: wait.String(), SignInDirVar: t.TempDir(),
	}
	credential, err := NewSessionCredential(SessionCredentialConfig{Origin: origin, Session: sessionTradeName, Getenv: getenvOf(env)})
	if err != nil {
		t.Fatal("construct session credential")
	}
	var sent []string
	transport := credential.Transport(roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		sent = append(sent, r.Header.Get("Authorization"))
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	}))
	request := func(ctx context.Context) (int, error) { return credentialCall(ctx, transport, origin+"/service") }
	if status, err := request(t.Context()); err != nil || status != http.StatusOK || len(sent) != 1 || sent[0] == "" || len(trades) != 1 {
		t.Fatalf("initial request returned status %d with error %t, %d sends and %d trades, want one signed request and trade", status, err != nil, len(sent), len(trades))
	}
	if (<-trades).thumbprint != keyThumbprint(t, key) {
		t.Fatal("the initial trade did not prove the enrolled role key")
	}
	remove := func(path string) {
		t.Helper()
		if err := os.Remove(path); err != nil {
			t.Fatal("remove launcher enrollment fixture file")
		}
	}
	checkFresh := func(t *testing.T) {
		t.Helper()
		before := len(sent)
		started := time.Now()
		status, err := request(t.Context())
		if elapsed := time.Since(started); elapsed >= time.Second || err != nil || status != http.StatusOK {
			t.Errorf("fresh request returned status %d with error %t after %v, want a signed 200 in under one second", status, err != nil, elapsed)
		}
		if len(sent) != before+1 || sent[before] != sent[0] || len(trades) != 0 {
			t.Errorf("fresh request made %d sends and %d trades, want one send with the held token and no trade", len(sent)-before, len(trades))
		}
	}
	writeTradeFixture(t, filepath.Join(dir, "enrollment.pending"), []byte("pending\n"))
	remove(roleKey)
	t.Run("missing role key", checkFresh)
	writeRoleKey(t, dir, key)
	remove(enrollment)
	t.Run("missing enrollment", checkFresh)

	t.Run("expired held token", func(t *testing.T) {
		client := credential.client.Client
		now := client.now
		client.now = func() time.Time { return now().Add(2 * time.Hour) }
		defer func() { client.now = now }()
		before := len(sent)
		started := time.Now()
		_, err := request(t.Context())
		if elapsed := time.Since(started); elapsed < wait || err == nil || len(sent) != before || len(trades) != 0 {
			t.Errorf("expired request made %d sends and %d trades with error %t after %v, want a refusal after the enrollment wait", len(sent)-before, len(trades), err != nil, elapsed)
		}
	})
	checkRefused := func(t *testing.T) {
		held := credential.held.token
		renewsAt := held.renewsAt
		held.renewsAt = time.Time{}
		defer func() { held.renewsAt = renewsAt }()
		t.Helper()
		before := len(sent)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := request(ctx); err == nil || len(sent) != before || len(trades) != 0 {
			t.Errorf("request made %d sends and %d trades with error %t, want a refusal", len(sent)-before, len(trades), err != nil)
		}
	}
	changedAccount.Store(true)
	t.Run("fresh token after metadata account changes", checkFresh)
	t.Run("changed metadata account", checkRefused)
	changedAccount.Store(false)
	remove(roleKey)
	if err := os.Mkdir(enrollment, 0700); err != nil {
		t.Fatal("plant an unreadable enrollment fixture")
	}
	t.Run("fresh token with unreadable enrollment", checkFresh)
	t.Run("unreadable enrollment", checkRefused)
}
