package main

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// The lines a session consumer's create writes of a start it moved (bus.SessionConsumers.create):
// the WARN of a start past the stream's end it created at the stream's first sequence, and the
// INFO of a caller's start it lowered to the session's resume record. A production check reads the
// WARN by its text and keys, so the tests name both lines whole.
const (
	clampedStartLine = "session consumer start past the stream's end, created at the stream's first sequence"
	loweredStartLine = "session consumer created at its resume record's floor, below the start the caller asked"
)

// pastTheEnd is how far past the stream's last sequence a registration puts its resume point: 2^20,
// far past any sequence these tests' streams reach, as the fixture of a session that came back
// from a restored or recreated stream with the point it held there.
const pastTheEnd = 1 << 20

// streamSeqs is the first and the last sequence the stream holds, as the server reports them.
func (rig *sessionConsumerRig) streamSeqs(t *testing.T) (first, last uint64) {
	t.Helper()
	info, err := rig.harness.client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream's info: %v", err)
	}
	return info.State.FirstSeq, info.State.LastSeq
}

// logLines is every line of the listener's log whose msg is message and whose session_id is
// sessionID, decoded with its numbers as json.Number, so a sequence reads as the digits
// slog.Uint64 wrote. Every line is the JSON of the listener's own logger, so one that does not
// decode fails the test.
func (rig *sessionConsumerRig) logLines(t *testing.T, message, sessionID string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for line := range strings.Lines(rig.harness.logs.String()) {
		decoder := json.NewDecoder(strings.NewReader(line))
		decoder.UseNumber()
		var record map[string]any
		if err := decoder.Decode(&record); err != nil {
			t.Fatalf("decode the listener's log line %q: %v", line, err)
		}
		if record["msg"] == message && record["session_id"] == sessionID {
			lines = append(lines, record)
		}
	}
	return lines
}

// requireOneLogLine requires the listener's log to hold exactly one line of message for sessionID,
// at level, carrying a machine_id and want's values: a uint64 as the number slog.Uint64 logged, a
// string as it is. The machine_id is what says the line came through the listener's own JSON
// logger (logging.Logger.Slog, which connectSessionDelivery hands the bus) rather than the
// process's default. It fails the test without stopping it, so the case goes on to show what the
// consumer delivers.
func (rig *sessionConsumerRig) requireOneLogLine(t *testing.T, level, message, sessionID string, want map[string]any) {
	t.Helper()
	lines := rig.logLines(t, message, sessionID)
	if len(lines) != 1 {
		t.Errorf("the listener logged %d lines %q for session %s, want exactly one: %v", len(lines), message, sessionID, lines)
		return
	}
	line := lines[0]
	if line["level"] != level {
		t.Errorf("the line %q for session %s is at level %v, want %s", message, sessionID, line["level"], level)
	}
	if machineID, _ := line["machine_id"].(string); machineID == "" {
		t.Errorf("the line %q for session %s carries no machine_id, so it is not the listener's own JSON logger's: %v", message, sessionID, line)
	}
	for _, key := range slices.Sorted(maps.Keys(want)) {
		value := want[key]
		if number, ok := value.(uint64); ok {
			value = json.Number(strconv.FormatUint(number, 10))
		}
		if line[key] != value {
			t.Errorf("the line %q for session %s has %s = %v, want %v", message, sessionID, key, line[key], value)
		}
	}
}

