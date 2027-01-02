//go:build odatrace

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

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/id"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	natsgo "github.com/nats-io/nats.go"
)

const (
	consumerGather     = testnats.Point("consumer.gather")
	consumerRequeued   = testnats.Point("consumer.requeued")
	ackProcess         = testnats.Point("ack.process")
	takeOverConnection = "take-over-session-consumers"
	oldPodFrames       = 16
	relayTermOverLine  = "session relay did not restart the session's consumer: this pod's receive term is over, or another pod may hold the machine's lease; it tries again after its retry wait while the session is still this listener's"
	relayPastTermLine  = "session relay sends nothing more: its pull or a frame's publish found this pod's receive term over, or another pod may hold the machine's lease; it waits for the term's end or a new term"
)

// A take-over whose old pod lives on sends the next owner every message once, in stream order, each
// as its first delivery, and the old pod sends no pull request to the consumer the next owner
// recreated and publishes no acknowledgement to it, though a registration of the session reaches
// the old pod after the take-over, as the plugin's heartbeat does, and its term's end then reaches
// its relays. The session answers only the first frame of each pull, with a receipt that acknowledges
// nothing, so any acknowledgement the old pod published would be a nak of its hand-back (sessionRelays.handOverLeft).
//
// The old pod holds 16 frames under its receive term (oldPodTakesTerm). The take-over passes its
// term's end without telling it (outlive): its term's context stays live, as a pod cut off from its
// lease's updates keeps it. The next owner takes a term (nextPodTakesTerm), so its relay restarts
// the session's consumer, which deletes it and creates it again at its ack floor, ending the old
// pod's pull with 409 Consumer Deleted. The hook holds the next owner's pull request where the
// server reads it off that pod's connection (testnats.ClientPublish). Then the registration reaches
// the old pod. A relay that acts outside its term restarts at the ack floor, keeps the consumer the
// next owner made, which holds nothing pending and no waiting request, and pulls every message
// from it. When the old pod's term then ends and its run hands those messages back, its detached
// pull request is the only one waiting at the consumer, so nats-server's delivery loop takes seq 1
// off the redelivery queue, drops that request for want of interest and puts seq 1 back at the
// queue's tail (server/consumer.go, nextWaiting and loopAndGatherMsgs), and the next owner is sent
// seq 2 first. A relay fenced to its term refuses that restart (relayTermOverLine) and pulls
// nothing. The take-over comes only once the old pod's relay waits in its pull for the message
// after its last frame (relayPullWaits), so the 409 ends a pull that is waiting, which hands the
// 409 out before it reads its bound (bus.SessionPull.take). A pull that reads its bound first,
// at the top of a read or at a wake that is not the 409 (the server's idle heartbeat, 15 s after
// the request's last delivery), sends nothing more: its run writes relayPastTermLine and waits
// for its term's end, and the registration starts no restart.
//
// The "held" row holds the consumer's delivery loop (consumerGather) from the first hand-over
// nak until the server has applied every one, and lets the next owner's pull request go only once
// the loop has put seq 1 back (consumerRequeued): the order in which the reorder is certain. The
// "natural" row runs the same steps with no hold. The row waits for one of three outcomes, the
// old pod's pull request on the recreated consumer, its refusal, or its run's relayPastTermLine,
// for Eventually's minute at most: each comes within the old pod's own steps once the
// registration reaches it, so a run that comes to none of them has stalled. When the old pod
// pulls, the row waits until its relay holds every message as a frame, sent to the session, so its
// hand-over naks every one. Then it ends the old pod's term and waits for its run's hand-over line
// before it reads whether the old pod pulled, so that reading comes after the last thing the old
// pod can send.
//
// The "late_hand_back" row is the one in which the old pod refuses its restart and its term's end
// then hands its 16 frames back after the next owner's deliveries. The recreated consumer keeps
// the deleted one's name in the fixed naming mode and counts its deliveries from 1 again, so a nak
// of the deleted consumer's delivery of seq 1 that it applies after it delivered seq 1 to the next
// owner falls within its own deliveries and names a message pending there, and nats-server's
// processNak sends seq 1 to the next owner again, as delivery 2, behind seq 16. The row holds the
// consumer's acknowledgements (ackProcess) from before the old pod's term ends until the next owner
// has been sent every message, then lets them go and waits until each is applied, so a repeat a
// hand-back makes reaches the session before the marker that ends the row.
//
// The "relay_reads_its_pull_after_the_loss_deadline" row holds the old pod's relay from its last
// frame's publish (sessionRelays.publish) until the take-over has run the old pod's lease past its
// loss deadline, and lets the next owner take its term only once the old pod's run waits in its
// term poll (relayInTermPoll): the order of a relay that comes back to its pull late, which under
// load any row's relay can take where the row does not wait for it. The pull finds its bound run
// out before it waits for anything (bus.SessionPull.Next) and hands nothing out, so the run writes
// relayPastTermLine and waits for its term's end; the registration starts no restart, and the old
// pod neither pulls the recreated consumer nor refuses a restart.
func TestForcedOrderATakeOverWhoseOldPodLivesOnSendsTheNextOwnerEveryMessageOnceInStreamOrder(t *testing.T) {
	// Not parallel: each row installs the server's forced-order hook (testnats.Hook), a
	t.Run("held", func(t *testing.T) { oldPodLivesOnPastTheTakeOver(t, oldPodOrder{holdLoop: true}) })
	t.Run("natural", func(t *testing.T) { oldPodLivesOnPastTheTakeOver(t, oldPodOrder{}) })
	t.Run("late_hand_back", func(t *testing.T) { oldPodLivesOnPastTheTakeOver(t, oldPodOrder{lateHandBack: true}) })
	t.Run("relay_reads_its_pull_after_the_loss_deadline", func(t *testing.T) {
		oldPodLivesOnPastTheTakeOver(t, oldPodOrder{readsPullPastDeadline: true})
	})
	t.Run("hand_back_held_past_the_loss_deadline", oldPodsHandBackHeldPastItsLossDeadline)
}

