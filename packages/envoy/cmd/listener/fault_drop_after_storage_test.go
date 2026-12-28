package main

import (
	"os"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/harnessdrop"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const storedDiscardLine = "envoy harness discarded stored delivery"

func newStoredDiscardRig(t *testing.T, every uint64) *outcomeRig {
	t.Helper()
	setStoredDiscardEvery(t, every)
	rig := outcomeRigOver(newRelayRigUnownedWith(t, relayPauseFirst, relayPauseMax, bus.WithKeepInterval(time.Hour)))
	rig.relays.logger = logging.NewWithWriter(rig.relays.machineID, rig.harness.logs)
	process := metrics.NewProcessIdentityOf("0123456789abcdef0123456789abcdef", time.Now())
	rig.relays.setLog(newRelayLog(true, rig.relays.logger, process))
	return rig
}

func replaceStoredDiscardRelays(t *testing.T, rig *outcomeRig) {
	t.Helper()
	stopRelays(t, rig.relayRig)
	log := rig.relays.log
	outcomes := rig.deps.consumers.outcomes
	rig.deps.consumers.close()
	rig.consumers.Close()
	consumers := newSessionConsumerRigOnHarness(t, rig.harness, rig.url, rig.url, nil, nil)
	consumers.deps.consumers.outcomes = outcomes
	rig.relayRig = startUnownedRelayRig(t, consumers, rig.url, nil)
	rig.relays.clock = rig.fake
	rig.relays.logger = logging.NewWithWriter(rig.relays.machineID, rig.harness.logs)
	rig.relays.setLog(log)
}

func storeDiscardEnvelope(t *testing.T, rig *relayRig, subject string, item contracts.Envelope) uint64 {
	t.Helper()
	ack, err := rig.harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatalf("store the envelope on %s: %v", subject, err)
	}
	return ack.Sequence
}

func storeDiscardWorkload(t *testing.T, rig *relayRig, sessionID string) (contracts.Envelope, uint64) {
	t.Helper()
	item := contracts.AgentSendEnvelope(sessionID, id.New(), contracts.Message{Source: "agent", Text: "Load workload"})
	return item, storeDiscardEnvelope(t, rig, contracts.LegacyAgentSubject(sessionID), item)
}

func requireStoredDiscard(t *testing.T, rig *relayRig, sessionID, streamID string, seq, delivered uint64, ackSent bool) map[string]any {
	t.Helper()
	lines := awaitLines(t, rig, storedDiscardLine, sessionID, 1)
	var found map[string]any
	for _, line := range lines {
		if line["stream_id"] == streamID && line["stream_seq"] == float64(seq) {
			found = line
		}
	}
	if found == nil {
		t.Fatalf("discard records %v contain no %s/%d", lines, streamID, seq)
	}
	processID := strconv.Itoa(os.Getpid())
	if rig.relays.log != nil {
		processID = rig.relays.log.processID
	}
	raw, err := rig.harness.client.JS().GetMsg(bus.Stream, seq)
	if err != nil {
		t.Fatalf("read the discarded stored delivery at %d: %v", seq, err)
	}
	requireRecord(t, found, map[string]any{
		"level": "INFO", "machine_id": rig.relays.machineID, "process_id": processID,
		"session_id": sessionID, "stream_id": streamID, "stream_seq": float64(seq),
		"subject": raw.Subject, "stored_at": raw.Time.UTC().Format(time.RFC3339Nano),
		"delivered": float64(delivered), "ack_sent": ackSent,
	})
	if stamp, ok := found["time"].(string); !ok {
		t.Fatalf("discard record has no JSON time: %v", found)
	} else if _, err := time.Parse(time.RFC3339Nano, stamp); err != nil {
		t.Fatalf("discard time %q is not RFC3339: %v", stamp, err)
	}
	failure, ok := found["error"].(string)
	if !ok || ackSent && failure != "" || !ackSent && failure == "" {
		t.Fatalf("discard record has ack_sent %t and error %v, want an empty error exactly when Ack succeeded", ackSent, found["error"])
	}
	return found
}

func awaitDiscardOutcomes(t *testing.T, rig *outcomeRig, sent, received, done float64) {
	t.Helper()
	if faultCountAtSendEnabled {
		received += sent
	}
	awaitCounts(t, rig.met, outcomeCounts{
		outcomeSeries(outcomeSent): sent, outcomeSeries(outcomeReceived): received,
		outcomeSeries(outcomeDone): done,
	})
}

