package main

import (
	"encoding/json"
	"math"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// consumerResumeRegistration is the registration body of a session in consumer mode at epoch
// asking to resume after stream sequence seq of stream streamID, as the plugin sends it when it
// comes back (packages/envoy-client/src/consumer-delivery.ts, registration).
func consumerResumeRegistration(sessionID, epoch, streamID string, seq uint64) string {
	body, err := json.Marshal(map[string]any{
		"session_id":      sessionID,
		"self_subscribed": true,
		"topics":          []string{},
		"delivery": map[string]any{
			"consumer": true,
			"epoch":    epoch,
			"resume":   map[string]any{"stream_id": streamID, "seq": seq},
		},
	})
	if err != nil {
		panic(err)
	}
	return string(body)
}

// A session that took and acked messages and then deregistered — which deletes its consumer —
// comes back with the resume point its plugin holds, the highest stream sequence it wrote. Every
// message stored while it was away is relayed to it once, and nothing it had acked is relayed
// again: the consumer is created at the sequence after that point.
func TestSessionConsumerResumePointAfterADeregistrationDeliversOnlyWhatWasStoredWhileItWasAway(t *testing.T) {
	t.Parallel()
	rig := newRelayRigPatient(t)
	const sessionID = "ses_resume_after_deregister"
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))

	var acked []contracts.Envelope
	var wrote uint64
	for range 2 {
		item, seq := rig.storeEvent(t, agent)
		acked = append(acked, item)
		wrote = seq
	}
	requireFrames(t, standIn.receive(t, len(acked)), acked...)
	awaitAcked(t, rig.consumers, sessionID, wrote)

	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	rig.deregister(t, sessionID, "")
	rig.awaitNoConsumer(t, sessionID)
	var away []contracts.Envelope
	for range 2 {
		item, _ := rig.storeEvent(t, agent)
		away = append(away, item)
	}

	rig.subscribe(t, consumerResumeRegistration(sessionID, "epoch-2", rig.streamID(t), wrote))

	requireFrames(t, standIn.receive(t, len(away)), away...)
	rig.noneThroughMarker(t, standIn, sessionID)
}

// A registration whose resume point is below the stream's first sequence is answered gap: true:
// what its consumer would have delivered from that point has aged out of the stream or been
// discarded, and the session is told so rather than left to believe it was given everything.
func TestSessionConsumerResumePointBelowTheStreamsFirstSequenceIsAnsweredAGap(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_resume_gap"
	agent := contracts.LegacyAgentSubject(sessionID)
	gone := rig.store(t, agent)
	kept := rig.store(t, agent)
	if err := rig.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: kept}); err != nil {
		t.Fatalf("purge the stream below %d: %v", kept, err)
	}

	answer := rig.subscribe(t, consumerResumeRegistration(sessionID, "e", rig.streamID(t), gone-1))

	if answer.Delivery == nil || answer.Delivery.Mode != "consumer" {
		t.Fatalf("answer %s, want delivery mode consumer", answer.raw)
	}
	if answer.Delivery.Gap == nil || !*answer.Delivery.Gap {
		t.Fatalf("answer %s, want gap true: the consumer starts at %d, below the stream's first sequence %d", answer.raw, gone, kept)
	}
	if start := rig.startSeq(t, sessionID); start != gone {
		t.Fatalf("the consumer of %s starts at %d, want %d, the sequence after its resume point", sessionID, start, gone)
	}
}

