package actors

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestLauncherRegistrationRefusesReplayAndEndsExactGeneration(t *testing.T) {
	r := newSuspendRig(t, true, false, true, nil)
	const generation = 1
	var registered, ended, cleared int
	var live bool
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer registrar-fixture" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var binding cipherclient.ActorRegistration
		if err := json.NewDecoder(r.Body).Decode(&binding); err != nil || binding.Kind != "launcher" || binding.Generation != generation {
			t.Errorf("invalid launcher binder request: %+v, %v", binding, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/end") {
			ended++
			live = false
			w.WriteHeader(http.StatusNoContent)
			return
		}
		registered++
		live = true
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cipherclient.ActorRegistrationResult{ID: "launcher-tested", Owner: "legion-" + r.initial.Key.Project, Registrar: "fixture",
			ActorUID: binding.ActorUID, Generation: binding.Generation, Thumbprint: binding.Thumbprint, Kind: binding.Kind})
	}))
	defer s.Close()
	path := filepath.Join(t.TempDir(), "service-token")
	if err := os.WriteFile(path, []byte("registrar-fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	rt := r.rt
	key := r.initial.Key
	const token = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	hash := sha256.Sum256([]byte(token))
	row, err := rt.ActorOwner(r.ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	next := row
	next.StartTokenHash = hash[:]
	if err := rt.store.ChangeActorOwner(r.ctx, row, next); err != nil {
		t.Fatal(err)
	}
	restarted := 0
	registrar, err := cipherclient.NewActorRegistrar(s.URL, cipher.RegistrarIdentity{TokenFile: path}, s.Client())
	if err != nil {
		t.Fatal(err)
	}
	boot := ActorBootstrap{Runtime: rt, Registrar: registrar,
		DeleteToken: func(_ context.Context, held store.ActorOwnerRecord, digest [32]byte) error {
			if held.ActorUID != row.ActorUID || digest != hash {
				return errors.New("the cleanup Job was not given the consumed actor token")
			}
			cleared++
			return nil
		}, Restart: func(_ context.Context, restart store.ActorOwnerKey, endedGeneration int64) error {
			if restart != key || endedGeneration != generation || live {
				return errors.New("restart was not fenced by the broker end")
			}
			restarted++
			return nil
		}}
	frame := shimwire.ActorBootstrap{ActorUID: row.ActorUID, StartToken: token, Thumbprint: token}
	ack, err := boot.Register(r.ctx, frame)
	if err != nil || ack.BindingID != "launcher-tested" || registered != 1 || cleared != 1 || !live {
		t.Fatalf("first use: ack=%+v err=%v registered=%d cleared=%d live=%t", ack, err, registered, cleared, live)
	}
	ack, err = boot.Register(r.ctx, frame)
	if !errors.Is(err, store.ErrActorBootstrapRefused) || ack.BindingID != "" || registered != 1 || ended != 1 || live {
		t.Fatalf("replay: ack=%+v err=%v registered=%d ended=%d live=%t", ack, err, registered, ended, live)
	}
	if err := boot.Reconcile(r.ctx, key); err != nil {
		t.Fatal(err)
	}
	if restarted != 1 {
		t.Fatalf("fenced restarts=%d, want 1", restarted)
	}
	if err := boot.Reconcile(r.ctx, key); err != nil || restarted != 1 {
		t.Fatalf("settled replay restarted again: %v, %d", err, restarted)
	}
}
