package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/config"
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
	client, err := bus.ConnectOwningStream(cfg.NATSURLs, heldClient(t, listenerStreamOptions(cfg)...)...)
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
	// Bind before the stream exists, so the first real attempt must fail and arm a retry.
	// The stream is created and its metadata is readable before the test moves that retry.
	client, err := bus.Connect(first.NATSURLs, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the listener before its stream exists: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	durable := bus.ListenerDurable(first.MachineID)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	clk := clocktest.New(time.Unix(0, 0))
	retryAt := clk.Now().Add(durableBindInterval)
	done := make(chan bindOutcome, 1)
	finished := make(chan struct{})
	logger := listenerRigLogger(t, "durable bind")
	go func() {
		defer close(finished)
		bind, err := bindListenerDurable(ctx, clk, client, durable, func(*natsgo.Msg) {},
			logger, durableBindInterval, durableBindDeadline)
		done <- bindOutcome{bind, err}
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the durable bind to return after cancellation", finished)
	})
	awaitBindRetry(t, clk, done, retryAt, "the bind's retry after the absent stream refused its first attempt")
	startListenerStream(t, first)
	testwait.Until(t, "the bind connection to read the new stream's consumer metadata", func() (string, bool) {
		_, err := client.JS().ConsumerInfo(bus.Stream, durable, natsgo.Context(ctx))
		return fmt.Sprint(err), errors.Is(err, natsgo.ErrConsumerNotFound)
	})
	clk.Set(retryAt)
	outcome := testwait.Receive(t, "the listener's durable to bind after the held retry", done)
	if outcome.err != nil {
		t.Fatalf("create and bind the listener's durable after the held retry: %v", outcome.err)
	}
	if outcome.bind.attempts != 2 || outcome.bind.waited != durableBindInterval || !client.SubOK() {
		t.Fatalf("the durable bind is %+v, SubOK %t; want the absent-stream refusal and one successful retry after %s", outcome.bind, client.SubOK(), durableBindInterval)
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

// On a single server with the default settings, the listener binary creates the stream and its
// seven buckets (interests, role claims, sessions, known sessions, the Legion agent registry, CI
// state, the spent-proof bucket; every listener opens the spent-proof bucket, and the GitHub route
// opens CI state) at one copy, and its next start creates and updates
// nothing.
func TestADefaultListenerOnASingleServerCreatesEverythingAtOneCopyAndItsNextStartWritesNothing(t *testing.T) {
	t.Parallel()
	const machineID = "replicas-default"
	uri := testnats.URL(t)
	binary := cmdtest.Build(t, "envoy-listener")
	streams := []string{bus.Stream, "KV_" + bus.InterestBucket, "KV_" + bus.RoleClaimBucket, "KV_" + bus.SessionBucket, "KV_" + bus.KnownSessionBucket, "KV_" + bus.LegionAgentBucket, "KV_" + bus.CIStateBucket, "KV_" + bus.DPoPProofBucket}

	bustest.RequireFirstStartAtOneCopyAndNoSecondWrite(t, uri, streams, func() {
		t.Helper()
		listener := startListenerProcess(t, binary, uri, machineID,
			"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET=replicas-secret", "ENVOY_REVIEWER_APP_ID=1")
		listener.waitHealthy(t)
		listener.Terminate(t)
		listener.WaitExit(t, "SIGTERM")
	})
}
