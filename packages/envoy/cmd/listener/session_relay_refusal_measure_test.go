package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The lines a relay writes about how long a session's host could not take its frames: one for each
// stored message the session refused, once a later frame of it is taken or the relay loses the
// session (sessionRelays.refused), and one for each summary the session's client sends of a
// refusal episode it measured itself (parseRelayRefusalSummary).
const (
	refusedFrameEndLine = "session relay saw a refused frame end"
	refusalHeardLine    = "session relay heard how long the session's host could not take frames"
)

// newRefusalRig is a relay rig on a fake clock that only the row moves, so each refused_ms the
// relay logs is the time the row put between a refusal and its end. The relay asks the server to
// deliver a refused frame again a millisecond after its nak, on the server's own clock (nakDelay),
// so a copy waits on no rung of the production ladder, and the oldest frame the session has not
// answered pauses the relay once receipt has passed on the fake clock. Both are set before the
// receive term starts the first relay.
func newRefusalRig(t *testing.T, receipt time.Duration) (*relayRig, *clocktest.Fake) {
	t.Helper()
	rig, fake := newRefusalRigUnowned(t, receipt)
	rig.relays.setOwned(endlessTerm())
	return rig, fake
}

// newRefusalRigUnowned is newRefusalRig before the receive term, for a row that sets a seam first.
func newRefusalRigUnowned(t *testing.T, receipt time.Duration) (*relayRig, *clocktest.Fake) {
	t.Helper()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	fake := clocktest.New(time.Unix(0, 0))
	rig.relays.clock = fake
	rig.relays.nakDelay = time.Millisecond
	rig.relays.receiptWait = receipt
	holdRouteBounds(rig.deps)
	return rig, fake
}

// refuseOnce answers frame received and nak, as a host that cannot take it does, and returns the
// copy the server delivers again. The relay notes the refusal before it sends the nak
// (sessionRelays.onReply), and the server delivers the copy only after the nak, so the copy's
// arrival orders the row's next move of the clock after that note.
func refuseOnce(t *testing.T, standIn *sessionStandIn, frame relayedFrame) relayedFrame {
	t.Helper()
	return refuseOnceAs(t, standIn, frame, "")
}

// refuseOnceAs is refuseOnce with the class the client names right before its nak, as
// refused:<class>, when class is not empty.
func refuseOnceAs(t *testing.T, standIn *sessionStandIn, frame relayedFrame, class string) relayedFrame {
	t.Helper()
	standIn.reply(frame, relayReplyReceived)
	if class != "" {
		standIn.reply(frame, "refused:"+class)
	}
	standIn.reply(frame, relayReplyNak)
	again := standIn.receive(t, 1)[0]
	if again.seq != frame.seq || again.item.EventID != frame.item.EventID {
		t.Fatalf("the frame after the nak of %d:%s carries %d:%s, want the refused message again", frame.seq, frame.item.EventID, again.seq, again.item.EventID)
	}
	return again
}

// forwardCounts counts the answers a countingForwarder passed on.
type forwardCounts struct{ acks, naks, inProgress atomic.Int32 }

// countingForwarder counts each answer to a pulled message and passes it on to the real one.
type countingForwarder struct {
	bus.SessionAcker
	counts *forwardCounts
}

func (a countingForwarder) Ack() error {
	a.counts.acks.Add(1)
	return a.SessionAcker.Ack()
}

func (a countingForwarder) InProgress() error {
	a.counts.inProgress.Add(1)
	return a.SessionAcker.InProgress()
}

func (a countingForwarder) NakWithDelay(delay time.Duration) error {
	a.counts.naks.Add(1)
	return a.SessionAcker.NakWithDelay(delay)
}

// awaitLines waits for at least n records named name for sessionID, then for every line the relay
// writes off its reply callback to be written (sessionRelays.lines), and returns every record. A
// line onReply started before the one awaited is written by then, so a row that counts after it
// counts them all.
func awaitLines(t *testing.T, rig *relayRig, name, sessionID string, n int) []map[string]any {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d %q records naming session %s", n, name, sessionID), func() (int, bool) {
		lines := linesIn(rig.harness.logs.String(), name, map[string]any{"session_id": sessionID})
		return len(lines), len(lines) >= n
	})
	if !rig.relays.lines.wait(testwait.Context(t)) {
		t.Fatalf("the relay of session %s is still writing lines off its reply callback", sessionID)
	}
	return linesIn(rig.harness.logs.String(), name, map[string]any{"session_id": sessionID})
}

// requireRecord fails the test unless record holds each value of want as JSON decodes it: a string,
// or a float64 for a number.
func requireRecord(t *testing.T, record, want map[string]any) {
	t.Helper()
	for key, value := range want {
		if record[key] != value {
			t.Fatalf("the record %q has %s = %#v, want %#v:\n%v", record["msg"], key, record[key], value, record)
		}
	}
}

// startRefusalSession registers a session in consumer mode on rig, with a stand-in that answers
// nothing by itself, and returns them.
func startRefusalSession(t *testing.T, rig *relayRig, prefix string) (string, *sessionStandIn) {
	t.Helper()
	sessionID := prefix + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	return sessionID, standIn
}

// A stored message the session refused is logged once, when a later frame of it is taken: the line
// counts the naks it drew, the time from the first of them to the done on the relay's clock, and
// the delivery the session took. Each frame is answered within milliseconds, far inside the
// consumer's ack wait (bus.SessionConsumerAckWait, 60 s), so the server delivers the message again
// only for the naks, and the delivery count is theirs alone.
func TestARefusedFrameTakenOnALaterDeliveryIsLoggedOnceWithItsNaks(t *testing.T) {
	t.Parallel()
	for _, naks := range []int{1, 2} {
		t.Run(fmt.Sprintf("%d naks", naks), func(t *testing.T) {
			t.Parallel()
			rig, fake := newRefusalRig(t, time.Hour)
			sessionID, standIn := startRefusalSession(t, rig, "ses_refused_taken_")
			stored, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
			frame := standIn.receive(t, 1)[0]
			requireFrames(t, []relayedFrame{frame}, stored)
			const step = 700 * time.Millisecond
			for range naks {
				frame = refuseOnce(t, standIn, frame)
				fake.Advance(step)
			}
			standIn.reply(frame, relayReplyReceived)
			standIn.reply(frame, relayReplyDone)

			lines := awaitLines(t, rig, refusedFrameEndLine, sessionID, 1)
			if len(lines) != 1 {
				t.Fatalf("%d refused-frame lines name session %s, want 1:\n%v", len(lines), sessionID, lines)
			}
			requireRecord(t, lines[0], map[string]any{
				"relay_machine_id": rig.relays.machineID,
				"stream_seq":       float64(seq),
				"naks":             float64(naks),
				"refused_ms":       float64((time.Duration(naks) * step).Milliseconds()),
				"delivered":        float64(naks + 1),
				"end":              "done",
				"classes":          "",
			})
		})
	}
}

// A message the session took at its first delivery drew no refusal, so no refused-frame line names
// it. The marker is a message stored after it that the session refuses once and then takes: its
// line shows the relay writes such lines in this run, and the relay hears one connection's replies
// in the order they were sent (onReply), so by the marker's line the first message's done is heard.
func TestAFrameTakenAtItsFirstDeliveryWritesNoRefusedFrameLine(t *testing.T) {
	t.Parallel()
	rig, fake := newRefusalRig(t, time.Hour)
	sessionID, standIn := startRefusalSession(t, rig, "ses_refused_none_")
	taken, takenSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, taken)
	standIn.reply(frame, relayReplyReceived)
	standIn.reply(frame, relayReplyDone)

	marker, markerSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	refused := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{refused}, marker)
	refused = refuseOnce(t, standIn, refused)
	fake.Advance(300 * time.Millisecond)
	standIn.reply(refused, relayReplyDone)

	lines := awaitLines(t, rig, refusedFrameEndLine, sessionID, 1)
	if len(lines) != 1 || lines[0]["stream_seq"] != float64(markerSeq) {
		t.Fatalf("the refused-frame lines of session %s are %v, want the marker's alone (stream_seq %d): the message at %d was taken at its first delivery", sessionID, lines, markerSeq, takenSeq)
	}
}

