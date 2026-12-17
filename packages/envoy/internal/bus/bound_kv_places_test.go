package bus

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// kvPlaceBucket and kvPlaceKey are the bucket and the key the KV places' rows make their calls on.
const (
	kvPlaceBucket = "envoy_kv_place"
	kvPlaceKey    = "key"
)

// kvPlaceClient is a client through a proxy (jetStreamPlaceProxied) with kvPlaceBucket opened on
// its connection, as the listener opens its buckets (EnsureKeyValue through a JetStream context of
// the connection whose MaxWait is jetStreamPlaceWait), and kvPlaceKey written in it. That wait is
// each send's own and no subject of a row: once nats.go ends an unanswered send at it, the bucket's
// open sends a create again (start_wait.go sentAgain) and reads the stream back after an update,
// sending it again only if the stream does not hold it (stream.go updateStream), so it keeps a
// per-send bound rather than the time left to the test's give-up. Every request of that setup is
// answered before it returns, so an observer a row subscribes after it (jetStreamPlaceArrivals)
// sees only the row's own request. config, when not nil, changes the bucket's configuration.
func kvPlaceClient(t *testing.T, config func(*nats.KeyValueConfig)) (*Client, *testnats.Proxy, KeyValue) {
	t.Helper()
	client, proxy := jetStreamPlaceProxied(t)
	// No shared wait: once nats.go ends an unanswered send at this wait, EnsureKeyValue sends a
	// create again (sentAgain) and reads the stream back after an update, sending it again only if
	// the stream does not hold it (updateStream).
	js, err := JetStreamOn(client.Connection(), nats.MaxWait(jetStreamPlaceWait))
	if err != nil {
		t.Fatal(err)
	}
	cfg := &nats.KeyValueConfig{Bucket: kvPlaceBucket, Storage: nats.MemoryStorage}
	if config != nil {
		config(cfg)
	}
	kv, err := EnsureKeyValue(testwait.Context(t), client.Connection(), js, cfg)
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	// The put is setup the row needs answered: it goes under the shared wait (PutWithin), not the
	// one send the handle's ten seconds would bound.
	if _, err := kv.PutWithin(testwait.Context(t), kvPlaceKey, []byte("value")); err != nil {
		t.Fatalf("write the row's key: %v", err)
	}
	return client, proxy, kv
}