type oldPodOrder struct {
	holdLoop              bool
	lateHandBack          bool
	readsPullPastDeadline bool
}

type oldPodRig struct {
	old, next   *relayRig
	sessionID   string
	consumer    string
	pullSubject string
	standIn     *sessionStandIn
}

func newOldPodRig(t *testing.T, prefix string) *oldPodRig {
	t.Helper()
	old := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	fake := clocktest.New(time.Unix(0, 0))
	old.relays.clock = fake
	holdRouteBounds(old.deps)
	next := relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, old.url), old.url, old.url, nil,
		[]bus.ConnectOption{bus.WithName(takeOverConnection)}), old.url, relayPauseFirst, relayPauseMax, nil)
	next.relays.clock = fake
	sessionID := prefix + id.New()
	consumer := fixedConsumerName(t, sessionID)
	r := &oldPodRig{
		old:         old,
		next:        next,
		sessionID:   sessionID,
		consumer:    consumer,
		pullSubject: "$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + "." + consumer,
		standIn:     startSessionStandIn(t, old.url, sessionID, nil),
	}
	old.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	return r
}

func (r *oldPodRig) holdsFrames(t *testing.T) (stored []uint64, outlive func(), hooks *testnats.Hooks, nextPull *testnats.Hold) {
	t.Helper()
	outlive = oldPodTakesTerm(t, r.old)
	stored = make([]uint64, 0, oldPodFrames)
	for range oldPodFrames {
		_, seq := r.old.storeEvent(t, contracts.LegacyAgentSubject(r.sessionID))
		stored = append(stored, seq)
	}
	first := r.standIn.receive(t, 1)
	r.standIn.reply(first[0], bus.RelayReplyReceived)
	for i, frame := range append(first, r.standIn.receive(t, oldPodFrames-1)...) {
		if frame.seq != stored[i] || frame.listener() != r.old.relays.inbox {
			t.Fatalf("frame %d was seq %d from %s, want seq %d from the old pod at %s", i+1, frame.seq, frame.listener(), stored[i], r.old.relays.inbox)
		}
	}
	testwait.Until(t, "the next owner's session cache to hold "+r.sessionID+" on consumer delivery", func() (string, bool) {
		entry, err := r.next.harness.sessions.Get(r.sessionID)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("delivery %q, machine %q", entry.Delivery, entry.MachineID),
			entry.Delivery == session.DeliveryConsumer && entry.MachineID == r.next.relays.machineID
	})
	awaitSessionConsumerStored(t, r.old.harness.client.Conn, r.sessionID)
	hooks = testnats.Hook(t)
	nextPull = hooks.Hold(testnats.ClientPublish, testnats.Subject(r.pullSubject),
		testnats.Where("published by the next owner's connection", func(e testnats.Event) bool {
			return strings.HasPrefix(e.Client, takeOverConnection)
		}))
	return stored, outlive, hooks, nextPull
}

