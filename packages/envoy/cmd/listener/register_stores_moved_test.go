package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A registration whose interest row write the close of the listener's main connection cut off
// waits, making no pass, until the reconnect hook has moved the interest and session registries to
// the connection the client dialled in place of the closed one, then plans again and answers 200
// (registersAgain, bus.Reconnected). The hook runs only after the client has reconnected, and a
// pass made before it goes on handles of the closed connection, which answer the loss again at
// once; so the registration's wait for the connection waits on in the bus until a run of the hooks
// has ended (awaitHandleMoved). The row registers the hook as main does (rewatchListenerKVWatchers
// over listenerCaches) and holds it until the registration waits there, with no line of a pass
// made again by then. It then lets the hook run and requires 200 and exactly one such line. The
// listener's clock is a fake nothing moves, so no budget of the registration ends while the row
// holds the hook.
//
// The control is registersAgain on bus.Reconnected without that wait: the registration makes pass
// after pass on the closed connection's handles, each logging the line, and never waits in the bus.
func TestARegistrationWaitsForItsStoresToMoveBeforeItPlansAgain(t *testing.T) {
	t.Parallel()
	rig, hold, client := mainHeldRig(t)
	rig.deps.clock = clocktest.New(time.Unix(0, 0))
	caches := listenerCaches(rig.harness.registry, rig.harness.sessions, nil, nil)
	moveStores := make(chan struct{})
	moved := make(chan error, 1)
	// rewatched is set as the hook begins to move the stores, the only thing that moves them, so
	// while it is unset both registries' handles are on the connection they were opened on.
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
	answers := make(chan answer, 1)
	go func() {
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(consumerRegistration(sessionID, "epoch-1"))))
		answers <- answer{recorder.Code, recorder.Body.String()}
	}()
	testwait.Receive(t, "the hold to withhold the answer to the registration's write of its interest row", held.Withheld())
	old := client.Connection()
	old.Close()
	hold.Release()

	const again = "listener registers the session again: a store request lost its NATS connection, which is back"
	passes := func() int { return strings.Count(rig.harness.logs.String(), again) }
	testwait.Until(t, "the registration to wait in the bus for its stores to move, or to log a pass made again", func() (string, bool) {
		if made := passes(); made > 0 {
			return fmt.Sprintf("%d passes made again", made), true
		}
		return waitingForHandleMove(".registersAgain(")
	})
	if made := passes(); made != 0 {
		t.Fatalf("the registration made %d passes again while the reconnect hook had not moved its stores off the closed connection, want none before the move", made)
	}
	if client.Connection() == old || rewatched.Load() {
		t.Fatal("the registration waited with the client still on the closed connection or the stores already moved; the row needs the stores on the closed one and the client on another")
	}

	close(moveStores)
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
