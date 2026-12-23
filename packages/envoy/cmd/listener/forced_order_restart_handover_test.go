//go:build odatrace

// The forced-order row of a hand-over whose next owner starts through a restart at the ack floor
// (sessionRelays.restart): the session's relay moves to a second listener of its machine, and the
// first listener's hand-over reaches the session's consumer while the second one's pull request is
// still on its way there.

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

// ackProcessed is the hooked server's point right after a consumer's processInboundAcks has applied
// one acknowledgement it took off the consumer's ack queue (testdata/hooked/v<version>/server.patch,
// after processAck): a nak reported there has been handled, whatever applying it did.
const ackProcessed = testnats.Point("ack.processed")

// nextOwnerConnection names the session-consumer connection of the listener the session moves to,
// so the hold tells its publishes from the first listener's, whose connection keeps the default
// name.
const nextOwnerConnection = "next-owner-session-consumers"

// A hand-over to a next owner that starts through a restart at the ack floor returns frames
// stamped at the same instant in stream order, each exactly once and each as its first delivery.
// TestAHandOverReturnsFramesSentAtTheSameInstantInStreamOrder holds the same order for a next
// owner whose pull request already waits at the server when the naks arrive.
//
// The session's relay moves to a second listener of its machine. That listener gains the durable
// binding (setOwned with a term), so its relay starts through sessionRelays.restart, which restarts the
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
	// Unowned until holdFramesAtOneInstant has registered the session through it.
	old, fake := newRelayRigUnownedOnFakeClock(t)
	// The listener the session moves to: a second task of the same machine id on the same account
	// (testnats.URL gives a test one account however often it asks), so its session cache reads the
	// registration the first one wrote and its relay pulls the same session consumer. It holds no
	// durable binding until the row hands it over. Its relay runs on the first one's fake clock,
	// which nothing moves, so neither relay pauses or retries on its own: when the next owner's
	// restart ends the first listener's pull (409 Consumer Deleted), that relay waits out its retry
	// backoff on the fake clock until it loses the binding. The wake of the registration
	// holdFramesAtOneInstant makes, which the loop may send after that relay's restart started its
	// pull, does not end that wait: the restart read that registration (relayRun.waitRetry).
	next := relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, old.url), old.url, old.url, nil,
		[]bus.ConnectOption{bus.WithName(nextOwnerConnection)}), old.url, relayPauseFirst, relayPauseMax, nil)
	next.relays.clock = fake

	sessionID := "ses_relay_restart_tied_" + id.New()
	consumer, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("session %s names no session consumer", sessionID)
	}
	standIn, stored := holdFramesAtOneInstant(t, old, fake, sessionID)
	// Gaining the binding starts a relay for each session the listener's cache holds for its
	// machine, so the cache holds this one before the row hands the binding over.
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
	// The next owner's restart deletes the consumer, which delivered every message the first
	// listener holds, and creates it again under the same name (RestartAtFloor), so the consumer's
	// state file must first hold the position the server reports (awaitSessionConsumerStored). The
	// stand-in answers no frame, so no ack is on its way to move that position after the wait.
	awaitSessionConsumerStored(t, old.harness.client.Conn, sessionID)

	hooks := testnats.Hook(t)
	pullRequest := hooks.Hold(testnats.ClientPublish, testnats.Subject("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+consumer),
		testnats.Where("published by the next owner's connection", func(e testnats.Event) bool {
			return strings.HasPrefix(e.Client, nextOwnerConnection)
		}))
	next.relays.setOwned(endlessTerm())
	reached := pullRequest.Reached(t)
	restarted, err := old.consumers.Info(ctx, sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s after the next owner's restart: %v", sessionID, err)
	}
	t.Logf("the next owner's pull request is held at %s; the consumer was created at %s before the restart and at %s after it, with %d awaiting an ack and %d waiting",
		reached, before.Created, restarted.Created, restarted.NumAckPending, restarted.NumWaiting)

	// The first listener lets the binding go, so its run hands over every frame it holds while the
	// next owner's pull request is held.
	mark := hooks.Mark()
	old.relays.clearOwned(nil)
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
	// No message comes back twice. Every hand-over nak was handled before the next owner's pull
	// request went on, so a repeat a nak caused would already wait on the consumer, which delivers
	// a redelivery ahead of a message stored later (nats-server's getNextMsg); and nothing moves the
	// relays' clock or registers the session again, so nothing restarts the next owner's relay to
	// send from the ack floor again. A marker stored now must be the next frame.
	next.noneThroughMarker(t, standIn, sessionID)
}
