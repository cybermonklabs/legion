//go:build multiprocess

package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type mpRelayHold int

const (
	mpHoldGated mpRelayHold = iota
	mpHoldReceived
	mpHoldNever
)

type mpRelayRow struct {
	a, b      *mpPod
	serving   *mpNATSSession
	publisher *mpPublisher
	warm      mpMessage
	held      mpMessage
	release   func()
}

func mpStartRelayRow(t *testing.T, sessionID string, hold mpRelayHold) mpRelayRow {
	t.Helper()
	uri := mpNATS(t)
	binary := cmdtest.Build(t, "envoy-listener")
	a, b := mpStartPair(t, binary, uri)
	serving := mpStartNATSSessions(t, uri)
	a.registerNATS(t, serving, sessionID)
	publisher := mpConnectPublisher(t, uri)
	warm := publisher.mustPublish(t, sessionID)
	serving.awaitAll(t, []mpMessage{warm}, 20*time.Second)

	var arrived <-chan struct{}
	release := func() {}
	switch hold {
	case mpHoldGated:
		arrived, release = serving.gate(sessionID)
	case mpHoldReceived:
		arrived, release = serving.receiveThenGate(sessionID)
	default:
		arrived = serving.hold(sessionID)
	}
	t.Cleanup(release)
	held := publisher.mustPublish(t, sessionID)
	select {
	case <-arrived:
	case <-time.After(20 * time.Second):
		t.Fatalf("%s never relayed %s to the session", a.instance, held.event)
	}
	mpEventually(t, 10*time.Second, "the session's consumer to hold only the frame in hand unacknowledged", func() bool {
		return publisher.sessionAckPending(sessionID) == 1
	})
	awaitSessionConsumerStored(t, publisher.client.Conn, sessionID)
	return mpRelayRow{a: a, b: b, serving: serving, publisher: publisher, warm: warm, held: held, release: release}
}

func mpWatchRelayFrames(t *testing.T, serving *mpNATSSession, once []mpMessage, repeatable mpMessage) {
	t.Helper()
	limits := make(map[string]int, len(once)+1)
	for _, m := range once {
		limits[m.event] = 1
	}
	limits[repeatable.event] = 2
	var counts map[string]int
	if testwait.Holds(mpQuiet, 100*time.Millisecond, func() bool {
		counts = serving.counts()
		for event, count := range counts {
			if count > limits[event] {
				return true
			}
		}
		return false
	}) {
		t.Fatalf("unexpected or repeated frames during the %s observation: event counts %v, maximum counts %v", mpQuiet, counts, limits)
	}
}

func mpFrameInDoubt(pod *mpPod, frame mpMessage) bool {
	return lineWith(pod.Output.String(), `"msg":"`+relayFrameInDoubtLine+`"`, `"event_id":"`+frame.event+`"`) != ""
}

