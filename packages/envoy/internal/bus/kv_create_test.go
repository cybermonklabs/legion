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

// The create of a bucket's stream that EnsureKeyValue makes one request at a time
// (createBucketStream) sends what nats.go's CreateKeyValue sends, request for request, since its
// stream configuration (bucketStreamConfig) is a copy of nats.go's. A second connection subscribes
// to the stream's create and update subjects, which every request to them reaches as well as the
// server, and the row compares what each create sent: nats.go's create first, which makes the
// stream, then createBucketStream's, which the server answers "stream name already in use" and
// which then reads the stream and updates it, then nats.go's again, which does the same. A config
// the server refuses ends at the create, and both answer the same error. A config nats.go refuses
// before its create (a history past nats.KeyValueMaxHistory) sends no create from either.
func TestABucketStreamIsCreatedAsNatsGoCreatesIt(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	conn, err := nats.Connect(uri)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(nats.MaxWait(RequestTimeout))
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
		// held: a stream of another name holds the bucket's subjects first, so the server
		// refuses each create of the bucket's stream.
		held bool
	}{
		{"the fields a start sets", func(bucket string) *nats.KeyValueConfig {
			return &nats.KeyValueConfig{Bucket: bucket, TTL: time.Hour, Storage: nats.MemoryStorage, Replicas: 1}
		}, false},
		{"every scalar field, a short age among them", func(bucket string) *nats.KeyValueConfig {
			return &nats.KeyValueConfig{Bucket: bucket, Description: "described", History: 5, TTL: 30 * time.Second, MaxBytes: 1 << 20, MaxValueSize: 1024, Storage: nats.FileStorage, Compression: true}
		}, false},
		{"a republish", func(bucket string) *nats.KeyValueConfig {
			return &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, RePublish: &nats.RePublish{Source: ">", Destination: "republished." + bucket + ".>"}}
		}, false},
		{"a mirror", func(bucket string) *nats.KeyValueConfig {
			return &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, Mirror: &nats.StreamSource{Name: bucket + "_origin", OptStartTime: &start}}
		}, false},
		{"sources", func(bucket string) *nats.KeyValueConfig {
			return &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, Sources: []*nats.StreamSource{{Name: bucket + "_one"}, {Name: "KV_" + bucket + "_two"}}}
		}, false},
		// nats-server v2.15.4, without a cluster, takes a placement in a cluster it does not have,
		// so the refusal comes from the subjects another stream holds.
		{"a placement, on subjects another stream holds", func(bucket string) *nats.KeyValueConfig {
			return &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, Placement: &nats.Placement{Cluster: "nowhere"}}
		}, true},
		{"a history past the most nats.go takes", func(bucket string) *nats.KeyValueConfig {
			return &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, History: nats.KeyValueMaxHistory + 1}
		}, false},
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
			if row.held {
				holder := &nats.StreamConfig{Name: bucket + "_holder", Subjects: []string{"$KV." + bucket + ".>"}, Storage: nats.MemoryStorage}
				if _, err := js.AddStream(holder); err != nil {
					t.Fatalf("add the stream that holds %s's subjects: %v", bucket, err)
				}
				t.Cleanup(func() { _ = js.DeleteStream(holder.Name) })
			}

			_, natsFirst := js.CreateKeyValue(row.config(bucket))
			_, ours := createBucketStream(t.Context(), conn, js, row.config(bucket))
			_, natsSecond := js.CreateKeyValue(row.config(bucket))
			markerArrived(t, conn, watcher)

			if natsFirst == nil {
				// The stream is there, so both later creates are answered "stream name already in
				// use", and each reads the stream and, when it holds the configuration asked for,
				// updates it to that configuration: both update it or neither does.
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
		// nats.go's CreateKeyValue answers such a connection a server too old for a bucket; the bus
		// classifies no version as ErrNoServerVersion instead (addBucketStream's first read), so
		// `envoy-infra buckets create` tells it from a server before 2.6.2 and from a create that
		// failed after a send, without reading the connection again.
		client, err := Connect([]string{"nats://127.0.0.1:1"}, WithEnvironment(testnats.SeedOnly("")), WithConnectInBackground())
		if err != nil {
			t.Fatalf("connect in the background: %v", err)
		}
		t.Cleanup(client.Close)
		unconnected, err := client.Conn.JetStream()
		if err != nil {
			t.Fatalf("open JetStream: %v", err)
		}
		config := &nats.KeyValueConfig{Bucket: "envoy_create_unconnected"}
		if _, natsErr := unconnected.CreateKeyValue(config); natsErr == nil {
			t.Fatal("nats.go's CreateKeyValue did not refuse a connection that has not connected")
		}
		if _, ours := createBucketStream(t.Context(), client.Conn, unconnected, config); !errors.Is(ours, ErrNoServerVersion) {
			t.Fatalf("a create on a connection that has not connected = %v, want ErrNoServerVersion", ours)
		}
	})
}

// The stream configuration of a bucket takes DiscardNew only from a server that reports 2.7.2 or
// later, as nats.go's CreateKeyValue does (nats.go@v1.55.0 kv.go:520-523): the server the row
// above sends both creates to reports 2.15, so these are the versions it cannot.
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

// sameErrorText reports whether a and b are both nil or carry the same text.
func sameErrorText(a, b error) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Error() == b.Error()
}

// markerArrived publishes a marker on sender, the connection that sends the row's requests, and
// waits until the test's give-up for it to reach watcher. The server hands watcher sender's
// messages in the order sender sent them, and nats.go's reader queues each message on its
// subscription as it reads it, in that order, so once the marker has arrived every request sender
// sent before it is held by watcher's subscriptions (requireSameRequests).
func markerArrived(t *testing.T, sender, watcher *nats.Conn) {
	t.Helper()
	subject := nats.NewInbox()
	marker, err := watcher.SubscribeSync(subject)
	if err != nil {
		t.Fatalf("subscribe to the marker: %v", err)
	}
	defer func() { _ = marker.Unsubscribe() }()
	if err := watcher.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the marker's subscription: %v", err)
	}
	if err := sender.Publish(subject, nil); err != nil {
		t.Fatalf("publish the marker: %v", err)
	}
	if err := sender.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the marker: %v", err)
	}
	if _, err := marker.NextMsg(testwait.UntilGiveUp(t)); err != nil {
		if errors.Is(err, nats.ErrTimeout) {
			testwait.NoteGaveUp(t)
		}
		t.Fatalf("the marker sent after the row's requests did not reach the watcher: %v", err)
	}
}

// requireSameRequests reads every request requests holds once the marker sent after them has
// arrived (markerArrived), and fails the row unless their number is one of counts and their
// payloads are equal.
func requireSameRequests(t *testing.T, kind string, requests *nats.Subscription, counts ...int) {
	t.Helper()
	held, _, err := requests.Pending()
	if err != nil {
		t.Fatalf("count the %s requests: %v", kind, err)
	}
	var sent [][]byte
	for range held {
		message, err := requests.NextMsg(testwait.UntilGiveUp(t))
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
