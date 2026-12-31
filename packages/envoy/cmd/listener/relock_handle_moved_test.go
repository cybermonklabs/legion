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

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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

func waitingForHandleMove(caller string) (string, bool) {
	for _, trace := range goroutinetest.Traces() {
		if strings.Contains(trace, ".(*Client).awaitHandleMoved(") && strings.Contains(trace, caller) {
			header, _, _ := strings.Cut(trace, "\n")
			return trace, strings.Contains(header, "[select")
		}
	}
	return "no goroutine waits in bus.(*Client).awaitHandleMoved under " + caller, false
}
