package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

func workerListenerEnv() map[string]string {
	return map[string]string{
		workerListenAddr: "127.0.0.1:8767", workerTLSCertFile: "/fixture/cert", workerTLSKeyFile: "/fixture/key",
		workerOIDCIssuer: "https://issuer.example", workerOIDCAudience: "worker-only",
		workerNamespace: "dispatch", workerAccount: "dispatch-command-worker", workerChatToken: "/fixture/chat",
	}
}

func privateWorkerEnv() map[string]string {
	return map[string]string{
		workerAddress: "127.0.0.1:8767", workerTLSName: "worker.example", workerTokenFile: "/fixture/projected",
		workerChatEndpoint: "https://example.com", workerChatAddr: "127.0.0.1:8000",
		workerChatModel: "worker-chat", workerChatQuota: "1000000",
	}
}

var _ = declareSettingReaderCases(workerSettingCases())

func workerSettingCases() map[string]func(*testing.T) {
	cases := map[string]func(*testing.T){
		workerTLSCAFile: func(t *testing.T) {
			values := privateWorkerEnv()
			values[workerTLSCAFile] = writeFile(t, "bad-ca", "not a certificate")
			_, _, err := resolvePrivateWorker(envGetter(values))
			workerSettingError(t, err, workerTLSCAFile)
		},
		workerPlanConfidence: func(t *testing.T) {
			values := privateWorkerEnv()
			_, cfg, err := resolvePrivateWorker(envGetter(values))
			if err != nil || cfg.PlanConfidence != 0 {
				t.Fatalf("missing policy must leave Do disabled without disabling other runs: %+v, %v", cfg, err)
			}
			for _, raw := range []string{"bad", "NaN", "Inf", "0", "0.5", "1.01"} {
				values[workerPlanConfidence] = raw
				_, _, err := resolvePrivateWorker(envGetter(values))
				workerSettingError(t, err, workerPlanConfidence)
			}
			values[workerPlanConfidence] = "0.91"
			_, cfg, err = resolvePrivateWorker(envGetter(values))
			if err != nil || cfg.PlanConfidence != .91 {
				t.Fatalf("worker confidence = %g, err = %v", cfg.PlanConfidence, err)
			}
		},
		"DISPATCH_AGENT_SLOTS": func(t *testing.T) {
			values := privateWorkerEnv()
			values["DISPATCH_AGENT_SLOTS"] = "3"
			_, cfg, err := resolvePrivateWorker(envGetter(values))
			if err != nil || cfg.Slots != 3 {
				t.Fatalf("worker got %d slots: %v", cfg.Slots, err)
			}
		},
		"DISPATCH_AGENT_SOCKET": func(t *testing.T) {
			var stderr bytes.Buffer
			code := runAgent(t.Context(), envGetter(map[string]string{"DISPATCH_AGENT_SOCKET": "/fixture/socket"}), nil, &stderr)
			if code != 2 || !strings.Contains(stderr.String(), "only for local test fixtures") {
				t.Fatal("outside the test fixture, the agent did not refuse the Unix socket")
			}
		},
		"DISPATCH_TEST_AGENT_HOOKS": func(t *testing.T) {
			state := workerFixtureState(t, map[string]string{"DISPATCH_TEST_HOOKS": ""})
			if state.panelServerShare() != nil {
				t.Fatal("the agent's fixture flag alone must not start a server-side worker")
			}
			state = workerFixtureState(t, map[string]string{"DISPATCH_TEST_AGENT_HOOKS": ""})
			if state.panelServerShare() != nil {
				t.Fatal("general server test hooks alone must not start a server-side worker")
			}
			state = workerFixtureState(t, nil)
			if state.boot.Writing.CommandBarModel.TokensPerMinute != 1_000_000 || state.panelServerShare() == nil {
				t.Fatal("the command-bar quota did not reach the opted-in fixture")
			}
		},
		"DISPATCH_TEST_AGENT_WATCHDOG": func(t *testing.T) {
			if hooks := agentFixtureHooks(envGetter(map[string]string{"DISPATCH_TEST_AGENT_WATCHDOG": "2s"})); hooks.Watchdog != 2*time.Second {
				t.Fatalf("fixture watchdog is %v, want 2s", hooks.Watchdog)
			}
		},
		"XDG_RUNTIME_DIR": func(t *testing.T) {
			called := false
			state := workerFixtureState(t, map[string]string{"XDG_RUNTIME_DIR": "/fixture/runtime"})
			state.startPanelAgentFixture(api.Background{ListenAgent: func(dir string) (*api.AgentListener, error) {
				called = true
				if dir != "/fixture/runtime" {
					t.Errorf("fixture uses directory %q", dir)
				}
				return nil, errors.New("no socket needed for the settings check")
			}})
			if !called {
				t.Fatal("the opted-in fixture did not try to open its socket")
			}
		},
	}
	for name := range workerListenerEnv() {
		cases[name] = func(t *testing.T) {
			values := workerListenerEnv()
			delete(values, name)
			_, err := resolveWorkerListener(envGetter(values), "public")
			workerSettingError(t, err, name)
		}
	}
	for name := range privateWorkerEnv() {
		cases[name] = func(t *testing.T) {
			values := privateWorkerEnv()
			delete(values, name)
			_, _, err := resolvePrivateWorker(envGetter(values))
			workerSettingError(t, err, name)
		}
	}
	return cases
}