// A registration whose resume point is past the stream's end — a point a session brings back from
// a stream whose sequences went back under it, or one an earlier build's consumer created past the
// end handed it — is answered, and its consumer created, at the stream's first sequence, so the
// consumer hands over every message the stream holds on its filters, rather than skipping every
// message until the stream grows past that point (bus.SessionConsumers.create). The listener says
// so in one WARN line of its own JSON log, with its machine_id, naming the session, the start the
// registration asked for (its resume point plus one), the stream's last sequence and identity, and
// the start the consumer was given. A registration whose resume point is inside the stream is
// answered at the sequence after that point and writes no such line, so the line is the clamp's
// alone.
func TestARegistrationWhoseResumePointIsPastTheStreamsEndIsCreatedAtTheFirstSequenceAndLogged(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID, inside = "ses_resume_past_end", "ses_resume_inside_the_stream"
	// Another session's messages, so the stream's last sequence is past its first and a resume
	// point inside the stream names a message of it.
	for range 5 {
		rig.store(t, contracts.LegacyAgentSubject("ses_resume_past_end_bystander"))
	}
	first, lastSeq := rig.streamSeqs(t)
	streamID := rig.streamID(t)

	answer := rig.subscribe(t, consumerResumeRegistration(sessionID, "e", streamID, lastSeq+pastTheEnd))

	if answer.Delivery == nil || answer.Delivery.Mode != "consumer" {
		t.Fatalf("answer %s, want delivery mode consumer", answer.raw)
	}
	if answer.Delivery.ConsumerStart != first {
		t.Errorf("the answer carries consumer_start %d, want %d, the stream's first sequence, not the %d the resume point asked past the stream's last sequence %d",
			answer.Delivery.ConsumerStart, first, lastSeq+pastTheEnd+1, lastSeq)
	}
	if start := rig.startSeq(t, sessionID); start != first {
		t.Errorf("the consumer of %s starts at %d, want %d, the stream's first sequence", sessionID, start, first)
	}
	rig.requireOneLogLine(t, "WARN", clampedStartLine, sessionID, map[string]any{
		"asked_start":     lastSeq + pastTheEnd + 1,
		"stream_last_seq": lastSeq,
		"stream_id":       streamID,
		"consumer_start":  first,
	})

	// A session with no resume record, whose resume point names a message the stream holds.
	resume := lastSeq - 2
	answer = rig.subscribe(t, consumerResumeRegistration(inside, "e", streamID, resume))

	if answer.Delivery == nil || answer.Delivery.ConsumerStart != resume+1 {
		t.Errorf("answer %s, want consumer_start %d, the sequence after its resume point %d inside the stream", answer.raw, resume+1, resume)
	}
	if start := rig.startSeq(t, inside); start != resume+1 {
		t.Errorf("the consumer of %s starts at %d, want %d, the sequence after its resume point", inside, start, resume+1)
	}
	if lines := rig.logLines(t, clampedStartLine, inside); len(lines) != 0 {
		t.Errorf("the listener logged %d lines %q for %s, whose resume point is inside the stream, want none: %v", len(lines), clampedStartLine, inside, lines)
	}
}

