//go:build odatrace

// The forced-order rows of a take-over whose old pod lives on: the old pod is told nothing of the
// take-over, a registration of the session reaches it after the next owner restarted the session's
// consumer, and the next owner must still be sent every message once, in stream order.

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

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// consumerGather is the hooked server's point at the top of a consumer's delivery loop, before
	// each pass takes the consumer's lock to deliver its next message (testdata/hooked/v<version>/
	// server.patch, loopAndGatherMsgs).
	consumerGather = testnats.Point("consumer.gather")
	// consumerRequeued is the hooked server's report of a message its delivery loop took and put
	// back at the tail of the redelivery queue, finding no waiting request with interest for it
	// (testdata/hooked/v<version>/server.patch, loopAndGatherMsgs). It is reported under the
	// consumer's lock, so the row awaits it and holds nothing there.
	consumerRequeued = testnats.Point("consumer.requeued")
	// ackProcess is the hooked server's point where a consumer takes one acknowledgement off its
	// queue, before it applies it (testdata/hooked/v<version>/server.patch, processAck): held
	// there, the consumer applies no acknowledgement until the hold lets go.
	ackProcess = testnats.Point("ack.process")
	// takeOverConnection names the next owner's session-consumer connection, so the hooks tell its
	// publishes from the old pod's, whose connection keeps the default name.
	takeOverConnection = "take-over-session-consumers"
	// oldPodFrames is how many frames the old pod holds when the take-over comes.
	oldPodFrames = 16
	// relayTermOverLine is the line a relay restart writes when it finds its pod's receive term over
	// and acts on no consumer (sessionRelays.restart).
	relayTermOverLine = "session relay did not restart the session's consumer: this pod's receive term is over, or another pod may hold the machine's lease; it tries again after its retry wait while the session is still this listener's"
	// relayPastTermLine is the line a relay's run writes when its pull or a frame's publish finds
	// its pod's receive term over, before it waits for the term's end or a new term and acts on no
	// consumer (sessionRelays.relayNATS, pastTerm).
	relayPastTermLine = "session relay sends nothing more: its pull or a frame's publish found this pod's receive term over, or another pod may hold the machine's lease; it waits for the term's end or a new term"
)

// A take-over whose old pod lives on sends the next owner every message once, in stream order, each
// as its first delivery, and the old pod sends no pull request to the consumer the next owner
// recreated and publishes no acknowledgement to it, though a registration of the session reaches
// the old pod after the take-over, as the plugin's heartbeat does, and its term's end then reaches
// its relays. The session answers none of its frames here, so any acknowledgement the old pod
// published would be a nak of its hand-back (sessionRelays.handOverLeft).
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
	// process-wide CompareAndSwap that refuses a second test hooking the server at once.
	t.Run("held", func(t *testing.T) { oldPodLivesOnPastTheTakeOver(t, oldPodOrder{holdLoop: true}) })
	t.Run("natural", func(t *testing.T) { oldPodLivesOnPastTheTakeOver(t, oldPodOrder{}) })
	t.Run("late_hand_back", func(t *testing.T) { oldPodLivesOnPastTheTakeOver(t, oldPodOrder{lateHandBack: true}) })
	t.Run("relay_reads_its_pull_after_the_loss_deadline", func(t *testing.T) {
		oldPodLivesOnPastTheTakeOver(t, oldPodOrder{readsPullPastDeadline: true})
	})
	t.Run("hand_back_held_past_the_loss_deadline", oldPodsHandBackHeldPastItsLossDeadline)
}

// oldPodOrder is the order a row of a take-over whose old pod lives on forces, beyond the steps
// every such row takes (oldPodLivesOnPastTheTakeOver).
type oldPodOrder struct {
	// holdLoop holds the consumer's delivery loop from the first hand-over nak until the server
	// has applied every one (the "held" row).
	holdLoop bool
	// lateHandBack holds the consumer's acknowledgements from before the old pod's term ends until
	// the next owner has been sent every message (the "late_hand_back" row).
	lateHandBack bool
	// readsPullPastDeadline holds the old pod's relay from its last frame's publish until the
	// take-over has run the old pod's lease past its loss deadline, so the relay reads its pull
	// again only then (the "relay_reads_its_pull_after_the_loss_deadline" row).
	readsPullPastDeadline bool
}

