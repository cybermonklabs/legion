package main

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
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
		workerChatEndpoint: "http://gateway.invalid", workerChatAddr: "127.0.0.1:8000",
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
		"DISPATCH_CHAT_TOKENS_PER_MINUTE": func(t *testing.T) {
			if state := workerFixtureState(t, nil); state.boot.Answerer.TokensPerMinute != 1_000_000 {
				t.Fatal("the endpoint quota did not reach the answerer used by the fixture")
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

func workerFixtureState(t *testing.T, override map[string]string) *startupState {
	t.Helper()
	values := endpointChatEnvironment(map[string]string{
		"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_HOOKS": "1", "DISPATCH_CHAT_TOKENS_PER_MINUTE": "1000000",
	})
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

	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "gateway.invalid" {
			t.Errorf("gateway Host = %q, want the configured name, not the dial address", r.Host)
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
}
