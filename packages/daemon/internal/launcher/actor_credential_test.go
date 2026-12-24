package launcher

import (
	"context"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestColdLauncherRenewsWithoutReusingStartToken(t *testing.T) {
	volume := t.TempDir()
	dir := filepath.Join(volume, ".legion", "keys", "launcher")
	if _, err := actorLauncherKey(dir); err != nil {
		t.Fatal(err)
	}
	const uid = "fixture-actor"
	state := actorLauncherBinding{ActorUID: uid, TokenHash: tokenHash("the old token"), BindingID: "binding-7", Owner: "legion-fixture", Generation: 7}
	if err := saveActorLauncherBinding(dir, state); err != nil {
		t.Fatal(err)
	}
	var renewals atomic.Int32
	cipher := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/oauth/exchange/actor-bindings/binding-7/renew" || r.Header.Get("DPoP") == "" {
			t.Error("cold launcher did not use proof-bound binding renewal")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		renewals.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"test-renewed-token","token_type":"DPoP","expires_in":120,"binding_id":"binding-7","owner":"legion-fixture","binding_generation":7}`))
	}))
	defer cipher.Close()
	t.Setenv(cipherclient.BrokerURLVar, cipher.URL)
	// The worker listener genuinely cannot be reached. Renewal needs neither
	// another start token nor another registration connection.
	tls := httptest.NewTLSServer(http.NotFoundHandler())
	defer tls.Close()
	ca := filepath.Join(t.TempDir(), "worker-ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tls.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LEGION_WORKER_STREAM_CA_FILE", ca)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if _, err := openActorLauncher(ctx, Config{Actor: true, Workspace: volume, PodUID: uid, Connect: "wss://127.0.0.1:1/stream"}); err != nil {
		t.Fatal(err)
	}
	if n := renewals.Load(); n != 1 {
		t.Fatalf("proof-bound renewals = %d, want 1", n)
	}
}

func TestBootstrapAttemptDoesNotReuseTokenAfterLostReply(t *testing.T) {
	volume := t.TempDir()
	file := filepath.Join(volume, ".legion", "start-token")
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	tried := strings.Repeat("A", 43)
	if err := os.WriteFile(file, []byte(tried+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := waitActorStartToken(ctx, volume, tokenHash(tried)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a previously submitted start token became eligible: %v", err)
	}
	fresh := strings.Repeat("B", 42) + "A"
	if err := os.WriteFile(file, []byte(fresh+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if want, err := waitActorStartToken(t.Context(), volume, tokenHash(tried)); err != nil || want != fresh {
		t.Fatalf("the replacement token was not accepted: %v", err)
	}
}

func TestActorRoleCannotEnrollAsLauncher(t *testing.T) {
	if _, err := actorRoleKeyDir(t.TempDir(), "launcher"); err == nil {
		t.Fatal("role credential setup accepted the launcher key directory")
	}
	m := &manager{role: "reviewer", actor: &actorControl{}, cfg: Config{Workspace: t.TempDir()}}
	if _, _, err := m.installActorRole(t.Context(), shimwire.LauncherStart{Generation: 1}, t.TempDir(), nil); err == nil {
		t.Fatal("a role without its own binding reached start")
	}
}

func TestActorCannotEnableDiagnosticsFromItsEnvironment(t *testing.T) {
	t.Setenv("LEGION_ACTOR_STORE_DIAGNOSTICS", "true")
	m := &manager{actor: &actorControl{}, cfg: Config{Actor: true, actorClient: &actorLauncherClient{}}}
	check := m.actorStoreCheck(t.Context(), false, shimwire.ActorStoreCheck{ID: "check", Launcher: true})
	rebind := m.actorRoleRebind(t.Context(), false, shimwire.ActorRoleRebind{ID: "rebind"})
	if check.Error != "actor store diagnostics are disabled" || rebind.Error != "actor store diagnostics are disabled" {
		t.Fatalf("a production actor accepted its own enable marker: %+v %+v", check, rebind)
	}
}
