//go:build odatrace

// The forced-order row of a hand-over whose naks reach the server only after the next owner,
// started through a restart at the ack floor (sessionRelays.restart), was handed every message, in
// each consumer naming mode.

package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// firstOwnerConnection names the session-consumer connection of the listener the session moves
// from, so the hold takes that listener's hand-over naks alone.
const firstOwnerConnection = "first-owner-session-consumers"

// A hand-over whose naks reach the server only after the session's next owner, started through a
// restart at the ack floor, was handed every message still sends the session each frame once, in
// stream order. TestForcedOrderAHandOverBeforeTheRestartedNextOwnersPullReturnsFramesInStreamOrder
// forces the naks ahead of the next owner's pull request; this row forces them behind the
// deliveries that pull request is answered with, in each consumer naming mode.
//
// The session's relay moves to a second listener of its machine. That listener gains the durable
// binding (setOwned(true)), so its relay starts through sessionRelays.restart, which finds every
// message the first listener holds awaiting an ack, creates the consumer again at its ack floor
// and pulls it. The first listener lets the binding go at once, and its run hands every frame
// back with a nak (handOver). The hook holds the first of those naks where the server reads it off
// the first listener's connection (testnats.ClientPublish), before the server matches it against
// any subscription, and with it every later publish of that connection, until the session's
// stand-in has received a frame of every message from the next owner: the recreated consumer has
// handed each one out. Only then do the naks go on.
//
// A nak carries the delivery sequence of the consumer that delivered it, the one the restart
// deleted. In the fixed mode the recreated consumer bears that consumer's name, s-<session id>, so
// it takes the naks on its own acknowledgement subject, and its delivery sequences start again at
// 1: the naks' sequences fall among those it has handed out, of messages it holds pending, so
// nats-server's processNak applies them. In the fresh mode the restart replaces the consumer by
// one of a new name and deletes it, so the naks name a consumer the server no longer holds. The
// row reads which: where the server holds the consumer the naks name, it waits until the server
// has handled every nak (ackProcessed); where it holds none, no consumer takes them, and the row
// reads from the hook how many it reports handled rather than waiting for any.
//
// What the session is then sent is read through a marker stored on its agent subject. Every
// message handed out before the marker was stored, and every message a nak the server handled
// before then gave back, is delivered ahead of it (a redelivery goes ahead of a message stored
// later, nats-server's getNextMsg), and nothing moves the relays' clock or registers the session
// again, so nothing restarts the next owner's relay. The session must be sent each message once,
// in stream order and as the recreated consumer's first delivery of it, and then the marker; a
// message sent again fails the row, which names every frame in the order sent.
func TestForcedOrderAHandOverAfterTheRestartedNextOwnersDeliveriesSendsEachFrameOnceInStreamOrder(t *testing.T) {
	// Not parallel, and neither are its subtests: each installs the server's forced-order hook
	// (testnats.Hook), a process-wide CompareAndSwap that refuses a second test hooking the server
	// at once.
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(string(mode), func(t *testing.T) { handOverAfterRestartedDeliveries(t, mode) })
	}
}

