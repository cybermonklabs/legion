package main

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

const (
	clampedStartLine = "session consumer start past the stream's end, created at the stream's first sequence"
	loweredStartLine = "session consumer created at its resume record's floor, below the start the caller asked"
)

const pastTheEnd = 1 << 20

func (rig *sessionConsumerRig) streamSeqs(t *testing.T) (first, last uint64) {
	t.Helper()
	info, err := rig.harness.client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream's info: %v", err)
	}
	return info.State.FirstSeq, info.State.LastSeq
}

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

func TestARegistrationWhoseResumePointIsPastTheStreamsEndIsCreatedAtTheFirstSequenceAndLogged(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID, inside = "ses_resume_past_end", "ses_resume_inside_the_stream"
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

func TestASessionClampedOnceComesBackFromItsResumeRecordAndLosesNothing(t *testing.T) {
	t.Parallel()
	rig := newRelayRigPatient(t)
	const sessionID = "ses_resume_clamped_once"
	agent := contracts.LegacyAgentSubject(sessionID)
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

func TestAStandingConsumerRegisteredAgainPastTheStreamsEndKeepsItsPlaceAndIsAnsweredAGap(t *testing.T) {
	t.Parallel()
	rig := newRelayRig(t)
	const sessionID = "ses_resume_past_end_standing"
	agent := contracts.LegacyAgentSubject(sessionID)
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
