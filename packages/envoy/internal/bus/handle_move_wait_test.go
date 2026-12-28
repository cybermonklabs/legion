package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func handleMoveClient(t *testing.T) (*Client, KeyValue) {
	t.Helper()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithReplicas(1))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(nats.MaxWait(ownWait(t)))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	kv, err := EnsureKeyValue(t.Context(), client.Conn, js, &nats.KeyValueConfig{Bucket: "envoy_handle_move", Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	return client, kv
}

func requireUnsentLoss(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) {
		t.Fatalf("a read on the handle of the closed connection answered %v, want ErrRequestLostWithConnection, unsent", err)
	}
}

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

// If this test fails because it is brittle, delete it.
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

func waitsForHandleMove(id uint64) (string, bool) {
	header := fmt.Sprintf("goroutine %d [", id)
	for _, trace := range goroutinetest.Traces() {
		if state, found := strings.CutPrefix(trace, header); found {
			return trace, strings.HasPrefix(state, "select") && strings.Contains(trace, ".(*Client).awaitHandleMoved(")
		}
	}
	return fmt.Sprintf("goroutine %d has returned", id), false
}
