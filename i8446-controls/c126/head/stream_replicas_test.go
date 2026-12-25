package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
	client, err := bus.ConnectOwningStream(cfg.NATSURLs, append(listenerStreamOptions(cfg), startGuardAtGiveUp(t))...)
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
			var before natsgo.StreamConfig
			var held time.Time
			if drift.Name == c126Drift {
				before, held = c126HoldFirstElection(t, cluster, deployed)
			} else {
				cluster.CreateStream(t, deployed)
				before = testnats.AwaitSettledStream(t, js, bus.Stream).Config
			}

			startListenerStream(t, listenerSettings(t, cluster.URLs(), map[string]string{
				bus.ReplicasEnvVar:       "3",
				bus.StreamMaxBytesEnvVar: strconv.Itoa(bustest.StreamMaxBytes),
			}))
			if drift.Name == c126Drift {
				t.Logf("C-126: the start returned %s after the hold began", time.Since(held).Round(time.Millisecond))
			}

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

// C-126's forcing (INFRA-8446, an overlay of both arms, never committed): for the drift
// c126Drift, the stream is created with two members' vote requests of its new Raft group held
// (testnats.VoteRequest), so its first leader election waits c126HeldElection while the start runs.
const (
	c126Drift        = "no duplicate window"
	c126HeldElection = 45 * time.Second
)

func c126HoldFirstElection(t *testing.T, cluster *testnats.Cluster, deployed natsgo.StreamConfig) (natsgo.StreamConfig, time.Time) {
	t.Helper()
	if ok, why := testnats.VoteRequest.Exists(); !ok {
		t.Fatalf("C-126: the linked nats-server has no %s hook: %s", testnats.VoteRequest, why)
	}
	hooks := testnats.Hook(t)
	newStream := testnats.Where("a new stream's Raft group", func(e testnats.Event) bool { return strings.HasPrefix(e.Group, "S-") })
	votes := []*testnats.Hold{hooks.Hold(testnats.VoteRequest, newStream), hooks.Hold(testnats.VoteRequest, newStream)}
	t.Cleanup(func() {
		for _, vote := range votes {
			vote.Release()
		}
	})
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	create, err := conn.JetStream(natsgo.MaxWait(2 * c126HeldElection))
	if err != nil {
		t.Fatalf("C-126: open JetStream: %v", err)
	}
	go func() {
		_, err := create.AddStream(&deployed)
		fmt.Printf("C-126: the held create answered: %v\n", err)
	}()
	group, copies := "", map[string]bool{}
	for _, vote := range votes {
		event := vote.Reached(t)
		if group != "" && event.Group != group {
			t.Fatalf("C-126: the holds parked votes of groups %s and %s, want the new stream's one group", group, event.Group)
		}
		group = event.Group
		copies[event.Server] = true
	}
	if len(copies) != len(votes) {
		t.Fatalf("C-126: the holds parked the votes of %s on %v, want %d members", group, copies, len(votes))
	}
	held := time.Now()
	t.Logf("FORCED C-126: the first leader election of %s held on %d members for %s", group, len(copies), c126HeldElection)
	time.AfterFunc(c126HeldElection, func() {
		for _, vote := range votes {
			vote.Release()
		}
		fmt.Printf("C-126: released the held votes of %s after %s\n", group, time.Since(held).Round(time.Millisecond))
	})
	return deployed, held
}