//nolint:paralleltest // Every relay in the test process shares the fault's retained decisions and denominator.
func TestStoredDeliveryDiscardAdvancesFloorWithoutRecipientOutcomes(t *testing.T) {
	rig := newStoredDiscardRig(t, 100)
	sessionID := "load-session-" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.register(t, sessionID)
	rig.relays.setOwned(true)
	rig.awaitStarted(t, sessionID)
	var first []contracts.Envelope
	for range 99 {
		item, _ := storeDiscardWorkload(t, rig.relayRig, sessionID)
		first = append(first, item)
	}
	requireFrames(t, standIn.receive(t, 99), first...)
	awaitDiscardOutcomes(t, rig, 99, 99, 99)
	mark, err := rig.relays.noteRepositoryGap(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("mark the repository gap: %v", err)
	}
	selected, selectedSeq := storeDiscardWorkload(t, rig.relayRig, sessionID)
	if faultDropAfterStorageEnabled {
		awaitAcked(t, rig.consumers, sessionID, selectedSeq)
		requireStoredDiscard(t, rig.relayRig, sessionID, rig.streamID(t), selectedSeq, 1, true)
		awaitDiscardOutcomes(t, rig, 99, 99, 99)
		entry, err := rig.harness.sessions.Refresh(testwait.Context(t), sessionID)
		if err != nil || entry.RepositoryGap != mark {
			t.Fatalf("discard cleared the repository mark: %q (%v), want %q", entry.RepositoryGap, err, mark)
		}
	} else {
		frame := standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{frame}, selected)
		requireFrameGap(t, frame, true)
		awaitAcked(t, rig.consumers, sessionID, selectedSeq)
	}
	later, laterSeq := storeDiscardWorkload(t, rig.relayRig, sessionID)
	frame := standIn.noneBefore(t, later)
	requireFrameGap(t, frame, faultDropAfterStorageEnabled)
	awaitAcked(t, rig.consumers, sessionID, laterSeq)
	want := 101.0
	if faultDropAfterStorageEnabled {
		want = 100
	}
	awaitDiscardOutcomes(t, rig, want, want, want)
	requireCounts(t, rig.met, outcomeCounts{awaitingReceiptMetric: 0, openReceiptsMetric: 0})
	if got := standIn.probed.Load(); got != 0 {
		t.Fatalf("the selected delivery caused %d connection probes, want none", got)
	}
	if lines := linesIn(rig.harness.logs.String(), storedDiscardLine, nil); !faultDropAfterStorageEnabled && len(lines) != 0 {
		t.Fatalf("normal build emitted discard records: %v", lines)
	}
}

//nolint:paralleltest // Every relay in the test process shares the fault's retained decisions and denominator.
func TestStoredDeliveryDiscardRetainsAllDecisionsAcrossFloorReplayAndRelayRecreation(t *testing.T) {
	rig := newStoredDiscardRig(t, 2)
	sessionID := "load-session-" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.register(t, sessionID)
	rig.relays.setOwned(true)
	rig.awaitStarted(t, sessionID)
	first, firstSeq := storeDiscardWorkload(t, rig.relayRig, sessionID)
	requireFrames(t, standIn.receive(t, 1), first)
	selected, selectedSeq := storeDiscardWorkload(t, rig.relayRig, sessionID)
	third, thirdSeq := storeDiscardWorkload(t, rig.relayRig, sessionID)
	if !faultDropAfterStorageEnabled {
		frame := standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{frame}, selected)
		standIn.reply(frame, bus.RelayReplyDone)
	}
	thirdFrame := standIn.noneBefore(t, third)
	standIn.reply(thirdFrame, bus.RelayReplyDone)
	requireUnsettledBefore(t, rig.consumers, sessionID, firstSeq, thirdSeq)
	if faultDropAfterStorageEnabled {
		requireStoredDiscard(t, rig.relayRig, sessionID, rig.streamID(t), selectedSeq, 1, true)
	}
	before := rig.sessionConsumer(t, sessionID)
	replaceStoredDiscardRelays(t, rig)
	rig.relays.setOwned(true)
	requireFrames(t, standIn.receive(t, 1), first)
	if !faultDropAfterStorageEnabled {
		frame := standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{frame}, selected)
		standIn.reply(frame, bus.RelayReplyDone)
	}
	thirdFrame = standIn.noneBefore(t, third)
	standIn.reply(thirdFrame, bus.RelayReplyDone)
	requireUnsettledBefore(t, rig.consumers, sessionID, firstSeq, thirdSeq)
	after := rig.sessionConsumer(t, sessionID)
	if before.Created.Equal(after.Created) {
		t.Fatalf("the replay kept the consumer created at %v, want a real consumer recreation", before.Created)
	}
	fourth, fourthSeq := storeDiscardWorkload(t, rig.relayRig, sessionID)
	fifth, fifthSeq := storeDiscardWorkload(t, rig.relayRig, sessionID)
	if !faultDropAfterStorageEnabled {
		frame := standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{frame}, fourth)
		standIn.reply(frame, bus.RelayReplyDone)
	}
	fifthFrame := standIn.noneBefore(t, fifth)
	standIn.reply(fifthFrame, bus.RelayReplyDone)
	requireUnsettledBefore(t, rig.consumers, sessionID, firstSeq, fifthSeq)
	if faultDropAfterStorageEnabled {
		lines := awaitLines(t, rig.relayRig, storedDiscardLine, sessionID, 3)
		if len(lines) != 3 || lines[0]["stream_seq"] != float64(selectedSeq) || lines[1]["stream_seq"] != float64(selectedSeq) || lines[2]["stream_seq"] != float64(fourthSeq) {
			t.Fatalf("discard identities after replay: %v; want %d twice, then %d", lines, selectedSeq, fourthSeq)
		}
		awaitDiscardOutcomes(t, rig, 5, 2, 3)
	} else {
		awaitDiscardOutcomes(t, rig, 8, 4, 6)
	}
}

