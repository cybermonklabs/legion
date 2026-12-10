package bus

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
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
//
// Each row publishes a marker on the connection that sends its requests. The watcher receives
// those requests before it receives the marker, so the row can count them without a quiet wait.
//
// Each row has a JetStream account of its own. After a stream's delete, nats-server removes the
// account's streams directory in a goroutine of its own when it is empty (stream.go:8926-8930 of
// nats-server v2.15.1), so a sibling row's cleanup in a shared account can remove the directory
// that this row's first file-stored create has just made, and fail that create.
func TestABucketStreamIsCreatedAsNatsGoCreatesIt(t *testing.T) {
	t.Parallel()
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
			bucket := fmt.Sprintf("envoy_create_as_natsgo_%d", index)
			stream := "KV_" + bucket
			marker := "envoy.test.kv_create.done." + bucket
			creates, err := watcher.SubscribeSync(jsAPI("STREAM.CREATE", stream))
			if err != nil {
				t.Fatalf("watch the stream's creates: %v", err)
			}
			updates, err := watcher.SubscribeSync(jsAPI("STREAM.UPDATE", stream))
			if err != nil {
				t.Fatalf("watch the stream's updates: %v", err)
			}
			markers, err := watcher.SubscribeSync(marker)
			if err != nil {
				t.Fatalf("watch the marker: %v", err)
			}
			if err := watcher.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the watcher: %v", err)
			}
			t.Cleanup(func() { _ = js.DeleteStream(stream) })

			_, natsFirst := js.CreateKeyValue(row.config(bucket))
			ours := createBucketStream(answeredSends(t), conn, js, row.config(bucket))
			_, natsSecond := js.CreateKeyValue(row.config(bucket))

			if err := conn.Publish(marker, nil); err != nil {
				t.Fatalf("publish the marker after the creates: %v", err)
			}
			ctx := testwait.Context(t)
			nextRequest(t, ctx, markers, "the marker after the creates")

			if natsFirst == nil {
				// The stream is there, so both later creates are answered "stream name already in
				// use", and each reads the stream and, when it holds the configuration asked for,
				// updates it to that configuration: both update it or neither does.
				if !sameErrorText(ours, natsSecond) {
					t.Fatalf("createBucketStream over the stream nats.go created = %v, want nats.go's own second create's answer, %v", ours, natsSecond)
				}
				requireSameRequests(t, ctx, "create", creates, 3)
				requireSameRequests(t, ctx, "update", updates, 0, 2)
				return
			}
			if !sameErrorText(ours, natsFirst) || !sameErrorText(natsSecond, natsFirst) {
				t.Fatalf("the creates nats.go refused answered nats.go %v and %v, createBucketStream %v, want one answer", natsFirst, natsSecond, ours)
			}
			if errors.Is(natsFirst, nats.ErrHistoryToLarge) {
				requireSameRequests(t, ctx, "create", creates, 0)
				return
			}
			requireSameRequests(t, ctx, "create", creates, 3)
		})
	}

	t.Run("a connection that has not connected", func(t *testing.T) {
		t.Parallel()
		client, err := Connect([]string{"nats://" + testport.Refused(t)}, answered(t, WithEnvironment(testnats.SeedOnly("")), WithConnectInBackground())...)
		if err != nil {
			t.Fatalf("connect in the background: %v", err)
		}
		t.Cleanup(client.Close)
		unconnected, err := client.Conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("open JetStream: %v", err)
		}
		config := &nats.KeyValueConfig{Bucket: "envoy_create_unconnected"}
		_, natsErr := unconnected.CreateKeyValue(config)
		if ours := createBucketStream(answeredSends(t), client.Conn, unconnected, config); natsErr == nil || !sameErrorText(ours, natsErr) {
			t.Fatalf("a create on a connection that has not connected answered nats.go %v, createBucketStream %v, want the same refusal", natsErr, ours)
		}
	})
}

