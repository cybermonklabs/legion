package cistore

import (
	"context"
	"errors"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// F-reader-cistore: a CI record write whose KV read the close of its client's connection cut off
// reads that close by the client's state (kvErrorLasts). The store's KV calls take the
// connection's watch (bus.KeyValue), so on a running client the close is the loss,
// bus.ErrRequestLostWithConnection, which is transient: the write arms a backoff and tries again
// within its budget, and once the listener has moved the store to the client's new connection
// (Rewatch, as its reconnect hook does) the retry lands the record. On a client that was stopped the
// close stays nats.ErrConnectionClosed, which lasts: the write fails at once, arming no backoff.
// The hold withholds the write's read (the direct get of the record's key), so the close comes
// while the read waits for its reply. The store's clock is a fake that reports each backoff the
// write arms and moves only when the row moves it (onBackoffFake), so a write that returned at once
// is told apart from one that retried by what the fake heard, not by a time.
func TestAWriteARunningClientsCloseCutOffRetriesAndAStoppedClientsFailsAtOnce(t *testing.T) {
	h := head{"example-org", "example-repo", "42", "7777777777777777777777777777777777777777"}
	for _, row := range []struct {
		name string
		// close closes client's connection under the write's read: the connection alone, which
		// the client replaces, or the whole client.
		close   func(client *bus.Client)
		running bool
	}{
		{"a running client's connection closed", func(client *bus.Client) { client.Connection().Close() }, true},
		{"a stopped client", (*bus.Client).Close, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			hold := testnats.StartReplyHold(t, testnats.URL(t))
			client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1))
			if err != nil {
				t.Fatalf("connect through the hold: %v", err)
			}
			t.Cleanup(client.Close)
			s := openStore(t, bustest.Fixture(client.Conn))
			fake, steps, start := onBackoffFake(s)
			held := hold.Hold("$JS.API.DIRECT.GET.KV_" + bus.CIStateBucket)
			wrote := make(chan error, 1)
			go func() {
				wrote <- s.Record(context.Background(), h.check("check-0", 800, "completed", "success", "2026-09-24T01:00:00Z"))
				steps <- writeStep{returned: true}
			}()
			testwait.Receive(t, "the hold to withhold the write's read", held.Withheld())
			old := client.Connection()
			row.close(client)
			step := testwait.Receive(t, "the write to arm a backoff, or to return", steps)
			hold.Release()
			if !row.running {
				if !step.returned {
					t.Fatalf("the write on a stopped client armed a backoff due %v after it began, want it failed at once", step.backoff.Sub(start))
				}
				err := <-wrote
				if !errors.Is(err, natsgo.ErrConnectionClosed) || errors.Is(err, bus.ErrRequestLostWithConnection) || !kvErrorLasts(err) {
					t.Fatalf("the write on a stopped client = %v, want nats.ErrConnectionClosed, which lasts, and not the loss", err)
				}
				return
			}
			if step.returned {
				err := <-wrote
				t.Fatalf("the write whose read a running client's close cut off returned at once with %v (nats.ErrConnectionClosed %t, ErrRequestLostWithConnection %t, kvErrorLasts %t), want it to arm a backoff and try again",
					err, errors.Is(err, natsgo.ErrConnectionClosed), errors.Is(err, bus.ErrRequestLostWithConnection), kvErrorLasts(err))
			}
			t.Logf("the write armed a backoff due %v after it began", step.backoff.Sub(start))
			testwait.Until(t, "the client to be connected on its new connection", func() (struct{}, bool) {
				conn := client.Connection()
				return struct{}{}, conn != old && conn.Status() == natsgo.CONNECTED
			})
			if err := s.Rewatch(testwait.Context(t), client.Connection()); err != nil {
				t.Fatalf("move the store to the client's new connection: %v", err)
			}
			fake.Set(step.backoff)
			driveBackoffs(t, fake, steps, start)
			if err := <-wrote; err != nil {
				t.Fatalf("the write retried after its read's loss = %v, want the record landed", err)
			}
			if checks := getState(t, s, h.owner, h.repo, h.number, h.sha).Checks; len(checks) != 1 {
				t.Fatalf("the record holds %d checks, want the write's one", len(checks))
			}
		})
	}
}
