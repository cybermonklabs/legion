package bus

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestABucketStreamIsCreatedAsNatsGoCreatesIt(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	conn, err := nats.Connect(uri)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	watcher, err := nats.Connect(uri)
	if err != nil {
		t.Fatalf("connect the watcher: %v", err)
	}
	t.Cleanup(watcher.Close)
	start := time.Unix(1_700_000_000, 0)
	for index, row := range []struct {
		name   string
		config func(bucket string) *nats.KeyValueConfig
	}{
		{"the fields a start sets", func(bucket string) *nats.KeyValueConfig {
			return &nats.KeyValueConfig{Bucket: bucket, TTL: time.Hour, Storage: nats.MemoryStorage, Replicas: 1}
		}},
		{"every scalar field, a short age among them", func(bucket string) *nats.KeyValueConfig {
			return &nats.KeyValueConfig{Bucket: bucket, Description: "described", History: 5, TTL: 30 * time.Second, MaxBytes: 1 << 20, MaxValueSize: 1024, Storage: nats.FileStorage, Compression: true}
		}},
		{"a republish", func(bucket string) *nats.KeyValueConfig {
			return &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, RePublish: &nats.RePublish{Source: ">", Destination: "republished." + bucket + ".>"}}
		}},
		{"a mirror", func(bucket string) *nats.KeyValueConfig {
			return &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, Mirror: &nats.StreamSource{Name: bucket + "_origin", OptStartTime: &start}}
		}},
		{"sources", func(bucket string) *nats.KeyValueConfig {
			return &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, Sources: []*nats.StreamSource{{Name: bucket + "_one"}, {Name: "KV_" + bucket + "_two"}}}
		}},
		{"a placement the server cannot meet", func(bucket string) *nats.KeyValueConfig {
			return &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, Placement: &nats.Placement{Cluster: "nowhere"}}
		}},
		{"a history past the most nats.go takes", func(bucket string) *nats.KeyValueConfig {
			return &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, History: nats.KeyValueMaxHistory + 1}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			bucket := fmt.Sprintf("envoy_create_as_natsgo_%d", index)
			stream := "KV_" + bucket
			creates, err := watcher.SubscribeSync(jsAPI("STREAM.CREATE", stream))
			if err != nil {
				t.Fatalf("watch the stream's creates: %v", err)
			}
			updates, err := watcher.SubscribeSync(jsAPI("STREAM.UPDATE", stream))
			if err != nil {
				t.Fatalf("watch the stream's updates: %v", err)
			}
			if err := watcher.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the watcher: %v", err)
			}
			t.Cleanup(func() { _ = js.DeleteStream(stream) })

			_, natsFirst := js.CreateKeyValue(row.config(bucket))
			_, ours := createBucketStream(t.Context(), conn, js, row.config(bucket))
			_, natsSecond := js.CreateKeyValue(row.config(bucket))
			awaitRequestMarker(t, conn, watcher)

			if natsFirst == nil {
				if !sameErrorText(ours, natsSecond) {
					t.Fatalf("createBucketStream over the stream nats.go created = %v, want nats.go's own second create's answer, %v", ours, natsSecond)
				}
				requireSameRequests(t, "create", creates, 3)
				requireSameRequests(t, "update", updates, 0, 2)
				return
			}
			if !sameErrorText(ours, natsFirst) || !sameErrorText(natsSecond, natsFirst) {
				t.Fatalf("the creates nats.go refused answered nats.go %v and %v, createBucketStream %v, want one answer", natsFirst, natsSecond, ours)
			}
			if errors.Is(natsFirst, nats.ErrHistoryToLarge) {
				requireSameRequests(t, "create", creates, 0)
				return
			}
			requireSameRequests(t, "create", creates, 3)
		})
	}

	t.Run("a connection that has not connected is refused ErrNoServerVersion before any send", func(t *testing.T) {
		client, err := Connect([]string{"nats://127.0.0.1:1"}, WithEnvironment(testnats.SeedOnly("")), WithConnectInBackground())
		if err != nil {
			t.Fatalf("connect in the background: %v", err)
		}
		t.Cleanup(client.Close)
		unconnected, err := client.Conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("open JetStream: %v", err)
		}
		config := &nats.KeyValueConfig{Bucket: "envoy_create_unconnected"}
		_, natsCreate := unconnected.CreateKeyValue(config)
		_, natsLookup := unconnected.KeyValue(config.Bucket)
		for call, refusal := range map[string]error{"CreateKeyValue": natsCreate, "KeyValue": natsLookup} {
			if refusal == nil {
				t.Fatalf("nats.go's %s did not refuse a connection that has not connected", call)
			}
			if read := noServerVersionRefusal(refusal); !errors.Is(read, ErrNoServerVersion) || !errors.Is(read, refusal) {
				t.Fatalf("nats.go's %s refused a connection that has not connected with %q, which the bus reads as %v, want ErrNoServerVersion keeping nats.go's refusal", call, refusal, read)
			}
		}
		if _, ours := createBucketStream(t.Context(), client.Conn, unconnected, config); !errors.Is(ours, ErrNoServerVersion) {
			t.Fatalf("a create on a connection that has not connected = %v, want ErrNoServerVersion", ours)
		}
	})
}

func TestABucketStreamDiscardsNewOnlyFromServersThatTakeIt(t *testing.T) {
	t.Parallel()
	for version, want := range map[string]nats.DiscardPolicy{
		"2.15.1": nats.DiscardNew,
		"2.7.2":  nats.DiscardNew,
		"2.7.1":  nats.DiscardOld,
		"":       nats.DiscardOld,
	} {
		stream, err := bucketStreamConfig(&nats.KeyValueConfig{Bucket: "envoy_discard"}, version)
		if err != nil {
			t.Fatalf("the stream configuration on a server reporting %q: %v", version, err)
		}
		if stream.Discard != want {
			t.Errorf("the stream configuration on a server reporting %q discards %v, want %v", version, stream.Discard, want)
		}
	}
}

func sameErrorText(a, b error) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Error() == b.Error()
}

func requireSameRequests(t *testing.T, kind string, requests *nats.Subscription, counts ...int) {
	t.Helper()
	pending, _, err := requests.Pending()
	if err != nil {
		t.Fatalf("count the %s requests before the marker: %v", kind, err)
	}
	ctx := testwait.Context(t)
	sent := make([][]byte, 0, pending)
	for range pending {
		message, err := requests.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("read the %s requests: %v", kind, err)
		}
		sent = append(sent, message.Data)
	}
	if !slices.Contains(counts, len(sent)) {
		t.Fatalf("%d %s requests were sent, want one of %v", len(sent), kind, counts)
	}
	for index := 1; index < len(sent); index++ {
		if !bytes.Equal(sent[index], sent[0]) {
			t.Fatalf("%s request %d sent\n%s\nwhere request 1 sent\n%s", kind, index+1, sent[index], sent[0])
		}
	}
}