// answeredSends is the context the rows call createBucketStream under. Each send of the create
// step waits the bus's RequestTimeout on the start's clock and on the real clock, whichever comes
// first (resentWriteWait); here that clock is a fake whose Now stands still (clocktest.New), moved
// only at the test's give-up (movedAtTheGiveUp), and the real-clock bound is off
// (WithoutRealClockBound), so each send ends only with its answer or at that give-up
// (testwait.Context). The rows drop no write, and each row on a server compares its requests with
// nats.go's exactly (requireSameRequests), so a send the real-clock bound ended before its slow
// answer came would fail the row on correct code: each row calls the step once and needs every
// send answered.
func answeredSends(t *testing.T) context.Context {
	return WithoutRealClockBound(withWaitClock(testwait.Context(t), movedAtTheGiveUp(t, clocktest.New(time.Now()))))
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

// A start whose create meets "stream name already in use" reads the stream next, and when that
// read draws no answer it ends at the bus's own RequestTimeout (resentWriteWait): the step keeps
// its "already in use" answer, and the start goes on. The bucket is there with another history,
// so the create answers "already in use". missingOnceJetStream skips the start's first lookup, so
// the first STREAM.INFO of the bucket, which the relay drops, is the create step's read.
//
// The client is answered, so the read on its own request wait would wait until the test's
// give-up. Once the relay has seen the read, the row moves the start's fake clock once, to the
// earliest pending deadline: the read's own RequestTimeout, or the start's hang guard where the
// read waits on the JetStream context instead. The row reads that deadline, so it takes the
// real-clock bound off the create step's sends (WithoutRealClockBound): a stall of the wall clock
// past the read's wait cannot end the dropped read before the row moves its fake. No verdict reads
// how long anything took.
func TestACreateStepWhoseStreamReadDrawsNoAnswerGoesOn(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_create_unanswered_stream_read"
	url := testnats.URL(t)
	setup := testnats.Connect(t, url)
	t.Cleanup(setup.Close)
	setupJS, err := setup.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream for setup: %v", err)
	}
	if _, err := setupJS.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, History: 2}); err != nil {
		t.Fatalf("create the existing bucket: %v", err)
	}
	t.Cleanup(func() { _ = setupJS.DeleteKeyValue(bucket) })

	relay := testnats.StartUnansweredRelayOn(t, url, openSubject(bucket))
	start := time.Unix(0, 0)
	fake := clocktest.New(start)
	client := relayedClient(t, relay, WithClock(fake))
	relay.PassThenDrop(0, 1)
	opened := runCall(func() (KeyValue, error) {
		js := &missingOnceJetStream{JetStreamContext: client.JS()}
		return EnsureKeyValue(WithoutRealClockBound(t.Context()), client.Conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, History: 1})
	})
	awaitSent(t, relay, 1, "the create step's stream read, which the relay drops")
	deadline := moveToEarliest(t, fake, "the relay dropped the create step's stream read, but the start's clock has no pending deadline")

	handle, err := opened.await(t, "the start to go on after the create step's stream read drew no answer")
	if err != nil {
		t.Fatalf("the start did not go on after the create step's stream read drew no answer: %v", err)
	}
	if want := start.Add(RequestTimeout); !deadline.Equal(want) {
		t.Fatalf("earliest deadline on the start's clock = %v, want the stream read's %v", deadline, want)
	}
	if reads := relay.Sent(); reads <= 1 {
		t.Fatalf("stream reads sent = %d, want the dropped read and at least one more", reads)
	}
	if _, err := handle.ReadStreamState(testwait.Context(t)); err != nil {
		t.Fatalf("read the bucket's stream through the handle the start returned: %v", err)
	}
}

// sameErrorText reports whether a and b are both nil or carry the same text.
func sameErrorText(a, b error) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Error() == b.Error()
}

// requireSameRequests checks the requests queued before the row's marker reached the watcher.
// It fails unless their number is one of counts and their payloads are equal. No other reader
// takes messages from the subscription, so the reads of its pending messages cannot block.
func requireSameRequests(t *testing.T, ctx context.Context, kind string, requests *nats.Subscription, counts ...int) {
	t.Helper()
	pending, _, err := requests.Pending()
	if err != nil {
		t.Fatalf("read the %s requests: %v", kind, err)
	}
	if !slices.Contains(counts, pending) {
		t.Fatalf("%d %s requests were sent, want one of %v", pending, kind, counts)
	}
	var first []byte
	for index := range pending {
		message, err := requests.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("read the %s requests: %v", kind, err)
		}
		if index == 0 {
			first = message.Data
		} else if !bytes.Equal(message.Data, first) {
			t.Fatalf("%s request %d sent\n%s\nwhere request 1 sent\n%s", kind, index+1, message.Data, first)
		}
	}
}
