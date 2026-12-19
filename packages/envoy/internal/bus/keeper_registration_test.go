package bus

import (
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

// A bucket a program registers with its keeper after the connect (KeepBucket), as the listener
// registers the census bucket once its grant has let its store open it, is raised back to the
// deployment's copies by the keeper the connect started, beside the buckets WithKeptBuckets named:
// before the registration the keeper leaves it lowered, a second registration adds no second
// entry, and a bucket never registered stays lowered. The raise is logged as WithKeptBuckets'
// buckets' raises are.
func TestTheKeeperRaisesABucketRegisteredAfterItsStart(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	logs := captureLogs()
	const listed, registered, unregistered = "envoy_keeper_listed", "envoy_keeper_registered", "envoy_keeper_unregistered"
	client := startOnCluster(t, cluster, WithReplicas(3), WithKeptBuckets(listed), WithKeepInterval(testKeepInterval), WithLogger(logs.logger))
	for _, bucket := range []string{registered, unregistered} {
		if _, err := EnsureKeyValue(t.Context(), client.Conn, client.JS(), &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3}); err != nil {
			t.Fatalf("open %s at three copies: %v", bucket, err)
		}
		lowered := testnats.AwaitSettledStream(t, js, "KV_"+bucket).Config
		lowered.Replicas = 1
		testnats.UpdateStream(t, js, lowered)
	}
	oneCopy := func(info *nats.StreamInfo) bool { return info.Config.Replicas == 1 }
	heldFor(t, []*Client{client}, js, "KV_"+registered, "one copy before its registration", 3, oneCopy)
	if client.tracksBucket(registered) || client.tracksBucket(unregistered) {
		t.Fatal("an unregistered bucket is already covered by the grant refusal tracker")
	}

	client.KeepBucket(registered)
	client.KeepBucket(registered)
	if kept := client.keptBuckets(); !slices.Equal(kept, []string{listed, registered}) {
		t.Fatalf("the keeper keeps %v, want WithKeptBuckets' bucket and the registered one, each once", kept)
	}
	if !client.tracksBucket(listed) || !client.tracksBucket(registered) || client.tracksBucket(unregistered) {
		t.Fatal("grant refusal tracking must cover exactly the configured and dynamically registered buckets")
	}
	awaitKept(t, js, "KV_"+registered, "three copies once registered", func(info *nats.StreamInfo) bool { return info.Config.Replicas == 3 })
	heldFor(t, []*Client{client}, js, "KV_"+unregistered, "one copy", 3, oneCopy)

	raises := map[string]any{}
	for _, record := range logs.recordsWithMsg(t, "envoy nats keeper raised a bucket") {
		raises[fmt.Sprint(record["bucket"])] = record["replicas"]
	}
	if want := map[string]any{registered: "1 -> 3"}; !maps.Equal(raises, want) {
		t.Fatalf("the keeper's raises logged %v, want %v", raises, want)
	}
}