// A refused message the session has not taken when its relay loses the session is logged then,
// naming the reason: here the machine's receive term ends, which cancels the run while it holds
// the message's next frame, so the run hands that frame over (handOver) and then writes the line.
// The line counts the time from the nak to the loss, and names the delivery the session refused.
func TestARefusedFrameWhoseSessionIsHandedOverIsLoggedWithTheReason(t *testing.T) {
	t.Parallel()
	rig, fake := newRefusalRig(t, time.Hour)
	sessionID, standIn := startRefusalSession(t, rig, "ses_refused_handover_")
	stored, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, stored)
	// The copy stays unanswered, so the run holds it when it loses the session.
	refuseOnce(t, standIn, frame)
	fake.Advance(1200 * time.Millisecond)
	rig.relays.setOwned(nil)

	lines := awaitLines(t, rig, refusedFrameEndLine, sessionID, 1)
	if len(lines) != 1 {
		t.Fatalf("%d refused-frame lines name session %s, want 1:\n%v", len(lines), sessionID, lines)
	}
	requireRecord(t, lines[0], map[string]any{
		"relay_machine_id": rig.relays.machineID,
		"stream_seq":       float64(seq),
		"naks":             float64(1),
		"refused_ms":       float64(1200),
		"delivered":        float64(1),
		"end":              "term_ended",
		"classes":          "",
	})
	// The run writes its hand-over line before it returns, and the refused-frame line as it returns.
	logs := rig.harness.logs.String()
	const whole = "session relay stopped; it gave the server back the messages it held, so they are delivered again at once rather than after the consumer's ack wait"
	const failed = "session relay stopped; it could not give the server back every message it held, and each one it did not is delivered again only after the consumer's ack wait"
	if handed := len(linesIn(logs, whole, map[string]any{"session_id": sessionID})) + len(linesIn(logs, failed, map[string]any{"session_id": sessionID})); handed != 1 {
		t.Fatalf("%d hand-over lines name session %s, want 1: the run held the refused message's copy:\n%s", handed, sessionID, logs)
	}
}

// A refused message whose session leaves the relay while the relay pauses is logged too, naming
// the reason: the paused run holds no pull and hands nothing over, and writes the line as it
// returns.
func TestARefusedFrameWhoseSessionGoesWhileItsRelayPausesIsLoggedWithTheReason(t *testing.T) {
	t.Parallel()
	rig, fake := newRefusalRig(t, relayReceiptWait)
	sessionID, standIn := startRefusalSession(t, rig, "ses_refused_paused_")
	stored, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, stored)
	// The copy stays unanswered, so its receipt wait passes once the clock moves past it.
	refuseOnce(t, standIn, frame)
	fake.Advance(relayReceiptWait + 500*time.Millisecond)
	const paused = "session relay paused: the session answered no frame within the receipt wait; it sends again after the pause backoff, or at once at a registration of the session, or at the edge a role claim, heard after the frame it paused on went out"
	awaitLines(t, rig, paused, sessionID, 1)
	rig.relays.setOwned(nil)

	lines := awaitLines(t, rig, refusedFrameEndLine, sessionID, 1)
	if len(lines) != 1 {
		t.Fatalf("%d refused-frame lines name session %s, want 1:\n%v", len(lines), sessionID, lines)
	}
	requireRecord(t, lines[0], map[string]any{
		"stream_seq": float64(seq),
		"naks":       float64(1),
		"refused_ms": float64((relayReceiptWait + 500*time.Millisecond).Milliseconds()),
		"delivered":  float64(1),
		"end":        "term_ended",
	})
	logs := rig.harness.logs.String()
	for _, line := range strings.Split(logs, "\n") {
		if strings.Contains(line, `"msg":"session relay stopped;`) && strings.Contains(line, sessionID) {
			t.Fatalf("the paused relay of session %s wrote a hand-over line, want none: it held no pull:\n%s", sessionID, line)
		}
	}
}

// A refused message of a session whose relay returned on its own, the session still this
// listener's, waits with the session: a run that ends for want of the session's consumer
// (restartFailed) ends nothing. Once the session leaves the relay, the loop that finds its run
// returned writes the line, naming the reason. This rig relays the one session, so the run has
// returned once no relay goroutine is left (sessionRelays.runs).
func TestARefusedFrameOfARelayThatEndedOnItsOwnIsLoggedWhenTheSessionLeaves(t *testing.T) {
	t.Parallel()
	rig, fake := newRefusalRig(t, time.Hour)
	sessionID, standIn := startRefusalSession(t, rig, "ses_refused_ended_")
	stored, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, stored)
	refuseOnce(t, standIn, frame)
	fake.Advance(900 * time.Millisecond)

	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("no consumer name for %s", sessionID)
	}
	if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, name); err != nil {
		t.Fatalf("delete the consumer of %s under its pull: %v", sessionID, err)
	}
	awaitLines(t, rig, "session relay pull ended; restarting at the ack floor", sessionID, 1)
	retry := fake.Now().Add(relayRetryFirst)
	fake.AwaitArmedAt(t, "the relay's retry after its pull ended", retry)
	fake.Set(retry)
	awaitLines(t, rig, "session relay paused: the session has no consumer; its next registration creates one", sessionID, 1)
	if !rig.relays.runs.wait(testwait.Context(t)) {
		t.Fatalf("the relay of session %s did not return once it found no consumer", sessionID)
	}
	if lines := linesIn(rig.harness.logs.String(), refusedFrameEndLine, map[string]any{"session_id": sessionID}); len(lines) != 0 {
		t.Fatalf("the relay of session %s wrote %v as it returned, the session still this listener's; want no line until the session leaves", sessionID, lines)
	}
	rig.relays.setOwned(nil)

	lines := awaitLines(t, rig, refusedFrameEndLine, sessionID, 1)
	if len(lines) != 1 {
		t.Fatalf("%d refused-frame lines name session %s, want 1:\n%v", len(lines), sessionID, lines)
	}
	requireRecord(t, lines[0], map[string]any{
		"stream_seq": float64(seq),
		"naks":       float64(1),
		"refused_ms": float64((900*time.Millisecond + relayRetryFirst).Milliseconds()),
		"delivered":  float64(1),
		"end":        "term_ended",
	})
}

// A restart at the ack floor drops the refused messages its consumer can no longer hand back, as it
// drops the passed ones (relayPassedSet.prune): those of another stream, and those at or below the
// floor, which the consumer holds acknowledged by a path this relay did not see. No answer of the
// session's would end them, and each would wait for the session to leave and then be logged with
// every second since its nak. The messages above the floor stay, adopted by the run that restarted
// (relayRefused.owner), and so does every other session's; a session left with none keeps no empty
// set.
func TestARestartAtTheAckFloorDropsTheRefusedMessagesItsConsumerNoLongerHolds(t *testing.T) {
	t.Parallel()
	refused := relayRefused{naks: 1, delivered: 1}
	m := &sessionRelays{refusals: map[string]map[relayRefusal]relayRefused{
		"ses_a": {
			{streamID: "stream-1", seq: 4}: refused,
			{streamID: "stream-1", seq: 5}: refused,
			{streamID: "stream-1", seq: 6}: refused,
			{streamID: "stream-0", seq: 9}: refused,
		},
		"ses_b": {{streamID: "stream-1", seq: 2}: refused},
		"ses_c": {{streamID: "stream-1", seq: 3}: refused},
	}}
	restarted := &relayRun{sessionID: "ses_a"}
	m.pruneRefusals(restarted, bus.SessionConsumerStart{StreamID: "stream-1", AckFloor: 5})
	m.pruneRefusals(&relayRun{sessionID: "ses_c"}, bus.SessionConsumerStart{StreamID: "stream-1", AckFloor: 3})

	if got, want := slices.Collect(maps.Keys(m.refusals["ses_a"])), []relayRefusal{{streamID: "stream-1", seq: 6}}; !slices.Equal(got, want) {
		t.Fatalf("session ses_a keeps refused messages %v, want %v", got, want)
	}
	if owner := m.refusals["ses_a"][relayRefusal{streamID: "stream-1", seq: 6}].owner; owner != restarted {
		t.Fatalf("the message ses_a keeps is owned by %p, want the run that restarted, %p", owner, restarted)
	}
	if got := len(m.refusals["ses_b"]); got != 1 {
		t.Fatalf("session ses_b, whose consumer no restart read, keeps %d refused messages, want 1", got)
	}
	if set, kept := m.refusals["ses_c"]; kept {
		t.Fatalf("session ses_c keeps the set %v, want none: its one refused message is at its floor", set)
	}
}

