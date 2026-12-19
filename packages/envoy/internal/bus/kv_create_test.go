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
// before its create (a history past nats.KeyValueMaxHistory) sends no create from either. Each
// create sends its requests once and the row needs each answered, so each waits the span
// testnats.MaxWait reads once, to the end of a wait on the server's own fact. The second
// connection is flushed once the creates have returned, so the requests the server handed it while
// it served them are in its subscriptions before they are read (requireSameRequests).
func TestABucketStreamIsCreatedAsNatsGoCreatesIt(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	watcher := testnats.Connect(t, uri)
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
			_, ours := createBucketStream(testwait.Context(t), conn, js, row.config(bucket))
			_, natsSecond := js.CreateKeyValue(row.config(bucket))
			if err := watcher.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the watcher after the creates: %v", err)
			}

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
		client, err := Connect([]string{"nats://127.0.0.1:1"}, answered(t, WithEnvironment(testnats.SeedOnly("")), WithConnectInBackground())...)
		if err != nil {
			t.Fatalf("connect in the background: %v", err)
		}
		t.Cleanup(client.Close)
		unconnected, err := client.Conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("open JetStream: %v", err)
		}
		config := &nats.KeyValueConfig{Bucket: "envoy_create_unconnected"}
		if _, natsErr := unconnected.CreateKeyValue(config); natsErr == nil {
			t.Fatal("nats.go's CreateKeyValue did not refuse a connection that has not connected")
		}
		if _, ours := createBucketStream(testwait.Context(t), client.Conn, unconnected, config); !errors.Is(ours, ErrNoServerVersion) {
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

// requireSameRequests reads every request requests receives until none arrives for a second, and
// fails the row unless their number is one of counts and their payloads are equal. The caller
// flushes the subscription's connection once every send has returned, so the requests are already
// held when the read begins, and the second is a window in which no further one may arrive.
func requireSameRequests(t *testing.T, kind string, requests *nats.Subscription, counts ...int) {
	t.Helper()
	var sent [][]byte
	for {
		// No shared wait: an absence window; the caller's flush has every request sent held, and the second proves no further one comes.
		message, err := requests.NextMsg(time.Second)
		if errors.Is(err, nats.ErrTimeout) {
			break
		}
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
