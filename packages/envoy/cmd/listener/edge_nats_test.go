package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/fixtureenv"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

const edgeProject = "PRIV"

func startEdgeListenerProcess(t *testing.T, binary, uri, machineID, dispatchURL string, env ...string) *listenerProcess {
	t.Helper()
	held := cmdtest.HoldPort(t)
	cmd := exec.Command(binary)
	cmd.Env = append([]string{
		"PORT=" + strconv.Itoa(held.Port),
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=" + machineID,
		"NATS_URLS=" + uri,
		config.EdgeDispatchURLEnvVar + "=" + dispatchURL,
	}, env...)
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	return &listenerProcess{Process: cmdtest.Start(t, "the edge listener "+machineID, cmd), port: held.Port}
}

func serveEdgeIdentity(t *testing.T, tokens map[string]edgeTokenAnswer) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/whoami", func(w http.ResponseWriter, r *http.Request) {
		raw, bearer := strings.CutPrefix(r.Header.Get("Authorization"), bearerPrefix)
		answer, known := tokens[raw]
		if !bearer || !known {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func TestEdgeStartupGateRefusesBeforeAdmittingAnAgentToken(t *testing.T) {
	t.Parallel()
	token := testAgentToken()
	dispatch := serveEdgeIdentity(t, map[string]edgeTokenAnswer{
		token: {Kind: "agent", Owner: "person@example.com", TokenID: "startup-token", Projects: []string{edgeProject}},
	})
	logger := logging.NewWithWriter("edge-startup-test", io.Discard)
	gate := newStartingGate("v1", logger)
	handler := v1API(listenerAPIAuth{
		edgeTokens: agenttoken.New(agenttoken.Options{DispatchURL: dispatch.URL, HTTPClient: dispatch.Client()}),
		logger:     logger,
	}, gate)

	const path, invalid = "/v1/sessions", "not-an-agent-token"
	call := func(raw string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, edgeAgentRequest(http.MethodGet, raw, path, ""))
		return response
	}
	if response := call(invalid); response.Code != http.StatusServiceUnavailable {
		t.Fatalf("closed gate with an invalid token: %d %s, want 503", response.Code, response.Body.String())
	}
	routes := http.NewServeMux()
	routes.Handle("GET "+path, noContent)
	gate.open(routes)
	if response := call(invalid); response.Code != http.StatusUnauthorized || !strings.Contains(response.Body.String(), "agent_token_required") {
		t.Fatalf("open gate with an invalid token: %d %s, want 401 agent_token_required", response.Code, response.Body.String())
	}
	if response := call(token); response.Code != http.StatusNoContent {
		t.Fatalf("open gate with the accepted agent token: %d %s, want 204", response.Code, response.Body.String())
	}
}

// An edge listener reads the stream and never creates it, so its start ends, naming the stream,
// on a server that holds none, and it starts on the same server once a shared listener, which
// owns the stream, has created it.
func TestTheEdgeRefusesToStartWithoutTheStream(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	uri := testnats.URL(t)
	const dispatchURL = "https://dispatch.example"
	refused := startEdgeListenerProcess(t, binary, uri, "edge-no-stream", dispatchURL)
	refused.WaitExit(t, "its start")
	output := refused.Output.String()
	if code := refused.Cmd.ProcessState.ExitCode(); code != 1 {
		t.Fatalf("the edge listener exited %d on a server with no stream, want 1:\n%s", code, output)
	}
	if want := "the server holds no " + bus.Stream + " stream, and an edge listener may not create it"; !strings.Contains(output, want) {
		t.Fatalf("the edge listener's start did not end naming the missing stream (%q):\n%s", want, output)
	}

	shared := startListenerProcess(t, binary, uri, "shared-makes-the-stream")
	shared.waitHealthy(t)
	shared.Terminate(t)
	shared.WaitExit(t, "SIGTERM")

	started := startEdgeListenerProcess(t, binary, uri, "edge-with-stream", dispatchURL)
	started.waitHealthy(t)
	if output := started.Output.String(); strings.Contains(output, "role lane subscribed") || !strings.Contains(output, "role lane not subscribed") {
		t.Fatalf("the edge listener opened a role lane, or did not say it opened none:\n%s", output)
	}
}

