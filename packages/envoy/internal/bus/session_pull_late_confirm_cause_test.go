package bus

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A cancelled first caller leaves UNSUB frozen while the server delivers a third message.
// nats.go removes the inbox after its initial flush times out, before the link is restored.
// A later PONG proves the connection works, but cannot prove that the inbox lost no delivery.
// Release must report that late confirmation and return only the two messages already queued.
// The ack wait ends after the test deadline, so only Release's NAKs can deliver those messages again.
func TestALateDrainConfirmationReportsItsCauseAndReturnsOnlyQueuedMessages(t *testing.T) {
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
	drainBegun := make(chan struct{}, 1)
	consumers.SetDrainObserver(func() { drainBegun <- struct{}{} })

	const session = "ses_drain_late_confirm_cause"
	agent := contracts.LegacyAgentSubject(session)
	if _, err := consumers.Ensure(context.Background(), session, []string{agent}, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	requireAckWait(t, consumers, session, consumers.ackWait)

	var stored [2]uint64
	for i := range stored {
		stored[i] = publishStored(t, owner, agent, strconv.Itoa(i))
	}
	pull := pullSession(t, consumers, session)
	waitForQueued(t, pull, len(stored))
	waitForAckPending(t, consumers, session, len(stored))
	conn := pull.watch.conn
	reconnects := conn.Stats().Reconnects

	link.Freeze()
	first, cancelFirst := context.WithCancelCause(forgedWait(t))
	t.Cleanup(func() { cancelFirst(nil) })
	detached := make(chan error, 1)
	go func() { detached <- pull.Detach(first) }()
	testwait.Receive(t, "the first Detach to begin the drain on the frozen link", drainBegun)
	cancelFirst(errTestCallerStopped)
	if err := testwait.Receive(t, "the first Detach to return its caller's cancellation", detached); !errors.Is(err, errTestCallerStopped) {
		t.Fatalf("first Detach = %v, want %v", err, errTestCallerStopped)
	}

	// The server still has inbox interest because UNSUB is held in transit. Its third delivery
	// stays behind the frozen link, outside both nats.go's callback buffer and the pull's queue.
	third := publishStored(t, owner, agent, "2")
	testwait.Until(t, "the server to deliver the third message into the unconfirmed inbox", func() (string, bool) {
		info, err := owner.JS().ConsumerInfo(Stream, pull.name)
		if err != nil {
			return fmt.Sprintf("ConsumerInfo error %v", err), false
		}
		return fmt.Sprintf("NumAckPending=%d Delivered.Stream=%d Delivered.Consumer=%d NumRedelivered=%d", info.NumAckPending, info.Delivered.Stream, info.Delivered.Consumer, info.NumRedelivered),
			info.NumAckPending == 3 && info.Delivered.Stream == third && info.Delivered.Consumer == 3 && info.NumRedelivered == 0
	})
	testwait.Until(t, "nats.go checkDrained to remove the inbox subscription after its 10 s initial flush timeout", func() (bool, bool) {
		valid := pull.sub.IsValid()
		return valid, !valid
	})

	link.Restore()
	// A PONG on the same connection follows the third delivery and the held UNSUB. The read loop
	// has now processed that delivery without an inbox subscription, before Release can try a NAK.
	if err := conn.FlushWithContext(forgedWait(t)); err != nil {
		t.Fatalf("flush the restored connection after the inbox was removed: %v", err)
	}
	// Production handOverCtx has no deadline until a stop.
	returned, releaseErr := pull.Release(context.Background())
	t.Logf("Release after link restore: returned=%d err=%v (queued=%v, lost third sequence=%d)", returned, releaseErr, stored, third)
	// No typed error identifies this cause. Match only the missed-confirmation clause, not the
	// complete diagnostic. Connection errors and NAK failures do not establish this refusal.
	const lateConfirmationCause = "passed before Detach read the server's answer"
	if releaseErr == nil || !strings.Contains(releaseErr.Error(), lateConfirmationCause) {
		t.Errorf("Release returned %v, want the late-confirmation refusal containing %q after the inbox dropped sequence %d", releaseErr, lateConfirmationCause, third)
	}
	if errors.Is(releaseErr, nats.ErrConnectionClosed) || errors.Is(releaseErr, ErrReconnecting) {
		t.Errorf("Release reported an unrelated connection failure: %v", releaseErr)
	}
	if connected, current := conn.IsConnected(), conn.Stats().Reconnects; !connected || current != reconnects {
		t.Fatalf("the frozen connection closed or reconnected: connected=%t reconnects=%d (before %d); error %v", connected, current, reconnects, releaseErr)
	}
	if returned != len(stored) {
		t.Fatalf("Release returned %d messages, want the two queued sequences %v, not lost sequence %d: %v", returned, stored, third, releaseErr)
	}

	// Check the returned messages even when Release correctly reports an error. Their order is
	// the server's, but their identities and second-delivery counts must match Release's NAKs.
	again := pullSession(t, consumers, session)
	back := make(map[uint64]uint64, len(stored))
	for range stored {
		msg := next(t, again)
		back[msg.StreamSeq] = msg.Delivered
		if msg.Subject != agent {
			t.Fatalf("returned sequence %d was stored on %s, want %s", msg.StreamSeq, msg.Subject, agent)
		}
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack returned message %d: %v", msg.StreamSeq, err)
		}
	}
	if len(back) != len(stored) || back[stored[0]] != 2 || back[stored[1]] != 2 {
		t.Fatalf("after Release the next pull got %v, want only queued sequences %v, each as a second delivery; sequence %d was held outside the inbox", back, stored, third)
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