// A refused message the relay ends itself is logged at that moment, naming how: its next delivery
// is a role message whose role has moved to another session, which the relay copies to the role's
// kept lane and acknowledges (takeOverFrame), so no answer of the session's ends it, and the line
// says role_kept_lane. The relay's clock does not move between the nak and the copy, so the line
// counts no time. The session then leaves the relay, and the marker, a plain message it refused
// after, is the one line the loss writes: the role message's entry ended with its own line.
func TestARefusedMessageTheRelayCopiesToItsRolesKeptLaneIsLoggedThen(t *testing.T) {
	t.Parallel()
	rig, fake := newRefusalRig(t, time.Hour)
	sessionID, standIn := startRefusalSession(t, rig, "ses_refused_taken_over_")
	role := "refused-role-" + id.New()
	claimRoles(t, rig.relays.registry, sessionID, role)
	agent := contracts.LegacyAgentSubject(sessionID)
	roleMessage := listenerTestEnvelope(agent, "relay-test-"+id.New())
	roleMessage.Role = role
	ack, err := rig.harness.client.JS().Publish(agent, marshalListenerEnvelope(t, roleMessage))
	if err != nil {
		t.Fatalf("store the role message on %s: %v", agent, err)
	}
	frame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, roleMessage)
	// The role moves before the session refuses the message, so its next delivery is copied.
	claimRoles(t, rig.relays.registry, "ses_refused_role_holder_"+id.New(), role)
	standIn.reply(frame, relayReplyReceived)
	standIn.reply(frame, relayReplyNak)
	kept := awaitLines(t, rig, refusedFrameEndLine, sessionID, 1)
	if len(kept) != 1 {
		t.Fatalf("%d refused-frame lines name session %s once its role message was copied, want 1:\n%v", len(kept), sessionID, kept)
	}
	requireRecord(t, kept[0], map[string]any{
		"stream_seq": float64(ack.Sequence),
		"naks":       float64(1),
		"refused_ms": float64(0),
		"delivered":  float64(1),
		"end":        "role_kept_lane",
	})

	marker, markerSeq := rig.storeEvent(t, agent)
	refused := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{refused}, marker)
	refuseOnce(t, standIn, refused)
	fake.Advance(400 * time.Millisecond)
	rig.relays.setOwned(nil)

	lines := awaitLines(t, rig, refusedFrameEndLine, sessionID, 2)
	if len(lines) != 2 || lines[1]["stream_seq"] != float64(markerSeq) || lines[1]["end"] != "term_ended" {
		t.Fatalf("the refused-frame lines of session %s are %v, want the role message's and then the marker's at the loss (stream_seq %d)", sessionID, lines, markerSeq)
	}
}

// failingAcker is the acker of a message whose acknowledgement does not reach the server.
type failingAcker struct{ countingAcker }

func (a *failingAcker) Ack() error {
	a.acks.Add(1)
	return errors.New("the row refuses the acknowledgement")
}

// A refused message the edge withholds on a later delivery, and acknowledges undelivered
// (acknowledgeWithheld), is logged then, naming edge_withheld, with the time since its first nak:
// no answer of the session's ends it. An acknowledgement that fails leaves the entry and writes no
// line, since the consumer delivers the message again.
func TestARefusedMessageTheEdgeWithholdsAndAcknowledgesIsLoggedThen(t *testing.T) {
	t.Parallel()
	const sessionID, streamID = "ses_refused_withheld", "stream-1"
	fake := clocktest.New(time.Unix(0, 0))
	m, logs := newUnitRelays(fake)
	m.repositories = &edgeRepositories{withheld: newEdgeWithheldCounter(metrics.New())}
	refused := relayRefused{firstNak: fake.Now(), lastActive: fake.Now(), naks: 1, delivered: 2}
	m.refusals = map[string]map[relayRefusal]relayRefused{sessionID: {
		{streamID: streamID, seq: 7}: refused,
		{streamID: streamID, seq: 8}: refused,
	}}
	fake.Advance(250 * time.Millisecond)
	agent := contracts.LegacyAgentSubject(sessionID)
	acked := &countingAcker{}
	m.acknowledgeWithheld(sessionID, streamID, bus.SessionMessage{SessionAcker: acked, Subject: agent, StreamSeq: 7}, "not_in_project")
	refusedAck := &failingAcker{}
	m.acknowledgeWithheld(sessionID, streamID, bus.SessionMessage{SessionAcker: refusedAck, Subject: agent, StreamSeq: 8}, "not_in_project")

	if acked.acks.Load() != 1 || refusedAck.acks.Load() != 1 {
		t.Fatalf("the withheld messages were acknowledged %d and %d times, want once each", acked.acks.Load(), refusedAck.acks.Load())
	}
	if got, want := slices.Collect(maps.Keys(m.refusals[sessionID])), []relayRefusal{{streamID: streamID, seq: 8}}; !slices.Equal(got, want) {
		t.Fatalf("session %s keeps refused messages %v, want %v: the message at 7 was acknowledged, the one at 8 was not", sessionID, got, want)
	}
	lines := linesIn(logs.String(), refusedFrameEndLine, nil)
	if len(lines) != 1 {
		t.Fatalf("%d refused-frame lines, want 1, the acknowledged message's:\n%v", len(lines), lines)
	}
	requireRecord(t, lines[0], map[string]any{"stream_seq": float64(7), "naks": float64(1), "refused_ms": float64(250), "delivered": float64(2), "end": "edge_withheld"})
}

// A new epoch is no end of a refused message: the run it replaces hands the message back, and the
// session's next run delivers it to the same session again. The relay writes one line, at the done
// after the epoch, counting the naks on both sides of it and the time from the first, and naming
// the class the client sent before each nak, as a process that refused at its shutdown and whose
// successor takes the message does. The delivery count is the one the taken frame carries, since
// the next run recreates the consumer at its floor.
func TestARefusedMessageKeepsItsRefusalsAcrossANewEpoch(t *testing.T) {
	t.Parallel()
	rig, fake := newRefusalRig(t, time.Hour)
	sessionID, standIn := startRefusalSession(t, rig, "ses_refused_epoch_")
	stored, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, stored)
	refuseOnceAs(t, standIn, frame, "shutdown")
	fake.Advance(500 * time.Millisecond)

	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	awaitLines(t, rig, "session relay stopped; it gave the server back the messages it held, so they are delivered again at once rather than after the consumer's ack wait", sessionID, 1)
	again := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{again}, stored)
	taken := refuseOnceAs(t, standIn, again, "busy")
	fake.Advance(500 * time.Millisecond)
	standIn.reply(taken, relayReplyReceived)
	standIn.reply(taken, relayReplyDone)

	lines := awaitLines(t, rig, refusedFrameEndLine, sessionID, 1)
	if len(lines) != 1 {
		t.Fatalf("%d refused-frame lines name session %s, want 1, at the done after the new epoch:\n%v", len(lines), sessionID, lines)
	}
	delivered, err := strconv.ParseUint(taken.msg.Header.Get(relayHeaderDelivered), 10, 64)
	if err != nil {
		t.Fatalf("the taken frame carries %s %q: %v", relayHeaderDelivered, taken.msg.Header.Get(relayHeaderDelivered), err)
	}
	requireRecord(t, lines[0], map[string]any{
		"stream_seq": float64(seq),
		"naks":       float64(2),
		"refused_ms": float64(1000),
		"delivered":  float64(delivered),
		"end":        "done",
		"classes":    "busy+shutdown",
	})
}

// A refusal summary the session's client sends on a frame the relay awaits is logged once, with
// every field it carries, and leaves the frame as it was: still awaited and unanswered, and its
// message neither acknowledged, nor given back, nor its ack wait started again. The done the client
// sends after it then acknowledges the message once and ends the frame.
func TestARefusalSummaryOnAFrameTheRelayAwaitsIsLoggedWithEveryField(t *testing.T) {
	t.Parallel()
	rig, _ := newRefusalRig(t, time.Hour)
	sessionID, standIn := startRefusalSession(t, rig, "ses_refusal_heard_")
	stored, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, stored)
	counts := &forwardCounts{}
	withHeldRelayFrame(t, rig, frame, func(held *relayFrame) {
		held.acker = countingForwarder{SessionAcker: held.acker, counts: counts}
	})

	standIn.reply(frame, "refusal:taken:4200:3900:3:busy+switch+other")

	lines := awaitLines(t, rig, refusalHeardLine, sessionID, 1)
	if len(lines) != 1 {
		t.Fatalf("%d summary lines name session %s, want 1:\n%v", len(lines), sessionID, lines)
	}
	requireRecord(t, lines[0], map[string]any{
		"relay_machine_id": rig.relays.machineID,
		"end":              "taken",
		"refused_ms":       float64(4200),
		"last_refusal_ms":  float64(3900),
		"refusals":         float64(3),
		"classes":          "busy+switch+other",
	})
	withHeldRelayFrame(t, rig, frame, func(held *relayFrame) {
		if held.answered {
			t.Fatalf("the frame at %d reads answered after a refusal summary, want it as it was", frame.seq)
		}
	})
	if acks, naks, inProgress := counts.acks.Load(), counts.naks.Load(), counts.inProgress.Load(); acks+naks+inProgress != 0 {
		t.Fatalf("after a refusal summary the relay answered the consumer %d acks, %d naks and %d in-progress, want none", acks, naks, inProgress)
	}

	standIn.reply(frame, relayReplyDone)
	token := frame.msg.Reply[strings.LastIndexByte(frame.msg.Reply, '.')+1:]
	testwait.Until(t, "the done after the summary to acknowledge the message and end the frame", func() (string, bool) {
		rig.relays.framesMu.Lock()
		_, held := rig.relays.frames[token]
		rig.relays.framesMu.Unlock()
		return fmt.Sprintf("frame held %t, %d acks", held, counts.acks.Load()), !held && counts.acks.Load() == 1
	})
	if naks, inProgress := counts.naks.Load(), counts.inProgress.Load(); naks+inProgress != 0 || counts.acks.Load() != 1 {
		t.Fatalf("the done answered the consumer %d acks, %d naks and %d in-progress, want 1 ack alone", counts.acks.Load(), naks, inProgress)
	}
}

