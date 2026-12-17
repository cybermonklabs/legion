//go:build multiprocess

// The relay-settle rows of the two-pod suite (multiprocess_harness_test.go): what one frame the
// session has not answered costs when its relay's term ends, when the pod's session-consumer
// link drops, and when the pod is killed. Every row below holds one frame at the session and
// then moves delivery, so each reads the settle bound (relaySettleGrace), the successor's wait
// (relayFormerSettle) or the restart at the ack floor that follows them.

package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

// mpRelayHold is how the session of a relay-settle row answers the one frame the row is about:
// mpHoldGated answers nothing until the row releases it, mpHoldReceived answers `received` at
// once and `done` at the release, and mpHoldNever never answers it at all.
type mpRelayHold int

const (
	mpHoldGated mpRelayHold = iota
	mpHoldReceived
	mpHoldNever
)

// mpRelayRow is the opening six of the rows below share: the machine's two pods, a session on
// consumer delivery registered through the active one, one warm message that session took, and
// one frame held at it, which is the frame the row is about. release answers that frame, and
// does nothing for mpHoldNever; it is registered as a cleanup, so a row that fails before its
// own release leaves nothing waiting on it.
type mpRelayRow struct {
	a, b      *mpPod
	serving   *mpNATSSession
	publisher *mpPublisher
	warm      mpMessage
	held      mpMessage
	release   func()
}

// mpStartRelayRow starts that opening. lanes puts pod-a behind an mpLaneRelay, for the one row
// that cuts the pod's receive connection alone and leaves its others up.
func mpStartRelayRow(t *testing.T, sessionID string, hold mpRelayHold, lanes bool) mpRelayRow {
	t.Helper()
	uri := mpNATS(t)
	binary := cmdtest.Build(t, "envoy-listener")
	var a, b *mpPod
	if lanes {
		a = mpStartPodBehindLanes(t, binary, uri, "pod-a")
		mpWaitActive(t, a, 30*time.Second)
		b = mpStartPod(t, binary, uri, "pod-b")
		mpWaitStandby(t, b, 30*time.Second)
	} else {
		a, b = mpStartPair(t, binary, uri)
	}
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
	// Every row's next step ends the pod's term with no done for that frame: a stop, a kill or a
	// lost receive connection. Unless the stopping relay's settle acks the frame first, the
	// successor's restart at the ack floor recreates this consumer. The wait reads only what the
	// server holds, so the warm message's acknowledgement is waited for first.
	mpEventually(t, 10*time.Second, "the session's consumer to hold only the frame in hand unacknowledged", func() bool {
		return publisher.sessionAckPending(sessionID) == 1
	})
	awaitSessionConsumerStored(t, publisher.client.Conn, sessionID)
	return mpRelayRow{a: a, b: b, serving: serving, publisher: publisher, warm: warm, held: held, release: release}
}

