package main

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

func consumerResumeRegistration(sessionID, epoch, streamID string, seq uint64, topics ...string) string {
	body, err := json.Marshal(map[string]any{
		"session_id":      sessionID,
		"self_subscribed": true,
		"topics":          append([]string{}, topics...),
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

func TestSessionConsumerStartTheAnswerCarriesIsWhereASessionThatReceivedNothingComesBack(t *testing.T) {
	t.Parallel()
	rig := newRelayRig(t)
	const sessionID = "ses_resume_consumer_start"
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
	rig.requireNothingToDeliver(t, sessionID)

	rig.deregister(t, sessionID, "")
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

func TestASessionWhosePluginSendsNoResumePointLosesNothingToTheDelete(t *testing.T) {
	t.Parallel()
	rig := newRelayRigPatient(t)
	const sessionID = "ses_resume_old_plugin"
	const followed = "notifications.dispatch.issue.INFRA-2365.comment"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", followed))
	rig.requireNothingToDeliver(t, sessionID)

	rig.deregister(t, sessionID, "")
	rig.awaitNoConsumer(t, sessionID)
	onTopic, topicSeq := rig.storeEvent(t, followed)
	toSession, sessionSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))

	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2", followed))

	frames := standIn.receive(t, 2)
	requireFrames(t, frames, onTopic, toSession)
	if frames[0].seq != topicSeq || frames[1].seq != sessionSeq {
		t.Fatalf("the frames carry stream sequences %d and %d, want %d and %d, the two messages stored while the session was away",
			frames[0].seq, frames[1].seq, topicSeq, sessionSeq)
	}
	rig.noneThroughMarker(t, standIn, sessionID)
}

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
