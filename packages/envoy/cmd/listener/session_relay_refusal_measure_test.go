package main

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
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
// binding starts the first relay.
func newRefusalRig(t *testing.T, receipt time.Duration) (*relayRig, *clocktest.Fake) {
	t.Helper()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	fake := clocktest.New(time.Unix(0, 0))
	rig.relays.clock = fake
	rig.relays.nakDelay = time.Millisecond
	rig.relays.receiptWait = receipt
	holdRouteBounds(rig.deps)
	rig.relays.setOwned(true)
	return rig, fake
}

// refuseOnce answers frame received and nak, as a host that cannot take it does, and returns the
// copy the server delivers again. The relay notes the refusal before it sends the nak
// (sessionRelays.onReply), and the server delivers the copy only after the nak, so the copy's
// arrival orders the row's next move of the clock after that note.
func refuseOnce(t *testing.T, standIn *sessionStandIn, frame relayedFrame) relayedFrame {
	t.Helper()
	standIn.reply(frame, relayReplyReceived)
	standIn.reply(frame, relayReplyNak)
	again := standIn.receive(t, 1)[0]
	if again.seq != frame.seq || again.item.EventID != frame.item.EventID {
		t.Fatalf("the frame after the nak of %d:%s carries %d:%s, want the refused message again", frame.seq, frame.item.EventID, again.seq, again.item.EventID)
	}
	return again
}

// awaitLines waits for at least n records named name for sessionID, and returns every one.
func awaitLines(t *testing.T, rig *relayRig, name, sessionID string, n int) []map[string]any {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%d %q records naming session %s", n, name, sessionID), func() ([]map[string]any, bool) {
		lines := linesIn(rig.harness.logs.String(), name, map[string]any{"session_id": sessionID})
		return lines, len(lines) >= n
	})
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
// naming the reason: here the machine's durable binding goes, which cancels the run while it holds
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
	rig.relays.setOwned(false)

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
		"end":              "binding_lost",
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
	rig.relays.setOwned(false)

	lines := awaitLines(t, rig, refusedFrameEndLine, sessionID, 1)
	if len(lines) != 1 {
		t.Fatalf("%d refused-frame lines name session %s, want 1:\n%v", len(lines), sessionID, lines)
	}
	requireRecord(t, lines[0], map[string]any{
		"stream_seq": float64(seq),
		"naks":       float64(1),
		"refused_ms": float64((relayReceiptWait + 500*time.Millisecond).Milliseconds()),
		"delivered":  float64(1),
		"end":        "binding_lost",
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
	rig.relays.setOwned(false)

	lines := awaitLines(t, rig, refusedFrameEndLine, sessionID, 1)
	if len(lines) != 1 {
		t.Fatalf("%d refused-frame lines name session %s, want 1:\n%v", len(lines), sessionID, lines)
	}
	requireRecord(t, lines[0], map[string]any{
		"stream_seq": float64(seq),
		"naks":       float64(1),
		"refused_ms": float64((900*time.Millisecond + relayRetryFirst).Milliseconds()),
		"delivered":  float64(1),
		"end":        "binding_lost",
	})
}

// A restart at the ack floor drops the refused messages its consumer can no longer hand back, as it
// drops the passed ones (relayPassedSet.prune): those of another stream, and those at or below the
// floor, which the consumer holds acknowledged by a path this relay did not see. No answer of the
// session's would end them, and each would wait for the session to leave and then be logged with
// every second since its nak. The messages above the floor stay, and so does every other session's;
// a session left with none keeps no empty set.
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
	m.pruneRefusals("ses_a", bus.SessionConsumerStart{StreamID: "stream-1", AckFloor: 5})
	m.pruneRefusals("ses_c", bus.SessionConsumerStart{StreamID: "stream-1", AckFloor: 3})

	if got, want := slices.Collect(maps.Keys(m.refusals["ses_a"])), []relayRefusal{{streamID: "stream-1", seq: 6}}; !slices.Equal(got, want) {
		t.Fatalf("session ses_a keeps refused messages %v, want %v", got, want)
	}
	if got := len(m.refusals["ses_b"]); got != 1 {
		t.Fatalf("session ses_b, whose consumer no restart read, keeps %d refused messages, want 1", got)
	}
	if set, kept := m.refusals["ses_c"]; kept {
		t.Fatalf("session ses_c keeps the set %v, want none: its one refused message is at its floor", set)
	}
}

// A refused message the relay itself takes from the session ends unseen and leaves no entry: its
// next delivery is a role message whose role has moved to another session, which the relay copies
// to the role's kept lane and acknowledges (takeOverFrame), so no answer of the session's ends it.
// The session then leaves the relay, and only the marker, a plain message it refused after, is
// logged; the relay writes a loss's lines in stream order as one run, so by the marker's line the
// role message's would be written too.
func TestARefusedMessageTheRelayCopiesToItsRolesKeptLaneLeavesNoLine(t *testing.T) {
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
	copied := awaitLines(t, rig, "listener session relay copied a role message to the role's kept lane: another session holds the role, or none does", sessionID, 1)
	if copied[0]["stream_seq"] != float64(ack.Sequence) {
		t.Fatalf("the relay of session %s copied %v, want the role message at %d", sessionID, copied[0], ack.Sequence)
	}

	marker, markerSeq := rig.storeEvent(t, agent)
	refused := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{refused}, marker)
	refuseOnce(t, standIn, refused)
	fake.Advance(400 * time.Millisecond)
	rig.relays.setOwned(false)

	lines := awaitLines(t, rig, refusedFrameEndLine, sessionID, 1)
	if len(lines) != 1 || lines[0]["stream_seq"] != float64(markerSeq) {
		t.Fatalf("the refused-frame lines of session %s are %v, want the marker's alone (stream_seq %d): the role message at %d was copied to its role's kept lane", sessionID, lines, markerSeq, ack.Sequence)
	}
}