// Each call of a bus.KeyValue, made outside BoundedOn and inside it, reaches the
// server while the proxy freezes its replies. The cut loses the answer, and the call must answer
// ErrRequestLostWithConnection within 100 ms of nats.go's report of the drop, while the client is
// still disconnected. A call that does not watch its connection waits out its own bound instead:
// the legacy handle's MaxWait (jetStreamPlaceWait), or RequestTimeout for ReadStreamState, within
// the row's own deadline (ownWait). Such a call made inside BoundedOn answers the loss even so,
// through BoundedOn's own watch; under the nested watch it must answer it still, unanswered.
//
// tooLarge's read of the bucket's largest value is the last row: the write the stream refuses
// for its size must reach the client, so the proxy withholds only that read's request
// (Proxy.Withhold), and the read, whose error the refusal leaves out of its words, must give the
// write's ErrTooLarge back within the same 100 ms, without the bucket's limit. A read that does
// not watch its connection waits out RequestTimeout instead.
func TestAKeyValueCallEndsAtTheDrop(t *testing.T) {
	// Not parallel: the rows bound the bus's answer to 100 ms after nats.go reports the drop.
	stream := "KV_" + kvPlaceBucket
	keySubject := "$KV." + kvPlaceBucket + "." + kvPlaceKey
	value := []byte("value")
	for _, row := range []struct {
		name, subject string
		call          func(context.Context, KeyValue) error
	}{
		{"Get", jsAPI("DIRECT.GET", stream, keySubject), func(_ context.Context, kv KeyValue) error {
			_, err := kv.Get(kvPlaceKey)
			return err
		}},
		{"GetRevision", jsAPI("DIRECT.GET", stream), func(_ context.Context, kv KeyValue) error {
			_, err := kv.GetRevision(kvPlaceKey, 1)
			return err
		}},
		{"Put", keySubject, func(_ context.Context, kv KeyValue) error {
			_, err := kv.Put(kvPlaceKey, value)
			return err
		}},
		{"PutString", keySubject, func(_ context.Context, kv KeyValue) error {
			_, err := kv.PutString(kvPlaceKey, string(value))
			return err
		}},
		{"Create", keySubject, func(_ context.Context, kv KeyValue) error {
			_, err := kv.Create(kvPlaceKey, value)
			return err
		}},
		{"Update", keySubject, func(_ context.Context, kv KeyValue) error {
			_, err := kv.Update(kvPlaceKey, value, 1)
			return err
		}},
		{"Delete", keySubject, func(_ context.Context, kv KeyValue) error { return kv.Delete(kvPlaceKey) }},
		{"Purge", keySubject, func(_ context.Context, kv KeyValue) error { return kv.Purge(kvPlaceKey) }},
		{"Status", jsAPI("STREAM.INFO", stream), func(_ context.Context, kv KeyValue) error {
			_, err := kv.Status()
			return err
		}},
		{"ReadStreamState", jsAPI("STREAM.INFO", stream), func(ctx context.Context, kv KeyValue) error {
			_, err := kv.ReadStreamState(ctx)
			return err
		}},
		{"Get inside BoundedOn", jsAPI("DIRECT.GET", stream, keySubject), func(ctx context.Context, kv KeyValue) error {
			_, answered, err := BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.Get(kvPlaceKey) })
			if answered {
				return fmt.Errorf("BoundedOn answered the read the drop cut off as answered, with %v", err)
			}
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			client, proxy, kv := kvPlaceClient(t, nil)
			arrived := jetStreamPlaceArrivals(t, row.subject)
			ctx, cancel := context.WithTimeout(testwait.Context(t), ownWait(t))
			defer cancel()
			proxy.FreezeServerReplies()
			answered := make(chan jetStreamPlaceAnswer, 1)
			go func() {
				err := row.call(ctx, kv)
				answered <- jetStreamPlaceAnswer{err: err, at: time.Now()}
			}()
			awaitJetStreamPlaceSend(t, answered, arrived, "the call's request to reach the server while its reply is frozen")
			requireJetStreamPlaceLoss(t, client, proxy, answered)
		})
	}
	t.Run("tooLarge's read of the largest value", func(t *testing.T) {
		client, proxy, kv := kvPlaceClient(t, func(cfg *nats.KeyValueConfig) { cfg.MaxValueSize = 64 })
		read := proxy.Withhold(jsAPI("STREAM.INFO", stream), "")
		t.Cleanup(read.Release)
		answered := make(chan jetStreamPlaceAnswer, 1)
		go func() {
			// The write's refusal for its size must be answered: it goes under the shared wait
			// (PutWithin), whose answer runs through the same tooLarge read as Put's.
			_, err := kv.PutWithin(testwait.Context(t), kvPlaceKey, bytes.Repeat([]byte("v"), 128))
			answered <- jetStreamPlaceAnswer{err: err, at: time.Now()}
		}()
		awaitJetStreamPlaceSend(t, answered, read.Held(), "the read of the bucket's largest value to be withheld")
		report := watchDropReport(t, client.Connection())
		cut := time.Now()
		proxy.Cut()
		got := testwait.Receive(t, "the refused write's answer after the cut", answered)
		afterReport := report.since(t, got.at)
		t.Logf("answer %s after the cut and %s after nats.go reported the drop: %v", got.at.Sub(cut), afterReport, got.err)
		if !errors.Is(got.err, ErrTooLarge) || strings.Contains(got.err.Error(), "bytes with its headers") {
			t.Fatalf("the write the stream refused for its size answered %v, want ErrTooLarge without the limit its lost read would have named", got.err)
		}
		if afterReport > 100*time.Millisecond {
			t.Errorf("the refusal answered %s after nats.go reported the drop, want within 100 ms", afterReport)
		}
		if client.Connection().IsConnected() {
			t.Error("the refusal answered only after the connection was back, want it still down")
		}
	})
}

// The open of a bucket's jetstream handle (wrapKeyValue, through
// WrapKeyValue), a STREAM.INFO of the bucket's stream, reaches the server while the proxy freezes
// its replies. The cut loses the answer, and the open must answer ErrRequestLostWithConnection
// within 100 ms of nats.go's report of the drop, while the client is still disconnected. At the
// base it waits out its bound, RequestTimeout.
func TestAKeyValueOpenEndsAtTheDrop(t *testing.T) {
	// Not parallel: the row bounds the bus's answer to 100 ms after nats.go reports the drop.
	client, proxy, kv := kvPlaceClient(t, nil)
	arrived := jetStreamPlaceArrivals(t, jsAPI("STREAM.INFO", "KV_"+kvPlaceBucket))
	proxy.FreezeServerReplies()
	answered := make(chan jetStreamPlaceAnswer, 1)
	go func() {
		_, err := WrapKeyValue(client.Connection(), kv.Legacy())
		answered <- jetStreamPlaceAnswer{err: err, at: time.Now()}
	}()
	awaitJetStreamPlaceSend(t, answered, arrived, "the open's STREAM.INFO to reach the server while its reply is frozen")
	requireJetStreamPlaceLoss(t, client, proxy, answered)
}

