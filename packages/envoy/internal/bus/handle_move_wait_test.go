package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// handleMoveClient is a client owning the stream on the test's server, and a bucket handle opened
// on its first connection as the listener opens its stores' (EnsureKeyValue), which no reconnect
// hook moves.
func handleMoveClient(t *testing.T) (*Client, KeyValue) {
	t.Helper()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(nats.MaxWait(ownWait(t)))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	kv, err := EnsureKeyValue(testwait.Context(t), client.Conn, js, &nats.KeyValueConfig{Bucket: "envoy_handle_move", Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	return client, kv
}

// requireUnsentLoss fails the row unless err is the loss of a read on a handle of a connection the
// client has replaced: ErrRequestLostWithConnection, unsent (watchedOn).
func requireUnsentLoss(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) {
		t.Fatalf("a read on the handle of the closed connection answered %v, want ErrRequestLostWithConnection, unsent", err)
	}
}

// A hook that reads through a bucket handle the client's recovery has not moved yet, and asks
// Reconnected whether to read again under its run's context, is answered false at once: the wait
// for a handle's move ends at the end of a run of the hooks (awaitHandleMoved), and this run cannot
// end while its hook waits. The row's hook reads on the handle of the connection the client
// replaced, which answers the loss, unsent, and the row requires the hook to return with
// Reconnected's false.
//
// The control is awaitHandleMoved without its inHookRun answer: the hook waits for the end of its
// own run, which never comes, and the row fails at the test's give-up.
func TestAHookAskingToRetryACallOnAHandleItsRunHasNotMovedIsAnsweredFalse(t *testing.T) {
	t.Parallel()
	client, kv := handleMoveClient(t)
	old := client.Connection()
	type answer struct {
		lost    error
		retried bool
	}
	answers := make(chan answer, 1)
	client.AddReconnectHook(func(ctx context.Context, conn *nats.Conn) error {
		if conn == old {
			return nil
		}
		_, err := kv.Get("key")
		retried := Reconnected(ctx, err)
		select {
		case answers <- answer{lost: err, retried: retried}:
		default:
		}
		return nil
	})
	old.Close()
	got := testwait.Receive(t, "the hook to read on the closed connection's handle and ask Reconnected whether to read again", answers)
	requireUnsentLoss(t, got.lost)
	if got.retried {
		t.Fatal("Reconnected reported a retry for a hook's read on a handle its own run had not moved; want false under the run's context")
	}
}

// A run of the reconnect hooks that fails ends a wait for a bucket handle's move as one that
// succeeds does (awaitHandleMoved, endHookRun): the hooks stop at the first that fails, and one
// before it may have moved the caller's store, so a caller is not held until a run succeeds, which
// a hook that fails on every run never gives. The row's one hook fails on every run; it holds the
// first until a read on the handle of the closed connection has answered the loss and Reconnected
// waits for the run, then lets it fail, and requires Reconnected's true with the hooks still due.
//
// The control is endHookRun called only when a run succeeds: Reconnected waits on after the failed
// run, through every rerun the recovery makes, and the row fails at the test's give-up.
func TestAFailedRunOfTheHooksEndsTheWaitForAHandlesMove(t *testing.T) {
	t.Parallel()
	client, kv := handleMoveClient(t)
	old := client.Connection()
	errMove := errors.New("the store's move failed")
	entered := make(chan struct{}, 1)
	fail := make(chan struct{})
	client.AddReconnectHook(func(ctx context.Context, conn *nats.Conn) error {
		if conn == old {
			return nil
		}
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-fail:
		case <-ctx.Done():
			return ctx.Err()
		}
		return errMove
	})
	old.Close()
	testwait.Receive(t, "the hooks' run on the connection the client dialled in place of the closed one to begin", entered)
	_, lost := kv.Get("key")
	requireUnsentLoss(t, lost)

	ids := make(chan uint64, 1)
	retried := make(chan bool, 1)
	go func() {
		ids <- goroutinetest.ID()
		retried <- Reconnected(testwait.Context(t), lost)
	}()
	id := testwait.Receive(t, "Reconnected's goroutine to start", ids)
	testwait.Until(t, "Reconnected to wait for the run of the hooks to end (the last read is its goroutine)", func() (string, bool) {
		return waitsForHandleMove(id)
	})
	close(fail)
	if !testwait.Receive(t, "Reconnected's answer once the run of the hooks failed", retried) {
		t.Fatal("Reconnected reported no retry once the run of the hooks had ended in a failure; want a retry at that end")
	}
	if _, err := client.HookStall(); !errors.Is(err, errMove) || !client.hooksDue() {
		t.Fatalf("the hooks are due %t with the last run's error %v once Reconnected answered; want them due after a run that failed with %v", client.hooksDue(), err, errMove)
	}
}

// waitsForHandleMove reports whether the goroutine id waits in awaitHandleMoved for a run of the
// reconnect hooks to end, with its trace.
func waitsForHandleMove(id uint64) (string, bool) {
	header := fmt.Sprintf("goroutine %d [", id)
	for _, trace := range goroutinetest.Traces() {
		if state, found := strings.CutPrefix(trace, header); found {
			return trace, strings.HasPrefix(state, "select") && strings.Contains(trace, ".(*Client).awaitHandleMoved(")
		}
	}
	return fmt.Sprintf("goroutine %d has returned", id), false
}