// A summary the relay cannot tie to a frame it awaits for the session the reply subject names is
// passed over without a line, and so is one that does not parse and a second summary of one frame.
// A reply subject naming another session than the frame's goes through the check every reply gets
// and is refused with its WARN. The marker is a valid summary sent last, on a second frame: the
// relay hears one connection's replies in the order they were sent (onReply), so by the marker's
// line every summary before it has been heard, and the row's one session has exactly two lines.
func TestARefusalSummaryTheRelayCannotTieToOneAwaitedFrameWritesNoLine(t *testing.T) {
	t.Parallel()
	rig, _ := newRefusalRig(t, time.Hour)
	sessionID, standIn := startRefusalSession(t, rig, "ses_refusal_refused_")
	first, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	second, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frames := standIn.receive(t, 2)
	requireFrames(t, frames, first, second)
	held, marker := frames[0], frames[1]

	standIn.reply(held, "refusal:taken:100:100:1:busy")
	awaitLines(t, rig, refusalHeardLine, sessionID, 1)

	publish := func(subject, body string) {
		t.Helper()
		if err := standIn.conn.Publish(subject, []byte(body)); err != nil {
			t.Fatalf("publish %q on %s: %v", body, subject, err)
		}
	}
	prefix := held.listener() + "."
	token := held.msg.Reply[strings.LastIndexByte(held.msg.Reply, '.')+1:]
	otherSession := "ses_refusal_other_" + id.New()
	const another = "refusal:closed:400:400:1:other"
	publish(held.msg.Reply, "refusal:closed:200:200:1:switch")
	publish(prefix+sessionID+"."+strings.Repeat("A", len(token)), "refusal:closed:300:300:1:shutdown")
	publish(prefix+otherSession+"."+token, another)
	for _, malformed := range []string{
		"refusal:taken:500:600:1:busy",
		"refusal:taken:500:500:0:busy",
		"refusal:taken:500:500:1:switch+busy",
		"refusal:later:500:500:1:busy",
		"refusal:taken:500:500:1:busy\n",
		"refusal:taken:500:500:1:busy:more",
	} {
		publish(marker.msg.Reply, malformed)
	}
	if err := standIn.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the summaries: %v", err)
	}
	const markerSummary = "refusal:taken:777:333:2:claim_release+other"
	standIn.reply(marker, markerSummary)

	awaitLines(t, rig, refusalHeardLine, sessionID, 2)
	logs := rig.harness.logs.String()
	lines := linesIn(logs, refusalHeardLine, nil)
	var heard []any
	for _, line := range lines {
		heard = append(heard, line["refused_ms"])
	}
	if !slices.Equal(heard, []any{float64(100), float64(777)}) {
		t.Fatalf("the relay logged summaries with refused_ms %v, want [100 777]: the first summary of the held frame and the marker alone:\n%v", heard, lines)
	}
	requireRecord(t, lines[1], map[string]any{
		"session_id":       sessionID,
		"relay_machine_id": rig.relays.machineID,
		"end":              "taken",
		"refused_ms":       float64(777),
		"last_refusal_ms":  float64(333),
		"refusals":         float64(2),
		"classes":          "claim_release+other",
	})
	warned := linesIn(logs, "session relay refused a reply naming another session than the one its frame was sent to; the frame is unchanged",
		map[string]any{"session_id": sessionID, "reply_session_id": otherSession})
	if len(warned) != 1 || warned[0]["reply"] != another {
		t.Fatalf("the summary naming session %s on a frame of %s was refused in %v, want one WARN naming it", otherSession, sessionID, warned)
	}
}

// A relay socket forwards a refusal summary or a refusal's class that parses, as the owning relay
// reads it (onReply), and refuses one that does not, as it refuses every body that is no receipt:
// the socket publishes nothing for its client but receipts, and a summary that parses is at most
// 128 bytes.
func TestARelaySocketForwardsARefusalSummaryOnlyWhenItParses(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		relayReplyDone,
		"refusal:taken:0:0:1:busy",
		"refusal:taken:3500:1200:4:switch+other",
		"refusal:closed:9999999999:9999999999:9999999999:busy+switch+shutdown+claim_release+startup_deferral+other",
		"refusal:closed:0000000012:0000000003:2:startup_deferral",
		"refusal:undeliverable:30000:29000:5:busy+startup_deferral",
		"undeliverable",
		"refused:busy",
		"refused:switch",
		"refused:shutdown",
		"refused:claim_release",
		"refused:startup_deferral",
		"refused:other",
	} {
		if !relayReceiptBody([]byte(body)) {
			t.Errorf("the relay socket refuses %q, want it forwarded", body)
		}
	}
	for _, body := range []string{
		"",
		"refusal:",
		"refusal:taken:1:1:1",
		"refusal:taken:1:1:1:",
		"refusal:taken:1:2:1:busy",
		"refusal:taken:1:1:0:busy",
		"refusal:taken:12345678901:1:1:busy",
		"refusal:taken:1:1:12345678901:busy",
		"refusal:taken:+1:1:1:busy",
		"refusal:taken::1:1:busy",
		"refusal:taken:1:1:1:busy+busy",
		"refusal:taken:1:1:1:other+busy",
		"refusal:taken:1:1:1:busy+",
		"refusal:taken:1:1:1:+busy",
		"refusal:taken:1:1:1:idle",
		"refusal:done:1:1:1:busy",
		"refusal:undelivered:1:1:1:busy",
		"refusal:Undeliverable:1:1:1:busy",
		"undeliverable:",
		"undelivered",
		"refusal:taken:1:1:1:busy:x",
		"refusal:taken:1:1:1:busy ",
		" refusal:taken:1:1:1:busy",
		"refusal: taken:1:1:1:busy",
		"REFUSAL:taken:1:1:1:busy",
		"refusal:taken:1:1:1:busy" + strings.Repeat("+other", 20),
		"refused:",
		"refused:idle",
		"refused:Busy",
		"refused:busy ",
		" refused:busy",
		"refused:busy\n",
		"refused:busy+switch",
		"refused:busy:",
		"refused: busy",
		"REFUSED:busy",
		"refused",
		"refusedbusy",
	} {
		if relayReceiptBody([]byte(body)) {
			t.Errorf("the relay socket forwards %q, want it refused", body)
		}
	}
}

// heldUnitFrame puts a frame of run, carrying the stored message at seq on streamID, among the frames
// m awaits under token, as publishFrame does, and answers its acker, which counts what it is told.
func heldUnitFrame(m *sessionRelays, run *relayRun, token, streamID string, seq, delivered uint64) *countingAcker {
	acker := &countingAcker{}
	frame := &relayFrame{run: run, acker: acker, sentAt: m.clk().Now(), delivered: delivered, streamID: streamID, streamSeq: seq}
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if run.outstanding == nil {
		run.outstanding = map[string]*relayFrame{}
	}
	run.outstanding[token] = frame
	m.frames[token] = frame
	return acker
}

// replyUnit sends body as sessionID's reply on token straight to m's reply callback.
func replyUnit(m *sessionRelays, sessionID, token, body string) {
	m.onReply(&natsgo.Msg{Subject: m.replyPrefix + sessionID + "." + token, Data: []byte(body)})
}

