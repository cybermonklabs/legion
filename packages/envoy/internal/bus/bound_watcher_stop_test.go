package bus_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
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
// kvwatch's End (subscription.stop). Each answers while the cut refuses every reconnect: the stop
// with ErrRequestLostWithConnection, and every caller with the answer it gives once its stop has
// returned, which none of them reads as a failure, its stop having answered the loss
// (bus.ReportWatcherStops). The delete's own bound, the 5 s of the legacy JetStream context
// nats.go sends it through, answers nats.go's timeout and not the loss, so the loss tells a stop
// that ended at the drop from one that waited out that bound; the call's own bound and the
// client's waits are the test's give-up.
//
//nolint:paralleltest // it sets the process's report of each watcher stop (bus.ReportWatcherStops).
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
			var mu sync.Mutex
			var stops []error
			bus.ReportWatcherStops(t, func(err error) {
				mu.Lock()
				defer mu.Unlock()
				stops = append(stops, err)
			})
			held := hold.Hold("$JS.API.CONSUMER.DELETE.KV_" + row.bucket + ".")
			// The call's bound is the shared wait's (testnats.AnswerOn), not a span of the row's own:
			// the row waits for the hold before it cuts, which a loaded machine can delay, and a call
			// whose bound ended first would answer that end rather than its stop's.
			answers := testnats.AnswerOn(t, client.Connection(), call, nil)
			testwait.UntilBeforeAnswer(t, "the hold to withhold the consumer delete's reply", "the call", answers, func() (struct{}, bool) {
				select {
				case <-held.Withheld():
					return struct{}{}, true
				default:
					return struct{}{}, false
				}
			})
			hold.Cut()
			t.Cleanup(hold.Restore)
			got := testwait.Receive(t, "the call whose stop's consumer delete the cut lost to answer while the hold refuses every reconnect", answers)
			if row.stopsAnswer {
				testnats.RequireLostAnswer(t, "the stop the drop cut off", got, bus.ErrRequestLostWithConnection)
			} else {
				if got.Err != nil {
					t.Fatalf("the call whose stop the drop cut off answered %v, want its own answer", got.Err)
				}
				if got.Connected {
					t.Fatal("the call answered only after the connection was back, want it still down")
				}
			}
			mu.Lock()
			reported := slices.Clone(stops)
			mu.Unlock()
			if len(reported) == 0 {
				t.Fatal("the call answered before any watcher stop did")
			}
			for _, err := range reported {
				if !errors.Is(err, bus.ErrRequestLostWithConnection) {
					t.Fatalf("a watcher stop the drop cut off answered %v, want ErrRequestLostWithConnection: the stop waited out its consumer delete's own bound", err)
				}
			}
		})
	}
}