// The session's reply and the consumer's acknowledgement share a connection.
// A drop can replay the frame it cut, but not other frames; the replay must
// start on reconnection rather than waiting out the pull's 30 s silence.
func TestTwoPodsARelayedFrameTheLinksDroppedUnderIsRepeatedAtMostOnceWithItsId(t *testing.T) {
	// Not parallel: pod-a must renew its lease during the connection drop.
	uri := mpNATS(t)
	binary := cmdtest.Build(t, "envoy-listener")
	a := mpStartPod(t, binary, uri, "pod-a")
	mpWaitActive(t, a, 30*time.Second)
	b := mpStartPod(t, binary, uri, "pod-b")
	mpWaitStandby(t, b, 30*time.Second)
	serving := mpStartNATSSessions(t, uri)
	const sessionID = "ses_mp_relay_drop_once"
	a.registerNATS(t, serving, sessionID)
	publisher := mpConnectPublisher(t, uri)
	warm := publisher.mustPublish(t, sessionID)
	serving.awaitAll(t, []mpMessage{warm}, 20*time.Second)
	justBefore := publisher.mustPublish(t, sessionID)
	serving.awaitAll(t, []mpMessage{justBefore}, 20*time.Second)
	mpEventually(t, 10*time.Second, "the session's consumer to hold nothing unacknowledged", func() bool {
		return publisher.sessionAckPending(sessionID) == 0
	})

	arrived, release := serving.gate(sessionID)
	t.Cleanup(release)
	m := publisher.mustPublish(t, sessionID)
	select {
	case <-arrived:
	case <-time.After(20 * time.Second):
		t.Fatalf("%s never relayed %s to the session", a.instance, m.event)
	}
	awaitSessionConsumerStored(t, publisher.client.Conn, sessionID)

	healSessions := a.relay.dropConnection(mpSessionConsumerConnection)
	t.Cleanup(healSessions)
	disconnected := func(name string) bool {
		return lineWith(a.Output.String(), "envoy nats disconnected", `name=`+name) != "" ||
			lineWith(a.Output.String(), "envoy nats disconnected", `name="`+name+`"`) != ""
	}
	mpEventually(t, 10*time.Second, a.instance+" to read its session-consumer connection dropped", func() bool {
		return disconnected(mpSessionConsumerConnection)
	})
	release()
	serving.awaitAll(t, []mpMessage{m}, 2*time.Second)
	if pending := publisher.sessionAckPending(sessionID); pending != 1 {
		t.Fatalf("after the session answered during the drop, %d frames await an ack; want the cut frame still pending", pending)
	}

	reconnects := strings.Count(a.Output.String(), "envoy nats reconnected name="+mpSessionConsumerConnection)
	healed := time.Now()
	healSessions()
	mpEventually(t, 10*time.Second, a.instance+"'s session-consumer connection to reconnect", func() bool {
		return strings.Count(a.Output.String(), "envoy nats reconnected name="+mpSessionConsumerConnection) > reconnects
	})

	after := publisher.mustPublish(t, sessionID)
	serving.awaitAll(t, []mpMessage{m, after}, 30*time.Second)
	mpWatchRelayFrames(t, serving, []mpMessage{warm, justBefore, after}, m)
	if !a.active() {
		_, body := a.health()
		t.Fatalf("%s lost the lease over the drop, so the row did not keep one relayer: %v", a.instance, body)
	}
	serving.requireOnce(t, []mpMessage{warm, justBefore, after})
	took := serving.requireAtMostTwice(t, m, "the frame the drop cut the reply of")
	serving.requireKnown(t, []mpMessage{warm, justBefore, m, after})
	serving.requireOrder(t, []mpMessage{warm, justBefore, m, after})
	if took == 2 {
		at, _ := serving.last(sessionID, m.event)
		if since := at.Sub(healed); since > 10*time.Second {
			t.Fatalf("the repeat of %s reached %s %s after the link was healed, want the relay's restart at once, not the pull's 30 s silence", m.event, sessionID, since.Round(time.Millisecond))
		}
		t.Logf("%s reached %s twice, the repeat %s after the link was healed", m.event, sessionID, at.Sub(healed).Round(time.Millisecond))
	}
}

// A frame the active pod's relay has had no done for when its term ends is not sent again by the
// pod that takes over. The session's reply is held when the pod is stopped; the term's end
// cancels the relay, which goes on hearing the session for relaySettleGrace
// (settleStoppedFrames), the session answers done inside it, and the stopping relay acks the
// message. The successor waits relayFormerSettle (lease.FormerSettleWait) before it restarts the
// session's consumer, so it restarts at an ack floor past that message and never sends it again.
// The session must take it exactly once: a stopping relay that left the frame unacked would have
// the successor send it again at its restart at the ack floor, and the session take it twice.
func TestTwoPodsARelayedFrameInFlightWhenTheTermEndsIsNotSentAgainByTheSuccessor(t *testing.T) {
	const sessionID = "ses_mp_relay_term_end_once"
	row := mpStartRelayRow(t, sessionID, mpHoldGated)
	a, b, serving, publisher := row.a, row.b, row.serving, row.publisher
	warm, m, release := row.warm, row.held, row.release

	a.Terminate(t)
	testwait.WithinPolling(t, mpGracefulBound, 5*time.Millisecond, a.instance+" to stop owning the session relays", func() bool {
		return lineWith(a.Output.String(), `"msg":"session relays follow the receive-term election"`, `"relaying":false`) != ""
	})
	if testwait.Holds(200*time.Millisecond, 5*time.Millisecond, func() bool {
		return mpFrameInDoubt(a, m)
	}) {
		t.Fatalf("%s left %s in doubt before the session could answer inside the settle grace", a.instance, m.event)
	}
	release()
	a.WaitExit(t, "SIGTERM")
	mpWaitActive(t, b, mpHardBound)

	after := publisher.mustPublish(t, sessionID)
	serving.awaitAll(t, []mpMessage{m, after}, 30*time.Second)
	serving.requireOnceFor(t, []mpMessage{warm, m, after}, mpQuiet)
	serving.requireOrder(t, []mpMessage{warm, m, after})
}

