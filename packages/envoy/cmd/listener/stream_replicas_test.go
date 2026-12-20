package main

import (
	"errors"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The listener's starts of the stream here go through listenerStreamOptions over the settings
// config.Load reads, as main's do, on an in-process three-server cluster (testnats.StartCluster),
// one per test, unless a test says single server: the drifts of one test take its cluster in turn.

// listenerSettings is the configuration config.Load reads with NATS_URLS naming urls, the
// cluster's own list, and ENVOY_NATS_REPLICAS and ENVOY_STREAM_MAX_BYTES as values names them, a
// setting values lacks unset. It reads those two as config.Load does (bus.ParseNATSReplicas,
// bus.ParseStreamMaxBytes), from values rather than from the process's environment, so the tests
// that build one run beside the others.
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

// startListenerStream is a listener start's connect, which reconciles the stream as main's does.
func startListenerStream(t *testing.T, cfg config.Service) *bus.Client {
	t.Helper()
	client, err := bus.ConnectOwningStream(cfg.NATSURLs, listenerStreamOptions(cfg)...)
	if err != nil {
		t.Fatalf("start the listener's stream with %d replicas and byte limit %d: %v", cfg.NATSReplicas, cfg.StreamMaxBytes, err)
	}
	t.Cleanup(client.Close)
	return client
}

// On an existing three-copy stream with a byte limit, DiscardOld and an id, a listener start whose
// settings are the deployment's (ENVOY_NATS_REPLICAS=3 and the byte limit) and whose stream differs
// in its subjects, its age or its duplicate window keeps the three copies, the byte limit and the
// id, and corrects the subjects, the age, the window and discard, to DiscardNew. The drifts share
// one cluster, one after another: each deletes the stream the drift before it left and creates
// its own deployed one, since the start reconciles the one stream every listener names.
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

// A listener start with ENVOY_NATS_REPLICAS=3 raises the R1 stream an earlier start at the default
// created, and the durable the listener's start created and bound on it (bindListenerDurable),
// which sets no replica count of its own, moves to three copies with it.
func TestRaisingTheStreamMovesTheListenersDurableToThreeCopies(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	js := cluster.JetStream(t)
	first := listenerSettings(t, cluster.URLs(), nil)
	client := startListenerStream(t, first)
	durable := bus.ListenerDurable(first.MachineID)
	// The bind is the listener's own (bindListenerDurable, main.go), at its deadline and at an
	// interval of 10 ms this test passes, rather than the single attempt startListenerSubscription
	// makes: a lookup of the durable is answered by whichever member of the cluster the client is
	// connected to, and for a moment after the stream is created that member can be one whose
	// applied metadata does not hold the new stream's assignment yet, which is answered "stream not
	// found". The start waits that out, so the test does, trying again within milliseconds rather
	// than main's 2 s; with nothing lagging it binds on the first attempt.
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

// On a single server with the default settings, the listener binary creates the stream, the
// Legion agent registry's bucket, the merge-state bucket (the GitHub route opens it once the
// durable binds), the spent-proof bucket (every listener opens it) and the census bucket (a
// listener that gives consumer delivery, as one on a server with no users does once it lists the
// session consumers, opens it) at one copy, and its next start creates and updates nothing. The
// buckets it copies (interests, role claims, sessions, known sessions, CI state; the GitHub route
// opens the last) it creates no more than a deployment's listener does: the server is provisioned
// with them before the first start (listenertest.Provision), as `envoy-infra buckets` provisions a
// deployment's, and the first start's writes are read from there on, so a create of one of them
// fails the test. The merge-state bucket and the census store open in the background, so each
// start waits for both lines before it stops the listener.
func TestADefaultListenerOnASingleServerCreatesEverythingAtOneCopyAndItsNextStartWritesNothing(t *testing.T) {
	t.Parallel()
	const machineID = "replicas-default"
	uri := testnats.URL(t)
	binary := cmdtest.Build(t, "envoy-listener")
	listenertest.Provision(t, uri, nil)
	streams := []string{bus.Stream, "KV_" + bus.LegionAgentBucket, "KV_" + bus.MergeStateBucket, "KV_" + bus.DPoPProofBucket, "KV_" + bus.CensusBucket}

	bustest.RequireFirstStartAtOneCopyAndNoSecondWrite(t, uri, streams, func() {
		t.Helper()
		listener := startListenerProcess(t, binary, uri, machineID,
			"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET=replicas-secret", "ENVOY_REVIEWER_APP_ID=1")
		listener.waitHealthy(t)
		listener.WaitForOutput(t, "listener merge state ready", "the census bucket is open")
		listener.Terminate(t)
		listener.WaitExit(t, "SIGTERM")
	})
}