// A session that received nothing and acked nothing holds no resume point of its own: all it has
// is the floor its registration's answer gave it, the sequence its consumer was created at
// (consumer_start). Its next registration asks to resume at that start less one, which creates
// the consumer again exactly where the first one stood, so a message stored while the session was
// away reaches it — where a registration with no resume point at all would start at the stream's
// end and never deliver it.
func TestSessionConsumerStartTheAnswerCarriesIsWhereASessionThatReceivedNothingComesBack(t *testing.T) {
	t.Parallel()
	rig := newRelayRig(t)
	const sessionID = "ses_resume_consumer_start"
	// Another session's message, so the consumer's start is above the stream's first sequence
	// and a floor of consumer_start - 1 names a message of the stream.
	rig.store(t, contracts.LegacyAgentSubject("ses_resume_bystander"))
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)

	first := rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))

	if first.Delivery == nil || first.Delivery.Mode != "consumer" {
		t.Fatalf("answer %s, want delivery mode consumer", first.raw)
	}
	if first.Delivery.ConsumerStart == 0 {
		t.Fatalf("answer %s carries no consumer_start: a session that receives nothing has no other floor to come back with", first.raw)
	}
	if start := rig.startSeq(t, sessionID); first.Delivery.ConsumerStart != start {
		t.Fatalf("the answer carries consumer_start %d, want %d, the sequence its consumer was created at", first.Delivery.ConsumerStart, start)
	}
	// It is handed nothing: the floor below is all it has.
	rig.requireNothingToDeliver(t, sessionID)

	rig.deregister(t, sessionID, "")
	// The delete runs after the answer, and this row is about what the registration below finds
	// once it has run: the consumer gone and its floor on the resume lane.
	rig.awaitNoConsumer(t, sessionID)
	away, awaySeq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	rig.subscribe(t, consumerResumeRegistration(sessionID, "epoch-2", rig.streamID(t), first.Delivery.ConsumerStart-1))

	if start := rig.startSeq(t, sessionID); start != first.Delivery.ConsumerStart {
		t.Fatalf("the consumer of %s starts again at %d, want %d, the start its first answer carried", sessionID, start, first.Delivery.ConsumerStart)
	}
	frames := standIn.receive(t, 1)
	requireFrames(t, frames, away)
	if frames[0].seq != awaySeq {
		t.Fatalf("the frame carries stream sequence %d, want %d, the message stored while the session was away", frames[0].seq, awaySeq)
	}
}

// The rollout guard: the listener's deletes meet sessions whose plugin predates the
// consumer_start floor, since the hub is pinned before a fleet's sessions relaunch on a new
// pi-envoy or claude-envoy. Such a session has received nothing, so it holds no resume point of
// its own and its registration carries none, and the listener alone keeps its position: the
// floor recorded on the stream before the delete (bus.SessionResumeSubject) is where its next
// consumer is created. Without that record the consumer would start at the stream's end and
// every message stored while the session was away would be lost to it.
//
// The messages below are a followed issue topic's and the session's own inbox, which is where a
// role message reaches a holder too: the listener forwards a role message onto the holder's
// agent subject, which the stream stores, where the role lane itself is core NATS and in no
// consumer's filter.
func TestASessionWhosePluginSendsNoResumePointLosesNothingToTheDelete(t *testing.T) {
	t.Parallel()
	rig := newRelayRigPatient(t)
	const sessionID = "ses_resume_old_plugin"
	const followed = "notifications.dispatch.issue.INFRA-2365.comment"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", followed))
	// It is handed nothing at all, which is the population this guard is for.
	rig.requireNothingToDeliver(t, sessionID)

	rig.deregister(t, sessionID, "")
	rig.awaitNoConsumer(t, sessionID)
	onTopic, topicSeq := rig.storeEvent(t, followed)
	toSession, sessionSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))

	// The old plugin's registration: a consumer, and no resume point of any kind.
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2", followed))

	frames := standIn.receive(t, 2)
	requireFrames(t, frames, onTopic, toSession)
	if frames[0].seq != topicSeq || frames[1].seq != sessionSeq {
		t.Fatalf("the frames carry stream sequences %d and %d, want %d and %d, the two messages stored while the session was away",
			frames[0].seq, frames[1].seq, topicSeq, sessionSeq)
	}
	rig.noneThroughMarker(t, standIn, sessionID)
}

