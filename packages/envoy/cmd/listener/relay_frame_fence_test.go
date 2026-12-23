package main

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A relay frame goes out only while the relay's term is current and before another pod may hold
// the lease, its publish's wait for the session-consumer connection included: a frame whose
// publish waits for that connection, and whose term ends or whose loss deadline passes before the
// connection comes back, is not sent once it does. Its message stays the run's unanswered frame.
// The run's bound to act on the session's consumer is spent by the time the term's end reaches it
// (sessionRelays.handOverLeft), so it gives back nothing, neither that frame nor the message its
// pull holds, and says so: the pod that holds the lease next delivers both at its restart at the
// ack floor, once each, in stream order and under the same event ids, and the session takes nothing
// from the old pod.
//
// Each row holds the old pod's relay at its first frame's publish (sessionRelays.publish), cuts
// the session-consumer link, and lets the publish go on into its wait for the connection, which
// the goroutines' traces show (framePublishWaitsForItsConnection). It then ends the term, or lets
// its loss deadline pass, with the run's own context live, since the relay loop has not cancelled
// the run, and only then brings the link back. A publish that waited on the run's context alone
// sent the frame from the old pod once the link was back, past its term's end or its loss
// deadline: the session took that frame from the old pod, and the message again from the next
// holder.
func TestARelayWhoseFramePublishWaitedPastTheLossDeadlineSendsNothingAndTheNextHolderDeliversIt(t *testing.T) {
	// Not parallel: it reads every goroutine's trace to see the frame's publish wait for its
	// connection, and a relay of a row beside it could be waiting there too.
	clock := newFakeLeaseClock()
	held, _, term := heldLongLease(t, clock)
	termCtx, endTerm := context.WithCancel(context.Background())
	t.Cleanup(endTerm)
	frameSentOnlyInItsTerm(t, frameFenceCase{
		term: &relayTerm{ctx: termCtx, untilLoss: func() time.Duration { return held.UntilLoss(term) }},
		end: func(t *testing.T, _ *relayRig) {
			// The lease's loss deadline passes on its clock while the term's context stays live and
			// the relay loop hears of nothing: from here another pod may hold the lease.
			clock.advance(30 * time.Second)
			if left := held.UntilLoss(term); left != 0 {
				t.Fatalf("pod-a's lease has %s left before its loss deadline, want none", left)
			}
		},
	})
}

// The row above, for a term whose context ends, as a lost lease or the pod's stop ends it
// (durableReceiver.serveTerm), while the relay loop, held in its lookup of another session
// (relayLoopGate), has not yet cancelled the run. The row clears the relays' term
// (sessionRelays.clearOwned) before it ends the context, where durableReceiver.end clears it
// after; the publish sends nothing in either order, since the clear and the context's end each end
// the term's fence (sessionRelays.termContext), which ends its wait for the connection (relayNATS's
// pullCtx) and leaves the bound at zero (sessionRelays.currentTerm).
func TestARelayWhoseFramePublishWaitedPastItsTermsEndSendsNothingAndTheNextHolderDeliversIt(t *testing.T) {
	// Not parallel: it reads every goroutine's trace to see the frame's publish wait for its
	// connection, and to hold the relay loop (relayLoopGate).
	gate := &relayLoopGate{held: make(chan struct{}, 1)}
	termCtx, endTerm := context.WithCancel(context.Background())
	t.Cleanup(endTerm)
	frameSentOnlyInItsTerm(t, frameFenceCase{
		sessionOptions: []session.SessionRegistryOption{session.WithSessionClock(gate.now)},
		gate:           gate,
		term:           &relayTerm{ctx: termCtx},
		end: func(t *testing.T, old *relayRig) {
			gate.shut()
			old.relays.enqueue("ses_frame_fence_held_loop_"+id.New(), relayCheck, 0)
			testwait.Receive(t, "the relay loop to read the session cache's clock in its lookup of a session", gate.held)
			old.relays.clearOwned(nil)
			endTerm()
		},
	})
}

// frameFenceCase is one way a relay's term ends while the relay's frame publish waits for its
// connection (frameSentOnlyInItsTerm).
type frameFenceCase struct {
	sessionOptions []session.SessionRegistryOption
	// gate, when set, is the relay loop's gate that end shuts, which the row opens once the link is
	// back so that the loop cancels the run.
	gate *relayLoopGate
	// term is the term the old pod's relays serve.
	term *relayTerm
	// end ends term or passes its loss deadline, leaving the relay run's context live.
	end func(t *testing.T, old *relayRig)
}