// A frame the active pod's relay still has no done for when the stopping relay's settle bound
// ends reaches the session at most twice, under its own event id, and no other message repeats.
// The session's reply is held when the pod is stopped; the stopping relay waits relaySettleGrace
// for it, the session answers only well past that, and the successor restarts the session's
// consumer at an ack floor below that message and publishes it again. Only the session's done
// says whether it wrote that frame, and it came after the bound, so no pod can know: the
// stopping pod logs the frame in doubt (relayFrameInDoubtLine) and the successor's restart sends
// again every frame above the ack floor, which here is this one (cmd/listener/README.md, "When a
// session can see a message twice").
// What the row refuses is a second repeat of it, a repeat of any other message, an event id no
// message carried, and a stopping pod that says nothing about the frame it cut.
func TestTwoPodsARelayedFrameHeldPastTheStoppingRelaysSettleBoundIsRepeatedAtMostOnceWithItsId(t *testing.T) {
	const sessionID = "ses_mp_relay_past_settle_once"
	row := mpStartRelayRow(t, sessionID, mpHoldGated)
	a, b, serving, publisher := row.a, row.b, row.serving, row.publisher
	warm, m, release := row.warm, row.held, row.release

	a.Terminate(t)
	testwait.WithinPolling(t, mpGracefulBound, 10*time.Millisecond, a.instance+" to leave "+m.event+" in doubt", func() bool {
		return mpFrameInDoubt(a, m)
	})
	release()
	a.WaitExit(t, "SIGTERM")
	mpWaitActive(t, b, mpHardBound)

	after := publisher.mustPublish(t, sessionID)
	serving.awaitAll(t, []mpMessage{m, after}, 30*time.Second)
	mpWatchRelayFrames(t, serving, []mpMessage{warm, after}, m)
	serving.requireOnce(t, []mpMessage{warm, after})
	serving.requireAtMostTwice(t, m, "the frame whose reply the settle bound cut off")
	serving.requireKnown(t, []mpMessage{warm, m, after})
	serving.requireOrder(t, []mpMessage{warm, m, after})
}

// The hard take-over of the one delivery path that still runs through the listener: the relay
// over NATS. The active pod relays a frame to a session that never answers it - its `received`
// reply is still out - and the pod is SIGKILLed with that frame in flight. Nothing settled it:
// the killed pod wrote no ack, so the message stands unacked in the session's consumer, and the
// standby that takes the lease over restarts that consumer at its ack floor and sends it again.
// The session must have it within the 15 s a hard take-over is bounded at, every other message
// exactly once, and that one frame at most twice, under its own event id.
//
// Session-consumer relays start with the term, without the durable's settle hold.
// The 15 s bound covers reading the dead holder's record unchanged for a full
// leaseTTL, taking it at the next leaseStandbyPoll, and restarting the consumer.
//
// settleCap keeps its own guard on the durable lane, where a take-over's delivery does wait for
// the hold: TestASettleHoldEndsAtItsCap (cmd/listener/receive_settle_test.go) pins the
// production cap at the durable's ack wait and a second, and holds a take-over's first delivery
// behind a cap of its own. Raise settleCap by 30 s and that row fails.
func TestTwoPodsSIGKILLWithAFrameUnansweredReachesTheSessionWithin15s(t *testing.T) {
	// Not parallel: the frame must reach its session within mpHardBound (15 s) of the kill.
	const sessionID = "ses_mp_kill_frame_once"
	row := mpStartRelayRow(t, sessionID, mpHoldNever)
	a, b, serving, publisher := row.a, row.b, row.serving, row.publisher
	warm, m := row.warm, row.held

	killed := a.kill(t)
	a.WaitExit(t, "SIGKILL")
	mpEventually(t, mpHardBound, b.instance+" to take the lease over", b.active)

	after := publisher.mustPublish(t, sessionID)
	serving.awaitAll(t, []mpMessage{m, after}, mpHardBound+15*time.Second)
	serving.requireWithin(t, []mpMessage{m}, mpHardBound, killed)
	mpWatchRelayFrames(t, serving, []mpMessage{warm, after}, m)
	serving.requireOnce(t, []mpMessage{warm, after})
	serving.requireAtMostTwice(t, m, "the frame in flight at the kill")
	serving.requireKnown(t, []mpMessage{warm, m, after})
	serving.requireOrder(t, []mpMessage{warm, m, after})
}