func oldPodLivesOnPastTheTakeOver(t *testing.T, row oldPodOrder) {
	rig := newOldPodRig(t, "ses_old_pod_lives_on_")
	old, next, sessionID, consumer, standIn := rig.old, rig.next, rig.sessionID, rig.consumer, rig.standIn
	lastFramePublished, readPullAgain := make(chan struct{}), make(chan struct{})
	letRelayRead := sync.OnceFunc(func() { close(readPullAgain) })
	t.Cleanup(letRelayRead)
	if row.readsPullPastDeadline {
		realPublish := old.relays.delivery.consumers.Publish
		var published atomic.Int32
		old.relays.publish = func(ctx context.Context, msg *natsgo.Msg, bound bus.ConsumerBound) error {
			err := realPublish(ctx, msg, bound)
			if msg.Subject == bus.DeliverSubject(sessionID) && published.Add(1) == oldPodFrames {
				close(lastFramePublished)
				<-readPullAgain
			}
			return err
		}
	}
	stored, outlive, hooks, nextPull := rig.holdsFrames(t)
	if row.readsPullPastDeadline {
		testwait.Receive(t, "the old pod's relay to publish its last frame", lastFramePublished)
	} else {
		testwait.Until(t, "the old pod's relay to wait in its pull for the message after its last frame", func() (string, bool) {
			if relayPullWaits() {
				return "a relay waits in its pull", true
			}
			return "no relay waits in its pull", false
		})
	}
	outlive()
	if row.readsPullPastDeadline {
		letRelayRead()
		testwait.Eventually(t, "the old pod's run to wait in its term poll, its pull past its bound", relayInTermPoll)
	}
	nextPodTakesTerm(t, next)
	t.Logf("the next owner's pull request is held at %s", nextPull.Reached(t))
	afterTakeOver := hooks.Mark()
	oldPulls := func() []testnats.Event {
		return hooks.Events(testnats.ClientPublish, testnats.Subject(rig.pullSubject), testnats.After(afterTakeOver),
			testnats.Where("published by the old pod's connection", func(e testnats.Event) bool {
				return !strings.HasPrefix(e.Client, takeOverConnection)
			}))
	}

	old.relays.registered(sessionID, false, old.deps.consumers.mark(), relayConsumerFloor{})
	refused := func() bool {
		return len(linesIn(old.harness.logs.String(), relayTermOverLine, map[string]any{"session_id": sessionID})) > 0
	}
	pastItsTerm := func() bool {
		return len(linesIn(old.harness.logs.String(), relayPastTermLine, map[string]any{"session_id": sessionID})) > 0
	}
	testwait.Eventually(t, "the old pod to pull the consumer the next owner recreated, to refuse its restart as outside its term, or to send nothing more as past its term", func() bool {
		return len(oldPulls()) > 0 || refused() || pastItsTerm()
	})
	t.Logf("the old pod pulled the recreated consumer: %t; refused its restart: %t; sent nothing more past its term: %t", len(oldPulls()) > 0, refused(), pastItsTerm())
	rePulled := len(oldPulls()) > 0
	var rePulledSeqs []string
	if rePulled {
		for i, want := range stored {
			frame := testwait.Receive(t, fmt.Sprintf("frame %d of %d from the old pod's pull of the recreated consumer", i+1, oldPodFrames), standIn.frames)
			if frame.seq != want || frame.listener() != old.relays.inbox {
				t.Fatalf("frame %d after the take-over was seq %d from %s, want seq %d from the old pod at %s", i+1, frame.seq, frame.listener(), want, old.relays.inbox)
			}
			withHeldRelayFrame(t, old, frame, func(*relayFrame) {})
			if i == 0 {
				standIn.reply(frame, bus.RelayReplyReceived)
			}
			rePulledSeqs = append(rePulledSeqs, strconv.FormatUint(frame.seq, 10))
		}
	}

	acks := "$JS.ACK." + bus.Stream + "." + consumer + "."
	var loop *testnats.Hold
	if row.holdLoop {
		loop = hooks.Hold(consumerGather, testnats.Consumer(consumer))
	}
	var lateAcks *testnats.Hold
	if row.lateHandBack && !rePulled {
		lateAcks = hooks.Hold(ackProcess, testnats.Stream(bus.Stream),
			testnats.Where("an acknowledgement of the session's consumer", func(e testnats.Event) bool {
				return strings.HasPrefix(e.Subject, acks)
			}))
	}
	naks := hooks.Mark()
	oldPodsTermEnds(t, old)
	awaitLogLine(t, old, "session relay stopped;")
	if _, err := old.deps.consumers.consumers.Info(testwait.Context(t), sessionID); err != nil {
		t.Fatalf("read the session's consumer through the old pod's session-consumer connection: %v", err)
	}
	if rePulled {
		for _, seq := range stored {
			hooks.Await(t, ackProcessed, testnats.After(naks), testnats.Stream(bus.Stream),
				testnats.Where("the old pod's hand-over nak of seq "+strconv.FormatUint(seq, 10), func(e testnats.Event) bool {
					return strings.HasPrefix(e.Subject, acks) && e.Seq == seq
				}))
		}
	}
	if loop != nil {
		loop.Release()
		if rePulled {
			t.Logf("the delivery loop put a message back: %s", hooks.Await(t, consumerRequeued, testnats.After(naks), testnats.Consumer(consumer)))
		}
	}
	nextPull.Release()

	var fromOld []string
	var back []relayedFrame
	for len(back) < oldPodFrames {
		frame := testwait.Receive(t, fmt.Sprintf("frame %d of %d from the next owner", len(back)+1, oldPodFrames), standIn.frames)
		if frame.listener() != next.relays.inbox {
			fromOld = append(fromOld, strconv.FormatUint(frame.seq, 10))
			continue
		}
		back = append(back, frame)
		if len(back) == 1 {
			standIn.reply(frame, bus.RelayReplyReceived)
		}
	}
	if lateAcks != nil {
		late := hooks.Events(testnats.ClientPublish, testnats.After(afterTakeOver),
			testnats.Where("an acknowledgement the old pod's connection published to the session's consumer", func(e testnats.Event) bool {
				return strings.HasPrefix(e.Subject, acks) && !strings.HasPrefix(e.Client, takeOverConnection)
			}))
		lateAcks.Release()
		for _, e := range late {
			hooks.Await(t, ackProcessed, testnats.After(naks), testnats.Stream(bus.Stream), testnats.Subject(e.Subject))
		}
		t.Logf("the old pod's connection published %d acknowledgement(s) to the consumer the next owner recreated after the take-over, applied after the next owner's deliveries", len(late))
	}
	order := make([]string, len(back))
	for i, frame := range back {
		order[i] = strconv.FormatUint(frame.seq, 10) + "/" + frame.msg.Header.Get(bus.RelayHeaderDelivered)
	}
	t.Logf("the next owner was sent, as seq/delivery: %v; the old pod pulled seq %v from the recreated consumer, and sent seq %v after its hand-over", order, rePulledSeqs, fromOld)
	for i, want := range stored {
		if back[i].seq != want {
			t.Fatalf("the next owner was sent its messages out of stream order: frame %d was seq %d, want %d; it was sent %v", i+1, back[i].seq, want, order)
		}
	}
	if pulls := oldPulls(); len(pulls) > 0 {
		t.Fatalf("the old pod sent %d pull request(s) to the consumer the next owner recreated, the first at %s, and its relay sent seq %v to the session from it; a pod outside its term acts on no consumer", len(pulls), pulls[0], rePulledSeqs)
	}
	if len(fromOld) > 0 {
		t.Fatalf("the old pod sent seq %v to the session after the take-over", fromOld)
	}
	if late := hooks.Events(testnats.ClientPublish, testnats.After(afterTakeOver),
		testnats.Where("an acknowledgement the old pod's connection published to the session's consumer", func(e testnats.Event) bool {
			return strings.HasPrefix(e.Subject, acks) && !strings.HasPrefix(e.Client, takeOverConnection)
		})); len(late) > 0 {
		t.Fatalf("the old pod's connection published %d acknowledgement(s) to the consumer after the take-over, the first %s; a pod past its lease's loss deadline naks nothing, and the session answered nothing", len(late), late[0])
	}
	for i, frame := range back {
		if delivered := frame.msg.Header.Get(bus.RelayHeaderDelivered); delivered != "1" {
			t.Fatalf("the next owner was sent seq %d as delivery %s, want its first: its restart created the consumer again at its ack floor, and no other pull took the message from it; it was sent %v", stored[i], delivered, order)
		}
	}
	marker := next.noneThroughMarker(t, standIn, sessionID)
	if lateAcks != nil {
		for _, word := range answerDone(marker) {
			standIn.reply(marker, word)
		}
		hooks.Await(t, ackProcess, testnats.After(naks), testnats.Stream(bus.Stream),
			testnats.Where("the next owner's acknowledgement of the marker, seq "+strconv.FormatUint(marker.seq, 10), func(e testnats.Event) bool {
				return strings.HasPrefix(e.Subject, acks) && e.Seq == marker.seq
			}))
	}
}