//nolint:paralleltest // Every relay in the test process shares the fault's retained decisions and denominator.
func TestStoredDeliveryDiscardLeavesRetentionGapForTheNextUnselectedFrame(t *testing.T) {
	rig := newStoredDiscardRig(t, 2)
	primerID := "load-session-primer-" + id.New()
	primer := startSessionStandIn(t, rig.url, primerID, answerDone)
	rig.register(t, primerID)
	rig.relays.setOwned(true)
	rig.awaitStarted(t, primerID)
	item, seq := storeDiscardWorkload(t, rig.relayRig, primerID)
	requireFrames(t, primer.receive(t, 1), item)
	awaitAcked(t, rig.consumers, primerID, seq)
	replaceStoredDiscardRelays(t, rig)
	sessionID := "load-session-gap-" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.register(t, sessionID)
	_, gone := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	_, goneToo := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	for _, seq := range []uint64{seq, gone, goneToo} {
		if err := rig.harness.client.JS().DeleteMsg(bus.Stream, seq); err != nil {
			t.Fatalf("remove stored message %d: %v", seq, err)
		}
	}
	selected, _ := storeDiscardWorkload(t, rig.relayRig, sessionID)
	later, laterSeq := storeDiscardWorkload(t, rig.relayRig, sessionID)
	requireAnswerGap(t, rig.subscribe(t, resumeAt(t, rig, sessionID, gone-1)), true)
	rig.relays.setOwned(true)
	if !faultDropAfterStorageEnabled {
		frame := standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{frame}, selected)
		requireFrameGap(t, frame, true)
	}
	frame := standIn.noneBefore(t, later)
	requireFrameGap(t, frame, faultDropAfterStorageEnabled)
	awaitAcked(t, rig.consumers, sessionID, laterSeq)
}

func storedDiscardLoad(t *testing.T, sessionID, role string) []contracts.Envelope {
	t.Helper()
	var load []contracts.Envelope
	for _, row := range []struct{ source, summary string }{
		{"agent", "Load workload"},
		{"agent", "Load synthetic profile"},
		{"dispatch", "Load synthetic profile"},
		{"github", "push to example/load"},
		{"slack", "Profile callback"},
		{"envoy", "CI copy reference"},
	} {
		load = append(load, contracts.AgentSendEnvelope(sessionID, id.New(), contracts.Message{Source: row.source, Text: row.summary}))
	}
	forward := contracts.AgentSendEnvelope(sessionID, id.New(), contracts.Message{Source: "agent", Text: "Load synthetic role profile-7-1"})
	forward.Role = role
	return append(load, forward)
}

