package bus

import (
	"context"
	"math"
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
// request wait is the time left to the shared give-up (answered), so a read that only its wait
// ends holds the first run, and the run behind it, past the row's own waits, which then fail
// naming what they waited for. Under -timeout 0 the shared waits have no end and answered keeps
// the bus's 10 s request wait, which a read that only its wait ends would outlast inside the row,
// so the row gives the client a request wait of a day there: such a read then hangs the row, as
// every wait does under -timeout 0, rather than let it pass.
func TestAStreamEnsureWhoseReadTheDropLostFinishesOnceTheConnectionIsBack(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, uri, streamInfoSubject)
	// The keeper also puts the stream's age back, and the deployed subjects' refresh reads the
	// stream on the subject the relay drops; a period past the row keeps the one to the ensure and
	// the other out of the relay's count.
	options := answered(t, WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour))
	if _, bounded := testwait.GiveUpAt(t); !bounded {
		options = append(options, WithRequestWait(24*time.Hour))
	}
	client, err := ConnectOwningStream([]string{relay.URL()}, options...)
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
		testwait.Until(t, what, func() (uint64, bool) {
			reconnects := conn.Stats().Reconnects
			return reconnects, reconnects > before
		})
	}
	// The first cut's reconnect runs the hooks, and the relay drops every read of the stream that
	// run sends: however late the second cut comes, no resend of the first run (readAgain) is
	// answered, so the first run cannot put the stream's age back.
	relay.Arm(math.MaxInt)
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

	// The second cut drops the connection the first run's reads went out on, and only then does
	// the relay pass every read: the links that carried them are closed before it does, and the
	// first run's context ends once nats.go reports the drop (whileConnected). The hook is looked
	// for from just before the cut, not from the moment the poll of the reconnect took, which can
	// come after the ensure and the hook behind it.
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