// handOverAfterRestartedDeliveries is the row in the consumer naming mode mode.
func handOverAfterRestartedDeliveries(t *testing.T, mode consumernames.Mode) {
	url := testnats.URL(t)
	var options []bus.ConnectOption
	if mode == consumernames.ModeFresh {
		// The fresh mode runs over a selection bucket whose cutover is done, made before any
		// listener connects (selectionHub). The test's view of the session consumers runs the
		// mode too, so it reads each session's current through its record.
		admin := testnats.Connect(t, url)
		t.Cleanup(admin.Close)
		if _, err := consumernames.CreateSessionBucket(context.Background(), admin, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
			t.Fatalf("create the selection bucket: %v", err)
		}
		options = []bus.ConnectOption{bus.WithConsumerNames(consumernames.ModeFresh)}
	}
	// Both listeners are tasks of the same machine id on the same account (testnats.URL gives a
	// test one account however often it asks), so the second one's session cache reads the
	// registration the first one wrote and its relay pulls the same session's consumer. Both relays
	// run on one fake clock, which nothing moves, so neither pauses or retries on its own.
	fake := clocktest.New(time.Unix(0, 0))
	first := lateNakRelayRig(t, url, firstOwnerConnection, fake, options)
	first.relays.setOwned(true)
	next := lateNakRelayRig(t, url, nextOwnerConnection, fake, options)
	for _, rig := range []*relayRig{first, next} {
		if fresh, want := rig.deps.consumers.consumers.Fresh(), mode == consumernames.ModeFresh; fresh != want {
			t.Fatalf("a listener's session consumers run the fresh mode: %t; want %t in the %s mode", fresh, want, mode)
		}
	}

	sessionID := "ses_relay_late_nak_" + id.New()
	standIn, stored := holdFramesAtOneInstant(t, first, fake, sessionID)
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
	delivered, err := first.consumers.Info(ctx, sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s before the next owner's restart: %v", sessionID, err)
	}
	named := delivered.Name
	// A restart that creates the consumer again under its name (the fixed mode) needs its state
	// file to hold the position the server reports first (awaitSessionConsumerStored). The
	// stand-in answers no frame, so no ack is on its way to move that position after the wait.
	testnats.AwaitConsumerStored(t, first.harness.client.Conn, bus.Stream, named)
	t.Logf("the first owner holds every message of consumer %s, which handed them out through delivery sequence %d, %d awaiting an ack",
		named, delivered.Delivered.Consumer, delivered.NumAckPending)

	acks := "$JS.ACK." + bus.Stream + "." + named + "."
	onAcks := testnats.Where("on an acknowledgement subject of consumer "+named, func(e testnats.Event) bool {
		return strings.HasPrefix(e.Subject, acks)
	})
	fromFirst := testnats.Where("published by the first owner's connection", func(e testnats.Event) bool {
		return strings.HasPrefix(e.Client, firstOwnerConnection)
	})
	hooks := testnats.Hook(t)
	mark := hooks.Mark()
	naks := hooks.Hold(testnats.ClientPublish, onAcks, fromFirst)
	next.relays.setOwned(true)
	first.relays.setOwned(false)
	held := naks.Reached(t)
	// The run publishes every nak without waiting for the server, so it writes its hand-over line
	// while the server holds the first nak and the rest wait behind it on the connection.
	requireWholeRelayHandOver(t, first, sessionID, framesAtOneInstant)
	t.Logf("the first owner's first hand-over nak is held: %s", held)

	handed := standIn.receive(t, framesAtOneInstant)
	restarted, err := next.consumers.Info(ctx, sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s after the next owner was handed every message: %v", sessionID, err)
	}
	t.Logf("with the hand-over naks held, the next owner was handed every message by consumer %s, created %s (the first owner's was created %s): it handed them out through delivery sequence %d, its ack floor at delivery sequence %d, %d awaiting an ack",
		restarted.Name, restarted.Created, delivered.Created, restarted.Delivered.Consumer, restarted.AckFloor.Consumer, restarted.NumAckPending)
	// Whether the server holds the consumer the naks name, as they reach it: the restart is over,
	// and nothing else creates or deletes the session's consumer.
	_, err = first.harness.client.JS().ConsumerInfo(bus.Stream, named)
	if err != nil && !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("read consumer %s, the one the hand-over naks name: %v", named, err)
	}
	namedHeld := err == nil

	naks.Release()
	for _, seq := range stored {
		nak := hooks.Await(t, testnats.ClientPublish, testnats.After(mark), onAcks, fromFirst,
			testnats.Where("a nak of seq "+strconv.FormatUint(seq, 10), func(e testnats.Event) bool {
				nakSeq, _, _, ok := ackPosition(e.Subject, acks)
				return ok && nakSeq == seq
			}))
		_, dseq, count, _ := ackPosition(nak.Subject, acks)
		t.Logf("the server read the hand-over nak of seq %d, delivery sequence %d of consumer %s, delivery count %d: %s", seq, dseq, named, count, nak)
	}
	if namedHeld {
		for _, seq := range stored {
			handled := hooks.Await(t, ackProcessed, testnats.After(mark), testnats.Stream(bus.Stream), onAcks,
				testnats.Where("an acknowledgement of seq "+strconv.FormatUint(seq, 10), func(e testnats.Event) bool { return e.Seq == seq }))
			t.Logf("the server handled the hand-over nak of seq %d: %s", seq, handled)
		}
	} else {
		t.Logf("the server holds no consumer %s, so none takes the hand-over naks on its acknowledgement subjects: the hook reports %d of them handled (%s) once the server read them all",
			named, len(hooks.Events(ackProcessed, testnats.After(mark), onAcks)), ackProcessed)
	}

	marker, markerSeq := next.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	var again []relayedFrame
	var markerFrame relayedFrame
	for markerFrame.item.EventID != marker.EventID {
		frame := testwait.Receive(t, fmt.Sprintf("the frame of marker event %q (seq %d), or a frame sent before it", marker.EventID, markerSeq), standIn.frames)
		if frame.item.EventID == marker.EventID {
			markerFrame = frame
			continue
		}
		again = append(again, frame)
	}
	sent := slices.Concat(handed, again, []relayedFrame{markerFrame})
	deliveries := make([]uint64, len(sent))
	order := make([]string, len(sent))
	for i, frame := range sent {
		if from := frame.listener(); from != next.relays.inbox {
			t.Fatalf("frame %d (seq %d) came from the relay at %s, want the next owner's at %s", i+1, frame.seq, from, next.relays.inbox)
		}
		count, err := strconv.ParseUint(frame.msg.Header.Get(relayHeaderDelivered), 10, 64)
		if err != nil {
			t.Fatalf("frame %d (seq %d) carries delivery count %q: %v", i+1, frame.seq, frame.msg.Header.Get(relayHeaderDelivered), err)
		}
		deliveries[i] = count
		order[i] = fmt.Sprintf("%d/%d", frame.seq, count)
	}
	t.Logf("the next owner was sent, as seq/delivery, through the marker at seq %d: %v", markerSeq, order)
	if !namedHeld {
		t.Logf("once the marker was sent, the hook reports %d hand-over naks on consumer %s's acknowledgement subjects handled (%s)",
			len(hooks.Events(ackProcessed, testnats.After(mark), onAcks)), named, ackProcessed)
	}
	for i, want := range stored {
		if handed[i].seq != want {
			t.Fatalf("frames stamped at the same instant came to the next owner out of stream order: frame %d was seq %d, want %d; the next owner was sent, as seq/delivery, %v", i+1, handed[i].seq, want, order)
		}
		if deliveries[i] != 1 {
			t.Fatalf("seq %d came to the next owner as delivery %d, want its first: the restart created the consumer again at its ack floor; the next owner was sent, as seq/delivery, %v", handed[i].seq, deliveries[i], order)
		}
	}
	if len(again) > 0 {
		t.Fatalf("seq %d came to the next owner again, as delivery %d, behind seq %d: a hand-over nak that reached the recreated consumer after it handed the message out gave the message back; the next owner was sent, as seq/delivery, %v",
			again[0].seq, deliveries[len(handed)], handed[len(handed)-1].seq, order)
	}
}