//nolint:paralleltest // Every relay in the test process shares the fault's retained decisions and denominator.
func TestStoredDeliveryDiscardTakesEveryKindOfLoadAndNoControlTraffic(t *testing.T) {
	rig := newStoredDiscardRig(t, 1)
	sessionID := "load-session-" + id.New()
	probeID := "probe-" + id.New()
	eventID := "load-event-" + id.New()
	standIns := map[string]*sessionStandIn{}
	for _, sessionID := range []string{sessionID, probeID, eventID} {
		standIns[sessionID] = startSessionStandIn(t, rig.url, sessionID, answerDone)
		rig.register(t, sessionID)
	}
	role := "stored-discard-" + id.New()
	claimRoles(t, rig.harness.registry, sessionID, role)
	rig.relays.setOwned(true)
	for sessionID := range standIns {
		rig.awaitStarted(t, sessionID)
	}
	delivered := 0.0
	for _, row := range []struct{ sessionID, source, summary string }{
		{sessionID, "agent", "load event 7 (" + harnessdrop.ControlMarker + "): the role path"},
		{sessionID, "agent", "fault lost_publish_answer (" + harnessdrop.ControlMarker + ") seed 7 at 1"},
		{sessionID, "dispatch", "LOAD-2 comment created: load event 9 (" + harnessdrop.ControlMarker + "): the stored mention"},
		{probeID, "agent", "Load workload"},
		{eventID, "agent", "Load workload"},
	} {
		item := contracts.AgentSendEnvelope(row.sessionID, id.New(), contracts.Message{Source: row.source, Text: row.summary})
		seq := storeDiscardEnvelope(t, rig.relayRig, contracts.LegacyAgentSubject(row.sessionID), item)
		requireFrames(t, standIns[row.sessionID].receive(t, 1), item)
		awaitAcked(t, rig.consumers, row.sessionID, seq)
		delivered++
	}
	if lines := linesIn(rig.harness.logs.String(), storedDiscardLine, nil); len(lines) != 0 {
		t.Fatalf("control deliveries were discarded: %v", lines)
	}

	var stored []uint64
	for _, item := range storedDiscardLoad(t, sessionID, role) {
		stored = append(stored, storeDiscardEnvelope(t, rig.relayRig, contracts.LegacyAgentSubject(sessionID), item))
		if !faultDropAfterStorageEnabled {
			requireFrames(t, standIns[sessionID].receive(t, 1), item)
			delivered++
		}
	}
	if faultDropAfterStorageEnabled {
		for _, frame := range []string{"a frame that is no JSON", `{"kind":"JSON that is no envelope"}`} {
			ack, err := rig.harness.client.JS().Publish(contracts.LegacyAgentSubject(sessionID), []byte(frame))
			if err != nil {
				t.Fatalf("store %q: %v", frame, err)
			}
			stored = append(stored, ack.Sequence)
		}
	}
	marker := contracts.AgentSendEnvelope(sessionID, id.New(), contracts.Message{Source: "agent", Text: harnessdrop.ControlMarker})
	markerSeq := storeDiscardEnvelope(t, rig.relayRig, contracts.LegacyAgentSubject(sessionID), marker)
	standIns[sessionID].noneBefore(t, marker)
	delivered++
	awaitAcked(t, rig.consumers, sessionID, markerSeq)
	if faultDropAfterStorageEnabled {
		var discarded []uint64
		for _, line := range awaitLines(t, rig.relayRig, storedDiscardLine, sessionID, len(stored)) {
			seq, _ := line["stream_seq"].(float64)
			discarded = append(discarded, uint64(seq))
		}
		if !slices.Equal(discarded, stored) {
			t.Fatalf("the fault discarded the deliveries at %v, want every kind of load at %v", discarded, stored)
		}
	}
	awaitDiscardOutcomes(t, rig, delivered, delivered, delivered)
}

//nolint:paralleltest // Every relay in the test process shares the fault's retained decisions and denominator.
func TestStoredDeliveryDiscardSuppressesAndLogsFalseWhenAckFails(t *testing.T) {
	rig := newStoredDiscardRig(t, 1)
	rig.relays.clock = nil
	sessionID := "load-session-" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.register(t, sessionID)
	role := "stored-discard-" + id.New()
	claimRoles(t, rig.harness.registry, sessionID, role)
	closeDelivery := sync.OnceFunc(rig.deps.consumers.consumers.Close)
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{relayClaimRead: func(string) error {
		closeDelivery()
		return nil
	}})
	rig.relays.setOwned(true)
	rig.awaitStarted(t, sessionID)
	item := contracts.AgentSendEnvelope(sessionID, id.New(), contracts.Message{Source: "agent", Text: "Load workload"})
	item.Role = role
	seq := storeDiscardEnvelope(t, rig.relayRig, contracts.LegacyAgentSubject(sessionID), item)
	if faultDropAfterStorageEnabled {
		requireStoredDiscard(t, rig.relayRig, sessionID, rig.streamID(t), seq, 1, false)
	} else {
		awaitLogLine(t, rig.relayRig, "session relay could not publish a frame; restarting at the ack floor")
	}
	stopRelays(t, rig.relayRig)
	info := rig.sessionConsumer(t, sessionID)
	if info.AckFloor.Stream >= seq || info.NumAckPending != 1 {
		t.Fatalf("failed Ack settled the stored delivery: floor %d, pending %d, want below %d and 1", info.AckFloor.Stream, info.NumAckPending, seq)
	}
	select {
	case frame := <-standIn.frames:
		t.Fatalf("failed Ack published a recipient frame: %v", frameEvents([]relayedFrame{frame}))
	default:
	}
	awaitDiscardOutcomes(t, rig, 0, 0, 0)
}