// A frame the session received but had not written when its relay's term ended is repeated at
// most once under its own event id. "Received" says the session decoded the
// frame, not that it wrote it. The session sends "done" only after the stopping
// relay's settle grace ends. The relay settles on "done" alone (settleStoppedFrames
// waits for outstanding, which only done or nak clears): this one is left in doubt when the
// grace ends and the successor sends it once more. The session must take that frame at most
// twice and every other message exactly once, and be given no event id no message
// carried. The repeat costs the host nothing: the real client writes a redelivered copy once
// (packages/envoy-client/src/consumer-delivery.ts joins a copy of a frame it still holds and
// drops one it has written). The same holds when the term ends for a lost receive connection
// rather than a stop.
func TestTwoPodsARelayedFrameReceivedButNotDoneAtAStopIsRepeatedAtMostOnceWithItsId(t *testing.T) {
	const sessionID = "ses_mp_relay_received_once"
	row := mpStartRelayRow(t, sessionID, mpHoldReceived)
	a, b, serving, publisher := row.a, row.b, row.serving, row.publisher
	warm, m, release := row.warm, row.held, row.release

	a.Terminate(t)
	testwait.WithinPolling(t, mpGracefulBound, 10*time.Millisecond, a.instance+" to leave the received frame "+m.event+" in doubt", func() bool {
		return mpFrameInDoubt(a, m)
	})
	release()
	a.WaitExit(t, "SIGTERM")
	mpWaitActive(t, b, mpHardBound)

	after := publisher.mustPublish(t, sessionID)
	serving.awaitAll(t, []mpMessage{m, after}, 30*time.Second)
	mpWatchRelayFrames(t, serving, []mpMessage{warm, after}, m)
	serving.requireOnce(t, []mpMessage{warm, after})
	serving.requireAtMostTwice(t, m, "the frame received but not written when the term ended")
	serving.requireKnown(t, []mpMessage{warm, m, after})
	serving.requireOrder(t, []mpMessage{warm, m, after})
}

