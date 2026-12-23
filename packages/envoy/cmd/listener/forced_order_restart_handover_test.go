//go:build odatrace

package main

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const ackProcessed = testnats.Point("ack.processed")

const nextOwnerConnection = "next-owner-session-consumers"

// A hand-over to a next owner that starts through a restart at the ack floor returns frames
// stamped at the same instant in stream order, each exactly once and each as its first delivery.
// TestAHandOverReturnsFramesSentAtTheSameInstantInStreamOrder holds the same order for a next
// owner whose pull request already waits at the server when the naks arrive.
//
// The session's relay moves to a second listener of its machine. That listener gains the durable
// binding (setOwned(true)), so its relay starts through sessionRelays.restart, which restarts the
// session's consumer while the first listener still holds every frame, and then sends its pull
// request. The restart ends the first listener's pull with 409 Consumer Deleted. That listener's
// run holds no wake (holdFramesAtOneInstant), so it waits on the fake clock for its retry backoff,
// which never passes, and keeps every frame. The first listener then lets the binding go, before
// or after the 409 reaches its pull, and either way its run hands every frame back with a nak
// (handOver). The hook holds the next owner's pull request where the server reads it off that
// listener's connection (testnats.ClientPublish), before the server routes it to the consumer,
// until the server reports every hand-over nak handled (ackProcessed): the order in which the next
// owner's request is still in flight when the naks arrive.
//
// Each frame comes back as delivery 1. When the next owner's restart reads the consumer, every
// message the first listener holds awaits an ack, so KeepListed refuses to keep the consumer and
// RestartAtFloor deletes it and creates it again at its ack floor
// (internal/bus/session_consumers.go). Each message is then a first delivery of the new consumer,
// which delivers them in stream order and drops the hand-over naks, since it holds none of those
// messages pending (nats-server's processNak). Delivery 1 shows that the restart, not the naks,
// gave the messages back.
//
//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook), a process-wide CompareAndSwap that refuses a second test hooking the server at once.
func TestForcedOrderAHandOverBeforeTheRestartedNextOwnersPullReturnsFramesInStreamOrder(t *testing.T) {
	old, fake := newRelayRigUnownedOnFakeClock(t)
	next := relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, old.url), old.url, old.url, nil,
		[]bus.ConnectOption{bus.WithName(nextOwnerConnection)}), old.url, relayPauseFirst, relayPauseMax, nil)
	next.relays.clock = fake

	sessionID := "ses_relay_restart_tied_" + id.New()
	consumer, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("session %s names no session consumer", sessionID)
	}
	standIn, stored := holdFramesAtOneInstant(t, old, fake, sessionID)
	testwait.Until(t, "the next owner's session cache to hold "+sessionID+" on consumer delivery", func() (string, bool) {
		entry, err := next.harness.sessions.Get(sessionID)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("delivery %q, machine %q", entry.Delivery, entry.MachineID),
			entry.Delivery == session.DeliveryConsumer && entry.MachineID == next.relays.machineID
	})
	ctx := testwait.Context(t)
	before, err := old.consumers.Info(ctx, sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s before the next owner's restart: %v", sessionID, err)
	}
	awaitSessionConsumerStored(t, old.harness.client.Conn, sessionID)

	hooks := testnats.Hook(t)
	pullRequest := hooks.Hold(testnats.ClientPublish, testnats.Subject("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+consumer),
		testnats.Where("published by the next owner's connection", func(e testnats.Event) bool {
			return strings.HasPrefix(e.Client, nextOwnerConnection)
		}))
	next.relays.setOwned(true)
	reached := pullRequest.Reached(t)
	restarted, err := old.consumers.Info(ctx, sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s after the next owner's restart: %v", sessionID, err)
	}
	t.Logf("the next owner's pull request is held at %s; the consumer was created at %s before the restart and at %s after it, with %d awaiting an ack and %d waiting",
		reached, before.Created, restarted.Created, restarted.NumAckPending, restarted.NumWaiting)

	mark := hooks.Mark()
	old.relays.setOwned(false)
	requireWholeRelayHandOver(t, old, sessionID, framesAtOneInstant)
	acks := "$JS.ACK." + bus.Stream + "." + consumer + "."
	for _, seq := range stored {
		handled := hooks.Await(t, ackProcessed, testnats.After(mark), testnats.Stream(bus.Stream),
			testnats.Where("an acknowledgement of seq "+strconv.FormatUint(seq, 10)+" on consumer "+consumer, func(e testnats.Event) bool {
				return strings.HasPrefix(e.Subject, acks) && e.Seq == seq
			}))
		t.Logf("the server handled the hand-over nak of seq %d: %s", seq, handled)
	}
	pullRequest.Release()

	back := standIn.receive(t, framesAtOneInstant)
	delivered := make([]uint64, len(back))
	order := make([]string, len(back))
	for i, frame := range back {
		if from := frame.listener(); from != next.relays.inbox {
			t.Fatalf("frame %d (seq %d) came from the relay at %s, want the next owner's at %s", i+1, frame.seq, from, next.relays.inbox)
		}
		count, err := strconv.ParseUint(frame.msg.Header.Get(bus.RelayHeaderDelivered), 10, 64)
		if err != nil {
			t.Fatalf("frame %d (seq %d) carries delivery count %q: %v", i+1, frame.seq, frame.msg.Header.Get(bus.RelayHeaderDelivered), err)
		}
		delivered[i] = count
		order[i] = fmt.Sprintf("%d/%d", frame.seq, count)
	}
	t.Logf("the next owner was sent, as seq/delivery: %v", order)
	for i, want := range stored {
		if back[i].seq != want {
			t.Fatalf("frames stamped at the same instant came back out of stream order: frame %d was seq %d, want %d; the next owner was sent %v", i+1, back[i].seq, want, order)
		}
		if delivered[i] != 1 {
			t.Fatalf("seq %d came back as delivery %d, want its first: the restart created the consumer again at its ack floor, so the next owner's pull is the new consumer's first delivery of each message", back[i].seq, delivered[i])
		}
	}
	next.noneThroughMarker(t, standIn, sessionID)
}
