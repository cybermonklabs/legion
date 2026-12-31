package main

import (
	"bytes"
	"slices"
	"strconv"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func nextMsgFrame(t *testing.T, client *relaySocketClient) relayFrameRead {
	t.Helper()
	for {
		if frame := client.next(listenerWaitBound(t)); frame.Op == "msg" {
			return frame
		}
	}
}

func TestAnEdgeSessionGetsTheDispatchEventItsOwningRelayProjects(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session = "ses_projected_dispatch_event"
	own := contracts.LegacyAgentSubject(session)
	rig.owner.relays.repositories = &edgeRepositories{withheld: newEdgeWithheldCounter(metrics.New())}
	rig.owner.deps.consumers.admissions.admit(session, []string{relaySocketProject})
	rig.owner.subscribe(t, consumerRegistration(session, "epoch-1"))
	client, _ := rig.open(t, session)
	client.subscribeOwn(session)

	hidden := relaySocketOtherProject + "-2"
	// A Dispatch copy on a session subject carries a class, and a copy stored by hand has no delivery
	// epoch, so it is a deliberate one in the broker form; a classless one the relay keeps owed.
	data := deliberateFrame(t, routed(t, issueEvent(relaySocketProject, "issue.updated", model.IssueEventPayload{Issue: model.Issue{
		Key: relaySocketProject + "-1", Title: "The session's issue", Status: "todo", Parent: &hidden,
	}}), own, ""))
	ack, err := rig.owner.harness.client.JS().Publish(own, data)
	if err != nil {
		t.Fatalf("store the event on %s: %v", own, err)
	}
	marker, markerSeq := rig.owner.storeEvent(t, own)

	frame := nextMsgFrame(t, client)
	got := frame.data(t)
	if seq := frame.Headers[bus.RelayHeaderStreamSeq]; !slices.Equal(seq, []string{strconv.FormatUint(ack.Sequence, 10)}) {
		t.Fatalf("the host's first frame is at stream sequence %v (%.300s), want the Dispatch event at %d before the marker at %d", seq, got, ack.Sequence, markerSeq)
	}
	if bytes.Equal(got, data) || bytes.Contains(got, []byte(hidden)) || !bytes.Contains(got, []byte("issue.updated")) {
		t.Errorf("the host got %.400s, want the event projected without %s", got, hidden)
	}
	client.pub(frame.Reply, bus.RelayReplyDone)
	if next := envelopeOf(t, nextMsgFrame(t, client)); next.EventID != marker.EventID {
		t.Errorf("the host's next frame is %s, want the marker %s", next.EventID, marker.EventID)
	}
}

func TestAStoredMessagesOwnStoredSubjectHeaderNeverReachesTheSocket(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session, other = "ses_forged_stored_subject", "ses_forged_stored_subject_other"
	own := contracts.LegacyAgentSubject(session)
	rig.owner.subscribe(t, consumerRegistration(session, "epoch-1"))
	client, _ := rig.open(t, session)
	client.subscribeOwn(session)

	item := listenerTestEnvelope(own, "forged-stored-subject")
	msg := natsgo.NewMsg(own)
	msg.Header.Set(bus.RelayHeaderScopeSubject, native.NoticePrefix+relaySocketProject+"."+other)
	msg.Data = marshalListenerEnvelope(t, item)
	if _, err := rig.owner.harness.client.JS().PublishMsg(msg); err != nil {
		t.Fatalf("store the message with its own %s: %v", bus.RelayHeaderScopeSubject, err)
	}
	marker, _ := rig.owner.storeEvent(t, own)

	frame := nextMsgFrame(t, client)
	if got := envelopeOf(t, frame); got.EventID != item.EventID {
		t.Fatalf("the host's first frame is %s, want %s, which is stored on its agent subject and judged there (marker %s)", got.EventID, item.EventID, marker.EventID)
	}
	if named, ok := frame.Headers[bus.RelayHeaderScopeSubject]; ok {
		t.Errorf("the host's frame carries %s %v, want none", bus.RelayHeaderScopeSubject, named)
	}
}

func TestAFormCopyPastTheLimitOnlyWithItsStoredSubjectGoesAsTheNotice(t *testing.T) {
	t.Parallel()
	rig, _ := newRelayRigOnFakeClock(t)
	sessionID := "ses_" + strings.Repeat("b", 120)
	agent := contracts.LegacyAgentSubject(sessionID)
	form := native.DispatchAgentPrefix + relaySocketProject + "." + sessionID
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	maxPayload := int(rig.harness.client.Conn.MaxPayload())
	stored := len(bus.RelayHeaderScopeSubject+": \r\n") + len(form)
	if reserve := bus.RelayFrameHeaderBytes(form); reserve != bus.RelayFrameHeaderBytes(agent)+stored {
		t.Fatalf("the bus reserves %d bytes for a frame of %s, want the %d of its agent subject's frame and the %d of its stored subject's line", reserve, form, bus.RelayFrameHeaderBytes(agent), stored)
	}
	whole, wholeSeq := storeSized(t, rig, form, maxPayload-bus.RelayFrameHeaderBytes(form))
	past, pastSeq := storeSized(t, rig, form, maxPayload-bus.RelayFrameHeaderBytes(agent))
	after, _ := rig.storeEvent(t, agent)

	frames := standIn.receive(t, 3)
	requireFrames(t, frames, whole, noticeEventOf(t, rig, pastSeq), after)
	if got := frames[0].msg.Header; got.Get(bus.RelayHeaderSubject) != agent || got.Get(bus.RelayHeaderScopeSubject) != form {
		t.Errorf("the whole copy at %d shows %s %q and %s %q, want %s and %s", wholeSeq, bus.RelayHeaderSubject, got.Get(bus.RelayHeaderSubject), bus.RelayHeaderScopeSubject, got.Get(bus.RelayHeaderScopeSubject), agent, form)
	}
	if size := bus.MessageBytes(frames[0].msg); size > maxPayload {
		t.Errorf("the whole copy's frame takes %d bytes, past the max payload of %d", size, maxPayload)
	}
	requireTooLargePayload(t, frames[1], past, form, pastSeq, maxPayload-bus.RelayFrameHeaderBytes(agent), int64(maxPayload))
	if _, ok := frames[2].msg.Header[bus.RelayHeaderScopeSubject]; ok {
		t.Errorf("the frame of a message stored on the agent subject names %s %q, want none", bus.RelayHeaderScopeSubject, frames[2].msg.Header.Get(bus.RelayHeaderScopeSubject))
	}
}
