package bus

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

// ensureAfterALostRequest bounds how long after a reconnect the stream's ensure that the reconnect
// lost a request of may take to finish, and the reconnect hook after it to run: the connection
// event, the ensure that event's run of the hooks makes on the connection that came back and the
// update behind it, with room for a loaded test machine.
const ensureAfterALostRequest = 2 * time.Second

// The stream's ensure on a connection event (ensureStreamOn, an owning client's first reconnect
// hook) whose read of the stream the drop of a connection that drops again mid-ensure lost ends
// that read at the drop, and finishes once the connection is back, at the reconnect, and the
// hooks after it run then too. The relay drops the ensure's STREAM.INFO, so nothing answers it,
// and then cuts the link. What ends the read is the run's context (whileConnected), which the
// cut's disconnect ends: that run is superseded, and the run the reconnect brings ensures the
// stream again on the connection that came back. The row fails only with that context's bound on
// the ensure's requests, the read limit and its resend (readAgain) removed together. The client's
// JetStream wait lasts until the test's give-up (untilGiveUp), so an ensure that waits it out
// finishes past any redial, however slow, rather than within ensureAfterALostRequest of a reconnect
// that came near the end of a shorter wait.
// The stream's age, changed behind the client's back, is what the ensure puts back, so the row
// reads the ensure's end off the stream itself.
func TestAStreamEnsureWhoseReadTheDropLostFinishesOnceTheConnectionIsBack(t *testing.T) {
	// Not parallel: the ensure and its hook must finish within ensureAfterALostRequest (2 s) of
	// the reconnect it times.
	uri := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, uri, streamInfoSubject)
	// The keeper also puts the stream's age back; a period past the row keeps that to the ensure.
	client, err := ConnectOwningStream([]string{relay.URL()}, WithKeepInterval(time.Hour), WithRequestWait(untilGiveUp(t)))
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
	adminJS, err := admin.JetStream()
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
	// The hook is looked for from just before the second cut, not from the moment the poll of the
	// reconnect took (reconnected): the ensure and the hook behind it finish within a few
	// milliseconds of the reconnect, so a loaded test whose poll woke later than that stamped a
	// moment after the hook had run, and waited out the 15 s for a run that was behind it. A figure
	// below that is how long before the stamp the step ran.
	cut := time.Now()
	reconnected := cutAndAwaitReconnect(t, relay, conn)

	var ensured, hooked time.Time
	deadline := reconnected.Add(15 * time.Second)
	for ensured.IsZero() || hooked.IsZero() {
		if time.Now().After(deadline) {
			t.Fatalf("15s after the reconnect the stream's age is %s (ensured %t) and the hook after the ensure ran %t; want the ensure finished and the hook run within %s of the reconnect",
				deployedStream(t, adminJS).Config.MaxAge, !ensured.IsZero(), !hooked.IsZero(), ensureAfterALostRequest)
		}
		if ensured.IsZero() && deployedStream(t, adminJS).Config.MaxAge == streamCfg.MaxAge {
			ensured = time.Now()
		}
		if hooked.IsZero() {
			if run, ok := firstHookRunAfter(cut); ok {
				hooked = run
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	ensuredAfter, hookedAfter := ensured.Sub(reconnected), hooked.Sub(reconnected)
	if ensuredAfter > ensureAfterALostRequest || hookedAfter > ensureAfterALostRequest {
		t.Fatalf("the stream's ensure whose read was lost with its connection finished %s after the reconnect and the hook after it ran %s after it; want both within ensureAfterALostRequest (%s), not at the end of the JetStream context's wait",
			ensuredAfter.Round(time.Millisecond), hookedAfter.Round(time.Millisecond), ensureAfterALostRequest)
	}
	t.Logf("the ensure finished %s and the hook after it ran %s after the reconnect", ensuredAfter.Round(time.Millisecond), hookedAfter.Round(time.Millisecond))
}