// A frame the active pod's relay sent as its session-consumer link dropped reaches the session
// again as soon as the link is back, not half a minute later. The frame is at the session when
// the pod's session-consumer connection drops; the session answers it, but neither that reply
// nor the consumer's acknowledgement can reach the server, so the message stands unacked. The
// link comes back and the relay restarts at the ack floor at once (relayReconnected, the pull
// ending on its connection's event), so the session is given that one message a second time,
// under the same event id, and nothing else repeats.
//
// That repeat is what relaying a session's own consumer costs here. A frame's reply and the
// consumer's ack ride the one connection, so a drop loses both together and the relay has no
// second channel it could have recorded the delivery on, as a ledger on another connection would
// be. What this row holds is that one drop's cost: the frame the drop
// cut comes back once, under its own event id, and at once rather than after the pull's 30 s
// silence, and no other frame comes back with it. That is this drop's shape and not the general
// rule: every relay restart sends again every frame above the ack floor, and a frame that draws
// no reply inside the receipt wait is probed again and again, so a frame can come back more than
// once (README, "When a session can see a message twice").
func TestTwoPodsARelayedFrameTheLinksDroppedUnderIsRepeatedAtMostOnceWithItsId(t *testing.T) {
	// Not parallel: pod-a must renew the lease inside leaseTTL (5 s) across the drop to stay the
	// one relayer, and the frame's repeat must reach the session within 10 s of the healed link.
	uri := mpNATS(t)
	binary := cmdtest.Build(t, "envoy-listener")
	a := mpStartPodBehindLanes(t, binary, uri, "pod-a")
	mpWaitActive(t, a, 30*time.Second)
	b := mpStartPod(t, binary, uri, "pod-b")
	mpWaitStandby(t, b, 30*time.Second)
	serving := mpStartNATSSessions(t, uri)
	const sessionID = "ses_mp_relay_drop_once"
	a.registerNATS(t, serving, sessionID)
	publisher := mpConnectPublisher(t, uri)
	warm := publisher.mustPublish(t, sessionID)
	serving.awaitAll(t, []mpMessage{warm}, 20*time.Second)
	// A frame the session answered, and whose acknowledgement reached the server, in the moment
	// before the drop: the successor's restart at the ack floor passes over it, so the one
	// repeat this row allows is the frame whose reply the drop lost and no other.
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
	// The relay's restart at the ack floor after the drop below recreates this consumer.
	awaitSessionConsumerStored(t, publisher.client.Conn, sessionID)

	healSessions := a.lanes.drop(mpSessionConsumerConnection)
	t.Cleanup(healSessions)
	disconnected := func(name string) bool {
		return lineWith(a.Output.String(), "envoy nats disconnected", `name=`+name) != "" ||
			lineWith(a.Output.String(), "envoy nats disconnected", `name="`+name+`"`) != ""
	}
	mpEventually(t, 10*time.Second, a.instance+" to read its session-consumer connection dropped", func() bool {
		return disconnected(mpSessionConsumerConnection)
	})
	release()
	time.Sleep(200 * time.Millisecond) // the session answered; the reply and the ack are lost
	reconnects := strings.Count(a.Output.String(), "envoy nats reconnected name="+mpSessionConsumerConnection)
	healed := time.Now()
	healSessions()
	mpEventually(t, 10*time.Second, a.instance+"'s session-consumer connection to reconnect", func() bool {
		return strings.Count(a.Output.String(), "envoy nats reconnected name="+mpSessionConsumerConnection) > reconnects
	})

	after := publisher.mustPublish(t, sessionID)
	serving.awaitAll(t, []mpMessage{m, after}, 30*time.Second)
	time.Sleep(mpQuiet)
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
	// Not parallel: the session's done, sent 200 ms after the SIGTERM, must reach the stopping
	// relay inside relaySettleGrace (750 ms) of the term's end, or the successor sends the frame
	// again; and pod-b must be active within mpHardBound (15 s).
	const sessionID = "ses_mp_relay_term_end_once"
	row := mpStartRelayRow(t, sessionID, mpHoldGated, false)
	a, b, serving, publisher := row.a, row.b, row.serving, row.publisher
	warm, m, release := row.warm, row.held, row.release

	a.Terminate(t)
	// Inside relaySettleGrace of the term's end, which the stop reaches in milliseconds: the
	// stopped relay is still listening for this reply and acks the message on it.
	time.Sleep(200 * time.Millisecond)
	release()
	a.WaitExit(t, "SIGTERM")
	mpWaitActive(t, b, mpHardBound)

	after := publisher.mustPublish(t, sessionID)
	serving.awaitAll(t, []mpMessage{m, after}, 30*time.Second)
	time.Sleep(mpQuiet)
	serving.requireOnce(t, []mpMessage{warm, m, after})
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
	// Not parallel: the session's done, sent relaySettleGrace (750 ms) and 2 s after the SIGTERM,
	// must come after the stopping relay's settle bound, or no in-doubt line is written; and pod-b
	// must be active within mpHardBound (15 s).
	const sessionID = "ses_mp_relay_past_settle_once"
	row := mpStartRelayRow(t, sessionID, mpHoldGated, false)
	a, b, serving, publisher := row.a, row.b, row.serving, row.publisher
	warm, m, release := row.warm, row.held, row.release

	a.Terminate(t)
	time.Sleep(relaySettleGrace + 2*time.Second) // past the stopping relay's settle bound
	release()                                    // the session answers the frame nobody waits for
	a.WaitExit(t, "SIGTERM")
	mpWaitActive(t, b, mpHardBound)

	after := publisher.mustPublish(t, sessionID)
	serving.awaitAll(t, []mpMessage{m, after}, 30*time.Second)
	time.Sleep(mpQuiet)
	serving.requireOnce(t, []mpMessage{warm, after})
	serving.requireAtMostTwice(t, m, "the frame whose reply the settle bound cut off")
	serving.requireKnown(t, []mpMessage{warm, m, after})
	serving.requireOrder(t, []mpMessage{warm, m, after})
	if lineWith(a.Output.String(), `"msg":"`+relayFrameInDoubtLine+`"`, m.event) == "" {
		t.Fatalf("%s logged no in-doubt line naming %s, so the frame its settle bound cut was left unsaid", a.instance, m.event)
	}
}

