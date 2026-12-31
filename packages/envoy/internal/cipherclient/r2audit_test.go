//go:build linux

package cipherclient

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/googleidentity"
)

// Not parallel: sets the process-wide device trade attempt budget.
func TestR2AuditCacheLockWaitKeepsTheAttemptBudget(t *testing.T) {
	const budget = 100 * time.Millisecond
	previous := deviceLoginAttempt
	deviceLoginAttempt = budget
	t.Cleanup(func() { deviceLoginAttempt = previous })
	broker, trades := cacheAuditBroker(t, nil)
	path := filepath.Join(t.TempDir(), "device-login.json")
	now := time.Now()
	writeDeviceLoginSpendFile(t, path, testKey(t), deviceLoginCorpusFields{
		CredentialID: "fixture-login", RefreshToken: "fixture-refresh", Broker: broker,
		ExpiresAt: now.Add(time.Hour), AccessToken: "fixture-access", AccessExpiresAt: now.Add(time.Hour),
	})
	cfg := cacheAuditConfig(t, map[string]string{IdentityVar: IdentityDeviceLogin, BrokerURLVar: broker, DeviceLoginFileVar: path})
	cacheAuditRequest(t, cfg)
	if len(trades) != 1 {
		t.Fatalf("setup made %d trades, want 1", len(trades))
	}
	entry := onlySessionEntry(t, cfg.Getenv("XDG_RUNTIME_DIR"))
	if err := os.Remove(entry); err != nil {
		t.Fatalf("remove the cache entry so the next request must trade: %v", err)
	}
	other, err := os.OpenFile(entry+".lock", os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open the cache lock: %v", err)
	}
	defer other.Close()
	if err := unix.Flock(int(other.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatalf("hold the cache lock as a stopped process would: %v", err)
	}
	c, err := NewSessionCredential(cfg)
	if err != nil {
		t.Fatal("construct session credential")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	watchdog := time.AfterFunc(20*budget, cancel)
	defer watchdog.Stop()
	started := time.Now()
	status, err := credentialCall(ctx, c.Transport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	})), cfg.Origin+"/service")
	elapsed := time.Since(started)
	t.Logf("held cache lock: request returned status %d after %s on a %s device attempt; DeadlineExceeded=%t Canceled=%t trades=%d",
		status, elapsed, budget, errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled), len(trades))
	if status != 0 || !errors.Is(err, context.DeadlineExceeded) || elapsed > 8*budget {
		t.Errorf("FAULT F1: with another holder on the session cache lock, the request returned after %s (budget %s, watchdog %s), DeadlineExceeded=%t",
			elapsed, budget, 20*budget, errors.Is(err, context.DeadlineExceeded))
	}
	if err := unix.Flock(int(other.Fd()), unix.LOCK_UN); err != nil {
		t.Fatalf("release the cache lock: %v", err)
	}
	started = time.Now()
	status, err = credentialCall(t.Context(), c.Transport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	})), cfg.Origin+"/service")
	t.Logf("CONTROL released lock: status %d after %s, error %t, trades=%d", status, time.Since(started), err != nil, len(trades))
	if err != nil || status != 200 || len(trades) != 2 {
		t.Errorf("CONTROL: after the other holder released the lock, status %d, error %t, %d trades; want 200, no error, 2 trades", status, err != nil, len(trades))
	}
}

// Not parallel: sets the process-wide metadata host.
func TestR2AuditHeldTokenSurvivesAnIdentityReadFailure(t *testing.T) {
	var brokerDown, metadataDown atomic.Bool
	var brokerCalls, metadataCalls atomic.Int64
	broker := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != TokenPath {
			http.NotFound(w, r)
			return
		}
		brokerCalls.Add(1)
		if brokerDown.Load() {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		claims, _ := json.Marshal(map[string]string{"jti": strconv.FormatInt(time.Now().UnixNano(), 10)})
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "eyJhbGciOiJFUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(claims) + ".c2ln",
			"token_type":   "DPoP", "expires_in": 8,
		})
	})
	const account = "first@example.iam.gserviceaccount.com"
	metadata := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		metadataCalls.Add(1)
		w.Header().Set("Metadata-Flavor", "Google")
		if metadataDown.Load() {
			http.Error(w, "metadata unavailable", http.StatusInternalServerError)
			return
		}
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
	host := strings.TrimPrefix(metadata, "http://")
	t.Setenv(googleidentity.MetadataHostVar, host)
	env := map[string]string{
		BrokerURLVar: broker, IdentityVar: IdentityMetadata, MachineAudienceVar: "https://fixture-audience.example",
		googleidentity.MetadataHostVar: host, SignInDirVar: t.TempDir(), "HOME": t.TempDir(),
	}
	cfg := SessionCredentialConfig{Origin: "https://example.test", Session: "r2audit-session", Getenv: getenvOf(env)}
	c, err := NewSessionCredential(cfg)
	if err != nil {
		t.Fatalf("construct session credential: %v", err)
	}
	var seen string
	transport := c.Transport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		seen = r.Header.Get("Authorization")
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	}))
	call := func() (int, error) {
		seen = ""
		return credentialCall(t.Context(), transport, cfg.Origin+"/service")
	}
	status, err := call()
	first := seen
	if err != nil || status != 200 || !strings.HasPrefix(first, "DPoP ") || brokerCalls.Load() != 1 {
		t.Fatalf("setup: status %d, error %v, %d broker calls", status, err, brokerCalls.Load())
	}
	time.Sleep(4500 * time.Millisecond)

	brokerDown.Store(true)
	status, err = call()
	t.Logf("CONTROL broker 503, metadata up: status %d, error %v, same token %t, broker calls %d", status, err, seen == first, brokerCalls.Load())
	if err != nil || status != 200 || seen != first || brokerCalls.Load() < 2 {
		t.Errorf("CONTROL: with the broker down and the held token live, status %d, error %t, same token %t, %d broker calls; want 200 with the held token after one failed trade",
			status, err != nil, seen == first, brokerCalls.Load())
	}

	brokerDown.Store(false)
	metadataDown.Store(true)
	beforeMetadata, beforeBroker := metadataCalls.Load(), brokerCalls.Load()
	status, err = call()
	t.Logf("metadata 500, broker up: status %d, error %v, same token %t, metadata calls %d, broker calls %d",
		status, err, seen == first, metadataCalls.Load()-beforeMetadata, brokerCalls.Load()-beforeBroker)
	if err != nil || status != 200 || seen != first {
		t.Errorf("FAULT F2: with the metadata server failing once and the held token live, status %d, error %t, same token %t; want 200 with the held token",
			status, err != nil, seen == first)
	}
}
