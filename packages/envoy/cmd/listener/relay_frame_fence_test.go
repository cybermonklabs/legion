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

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/id"
	"github.com/cybermonklabs/legion/internal/testkit/goroutinetest"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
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
// Each row has the session answer a warm-up message, after which the pull asks for more than one,
// holds the old pod's relay at its next frame's publish (sessionRelays.publish), cuts the link, and
// lets the publish wait for the connection (framePublishWaitsForItsConnection). It then ends the term, or lets
// its loss deadline pass, with the run's own context live, since the relay loop has not cancelled
// the run, and only then brings the link back. A publish that waited on the run's context alone
// sent the frame from the old pod once the link was back, past its term's end or its loss
// deadline: the session took that frame from the old pod, and the message again from the next
// holder.
func TestARelayWhoseFramePublishWaitedPastTheLossDeadlineSendsNothingAndTheNextHolderDeliversIt(t *testing.T) {
	// Not parallel: it reads every goroutine's trace to see the frame's publish wait for its
	clock := newFakeLeaseClock()
	held, _, term := heldLongLease(t, clock)
	termCtx, endTerm := context.WithCancel(context.Background())
	t.Cleanup(endTerm)
	frameSentOnlyInItsTerm(t, frameFenceCase{
		term: &relayTerm{ctx: termCtx, untilLoss: func() time.Duration { return held.UntilLoss(term) }},
		end: func(t *testing.T, _ *relayRig) {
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
	gate := &relayLoopGate{held: make(chan struct{}, 1)}
	termCtx, endTerm := context.WithCancel(context.Background())
	t.Cleanup(endTerm)
	frameSentOnlyInItsTerm(t, frameFenceCase{
		sessionOptions: []session.SessionRegistryOption{session.WithSessionClock(gate.now)},
		gate:           gate,
		term:           &relayTerm{ctx: termCtx},
		end: func(t *testing.T, old *relayRig) {
			gate.shut()
			old.relays.enqueue("ses_frame_fence_held_loop_"+id.New(), relayCheck, 0, relayConsumerFloor{})
			testwait.Receive(t, "the relay loop to read the session cache's clock in its lookup of a session", gate.held)
			old.relays.clearOwned(nil)
			endTerm()
		},
	})
}

type frameFenceCase struct {
	sessionOptions []session.SessionRegistryOption
	gate           *relayLoopGate
	term           *relayTerm
	end            func(t *testing.T, old *relayRig)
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
	old := relayRigOver(t, newSessionConsumerRigWithConnections(t, client, url, link.URL(), nil, dial, c.sessionOptions...), link.URL(), relayPauseFirst, relayPauseMax, nil)
	t.Cleanup(link.Restore)
	if c.gate != nil {
		t.Cleanup(c.gate.open)
	}
	old.relays.receiptWait = 10 * time.Minute

	sessionID := "ses_frame_fence_" + id.New()
	var nextListener atomic.Pointer[string]
	var warmEvent atomic.Pointer[string]
	standIn := startSessionStandIn(t, url, sessionID, func(frame relayedFrame) []string {
		if next := nextListener.Load(); next != nil && frame.listener() == *next {
			return answerDone(frame)
		}
		if warm := warmEvent.Load(); warm != nil && frame.item.EventID == *warm {
			return answerDone(frame)
		}
		return nil
	})
	old.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	agent := contracts.LegacyAgentSubject(sessionID)
	warm, warmSeq := old.storeEvent(t, agent)
	warmEvent.Store(&warm.EventID)
	first, firstSeq := old.storeEvent(t, agent)
	second, _ := old.storeEvent(t, agent)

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
	requireFrames(t, standIn.receive(t, 1), warm)
	testwait.Receive(t, "the relay of session "+sessionID+" to reach its first frame's publish", reached)
	awaitAckState(t, old.consumers, sessionID, 2, warmSeq)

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
	if err := consumersClient.Connection().FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the old pod's session-consumer connection: %v", err)
	}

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

func framePublishWaitsForItsConnection() bool {
	return slices.ContainsFunc(goroutinetest.Traces(), func(trace string) bool {
		return strings.Contains(trace, ".(*Client).ensureConnWithContext(") &&
			strings.Contains(trace, ".(*SessionConsumers).Publish(") &&
			strings.Contains(trace, relayMethodFrame("publishFrame"))
	})
}