// A session whose consumer was once clamped, because its resume point was past the stream's end,
// comes back after a deregistration with that same resume point — a client's resume point only
// rises, and nothing it wrote since was above it — and loses nothing stored while it was away, nor
// is handed again what it acked. The delete of its consumer recorded the ack floor F of the
// messages it took and acked (the session's resume record, bus.SessionResumeSubject), and the
// registration lowers the start its resume point asks to F + 1, where without the record that
// start would be clamped again, to the stream's first sequence, and the session handed again every
// message it acked (bus.SessionConsumers.create). So its next consumer starts at F + 1, the answer
// says so, and the session is handed the messages stored while it was away and nothing it had
// acked. That answer still reads gap: true, as the first did: the resume point is still above the
// stream's last sequence, which says the stream's sequences went back under it, and the record
// moves where the consumer starts, not that point (sessionDelivery.consumerFor). The listener logs
// the lowering in one INFO line naming the session, the start the registration asked for, the
// record's floor and the stream's identity, and the second create, which the record kept inside
// the stream, adds no clamp line to the first's.
func TestASessionClampedOnceComesBackFromItsResumeRecordAndLosesNothing(t *testing.T) {
	t.Parallel()
	rig := newRelayRigPatient(t)
	const sessionID = "ses_resume_clamped_once"
	agent := contracts.LegacyAgentSubject(sessionID)
	// Another session's messages, so the stream's last sequence is past its first.
	for range 3 {
		rig.store(t, contracts.LegacyAgentSubject("ses_resume_clamped_once_bystander"))
	}
	firstSeq, lastSeq := rig.streamSeqs(t)
	streamID := rig.streamID(t)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)

	first := rig.subscribe(t, consumerResumeRegistration(sessionID, "epoch-1", streamID, lastSeq+pastTheEnd))
	if first.Delivery == nil || first.Delivery.ConsumerStart != firstSeq {
		t.Fatalf("answer %s, want consumer_start %d, the stream's first sequence: this case is a session whose consumer was clamped", first.raw, firstSeq)
	}
	if first.Delivery.Gap == nil || !*first.Delivery.Gap {
		t.Errorf("answer %s, want gap true: the first consumer was clamped to the stream's first sequence", first.raw)
	}

	var taken []contracts.Envelope
	var floor uint64
	for range 2 {
		item, seq := rig.storeEvent(t, agent)
		taken = append(taken, item)
		floor = seq
	}
	requireFrames(t, standIn.receive(t, len(taken)), taken...)
	awaitAcked(t, rig.consumers, sessionID, floor)

	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	rig.deregister(t, sessionID, "")
	rig.awaitNoConsumer(t, sessionID)
	var away []contracts.Envelope
	for range 3 {
		item, _ := rig.storeEvent(t, agent)
		away = append(away, item)
	}

	again := rig.subscribe(t, consumerResumeRegistration(sessionID, "epoch-2", streamID, lastSeq+pastTheEnd))

	if again.Delivery == nil || again.Delivery.ConsumerStart != floor+1 {
		t.Errorf("answer %s, want consumer_start %d, the floor %d its resume record holds plus one, not the stream's first sequence", again.raw, floor+1, floor)
	}
	if again.Delivery == nil || again.Delivery.Gap == nil || !*again.Delivery.Gap {
		t.Errorf("answer %s, want gap true: the resume point %d is still past the stream's end, though the resume record lowered the start inside the stream", again.raw, lastSeq+pastTheEnd)
	}
	rig.requireOneLogLine(t, "INFO", loweredStartLine, sessionID, map[string]any{
		"asked_start":  lastSeq + pastTheEnd + 1,
		"record_floor": floor,
		"stream_id":    streamID,
	})
	if lines := rig.logLines(t, clampedStartLine, sessionID); len(lines) != 1 {
		t.Errorf("the listener logged %d lines %q for %s, want one, the first registration's: %v", len(lines), clampedStartLine, sessionID, lines)
	}
	requireFrames(t, standIn.receive(t, len(away)), away...)
	rig.noneThroughMarker(t, standIn, sessionID)
}