// newUnitRelays is a relay set with no NATS behind it, on clk, whose lines go to the buffer it
// answers, for rows that drive onReply and the settles directly (unitRelayConfig). It serves a term
// no lease bounds, so it passes every reply on to the frame's acker.
func newUnitRelays(clk clock.Clock) (*sessionRelays, *logtest.Buffer) {
	logs := &logtest.Buffer{}
	return &sessionRelays{
		replyPrefix: "relay.reply.", frames: map[string]*relayFrame{}, logger: logging.NewWithWriter("test", logs), clock: clk,
		cfg: unitRelayConfig(), term: endlessTerm(),
	}, logs
}

// unitRelayConfig is the delivery configuration of a relay set a row builds itself: an in-process
// refusal ledger, an edge listener's, which every refusal and every end the row drives writes.
func unitRelayConfig() listenerDeliveryHandlerConfig {
	return listenerDeliveryHandlerConfig{refusals: dedupe.NewMemoryRefusals(refusalsMaxAge, time.Now)}
}

// A refused:<class> reply on a frame the relay awaits for the session its subject names records the
// class on the frame's stored message, and moves nothing of the frame: still awaited, unanswered,
// its message neither acknowledged, nor given back, nor its ack wait started again. The entry is
// made at the class if none stands, and the nak that follows sets the first nak's time to its own.
// A class on a token no frame holds, on a subject naming another session, or that does not parse,
// records nothing.
func TestARefusedClassReplyMarksItsMessageAndLeavesItsFrame(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Unix(0, 0))
	m, _ := newUnitRelays(fake)
	const sessionID, token = "ses_refused_class", "TOKENOFTHECLASSFRAME00000001"
	run := &relayRun{sessionID: sessionID}
	acker := heldUnitFrame(m, run, token, "stream-1", 7, 1)
	key := relayRefusal{streamID: "stream-1", seq: 7}

	replyUnit(m, sessionID, token, "refused:shutdown")
	replyUnit(m, sessionID, "TOKENNOFRAMEHOLDS00000000001", "refused:busy")
	replyUnit(m, "ses_someone_else", token, "refused:busy")
	replyUnit(m, sessionID, token, "refused:idle")
	replyUnit(m, sessionID, token, "refused:busy ")

	m.framesMu.Lock()
	frame, held := m.frames[token]
	refused, noted := m.refusals[sessionID][key]
	m.framesMu.Unlock()
	if !held || frame.answered {
		t.Fatalf("after its class the frame is held %t, answered %t; want it held and unanswered", held, held && frame.answered)
	}
	if acks, naks, inProgress := acker.acks.Load(), acker.naks.Load(), acker.inProgress.Load(); acks+naks+inProgress != 0 {
		t.Fatalf("a class answered the consumer %d acks, %d naks and %d in-progress, want none", acks, naks, inProgress)
	}
	if !noted || relayRefusalClassNames(refused.classes) != "shutdown" || refused.naks != 0 || refused.owner != run {
		t.Fatalf("the message at 7 holds %+v (noted %t), want an entry of run's with class shutdown alone and no nak", refused, noted)
	}

	fake.Advance(250 * time.Millisecond)
	replyUnit(m, sessionID, token, relayReplyNak)
	m.framesMu.Lock()
	refused = m.refusals[sessionID][key]
	m.framesMu.Unlock()
	if !refused.firstNak.Equal(fake.Now()) || refused.naks != 1 || relayRefusalClassNames(refused.classes) != "shutdown" {
		t.Fatalf("after the nak the message at 7 holds %+v, want its first nak at the nak's time %v, one nak and class shutdown", refused, fake.Now())
	}
}

// A session's refused messages are capped at what its consumer can hold delivered and unacked
// (bus.SessionConsumerMaxAckPending): a refusal of a further message, by a nak or by its class,
// drops the entry whose last refusal is the oldest, and the reply that noted it writes that
// entry's line with end evicted (TestARefusalPastTheCapLogsTheMessageItEvicts). A refusal still
// going is refused again at every delivery, so the message refused first and naked again since
// stays, the longest refusal the relay measures, and a stale one goes. A refusal of a message
// already held drops nothing.
func TestASessionsRefusedMessagesAreCappedAtItsConsumersPendingBound(t *testing.T) {
	t.Parallel()
	m := &sessionRelays{}
	run := &relayRun{sessionID: "ses_refused_cap"}
	frame := func(seq uint64) *relayFrame {
		return &relayFrame{run: run, streamID: "stream-1", streamSeq: seq, delivered: 1}
	}
	at := func(n int) time.Time { return time.Unix(0, 0).Add(time.Duration(n) * time.Millisecond) }
	m.framesMu.Lock()
	for seq := uint64(1); seq <= bus.SessionConsumerMaxAckPending; seq++ {
		m.noteRefusalLocked(frame(seq), at(int(seq)), at(int(seq)))
	}
	// The first message is refused again, as a live refusal is at each delivery; the second and
	// third are not, so their last refusals are the oldest.
	m.noteRefusalLocked(frame(1), at(2000), at(2000))
	m.noteRefusalLocked(frame(5000), at(3000), at(3000))
	m.noteRefusalClassLocked(frame(6000), 0, at(3001), at(3001))
	refusals := maps.Clone(m.refusals[run.sessionID])
	m.framesMu.Unlock()

	if len(refusals) != bus.SessionConsumerMaxAckPending {
		t.Fatalf("the session holds %d refused messages, want the cap %d", len(refusals), bus.SessionConsumerMaxAckPending)
	}
	for seq, want := range map[uint64]bool{1: true, 2: false, 3: false, 4: true, 5000: true, 6000: true} {
		if _, held := refusals[relayRefusal{streamID: "stream-1", seq: seq}]; held != want {
			t.Errorf("the refused message at %d is held %t, want %t", seq, held, want)
		}
	}
	if got := refusals[relayRefusal{streamID: "stream-1", seq: 1}]; got.naks != 2 || !got.firstNak.Equal(at(1)) {
		t.Errorf("the message at 1 holds %+v, want 2 naks and its first nak kept at %v", got, at(1))
	}
}

// A late reply on an old run's frame, a nak or a class the old run's frame drew after its
// replacement adopted the session's refused messages (pruneRefusals), leaves the message with the
// replacement: an entry moves only to a run at least as new as its owner (relayRun.startID). So the
// old run's settle ends nothing, and the replacement logs the message, counting the late nak and
// the late class.
func TestALateReplyOfAnOldRunLeavesTheRefusedMessageWithItsReplacement(t *testing.T) {
	t.Parallel()
	m, logs := newUnitRelays(clocktest.New(time.Unix(0, 0)))
	const sessionID = "ses_refused_late_reply"
	old, replacement := &relayRun{sessionID: sessionID, startID: 1}, &relayRun{sessionID: sessionID, startID: 2}
	heldUnitFrame(m, old, "TOKENOFTHEOLDRUNSFRAME000010", "stream-1", 10, 1)
	heldUnitFrame(m, old, "TOKENOFTHEOLDRUNSFRAMELATE10", "stream-1", 10, 1)
	heldUnitFrame(m, old, "TOKENOFTHEOLDRUNSFRAMELATE11", "stream-1", 11, 1)
	replyUnit(m, sessionID, "TOKENOFTHEOLDRUNSFRAME000010", relayReplyNak)
	m.pruneRefusals(replacement, bus.SessionConsumerStart{StreamID: "stream-1"})
	heldUnitFrame(m, replacement, "TOKENOFTHENEWRUNSFRAME000011", "stream-1", 11, 1)
	replyUnit(m, sessionID, "TOKENOFTHENEWRUNSFRAME000011", relayReplyNak)

	replyUnit(m, sessionID, "TOKENOFTHEOLDRUNSFRAMELATE10", relayReplyNak)
	replyUnit(m, sessionID, "TOKENOFTHEOLDRUNSFRAMELATE11", "refused:busy")
	m.framesMu.Lock()
	owners := map[uint64]*relayRun{10: m.refusals[sessionID][relayRefusal{streamID: "stream-1", seq: 10}].owner, 11: m.refusals[sessionID][relayRefusal{streamID: "stream-1", seq: 11}].owner}
	m.framesMu.Unlock()
	if owners[10] != replacement || owners[11] != replacement {
		t.Fatalf("after the old run's late replies the messages at 10 and 11 are owned by %p and %p, want the replacement %p", owners[10], owners[11], replacement)
	}
	gone, cancel := context.WithCancelCause(context.Background())
	cancel(relayCancelNotOurs)
	m.settleRefusals(gone, old, false, relayCancelUnknown)
	if lines := linesIn(logs.String(), refusedFrameEndLine, nil); len(lines) != 0 {
		t.Fatalf("the old run's settle wrote %v, want nothing: its replacement owns the session's refused messages", lines)
	}
	lost, cancelLost := context.WithCancelCause(context.Background())
	cancelLost(relayCancelTermEnded)
	m.settleRefusals(lost, replacement, false, relayCancelUnknown)
	lines := linesIn(logs.String(), refusedFrameEndLine, nil)
	if len(lines) != 2 {
		t.Fatalf("%d refused-frame lines, want 2, the replacement's:\n%v", len(lines), lines)
	}
	requireRecord(t, lines[0], map[string]any{"stream_seq": float64(10), "naks": float64(2), "end": "term_ended"})
	requireRecord(t, lines[1], map[string]any{"stream_seq": float64(11), "naks": float64(1), "classes": "busy", "end": "term_ended"})
}