// A frame the session answers inside the stopping relay's settle grace reaches it once when the
// term ends for a lost receive connection, not a stop. The session has the frame ("received") and
// is writing it when the pod's receive connection alone is cut; the pod releases the lease after
// leaseReceiveLost and its relays stop, while its session-consumer connection stays up. The
// standby takes the released lease at its next poll, at most leaseStandbyPoll (500 ms) after the
// release, and must not restart the session's consumer until relayFormerSettle has passed
// (lease.FormerSettleWait), or it is given the message again before the stopping relay acks it.
// This is the one row that reads that wait: the stop rows reach the successor only after the
// stopping pod has exited.
//
// The stopping relay's settle grace runs from its stop, the line "session relays follow the
// receive-term election" with relaying false, and the release comes after that stop, as late as
// the lease write takes. So the session answers done 600 ms after the stop, inside the 750 ms
// grace however late the release comes, and the standby, which waits relayFormerSettle from an
// acquisition after the release, has not begun pulling. Without the former-holder wait, the
// successor restarts at the old ack floor while the reply is held, at most leaseStandbyPoll after
// the release.
func TestTwoPodsARelayedFrameAnsweredInsideTheGraceOfAReceiveLostReleaseIsTakenOnce(t *testing.T) {
	const sessionID = "ses_mp_relay_recvlost_grace_once"
	row := mpStartRelayRow(t, sessionID, mpHoldReceived)
	a, b, serving, publisher := row.a, row.b, row.serving, row.publisher
	warm, m, release := row.warm, row.held, row.release
	consumer, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("no consumer name for %s", sessionID)
	}
	pulled := make(chan time.Time, 1)
	b.relay.pause("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+consumer, 1, func() { pulled <- time.Now() })
	mpRelayed(t, a, false, "stopped its session relays before its receive connection was cut")
	t.Cleanup(a.relay.cutConnection(mpReceiveConnection(a.instance)))
	var stoppedLine string
	mpEventually(t, mpHardBound, a.instance+" to stop its session relays for its lost receive connection", func() bool {
		stoppedLine = lineWith(a.Output.String(), `"msg":"session relays follow the receive-term election"`, `"relaying":false`)
		return stoppedLine != ""
	})
	stopped := mpLineTime(t, stoppedLine)
	answerBy := stopped.Add(600 * time.Millisecond)
	select {
	case <-pulled:
		t.Fatalf("%s began pulling %s while %s still held its reply", b.instance, sessionID, a.instance)
	case <-time.After(max(0, time.Until(answerBy))):
	}
	if mpFrameInDoubt(a, m) {
		t.Fatalf("%s left %s in doubt before the session could answer inside the settle grace", a.instance, m.event)
	}
	answered := time.Now()
	release()
	var releasedLine string
	mpEventually(t, mpHardBound, a.instance+" to release the lease for its lost receive connection", func() bool {
		releasedLine = lineWith(a.Output.String(), `"msg":"listener lease released: the receive connection is down"`)
		return releasedLine != ""
	})
	released := mpLineTime(t, releasedLine)
	t.Logf("the session answered done %s after %s's relays stopped; the lease was released %s after the stop", answered.Sub(stopped), a.instance, released.Sub(stopped))
	var started time.Time
	select {
	case started = <-pulled:
		if started.Before(answered) {
			t.Fatalf("%s began pulling %s before the reply was released", b.instance, sessionID)
		}
	case <-time.After(mpHardBound):
		t.Fatalf("%s did not begin pulling %s after the grace", b.instance, sessionID)
	}
	// The reply's deadline above runs from the stop, so a release later than 600 ms would keep the
	// successor from pulling before the reply even with no wait of its own. The successor's wait is
	// read apart: from its acquisition of the released lease, it pulls the session's consumer no
	// sooner than relayFormerSettle, less the moment between its acquisition and its log line.
	var acquiredLine string
	mpEventually(t, mpHardBound, b.instance+" to log its acquisition of the released lease", func() bool {
		acquiredLine = lineWith(b.Output.String(), `"msg":"listener lease acquired"`)
		return acquiredLine != ""
	})
	acquired := mpLineTime(t, acquiredLine)
	if acquiredAt, releasedAt := mpLineRevision(t, acquiredLine), mpLineRevision(t, releasedLine); acquiredAt <= releasedAt {
		t.Fatalf("UNKNOWN: %s logged a lease acquisition at revision %d, not after %s's release at revision %d, so it is not the acquisition of the released lease", b.instance, acquiredAt, a.instance, releasedAt)
	}
	t.Logf("%s acquired the lease %s after the release and began pulling %s after its acquisition", b.instance, acquired.Sub(released), started.Sub(acquired))
	if waited := started.Sub(acquired); waited < relayFormerSettle-100*time.Millisecond {
		t.Fatalf("%s began pulling %s %s after it acquired the lease, want no sooner than relayFormerSettle (%s)", b.instance, sessionID, waited, relayFormerSettle)
	}
	mpEventually(t, mpHardBound, b.instance+" to take the lease over", b.active)

	after := publisher.mustPublish(t, sessionID)
	serving.awaitAll(t, []mpMessage{m, after}, 30*time.Second)
	serving.requireOnceFor(t, []mpMessage{warm, m, after}, mpQuiet)
	serving.requireOrder(t, []mpMessage{warm, m, after})
}

