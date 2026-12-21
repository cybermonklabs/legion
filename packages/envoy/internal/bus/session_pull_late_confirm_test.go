package bus

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A link freezes after Drain starts and the first caller cancels before the server confirms UNSUB
// (as sessionRelays.restart's 5 s callCtx does). While UNSUB is held in transit, the server
// delivers a third message into the inbox on the pull's still-open pull request. At 10 s, nats.go's
// checkDrained ignores its nc.Flush() timeout and removes the inbox subscription (sub.IsValid()
// becomes false). When the link heals, nats.go silently drops that third delivery and the server
// then takes UNSUB. A later Release (as sessionRelays.handOver with a live no-deadline handOverCtx)
// must report an error rather than answering nil while a delivered message was never returned.
// The ack wait ends after the test deadline, so only Release's NAKs can deliver the queued
// messages again. Both must return as second deliveries, while the third remains unacked. The
// pull's request waits at the server past the test deadline too (pastTheDeadline, as the
// consumers' pullExpires): one that expired while the link was frozen would leave the server
// nothing to deliver the third message on, however late it comes.
func TestAReleaseAfterNatsDrainDroppedTheInboxReportsTheLostDelivery(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	link := testnats.StartProxy(t, uri)
	t.Cleanup(link.Restore)
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	consumers, err := ConnectSessionConsumers([]string{link.URL()}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	consumers.ackWait = pastTheDeadline(t)
	consumers.pullExpires = pastTheDeadline(t)
	drainBegun := make(chan struct{}, 1)
	consumers.SetDrainObserver(func() { drainBegun <- struct{}{} })
	// The detach clock holds still from just before the first Detach, so that Detach's flush waits
	// for the row's cancel however late it comes. Release reads the real clock again, so the
	// refusal the row requires is nats.go's real bound's: a fake the row moved to the bound would
	// call a confirmation late under a bound of any length.
	var heldAt atomic.Pointer[time.Time]
	consumers.detachClock = clocktest.WithNow(movedAtTheGiveUp(t, clocktest.New(time.Now())), func() time.Time {
		if at := heldAt.Load(); at != nil {
			return *at
		}
		return time.Now()
	})

	ctx := testwait.Context(t)
	const session = "ses_drain_late_confirm"
	agent := contracts.LegacyAgentSubject(session)
	if _, err := consumers.Ensure(ctx, session, []string{agent}, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	requireAckWait(t, consumers, session, consumers.ackWait)

	var stored []uint64
	for i := range 2 {
		stored = append(stored, publishStored(t, owner, agent, strconv.Itoa(i)))
	}
	pull := pullSession(t, consumers, session)
	waitForQueued(t, pull, 2)
	waitForAckPending(t, consumers, session, 2)
	conn := pull.watch.conn
	reconnects := conn.Stats().Reconnects

	link.Freeze()
	first, cancelFirst := context.WithCancelCause(rowWait(t))
	t.Cleanup(func() { cancelFirst(nil) })
	detached := make(chan error, 1)
	at := time.Now()
	heldAt.Store(&at)
	go func() { detached <- pull.Detach(first) }()
	testwait.Receive(t, "the first Detach to begin the drain on the frozen link", drainBegun)
	cancelFirst(errTestCallerStopped)
	if err := testwait.Receive(t, "the first Detach to return its caller's cancellation", detached); !errors.Is(err, errTestCallerStopped) {
		t.Fatalf("first Detach = %v, want %v", err, errTestCallerStopped)
	}

	// While the link is frozen, the server has not seen UNSUB, so a third message is delivered
	// into the inbox on the pull's still-open pull request and held in the proxy.
	third := publishStored(t, owner, agent, "2")
	stored = append(stored, third)
	testwait.Until(t, "the server to deliver the third message into the unconfirmed inbox", func() (string, bool) {
		info, err := owner.JS().ConsumerInfo(Stream, pull.name)
		if err != nil {
			return fmt.Sprintf("ConsumerInfo error %v", err), false
		}
		return fmt.Sprintf("NumAckPending=%d Delivered.Stream=%d Delivered.Consumer=%d NumRedelivered=%d", info.NumAckPending, info.Delivered.Stream, info.Delivered.Consumer, info.NumRedelivered),
			info.NumAckPending == 3 && info.Delivered.Stream == third && info.Delivered.Consumer == 3 && info.NumRedelivered == 0
	})

	// Wait for nats.go's checkDrained to time out its 10 s initial Flush and remove the inbox subscription.
	testwait.Until(t, "nats.go checkDrained to remove the inbox subscription after its 10 s initial flush timeout", func() (bool, bool) {
		valid := pull.sub.IsValid()
		return valid, !valid
	})

	link.Restore()
	// A PONG on the same connection follows the third delivery and the held UNSUB. The read loop
	// has now processed that delivery without an inbox subscription, before Release can try a NAK.
	if err := conn.FlushWithContext(rowWait(t)); err != nil {
		t.Fatalf("flush the restored connection after the inbox was removed: %v", err)
	}
	// Production handOverCtx has no deadline until a stop.
	heldAt.Store(nil)
	returned, err := pull.Release(context.Background())
	t.Logf("Release after link restore: returned=%d err=%v (stored=%v)", returned, err, stored)
	if err == nil {
		// Ack every message Release returned so only unreturned deliveries remain in NumAckPending.
		again := pullSession(t, consumers, session)
		gotSeqs := make([]uint64, 0, returned)
		for range returned {
			msg := next(t, again)
			gotSeqs = append(gotSeqs, msg.StreamSeq)
			if ackErr := msg.Ack(); ackErr != nil {
				t.Fatalf("ack returned message %d: %v", msg.StreamSeq, ackErr)
			}
		}
		testwait.Until(t, "the server to record the acks of the returned messages", func() (string, bool) {
			info, err := owner.JS().ConsumerInfo(Stream, pull.name)
			if err != nil {
				return fmt.Sprintf("ConsumerInfo error %v", err), false
			}
			return fmt.Sprintf("NumAckPending=%d AckFloor=%d", info.NumAckPending, info.AckFloor.Stream), info.NumAckPending == len(stored)-returned
		})
		info, infoErr := owner.JS().ConsumerInfo(Stream, pull.name)
		if infoErr != nil {
			t.Fatalf("ConsumerInfo after acks: %v", infoErr)
		}
		t.Fatalf("Release reported nil while returning only %d of %d delivered messages (returned seqs %v); seq %d was dropped by nats.go and remains unacked on the server (NumAckPending=%d)",
			returned, len(stored), gotSeqs, third, info.NumAckPending)
	}
	if !errors.Is(err, errSessionPullLateConfirmation) {
		t.Errorf("Release returned %v, want the late-confirmation refusal after the inbox dropped sequence %d", err, third)
	}
	if errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, ErrReconnecting) {
		t.Errorf("Release reported an unrelated connection failure: %v", err)
	}
	if connected, current := conn.IsConnected(), conn.Stats().Reconnects; !connected || current != reconnects {
		t.Fatalf("the frozen connection closed or reconnected: connected=%t reconnects=%d (before %d); error %v", connected, current, reconnects, err)
	}
	queued := stored[:2]
	if returned != len(queued) {
		t.Fatalf("Release returned %d messages, want the two queued sequences %v, not lost sequence %d: %v", returned, queued, third, err)
	}

	// Check the returned messages even when Release correctly reports an error. Their order is
	// the server's, but their identities and second-delivery counts must match Release's NAKs.
	again := pullSession(t, consumers, session)
	back := make(map[uint64]uint64, len(queued))
	for range queued {
		msg := next(t, again)
		back[msg.StreamSeq] = msg.Delivered
		if msg.Subject != agent {
			t.Fatalf("returned sequence %d was stored on %s, want %s", msg.StreamSeq, msg.Subject, agent)
		}
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack returned message %d: %v", msg.StreamSeq, err)
		}
	}
	if len(back) != len(queued) || back[queued[0]] != 2 || back[queued[1]] != 2 {
		t.Fatalf("after Release the next pull got %v, want only queued sequences %v, each as a second delivery; sequence %d was held outside the inbox", back, queued, third)
	}
	left := waitForAckPending(t, consumers, session, 1)
	t.Logf("after acking returned sequences %v, lost sequence %d remains unacked on the server (NumAckPending=%d AckFloor=%d)", back, third, left.NumAckPending, left.AckFloor.Stream)

	// A later marker proves Release returned no third delivery or extra copy ahead of it.
	// The third message stays unacked because it was dropped, not returned to the next pull.
	marker := requireMarkerNext(t, owner, again, agent)
	if err := marker.Ack(); err != nil {
		t.Fatalf("ack the marker after the returned messages: %v", err)
	}
	waitForAckPending(t, consumers, session, 1)
}