// A refusal's class with no nak after it is a refusal of its message all the same: a client that
// holds a refused frame and gives it to its host again sends the class and no nak. Its entry ends
// with one line counting it among the refusals, at a done and at the session leaving; a message
// given a class and a nak counts both.
func TestARefusedClassWithNoNakIsARefusalOfItsMessage(t *testing.T) {
	t.Parallel()
	m, logs := newUnitRelays(clocktest.New(time.Unix(0, 0)))
	const sessionID = "ses_refused_class_alone"
	run := &relayRun{sessionID: sessionID, startID: 1}
	heldUnitFrame(m, run, "TOKENOFTHECLASSTAKEN00000007", "stream-1", 7, 1)
	heldUnitFrame(m, run, "TOKENOFTHECLASSLEFT000000008", "stream-1", 8, 1)
	heldUnitFrame(m, run, "TOKENOFTHECLASSNAKED00000009", "stream-1", 9, 1)
	heldUnitFrame(m, run, "TOKENOFTHECLASSNAKEDTAKEN009", "stream-1", 9, 2)
	replyUnit(m, sessionID, "TOKENOFTHECLASSTAKEN00000007", "refused:shutdown")
	replyUnit(m, sessionID, "TOKENOFTHECLASSTAKEN00000007", relayReplyDone)
	replyUnit(m, sessionID, "TOKENOFTHECLASSLEFT000000008", "refused:switch")
	replyUnit(m, sessionID, "TOKENOFTHECLASSNAKED00000009", "refused:busy")
	replyUnit(m, sessionID, "TOKENOFTHECLASSNAKED00000009", relayReplyNak)
	replyUnit(m, sessionID, "TOKENOFTHECLASSNAKEDTAKEN009", relayReplyDone)
	gone, cancel := context.WithCancelCause(context.Background())
	cancel(relayCancelSessionGone)
	m.settleRefusals(gone, run, false, relayCancelUnknown)
	if !m.lines.wait(testwait.Context(t)) {
		t.Fatal("the relay is still writing its lines off the reply callback")
	}

	lines := linesIn(logs.String(), refusedFrameEndLine, nil)
	if len(lines) != 3 {
		t.Fatalf("%d refused-frame lines, want 3, one for each refused message:\n%v", len(lines), lines)
	}
	want := map[float64]map[string]any{
		7: {"naks": float64(0), "refusals": float64(1), "classes": "shutdown", "end": "done"},
		8: {"naks": float64(0), "refusals": float64(1), "classes": "switch", "end": "session_gone"},
		9: {"naks": float64(1), "refusals": float64(1), "classes": "busy", "end": "done"},
	}
	for _, line := range lines {
		seq, _ := line["stream_seq"].(float64)
		fields, ok := want[seq]
		if !ok {
			t.Fatalf("a refused-frame line names stream_seq %v, want 7, 8 or 9 once each:\n%v", line["stream_seq"], line)
		}
		requireRecord(t, line, fields)
		delete(want, seq)
	}
	m.framesMu.Lock()
	left := len(m.refusals[sessionID])
	m.framesMu.Unlock()
	if left != 0 {
		t.Fatalf("the session keeps %d refused messages after its done and its settle, want none", left)
	}
}

// A message the client refused with a class and no nak, and then gave up on past its bound, ends at
// the undeliverable with one line: one refusal, no nak, end undeliverable. The done the client sends
// after the undeliverable finds no frame and writes nothing more, and the message is acked once. The
// client's summary of the episode, whose end is undeliverable too, is logged as every summary is.
func TestARefusedClassThenUndeliverableWritesOneLine(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Unix(0, 0))
	m, logs := newUnitRelays(fake)
	const sessionID, token = "ses_refused_undeliverable", "TOKENOFTHEUNDELIVERABLE00007"
	run := &relayRun{sessionID: sessionID, startID: 1}
	acker := heldUnitFrame(m, run, token, "stream-1", 7, 1)
	replyUnit(m, sessionID, token, relayReplyReceived)
	replyUnit(m, sessionID, token, "refused:busy")
	fake.Advance(30 * time.Second)
	replyUnit(m, sessionID, token, "refusal:undeliverable:30000:30000:1:busy")
	replyUnit(m, sessionID, token, "undeliverable")
	replyUnit(m, sessionID, token, relayReplyDone)
	testwait.Until(t, "the undeliverable message to be acked", func() (int32, bool) {
		return acker.acks.Load(), acker.acks.Load() > 0
	})
	if !m.lines.wait(testwait.Context(t)) {
		t.Fatal("the relay is still writing its lines off the reply callback")
	}

	lines := linesIn(logs.String(), refusedFrameEndLine, nil)
	if len(lines) != 1 {
		t.Fatalf("%d refused-frame lines, want 1:\n%v", len(lines), lines)
	}
	requireRecord(t, lines[0], map[string]any{"stream_seq": float64(7), "naks": float64(0), "refusals": float64(1), "classes": "busy", "refused_ms": float64(30000), "end": "undeliverable"})
	summaries := linesIn(logs.String(), refusalHeardLine, nil)
	if len(summaries) != 1 {
		t.Fatalf("%d summary lines, want 1:\n%v", len(summaries), summaries)
	}
	requireRecord(t, summaries[0], map[string]any{"end": "undeliverable", "refused_ms": float64(30000), "refusals": float64(1), "classes": "busy"})
	if acks, naks := acker.acks.Load(), acker.naks.Load(); acks != 1 || naks != 0 {
		t.Fatalf("the message was acked %d times and naked %d times, want one ack", acks, naks)
	}
}

