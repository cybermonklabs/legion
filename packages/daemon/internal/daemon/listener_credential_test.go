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
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/roleholder"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/controller"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

type listenerRequest struct {
	method, path, body string
	header             http.Header
}

type credentialListener struct {
	*httptest.Server
	mu       sync.Mutex
	requests []listenerRequest
}

func newCredentialListener(t *testing.T, refusedPath ...string) *credentialListener {
	t.Helper()
	l := &credentialListener{}
	l.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		l.mu.Lock()
		l.requests = append(l.requests, listenerRequest{method: r.Method, path: r.URL.Path, body: string(body), header: r.Header.Clone()})
		l.mu.Unlock()
		if slices.Contains(refusedPath, r.URL.Path) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		written := strconv.FormatInt(time.Now().Add(-time.Second).UnixMilli(), 10)
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"holder":"ses-controller","last_seen":`+written+`}`)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"session_id":"ses-role","state":"live","client_instance_id":"inst-1","last_seen":`+written+`,"updated_at":`+written+`}`)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	t.Cleanup(l.Close)
	return l
}

func (l *credentialListener) received() []listenerRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.requests)
}

func listenerBrokerConfig(envoyURL string) config.Config {
	return config.Config{
		Project: "EXAMPLE", EnvoyURL: envoyURL,
		Runtime: config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{
			AgentSecrets: &config.AgentSecretsConfig{URL: "https://secrets.internal.example", ExchangeAudience: "legion-broker-exchange"},
		}},
	}
}

func callListener(t *testing.T, cfg config.Config, credential listenerCredential) {
	t.Helper()
	ctx := context.Background()
	if _, err := credential.publisher(cfg.EnvoyURL).Publish(ctx, notify.RoleTopicPrefix+"legion-example-architect", "a notice", map[string]any{}, "dedupe-1"); err != nil {
		t.Fatalf("the outbox's publish: %v", err)
	}
	if _, _, err := roleHolderLookup(cfg.EnvoyURL, credential)(ctx, "legion-example-controller"); err != nil {
		t.Fatalf("the supervisor's role lookup: %v", err)
	}
	var inFlight sessionStopsInFlight
	cleanSessionStop(&inFlight, cfg.EnvoyURL, credential, quietLogger())("ses-role")
	inFlight.wait()
	if got := controllerProber(cfg, plan{project: "example", listener: credential}, quietLogger()).Probe(ctx, "ses-controller"); got != controller.Live {
		t.Fatalf("the controller sweep's probe = %s, want live", got)
	}
}

var listenerCalls = []string{
	"GET /v1/roles/legion-example-controller",
	"POST /v1/messages/publish",
	"GET /v1/roles/legion-example-controller",
	"GET /v1/registry/ses-role",
	"DELETE /v1/sessions/ses-role",
	"GET /v1/roles/legion-example-controller",
}

