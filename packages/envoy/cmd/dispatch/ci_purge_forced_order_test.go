//go:build odatrace

package main

import (
	"bytes"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A publish can be acknowledged before the stream notifies the consumer. Purging that
// stored copy must record a gap even when the consumer reports no pending messages.
func TestForcedOrderCIPurgeRecordsTheStoredCopyBeforeItsConsumerCountsIt(t *testing.T) {
	for _, tc := range []struct{ name, cutoff string }{{"all", "--all"}, {"bounded", "--seq"}} {
		t.Run(tc.name, func(t *testing.T) {
			const subject = "notifications.github.o.r.ci.check_run.completed"
			const filter = "notifications.github.*.*.ci.check_run.>"
			ctx := testnats.Context(t)
			db := storetest.Open(t)
			srv, url := testnats.Start(t)
			hooks := testnats.Hook(t)
			conn := testnats.Connect(t, url)
			t.Cleanup(conn.Close)
			js, err := conn.JetStream(nats.Context(ctx))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage, Retention: nats.LimitsPolicy}); err != nil {
				t.Fatal(err)
			}
			if _, err := js.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: bus.DispatchCIDurable, AckPolicy: nats.AckExplicitPolicy, FilterSubject: filter}); err != nil {
				t.Fatal(err)
			}
			hold := hooks.Hold(testnats.Point("stream.signal"), testnats.OnServer(srv), testnats.Stream(bus.Stream), testnats.Subject(subject))
			defer hold.Release()
			ack, err := js.Publish(subject, []byte("before"), nats.Context(ctx))
			if err != nil || ack == nil || ack.Sequence != 1 {
				t.Fatalf("publish the held copy: ack=%v, err=%v; want sequence 1", ack, err)
			}
			if reached := hold.Reached(t); reached.Seq != ack.Sequence {
				t.Fatalf("held %s, want the consumer notification for sequence 1", reached)
			}
			if stored, err := js.GetMsg(bus.Stream, 1, nats.Context(ctx)); err != nil || stored.Subject != subject || string(stored.Data) != "before" {
				t.Fatalf("the stored unacknowledged copy must exist: %v, err=%v", stored, err)
			}
			args := []string{"ci-purge", tc.cutoff}
			if tc.cutoff == "--seq" {
				later, err := js.Publish(subject, []byte("after"), nats.Context(ctx))
				if err != nil || later == nil || later.Sequence != 2 {
					t.Fatalf("publish the copy beyond cutoff: ack=%v, err=%v", later, err)
				}
				args = append(args, "2")
			}
			info, err := js.ConsumerInfo(bus.Stream, bus.DispatchCIDurable, nats.Context(ctx))
			if err != nil || info.AckFloor.Stream != 0 || info.Delivered.Stream != 0 || info.NumPending != 0 || info.NumAckPending != 0 {
				t.Fatalf("with notification held the broker must report all four counters zero: %+v, err=%v", info, err)
			}
			args = append(args, "--token-file", unauthenticatedToken(t))
			env := envGetter(map[string]string{"DATABASE_URL": db.Pool.Config().ConnString(), "NATS_URLS": url, "XDG_CONFIG_HOME": t.TempDir()})
			var out, errOut bytes.Buffer
			if code := runSubcommand(ctx, args, env, &out, &errOut); code != 0 {
				t.Fatalf("ci-purge: code=%d out=%q err=%q", code, &out, &errOut)
			}
			if _, err := js.GetMsg(bus.Stream, 1, nats.Context(ctx)); !errors.Is(err, nats.ErrMsgNotFound) {
				t.Fatalf("sequence 1 should be purged after recording its gap: %v", err)
			}
			if tc.cutoff == "--seq" {
				later, err := js.GetMsg(bus.Stream, 2, nats.Context(ctx))
				if err != nil || string(later.Data) != "after" {
					t.Fatalf("sequence 2 should survive the bounded purge: %v, err=%v", later, err)
				}
			}
			var gaps int
			if err := db.Pool.QueryRow(ctx, `select count(*) from ci_event_gaps where first_seq = 1 and last_seq = 1`).Scan(&gaps); err != nil || gaps != 1 {
				t.Fatalf("removed stored unacknowledged sequence 1 with %d recorded gaps, want 1 (err=%v)", gaps, err)
			}
		})
	}
}
