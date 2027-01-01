package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARegistrationsConfirmCutOffByAReplacedConnectionMakesNoPassBeforeItsStoresMove(t *testing.T) {
	t.Parallel()
	rig, _, client := mainHeldRig(t)
	rig.deps.clock = clocktest.New(time.Unix(0, 0))
	caches := listenerCaches(rig.harness.registry, rig.harness.sessions, nil, nil)
	entered := make(chan struct{}, 1)
	moveStores := make(chan struct{})
	move := sync.OnceFunc(func() { close(moveStores) })
	t.Cleanup(move)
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
	reached, proceed := make(chan uint64, 1), make(chan struct{})
	goOn := sync.OnceFunc(func() { close(proceed) })
	t.Cleanup(goOn)
	rig.deps.consumers.beforeRepairPlan = func() {
		if passes.Add(1) == 1 {
			reached <- goroutinetest.ID()
			<-proceed
		}
	}
	answered := postAsync(rig, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1"))
	registration := testwait.Receive(t, "the registration's confirm to begin its first pass", reached)
	if err := js.DeleteConsumer(bus.Stream, name); err != nil {
		t.Fatalf("delete the session's consumer under the confirm: %v", err)
	}
	old := client.Connection()
	old.Close()
	testwait.Receive(t, "the reconnect hooks' run on the connection the client dialled in place of the closed one to begin", entered)
	if client.Connection() == old {
		t.Fatal("the hooks ran with the client still on the closed connection; the row needs the client on another")
	}
	goOn()

	const unread = "listener could not read the record of a session whose consumer it is repairing"
	stands := testwait.Until(t, "the registration to wait in the bus for the reconnect hook to move its stores, to answer, or to make a second pass of its confirm", func() (string, bool) {
		if made := passes.Load(); made > 1 {
			return fmt.Sprintf("%d passes made", made), true
		}
		select {
		case status := <-answered:
			return fmt.Sprintf("it answered %d", status), true
		default:
		}
		return goroutinetest.WaitsIn(registration, "select", ".(*Client).awaitHandleMoved")
	})
	if made := passes.Load(); made != 1 {
		t.Fatalf("the confirm made %d passes while the reconnect hook had not moved its stores off the closed connection, want the one the close cut off", made)
	}
	if !strings.Contains(stands, ".(*sessionDelivery).confirmRegistered(") {
		t.Fatalf("the confirm is over with %d passes made, and nobody saw it wait for its stores to move. What the listener logged of the session:\n%s\nThe registration now: %s",
			passes.Load(), strings.Join(loggedWith(rig, sessionID), "\n"), stands)
	}
	if lines := loggedWith(rig, unread); len(lines) != 1 {
		t.Fatalf("the confirm logged %d lines of a record it could not read before the move, want the one of its first pass", len(lines))
	}
	if users := lockUsers(&rig.deps.consumers.locks, sessionID); users != 0 {
		t.Fatalf("%d callers hold or wait for %s's lock while the confirm waits for its stores to move, want none: the wait holds no lock", users, sessionID)
	}

	move()
	if err := testwait.Receive(t, "the reconnect hook to move the stores to the client's new connection", moved); err != nil {
		t.Fatalf("the reconnect hook's rewatch: %v", err)
	}
	if status := testwait.Receive(t, "the registration's answer", answered); status != http.StatusOK {
		t.Fatalf("the registration whose confirm waited for its stores to move answered %d, want 200", status)
	}
	if made := passes.Load(); made != 2 {
		t.Fatalf("the confirm made %d passes in all, want the one the close cut off and the one after the move", made)
	}
	if lines := loggedWith(rig, unread); len(lines) != 1 {
		t.Fatalf("the confirm logged %d lines of a record it could not read, want only its first pass's", len(lines))
	}
	requireFilters(t, rig, sessionID)
}

func loggedWith(rig *sessionConsumerRig, words string) []string {
	return slices.DeleteFunc(strings.Split(rig.harness.logs.String(), "\n"), func(line string) bool { return !strings.Contains(line, words) })
}
