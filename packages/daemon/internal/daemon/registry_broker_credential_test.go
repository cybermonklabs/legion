package daemon

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// registryCredentialStore seeds a history entry and returns a second registration to queue.
func registryCredentialStore(t *testing.T) (*store.Store, store.AgentConversation) {
	t.Helper()
	st, err := store.Open(t.Context(), testDSN(t))
	if err != nil {
		t.Fatalf("open the conversation store: %v", err)
	}
	t.Cleanup(st.Close)
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate the conversation store: %v", err)
	}
	now := time.Now().UTC()
	row := store.AgentConversation{
		Session: "ses_registry_boot", Project: "example", Role: claim.RoleController,
		Token: claim.ControllerToken("example"), Harness: runtime.BackendOmp,
		Location: "/sessions/boot.jsonl", StartedAt: now, RecordedAt: now,
	}
	if _, err := st.RegisterConversation(t.Context(), row); err != nil {
		t.Fatalf("record the boot conversation: %v", err)
	}
	row.Session, row.Location = "ses_registry_new", "/sessions/new.jsonl"
	return st, row
}

// runRegistryCredentialMirror uses the daemon's registryRecorder, not a separately built writer.
func runRegistryCredentialMirror(t *testing.T, cfg config.Config, credential listenerCredential, st *store.Store, row store.AgentConversation, log *slog.Logger) {
	t.Helper()
	recorder := registryRecorder(cfg, plan{project: "example", listener: credential}, st, nil, log)
	if recorder.Mirror == nil {
		t.Fatal("the daemon built no registry mirror")
	}
	recorder.Mirror.Put(row)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		recorder.Mirror.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

// The three registry writes go through the very listener credential settled at daemon boot. The
// bearer case is the control. Removing p.listener.transport from registryRecorder makes the broker
// case send no Authorization or proof and fail, while the bearer case continues to pass.
func TestRegistryMirrorPresentsTheDaemonListenerCredential(t *testing.T) {
	for _, tc := range []struct {
		name   string
		bearer bool
		tmux   bool
	}{
		{name: "broker token"},
		{name: "control: shared bearer under kubernetes", bearer: true},
		{name: "control: shared bearer under tmux", bearer: true, tmux: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			broker := newCredentialBroker(t, mintsTheDaemonsToken)
			listener := newCredentialListener(t)
			cfg := listenerBrokerConfig(listener.URL)
			if tc.tmux {
				cfg.Runtime = config.Runtime{Name: "tmux"}
			}
			bearer := ""
			if tc.bearer {
				cfg.EnvoyTokenFile, bearer = "/var/run/legion/ENVOY_TOKEN", "envoy-bearer"
			}
			credentials, err := settleCredentials(t.Context(), cfg, "", bearer, "", getenvOf(podIdentity(t, broker.url)), quietLogger())
			if err != nil {
				t.Fatalf("settle listener credential: %v", err)
			}
			st, row := registryCredentialStore(t)
			runRegistryCredentialMirror(t, cfg, credentials.listener, st, row, quietLogger())
			want := []string{
				"PUT /v1/legion/projects/example",
				"PUT /v1/legion/agents",
				"PUT /v1/legion/agents/sessions/ses_registry_new",
			}
			testwait.Eventually(t, "all three registry writes", func() bool {
				var paths []string
				for _, request := range listener.received() {
					if request.method == http.MethodPut {
						paths = append(paths, request.method+" "+request.path)
					}
				}
				return slices.Equal(paths, want)
			})
			var got []string
			for _, request := range listener.received() {
				if request.method != http.MethodPut {
					continue
				}
				got = append(got, request.method+" "+request.path)
				if tc.bearer {
					if auth, proof := request.header.Get("Authorization"), request.header.Get("DPoP"); auth != "Bearer envoy-bearer" || proof != "" {
						t.Fatalf("%s %s carried Authorization %q and DPoP %q, want the shared bearer and no proof", request.method, request.path, auth, proof)
					}
				} else {
					requireDPoP(t, listener.URL, request, daemonBrokerToken)
				}
			}
			if !slices.Equal(got, want) {
				t.Fatalf("registry writes = %v, want %v", got, want)
			}
			wantTrades := int64(1)
			if tc.bearer {
				wantTrades = 0
			}
			if trades := broker.trades.Load(); trades != wantTrades {
				t.Fatalf("broker trades = %d, want %d", trades, wantTrades)
			}
		})
	}
}