// An edge listener's main client runs the process's consumer naming mode (ENVOY_CONSUMER_NAMES),
// as every other listener's does, so its durable and its sessions' consumers, whose connection
// takes the mode from this client (connectSessionDelivery), are named by the mode its start logs.
// The client of the listener that owns the stream, which takes the mode through
// listenerStreamOptions, is read beside it under the same settings.
func TestAnEdgeListenersClientRunsTheConsumerNamingMode(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv.
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(string(mode), func(t *testing.T) {
			t.Setenv("ENVOY_MACHINE_ID", "edge-naming-mode")
			t.Setenv("NATS_URLS", testnats.URL(t))
			t.Setenv(consumernames.ModeEnvVar, string(mode))
			t.Setenv(config.EdgeDispatchURLEnvVar, "https://dispatch.example")
			for _, name := range []string{bus.ReplicasEnvVar, bus.StreamMaxBytesEnvVar, bus.ListenerRoleEnvVar} {
				fixtureenv.Unset(t, name)
			}
			cfg, err := config.Load(9020)
			if err != nil {
				t.Fatalf("load the edge listener's settings: %v", err)
			}
			owning, err := connectListenerBus(cfg, nil, listenerTryInstance, newNATSStart(listenerCredentialWait))
			if err != nil {
				t.Fatalf("connect the listener that owns the stream: %v", err)
			}
			t.Cleanup(owning.Close)
			edge, err := connectListenerBus(cfg, testEdgeGrant(t, metrics.New()), listenerTryInstance, newNATSStart(listenerCredentialWait))
			if err != nil {
				t.Fatalf("connect the edge listener: %v", err)
			}
			t.Cleanup(edge.Close)
			if got := owning.ConsumerNames(); got != mode {
				t.Errorf("the client that owns the stream runs %s names, want %s, the mode %s sets", got, mode, consumernames.ModeEnvVar)
			}
			if got := edge.ConsumerNames(); got != mode {
				t.Errorf("the edge listener's client runs %s names, want %s, the mode %s sets", got, mode, consumernames.ModeEnvVar)
			}
		})
	}
}

// Starting with no stream requires a working inbox: the server must be able to return the
// missing-stream reply under the granted, percent-encoded prefix.
func TestADottedEdgeMachineIDStartsUnderItsSpelledPrefix(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv.
	const (
		machineID = "host.example.internal"
		prefix    = "_INBOX_envoy_edge_host%2Eexample%2Einternal"
	)
	edge, err := newEdgeGrant(machineID, metrics.New())
	if err != nil {
		t.Fatalf("newEdgeGrant(%q): %v", machineID, err)
	}
	grant, err := natsgrant.Edge(machineID)
	if err != nil {
		t.Fatalf("natsgrant.Edge(%q): %v", machineID, err)
	}
	if edge.inboxPrefix != prefix || grant.Subscribe[0] != prefix+".>" {
		t.Fatalf("the start's inbox prefix is %q and the grant subscribes %q, want %q under both", edge.inboxPrefix, grant.Subscribe[0], prefix)
	}
	seed, public := testnats.User(t)
	_, uri := testnats.StartConfig(t, testnats.GrantedUsersConfig(testnats.StaticUser{NKey: public, Publish: grant.Publish, Subscribe: grant.Subscribe}), []string{"-js"}, false)
	t.Setenv(bus.NkeySeedEnvVar, seed)
	client, err := connectListenerBus(config.Service{NATSURLs: []string{uri}}, edge, listenerTryInstance, newNATSStart(listenerCredentialWait))
	if err == nil {
		client.Close()
		t.Fatal("the edge's start connected on a server with no stream")
	}
	if want := "the server holds no " + bus.Stream + " stream"; !strings.Contains(err.Error(), want) {
		t.Fatalf("the edge's start ended with %q, want it to name the missing stream (%q): its read was not answered under %s", err, want, prefix)
	}
	if refused, err := newEdgeGrant("host example", metrics.New()); err == nil || refused != nil || !strings.Contains(err.Error(), "edge mode") {
		t.Fatalf("newEdgeGrant(host example) = %v, %v; want no grant and a refusal naming edge mode", refused, err)
	}
}