func oldPodLivesOnPastTheTakeOver(t *testing.T, row oldPodOrder) {
	old := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	fake := clocktest.New(time.Unix(0, 0))
	old.relays.clock = fake
	holdRouteBounds(old.deps)
	// The next owner: a second pod of the same machine id on the same account, whose relay pulls
	// the same session consumer and runs on the old pod's fake clock, which nothing moves.
	next := relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, old.url), old.url, old.url, nil,
		[]bus.ConnectOption{bus.WithName(takeOverConnection)}), old.url, relayPauseFirst, relayPauseMax, nil)
	next.relays.clock = fake

	sessionID := "ses_old_pod_lives_on_" + id.New()
	consumer := fixedConsumerName(t, sessionID)
	pullSubject := "$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + "." + consumer
	standIn := startSessionStandIn(t, old.url, sessionID, nil)
	// Registered before the old pod takes its term, so no wake waits on its run
	// (holdFramesAtOneInstant says why that matters on a clock nothing moves).
	old.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	// The old pod's relay is held once it has published its last frame, before it reads its pull
	// again, while the row has it so (readsPullPastDeadline). Set before the first relay starts.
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
	outlive := oldPodTakesTerm(t, old)
	stored := make([]uint64, 0, oldPodFrames)
	for range oldPodFrames {
		_, seq := old.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
		stored = append(stored, seq)
	}
	for i, frame := range standIn.receive(t, oldPodFrames) {
		if frame.seq != stored[i] || frame.listener() != old.relays.inbox {
			t.Fatalf("frame %d was seq %d from %s, want seq %d from the old pod at %s", i+1, frame.seq, frame.listener(), stored[i], old.relays.inbox)
		}
	}
	testwait.Until(t, "the next owner's session cache to hold "+sessionID+" on consumer delivery", func() (string, bool) {
		entry, err := next.harness.sessions.Get(sessionID)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("delivery %q, machine %q", entry.Delivery, entry.MachineID),
			entry.Delivery == session.DeliveryConsumer && entry.MachineID == next.relays.machineID
	})
	// The next owner's restart deletes the consumer and creates it again under its name, so the
	// consumer's state file must first hold the position the server reports.
	awaitSessionConsumerStored(t, old.harness.client.Conn, sessionID)

	hooks := testnats.Hook(t)
	nextPull := hooks.Hold(testnats.ClientPublish, testnats.Subject(pullSubject),
		testnats.Where("published by the next owner's connection", func(e testnats.Event) bool {
			return strings.HasPrefix(e.Client, takeOverConnection)
		}))
	if row.readsPullPastDeadline {
		testwait.Receive(t, "the old pod's relay to publish its last frame", lastFramePublished)
	} else {
		// The take-over comes only once the old pod's relay waits in its pull for the message after
		// its last frame, so the 409 of the next owner's restart wakes a pull that hands it out
		// before it reads its bound (bus.SessionPull.take). A relay still on its way back from that
		// frame's publish would read the bound outlive runs out first, at the top of its next read
		// (bus.SessionPull.Next), and its run would send nothing more, as the
		// "relay_reads_its_pull_after_the_loss_deadline" row forces.
		testwait.Until(t, "the old pod's relay to wait in its pull for the message after its last frame", func() (string, bool) {
			if relayPullWaits() {
				return "a relay waits in its pull", true
			}
			return "no relay waits in its pull", false
		})
	}
	outlive()
	if row.readsPullPastDeadline {
		// Let go, the relay reads its pull again, which finds its bound run out before it waits
		// for anything (bus.SessionPull.Next) and hands nothing out, so the run waits in its term
		// poll (relayNATS, pastTerm) before the next owner's restart deletes the consumer under
		// its pull. Under load, a relay that comes back to its pull only after outlive takes the
		// same order in any row.
		letRelayRead()
		testwait.Eventually(t, "the old pod's run to wait in its term poll, its pull past its bound", relayInTermPoll)
	}
	nextPodTakesTerm(t, next)
	t.Logf("the next owner's pull request is held at %s", nextPull.Reached(t))
	afterTakeOver := hooks.Mark()
	oldPulls := func() []testnats.Event {
		return hooks.Events(testnats.ClientPublish, testnats.Subject(pullSubject), testnats.After(afterTakeOver),
			testnats.Where("published by the old pod's connection", func(e testnats.Event) bool {
				return !strings.HasPrefix(e.Client, takeOverConnection)
			}))
	}

	// A registration of the session reaches the old pod: its relay is told as a registration tells
	// it (sessionRelays.registered), with a mark after its run's restart, so the run's retry wait
	// ends at once (relayRun.wake). The registration's own consumer calls are left out, so the row
	// reads the relay alone.
	old.relays.registered(sessionID, false, old.deps.consumers.mark())
	refused := func() bool {
		return len(linesIn(old.harness.logs.String(), relayTermOverLine, map[string]any{"session_id": sessionID})) > 0
	}
	pastItsTerm := func() bool {
		return len(linesIn(old.harness.logs.String(), relayPastTermLine, map[string]any{"session_id": sessionID})) > 0
	}
	// Each outcome comes within the old pod's own steps once the registration reaches it, so the
	// wait gives up after Eventually's minute, with the goroutine stacks, rather than at the test
	// binary's deadline: a run that comes to none of them has stalled.
	testwait.Eventually(t, "the old pod to pull the consumer the next owner recreated, to refuse its restart as outside its term, or to send nothing more as past its term", func() bool {
		return len(oldPulls()) > 0 || refused() || pastItsTerm()
	})
	t.Logf("the old pod pulled the recreated consumer: %t; refused its restart: %t; sent nothing more past its term: %t", len(oldPulls()) > 0, refused(), pastItsTerm())
	rePulled := len(oldPulls()) > 0
	var rePulledSeqs []string
	if rePulled {
		// The old pod's pull request took every message. Its relay holds each as a frame once it
		// has sent it to the session, and only a held frame is handed back with a nak when the term
		// ends; a message still in the pull's inbox is not, and waits out the consumer's ack wait.
		// So the term ends only once the stand-in has every message from the old pod, while the
		// next owner's pull request is still held and sends nothing.
		for i, want := range stored {
			frame := testwait.Receive(t, fmt.Sprintf("frame %d of %d from the old pod's pull of the recreated consumer", i+1, oldPodFrames), standIn.frames)
			if frame.seq != want || frame.listener() != old.relays.inbox {
				t.Fatalf("frame %d after the take-over was seq %d from %s, want seq %d from the old pod at %s", i+1, frame.seq, frame.listener(), want, old.relays.inbox)
			}
			withHeldRelayFrame(t, old, frame, func(*relayFrame) {})
			rePulledSeqs = append(rePulledSeqs, strconv.FormatUint(frame.seq, 10))
		}
	}

	acks := "$JS.ACK." + bus.Stream + "." + consumer + "."
	var loop *testnats.Hold
	if row.holdLoop {
		loop = hooks.Hold(consumerGather, testnats.Consumer(consumer))
	}
	// The next owner's stand-in answers nothing, so every acknowledgement of the consumer from
	// here on is the old pod's. Held at the first, the server applies none of them until the next
	// owner has been sent every message.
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
	// The old pod writes any hand-back nak on its session-consumer connection before that line,
	// and the server reads a connection's messages in order: once it has answered a request made
	// on that connection after the line, it has read every nak, and its hook has recorded each.
	if _, err := old.deps.consumers.consumers.Info(testwait.Context(t), sessionID); err != nil {
		t.Fatalf("read the session's consumer through the old pod's session-consumer connection: %v", err)
	}
	if rePulled {
		// The old pod's hand-over naks the deliveries of the recreated consumer it took; the next
		// owner's pull request goes on only once the server has applied every one.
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
			// The loop's pass after the hold takes seq 1 off the redelivery queue and, finding no
			// request with interest, puts it back at the tail; the next owner's request goes on only
			// after that pass, so it cannot be the request the pass finds.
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
	}
	if lateAcks != nil {
		// Every acknowledgement the old pod's connection published after the take-over: each
		// reached the server before the next owner's pull request went on (the read above), and
		// none is applied before the hold lets the first go. Let go now, each is applied after the
		// next owner's deliveries, and the row waits until every one is.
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
		order[i] = strconv.FormatUint(frame.seq, 10) + "/" + frame.msg.Header.Get(relayHeaderDelivered)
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
	// A pod whose lease another pod may hold naks nothing on the session's consumer; the session
	// answers no frame here, so it has no done to ack either (sessionRelays.handOverLeft).
	if late := hooks.Events(testnats.ClientPublish, testnats.After(afterTakeOver),
		testnats.Where("an acknowledgement the old pod's connection published to the session's consumer", func(e testnats.Event) bool {
			return strings.HasPrefix(e.Subject, acks) && !strings.HasPrefix(e.Client, takeOverConnection)
		})); len(late) > 0 {
		t.Fatalf("the old pod's connection published %d acknowledgement(s) to the consumer after the take-over, the first %s; a pod past its lease's loss deadline naks nothing, and the session answered nothing", len(late), late[0])
	}
	for i, frame := range back {
		if delivered := frame.msg.Header.Get(relayHeaderDelivered); delivered != "1" {
			t.Fatalf("the next owner was sent seq %d as delivery %s, want its first: its restart created the consumer again at its ack floor, and no other pull took the message from it; it was sent %v", stored[i], delivered, order)
		}
	}
	marker := next.noneThroughMarker(t, standIn, sessionID)
	if lateAcks != nil {
		// The session answers the marker, so the next owner acknowledges it: an acknowledgement
		// of the consumer that reaches the hold the row armed, as testnats requires of every hold,
		// also when the old pod handed nothing back.
		for _, word := range answerDone(marker) {
			standIn.reply(marker, word)
		}
		hooks.Await(t, ackProcess, testnats.After(naks), testnats.Stream(bus.Stream),
			testnats.Where("the next owner's acknowledgement of the marker, seq "+strconv.FormatUint(marker.seq, 10), func(e testnats.Event) bool {
				return strings.HasPrefix(e.Subject, acks) && e.Seq == marker.seq
			}))
	}
}

