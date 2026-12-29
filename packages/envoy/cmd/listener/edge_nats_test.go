package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/fixtureenv"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

const edgeProject = "PRIV"

func startEdgeListenerProcess(t *testing.T, binary, uri, machineID, projects, brokerURL, accountToken string, env ...string) *listenerProcess {
	t.Helper()
	held := cmdtest.HoldPort(t)
	account := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(account, []byte(accountToken), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary)
	cmd.Env = append([]string{
		"PORT=" + strconv.Itoa(held.Port),
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=" + machineID,
		"NATS_URLS=" + uri,
		config.EdgeProjectsEnvVar + "=" + projects,
		EnvBrokerURL + "=" + brokerURL,
		EnvBrokerAccountTokenFile + "=" + account,
		EnvPublicURL + "=http://127.0.0.1:" + strconv.Itoa(held.Port),
	}, env...)
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	return &listenerProcess{Process: cmdtest.Start(t, "the edge listener "+machineID, cmd), port: held.Port}
}

func TestTheEdgeRefusesToStartWithoutTheStream(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	uri := testnats.URL(t)
	broker := ciphertokentest.NewStubBroker(t)

	refused := startEdgeListenerProcess(t, binary, uri, "edge-no-stream", edgeProject, broker.Server.URL, edgeAccountToken)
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

	started := startEdgeListenerProcess(t, binary, uri, "edge-with-stream", edgeProject, broker.Server.URL, edgeAccountToken)
	started.waitHealthy(t)
	if output := started.Output.String(); strings.Contains(output, "role lane subscribed") || !strings.Contains(output, "role lane not subscribed") {
		t.Fatalf("the edge listener opened a role lane, or did not say it opened none:\n%s", output)
	}
}

func TestAnEdgeListenersClientRunsTheConsumerNamingMode(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv.
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(string(mode), func(t *testing.T) {
			t.Setenv("ENVOY_MACHINE_ID", "edge-naming-mode")
			t.Setenv("NATS_URLS", testnats.URL(t))
			t.Setenv(consumernames.ModeEnvVar, string(mode))
			t.Setenv(config.EdgeProjectsEnvVar, edgeProject)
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
			cfg.ConsumerNames = consumernames.ModeFixed
			if mode == consumernames.ModeFixed {
				cfg.ConsumerNames = consumernames.ModeFresh
			}
			delivery, err := startSessionDelivery(cfg, 0, owning, logging.NewWithWriter("test", io.Discard), nil, newNATSStart(listenerCredentialWait))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(delivery.close)
			if delivery.consumers.Fresh() != (cfg.ConsumerNames == consumernames.ModeFresh) {
				t.Fatalf("sessions followed the service connection's %s mode, not their configured %s", mode, cfg.ConsumerNames)
			}
		})
	}
}

func TestTheOwningAndTheEdgeListenersClientsExportTheHandoverRecordsUnreadableSeriesAtZero(t *testing.T) {
	t.Parallel()
	const series = `envoy_unreadable_subject_total{stream="` + bus.Stream + `",writer="handover_record"} 0`
	cfg := config.Service{NATSURLs: []string{testnats.URL(t)}}
	for _, listener := range []struct {
		name string
		edge *edgeGrant
	}{
		{"the listener that owns the stream", nil},
		{"the edge listener", testEdgeGrant(t, metrics.New())},
	} {
		registry := metrics.New()
		start := newNATSStart(listenerCredentialWait)
		start.extra = []bus.ConnectOption{bus.WithUnreadableSubjects(bus.RegisterUnreadableSubjects(registry), "listener")}
		client, err := connectListenerBus(cfg, listener.edge, listenerTryInstance, start)
		if err != nil {
			t.Fatalf("connect %s: %v", listener.name, err)
		}
		t.Cleanup(client.Close)
		if exported := string(registry.Text("envoy_unreadable_subject_total")); !slices.Contains(strings.Split(exported, "\n"), series) {
			t.Fatalf("%s's client exports %q, want the handover record's series at 0 from its start (%s)", listener.name, exported, series)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestADottedEdgeMachineIDStartsUnderItsSpelledPrefix(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv.
	const (
		machineID = "host.example.internal"
		prefix    = "_INBOX_envoy_edge_host%2Eexample%2Einternal"
	)
	edge, err := newEdgeGrant(machineID, []string{edgeProject}, metrics.New())
	if err != nil {
		t.Fatalf("newEdgeGrant(%q, [%s]): %v", machineID, edgeProject, err)
	}
	grant, err := natsgrant.Edge(machineID, []string{edgeProject})
	if err != nil {
		t.Fatalf("natsgrant.Edge(%q, [%s]): %v", machineID, edgeProject, err)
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
	if refused, err := newEdgeGrant("host example", []string{edgeProject}, metrics.New()); err == nil || refused != nil || !strings.Contains(err.Error(), "edge mode") {
		t.Fatalf("newEdgeGrant(host example, [%s]) = %v, %v; want no grant and a refusal naming edge mode", edgeProject, refused, err)
	}
}
