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

func TestAStreamEnsureWhoseReadTheDropLostFinishesOnceTheConnectionIsBack(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, uri, streamInfoSubject)
	client, err := ConnectOwningStream([]string{relay.URL()},
		answered(t, WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour), requestsUntilGiveUp(t))...)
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

// requestsUntilGiveUp is the client's request wait ending at the test's give-up
// (WithRequestWaitUntil), and untilGiveUp's day under -timeout 0, where answered sets none.
func requestsUntilGiveUp(t *testing.T) ConnectOption {
	if end, bounded := testwait.GiveUpAt(t); bounded {
		return WithRequestWaitUntil(end)
	}
	return WithRequestWait(untilGiveUp(t))
}
