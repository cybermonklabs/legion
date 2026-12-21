package bus

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A confirmed UNSUB leaves the drain open while receive is held. A reconnect in
// that state must be reported even when Release returns every held message by NAK.
// The row calls no Next, so the pull sends one request, at Pull, and every publish reaches the
// pull only on it, and its wait counts what nats.go holds for the inbox: that request draws
// deliveries alone while the row runs (pullsGetOnlyDeliveries), since one that expired before the
// publishes would leave the server nothing to deliver them on, and a status held behind receive
// would count as a delivery.
func TestAReleaseWhoseConnectionReconnectsDuringDrainReportsTheReconnectAndReturnsItsMessages(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	holdDetachClock(t, consumers)
	pullsGetOnlyDeliveries(t, consumers)
	const session = "ses_reconnect_during_drain"
	agent := contracts.LegacyAgentSubject(session)
	if _, err := consumers.Ensure(rowWait(t), session, []string{agent}, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	requireAckWait(t, consumers, session, consumers.ackWait)
	flushed := make(chan SessionPullFlushEnd, 1)
	consumers.SetFlushObserver(func(end SessionPullFlushEnd) {
		select {
		case flushed <- end:
		default:
		}
	})
	pull := pullSession(t, consumers, session)
	stored := make([]uint64, 0, 4)
	for i := range 2 {
		stored = append(stored, publishStored(t, owner, agent, fmt.Sprint(i)))
	}
	waitForQueued(t, pull, len(stored))

	pull.mu.Lock()
	letReceiveGo := sync.OnceFunc(pull.mu.Unlock)
	t.Cleanup(letReceiveGo)
	for i := range 2 {
		stored = append(stored, publishStored(t, owner, agent, fmt.Sprint(i+2)))
	}
	testwait.Until(t, "nats.go to hold two further real messages behind the queue barrier", func() (string, bool) {
		pending, _, err := pull.sub.Pending()
		return fmt.Sprintf("pending %d, error %v, queued %d", pending, err, len(pull.queue)), err == nil && pending >= 2 && len(pull.queue) == 2
	})
	waitForAckPending(t, consumers, session, len(stored))

	type answer struct {
		returned int
		err      error
	}
	live, cancelLive := context.WithCancel(rowWait(t))
	released := make(chan answer, 1)
	done := make(chan struct{})
	t.Cleanup(func() {
		cancelLive()
		letReceiveGo()
		<-done
	})
	go func() {
		defer close(done)
		returned, err := pull.Release(live)
		released <- answer{returned, err}
	}()
	if end := testwait.Receive(t, "Release's flush to answer while receive is held", flushed); end != SessionPullFlushAnswered {
		t.Fatalf("Release's flush ended %s, want the server's confirmation before the reconnect", end)
	}
	testwait.Until(t, "Release to record the answered flush before the reconnect", func() (string, bool) {
		pull.detachMu.Lock()
		confirmed := pull.detachConfirmed
		pull.detachMu.Unlock()
		return fmt.Sprintf("detachConfirmed %t", confirmed), confirmed
	})
	// Info's processWaiting retires the unsubscribed request before the reconnect
	// restores inbox interest, so it cannot take Release's NAKs from the next pull.
	testwait.Until(t, "the confirmed unsubscribe to leave no waiting pull request before reconnect", func() (string, bool) {
		info := consumerInfo(t, consumers, session)
		return fmt.Sprintf("NumWaiting %d", info.NumWaiting), info.NumWaiting == 0
	})

	conn := pull.watch.conn
	reconnects := conn.Stats().Reconnects
	if err := conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect in place during the drain: %v", err)
	}
	testwait.Until(t, "the real connection to reconnect while receive still holds the drain open", func() (string, bool) {
		connected, current := conn.IsConnected(), conn.Stats().Reconnects
		pending, _, err := pull.sub.Pending()
		return fmt.Sprintf("connected %t, reconnects %d (before %d), pending %d, error %v", connected, current, reconnects, pending, err), connected && current > reconnects && err == nil && pending >= 2
	})
	letReceiveGo()
	got := testwait.Receive(t, "Release to finish the reconnected drain and return its messages", released)
	const reconnectError = "reconnected while its inbox subscription drained"
	if got.err == nil || !strings.Contains(got.err.Error(), reconnectError) {
		t.Fatalf("Release did not report the reconnect during drain: returned %d messages, error %v; want an error containing %q", got.returned, got.err, reconnectError)
	}
	if got.returned != len(stored) {
		t.Fatalf("Release returned %d messages, want all %d held before and during the drain: %v", got.returned, len(stored), got.err)
	}

	again := pullSession(t, consumers, session)
	back := make(map[uint64]uint64, len(stored))
	for range stored {
		msg := next(t, again)
		back[msg.StreamSeq] = msg.Delivered
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack %d: %v", msg.StreamSeq, err)
		}
	}
	if len(back) != len(stored) {
		t.Fatalf("after Release the next pull got %v, want exactly %v, each as a second delivery", back, stored)
	}
	for _, sequence := range stored {
		if back[sequence] != 2 {
			t.Fatalf("after Release the next pull got %v, want sequence %d as a second delivery from Release's NAK, not the ack wait past the test deadline", back, sequence)
		}
	}
	waitForAckPending(t, consumers, session, 0)
}
