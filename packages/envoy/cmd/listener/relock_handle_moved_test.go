package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A registration's confirm of its session's consumer (confirmRegistered) whose record read the
// close of the listener's main connection cut off makes no second pass before the reconnect hook
// has moved the session registry to the connection the client dialled in place of the closed one:
// its relock (relockAfterReconnect) lets the session's lock go and waits in the bus until a run of
// the hooks has ended (bus.Reconnected), and only then reads again, on the moved handle, and
// creates the consumer a delete took away. The row registers the hook as main does
// (rewatchListenerKVWatchers over listenerCaches) and holds it. Inside the confirm's first pass it
// deletes the session's consumer and closes the main connection; once the hooks' run on the
// replacement has begun it lets the pass read. It requires the confirm to wait in the bus with one
// pass made, one WARN logged and the session's lock free, then lets the hook move the stores and
// requires 200, a second pass and the consumer back. The listener's clock is a fake nothing moves,
// so no budget of the registration ends while the row holds the hook.
//
// The control is bus.Reconnected without that wait (awaitHandleMoved): it reports true once the
// client is connected, and the confirm makes pass after pass on the closed connection's handle,
// each logging the WARN, until the hook runs; the row fails at the second pass.
func TestARegistrationsConfirmCutOffByAReplacedConnectionMakesNoPassBeforeItsStoresMove(t *testing.T) {
	t.Parallel()
	rig, _, client := mainHeldRig(t)
	rig.deps.clock = clocktest.New(time.Unix(0, 0))
	caches := listenerCaches(rig.harness.registry, rig.harness.sessions, nil, nil)
	entered := make(chan struct{}, 1)
	moveStores := make(chan struct{})
	moved := make(chan error, 1)
	client.AddReconnectHook(func(ctx context.Context, conn *natsgo.Conn) error {
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-moveStores:
		case <-ctx.Done():
			return ctx.Err()
		}
		err := rewatchListenerKVWatchers(ctx, conn, caches)
		select {
		case moved <- err:
		default:
		}
		return err
	})
	const sessionID = "ses_relock_handle_moved"
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("%s names no session consumer", sessionID)
	}
	js, err := testnats.Connect(t, testnats.URL(t)).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on the server: %v", err)
	}
	var passes atomic.Int32
	reached, proceed := make(chan struct{}), make(chan struct{})
	rig.deps.consumers.beforeRepairPlan = func() {
		if passes.Add(1) == 1 {
			close(reached)
			<-proceed
		}
	}
	answered := postAsync(rig, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1"))
	testwait.Receive(t, "the registration's confirm to begin its first pass", reached)
	if err := js.DeleteConsumer(bus.Stream, name); err != nil {
		t.Fatalf("delete the session's consumer under the confirm: %v", err)
	}
	old := client.Connection()
	old.Close()
	testwait.Receive(t, "the reconnect hooks' run on the connection the client dialled in place of the closed one to begin", entered)
	if client.Connection() == old {
		t.Fatal("the hooks ran with the client still on the closed connection; the row needs the client on another")
	}
	close(proceed)

	const unread = "listener could not read the record of a session whose consumer it is repairing"
	warned := func() int { return strings.Count(rig.harness.logs.String(), unread) }
	testwait.Until(t, "the confirm to wait in the bus for the reconnect hook to move its stores, or to make a second pass", func() (string, bool) {
		if made := passes.Load(); made > 1 {
			return fmt.Sprintf("%d passes made", made), true
		}
		return waitingForHandleMove(".(*sessionDelivery).relockAfterReconnect(")
	})
	if made := passes.Load(); made != 1 {
		t.Fatalf("the confirm made %d passes while the reconnect hook had not moved its stores off the closed connection, want the one the close cut off", made)
	}
	if lines := warned(); lines != 1 {
		t.Fatalf("the confirm logged %d lines of a record it could not read before the move, want the one of its first pass", lines)
	}
	if users := lockUsers(&rig.deps.consumers.locks, sessionID); users != 0 {
		t.Fatalf("%d callers hold or wait for %s's lock while the confirm waits for its stores to move, want none: the wait holds no lock", users, sessionID)
	}

	close(moveStores)
	if err := testwait.Receive(t, "the reconnect hook to move the stores to the client's new connection", moved); err != nil {
		t.Fatalf("the reconnect hook's rewatch: %v", err)
	}
	if status := testwait.Receive(t, "the registration's answer", answered); status != http.StatusOK {
		t.Fatalf("the registration whose confirm waited for its stores to move answered %d, want 200", status)
	}
	if made := passes.Load(); made != 2 {
		t.Fatalf("the confirm made %d passes in all, want the one the close cut off and the one after the move", made)
	}
	if lines := warned(); lines != 1 {
		t.Fatalf("the confirm logged %d lines of a record it could not read, want only its first pass's", lines)
	}
	requireFilters(t, rig, sessionID)
}

// waitingForHandleMove reports whether a goroutine whose stack holds caller waits in the bus for a
// run of the reconnect hooks to end before it calls a bucket handle again (bus.Reconnected's
// awaitHandleMoved), with that goroutine's trace.
func waitingForHandleMove(caller string) (string, bool) {
	for _, trace := range goroutinetest.Traces() {
		if strings.Contains(trace, ".(*Client).awaitHandleMoved(") && strings.Contains(trace, caller) {
			header, _, _ := strings.Cut(trace, "\n")
			return trace, strings.Contains(header, "[select")
		}
	}
	return "no goroutine waits in bus.(*Client).awaitHandleMoved under " + caller, false
}
