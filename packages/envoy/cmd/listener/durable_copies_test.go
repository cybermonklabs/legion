package main

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The listener's own durable on the notification stream keeps the stream's three copies on file
// storage (dispatch://INFRA-7052, R6). startListenerSubscription makes it naming no copies and no
// storage of its own, so nats-server gives it its stream's: on a three-server cluster whose stores
// the provisioning step made at three copies on file (bustest.ProvisionedWith), the durable it
// makes is read back with a leader and two other peers, and not in memory. internal/bus's
// TestEveryDurableEnvoyMakesKeepsThreeFileCopies reads every other durable Envoy makes; this one
// is made here, outside that package. Its control there makes a durable at one copy and reads one,
// so the read tells the counts apart.
func TestTheListenersDurableKeepsThreeFileCopies(t *testing.T) {
	t.Parallel()
	cluster := testnats.LargeFileStoreLimit.StartCluster(t, 3)
	client := bustest.ProvisionedWith(t, cluster.URL(), []testnats.ProvisionOption{testnats.WithReplicas(3)})
	cluster.AwaitStream(t, bus.Stream, contracts.LegacyAgentSubject("ses_listener_three_copies"))

	admin := testnats.Connect(t, cluster.URL())
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on the cluster: %v", err)
	}
	stream, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read stream %s: %v", bus.Stream, err)
	}
	if stream.Config.Storage != natsgo.FileStorage || stream.Config.Replicas != 3 {
		t.Fatalf("stream %s keeps %d copies on %v, want 3 on file", bus.Stream, stream.Config.Replicas, stream.Config.Storage)
	}

	const consumer = "listener-three-copies"
	subscription, err := startListenerSubscription(client, consumer, func(msg *natsgo.Msg) { _ = msg.Ack() })
	if err != nil {
		t.Fatalf("make the listener's durable %s: %v", consumer, err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })

	type reading struct {
		leader string
		peers  int
		memory bool
		err    error
	}
	read := testwait.Until(t, "the listener's durable to name a leader and two other peers", func() (reading, bool) {
		info, err := js.ConsumerInfo(bus.Stream, consumer)
		if err != nil || info.Cluster == nil {
			return reading{err: err}, false
		}
		r := reading{leader: info.Cluster.Leader, peers: len(info.Cluster.Replicas), memory: info.Config.MemoryStorage}
		return r, r.leader != "" && r.peers == 2
	})
	if read.memory {
		t.Fatalf("the listener's durable %s keeps its state in memory, want its stream's file storage", consumer)
	}
}
