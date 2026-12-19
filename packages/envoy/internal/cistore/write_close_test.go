package cistore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A CI record write whose KV read the close of its client's connection cut off reads that close by
// the client's state (kvErrorLasts). The store's KV calls take the connection's watch
// (bus.KeyValue), so on a running client the close is the loss, bus.ErrRequestLostWithConnection,
// which is transient: the write waits for the client's new connection and tries again within its
// budget. The store moves to that connection the way the listener moves it, by its Rewatch
// registered as the client's reconnect hook, which runs only after the client has reconnected. So
// the write's wait for the connection waits on, once the client is back, until a run of the hooks
// has ended (reconnected, bus.Reconnected); then the retry lands the record. The row holds the hook
// until the write waits there, with the store's handle on the closed connection and no backoff
// armed. On a client that was stopped the close stays nats.ErrConnectionClosed, which lasts: the
// write fails at once, arming no backoff. The hold withholds the write's read (the direct get of
// the record's key), so the close comes while the read waits for its reply. The store's clock is a
// fake that reports each backoff the write arms and moves only when the row moves it
// (onBackoffFake), so a write that returned at once or backed off is told apart from one that
// waits for the hook by what the fake heard, not by a time.
//
// The control is the write's wait on bus.Reconnected without its wait for the hooks: each retry on
// the old handle answers the loss again at once, the write never waits in the bus, and the row
// fails at the test's give-up.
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
				_, err := s.Record(context.Background(), h.check("check-0", 800, "completed", "success", "2026-09-24T01:00:00Z"))
				wrote <- err
				steps <- writeStep{returned: true}
			}()
			testwait.Receive(t, "the hold to withhold the write's read", held.Withheld())
			old := client.Connection()
			row.close(client)
			if !row.running {
				step := testwait.Receive(t, "the write to arm a backoff, or to return", steps)
				hold.Release()
				if !step.returned {
					t.Fatalf("the write on a stopped client armed a backoff due %v after it began, want it failed at once", step.backoff.Sub(start))
				}
				err := <-wrote
				if !errors.Is(err, natsgo.ErrConnectionClosed) || errors.Is(err, bus.ErrRequestLostWithConnection) || !kvErrorLasts(err) {
					t.Fatalf("the write on a stopped client = %v, want nats.ErrConnectionClosed, which lasts, and not the loss", err)
				}
				return
			}
			var step writeStep
			testwait.Until(t, "the write to wait in the bus for the reconnect hook to move the store, or to arm a backoff, or to return", func() (string, bool) {
				select {
				case step = <-steps:
					return fmt.Sprintf("the write stepped %+v", step), true
				default:
				}
				return waitingForHandleMove()
			})
			hold.Release()
			if step.returned {
				err := <-wrote
				t.Fatalf("the write whose read a running client's close cut off returned at once with %v (nats.ErrConnectionClosed %t, ErrRequestLostWithConnection %t, kvErrorLasts %t), want it to try again",
					err, errors.Is(err, natsgo.ErrConnectionClosed), errors.Is(err, bus.ErrRequestLostWithConnection), kvErrorLasts(err))
			}
			if !step.backoff.IsZero() {
				t.Fatalf("the write armed a backoff due %v after it began with the store's handle on the closed connection and the reconnect hook not yet run, want it to wait for the hook", step.backoff.Sub(start))
			}
			// The client has reconnected (bus.Reconnected waits for the hooks only once the client
			// is connected again), and the hook has not moved the store.
			if conn := s.kv().Conn(); conn != old || client.Connection() == old {
				t.Fatalf("while the write waits for the hook the store's handle is on %p and the client on %p, want the handle on the closed connection %p and the client on another", conn, client.Connection(), old)
			}
			close(moveStore)
			if err := testwait.Receive(t, "the reconnect hook to move the store to the client's new connection", moved); err != nil {
				t.Fatalf("the reconnect hook's Rewatch: %v", err)
			}
			if conn := s.kv().Conn(); conn == old || conn != client.Connection() {
				t.Fatalf("the reconnect hook left the store's handle on %p, want the client's connection %p", conn, client.Connection())
			}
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

// waitingForHandleMove reports whether a write waits in the bus for a run of the reconnect hooks to
// end before it calls the store's handle again (reconnected, bus.Reconnected's awaitHandleMoved),
// with that goroutine's trace.
func waitingForHandleMove() (string, bool) {
	for _, trace := range goroutinetest.Traces() {
		if strings.Contains(trace, ".(*Client).awaitHandleMoved(") && strings.Contains(trace, ".(*Store).reconnected(") {
			header, _, _ := strings.Cut(trace, "\n")
			return trace, strings.Contains(header, "[select")
		}
	}
	return "no goroutine waits in bus.(*Client).awaitHandleMoved under the store's reconnected", false
}
