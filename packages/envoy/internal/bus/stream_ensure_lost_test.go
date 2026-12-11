package bus

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ensureAfterALostRequest bounds how long after a reconnect the stream's ensure that the reconnect
// lost a request of may take to finish, and the reconnect hook after it to run: the connection
// event, the ensure that event's run of the hooks makes on the connection that came back and the
// update behind it, with room for a loaded test machine, and far inside the JetStream context's
// wait (the bus's 10 s, the test's give-up for the row's client, answered).
const ensureAfterALostRequest = 2 * time.Second

// The stream's ensure on a connection event (ensureStreamOn, an owning client's first reconnect
// hook) whose read of the stream is lost with a connection that drops again mid-ensure finishes
// at the reconnect, and the hooks after it run then too. The relay drops the ensure's
// STREAM.INFO, so nothing answers it, and then cuts the link. What ends the read is the run's
// context (whileConnected), which the cut's disconnect ends: that run is superseded, and the run
// the reconnect brings ensures the stream again on the connection that came back. The row fails
// only with that context's bound on the ensure's requests, the read limit and its resend
// (readAgain) removed together.
// The stream's age, changed behind the client's back, is what the ensure puts back, so the row
// reads the ensure's end off the stream itself.
func TestAStreamEnsureWhoseReadIsLostWithItsConnectionFinishesAtTheReconnect(t *testing.T) {
	// Not parallel: the ensure and its hook must finish within ensureAfterALostRequest (2 s) of
	// the reconnect it times.
	uri := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, uri, streamInfoSubject)
	// The keeper also puts the stream's age back; its period on a clock nobody moves (keptOnFake)
	// keeps that to the ensure.
	client, err := ConnectOwningStream([]string{relay.URL()}, answered(t, keptOnFake(), WithReconnectWait(shortReconnectWait))...)
	if err != nil {
		t.Fatalf("connect the stream's owner through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	var hookMu sync.Mutex
	var hookRuns []time.Time
	client.AddReconnectHook(func(context.Context, *nats.Conn) error {
		hookMu.Lock()
		defer hookMu.Unlock()
		hookRuns = append(hookRuns, time.Now())
		return nil
	})
	firstHookRunAfter := func(at time.Time) (time.Time, bool) {
		hookMu.Lock()
		defer hookMu.Unlock()
		for _, run := range hookRuns {
			if !run.Before(at) {
				return run, true
			}
		}
		return time.Time{}, false
	}

	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the admin's JetStream context: %v", err)
	}
	changed := deployedStream(t, adminJS).Config
	changed.MaxAge = streamCfg.MaxAge + time.Hour
	if _, err := adminJS.UpdateStream(&changed); err != nil {
		t.Fatalf("change the stream's age behind the client: %v", err)
	}

	// The first cut's reconnect runs the hooks; the ensure's read of the stream goes out and the
	// relay drops it. The second cut drops the connection that read went out on.
	conn := client.Connection()
	relay.Arm(1)
	cutAndAwaitReconnect(t, relay, conn)
	awaitRelaySent(t, relay, 1)
	// The hook is looked for from just before the second cut, a moment before every hook run the
	// reconnect that follows brings. The ensure and the hook are timed from the last read that had
	// not yet seen that reconnect (cutAndAwaitReconnect's notYet), which came before it, so neither
	// is timed from a moment a loaded poll stamped after they had run.
	cut := time.Now()
	reconnected := cutAndAwaitReconnect(t, relay, conn).notYet

	// The wait ends once both have come, and fails the row as soon as a read finds either still
	// missing past ensureAfterALostRequest from the reconnect.
	var ensured, hooked time.Time
	testwait.Until(t, "the stream's ensure to finish and the hook after it to run", func() (string, bool) {
		if ensured.IsZero() && deployedStream(t, adminJS).Config.MaxAge == streamCfg.MaxAge {
			ensured = time.Now()
		}
		if hooked.IsZero() {
			if run, ok := firstHookRunAfter(cut); ok {
				hooked = run
			}
		}
		done := !ensured.IsZero() && !hooked.IsZero()
		if after := time.Since(reconnected); !done && after > ensureAfterALostRequest {
			t.Fatalf("%s after the reconnect the stream's age is %s (ensured %t) and the hook after the ensure ran %t; want the ensure finished and the hook run within %s of the reconnect",
				after.Round(time.Millisecond), deployedStream(t, adminJS).Config.MaxAge, !ensured.IsZero(), !hooked.IsZero(), ensureAfterALostRequest)
		}
		return fmt.Sprintf("ensured %t, hooked %t", !ensured.IsZero(), !hooked.IsZero()), done
	})
	ensuredAfter, hookedAfter := ensured.Sub(reconnected), hooked.Sub(reconnected)
	if ensuredAfter > ensureAfterALostRequest || hookedAfter > ensureAfterALostRequest {
		t.Fatalf("the stream's ensure whose read was lost with its connection finished %s after the reconnect and the hook after it ran %s after it; want both within ensureAfterALostRequest (%s), not the JetStream context's 10 s wait",
			ensuredAfter.Round(time.Millisecond), hookedAfter.Round(time.Millisecond), ensureAfterALostRequest)
	}
	t.Logf("the ensure finished %s and the hook after it ran %s after the reconnect", ensuredAfter.Round(time.Millisecond), hookedAfter.Round(time.Millisecond))
}
