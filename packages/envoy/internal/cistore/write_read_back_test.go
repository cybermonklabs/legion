package cistore

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAWriteWhoseCreateOrUpdateTheDropLostIsReadBackOnceTheConnectionIsBack(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		seeded bool
	}{
		{name: "a create", seeded: false},
		{name: "a compare-and-swap update", seeded: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := head{"example-org", "example-repo", "45", "4545454545454545454545454545454545454545"}
			hold := testnats.StartReplyHold(t, testnats.URL(t))
			t.Cleanup(hold.Restore)
			client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1), bus.WithReconnectWait(10*time.Millisecond))
			if err != nil {
				t.Fatalf("connect through the hold: %v", err)
			}
			t.Cleanup(client.Close)
			s := openStore(t, bustest.Fixture(client.Conn))
			_, steps, start := onBackoffFake(s)
			conn := client.Connection()
			checks := 1
			if row.seeded {
				if err := s.Record(context.Background(), h.check("check-0", 801, "completed", "success", "2026-09-24T01:00:00Z")); err != nil {
					t.Fatalf("seed the record: %v", err)
				}
				checks = 2
			}
			stream, err := client.JS().StreamInfo("KV_" + bus.CIStateBucket)
			if err != nil {
				t.Fatalf("read the bucket's stream before the write: %v", err)
			}
			before := stream.State.LastSeq

			held := hold.Hold(ciWrites + h.key())
			wrote := make(chan error, 1)
			go func() {
				wrote <- s.Record(context.Background(), h.check("check-1", 802, "completed", "success", "2026-09-24T01:01:00Z"))
				steps <- writeStep{returned: true}
			}()
			testwait.Receive(t, "the hold to withhold the reply of the record's write", held.Withheld())
			hold.Cut()
			testwait.Until(t, "nats.go to read the connection down through the cut", func() (string, bool) {
				return conn.Status().String(), !conn.IsConnected()
			})
			hold.Restore()

			step := testwait.Receive(t, "the write to return, or to arm a backoff", steps)
			if !step.returned {
				t.Fatalf("the write whose reply the drop lost armed a backoff due %v after it began, want it to wait for the reconnect", step.backoff.Sub(start))
			}
			if err := <-wrote; err != nil {
				t.Fatalf("the write whose reply the drop lost = %v, want nil once it read the record back", err)
			}
			if client.Connection() != conn {
				t.Fatal("the client replaced its connection, want the reconnect in place the row is about")
			}
			entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), h.key())
			if err != nil {
				t.Fatalf("read the record back: %v", err)
			}
			if entry.Revision() != before+1 {
				t.Fatalf("the record is at revision %d, want %d: the lost write's alone, after the bucket's %d", entry.Revision(), before+1, before)
			}
			st := getState(t, s, h.owner, h.repo, h.number, h.sha)
			if _, ok := st.Checks["check-1"]; !ok || len(st.Checks) != checks {
				t.Fatalf("the record holds %v, want %d checks, check-1 among them", st.Checks, checks)
			}
		})
	}
}