// failingAcker is the acker of a message whose acknowledgement does not reach the server.
type failingAcker struct{ countingAcker }

func (a *failingAcker) Ack() error {
	a.acks.Add(1)
	return errors.New("the row refuses the acknowledgement")
}

// A refused message the edge withholds on a later delivery, and acknowledges undelivered
// (acknowledgeWithheld), leaves no entry: no answer of the session's ends it. An acknowledgement
// that fails leaves the entry, since the consumer delivers the message again; the session's other
// refused messages stay.
func TestARefusedMessageTheEdgeWithholdsAndAcknowledgesLeavesNoEntry(t *testing.T) {
	t.Parallel()
	const sessionID, streamID = "ses_refused_withheld", "stream-1"
	refused := relayRefused{naks: 1, delivered: 1}
	m := &sessionRelays{
		repositories: &edgeRepositories{withheld: newEdgeWithheldCounter(metrics.New())},
		logger:       logging.New("test"),
		refusals: map[string]map[relayRefusal]relayRefused{sessionID: {
			{streamID: streamID, seq: 7}: refused,
			{streamID: streamID, seq: 8}: refused,
		}},
	}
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
}

// A new epoch is no end of a refused message: the run it replaces hands the message back, and the
// session's next run delivers it to the same session again. The relay writes one line, at the done
// after the epoch, counting the naks on both sides of it and the time from the first. The delivery
// count is the one the taken frame carries, since the next run recreates the consumer at its floor.
func TestARefusedMessageKeepsItsRefusalsAcrossANewEpoch(t *testing.T) {
	t.Parallel()
	rig, fake := newRefusalRig(t, time.Hour)
	sessionID, standIn := startRefusalSession(t, rig, "ses_refused_epoch_")
	stored, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, stored)
	refuseOnce(t, standIn, frame)
	fake.Advance(500 * time.Millisecond)

	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	awaitLines(t, rig, "session relay stopped; it gave the server back the messages it held, so they are delivered again at once rather than after the consumer's ack wait", sessionID, 1)
	again := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{again}, stored)
	taken := refuseOnce(t, standIn, again)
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
	})
}

// A refusal summary the session's client sends on a frame the relay awaits is logged once, with
// every field it carries, and leaves the frame as it was: still awaited and unanswered.
func TestARefusalSummaryOnAFrameTheRelayAwaitsIsLoggedWithEveryField(t *testing.T) {
	t.Parallel()
	rig, _ := newRefusalRig(t, time.Hour)
	sessionID, standIn := startRefusalSession(t, rig, "ses_refusal_heard_")
	stored, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, stored)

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
	standIn.reply(marker, "refusal:taken:500:500:1:claim_release")

	awaitLines(t, rig, refusalHeardLine, sessionID, 2)
	logs := rig.harness.logs.String()
	lines := linesIn(logs, refusalHeardLine, nil)
	var heard []any
	for _, line := range lines {
		heard = append(heard, line["refused_ms"])
	}
	if !slices.Equal(heard, []any{float64(100), float64(500)}) {
		t.Fatalf("the relay logged summaries with refused_ms %v, want [100 500]: the first summary of the held frame and the marker alone:\n%v", heard, lines)
	}
	warned := linesIn(logs, "session relay refused a reply naming another session than the one its frame was sent to; the frame is unchanged",
		map[string]any{"session_id": sessionID, "reply_session_id": otherSession})
	if len(warned) != 1 || warned[0]["reply"] != another {
		t.Fatalf("the summary naming session %s on a frame of %s was refused in %v, want one WARN naming it", otherSession, sessionID, warned)
	}
}

// A relay socket forwards a refusal summary that parses, as the owning relay reads it (onReply),
// and refuses one that does not, as it refuses every body that is no receipt: the socket publishes
// nothing for its client but receipts, and a summary that parses is at most 128 bytes.
func TestARelaySocketForwardsARefusalSummaryOnlyWhenItParses(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		relayReplyDone,
		"refusal:taken:0:0:1:busy",
		"refusal:taken:3500:1200:4:switch+other",
		"refusal:closed:9999999999:9999999999:9999999999:busy+switch+shutdown+claim_release+startup_deferral+other",
		"refusal:closed:0000000012:0000000003:2:startup_deferral",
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
		"refusal:taken:1:1:1:busy:x",
		"refusal:taken:1:1:1:busy ",
		" refusal:taken:1:1:1:busy",
		"refusal: taken:1:1:1:busy",
		"REFUSAL:taken:1:1:1:busy",
		"refusal:taken:1:1:1:busy" + strings.Repeat("+other", 20),
	} {
		if relayReceiptBody([]byte(body)) {
			t.Errorf("the relay socket forwards %q, want it refused", body)
		}
	}
}