// A run's settle ends only the refused messages it owns, or that a run which has returned owns: a
// replacement run adopts the session's refused messages as it restarts the consumer
// (pruneRefusals), and a nak takes the entry over for the run of the frame naked. So an old run that
// settles after its replacement restarted ends nothing of the session's, and the messages are logged
// by the replacement: the one it took at its done, the other as it settles itself. A run whose
// restart never adopted the entries ends, as it settles, those a returned run left.
func TestAnOldRunsSettleLeavesTheRefusedMessagesItsReplacementOwns(t *testing.T) {
	t.Parallel()
	t.Run("an old run that settles after its replacement restarted", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Unix(0, 0))
		m, logs := newUnitRelays(fake)
		const sessionID = "ses_refused_owner"
		old, replacement := &relayRun{sessionID: sessionID, startID: 1}, &relayRun{sessionID: sessionID, startID: 2}
		heldUnitFrame(m, old, "TOKENOFTHEOLDRUNSFRAME000010", "stream-1", 10, 1)
		heldUnitFrame(m, old, "TOKENOFTHEOLDRUNSFRAME000011", "stream-1", 11, 1)
		replyUnit(m, sessionID, "TOKENOFTHEOLDRUNSFRAME000010", relayReplyNak)
		replyUnit(m, sessionID, "TOKENOFTHEOLDRUNSFRAME000011", relayReplyNak)

		m.pruneRefusals(replacement, bus.SessionConsumerStart{StreamID: "stream-1"})
		fake.Advance(time.Second)
		heldUnitFrame(m, replacement, "TOKENOFTHENEWRUNSFRAME000010", "stream-1", 10, 1)
		replyUnit(m, sessionID, "TOKENOFTHENEWRUNSFRAME000010", relayReplyNak)
		gone, cancel := context.WithCancelCause(context.Background())
		cancel(relayCancelNotOurs)
		m.settleRefusals(gone, old, false, relayCancelUnknown)
		if lines := linesIn(logs.String(), refusedFrameEndLine, nil); len(lines) != 0 {
			t.Fatalf("the old run's settle wrote %v, want nothing: its replacement owns the session's refused messages", lines)
		}

		heldUnitFrame(m, replacement, "TOKENOFTHENEWRUNSFRAMETAKEN0", "stream-1", 10, 1)
		replyUnit(m, sessionID, "TOKENOFTHENEWRUNSFRAMETAKEN0", relayReplyDone)
		lost, cancelLost := context.WithCancelCause(context.Background())
		cancelLost(relayCancelTermEnded)
		if !m.lines.wait(testwait.Context(t)) {
			t.Fatal("the relay is still writing its lines off the reply callback")
		}
		m.settleRefusals(lost, replacement, false, relayCancelUnknown)
		lines := linesIn(logs.String(), refusedFrameEndLine, nil)
		if len(lines) != 2 {
			t.Fatalf("%d refused-frame lines, want 2, both the replacement's:\n%v", len(lines), lines)
		}
		requireRecord(t, lines[0], map[string]any{"stream_seq": float64(10), "naks": float64(2), "end": "done"})
		requireRecord(t, lines[1], map[string]any{"stream_seq": float64(11), "naks": float64(1), "end": "term_ended"})
	})
	t.Run("a run whose restart never adopted", func(t *testing.T) {
		t.Parallel()
		m, logs := newUnitRelays(clocktest.New(time.Unix(0, 0)))
		const sessionID = "ses_refused_unadopted"
		old, replacement := &relayRun{sessionID: sessionID, startID: 1}, &relayRun{sessionID: sessionID, startID: 2}
		heldUnitFrame(m, old, "TOKENOFTHEOLDRUNSFRAME000020", "stream-1", 20, 1)
		replyUnit(m, sessionID, "TOKENOFTHEOLDRUNSFRAME000020", relayReplyNak)
		epoch, cancel := context.WithCancelCause(context.Background())
		cancel(relayCancelNewEpoch)
		m.settleRefusals(epoch, old, false, relayCancelUnknown)
		gone, cancelGone := context.WithCancelCause(context.Background())
		cancelGone(relayCancelSessionGone)
		m.settleRefusals(gone, replacement, false, relayCancelUnknown)
		lines := linesIn(logs.String(), refusedFrameEndLine, nil)
		if len(lines) != 1 {
			t.Fatalf("%d refused-frame lines, want 1, the replacement's at its settle:\n%v", len(lines), lines)
		}
		requireRecord(t, lines[0], map[string]any{"stream_seq": float64(20), "end": "session_gone"})
	})
	t.Run("an old run that settles after its replacement returned", func(t *testing.T) {
		t.Parallel()
		m, logs := newUnitRelays(clocktest.New(time.Unix(0, 0)))
		const sessionID = "ses_refused_returned_replacement"
		old, replacement, next := &relayRun{sessionID: sessionID, startID: 1}, &relayRun{sessionID: sessionID, startID: 2}, &relayRun{sessionID: sessionID, startID: 3}
		heldUnitFrame(m, old, "TOKENOFTHEOLDRUNSFRAME000030", "stream-1", 30, 1)
		replyUnit(m, sessionID, "TOKENOFTHEOLDRUNSFRAME000030", relayReplyNak)
		m.pruneRefusals(replacement, bus.SessionConsumerStart{StreamID: "stream-1"})
		epoch, cancelEpoch := context.WithCancelCause(context.Background())
		cancelEpoch(relayCancelNewEpoch)
		m.settleRefusals(epoch, replacement, false, relayCancelUnknown)

		lost, cancelLost := context.WithCancelCause(context.Background())
		cancelLost(relayCancelTermEnded)
		m.settleRefusals(lost, old, false, relayCancelUnknown)
		if lines := linesIn(logs.String(), refusedFrameEndLine, nil); len(lines) != 0 {
			t.Fatalf("the old run's settle wrote %v, want nothing: a newer run that returned owns the message", lines)
		}

		gone, cancelGone := context.WithCancelCause(context.Background())
		cancelGone(relayCancelSessionGone)
		m.settleRefusals(gone, next, false, relayCancelUnknown)
		lines := linesIn(logs.String(), refusedFrameEndLine, nil)
		if len(lines) != 1 {
			t.Fatalf("%d refused-frame lines, want 1, the next run's at its settle:\n%v", len(lines), lines)
		}
		requireRecord(t, lines[0], map[string]any{"stream_seq": float64(30), "end": "session_gone"})
	})
}

// A refused message the relay acknowledges because its frame is too large to relay
// (passTooLarge) is logged then, naming too_large, with the time since its first nak: no answer of
// the session's ends it. An acknowledgement that fails leaves the entry and writes no line, since
// the restart it brings hands the message back.
func TestARefusedMessageTooLargeToRelayIsLoggedOnceAcknowledged(t *testing.T) {
	t.Parallel()
	const sessionID, streamID = "ses_refused_too_large", "stream-1"
	fake := clocktest.New(time.Unix(0, 0))
	m, logs := newUnitRelays(fake)
	refused := relayRefused{firstNak: fake.Now(), lastActive: fake.Now(), naks: 3, delivered: 3}
	m.refusals = map[string]map[relayRefusal]relayRefused{sessionID: {
		{streamID: streamID, seq: 7}: refused,
		{streamID: streamID, seq: 8}: refused,
	}}
	fake.Advance(900 * time.Millisecond)
	run := &relayRun{sessionID: sessionID}
	acked, refusedAck := &countingAcker{}, &failingAcker{}
	if !m.passTooLarge(run, bus.SessionMessage{SessionAcker: acked, StreamSeq: 7, Data: []byte(`{}`)}, streamID, bus.ErrTooLarge) {
		t.Fatal("passTooLarge reports its acknowledgement failed, want it passed")
	}
	if m.passTooLarge(run, bus.SessionMessage{SessionAcker: refusedAck, StreamSeq: 8, Data: []byte(`{}`)}, streamID, bus.ErrTooLarge) {
		t.Fatal("passTooLarge reports a failed acknowledgement passed")
	}
	if got, want := slices.Collect(maps.Keys(m.refusals[sessionID])), []relayRefusal{{streamID: streamID, seq: 8}}; !slices.Equal(got, want) {
		t.Fatalf("session %s keeps refused messages %v, want %v: the message at 7 was acknowledged, the one at 8 was not", sessionID, got, want)
	}
	lines := linesIn(logs.String(), refusedFrameEndLine, nil)
	if len(lines) != 1 {
		t.Fatalf("%d refused-frame lines, want 1, the acknowledged message's:\n%v", len(lines), lines)
	}
	requireRecord(t, lines[0], map[string]any{"stream_seq": float64(7), "naks": float64(3), "refused_ms": float64(900), "delivered": float64(3), "end": "too_large"})
}

// A refusal past the cap drops the session's stalest refused message, and writes that message's
// line with end evicted, the time since its first refusal: the measurement it ends is cut short,
// and the line says so rather than dropping it unseen.
func TestARefusalPastTheCapLogsTheMessageItEvicts(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Unix(0, 0))
	m, logs := newUnitRelays(fake)
	const sessionID = "ses_refused_evicted"
	run := &relayRun{sessionID: sessionID, startID: 1}
	full := map[relayRefusal]relayRefused{}
	for seq := uint64(1); seq <= bus.SessionConsumerMaxAckPending; seq++ {
		at := time.Unix(0, 0).Add(time.Duration(seq) * time.Second)
		full[relayRefusal{streamID: "stream-1", seq: seq}] = relayRefused{firstNak: at, lastActive: at, naks: 1, delivered: 1, owner: run}
	}
	m.refusals = map[string]map[relayRefusal]relayRefused{sessionID: full}
	fake.Advance(5000 * time.Second)
	heldUnitFrame(m, run, "TOKENOFTHEFRAMEPASTTHECAP001", "stream-1", 5000, 1)
	replyUnit(m, sessionID, "TOKENOFTHEFRAMEPASTTHECAP001", relayReplyNak)
	if !m.lines.wait(testwait.Context(t)) {
		t.Fatal("the relay is still writing its lines off the reply callback")
	}

	lines := linesIn(logs.String(), refusedFrameEndLine, nil)
	if len(lines) != 1 {
		t.Fatalf("%d refused-frame lines, want 1, the evicted message's:\n%v", len(lines), lines)
	}
	requireRecord(t, lines[0], map[string]any{"stream_seq": float64(1), "naks": float64(1), "refused_ms": float64(4999 * 1000), "end": "evicted"})
}

// heldWriter is a log writer whose every write waits until it is let go, and says when one began.
type heldWriter struct {
	began   chan struct{}
	release chan struct{}
	mu      sync.Mutex
	written bytes.Buffer
}