func frameSentOnlyInItsTerm(t *testing.T, c frameFenceCase) {
	t.Helper()
	url := testnats.URL(t)
	link := testnats.StartProxy(t, url)
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener's main connection: %v", err)
	}
	t.Cleanup(client.Close)
	var consumersClient *bus.Client
	dial := []bus.ConnectOption{bus.WithStartCheck(func(c *bus.Client) error {
		consumersClient = c
		return nil
	})}
	// Only the session-consumer connection goes through the link: the main connection and the
	// row's view of the session consumers reach the server directly, so both work while it is cut.
	old := relayRigOver(t, newSessionConsumerRigWithConnections(t, client, url, link.URL(), nil, dial, c.sessionOptions...), link.URL(), relayPauseFirst, relayPauseMax, nil)
	// Registered after the rig, so they run before the rig's cleanup stops the relays, a stop that
	// waits for the loop and for every run.
	t.Cleanup(link.Restore)
	if c.gate != nil {
		t.Cleanup(c.gate.open)
	}
	// The receipt wait is longer than the row, so the relay cannot pause, and so forget its frame,
	// before the term ends. It is set before the relay starts.
	old.relays.receiptWait = 10 * time.Minute

	sessionID := "ses_frame_fence_" + id.New()
	// The session answers only the next holder's frames, so a frame the old pod sends past its
	// term's end or its loss deadline is left unanswered and cannot hide the next holder's delivery
	// of its message.
	var nextListener atomic.Pointer[string]
	standIn := startSessionStandIn(t, url, sessionID, func(frame relayedFrame) []string {
		if next := nextListener.Load(); next != nil && frame.listener() == *next {
			return answerDone(frame)
		}
		return nil
	})
	old.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	agent := contracts.LegacyAgentSubject(sessionID)
	first, firstSeq := old.storeEvent(t, agent)
	second, _ := old.storeEvent(t, agent)

	// The first frame's publish is held until the link is cut; it then goes on to the real publish.
	reached := make(chan struct{}, 1)
	release := make(chan struct{})
	var released sync.Once
	letGo := func() { released.Do(func() { close(release) }) }
	t.Cleanup(letGo)
	realPublish := old.relays.delivery.consumers.Publish
	var holding atomic.Bool
	old.relays.publish = func(ctx context.Context, msg *natsgo.Msg, bound bus.ConsumerBound) error {
		if msg.Subject == bus.DeliverSubject(sessionID) && msg.Header.Get(bus.RelayHeaderStreamSeq) == strconv.FormatUint(firstSeq, 10) && holding.CompareAndSwap(false, true) {
			reached <- struct{}{}
			<-release
		}
		return realPublish(ctx, msg, bound)
	}

	old.relays.setOwned(c.term)
	testwait.Receive(t, "the relay of session "+sessionID+" to reach its first frame's publish", reached)
	// The server delivered both messages to the old pod's pull and both await an ack: the pull
	// handed the first out, and the second went to the pull's inbox.
	awaitAckState(t, old.consumers, sessionID, 2, 0)

	conn := consumersClient.Connection()
	link.Cut()
	waitFor(t, "the old pod's session-consumer connection to be down", func() bool { return !conn.IsConnected() })
	letGo()
	testwait.Until(t, "the first frame's publish of session "+sessionID+" to wait for its connection", func() (string, bool) {
		if framePublishWaitsForItsConnection() {
			return "the publish waits for its connection", true
		}
		return "no frame publish waits for its connection", false
	})

	c.end(t, old)

	link.Restore()
	consumerCall := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		_, err := old.deps.consumers.consumers.Info(ctx, sessionID)
		return err
	}
	waitFor(t, "the old pod's session-consumer connection to reconnect", func() bool { return consumerCall() == nil })
	testwait.Until(t, "the first frame's publish of session "+sessionID+" to end", func() (string, bool) {
		if framePublishWaitsForItsConnection() {
			return "the publish still waits for its connection", false
		}
		return "no frame publish waits for its connection", true
	})
	// Whatever the old pod published is at the server from here, queued for the session ahead of
	// every frame the next holder sends.
	if err := consumersClient.Connection().FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the old pod's session-consumer connection: %v", err)
	}

	// The term's end reaches the old pod's relay loop, which cancels the run. Another pod may act on
	// the session's consumer by now, so the run gives back nothing: neither its unanswered frame nor
	// the message the server delivered to its pull. Whether nats.go had read that second message
	// into the pull by the cut changes nothing here.
	old.relays.clearOwned(nil)
	if c.gate != nil {
		c.gate.open()
	}
	awaitLogLine(t, old, "session relay stopped;")
	logs := old.harness.logs.String()
	record := handOverLineNaming(t, logs, sessionID)
	if record["msg"] != relayHandOverPastBoundLine || record["reason"] != relayCancelTermEnded.String() || record["returned"] != float64(0) {
		t.Fatalf("the hand-over line of session %s is %v, want the line of a hand-over whose bound ran out, for term_ended, with nothing returned:\n%s", sessionID, record, logs)
	}

	// The next holder's restart at the ack floor finds this consumer.
	awaitSessionConsumerStored(t, old.harness.client.Conn, sessionID)
	next := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	nextInbox := strings.TrimSuffix(next.relays.replyPrefix, ".")
	nextListener.Store(&nextInbox)
	next.relays.setOwned(endlessTerm())
	frames := standIn.receive(t, 2)
	for _, frame := range frames {
		if got := frame.listener(); got != nextInbox {
			t.Fatalf("the session took seq %d (event %s) from %s, want every frame from the next holder %s: the old pod sent it past its term's end or its loss deadline (frames %v)",
				frame.seq, frame.item.EventID, got, nextInbox, frameEvents(frames))
		}
	}
	requireFrames(t, frames, first, second)
	next.noneThroughMarker(t, standIn, sessionID)
}

// framePublishWaitsForItsConnection reports whether a goroutine of the process is in a relay
// frame's publish (publishFrame) that waits for its session-consumer connection: bus's
// SessionConsumers.Publish in the bus client's wait for a usable connection, which a cut link holds
// it in.
func framePublishWaitsForItsConnection() bool {
	return slices.ContainsFunc(goroutinetest.Traces(), func(trace string) bool {
		return strings.Contains(trace, ".(*Client).ensureConnWithContext(") &&
			strings.Contains(trace, ".(*SessionConsumers).Publish(") &&
			strings.Contains(trace, relayMethodFrame("publishFrame"))
	})
}