// The first registry PUT presents the boot token and is answered with the listener's not-active
// code. The next write must re-trade; when that trade is refused, it reaches no listener at all,
// rather than sending either the stale token or an unauthenticated request.
func TestRegistryMirrorSendsNothingWhenRetradeIsRefused(t *testing.T) {
	broker := newCredentialBroker(t, func(n int64) (int, map[string]any) {
		if n == 0 {
			return mintsTheDaemonsToken(n)
		}
		return http.StatusBadRequest, map[string]any{"error": "invalid_grant", "error_description": "exchange refused"}
	})
	var mu sync.Mutex
	var writes []listenerRequest
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"holder":"ses-controller","last_seen":`+strconv.FormatInt(time.Now().UnixMilli(), 10)+`}`)
			return
		}
		mu.Lock()
		writes = append(writes, listenerRequest{method: r.Method, path: r.URL.Path, header: r.Header.Clone()})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"code":"BROKER_TOKEN_NOT_ACTIVE","error":"unauthorized"}`)
	}))
	t.Cleanup(listener.Close)
	cfg := listenerBrokerConfig(listener.URL)
	credentials, err := settleCredentials(t.Context(), cfg, "", "", "", getenvOf(podIdentity(t, broker.url)), quietLogger())
	if err != nil {
		t.Fatalf("settle listener credential: %v", err)
	}
	st, row := registryCredentialStore(t)
	var logged testlog.Buffer
	runRegistryCredentialMirror(t, cfg, credentials.listener, st, row, slog.New(slog.NewTextHandler(&logged, nil)))
	testwait.Eventually(t, "the failed registry trade", func() bool {
		return broker.trades.Load() >= 2 && strings.Contains(logged.String(), "legion daemon could not write to the agent registry; trying again")
	})
	mu.Lock()
	got := slices.Clone(writes)
	mu.Unlock()
	if len(got) != 1 || got[0].method != http.MethodPut || got[0].path != "/v1/legion/projects/example" {
		t.Fatalf("listener received %+v, want only the first registry PUT: the failed re-trade sends nothing", got)
	}
	requireDPoP(t, listener.URL, got[0], daemonBrokerToken)
}

// After the listener marks the boot token inactive, the mirror's next registry write trades for
// and presents the new token, with a proof for that write rather than the refused request.
func TestRegistryMirrorRetradesAnInactiveToken(t *testing.T) {
	broker := newCredentialBroker(t, func(n int64) (int, map[string]any) {
		if n == 0 {
			return mintsTheDaemonsToken(n)
		}
		return http.StatusOK, map[string]any{
			"access_token": "renewed-registry-token", "token_type": "DPoP", "expires_in": 3600,
			"issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
		}
	})
	var mu sync.Mutex
	var writes []listenerRequest
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"holder":"ses-controller","last_seen":`+strconv.FormatInt(time.Now().UnixMilli(), 10)+`}`)
			return
		}
		mu.Lock()
		writes = append(writes, listenerRequest{method: r.Method, path: r.URL.Path, header: r.Header.Clone()})
		first := len(writes) == 1
		mu.Unlock()
		if first {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"code":"BROKER_TOKEN_NOT_ACTIVE","error":"unauthorized"}`)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(listener.Close)
	cfg := listenerBrokerConfig(listener.URL)
	credentials, err := settleCredentials(t.Context(), cfg, "", "", "", getenvOf(podIdentity(t, broker.url)), quietLogger())
	if err != nil {
		t.Fatalf("settle listener credential: %v", err)
	}
	st, row := registryCredentialStore(t)
	runRegistryCredentialMirror(t, cfg, credentials.listener, st, row, quietLogger())
	testwait.Eventually(t, "the registry writes after re-trade", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(writes) >= 3
	})
	mu.Lock()
	got := slices.Clone(writes)
	mu.Unlock()
	want := []string{
		"PUT /v1/legion/projects/example",
		"PUT /v1/legion/agents",
		"PUT /v1/legion/agents/sessions/ses_registry_new",
	}
	if len(got) != len(want) {
		t.Fatalf("registry writes = %+v, want %v", got, want)
	}
	for i, request := range got {
		if request.method+" "+request.path != want[i] {
			t.Fatalf("registry write %d = %s %s, want %s", i, request.method, request.path, want[i])
		}
		token := "renewed-registry-token"
		if i == 0 {
			token = daemonBrokerToken
		}
		requireDPoP(t, listener.URL, request, token)
	}
	if trades := broker.trades.Load(); trades != 2 {
		t.Fatalf("broker trades = %d, want the boot trade and the re-trade", trades)
	}
}
