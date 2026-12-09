package main

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// The topology makes the listener state bucket with the listener's age and settings, so the
// listener's open needs neither a stream create nor an update.
func TestApplyMakesTheListenerStateBucketAsItsListenerOpensIt(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	cluster := testnats.StartCluster(t, 3)
	url := cluster.Servers[0].URL()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	updater, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open update-only JetStream: %v", err)
	}
	stream := "KV_" + bus.ListenerStateBucket
	var row []topology.Store
	for _, store := range topology.Declared() {
		if store.Name() == stream {
			row = append(row, store)
		}
	}
	if len(row) != 1 {
		t.Fatalf("topology.Declared() holds %d rows named %s, want 1", len(row), stream)
	}
	if _, err := reconcile.Apply(ctx, js, updater, row, reconcile.FixedNames); err != nil {
		t.Fatalf("apply the topology's row of %s: %v", stream, err)
	}
	cluster.AwaitStream(t, stream, "$KV."+bus.ListenerStateBucket+".topology-settled")
	info, err := js.StreamInfo(stream, natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("read the listener state stream: %v", err)
	}
	if info.Config.MaxAge != 20*time.Minute {
		t.Fatalf("after Apply %s has MaxAge %s, want 20m0s", stream, info.Config.MaxAge)
	}

	watch := testnats.Connect(t, url)
	t.Cleanup(watch.Close)
	writes := make(chan *natsgo.Msg, 16)
	for _, subject := range []string{"$JS.API.STREAM.CREATE.>", "$JS.API.STREAM.UPDATE.>"} {
		if _, err := watch.ChanSubscribe(subject, writes); err != nil {
			t.Fatalf("watch %s: %v", subject, err)
		}
	}
	if err := watch.FlushWithContext(ctx); err != nil {
		t.Fatalf("start the stream write watch: %v", err)
	}
	// Once #2404 merges, this open becomes ensureAgedBucket(ctx, conn, js,
	// bus.ListenerStateBucket, 3, listenerStateMaxAge).
	if _, err := bus.EnsureKeyValue(ctx, conn, js, &natsgo.KeyValueConfig{
		Bucket: bus.ListenerStateBucket, History: 1, TTL: 20 * time.Minute,
		Storage: natsgo.FileStorage, Replicas: 3,
	}); err != nil {
		t.Fatalf("open the bucket as the listener does: %v", err)
	}
	// Both connections use the same member. It queues the watch's copy of a request before
	// JetStream answers, so this flush puts every write the completed open sent in writes.
	if err := watch.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the stream write watch: %v", err)
	}
	select {
	case msg := <-writes:
		t.Fatalf("the listener's open sent %s, want no stream create or update", msg.Subject)
	default:
	}
}