// A call of a place made inside another wait that watches the same connection answers as a call
// with no watch of its own does: BoundedOn and BoundedOnConnection read the inner call's
// ErrRequestLostWithConnection as their own loss, so answered stays false for it and true for a
// call the server answered, and the outer wait hands the inner loss back as it is, wrapped once,
// naming the call's own client, sent, and with no answer of nats.go's for a drop. Each row is a
// call of this module's in that shape:
//   - store.Registry.roleClaimToWrite's GetLatest inside BoundedOn: the KV read (Get), and the read
//     of the key's newest marker when it finds none;
//   - roles.Buckets' read inside BoundedOnConnection: the bucket's open (OpenKeyValue, whose legacy
//     lookup is a request of the client's JetStream context and whose jetstream handle's open is a
//     place of its own) and the KV read;
//   - an edge listener's Get over the stream message reads inside BoundedOn: a place (Get) whose call
//     is another (the legacy context's GetLastMsg, namedRequests), three watches deep.
//
// Each row makes the read twice on one client: once answered, the ready answer, which must be
// the key's value, answered; and once with its reply held and the connection cut, the loss, which
// must be the loss, unanswered, at the drop (requireLostAtTheDrop).
func TestBoundedOnAnswersAsBeforeUnderANestedWatch(t *testing.T) {
	t.Parallel()
	const bucket, key = "envoy_nested_watch", "key"
	stream := "KV_" + bucket
	for _, row := range []struct {
		name    string
		options []ConnectOption
		// prefix is the subject of the request whose reply the loss row holds.
		prefix string
		// read makes the row's read and answers what it read, and whether its wait answered.
		read func(ctx context.Context, client *Client, kv KeyValue) ([]byte, bool, error)
	}{
		{"GetLatest inside BoundedOn", nil, jsAPI("DIRECT.GET", stream), func(ctx context.Context, _ *Client, kv KeyValue) ([]byte, bool, error) {
			latest, answered, err := BoundedOn(ctx, kv, func() (LatestEntry, error) { return kv.GetLatest(key) })
			if latest.Entry == nil {
				return nil, answered, err
			}
			return latest.Entry.Value(), answered, err
		}},
		{"a bucket's open and read inside BoundedOnConnection", nil, jsAPI("DIRECT.GET", stream), func(ctx context.Context, client *Client, _ KeyValue) ([]byte, bool, error) {
			entry, answered, err := BoundedOnConnection(ctx, client, func() (nats.KeyValueEntry, error) {
				opened, err := OpenKeyValue(ctx, client.Connection(), client.JS(), bucket)
				if err != nil {
					return nil, err
				}
				return opened.Get(key)
			})
			if entry == nil {
				return nil, answered, err
			}
			return entry.Value(), answered, err
		}},
		{"Get over the stream message reads inside BoundedOn", []ConnectOption{WithStreamMessageReads()}, jsAPI("STREAM.MSG.GET", stream), func(ctx context.Context, _ *Client, kv KeyValue) ([]byte, bool, error) {
			entry, answered, err := BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.Get(key) })
			if entry == nil {
				return nil, answered, err
			}
			return entry.Value(), answered, err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hold := testnats.StartReplyHold(t, testnats.URL(t))
			client, err := ConnectOwningStream([]string{hold.URL()}, answered(t, append([]ConnectOption{WithReplicas(1)}, row.options...)...)...)
			if err != nil {
				t.Fatalf("connect through the hold: %v", err)
			}
			t.Cleanup(client.Close)
			kv, err := EnsureKeyValue(testwait.Context(t), client.Connection(), client.JS(), &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
			if err != nil {
				t.Fatalf("open the bucket: %v", err)
			}
			if _, err := kv.Put(key, []byte("value")); err != nil {
				t.Fatalf("write the key: %v", err)
			}

			value, answered, err := row.read(testwait.Context(t), client, kv)
			if err != nil || !answered || string(value) != "value" {
				t.Fatalf("the ready answer: read %q, answered %t, %v; want %q, answered, no error", value, answered, err, "value")
			}

			var lost error
			answered = true
			requireLostAtTheDrop(t, hold, client, row.prefix, noFlush, func(own context.Context) error {
				_, answered, lost = row.read(own, client, kv)
				return lost
			})
			if answered {
				t.Fatalf("the read the drop cut off answered %v as answered, want it unanswered", lost)
			}
			if wrapped := strings.Count(lost.Error(), "bus: a JetStream call: "); wrapped != 1 {
				t.Fatalf("the loss reads %q, named a JetStream call's %d times, want once: the outer wait handed the inner loss back as it is", lost, wrapped)
			}
			var loss *connectionLost
			if !errors.As(lost, &loss) || loss.client != client || loss.unsent || loss.cause != nil {
				t.Fatalf("the loss %v carries %+v, want the row's client, sent, with no answer of nats.go's", lost, loss)
			}
		})
	}
}
