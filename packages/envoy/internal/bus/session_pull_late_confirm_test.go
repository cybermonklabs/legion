//go:build testhooks

package bus

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
	drainBegun := make(chan struct{}, 1)
	consumers.SetDrainObserver(func() { drainBegun <- struct{}{} })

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
	pull := pullSession(t, consumers, session, PullRequeued(3))
	waitForQueued(t, pull, 2)
	waitForAckPending(t, consumers, session, 2)
	conn := pull.watch.conn
	reconnects := conn.Stats().Reconnects

	link.Freeze()
	first, cancelFirst := context.WithCancelCause(rowWait(t))
	t.Cleanup(func() { cancelFirst(nil) })
	detached := make(chan error, 1)
	go func() { detached <- pull.Detach(first) }()
	testwait.Receive(t, "the first Detach to begin the drain on the frozen link", drainBegun)
	cancelFirst(errTestCallerStopped)
	if err := testwait.Receive(t, "the first Detach to return its caller's cancellation", detached); !errors.Is(err, errTestCallerStopped) {
		t.Fatalf("first Detach = %v, want %v", err, errTestCallerStopped)
	}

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

	testwait.Until(t, "nats.go checkDrained to remove the inbox subscription after its 10 s initial flush timeout", func() (bool, bool) {
		valid := pull.sub.IsValid()
		return valid, !valid
	})

	link.Restore()
	if err := conn.FlushWithContext(rowWait(t)); err != nil {
		t.Fatalf("flush the restored connection after the inbox was removed: %v", err)
	}
	returned, err := pull.Release(context.Background(), nil)
	t.Logf("Release after link restore: returned=%d err=%v (stored=%v)", returned, err, stored)
	if err == nil {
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

	marker := requireMarkerNext(t, owner, again, agent)
	if err := marker.Ack(); err != nil {
		t.Fatalf("ack the marker after the returned messages: %v", err)
	}
	waitForAckPending(t, consumers, session, 1)
}

// The connection came back just before the hand-over, and nats.go has not reported the loss yet: the
// server confirms the end of the inbox subscription on the new connection alone, and can hold the old
// one with the request on it.
func TestAPullDetachedBeforeItsLossIsReportedMayLeaveItsRequest(t *testing.T) {
	t.Parallel()
	_, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_unreported_loss"
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{contracts.LegacyAgentSubject(session)}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	mine, err := ConnectSessionConsumers([]string{testnats.URL(t)}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect a session consumers connection of this row's own: %v", err)
	}
	t.Cleanup(mine.Close)
	pull := pullSession(t, mine, session)
	pull.watch.life, pull.watch.changed = make(chan struct{}), nil

	conn := pull.watch.conn
	before := conn.Stats().Reconnects
	if err := conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect: %v", err)
	}
	waitUntil(t, "the connection to come back", func() (bool, string) {
		return conn.IsConnected() && conn.Stats().Reconnects > before, conn.Status().String()
	})
	if err := pull.Detach(ctx); err != nil {
		t.Fatalf("detach on the new connection: %v", err)
	}
	if pull.watch.lost() {
		t.Fatal("the loss was reported, so this row does not hold the report back")
	}
	if !pull.MayLeaveRequest() {
		t.Fatal("the pull says it left no request, while the connection that carried it was replaced")
	}
}
