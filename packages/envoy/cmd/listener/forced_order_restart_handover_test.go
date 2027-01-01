//go:build odatrace

package main

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const ackProcessed = testnats.Point("ack.processed")

const nextOwnerConnection = "next-owner-session-consumers"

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
	leavePullWaiting(t, old.harness.client.Conn, sessionID)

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
	if restarted.Created.Equal(before.Created) {
		t.Fatalf("control: the next owner's restart kept the consumer of %s, want it created again", sessionID)
	}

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

	back := standIn.receive(t, 1)
	standIn.reply(back[0], bus.RelayReplyReceived)
	back = append(back, standIn.receive(t, framesAtOneInstant-1)...)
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
