package bus

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"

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

	ctx := context.Background()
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

	// While the link is frozen, the server has not seen UNSUB, so a third message is delivered
	// into the inbox on the pull's still-open pull request and held in the proxy.
	third := publishStored(t, owner, agent, "2")
	stored = append(stored, third)
	testwait.Until(t, "the server to deliver the third message into the unconfirmed inbox", func() (string, bool) {
		info, err := owner.JS().ConsumerInfo(Stream, pull.name)
		if err != nil {
			return fmt.Sprintf("ConsumerInfo error %v", err), false
		}
		return fmt.Sprintf("NumAckPending=%d Delivered=%d", info.NumAckPending, info.Delivered.Stream), info.NumAckPending == 3
	})

	// Wait for nats.go's checkDrained to time out its 10 s Flush and remove the inbox subscription.
	testwait.Until(t, "nats.go checkDrained to remove the inbox subscription after its 10 s flush timeout", func() (bool, bool) {
		valid := pull.sub.IsValid()
		return valid, !valid
	})

	link.Restore()
	// Production handOverCtx has no deadline until a stop.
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
}
