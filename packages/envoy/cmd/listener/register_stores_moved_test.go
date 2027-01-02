package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/testkit/goroutinetest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func TestARegistrationWaitsForItsStoresToMoveBeforeItPlansAgain(t *testing.T) {
	t.Parallel()
	rig, hold, client := mainHeldRig(t)
	rig.deps.clock = clocktest.New(time.Unix(0, 0))
	caches := listenerCaches(rig.harness.registry, rig.harness.sessions, nil, nil)
	moveStores := make(chan struct{})
	move := sync.OnceFunc(func() { close(moveStores) })
	t.Cleanup(move)
	moved := make(chan error, 1)
	var rewatched atomic.Bool
	client.AddReconnectHook(func(ctx context.Context, conn *natsgo.Conn) error {
		select {
		case <-moveStores:
		case <-ctx.Done():
			return ctx.Err()
		}
		rewatched.Store(true)
		err := rewatchListenerKVWatchers(ctx, conn, caches)
		select {
		case moved <- err:
		default:
		}
		return err
	})
	const sessionID = "ses_register_stores_moved"
	held := hold.Hold("$KV." + bus.InterestBucket + ".")
	type answer struct {
		status int
		body   string
	}
	answers, ids := make(chan answer, 1), make(chan uint64, 1)
	go func() {
		ids <- goroutinetest.ID()
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(consumerRegistration(sessionID, "epoch-1"))))
		answers <- answer{recorder.Code, recorder.Body.String()}
	}()
	registration := testwait.Receive(t, "the registration's goroutine to start", ids)
	testwait.UntilBeforeAnswer(t, "the hold withheld the answer to its write of its interest row", "the registration", answers, func() (withheld, _ bool) {
		select {
		case <-held.Withheld():
			return true, true
		default:
			return false, false
		}
	})
	old := client.Connection()
	old.Close()
	hold.Release()

	const again = "listener registers the session again: a store request lost its NATS connection, which is back"
	passes := func() int { return strings.Count(rig.harness.logs.String(), again) }
	stands := testwait.UntilBeforeAnswer(t, "its wait in the bus for its stores to move, or a pass that it logs as made again", "the registration", answers, func() (string, bool) {
		if made := passes(); made > 0 {
			return fmt.Sprintf("%d passes made again", made), true
		}
		return goroutinetest.WaitsIn(registration, "select", ".(*Client).awaitHandleMoved")
	})
	if made := passes(); made != 0 {
		t.Fatalf("the registration made %d passes again while the reconnect hook had not moved its stores off the closed connection, want none before the move", made)
	}
	if !strings.Contains(stands, ".registersAgain(") {
		t.Fatalf("the registration is past the wait for its stores to move before it plans again, and nobody saw it there. What the listener logged of the session:\n%sThe registration now: %s",
			strings.Join(logLines(rig.harness.logs.String(), sessionID), ""), stands)
	}
	if client.Connection() == old || rewatched.Load() {
		t.Fatal("the registration waited with the client still on the closed connection or the stores already moved; the row needs the stores on the closed one and the client on another")
	}

	move()
	if err := testwait.Receive(t, "the reconnect hook to move the stores to the client's new connection", moved); err != nil {
		t.Fatalf("the reconnect hook's rewatch: %v", err)
	}
	got := testwait.Receive(t, "the registration's answer", answers)
	if got.status != http.StatusOK {
		t.Fatalf("the registration whose stores the hook moved answered %d %s, want 200", got.status, got.body)
	}
	if made := passes(); made != 1 {
		t.Fatalf("the registration logged %d passes made again, want the one after the hook moved its stores", made)
	}
}