// lateNakRelayRig is a relay rig whose listener connects to url, not yet holding its machine's
// durable binding: its listener client and its test's view of the session consumers connect with
// options, its session-consumer connection is named connection, and its relays run on fake.
func lateNakRelayRig(t *testing.T, url, connection string, fake *clocktest.Fake, options []bus.ConnectOption) *relayRig {
	t.Helper()
	rig := relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, url, options...), url, url, options,
		[]bus.ConnectOption{bus.WithName(connection)}), url, relayPauseFirst, relayPauseMax, nil)
	rig.relays.clock = fake
	return rig
}

// ackPosition is the stream sequence, delivery sequence and delivery count that subject, an
// acknowledgement subject of the consumer whose subjects begin with prefix, carries, in the form
// nats-server writes unless its js_ack_fc_v2 feature flag is set:
// <prefix><delivery count>.<stream seq>.<delivery seq>.<timestamp>.<pending>.
func ackPosition(subject, prefix string) (seq, dseq, count uint64, ok bool) {
	rest, ok := strings.CutPrefix(subject, prefix)
	if !ok {
		return 0, 0, 0, false
	}
	tokens := strings.Split(rest, ".")
	if len(tokens) != 5 {
		return 0, 0, 0, false
	}
	var parsed [3]uint64
	for i := range parsed {
		n, err := strconv.ParseUint(tokens[i], 10, 64)
		if err != nil {
			return 0, 0, 0, false
		}
		parsed[i] = n
	}
	return parsed[1], parsed[2], parsed[0], true
}
