package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// handleWaitBound is the longest wait a registration arms on the routes' clock while its stores are
// still on a connection the client replaced (bus.ReconnectedOn's backoff, at most 50 ms). Every
// other bound a registration arms there is half a second or more, so a deadline under this one is
// that wait.
const handleWaitBound = 100 * time.Millisecond

// A registration whose interest row write the close of the listener's main connection cut off
// waits, making no pass, until the reconnect hook has moved the interest and session registries to
// the connection the client dialled in place of the closed one, then plans again and answers 200
// (registersAgain, bus.ReconnectedOn). The hook runs only after the client has reconnected, and a
// pass made before it goes on handles of the closed connection, which answer the loss again at
// once. The row registers the hook as main does (rewatchListenerKVWatchers over listenerCaches)
// and holds it until the registration has armed its wait on the routes' clock, a fake nothing else
// moves, with no line of a pass made again by then. It then lets the hook run, moves the fake past
// that wait, and requires 200 and exactly one such line.
//
// The control is registersAgain on bus.Reconnected alone: the registration makes pass after pass
// on the closed connection's handles, each logging the line, and arms no wait.
func TestARegistrationWaitsForItsStoresToMoveBeforeItPlansAgain(t *testing.T) {
	t.Parallel()
	rig, hold, client := mainHeldRig(t)
	fake := clocktest.New(time.Unix(0, 0))
	rig.deps.clock = fake
	start := fake.Now()
	caches := listenerCaches(rig.harness.registry, rig.harness.sessions, nil, nil)
	moveStores := make(chan struct{})
	moved := make(chan error, 1)
	client.AddReconnectHook(func(ctx context.Context, conn *natsgo.Conn) error {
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
	waits := func(armed []time.Time) bool {
		return slices.ContainsFunc(armed, func(at time.Time) bool { return at.Sub(start) < handleWaitBound })
	}
	testwait.Until(t, "the registration to arm its wait for its stores to move, or to log a pass made again", func() (string, bool) {
		armed, made := fake.Armed(), passes()
		return fmt.Sprintf("armed %v after %v, %d passes made again", armed, start, made), waits(armed) || made > 0
	})
	if made := passes(); made != 0 {
		t.Fatalf("the registration made %d passes again while the reconnect hook had not moved its stores off the closed connection, want none before the move", made)
	}
	if conn := client.Connection(); conn == old || rig.harness.registry.OnConnection(conn) || rig.harness.sessions.OnConnection(conn) {
		t.Fatal("the registration armed its wait with the client still on the closed connection or the stores already moved; the row needs the stores on the closed one and the client on another")
	}

	close(moveStores)
	if err := testwait.Receive(t, "the reconnect hook to move the stores to the client's new connection", moved); err != nil {
		t.Fatalf("the reconnect hook's rewatch: %v", err)
	}
	if _, set := fake.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		for _, at := range armed {
			if at.Sub(start) < handleWaitBound {
				return at, true
			}
		}
		return now, false
	}); !set {
		t.Fatal("the registration's wait for its stores was no longer armed once the hook had moved them")
	}
	got := testwait.Receive(t, "the registration's answer", answers)
	if got.status != http.StatusOK {
		t.Fatalf("the registration whose stores the hook moved answered %d %s, want 200", got.status, got.body)
	}
	if made := passes(); made != 1 {
		t.Fatalf("the registration logged %d passes made again, want the one after the hook moved its stores", made)
	}
}
