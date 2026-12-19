package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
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

	"github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// checkRegistryCredential is the stand-in listener's admission check for the three registry
// routes. The expected origin is the server's own, not a value supplied in the request.
func checkRegistryCredential(r *http.Request, origin, token string, bearer bool) error {
	if r.Method != http.MethodPut {
		return fmt.Errorf("registry method %q, want PUT", r.Method)
	}
	switch r.URL.EscapedPath() {
	case "/v1/legion/projects/example", "/v1/legion/agents", "/v1/legion/agents/sessions/ses_registry_new":
	default:
		return fmt.Errorf("unexpected registry path %q", r.URL.EscapedPath())
	}
	if bearer {
		if r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("DPoP") != "" {
			return fmt.Errorf("registry request lacks the shared bearer or carries a proof")
		}
		return nil
	}
	if r.Header.Get("Authorization") != "DPoP "+token {
		return fmt.Errorf("registry request lacks the expected broker credential")
	}
	signed, err := jose.ParseSigned(r.Header.Get("DPoP"), []jose.SignatureAlgorithm{jose.ES256})
	if err != nil || len(signed.Signatures) != 1 {
		return fmt.Errorf("registry proof is not one signed ES256 object")
	}
	header := signed.Signatures[0].Protected
	if header.JSONWebKey == nil || header.ExtraHeaders["typ"] != "dpop+jwt" {
		return fmt.Errorf("registry proof lacks its public key or type")
	}
	payload, err := signed.Verify(header.JSONWebKey)
	if err != nil {
		return fmt.Errorf("registry proof signature is invalid: %w", err)
	}
	var claims struct {
		HTM string `json:"htm"`
		HTU string `json:"htu"`
		ATH string `json:"ath"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return fmt.Errorf("registry proof claims do not decode: %w", err)
	}
	hash := sha256.Sum256([]byte(token))
	if claims.HTM != http.MethodPut || claims.HTU != origin+r.URL.EscapedPath() || claims.ATH != base64.RawURLEncoding.EncodeToString(hash[:]) {
		return fmt.Errorf("registry proof does not bind this method, URL and token")
	}
	return nil
}

// A real presentation is the control for the stand-in's admission check. Mutating one binding
// at a time must make that same check refuse it.
func checkRegistryAdmissionControls(t *testing.T, origin string, recorded listenerRequest) {
	t.Helper()
	request := httptest.NewRequest(recorded.method, origin+recorded.path, nil)
	request.Header = recorded.header.Clone()
	if err := checkRegistryCredential(request, origin, daemonBrokerToken, false); err != nil {
		t.Fatalf("the listener refused its valid control: %v", err)
	}
	for _, tc := range []struct {
		name   string
		token  string
		mutate func(*http.Request)
	}{
		{"missing proof", daemonBrokerToken, func(r *http.Request) { r.Header.Del("DPoP") }},
		{"wrong method", daemonBrokerToken, func(r *http.Request) { r.Method = http.MethodPost }},
		{"wrong URL", daemonBrokerToken, func(r *http.Request) { r.URL.Path = "/v1/legion/agents" }},
		{"wrong token hash", "another-token", func(r *http.Request) { r.Header.Set("Authorization", "DPoP another-token") }},
		{"wrong signature", daemonBrokerToken, func(r *http.Request) {
			parts := strings.Split(r.Header.Get("DPoP"), ".")
			first := "A"
			if strings.HasPrefix(parts[2], first) {
				first = "B"
			}
			parts[2] = first + parts[2][1:]
			r.Header.Set("DPoP", strings.Join(parts, "."))
		}},
	} {
		r := request.Clone(request.Context())
		tc.mutate(r)
		if err := checkRegistryCredential(r, origin, tc.token, false); err == nil {
			t.Errorf("the listener admitted a registry request with %s", tc.name)
		}
	}
}

// The stand-in answers a registry write only after checking its credential and proof.
func newRegistryCredentialListener(t *testing.T, token string, bearer bool) *credentialListener {
	t.Helper()
	l := &credentialListener{}
	l.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"holder":"ses-controller","last_seen":`+strconv.FormatInt(time.Now().UnixMilli(), 10)+`}`)
			return
		}
		if err := checkRegistryCredential(r, l.URL, token, bearer); err != nil {
			t.Errorf("registry listener refused the write: %v", err)
			http.Error(w, "invalid registry credential", http.StatusUnauthorized)
			return
		}
		l.mu.Lock()
		l.requests = append(l.requests, listenerRequest{method: r.Method, path: r.URL.Path, header: r.Header.Clone()})
		l.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	l.Start()
	t.Cleanup(l.Close)
	return l
}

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
			token := daemonBrokerToken
			if tc.bearer {
				token = "envoy-bearer"
			}
			listener := newRegistryCredentialListener(t, token, tc.bearer)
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
					if request.path == "/v1/legion/projects/example" {
						checkRegistryAdmissionControls(t, listener.URL, request)
					}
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
	var listener *httptest.Server
	listener = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"holder":"ses-controller","last_seen":`+strconv.FormatInt(time.Now().UnixMilli(), 10)+`}`)
			return
		}
		if err := checkRegistryCredential(r, listener.URL, daemonBrokerToken, false); err != nil {
			t.Errorf("registry listener refused the write: %v", err)
			http.Error(w, "invalid registry credential", http.StatusUnauthorized)
			return
		}
		mu.Lock()
		writes = append(writes, listenerRequest{method: r.Method, path: r.URL.Path, header: r.Header.Clone()})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"code":"BROKER_TOKEN_NOT_ACTIVE","error":"unauthorized"}`)
	}))
	listener.Start()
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
	var listener *httptest.Server
	listener = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"holder":"ses-controller","last_seen":`+strconv.FormatInt(time.Now().UnixMilli(), 10)+`}`)
			return
		}
		mu.Lock()
		first := len(writes) == 0
		mu.Unlock()
		token := "renewed-registry-token"
		if first {
			token = daemonBrokerToken
		}
		if err := checkRegistryCredential(r, listener.URL, token, false); err != nil {
			t.Errorf("registry listener refused the write: %v", err)
			http.Error(w, "invalid registry credential", http.StatusUnauthorized)
			return
		}
		mu.Lock()
		writes = append(writes, listenerRequest{method: r.Method, path: r.URL.Path, header: r.Header.Clone()})
		mu.Unlock()
		if first {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"code":"BROKER_TOKEN_NOT_ACTIVE","error":"unauthorized"}`)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	listener.Start()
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