func (w *heldWriter) Write(p []byte) (int, error) {
	select {
	case w.began <- struct{}{}:
	default:
	}
	<-w.release
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.written.Write(p)
}

func (w *heldWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.written.String()
}

// The reply callback carries every session's receipts on the relay's connection, one at a time
// (nats.go), so the two lines it causes, a refused frame's end and a refusal summary, are written
// off it: a log writer that stalls holds up no receipt. Each reply returns while its line waits on
// the writer; the relay's wait for its lines, which its stop makes, does not end while they wait;
// and each line is written once the writer is let go.
func TestTheRelaysRefusalMeasurementLinesDoNotHoldTheReplyCallback(t *testing.T) {
	t.Parallel()
	writer := &heldWriter{began: make(chan struct{}, 2), release: make(chan struct{})}
	released := sync.OnceFunc(func() { close(writer.release) })
	t.Cleanup(released)
	m := &sessionRelays{replyPrefix: "relay.reply.", frames: map[string]*relayFrame{}, logger: logging.NewWithWriter("test", writer), cfg: unitRelayConfig()}
	const sessionID = "ses_refused_held_log"
	run := &relayRun{sessionID: sessionID}
	heldUnitFrame(m, run, "TOKENOFTHEFRAMETAKEN00000001", "stream-1", 7, 2)
	heldUnitFrame(m, run, "TOKENOFTHEFRAMESUMMED0000001", "stream-1", 8, 1)
	m.refusals = map[string]map[relayRefusal]relayRefused{sessionID: {{streamID: "stream-1", seq: 7}: {owner: run, naks: 1, delivered: 1}}}

	for _, reply := range []struct{ token, body string }{
		{"TOKENOFTHEFRAMETAKEN00000001", relayReplyDone},
		{"TOKENOFTHEFRAMESUMMED0000001", "refusal:taken:10:5:2:busy"},
	} {
		returned := make(chan struct{})
		go func() {
			replyUnit(m, sessionID, reply.token, reply.body)
			close(returned)
		}()
		testwait.Receive(t, fmt.Sprintf("onReply of %q to return while the log writer is held", reply.body), returned)
	}
	testwait.Receive(t, "a measurement line to reach the held log writer", writer.began)
	held, cancelHeld := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancelHeld()
	if m.lines.wait(held) {
		t.Fatal("the relay's wait for its lines ended while the log writer held them")
	}
	released()
	if !m.lines.wait(testwait.Context(t)) {
		t.Fatal("the relay's lines were not written once the writer was let go")
	}
	if ended, heard := linesIn(writer.String(), refusedFrameEndLine, nil), linesIn(writer.String(), refusalHeardLine, nil); len(ended) != 1 || len(heard) != 1 {
		t.Fatalf("the writer holds %d refused-frame lines and %d summary lines, want one each:\n%s", len(ended), len(heard), writer.String())
	}
}

// A refused role message the relay gives back to the server, rather than end, keeps its entry:
// its claim read fails (takeoverFaultSet.relayClaimRead), so takeOverFrame naks it for a later
// delivery, which may still reach the session. When the session leaves, the message is logged with
// the reason.
func TestARefusedRoleMessageTheRelayGivesBackKeepsItsEntry(t *testing.T) {
	t.Parallel()
	rig, fake := newRefusalRigUnowned(t, time.Hour)
	var refuseClaimReads atomic.Bool
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{relayClaimRead: func(string) error {
		if refuseClaimReads.Load() {
			return errors.New("the row refuses the claim read")
		}
		return nil
	}})
	rig.relays.setOwned(endlessTerm())
	sessionID, standIn := startRefusalSession(t, rig, "ses_refused_given_back_")
	role := "refused-role-" + id.New()
	claimRoles(t, rig.relays.registry, sessionID, role)
	agent := contracts.LegacyAgentSubject(sessionID)
	roleMessage := listenerTestEnvelope(agent, "relay-test-"+id.New())
	roleMessage.Role = role
	ack, err := rig.harness.client.JS().Publish(agent, marshalListenerEnvelope(t, roleMessage))
	if err != nil {
		t.Fatalf("store the role message on %s: %v", agent, err)
	}
	frame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, roleMessage)
	refuseClaimReads.Store(true)
	standIn.reply(frame, relayReplyReceived)
	standIn.reply(frame, relayReplyNak)
	awaitLines(t, rig, "listener session relay gave a role message back to the server: its role's claim could not be read", sessionID, 1)
	fake.Advance(600 * time.Millisecond)
	rig.relays.setOwned(nil)

	lines := awaitLines(t, rig, refusedFrameEndLine, sessionID, 1)
	if len(lines) != 1 {
		t.Fatalf("%d refused-frame lines name session %s, want 1, the role message's:\n%v", len(lines), sessionID, lines)
	}
	requireRecord(t, lines[0], map[string]any{
		"stream_seq": float64(ack.Sequence),
		"naks":       float64(1),
		"refused_ms": float64(600),
		"end":        "term_ended",
	})
}

// Each delivery event of a relay goes through one reporter (reportDelivery), which writes its line:
// a refusal summary heard, a refused message's end, and a message marked undeliverable each reach
// it, naming the session and the stored message, and each writes its one line.
func TestRelayDeliveryEventsGoThroughOneReporter(t *testing.T) {
	t.Parallel()
	m, logs := newUnitRelays(clocktest.New(time.Unix(0, 0)))
	var mu sync.Mutex
	var events []relayDeliveryEvent
	m.deliveryEvents = func(event relayDeliveryEvent) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, event)
	}
	const sessionID = "ses_delivery_events"
	run := &relayRun{sessionID: sessionID, startID: 1}
	heldUnitFrame(m, run, "TOKENOFTHESUMMEDFRAME0000001", "stream-1", 1, 1)
	heldUnitFrame(m, run, "TOKENOFTHEREFUSEDFRAME000002", "stream-1", 2, 1)
	heldUnitFrame(m, run, "TOKENOFTHEUNDELIVERABLE00003", "stream-1", 3, 1)
	replyUnit(m, sessionID, "TOKENOFTHESUMMEDFRAME0000001", "refusal:taken:10:5:1:busy")
	replyUnit(m, sessionID, "TOKENOFTHEREFUSEDFRAME000002", "refused:busy")
	replyUnit(m, sessionID, "TOKENOFTHEREFUSEDFRAME000002", relayReplyDone)
	replyUnit(m, sessionID, "TOKENOFTHEUNDELIVERABLE00003", "undeliverable")
	byKind := testwait.Until(t, "the three delivery events to reach the reporter", func() (map[relayDeliveryEventKind]relayDeliveryEvent, bool) {
		mu.Lock()
		defer mu.Unlock()
		seen := map[relayDeliveryEventKind]relayDeliveryEvent{}
		for _, event := range events {
			seen[event.kind] = event
		}
		return seen, len(events) >= 3
	})

	mu.Lock()
	reported := len(events)
	mu.Unlock()
	if reported != 3 || len(byKind) != 3 {
		t.Fatalf("the reporter heard %d events of %d kinds, want 3, one of each kind: %+v", reported, len(byKind), byKind)
	}
	for kind, want := range map[relayDeliveryEventKind]uint64{relayRefusalHeard: 0, relayRefusedFrameEnded: 2, relayMarkedUndeliverable: 3} {
		if event := byKind[kind]; event.sessionID != sessionID || event.key.seq != want {
			t.Errorf("the event of kind %d names session %s and stream_seq %d, want %s and %d", kind, event.sessionID, event.key.seq, sessionID, want)
		}
	}
	if heard := byKind[relayRefusalHeard]; heard.summary.end != "taken" || heard.summary.refusedMS != 10 {
		t.Errorf("the summary event carries %+v, want end taken and refused_ms 10", heard.summary)
	}
	if ended := byKind[relayRefusedFrameEnded]; ended.end != relayReplyDone || ended.refused.refusals != 1 {
		t.Errorf("the refused message's end carries end %q and %d refusals, want done and 1", ended.end, ended.refused.refusals)
	}
	if marked := byKind[relayMarkedUndeliverable]; marked.result != relayUndeliverableNotAddressed {
		t.Errorf("the undeliverable event carries result %q, want %s", marked.result, relayUndeliverableNotAddressed)
	}
	for _, name := range []string{refusalHeardLine, refusedFrameEndLine, relayUndeliverableLine} {
		if lines := linesIn(logs.String(), name, map[string]any{"session_id": sessionID}); len(lines) != 1 {
			t.Errorf("the relay wrote %d %q lines, want 1:\n%v", len(lines), name, lines)
		}
	}
}