// The "hand_back_held_past_the_loss_deadline" row is the one in which the old pod's term ends
// while its lease still holds, so its run begins its hand-back inside the lease, and its first
// nak is held (sessionRelays.beforeGiveBack) until the lease's loss deadline has passed and the next
// owner, whose restart created the consumer again under the same name, was sent every message. A
// hand-back that judged its bound once, at the term's end or before the settle, would then nak all
// 16 frames into the recreated consumer, and the nak of the deleted consumer's delivery 1 of seq 1
// would send the next owner seq 1 again, as delivery 2, behind seq 16. A hand-back that reads its
// bound at each nak (sessionRelays.giveBackLeft) naks nothing once the deadline has passed.
func oldPodsHandBackHeldPastItsLossDeadline(t *testing.T) {
	old := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	fake := clocktest.New(time.Unix(0, 0))
	old.relays.clock = fake
	holdRouteBounds(old.deps)
	next := relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, old.url), old.url, old.url, nil,
		[]bus.ConnectOption{bus.WithName(takeOverConnection)}), old.url, relayPauseFirst, relayPauseMax, nil)
	next.relays.clock = fake
	// The old pod's hand-back waits here at its first nak, before it reads its bound for it, until
	// the row lets it go. Set before the first relay starts.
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

	sessionID := "ses_old_pod_hand_back_held_" + id.New()
	consumer := fixedConsumerName(t, sessionID)
	pullSubject := "$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + "." + consumer
	standIn := startSessionStandIn(t, old.url, sessionID, nil)
	old.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	outlive := oldPodTakesTerm(t, old)
	stored := make([]uint64, 0, oldPodFrames)
	for range oldPodFrames {
		_, seq := old.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
		stored = append(stored, seq)
	}
	for i, frame := range standIn.receive(t, oldPodFrames) {
		if frame.seq != stored[i] || frame.listener() != old.relays.inbox {
			t.Fatalf("frame %d was seq %d from %s, want seq %d from the old pod at %s", i+1, frame.seq, frame.listener(), stored[i], old.relays.inbox)
		}
	}
	testwait.Until(t, "the next owner's session cache to hold "+sessionID+" on consumer delivery", func() (string, bool) {
		entry, err := next.harness.sessions.Get(sessionID)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("delivery %q, machine %q", entry.Delivery, entry.MachineID),
			entry.Delivery == session.DeliveryConsumer && entry.MachineID == next.relays.machineID
	})
	awaitSessionConsumerStored(t, old.harness.client.Conn, sessionID)

	hooks := testnats.Hook(t)
	nextPull := hooks.Hold(testnats.ClientPublish, testnats.Subject(pullSubject),
		testnats.Where("published by the next owner's connection", func(e testnats.Event) bool {
			return strings.HasPrefix(e.Client, takeOverConnection)
		}))
	// The old pod's term ends inside its lease: its run settles its 16 unanswered frames for
	// relaySettleGrace and reaches its first nak, where the hold keeps it.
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
	}

	acks := "$JS.ACK." + bus.Stream + "." + consumer + "."
	letGo := hooks.Mark()
	letGoHold()
	awaitLogLine(t, old, "session relay stopped;")
	// The old pod writes any nak on its session-consumer connection before that line, and the
	// server reads a connection's messages in order: once it has answered a request made on that
	// connection after the line, it has read every nak, and the row waits until the consumer has
	// applied each, so a repeat a nak makes reaches the session before the row's marker.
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
		order[i] = strconv.FormatUint(frame.seq, 10) + "/" + frame.msg.Header.Get(relayHeaderDelivered)
	}
	t.Logf("the next owner was sent, as seq/delivery: %v; the old pod's connection published %d acknowledgement(s) to the consumer after its hand-back was let go", order, len(late))
	for i, want := range stored {
		if back[i].seq != want || back[i].msg.Header.Get(relayHeaderDelivered) != "1" {
			t.Fatalf("the next owner was sent frame %d as seq/delivery %s, want %d/1: it was sent %v", i+1, order[i], want, order)
		}
	}
	if len(late) > 0 {
		t.Fatalf("the old pod's connection published %d acknowledgement(s) to the consumer the next owner recreated, the first %s, after its lease's loss deadline had passed", len(late), late[0])
	}
	next.noneThroughMarker(t, standIn, sessionID)
}