func workerSettingError(t *testing.T, err error, name string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), name) {
		t.Fatalf("expected a refusal naming %s, got %v", name, err)
	}
}

func panelModelEnvironment(endpoint, keyFile string) map[string]string {
	return map[string]string{
		"DISPATCH_COMMAND_BAR_MODEL_KIND":              "anthropic",
		"DISPATCH_COMMAND_BAR_MODEL_ENDPOINT":          endpoint,
		"DISPATCH_COMMAND_BAR_MODEL_KEY_FILE":          keyFile,
		"DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT":        "panel-fixture",
		"DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE": "1000000",
	}
}

func workerFixtureState(t *testing.T, override map[string]string) *startupState {
	t.Helper()
	values := panelModelEnvironment("https://chat.example", "/fixture/chat")
	values["DISPATCH_TEST_HOOKS"] = "1"
	values["DISPATCH_TEST_AGENT_HOOKS"] = "1"
	for name, value := range override {
		values[name] = value
	}
	return &startupState{boot: resolveWith(t, values), env: envGetter(values)}
}

func TestS7PrivateWorkerSettings(t *testing.T) {
	values := workerListenerEnv()
	boot := resolveWith(t, values)
	if boot.WorkerListener.address != values[workerListenAddr] || boot.WorkerListener.audience != values[workerOIDCAudience] {
		t.Fatal("the private address and audience did not reach boot")
	}
	_, err := resolveWorkerListener(envGetter(values), values[workerOIDCAudience])
	workerSettingError(t, err, workerOIDCAudience)

	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "example.com" || r.TLS == nil || r.TLS.ServerName != "example.com" {
			t.Errorf("gateway did not receive Host and TLS server name example.com")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer gateway.Close()
	values = privateWorkerEnv()
	values[workerChatAddr] = gateway.Listener.Addr().String()
	client, cfg, err := resolvePrivateWorker(envGetter(values))
	if err != nil || !client.Private() || cfg.Model.ID != values[workerChatModel] || cfg.Model.Endpoint.Token != nil {
		t.Fatalf("worker did not resolve its private endpoint and credential-free model: %v", err)
	}
	transport := cfg.Model.Endpoint.Transport.(*http.Transport)
	t.Cleanup(transport.CloseIdleConnections)
	// Trust the local fixture cert in place of the worker's system roots.
	// Leave the server name to the production transport and the request URL.
	roots := x509.NewCertPool()
	roots.AddCert(gateway.Certificate())
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{}
	}
	transport.TLSClientConfig.RootCAs = roots
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, cfg.Model.Endpoint.BaseURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := cfg.Model.Endpoint.Transport.RoundTrip(req)
	if err != nil {
		t.Fatalf("gateway's allocated Service IP was not dialed: %v", err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("gateway replied %s", res.Status)
	}
	req, err = http.NewRequestWithContext(t.Context(), http.MethodGet, "https://wrong-gateway.invalid", nil)
	if err != nil {
		t.Fatal(err)
	}
	bad, err := transport.RoundTrip(req)
	if bad != nil {
		bad.Body.Close()
	}
	var nameError x509.HostnameError
	if !errors.As(err, &nameError) {
		t.Fatalf("the same Service IP with the wrong TLS name must fail hostname verification; got %v", err)
	}
}

func TestS7PrivateWorkerRejectsPlaintextGateway(t *testing.T) {
	values := privateWorkerEnv()
	values[workerChatEndpoint] = "http://example.com"
	// runAgent resolves these settings before handing either client to the
	// worker loop. A successful resolution would permit plaintext chat.
	_, _, err := resolvePrivateWorker(envGetter(values))
	workerSettingError(t, err, workerChatEndpoint)
}

func TestS7PublicWorkerAliasAbsent(t *testing.T) {
	const path = "/agent/v1"
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "worker-alias-fixture")
	values := workerListenerEnv()
	claims := issuer.Claims("system:serviceaccount:dispatch:dispatch-command-worker", values[workerOIDCAudience])
	claims["iss"] = values[workerOIDCIssuer]
	token := issuer.Mint(t, key, claims)
	options := routes.AppContextOptions{WebDistDir: filepath.Dir(writeFile(t, "index.html", "<html>Dashboard</html>"))}
	router := routerFor(t, resolveWith(t, values), options)
	root := func(next http.Handler) http.Handler {
		return dispatchHandler(next, metrics.New(), nil, nil, clock.Deadline{}, natsHealth{}, nil, nil, "", nil, nil, issuers{}, nil)
	}
	probe := func(handler http.Handler) int {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"version":"agent/v1","call":"hello","body":{"instance":"private-loopback"}}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		return serve(handler, req).Code
	}

	// Inject a mounted but auth-gated alias behind the same production
	// root handler: its 401 must not count as absence.
	injected := http.NewServeMux()
	injected.HandleFunc("POST "+path, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	injected.Handle("/", router)
	if got := probe(root(injected)); got != http.StatusUnauthorized {
		t.Fatalf("injected auth-gated worker alias returned %d; want 401", got)
	}
	if got := probe(root(router)); got != http.StatusNotFound {
		t.Fatalf("production public handler returned %d for POST %s; want 404 (no worker alias)", got, path)
	}
}
