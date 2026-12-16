//go:build odatrace

// CONTROL, not for merge (INFRA-6469, plan T10): the CI failure of
// TestForcedOrderAHandOverBeforeTheRestartedNextOwnersPullReturnsFramesInStreamOrder in run
// 49882107954, planted. The row below is that test, with four plants where CI's race was:
//
//  1. the cause: the wake of the registration that started the first listener's relay arrives
//     after that relay's restart started its pull (relayRun.wake with the registration's own mark,
//     taken before its entry write, as the loop sends it when it hears the registration late);
//  2. the first listener's restart reads the consumer only once the next owner has created it
//     again and the row has read it (a consumer info fault on the first listener's connection);
//  3. the first listener loses the binding while that restart settles its filter (a hold on the
//     settle's read of the interest row), as CI's log shows ("filter written and left unjudged
//     ... context canceled");
//  4. the first listener's new pull request reaches the consumer only once its hand-over has
//     begun, and the hand-over goes on once the consumer has handed it every message (a hold on
//     that request and the hand-over's test seam, handOverBegins).
//
// On main the row fails as CI did: the next owner is sent [2/2 3/2 ... 16/2 1/2]. With the wake
// dropped by the retry wait, the first listener's relay never restarts, plants 2 to 4 never act,
// and the row passes.

package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// controlRestartWait is how long the control gives the first listener's relay, once its pull
// ended, to reach its restart's consumer read before it reads the relay as not restarted.
const controlRestartWait = 10 * time.Second

func TestForcedOrderControlAStaleWakeRestartsTheFirstListenersRelayBesideTheNextOwner(t *testing.T) {
	old, fake := newRelayRigOnFakeClock(t)
	next := relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, old.url), old.url, old.url, nil,
		[]bus.ConnectOption{bus.WithName(nextOwnerConnection)}), old.url, relayPauseFirst, relayPauseMax, nil)
	next.relays.clock = fake

	sessionID := "ses_relay_restart_tied_" + id.New()
	consumer, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("session %s names no session consumer", sessionID)
	}
	// Plant 1: a mark taken before the registration, as the registration takes its own before its
	// entry write starts the relay; its wake is sent once the relay's restart started its pull.
	heard := old.deps.consumers.mark()
	standIn, stored, run := controlHoldFramesAtOneInstant(t, old, fake, sessionID)
	if !run.wake(heard) {
		t.Fatal("CONTROL: the first listener's run refused the planted wake")
	}
	t.Logf("CONTROL: planted the wake of mark %d on the first listener's run, whose restart took mark %d", heard, run.restartedAt.Load())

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

	// Plant 2: the first listener's first consumer read of the session waits for infoGo.
	infoReached, infoGo := make(chan struct{}), make(chan struct{})
	var infoOnce, goOnce sync.Once
	letInfoGo := func() { goOnce.Do(func() { close(infoGo) }) }
	t.Cleanup(letInfoGo)
	old.deps.consumers.consumers.SetInfoFault(func(name string) error {
		if name != consumer {
			return nil
		}
		first := false
		infoOnce.Do(func() { first = true; close(infoReached) })
		if first {
			<-infoGo
		}
		return nil
	})
	t.Cleanup(func() { old.deps.consumers.consumers.SetInfoFault(nil) })

	// Plant 4's seam: once the first listener's new pull request is held (pulled), its hand-over
	// lets the request go and waits until the consumer has handed that pull every message.
	var choreographed atomic.Bool
	pulled := make(chan struct{})
	var pullHeld *testnats.Hold
	seamDone := make(chan error, 1)
	old.relays.handOverBegins = func(handedOver string, _ relayCancelReason) {
		if handedOver != sessionID || !choreographed.Load() {
			return
		}
		select {
		case <-pulled:
		default:
			seamDone <- nil
			return
		}
		pullHeld.Release()
		deadline := time.Now().Add(time.Minute)
		for {
			info, err := old.consumers.Info(context.Background(), sessionID)
			if err == nil && info.NumAckPending == framesAtOneInstant {
				seamDone <- nil
				return
			}
			if time.Now().After(deadline) {
				seamDone <- fmt.Errorf("CONTROL: the consumer did not hand the first listener's new pull all %d messages within a minute: %+v, %v", framesAtOneInstant, info, err)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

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

	// The next owner's restart deleted the consumer, which ended the first listener's pull.
	awaitLogLine(t, old, "session relay pull ended; restarting at the ack floor")
	var settle *testnats.Hold
	select {
	case <-infoReached:
		choreographed.Store(true)
		// Plants 3 and 4: the restart's settle read of the interest row, and its pull request.
		settle = hooks.Hold(testnats.ClientPublish, testnats.Where("a read of the interest bucket", func(e testnats.Event) bool {
			return strings.HasPrefix(e.Subject, "$JS.API.DIRECT.GET.KV_"+bus.InterestBucket) ||
				strings.HasPrefix(e.Subject, "$JS.API.STREAM.MSG.GET.KV_"+bus.InterestBucket)
		}))
		pullHeld = hooks.Hold(testnats.ClientPublish, testnats.Subject("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+consumer),
			testnats.Where("published by the first listener's connection", func(e testnats.Event) bool {
				return !strings.HasPrefix(e.Client, nextOwnerConnection)
			}))
		testnats.SetOnReached(pullHeld, func() { close(pulled) })
		letInfoGo()
		t.Logf("CONTROL: the first listener's relay restarted; its settle read is held at %s", settle.Reached(t))
	case <-time.After(controlRestartWait):
		t.Logf("CONTROL: the first listener's relay did not reach a restart within %s of its pull's end", controlRestartWait)
		letInfoGo()
	}

	mark := hooks.Mark()
	old.relays.setOwned(false)
	if choreographed.Load() {
		awaitLogLine(t, old, fenceReadFailureLine)
		settle.Release()
	}
	requireWholeRelayHandOver(t, old, sessionID, framesAtOneInstant)
	if choreographed.Load() {
		if err := <-seamDone; err != nil {
			t.Fatal(err)
		}
	}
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
		count, err := strconv.ParseUint(frame.msg.Header.Get(relayHeaderDelivered), 10, 64)
		if err != nil {
			t.Fatalf("frame %d (seq %d) carries delivery count %q: %v", i+1, frame.seq, frame.msg.Header.Get(relayHeaderDelivered), err)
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

// controlHoldFramesAtOneInstant is holdFramesAtOneInstant that also returns the run holding the
// frames.
func controlHoldFramesAtOneInstant(t *testing.T, rig *relayRig, fake *clocktest.Fake, sessionID string) (*sessionStandIn, []uint64, *relayRun) {
	t.Helper()
	now := fake.Now()
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	items := make([]contracts.Envelope, 0, framesAtOneInstant)
	stored := make([]uint64, 0, framesAtOneInstant)
	for range framesAtOneInstant {
		item, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
		items = append(items, item)
		stored = append(stored, seq)
	}
	frames := standIn.receive(t, framesAtOneInstant)
	requireFrames(t, frames, items...)
	var run *relayRun
	for _, sent := range frames {
		withHeldRelayFrame(t, rig, sent, func(frame *relayFrame) {
			if !frame.sentAt.Equal(now) {
				t.Fatalf("seq %d was stamped %s, want the same fake time as every frame: %s", sent.seq, frame.sentAt, now)
			}
			run = frame.run
		})
	}
	fake.AwaitArmedAt(t, "the pull's receipt deadline", now.Add(relayReceiptWait))
	return standIn, stored, run
}