func oldPodsHandBackHeldPastItsLossDeadline(t *testing.T) {
	rig := newOldPodRig(t, "ses_old_pod_hand_back_held_")
	old, next, sessionID, consumer, standIn := rig.old, rig.next, rig.sessionID, rig.consumer, rig.standIn
	reached, release := make(chan struct{}), make(chan struct{})
	var holdOnce sync.Once
	old.relays.beforeGiveBack = func() {
		holdOnce.Do(func() {
			close(reached)
			<-release
		})
	}
	letGoHold := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGoHold)
	stored, outlive, hooks, nextPull := rig.holdsFrames(t)
	oldPodsTermEnds(t, old)
	testwait.Receive(t, "the old pod's hand-back to reach its first nak", reached)
	outlive()
	nextPodTakesTerm(t, next)
	t.Logf("the next owner's pull request is held at %s", nextPull.Reached(t))
	nextPull.Release()
	var back []relayedFrame
	for len(back) < oldPodFrames {
		frame := testwait.Receive(t, fmt.Sprintf("frame %d of %d from the next owner", len(back)+1, oldPodFrames), standIn.frames)
		if frame.listener() != next.relays.inbox {
			t.Fatalf("the session took seq %d from %s after the take-over, want every frame from the next owner at %s", frame.seq, frame.listener(), next.relays.inbox)
		}
		back = append(back, frame)
		if len(back) == 1 {
			standIn.reply(frame, bus.RelayReplyReceived)
		}
	}

	acks := "$JS.ACK." + bus.Stream + "." + consumer + "."
	letGo := hooks.Mark()
	letGoHold()
	awaitLogLine(t, old, "session relay stopped;")
	if _, err := old.deps.consumers.consumers.Info(testwait.Context(t), sessionID); err != nil {
		t.Fatalf("read the session's consumer through the old pod's session-consumer connection: %v", err)
	}
	late := hooks.Events(testnats.ClientPublish, testnats.After(letGo),
		testnats.Where("an acknowledgement the old pod's connection published to the session's consumer", func(e testnats.Event) bool {
			return strings.HasPrefix(e.Subject, acks) && !strings.HasPrefix(e.Client, takeOverConnection)
		}))
	for _, e := range late {
		hooks.Await(t, ackProcessed, testnats.After(letGo), testnats.Stream(bus.Stream), testnats.Subject(e.Subject))
	}
	order := make([]string, len(back))
	for i, frame := range back {
		order[i] = strconv.FormatUint(frame.seq, 10) + "/" + frame.msg.Header.Get(bus.RelayHeaderDelivered)
	}
	t.Logf("the next owner was sent, as seq/delivery: %v; the old pod's connection published %d acknowledgement(s) to the consumer after its hand-back was let go", order, len(late))
	for i, want := range stored {
		if back[i].seq != want || back[i].msg.Header.Get(bus.RelayHeaderDelivered) != "1" {
			t.Fatalf("the next owner was sent frame %d as seq/delivery %s, want %d/1: it was sent %v", i+1, order[i], want, order)
		}
	}
	if len(late) > 0 {
		t.Fatalf("the old pod's connection published %d acknowledgement(s) to the consumer the next owner recreated, the first %s, after its lease's loss deadline had passed", len(late), late[0])
	}
	next.noneThroughMarker(t, standIn, sessionID)
}
