package bus

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The stream's ensure on a connection event (ensureStreamOn, an owning client's first reconnect
// hook) whose read of the stream the drop of a connection that drops again mid-ensure lost ends
// that read at the drop, and finishes once the connection is back, at the reconnect, and the
// hooks after it run then too. The relay drops every STREAM.INFO the first reconnect's run sends,
// so nothing answers it, and then cuts the link. What ends the read is the run's context
// (whileConnected), which the cut's disconnect ends: that run is superseded, and the run the
// reconnect brings ensures the stream again on the connection that came back. The row fails only
// with that context's bound on the ensure's requests, the read limit and its resend (readAgain)
// removed together.
// The stream's age, changed behind the client's back, is what the ensure puts back, so the row
// reads the ensure's end off the stream itself.
//
// No wait of the row has a span of its own, and no verdict reads how long the ensure took: a
// loaded machine can take seconds over the reconnect's run with nothing wrong. What tells a read
// the cut ended from one that waited out its JetStream wait is that wait itself: the client's
// request wait runs to the shared give-up (untilGiveUp), so a read that only its wait ends holds
// the first run, and the run behind it, past the row's own waits, which then fail naming what they
// waited for.
func TestAStreamEnsureWhoseReadTheDropLostFinishesOnceTheConnectionIsBack(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, uri, streamInfoSubject)
	client, err := ConnectOwningStream([]string{relay.URL()},
		answered(t, WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour), WithRequestWait(untilGiveUp(t)))...)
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

	conn := client.Connection()
	reconnectedAfter := func(what string, before uint64) {
		t.Helper()
		testwait.Until(t, what+" (the last read is its reconnect count)", func() (uint64, bool) {
			reconnects := conn.Stats().Reconnects
			return reconnects, reconnects > before
		})
	}
	relay.Arm(1 << 30)
	reconnects := conn.Stats().Reconnects
	relay.Drop()
	reconnectedAfter("the first reconnect through the relay", reconnects)
	testwait.Until(t, "the relay to drop the first run's read of the stream", func() (int, bool) {
		sent := relay.Sent()
		return sent, sent > 0
	})
	if age := deployedStream(t, adminJS).Config.MaxAge; age == streamCfg.MaxAge {
		t.Fatalf("the stream's age is back at %s before the second cut, so the row cannot tell the second run's ensure from the first's", age)
	}

	cut := time.Now()
	reconnects = conn.Stats().Reconnects
	relay.Drop()
	relay.Arm(0)
	reconnectedAfter("the second reconnect through the relay", reconnects)

	type ensureRead struct {
		Age    time.Duration
		Hooked bool
	}
	testwait.Until(t, "the second run's ensure to put the stream's age back and the hook after it to run", func() (ensureRead, bool) {
		read := ensureRead{Age: deployedStream(t, adminJS).Config.MaxAge}
		_, read.Hooked = firstHookRunAfter(cut)
		return read, read.Age == streamCfg.MaxAge && read.Hooked
	})
	hooked, _ := firstHookRunAfter(cut)
	t.Logf("the hook after the ensure ran %s after the second cut", hooked.Sub(cut).Round(time.Millisecond))
}