func requireDPoP(t *testing.T, listenerURL string, request listenerRequest, token string) {
	t.Helper()
	what := request.method + " " + request.path
	if got := request.header.Get("Authorization"); got != "DPoP "+token {
		t.Fatalf("%s carried Authorization %q, want the daemon's broker token under DPoP", what, got)
	}
	proof := request.header.Get("DPoP")
	signed, err := jose.ParseSigned(proof, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil || len(signed.Signatures) != 1 {
		t.Fatalf("%s carried DPoP %q, want one ES256 proof: %v", what, proof, err)
	}
	header := signed.Signatures[0].Protected
	if header.JSONWebKey == nil || header.ExtraHeaders["typ"] != "dpop+jwt" {
		t.Fatalf("%s carried a proof with header %+v, want typ dpop+jwt and the key it is signed with", what, header)
	}
	payload, err := signed.Verify(header.JSONWebKey)
	if err != nil {
		t.Fatalf("%s carried a proof its own key does not verify: %v", what, err)
	}
	var claims struct {
		HTM string `json:"htm"`
		HTU string `json:"htu"`
		ATH string `json:"ath"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatalf("%s carried a proof whose claims do not decode: %v", what, err)
	}
	hash := sha256.Sum256([]byte(token))
	if claims.HTM != request.method || claims.HTU != listenerURL+request.path || claims.ATH != base64.RawURLEncoding.EncodeToString(hash[:]) {
		t.Fatalf("%s carried a proof naming %s %s with ath %q, want %s %s%s and the hash of the token beside it",
			what, claims.HTM, claims.HTU, claims.ATH, request.method, listenerURL, request.path)
	}
}

func TestPublishPresentsTheDaemonsBrokerToken(t *testing.T) {
	t.Parallel()
	t.Run("no envoy_token_file, under exchange_audience", func(t *testing.T) {
		broker := newCredentialBroker(t, mintsTheDaemonsToken)
		listener := newCredentialListener(t)
		cfg := listenerBrokerConfig(listener.URL)
		var logged testlog.Buffer
		credentials, err := settleCredentials(t.Context(), cfg, "", "", contractDeclarationEvery, getenvOf(podIdentity(t, broker.url)), slog.New(slog.NewTextHandler(&logged, nil)))
		if err != nil {
			t.Fatalf("settleCredentials: %v", err)
		}
		if line := `msg="legion daemon's Envoy listener credential" credential=broker session=legion-daemon:EXAMPLE`; !strings.Contains(logged.String(), line) || strings.Contains(logged.String(), daemonBrokerToken) {
			t.Fatalf("the boot logged\n%s\nwant the line %s, and no token", logged.String(), line)
		}
		callListener(t, cfg, credentials.listener)
		requests := listener.received()
		var seen []string
		for _, request := range requests {
			seen = append(seen, request.method+" "+request.path)
			requireDPoP(t, listener.URL, request, daemonBrokerToken)
		}
		if !slices.Equal(seen, listenerCalls) {
			t.Fatalf("the listener received %v, want %v", seen, listenerCalls)
		}
		if trades := broker.trades.Load(); trades != 1 {
			t.Fatalf("the broker was asked %d trades, want the one boot made: every call presents the token in hand", trades)
		}
	})

	t.Run("control: envoy_token_file's bearer", func(t *testing.T) {
		broker := newCredentialBroker(t, mintsTheDaemonsToken)
		listener := newCredentialListener(t)
		cfg := listenerBrokerConfig(listener.URL)
		cfg.EnvoyTokenFile = "/var/run/legion/ENVOY_TOKEN"
		var logged testlog.Buffer
		credentials, err := settleCredentials(t.Context(), cfg, "envoy-bearer", "", contractDeclarationEvery, getenvOf(podIdentity(t, broker.url)), slog.New(slog.NewTextHandler(&logged, nil)))
		if err != nil {
			t.Fatalf("settleCredentials: %v", err)
		}
		if strings.Contains(logged.String(), "Envoy listener credential") {
			t.Fatalf("a daemon that holds the bearer logged %s, want no listener credential line", logged.String())
		}
		callListener(t, cfg, credentials.listener)
		for _, request := range listener.received() {
			if got, proof := request.header.Get("Authorization"), request.header.Get("DPoP"); got != "Bearer envoy-bearer" || proof != "" {
				t.Fatalf("%s %s carried Authorization %q and DPoP %q, want the file's bearer and no proof", request.method, request.path, got, proof)
			}
		}
		if trades := broker.trades.Load(); trades != 0 {
			t.Fatalf("the broker was asked %d trades, want none: a daemon that holds the bearer trades nothing", trades)
		}
	})
}

func TestTheDaemonTradesAgainWhenTheListenerSaysItsTokenIsNotActive(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		refusal  string
		retrades bool
	}{
		"the listener's not-active code": {`{"code":"BROKER_TOKEN_NOT_ACTIVE","error":"unauthorized"}`, true},
		"control: a plain 401":           {`{"error":"unauthorized"}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			broker := newCredentialBroker(t, func(n int64) (int, map[string]any) {
				minted := "daemon-token-" + strconv.FormatInt(n, 10)
				return http.StatusOK, map[string]any{
					"access_token": minted, "token_type": "DPoP", "expires_in": 3600,
					"issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
				}
			})
			var mu sync.Mutex
			var presented []string
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"error":"no claim","reason":"unclaimed"}`)
					return
				}
				mu.Lock()
				presented = append(presented, strings.TrimPrefix(r.Header.Get("Authorization"), "DPoP "))
				first := len(presented) == 1
				mu.Unlock()
				if first {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = io.WriteString(w, tc.refusal)
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(listener.Close)
			cfg := listenerBrokerConfig(listener.URL)
			credentials, err := settleCredentials(t.Context(), cfg, "", "", contractDeclarationEvery, getenvOf(podIdentity(t, broker.url)), quietLogger())
			if err != nil {
				t.Fatalf("settleCredentials: %v", err)
			}
			publisher := credentials.listener.publisher(listener.URL)
			publish := func() error {
				_, err := publisher.Publish(t.Context(), notify.RoleTopicPrefix+"legion-example-architect", "a notice", map[string]any{}, "dedupe-1")
				return err
			}
			if err := publish(); err == nil {
				t.Fatal("the publish the listener answered 401 succeeded")
			}
			if err := publish(); err != nil {
				t.Fatalf("the publish after the 401: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			want := []string{"daemon-token-0", "daemon-token-0"}
			if tc.retrades {
				want[1] = "daemon-token-1"
			}
			if !slices.Equal(presented, want) {
				t.Fatalf("the listener was presented %v, want %v", presented, want)
			}
		})
	}
}

func TestOneBrokerTokenServesDispatchAndTheListener(t *testing.T) {
	t.Parallel()
	broker := newCredentialBroker(t, mintsTheDaemonsToken)
	dispatchServer := newCredentialDispatch(t, daemonWhoami("EXAMPLE"))
	listener := newCredentialListener(t)
	cfg := listenerBrokerConfig(listener.URL)
	cfg.DispatchURL, cfg.DispatchTokenBroker = dispatchServer.URL, true
	credentials, err := settleCredentials(t.Context(), cfg, "", "", contractDeclarationEvery, getenvOf(podIdentity(t, broker.url)), quietLogger())
	if err != nil {
		t.Fatalf("settleCredentials: %v", err)
	}
	callListener(t, cfg, credentials.listener)
	for _, request := range listener.received() {
		requireDPoP(t, listener.URL, request, daemonBrokerToken)
	}
	requests := dispatchServer.received()
	want := []string{"GET /api/v1/whoami", "GET /api/v1/projects/EXAMPLE/legion/daemon"}
	if len(requests) != len(want) {
		t.Fatalf("Dispatch received %+v, want the boot's whoami and project read", requests)
	}
	for i, request := range requests {
		if got := request.method + " " + request.target; got != want[i] {
			t.Errorf("Dispatch request %d = %s, want %s", i, got, want[i])
		}
		if request.header.Get("Authorization") != "DPoP "+daemonBrokerToken {
			t.Errorf("%s %s carried Authorization %q, want the same broker token", request.method, request.target, request.header.Get("Authorization"))
		}
	}
	if trades := broker.trades.Load(); trades != 1 {
		t.Fatalf("the broker was asked %d trades, want one for Dispatch and the listener together", trades)
	}
}

func TestProbeCredentialsChecksTheDaemonCredentials(t *testing.T) {
	t.Parallel()
	const rolePath = "/v1/roles/legion-example-controller"
	const entryPath = "/v1/legion/agents/sessions/legion-credential-probe-example"
	const bearer = "shared-listener-bearer"
	for _, tc := range []struct {
		name, listenerRefusal, wantError string
		bearer, dispatchRefuses          bool
	}{
		{name: "broker"},
		{name: "shared bearer", bearer: true},
		{name: "Dispatch refuses", dispatchRefuses: true, wantError: "Dispatch"},
		{name: "listener refuses", listenerRefusal: rolePath, wantError: "Envoy listener"},
		{name: "registry refuses", listenerRefusal: entryPath, wantError: "Envoy listener agent registry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			broker := newCredentialBroker(t, mintsTheDaemonsToken)
			listener := newCredentialListener(t, tc.listenerRefusal)
			dispatchServer := newCredentialDispatch(t, daemonWhoami("EXAMPLE"))
			dispatchURL := dispatchServer.URL
			if tc.dispatchRefuses {
				refusal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					http.Error(w, "forbidden", http.StatusForbidden)
				}))
				t.Cleanup(refusal.Close)
				dispatchURL = refusal.URL
			}

			yaml := strings.Replace(exchangeIdentityFile, "dispatch_token_file: ./dispatch-token", "dispatch_token_broker: true", 1)
			wantKind := "broker"
			if tc.bearer {
				yaml += "envoy_token_file: " + writeSecret(t, "envoy-token", bearer) + "\n"
				wantKind = "bearer"
			}
			cfg, err := config.LoadForValidation(writeSecret(t, "legion.yaml", yaml), getenvOf(nil))
			if err != nil {
				t.Fatal(err)
			}
			cfg.EnvoyURL, cfg.DispatchURL = listener.URL, dispatchURL
			getenv := getenvOf(podIdentity(t, broker.url))
			var logged testlog.Buffer
			log := slog.New(slog.NewTextHandler(&logged, nil))
			report, err := ProbeCredentials(t.Context(), cfg, getenv, "", log)
			for _, secret := range []string{daemonSubjectToken, daemonBrokerToken, bearer} {
				if strings.Contains(logged.String()+fmt.Sprint(err), secret) {
					t.Fatal("probe disclosed a token in its diagnostics")
				}
			}
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("probe error = %v, want a refusal naming %s", err, tc.wantError)
				}
				t.Log(err)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if report.DispatchSession != "legion-daemon:EXAMPLE" || report.ListenerSession != "ses-controller" || report.ListenerCredential != wantKind {
				t.Fatalf("credential report = %+v, want Dispatch and listener response sessions and listener credential %s", report, wantKind)
			}
			t.Logf("Dispatch credential=broker session=%q; Envoy listener credential=%s session=%q", report.DispatchSession, report.ListenerCredential, report.ListenerSession)
			requests := dispatchServer.received()
			if len(requests) != 2 || requests[0].method != http.MethodGet || requests[0].target != "/api/v1/whoami" ||
				requests[1].method != http.MethodGet || requests[1].target != "/api/v1/projects/EXAMPLE/legion/daemon" {
				t.Fatalf("Dispatch requests = %+v, want whoami and project read only", requests)
			}
			for _, r := range requests {
				if r.header.Get("Authorization") != "DPoP "+daemonBrokerToken || r.header.Get("Legion-Daemon-Contract") != "" {
					t.Fatalf("Dispatch %s did not use the broker credential without declaring a contract", r.target)
				}
			}
			if trades := broker.trades.Load(); trades != 1 {
				t.Fatalf("broker trades = %d, want one", trades)
			}
			requested := listener.received()
			if len(requested) != 2 || requested[0].method != http.MethodGet || requested[0].path != rolePath ||
				requested[1].method != http.MethodPut || requested[1].path != entryPath {
				t.Fatalf("listener requests = %+v, want the role read and the probe record write only", requested)
			}
			var entry struct {
				SessionID string `json:"session_id"`
				Project   string `json:"legion_project"`
				Issue     string `json:"issue"`
				RoleToken string `json:"role_token"`
			}
			if err := json.Unmarshal([]byte(requested[1].body), &entry); err != nil || entry.SessionID != "legion-credential-probe-example" ||
				entry.Project != "example" || entry.Issue != "EXAMPLE-0" || entry.RoleToken != "legion-example-example-0-probe-credentials" {
				t.Fatalf("agent registry received %s, want the probe's own record: %v", requested[1].body, err)
			}
			if tc.bearer {
				for _, r := range requested {
					if r.header.Get("Authorization") != "Bearer "+bearer || r.header.Get("DPoP") != "" {
						t.Fatalf("listener %s did not use the configured shared bearer", r.path)
					}
				}
				secrets, err := readLaunchSecrets(cfg, environLookup(nil))
				if err != nil {
					t.Fatal(err)
				}
				start, err := settleCredentials(t.Context(), cfg, secrets["ENVOY_TOKEN"], "", contractDeclarationEvery, getenv, log)
				if err != nil {
					t.Fatal(err)
				}
				callListener(t, cfg, start.listener)
				for _, r := range listener.received()[len(requested):] {
					if r.header.Get("Authorization") != "Bearer "+bearer || r.header.Get("DPoP") != "" {
						t.Fatalf("daemon start's listener credential on %s was not the configured shared bearer", r.path)
					}
				}
				return
			}
			for _, r := range requested {
				requireDPoP(t, listener.URL, r, daemonBrokerToken)
			}
		})
	}
}

func TestTheDaemonsListenerTokenIsItsOwnDaemonToken(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	listener := newCredentialListener(t)
	env := map[string]string{
		cipherclient.BrokerURLVar: rig.URL, cipherclient.IdentityVar: cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar: writeSecret(t, "daemon-exchange-token", rig.MintSubjectToken(t, ciphertest.DaemonExchangeAccount, "daemon-pod-uid")),
	}
	cfg := listenerBrokerConfig(listener.URL)
	credentials, err := settleCredentials(t.Context(), cfg, "", "", contractDeclarationEvery, getenvOf(env), quietLogger())
	if err != nil {
		t.Fatalf("settleCredentials: %v", err)
	}
	if _, err := credentials.listener.publisher(listener.URL).Publish(t.Context(), notify.RoleTopicPrefix+"legion-example-architect", "a notice", map[string]any{}, "dedupe-1"); err != nil {
		t.Fatalf("publish: %v", err)
	}
	var publishes []listenerRequest
	for _, request := range listener.received() {
		if request.method == http.MethodPost {
			publishes = append(publishes, request)
		}
	}
	if len(publishes) != 1 {
		t.Fatalf("the listener received %d publishes, want the one", len(publishes))
	}
	token, found := strings.CutPrefix(publishes[0].header.Get("Authorization"), "DPoP ")
	if !found || token == "" {
		t.Fatalf("the publish carried Authorization %q, want the broker's token under DPoP", publishes[0].header.Get("Authorization"))
	}
	requireDPoP(t, listener.URL, publishes[0], token)

	read := rig.Introspect(t, token)
	if !read.Active || read.Session != "legion-daemon:EXAMPLE" || read.ProjectScope != "named" || !slices.Equal(read.Projects, []string{"EXAMPLE"}) ||
		!slices.Contains(strings.Fields(read.Scope), "legion-status") {
		t.Fatalf("the broker reads the daemon's token as %+v, want an active token of the session legion-daemon:EXAMPLE, the named scope, the one project EXAMPLE and the scope word legion-status", read)
	}
}

func TestNoEnvoyBearerIsHandedOutWithoutTheKey(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		line   string
		bearer bool
	}{
		"no envoy_token_file":           {"", false},
		"control: envoy_token_file set": {"envoy_token_file: ./envoy-token\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for _, file := range []string{"envoy-token", "operator-token", "dispatch-token"} {
				if err := os.WriteFile(filepath.Join(dir, file), []byte("placeholder-"+file+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(dir, "legion.yaml")
			if err := os.WriteFile(path, []byte(exchangeIdentityFile+tc.line), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := config.LoadForValidation(path, nil)
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			lookup := environLookup([]string{})
			names := launchSecretNames(cfg, lookup)
			secrets, err := readLaunchSecrets(cfg, lookup)
			if err != nil {
				t.Fatalf("read the launch secrets: %v", err)
			}
			_, held := secrets["ENVOY_TOKEN"]
			if slices.Contains(names, "ENVOY_TOKEN") != tc.bearer || held != tc.bearer {
				t.Fatalf("every launch carries the launch secrets %v (read %d), want ENVOY_TOKEN among them: %v", names, len(secrets), tc.bearer)
			}
			if _, err := checkOperatorConfig(cfg, lookup); err != nil {
				t.Fatalf("checkOperatorConfig: %v", err)
			}
			opts, err := rigSandboxOptions(cfg, *cfg.Runtime.Kubernetes, "example", lookup, quietLogger())
			if err != nil {
				t.Fatalf("sandboxOptions: %v", err)
			}
			if opts.ListenerBroker == tc.bearer || slices.Contains(opts.LaunchSecrets, "ENVOY_TOKEN") != tc.bearer {
				t.Fatalf("the runtime's options carry ListenerBroker %v and launch secrets %v, want ListenerBroker %v and ENVOY_TOKEN among them: %v",
					opts.ListenerBroker, opts.LaunchSecrets, !tc.bearer, tc.bearer)
			}
			if got := cfg.ListenerPresentsBrokerToken(); got == tc.bearer {
				t.Fatalf("ListenerPresentsBrokerToken() = %v, want %v: the daemon presents its broker token exactly where it holds no bearer", got, !tc.bearer)
			}
		})
	}
}

const exchangeIdentityFile = `project: EXAMPLE
postgres_dsn: postgres://legion@127.0.0.1:1/legion
state_dir: ./state
bind: 192.0.2.10
daemon_url: http://192.0.2.10:13370
envoy_url: http://envoy-listener.internal.example:9020
operator_token_file: ./operator-token
dispatch_url: https://dispatch.internal.example
dispatch_token_file: ./dispatch-token
nats_urls: [nats://nats.internal.example:4222]
projects:
  EXAMPLE: {}
github_apps:
  implement: { app_id: "1", private_key_command: "exit 1" }
  review: { app_id: "2", private_key_command: "exit 1" }
runtime:
  kubernetes:
    namespace: legion
    image: ghcr.io/cybermonklabs/legion-worker@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
    storage_class: standard
    session_store: postgres
    session_dsn_secret: SESSION_DSN
    agent_secrets:
      url: https://secrets.internal.example
      token_file: /var/run/legion/agent-secrets-token/token
      exchange_audience: legion-broker-exchange
`

//nolint:paralleltest // it writes the package variable readinessRetry (fastReadiness).
func TestTheBootRefusesAListenerThatRefusesTheDaemonsToken(t *testing.T) {
	fastReadiness(t, bootprobe.Retry{Initial: time.Millisecond, Max: 4 * time.Millisecond})
	const (
		unclaimed = `{"error":"no claim","reason":"` + roleholder.Unclaimed + `"}`
		foreign   = `<html>404 page not found</html>`
	)
	type answer struct {
		status int
		body   string
		hold   time.Duration
	}
	boot := func(t *testing.T, broker *credentialBroker, answers []answer) (string, int, error) {
		t.Helper()
		var mu sync.Mutex
		asked := 0
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			given := answers[min(asked, len(answers)-1)]
			asked++
			mu.Unlock()
			time.Sleep(given.hold)
			if given.status == http.StatusTemporaryRedirect {
				w.Header().Set("Location", "http://elsewhere.invalid"+r.URL.Path)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(given.status)
			_, _ = io.WriteString(w, given.body)
		}))
		t.Cleanup(listener.Close)
		_, err := settleCredentials(t.Context(), listenerBrokerConfig(listener.URL), "", "", contractDeclarationEvery, getenvOf(podIdentity(t, broker.url)), quietLogger())
		mu.Lock()
		defer mu.Unlock()
		return listener.URL, asked, err
	}
	for name, tc := range map[string]struct {
		answers []answer
		refused bool
		asked   int
	}{
		"a 401":                                {[]answer{{status: http.StatusUnauthorized, body: `{"error":"unauthorized"}`}}, true, 1},
		"a 403":                                {[]answer{{status: http.StatusForbidden, body: `{"error":"forbidden"}`}}, true, 1},
		"a redirect":                           {[]answer{{status: http.StatusTemporaryRedirect}}, true, 1},
		"a 404 that is not the listener's":     {[]answer{{status: http.StatusNotFound, body: foreign}}, true, 1},
		"a 501":                                {[]answer{{status: http.StatusNotImplemented, body: `<html>501 Not Implemented</html>`}, {status: http.StatusNotFound, body: unclaimed}}, true, 1},
		"a 408":                                {[]answer{{status: http.StatusRequestTimeout, body: `<html>408 Request Timeout</html>`}, {status: http.StatusNotFound, body: unclaimed}}, true, 1},
		"a 503, then a 401":                    {[]answer{{status: http.StatusServiceUnavailable}, {status: http.StatusUnauthorized, body: `{"error":"unauthorized"}`}}, true, 2},
		"control: a 503, then no holder":       {[]answer{{status: http.StatusServiceUnavailable}, {status: http.StatusNotFound, body: unclaimed}}, false, 2},
		"control: a 429, then no holder":       {[]answer{{status: http.StatusTooManyRequests, body: `<html>429 Too Many Requests</html>`}, {status: http.StatusNotFound, body: unclaimed}}, false, 2},
		"control: a 500 from behind the check": {[]answer{{status: http.StatusInternalServerError, body: `{"error":"the role claim does not decode"}`}}, false, 1},
	} {
		t.Run(name, func(t *testing.T) {
			listenerURL, made, err := boot(t, newCredentialBroker(t, mintsTheDaemonsToken), tc.answers)
			if made != tc.asked {
				t.Fatalf("the boot made %d role lookups, want %d (settleCredentials = %v)", made, tc.asked, err)
			}
			if tc.refused {
				if err == nil || !strings.Contains(err.Error(), "envoy_url "+listenerURL) || !strings.Contains(err.Error(), "ENVOY_PUBLIC_URL") {
					t.Fatalf("settleCredentials = %v, want the boot refused naming envoy_url %s and ENVOY_PUBLIC_URL", err, listenerURL)
				}
				return
			}
			if err != nil {
				t.Fatalf("settleCredentials = %v, want the boot on", err)
			}
		})
	}

	t.Run("the broker refusing for good the trade the lookup makes again", func(t *testing.T) {
		const words = "system:serviceaccount:legion:legion-daemon is listed by no exchange entry"
		broker := newCredentialBroker(t, func(n int64) (int, map[string]any) {
			switch n {
			case 0:
				return http.StatusOK, map[string]any{
					"access_token": daemonBrokerToken, "token_type": "DPoP", "expires_in": 1,
					"issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
				}
			case 1:
				return http.StatusBadRequest, map[string]any{"error": "invalid_grant", "error_description": words}
			}
			return mintsTheDaemonsToken(n)
		})
		_, made, err := boot(t, broker, []answer{{status: http.StatusServiceUnavailable, hold: time.Second}, {status: http.StatusNotFound, body: unclaimed}})
		if err == nil || !strings.Contains(err.Error(), "invalid_grant: "+words) || strings.Contains(err.Error(), "ENVOY_PUBLIC_URL") {
			t.Fatalf("settleCredentials = %v, want the boot refused in the broker's words %q, not as a listener that refuses the token", err, words)
		}
		if trades := broker.trades.Load(); trades != 2 {
			t.Fatalf("the broker was asked %d trades, want 2: the first, and the one the lookup made again, which a refusal no retry cures ends", trades)
		}
		if made > 1 {
			t.Fatalf("the boot made %d role lookups, want at most 1: the boot asked the listener again after the broker refused the trade for good", made)
		}
	})
}
