package bus_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A watcher's stop (bus.KeyWatcher.Stop) sends the delete of the ordered
// consumer nats.go created for the watch, whose reply the hold withholds; the cut then loses it.
// Each row is one path a stop is made on: the stop itself, KeyValue.firstDelivery (ReadHistory),
// and the three direct callers, cistore's Writer.ReadRequests, kvwatch's scan (drainScan, whose
// stop its caller joins through kvwatch.ScanStops, since the scan returns before it) and
// kvwatch's End (subscription.stop). Each must answer within 100 ms of nats.go's report of the
// drop, while the client is still disconnected: the stop with ErrRequestLostWithConnection, and
// every caller with the answer it gives once its stop has returned, which none of them reads as a
// failure. At the base each stop waits out the delete's own bound, the 5 s of the legacy JetStream
// context nats.go sends it through, and its caller with it.
//
//nolint:paralleltest // each row bounds its caller's answer to 100 ms after nats.go reports the drop.
func TestAWatchersStopEndsAtTheDrop(t *testing.T) {
	const bucket, key = "envoy_watcher_stop", "key"
	quiet := slog.New(slog.DiscardHandler)
	for _, row := range []struct {
		name, bucket string
		// prepare readies the row's call on kv, before the hold holds anything, and returns it.
		prepare func(t *testing.T, client *bus.Client, kv bus.KeyValue) func(context.Context) error
		// stopsAnswer says the call answers its stop's own error, which must be the loss.
		stopsAnswer bool
	}{
		{"KeyWatcher.Stop", bucket, func(t *testing.T, _ *bus.Client, kv bus.KeyValue) func(context.Context) error {
			return func(ctx context.Context) error {
				watcher, err := kv.WatchKeys(ctx, jetstream.AllKeys)
				if err != nil {
					return err
				}
				defer func() { go bus.DrainWatcher(watcher) }()
				for entry := range watcher.Updates() {
					if entry == nil {
						return watcher.Stop()
					}
				}
				return errors.New("the watch ended before it delivered the bucket's keys")
			}
		}, true},
		{"KeyValue.firstDelivery (ReadHistory)", bucket, func(t *testing.T, _ *bus.Client, kv bus.KeyValue) func(context.Context) error {
			return func(ctx context.Context) error {
				_, err := kv.ReadHistory(ctx, key)
				return err
			}
		}, false},
		{"cistore.Writer.ReadRequests", bus.CIStateBucket, func(t *testing.T, client *bus.Client, _ bus.KeyValue) func(context.Context) error {
			writer, err := cistore.OpenWriter(client.Connection(), client.JS(), logging.New("test"), nil)
			if err != nil {
				t.Fatalf("open the CI writer: %v", err)
			}
			return func(ctx context.Context) error {
				_, err := writer.ReadRequests(ctx)
				return err
			}
		}, false},
		{"kvwatch.ScanExistingKeys (drainScan)", bucket, func(t *testing.T, _ *bus.Client, kv bus.KeyValue) func(context.Context) error {
			return func(ctx context.Context) error {
				var stops kvwatch.ScanStops
				_, err := kvwatch.ScanExistingKeys(stops.Context(ctx), kv, jetstream.AllKeys, "watcher stop", kvwatch.ScanIdleTimeout, quiet, func(kvwatch.Entry) error { return nil })
				stops.Wait()
				return err
			}
		}, false},
		{"kvwatch.Watcher.End (subscription.stop)", bucket, func(t *testing.T, _ *bus.Client, kv bus.KeyValue) func(context.Context) error {
			watcher := kvwatch.New("watcher stop", kv, discardingCache{}, kvwatch.WithLogger(quiet))
			watcher.Start()
			testwait.Until(t, "the watcher's first scan", func() (struct{}, bool) { return struct{}{}, watcher.Ready() })
			return func(ctx context.Context) error {
				watcher.End(ctx)
				return nil
			}
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			hold := testnats.StartReplyHold(t, testnats.URL(t))
			// AnsweredOnTheWallClock, so, while the test's give-up is still ahead, the start's hang
			// guard, the client's request wait (bus.WithRequestWait) and the bound of the CI writer's
			// open, a bucket read the bus bounds itself (bus.WithBucketReadTimeout), are the time left
			// to the test's give-up, not the bus's 36 s and ten seconds. The delete the stop sends
			// keeps its own bound: it goes through the push context nats.go made for the watch, which
			// no option of the client's reaches (KeyValue.WatchKeys).
			client, err := bus.ConnectOwningStream([]string{hold.URL()}, bustest.AnsweredOnTheWallClock(t, bus.WithReplicas(1),
				bus.WithKeepInterval(time.Hour), bus.WithStreamSubjectsRefresh(time.Hour))...)
			if err != nil {
				t.Fatalf("connect through the hold: %v", err)
			}
			t.Cleanup(client.Close)
			bustest.Fixture(client.Connection())
			kv, err := bus.EnsureKeyValue(testwait.Context(t), client.Connection(), client.JS(), &natsgo.KeyValueConfig{Bucket: row.bucket, Storage: natsgo.MemoryStorage})
			if err != nil {
				t.Fatalf("open the bucket: %v", err)
			}
			if _, err := kv.Put(key, []byte("value")); err != nil {
				t.Fatalf("write the key: %v", err)
			}
			call := row.prepare(t, client, kv)
			// The call's bound is the shared wait's (testwait.Context), not ten seconds of the row's
			// own: the row waits for the hold before it cuts, which a loaded machine can delay, and a
			// call whose bound ended first would answer that end rather than its stop's.
			ctx := testwait.Context(t)
			held := hold.Hold("$JS.API.CONSUMER.DELETE.KV_" + row.bucket + ".")
			type answer struct {
				err error
				at  time.Time
			}
			answered := make(chan answer, 1)
			go func() {
				err := call(ctx)
				answered <- answer{err: err, at: time.Now()}
			}()
			select {
			case <-held.Withheld():
			case got := <-answered:
				t.Fatalf("the call answered %v before the hold withheld its consumer delete's reply", got.err)
			case <-testwait.Context(t).Done():
				t.Fatal("gave up waiting for the hold to withhold the consumer delete's reply")
			}
			reported := dropReportedAt(t, client.Connection())
			cut := time.Now()
			hold.Cut()
			t.Cleanup(hold.Restore)
			got := testwait.Receive(t, "the call's answer after the cut", answered)
			afterReport := got.at.Sub(testwait.Receive(t, "nats.go's report of the connection's drop", reported))
			t.Logf("answer %s after the cut and %s after nats.go reported the drop: %v", got.at.Sub(cut), afterReport, got.err)
			switch {
			case row.stopsAnswer && !errors.Is(got.err, bus.ErrRequestLostWithConnection):
				t.Fatalf("the stop the drop cut off answered %v, want ErrRequestLostWithConnection", got.err)
			case !row.stopsAnswer && got.err != nil:
				t.Fatalf("the call whose stop the drop cut off answered %v, want its own answer", got.err)
			}
			if afterReport > 100*time.Millisecond {
				t.Errorf("the call answered %s after nats.go reported the drop, want within 100 ms", afterReport)
			}
			if client.Connection().Status() == natsgo.CONNECTED {
				t.Error("the call answered only after the connection was back, want it still down")
			}
		})
	}
}

// dropReportedAt is when nats.go reports conn's drop (reconnecting, disconnected or closed) to a
// status listener registered now, as a goroutine parked on that listener reads it, removed at the
// test's end.
func dropReportedAt(t *testing.T, conn *natsgo.Conn) <-chan time.Time {
	t.Helper()
	reports := conn.StatusChanged(natsgo.RECONNECTING, natsgo.DISCONNECTED, natsgo.CLOSED)
	t.Cleanup(func() { conn.RemoveStatusListener(reports) })
	at := make(chan time.Time, 1)
	go func() {
		if _, open := <-reports; open {
			at <- time.Now()
		}
	}()
	return at
}