// The hard take-over of the one delivery path that still runs through the listener: the relay
// over NATS. The active pod relays a frame to a session that never answers it - its `received`
// reply is still out - and the pod is SIGKILLed with that frame in flight. Nothing settled it:
// the killed pod wrote no ack, so the message stands unacked in the session's consumer, and the
// standby that takes the lease over restarts that consumer at its ack floor and sends it again.
// The session must have it within the 15 s a hard take-over is bounded at, every other message
// exactly once, and that one frame at most twice, under its own event id.
//
// The bound is the lease's, not the durable's. A session on its own consumer is relayed from
// the moment a term begins, so nothing of this delivery waits out the successor's settle hold:
// raising receiveConfig.settleCap by 30 s leaves the row passing (measured: the session had the
// frame 4.849 s after the kill either way). What the 15 s pays for is reading the dead holder's
// record unchanged for a full leaseTTL, taking it at the next leaseStandbyPoll, and restarting
// the session's consumer at its ack floor. Raise leaseTTL by 30 s and the row fails on the
// 15 s bound, which is what makes the bound the row's subject rather than a side effect of how
// fast the box is.
//
// settleCap keeps its own guard on the durable lane, where a take-over's delivery does wait for
// the hold: TestASettleHoldEndsAtItsCap (cmd/listener/receive_settle_test.go) pins the
// production cap at the durable's ack wait and a second, and holds a take-over's first delivery
// behind a cap of its own. Raise settleCap by 30 s and that row fails.
func TestTwoPodsSIGKILLWithAFrameUnansweredReachesTheSessionWithin15s(t *testing.T) {
	// Not parallel: the frame must reach its session within mpHardBound (15 s) of the kill.
	const sessionID = "ses_mp_kill_frame_once"
	row := mpStartRelayRow(t, sessionID, mpHoldNever, false)
	a, b, serving, publisher := row.a, row.b, row.serving, row.publisher
	warm, m := row.warm, row.held

	killed := a.kill(t)
	a.WaitExit(t, "SIGKILL")
	mpEventually(t, mpHardBound, b.instance+" to take the lease over", b.active)

	after := publisher.mustPublish(t, sessionID)
	serving.awaitAll(t, []mpMessage{m, after}, mpHardBound+15*time.Second)
	serving.requireWithin(t, []mpMessage{m}, mpHardBound, killed)
	time.Sleep(mpQuiet)
	serving.requireOnce(t, []mpMessage{warm, after})
	serving.requireAtMostTwice(t, m, "the frame in flight at the kill")
	serving.requireKnown(t, []mpMessage{warm, m, after})
	serving.requireOrder(t, []mpMessage{warm, m, after})
}