func mpLineTime(t *testing.T, line string) time.Time {
	t.Helper()
	var record struct {
		Time time.Time `json:"time"`
	}
	if err := json.Unmarshal([]byte(line), &record); err != nil || record.Time.IsZero() {
		t.Fatalf("read the time of the log line %q: %v", line, err)
	}
	return record.Time
}

func mpLineRevision(t *testing.T, line string) uint64 {
	t.Helper()
	var record struct {
		Revision uint64 `json:"revision"`
	}
	if err := json.Unmarshal([]byte(line), &record); err != nil || record.Revision == 0 {
		t.Fatalf("read the lease revision of the log line %q: %v", line, err)
	}
	return record.Revision
}

// A session that moves to the machine's other pod while the stopping relay is still inside its
// settle grace takes every message once, and no frame is both acked and naked. The frame is at
// the session ("received", not yet written) when the pod is stopped; inside relaySettleGrace the
// session registers through the standby, which is where it answers the frame "done", so the
// stopping relay acks it while its successor is already taking the session over. A frame the
// settle acks leaves the run at that answer (onReply) and is not among the frames the run gives
// back to the server (settleStoppedFrames, sessionRelays.release), so it is never sent again:
// whenever the stopping pod logged no in-doubt line for the frame, the session must have taken
// it exactly once and the pod's hand-over line must be the whole one: INFO, nothing returned.
// Where the grace ended with the session's reply still out, the frame is in doubt, goes back
// with the rest, and the successor sends it again under its own event id, as the rows above
// hold.
//
// Returning an already acked frame would produce a warning instead of the
// successful hand-over line: nats.go refuses to nak an acked message.
func TestTwoPodsASessionThatMovesInsideTheStoppingRelaysSettleTakesEveryFrameOnce(t *testing.T) {
	// Not parallel: the registration must reach pod-b within the stopping relay's grace.
	const sessionID = "ses_mp_relay_move_in_settle"
	row := mpStartRelayRow(t, sessionID, mpHoldReceived)
	a, b, serving, publisher := row.a, row.b, row.serving, row.publisher
	warm, m, release := row.warm, row.held, row.release

	stopped := time.Now()
	a.Terminate(t)
	b.registerNATS(t, serving, sessionID)
	moved := time.Since(stopped)
	release()
	t.Logf("the session moved to %s %s after the stop, and answered the frame there", b.instance, moved)
	a.WaitExit(t, "SIGTERM")
	mpWaitActive(t, b, mpHardBound)

	after := publisher.mustPublish(t, sessionID)
	serving.awaitAll(t, []mpMessage{m, after}, 30*time.Second)
	mpWatchRelayFrames(t, serving, []mpMessage{warm, after}, m)
	serving.requireOnce(t, []mpMessage{warm, after})
	serving.requireKnown(t, []mpMessage{warm, m, after})
	serving.requireOrder(t, []mpMessage{warm, m, after})

	handOver := lineWith(a.Output.String(), `"msg":"session relay stopped;`, `"session_id":"`+sessionID+`"`)
	if handOver == "" {
		t.Fatalf("%s wrote no hand-over line for %s, so what it gave the server back is unsaid", a.instance, sessionID)
	}
	if mpFrameInDoubt(a, m) {
		t.Logf("the grace ended with the frame's reply still out, so it went back with the rest: %s", handOver)
		serving.requireAtMostTwice(t, m, "the frame the settle grace left unanswered")
		return
	}
	t.Logf("the settle acked the frame inside its grace: %s", handOver)
	serving.requireOnce(t, []mpMessage{m})
	if !strings.Contains(handOver, `"level":"INFO"`) || !strings.Contains(handOver, `"returned":0`) {
		t.Fatalf("%s acked %s inside its settle and still tried to give a message back: %s", a.instance, m.event, handOver)
	}
}