// requireNothingToDeliver checks the consumer after the registration's answer, without giving
// the plugin a resume point. The consumer has delivered nothing, has nothing pending for its
// filter, and has nothing awaiting an ack. It can only deliver a message stored after this read,
// and the test stores none for the session before deregistration.
func (rig *relayRig) requireNothingToDeliver(t *testing.T, sessionID string) {
	t.Helper()
	info, err := rig.consumers.Info(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	if info.Delivered.Consumer != 0 || info.NumPending != 0 || info.NumAckPending != 0 {
		t.Fatalf("the consumer of %s has Delivered.Consumer=%d, NumPending=%d, NumAckPending=%d; want all zero",
			sessionID, info.Delivered.Consumer, info.NumPending, info.NumAckPending)
	}
}

// requireSessionDeliveryCount checks the server's counter without sending a marker frame.
func (rig *relayRig) requireSessionDeliveryCount(t *testing.T, sessionID string, want uint64) {
	t.Helper()
	info, err := rig.consumers.Info(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	if n := info.Delivered.Consumer; n != want {
		t.Fatalf("the consumer of %s delivered %d messages, want %d", sessionID, n, want)
	}
}

// A resume point of another stream is answered a gap even when its sequence is held here. It
// still starts the consumer at the first message stored for the session, not after that sequence.
// A resume point of this stream and one with no stream_id are the controls: neither reads a gap.
func TestAResumeFromAnotherStreamIDIsAnsweredAsAGap(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	rig.store(t, contracts.LegacyAgentSubject("ses_other_stream_gap_bystander"))
	streamID := rig.streamID(t)

	for _, tc := range []struct {
		name, sessionID, streamID string
		wantGap                   bool
	}{
		{"another stream", "ses_gap_another_stream", "another-stream", true},
		{"this stream", "ses_gap_current_stream", streamID, false},
		{"no stream id", "ses_gap_no_stream_id", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := contracts.LegacyAgentSubject(tc.sessionID)
			first := rig.store(t, agent)
			resume := rig.store(t, agent)
			rig.store(t, agent)

			streamIDField := ""
			if tc.streamID != "" {
				streamIDField = `"stream_id":"` + tc.streamID + `",`
			}
			answer := rig.subscribe(t, `{"session_id":"`+tc.sessionID+`","self_subscribed":true,"topics":[],
				"delivery":{"consumer":true,"epoch":"e","resume":{`+streamIDField+`"seq":`+jsonUint(resume)+`}}}`)

			if answer.Delivery == nil || answer.Delivery.Mode != "consumer" {
				t.Fatalf("answer %s, want delivery mode consumer", answer.raw)
			}
			if answer.Delivery.Gap == nil || *answer.Delivery.Gap != tc.wantGap {
				t.Errorf("answer %s, want gap %t for a resume point with %s", answer.raw, tc.wantGap, tc.name)
			}
			wantStart := first
			if tc.streamID == streamID {
				wantStart = resume + 1
			}
			if answer.Delivery.ConsumerStart != wantStart {
				t.Errorf("answer %s, want consumer_start %d", answer.raw, wantStart)
			}
			if start := rig.startSeq(t, tc.sessionID); start != wantStart {
				t.Errorf("the consumer of %s starts at %d, want %d", tc.sessionID, start, wantStart)
			}
		})
	}
}

// A resume point past the stream's end is answered a gap when create clamps its start to the
// stream's first sequence; the largest sequence, which has no successor, is past the end too. A
// resume point inside the stream starts after it and reads no gap.
func TestAResumeBeyondTheStreamsEndIsAnsweredAsAGap(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	for range 5 {
		rig.store(t, contracts.LegacyAgentSubject("ses_beyond_end_gap_bystander"))
	}
	first, lastSeq := rig.streamSeqs(t)
	streamID := rig.streamID(t)

	for _, tc := range []struct {
		name, sessionID   string
		resume, wantStart uint64
		wantGap           bool
	}{
		{"past the end", "ses_gap_beyond_end", lastSeq + pastTheEnd, first, true},
		{"at the largest sequence", "ses_gap_max_seq", math.MaxUint64, first, true},
		{"inside the stream", "ses_gap_inside_stream", lastSeq - 2, lastSeq - 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := rig.subscribe(t, consumerResumeRegistration(tc.sessionID, "e", streamID, tc.resume))

			if answer.Delivery == nil || answer.Delivery.Mode != "consumer" {
				t.Fatalf("answer %s, want delivery mode consumer", answer.raw)
			}
			if answer.Delivery.Gap == nil || *answer.Delivery.Gap != tc.wantGap {
				t.Errorf("answer %s, want gap %t for a resume point %s", answer.raw, tc.wantGap, tc.name)
			}
			if answer.Delivery.ConsumerStart != tc.wantStart {
				t.Errorf("answer %s, want consumer_start %d", answer.raw, tc.wantStart)
			}
			if start := rig.startSeq(t, tc.sessionID); start != tc.wantStart {
				t.Errorf("the consumer of %s starts at %d, want %d", tc.sessionID, start, tc.wantStart)
			}
		})
	}
}