// A session whose consumer stands registers again, as every heartbeat does, with a resume point
// above the stream's last sequence and the stream's unchanged identity: a point a session holds
// from before the stream's sequences went back under it. The registration finds the consumer and
// it keeps its place (bus.SessionConsumers.Ensure): the answer's consumer_start and the consumer's
// start are the start it was created at, no create runs, so the listener logs neither a clamp nor
// a lowered start, and the next frame is the next message stored for the session, not one it was
// handed before. The answer reads gap: true all the same, as it does for a create clamped or
// lowered from such a point (sessionDelivery.consumerFor): messages stored after the point may be
// gone. The nearest such point, the stream's last sequence plus one, reads the gap too.
//
// The controls read no gap: the same consumer registering at the stream's last sequence, and, once
// one more message is stored and handed over, at that message's sequence, the stream's new last.
// The stream read the gap is judged against begins after the registration was made
// (bus.SessionConsumers.streamState), and a session holds the sequence of a message only once the
// stream stored it, so a point the session was handed is never past that read's end, and a point
// past it is held to a second read before it is answered a gap.
func TestAStandingConsumerRegisteredAgainPastTheStreamsEndKeepsItsPlaceAndIsAnsweredAGap(t *testing.T) {
	t.Parallel()
	rig := newRelayRig(t)
	const sessionID = "ses_resume_past_end_standing"
	agent := contracts.LegacyAgentSubject(sessionID)
	// Another session's messages, so the consumer starts above the stream's first sequence.
	for range 3 {
		rig.store(t, contracts.LegacyAgentSubject("ses_resume_past_end_standing_bystander"))
	}
	streamID := rig.streamID(t)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)

	created := rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	if created.Delivery == nil || created.Delivery.Mode != "consumer" {
		t.Fatalf("answer %s, want delivery mode consumer", created.raw)
	}
	start := created.Delivery.ConsumerStart
	if first, _ := rig.streamSeqs(t); start <= first {
		t.Fatalf("answer %s, want a consumer_start above the stream's first sequence %d: this case tells a consumer that kept its place from one moved to the first sequence", created.raw, first)
	}
	taken, takenSeq := rig.storeEvent(t, agent)
	requireFrames(t, standIn.receive(t, 1), taken)
	awaitAcked(t, rig.consumers, sessionID, takenSeq)

	// Each registration finds the consumer and keeps it where it stands.
	requireKept := func(answer subscribeAnswer, what string) {
		t.Helper()
		if answer.Delivery == nil || answer.Delivery.ConsumerStart != start {
			t.Errorf("answer %s to a resume point %s, want consumer_start %d, the start of the consumer it found", answer.raw, what, start)
		}
		if got := rig.startSeq(t, sessionID); got != start {
			t.Errorf("the consumer of %s starts at %d after a resume point %s, want %d: it was found and keeps its place", sessionID, got, what, start)
		}
	}
	for _, tc := range []struct {
		name    string
		past    uint64
		wantGap bool
	}{
		{"at the stream's last sequence", 0, false},
		{"one past the stream's last sequence", 1, true},
		{"far past the stream's end", pastTheEnd, true},
	} {
		_, last := rig.streamSeqs(t)
		resume := last + tc.past
		answer := rig.subscribe(t, consumerResumeRegistration(sessionID, "epoch-1", streamID, resume))

		if answer.Delivery == nil || answer.Delivery.Gap == nil || *answer.Delivery.Gap != tc.wantGap {
			t.Errorf("answer %s to a resume point %s (%d, the stream's last sequence being %d), want gap %t", answer.raw, tc.name, resume, last, tc.wantGap)
		}
		requireKept(answer, tc.name)
	}

	// The consumer kept its place: the next frame is the next message stored, and the session
	// holds its sequence, the stream's new last, as its resume point.
	next, nextSeq := rig.storeEvent(t, agent)
	requireFrames(t, standIn.receive(t, 1), next)
	awaitAcked(t, rig.consumers, sessionID, nextSeq)
	if _, last := rig.streamSeqs(t); last != nextSeq {
		t.Fatalf("the stream's last sequence is %d, want %d, the message just stored for the session", last, nextSeq)
	}
	answer := rig.subscribe(t, consumerResumeRegistration(sessionID, "epoch-1", streamID, nextSeq))

	if answer.Delivery == nil || answer.Delivery.Gap == nil || *answer.Delivery.Gap {
		t.Errorf("answer %s to a resume point at %d, the message last stored and handed over, want gap false", answer.raw, nextSeq)
	}
	requireKept(answer, "at the message last stored")
	for _, line := range []string{clampedStartLine, loweredStartLine} {
		if lines := rig.logLines(t, line, sessionID); len(lines) != 0 {
			t.Errorf("the listener logged %d lines %q for %s, whose consumer every registration found, want none: %v", len(lines), line, sessionID, lines)
		}
	}
	rig.noneThroughMarker(t, standIn, sessionID)
}