// A frame the session received but had not written when its relay's term ended is repeated at
// most once, under its own event id. The session answers the frame "received" at once - it has
// the frame - and "done" only once it has written it, here 2 s past the stopping relay's settle
// grace. The pod is stopped in between. "received" says the client decoded the frame, not that
// its host wrote it, so the stopping relay settles a frame on "done" alone (settleStoppedFrames
// waits for outstanding, which only done or nak clears): this one is left in doubt when the
// grace ends and the successor sends it once more. The session must take that frame at most
// twice and every other message exactly once, and be given no event id no message
// carried. The repeat costs the host nothing: the real client writes a redelivered copy once
// (packages/envoy-client/src/consumer-delivery.ts joins a copy of a frame it still holds and
// drops one it has written). The same holds when the term ends for a lost receive connection
// rather than a stop.
func TestTwoPodsARelayedFrameReceivedButNotDoneAtAStopIsRepeatedAtMostOnceWithItsId(t *testing.T) {
	// Not parallel: the session's done, sent relaySettleGrace (750 ms) and 2 s after the SIGTERM,
	// must come after the stopping relay's settle grace, and pod-b must be active within
	// mpHardBound (15 s).
	const sessionID = "ses_mp_relay_received_once"
	row := mpStartRelayRow(t, sessionID, mpHoldReceived, false)
	a, b, serving, publisher := row.a, row.b, row.serving, row.publisher
	warm, m, release := row.warm, row.held, row.release

	a.Terminate(t)
	time.Sleep(relaySettleGrace + 2*time.Second) // the session is still writing the frame it received
	release()
	a.WaitExit(t, "SIGTERM")
	mpWaitActive(t, b, mpHardBound)

	after := publisher.mustPublish(t, sessionID)
	serving.awaitAll(t, []mpMessage{m, after}, 30*time.Second)
	time.Sleep(mpQuiet)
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
// The session holds its "done" until the release is 600 ms old. The row's wait also reads whether
// the standby has taken the lease and whether its relay sent the frame again, but neither ends it
// early: the standby takes the lease within leaseStandbyPoll (500 ms) of the release, and the
// frame's handler holds the session's one subscription until the done goes out (mpHoldReceived),
// so a frame sent again is not counted before then. 600 ms is inside relaySettleGrace (750 ms) of
// the release, so the stopping relay acks the frame, and after the moment a successor that waited
// out no settle would have restarted the consumer at its ack floor, which sends the frame again
// at once. So with relayFormerSettle at zero the row fails at every run, the message taken twice,
// and with the wait it passes.
func TestTwoPodsARelayedFrameAnsweredInsideTheGraceOfAReceiveLostReleaseIsTakenOnce(t *testing.T) {
	// Not parallel: the session's done, 600 ms after pod-a's release, must come inside
	// relaySettleGrace (750 ms) of it, and pod-b must take the lease within mpHardBound (15 s).
	const sessionID = "ses_mp_relay_recvlost_grace_once"
	row := mpStartRelayRow(t, sessionID, mpHoldReceived, true)
	a, b, serving, publisher := row.a, row.b, row.serving, row.publisher
	warm, m, release := row.warm, row.held, row.release
	t.Cleanup(a.lanes.cut(mpReceiveConnection(a.instance)))
	var releasedLine string
	mpEventually(t, mpHardBound, a.instance+" to release the lease for its lost receive connection", func() bool {
		releasedLine = lineWith(a.Output.String(), `"msg":"listener lease released: the receive connection is down"`)
		return releasedLine != ""
	})
	released := mpLineTime(t, releasedLine)
	answerBy := released.Add(600 * time.Millisecond)
	// Wait out the 600 ms the session holds its done before it answers. Under mpHoldReceived the
	// frame's handler is blocked until the done goes out, so the frame's count never rises before
	// the release and cannot end this wait early; the wait is the fixed 600 ms. Whether the standby
	// took the lease and whether the frame reached the session again are read after it, for the log.
	for time.Now().Before(answerBy) {
		time.Sleep(5 * time.Millisecond)
	}
	took := lineWith(b.Output.String(), `"msg":"listener lease acquired"`) != ""
	answered := time.Now()
	release()
	t.Logf("the session answered done %s after %s's release (%s had taken the lease by then: %t; the frame had reached it again: %t)",
		answered.Sub(released), a.instance, b.instance, took, serving.counts()[m.event] > 0)
	mpEventually(t, mpHardBound, b.instance+" to take the lease over", b.active)

	after := publisher.mustPublish(t, sessionID)
	serving.awaitAll(t, []mpMessage{m, after}, 30*time.Second)
	time.Sleep(mpQuiet)
	serving.requireOnce(t, []mpMessage{warm, m, after})
	serving.requireOrder(t, []mpMessage{warm, m, after})
}

// mpLineTime is the time a pod's JSON log line carries, which the pod wrote it at.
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
// Giving the settled frames back as well fails it: the relay naks a message it has already
// acked, which nats.go refuses (`nats: message was already acknowledged`), so the run writes the
// WARN hand-over line naming that failure instead of the INFO one, and this row reads the level
// and the error rather than trusting a count. Measured in a scratch copy where
// settleStoppedFrames returns every frame it began with: `"level":"WARN" … "returned":0,"error":
// "bus: the relay of session ses_mp_relay_move_in_settle could not return 1 of the messages it
// held; the first failed with: nats: message was already acknowledged"`. That refusal is nats.go
// holding one message object, not the server: the architect's rule is that the relay must not
// try (the settle runs first, and only what it leaves unanswered goes back).
func TestTwoPodsASessionThatMovesInsideTheStoppingRelaysSettleTakesEveryFrameOnce(t *testing.T) {
	// Not parallel: the session must register through pod-b inside relaySettleGrace (750 ms) of
	// the SIGTERM, and pod-b must be active within mpHardBound (15 s).
	const sessionID = "ses_mp_relay_move_in_settle"
	row := mpStartRelayRow(t, sessionID, mpHoldReceived, false)
	a, b, serving, publisher := row.a, row.b, row.serving, row.publisher
	warm, m, release := row.warm, row.held, row.release

	stopped := time.Now()
	a.Terminate(t)
	// Inside relaySettleGrace of the term's end, which the stop reaches in milliseconds: the
	// session re-registers through the other pod while the stopping relay still waits for this
	// frame's done, and answers it there.
	b.registerNATS(t, serving, sessionID)
	moved := time.Since(stopped)
	release()
	t.Logf("the session moved to %s %s after the stop, and answered the frame there", b.instance, moved)
	a.WaitExit(t, "SIGTERM")
	mpWaitActive(t, b, mpHardBound)

	after := publisher.mustPublish(t, sessionID)
	serving.awaitAll(t, []mpMessage{m, after}, 30*time.Second)
	time.Sleep(mpQuiet)
	serving.requireOnce(t, []mpMessage{warm, after})
	serving.requireKnown(t, []mpMessage{warm, m, after})
	serving.requireOrder(t, []mpMessage{warm, m, after})

	handOver := lineWith(a.Output.String(), `"msg":"session relay stopped;`, `"session_id":"`+sessionID+`"`)
	if handOver == "" {
		t.Fatalf("%s wrote no hand-over line for %s, so what it gave the server back is unsaid", a.instance, sessionID)
	}
	if lineWith(a.Output.String(), `"msg":"`+relayFrameInDoubtLine+`"`, m.event) != "" {
		t.Logf("the grace ended with the frame's reply still out, so it went back with the rest: %s", handOver)
		serving.requireAtMostTwice(t, m, "the frame the settle grace left unanswered")
		return
	}
	t.Logf("the settle acked the frame inside its grace: %s", handOver)
	// The settle acked the frame, so neither half of the hand-over had anything to give back: a
	// second copy of it here, or a hand-over that failed, is a frame both acked and naked.
	serving.requireOnce(t, []mpMessage{m})
	if !strings.Contains(handOver, `"level":"INFO"`) || !strings.Contains(handOver, `"returned":0`) {
		t.Fatalf("%s acked %s inside its settle and still tried to give a message back: %s", a.instance, m.event, handOver)
	}
}
