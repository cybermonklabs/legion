package main

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

func listenerSettings(t *testing.T, urls []string, values map[string]string) config.Service {
	t.Helper()
	replicas, err := bus.ParseNATSReplicas(values[bus.ReplicasEnvVar])
	if err != nil {
		t.Fatalf("read the listener's replicas: %v", err)
	}
	maxBytes, err := bus.ParseStreamMaxBytes(values[bus.StreamMaxBytesEnvVar])
	if err != nil {
		t.Fatalf("read the listener's stream byte limit: %v", err)
	}
	return config.Service{MachineID: "replicas-test", NATSURLs: urls, NATSReplicas: replicas, StreamMaxBytes: maxBytes}
}

func startListenerStream(t *testing.T, cfg config.Service) *bus.Client {
	t.Helper()
	client, err := bus.ConnectOwningStream(cfg.NATSURLs, listenerStreamOptions(cfg)...)
	if err != nil {
		t.Fatalf("start the listener's stream with %d replicas and byte limit %d: %v", cfg.NATSReplicas, cfg.StreamMaxBytes, err)
	}
	t.Cleanup(client.Close)
	return client
}

func TestAListenerStartKeepsAThreeCopyStreamsCopiesByteLimitAndIDAsItCorrectsTheStream(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	js := cluster.JetStream(t)
	for _, drift := range bustest.StreamDrifts() {
		t.Run(drift.Name, func(t *testing.T) {
			if err := js.DeleteStream(bus.Stream); err != nil && !errors.Is(err, natsgo.ErrStreamNotFound) {
				t.Fatalf("delete the stream the drift before this one left: %v", err)
			}
			deployed := bustest.DeployedThreeCopyStream(drift.Change)
			cluster.CreateStream(t, deployed)
			before := testnats.AwaitSettledStream(t, js, bus.Stream).Config

			startListenerStream(t, listenerSettings(t, cluster.URLs(), map[string]string{
				bus.ReplicasEnvVar:       "3",
				bus.StreamMaxBytesEnvVar: strconv.Itoa(bustest.StreamMaxBytes),
			}))

			bustest.RequireKeptThreeCopyStream(t, before, testnats.AwaitSettledStream(t, js, bus.Stream))
		})
	}
}

func TestRaisingTheStreamMovesTheListenersDurableToThreeCopies(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	js := cluster.JetStream(t)
	first := listenerSettings(t, cluster.URLs(), nil)
	client := startListenerStream(t, first)
	durable := bus.ListenerDurable(first.MachineID)
	if _, err := bindListenerDurable(testwait.Context(t), clock.Real(), client, durable, func(*natsgo.Msg) {},
		listenerRigLogger(t, "durable bind"), 10*time.Millisecond, durableBindDeadline, nil); err != nil {
		t.Fatalf("create and bind the listener's durable: %v", err)
	}
	if info := testnats.AwaitSettledStream(t, js, bus.Stream); info.Config.Replicas != 1 || testnats.Copies(info.Cluster) != 1 {
		t.Fatalf("the default start's stream has replicas %d with %d copies, want 1", info.Config.Replicas, testnats.Copies(info.Cluster))
	}

	startListenerStream(t, listenerSettings(t, cluster.URLs(), map[string]string{bus.ReplicasEnvVar: "3"}))

	if info := testnats.AwaitSettledStream(t, js, bus.Stream); info.Config.Replicas != 3 || testnats.Copies(info.Cluster) != 3 {
		t.Fatalf("stream replicas = %d with %d copies after the raise, want 3", info.Config.Replicas, testnats.Copies(info.Cluster))
	}
	testnats.AwaitConsumerCopies(t, js, bus.Stream, durable, 3)
}

func TestADefaultListenerOnASingleServerCreatesEverythingAtOneCopyAndItsNextStartWritesNothing(t *testing.T) {
	t.Parallel()
	const machineID = "replicas-default"
	uri := testnats.URL(t)
	binary := cmdtest.Build(t, "envoy-listener")
	listenertest.Provision(t, uri, nil)
	streams := []string{bus.Stream, "KV_" + bus.LegionAgentBucket, "KV_" + bus.MergeStateBucket, "KV_" + bus.DPoPProofBucket}

	bustest.RequireFirstStartAtOneCopyAndNoSecondWrite(t, uri, streams, func() {
		t.Helper()
		listener := startListenerProcess(t, binary, uri, machineID,
			"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET=replicas-secret", "ENVOY_REVIEWER_APP_ID=1")
		listener.waitHealthy(t)
		listener.WaitForOutput(t, "listener merge state ready")
		listener.Terminate(t)
		listener.WaitExit(t, "SIGTERM")
	})
}
