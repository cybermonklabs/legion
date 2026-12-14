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

// A CI record write whose KV read the close of its client's connection cut off reads that close by
// the client's state (kvErrorLasts). The store's KV calls take the connection's watch
// (bus.KeyValue), so on a running client the close is the loss, bus.ErrRequestLostWithConnection,
// which is transient: the write waits for the client's new connection and tries again within its
// budget. The store moves to that connection the way the listener moves it, by its Rewatch
// registered as the client's reconnect hook, which runs only after the client has reconnected. So
// the write finds the store's handle still on the closed connection once the client is back, and
// backs off until the hook has moved the store (reconnected, bus.ReconnectedOn); then the retry
// lands the record. The row holds the hook through two of those backoffs, so every run waits on
// the handle of the replaced connection. On a client that was stopped the close stays
// nats.ErrConnectionClosed, which lasts: the write fails at once, arming no backoff. The hold
// withholds the write's read (the direct get of the record's key), so the close comes while the
// read waits for its reply. The store's clock is a fake that reports each backoff the write arms
// and moves only when the row moves it (onBackoffFake), so a write that returned at once is told
// apart from one that retried by what the fake heard, not by a time.
//
// The control is the write that tried again after one backoff whatever handle the store held,
// with the bus answering nats.ErrConnectionClosed for a call on a connection its running client
// has replaced (watchedOn): its attempt on the old handle fails the write at once.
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
			// moveStore lets the reconnect hook's Rewatch go; moved reports what it answered.
			moveStore := make(chan struct{})
			moved := make(chan error, 1)
			client.AddReconnectHook(func(ctx context.Context, conn *natsgo.Conn) error {
				select {
				case <-moveStore:
				case <-ctx.Done():
					return ctx.Err()
				}
				err := s.Rewatch(ctx, conn)
				select {
				case moved <- err:
				default:
				}
				return err
			})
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
			// The client has reconnected (the write armed its backoff only once bus.Reconnected
			// said so), and the hook has not moved the store.
			if conn := s.kv().Conn(); conn != old || client.Connection() == old {
				t.Fatalf("at the write's backoff the store's handle is on %p and the client on %p, want the handle on the closed connection %p and the client on another", conn, client.Connection(), old)
			}
			fake.Set(step.backoff)
			step = testwait.Receive(t, "the write to arm its next backoff while the store's handle is on the closed connection, or to return", steps)
			if step.returned {
				err := <-wrote
				t.Fatalf("the write, with the store's handle on the closed connection and the reconnect hook not yet run, returned %v (nats.ErrConnectionClosed %t, ErrRequestLostWithConnection %t, kvErrorLasts %t), want it to back off and try again",
					err, errors.Is(err, natsgo.ErrConnectionClosed), errors.Is(err, bus.ErrRequestLostWithConnection), kvErrorLasts(err))
			}
			close(moveStore)
			if err := testwait.Receive(t, "the reconnect hook to move the store to the client's new connection", moved); err != nil {
				t.Fatalf("the reconnect hook's Rewatch: %v", err)
			}
			if conn := s.kv().Conn(); conn == old || conn != client.Connection() {
				t.Fatalf("the reconnect hook left the store's handle on %p, want the client's connection %p", conn, client.Connection())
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
