//go:build odatrace && unix

// The forced-order row of the coverage check on a three-member cluster: it holds the hooked
// nats-server where the durable's leader, a follower of the stream, has not stored a message the
// stream's leader acknowledged, the order the cluster's own scheduling gives only sometimes.
// packages/envoy/scripts/forced-order.sh runs it.

package main

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// TestForcedOrderCoverageWaitsForAMessageItsDurablesLeaderHasNotStored: the coverage check covers
// no message the durable has not delivered while the durable's leader has not stored it. In that
// window the leader answers nothing pending, nothing awaiting an acknowledgement and nothing
// delivered, and the stream's last sequence already holds the message.
func TestForcedOrderCoverageWaitsForAMessageItsDurablesLeaderHasNotStored(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook), a process-wide
	// CompareAndSwap that refuses a second test hooking the server at once.
	cluster := testnats.StartCluster(t, 3)
	hooks := testnats.Hook(t)
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: streamName, Subjects: []string{"notifications.>"}, Storage: nats.FileStorage, Replicas: 3, Metadata: map[string]string{bus.StreamIDMetadataKey: "forced-order"}}); err != nil {
		t.Fatal(err)
	}
	cluster.AwaitStreamApplied(t, "$G", streamName)
	if _, err := js.AddConsumer(streamName, &nats.ConsumerConfig{Durable: "event-store", DeliverPolicy: nats.DeliverAllPolicy, AckPolicy: nats.AckExplicitPolicy, FilterSubjects: captureFilters, AckWait: 10 * time.Second}); err != nil {
		t.Fatal(err)
	}
	durableLeader := func() int {
		info, err := js.ConsumerInfo(streamName, "event-store")
		if err != nil || info.Cluster == nil {
			return -1
		}
		return cluster.Member(info.Cluster.Leader)
	}
	waitUntil(t, "the durable's leader", 30*time.Second, func() bool { return durableLeader() >= 0 })
	held := durableLeader()
	cluster.MoveStreamLeader(t, streamName, (held+1)%len(cluster.Servers))
	if got := durableLeader(); got != held {
		t.Fatalf("the durable's leader moved from %s to member %d with the stream's leader", cluster.Name(held), got)
	}

	replica := newFakeCluster(t).replica("first")
	client, err := bus.Connect(cluster.URLs(), bus.WithName("event-store-forced-order"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	w := writer{js: js, stored: client.NextStoredMessage, clickhouse: clickhouse{urls: []string{replica.URL()}, client: &http.Client{Timeout: 30 * time.Second}}}
	identifyReplicas(t, &w)
	w.stream = checkpointKey("forced-order")
	ctx := context.Background()

	hold := hooks.Hold(testnats.StreamApply, testnats.OnServer(cluster.Servers[held]), testnats.Stream(streamName),
		testnats.Where("sequence 1", func(e testnats.Event) bool { return e.Seq == 1 && !e.Recovering }))
	publishAll(t, js, "notifications.legion.p.state", "held-1")
	t.Logf("held %s", hold.Reached(t))
	consumer, err := js.ConsumerInfo(streamName, "event-store")
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.StreamInfo(streamName)
	if err != nil {
		t.Fatal(err)
	}
	if consumer.Cluster == nil || consumer.Cluster.Leader != cluster.Name(held) || consumer.NumPending != 0 || consumer.NumAckPending != 0 ||
		consumer.Delivered.Stream != 0 || stream.State.LastSeq != 1 || stream.Cluster == nil || stream.Cluster.Leader == cluster.Name(held) {
		t.Fatalf("with %s's store of sequence 1 held, the durable answers %+v and the stream %+v, want the durable led by %s with nothing pending, awaiting an acknowledgement or delivered, and the stream led elsewhere through sequence 1: the hold did not make the order",
			cluster.Name(held), consumer, stream.State, cluster.Name(held))
	}
	if err := w.checkCoverage(ctx); err != nil {
		t.Fatal(err)
	}
	if w.covered != 0 || replica.own().Covered != 0 {
		t.Fatalf("covered through %d, stored %d, while the durable's leader %s had not stored held-1, sequence 1, and so had not delivered it",
			w.covered, replica.own().Covered, cluster.Name(held))
	}

	// Control: once the leader stores the message, the durable delivers it, and after its insert the
	// check covers it.
	hold.Release()
	sub, err := js.PullSubscribe("", "", nats.Bind(streamName, "event-store"))
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := sub.Fetch(1, nats.MaxWait(30*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.insertAndAck(ctx, msgs); err != nil {
		t.Fatal(err)
	}
	if err := w.checkCoverage(ctx); err != nil {
		t.Fatal(err)
	}
	if w.covered != 1 || replica.raws()["held-1"] != 1 {
		t.Fatalf("covered through %d with held-1 stored %d times after its delivery, want 1 and once", w.covered, replica.raws()["held-1"])
	}
}
