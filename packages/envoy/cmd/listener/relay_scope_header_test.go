package main

import (
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func scopeNames(header natsgo.Header) map[string][]string {
	named := map[string][]string{}
	for key, values := range header {
		if strings.EqualFold(key, scopeSubjectHeader) {
			named[key] = values
		}
	}
	return named
}

func TestTheRelayWritesTheScopeSubjectOnlyForAFormOrATrustedProjectOrigin(t *testing.T) {
	t.Parallel()
	rig := newRelayRig(t)
	addStreamSubject(t, rig.harness.client.JS(), native.NoticePrefix+">")
	cfg := rig.harness.config
	ctx := testwait.Context(t)
	const session, previous, holder = "ses_scope_header", "ses_scope_header_previous", "ses_scope_header_holder"
	pubRole := "PUB.scope-header"
	claimRoleFor(t, rig.harness.registry, rig.harness.sessions, holder, pubRole, nil)
	standIn := startSessionStandIn(t, rig.url, session, answerDone)
	holderStandIn := startSessionStandIn(t, rig.url, holder, answerDone)
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
	own := contracts.LegacyAgentSubject(session)
	notice := native.NoticePrefix + relaySocketProject + "." + session

	store := func(subject string, item contracts.Envelope, header natsgo.Header) bus.StoredMessage {
		t.Helper()
		msg := &natsgo.Msg{Subject: subject, Header: natsgo.Header{}, Data: marshalListenerEnvelope(t, item)}
		for key, values := range header {
			msg.Header[key] = values
		}
		if strings.HasPrefix(subject, native.NoticePrefix) {
			msg.Header.Set(natsgo.MsgIdHdr, writersID(t, native.NoticeKeptMessageID))
		}
		ack, err := rig.harness.client.JS().PublishMsg(msg)
		if err != nil {
			t.Fatalf("store a message on %s: %v", subject, err)
		}
		stored, err := rig.harness.client.NextStoredMessage(ctx, subject, ack.Sequence)
		if err != nil {
			t.Fatalf("read back the message at %d: %v", ack.Sequence, err)
		}
		return stored
	}
	handOver := func(subject string) contracts.Envelope {
		t.Helper()
		item := listenerTestEnvelope(subject, contracts.AgentSendDedupeKey(previous, id.New()))
		item.SourceSession = "ses_scope_header_sender"
		message := store(subject, item, nil)
		frame, err := readRoleFrame(message.Data)
		if err != nil {
			t.Fatalf("read the message's frame: %v", err)
		}
		if _, err := handOverDirectFrame(ctx, cfg, previous, session, frame, message); err != nil {
			t.Fatalf("hand %s's message on %s over: %v", previous, subject, err)
		}
		return item
	}
	type row struct {
		name  string
		frame func() (*sessionStandIn, contracts.Envelope)
		want  []string
	}
	ownFrame := func(subject string, header natsgo.Header) func() (*sessionStandIn, contracts.Envelope) {
		return func() (*sessionStandIn, contracts.Envelope) {
			item := listenerTestEnvelope(own, "scope-header-"+id.New())
			item.Source = "envoy"
			store(subject, item, header)
			return standIn, item
		}
	}
	forged := natsgo.Header{scopeSubjectHeader: {contracts.AgentSubject("PUB", session)}, "envoy-scope-subject": {native.NoticePrefix + "PUB." + session}}
	for _, tc := range []row{
		{"an ordinary frame on the session's agent subject", ownFrame(own, nil), nil},
		{"a role forward to its holder", func() (*sessionStandIn, contracts.Envelope) {
			subject := contracts.RoleTopicPrefix + pubRole
			item := listenerTestEnvelope(subject, "scope-header-forward-"+id.New())
			item.Role = pubRole
			if _, err := rig.harness.client.StoreCopy(ctx, contracts.LegacyAgentSubject(holder), item, bus.ForwardMsgID(item.DedupeKey, contracts.LegacyAgentSubject(holder)), bus.ForwardKeep(subject, bus.Keep{}), cfg.keepPublish); err != nil {
				t.Fatalf("store the role forward: %v", err)
			}
			return holderStandIn, item
		}, nil},
		{"a hand-over copy whose origin is the predecessor's three-token agent subject", func() (*sessionStandIn, contracts.Envelope) {
			return standIn, handOver(contracts.LegacyAgentSubject(previous))
		}, nil},
		{"a hand-over copy of a direct message on the predecessor's project agent subject", func() (*sessionStandIn, contracts.Envelope) {
			return standIn, handOver(contracts.AgentSubject(relaySocketProject, previous))
		}, []string{contracts.AgentSubject(relaySocketProject, previous)}},
		{"a hand-over copy of a direct message on the predecessor's no-project agent subject", func() (*sessionStandIn, contracts.Envelope) {
			return standIn, handOver(contracts.AgentSubject(contracts.NoProject, previous))
		}, []string{contracts.AgentSubject(contracts.NoProject, previous)}},
		{"the drained kept copy of a role-marked frame on the predecessor's project agent subject", func() (*sessionStandIn, contracts.Envelope) {
			origin := contracts.AgentSubject(relaySocketProject, previous)
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+pubRole, "scope-header-drained-"+id.New())
			item.Role = pubRole
			store(origin, item, nil)
			keepAndDrain(t, rig.harness.client, cfg, pubRole, origin, item)
			return holderStandIn, item
		}, []string{contracts.AgentSubject(relaySocketProject, previous)}},
		{"a copy on the session's own notice form", ownFrame(notice, nil), []string{notice}},
		{"a message on the session's agent subject that carries the header in two cases", ownFrame(own, forged), nil},
		{"a copy on the session's own notice form that carries the header in two cases", ownFrame(notice, forged), []string{notice}},
		{"a copy on a project agent subject whose origin header names a predecessor's form", ownFrame(contracts.AgentSubject(relaySocketProject, session),
			natsgo.Header{native.HeaderOriginSubject: {native.NoticePrefix + relaySocketProject + "." + previous}}), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			to, item := tc.frame()
			frame := testwait.Receive(t, "the frame of "+item.EventID, to.frames)
			if frame.item.EventID != item.EventID {
				t.Fatalf("the next frame carries %s, want %s", frame.item.EventID, item.EventID)
			}
			named := scopeNames(frame.msg.Header)
			var want map[string][]string
			if tc.want != nil {
				want = map[string][]string{scopeSubjectHeader: tc.want}
			}
			if len(named) != len(want) || !slices.Equal(named[scopeSubjectHeader], want[scopeSubjectHeader]) {
				t.Errorf("the relay's frame names %v, want %v", named, want)
			}
		})
	}
}

func TestASessionCoveringAnotherSessionsFormLaneGetsNoneOfItsCopies(t *testing.T) {
	t.Parallel()
	rig := newRelayRig(t)
	js := rig.harness.client.JS()
	addStreamSubject(t, js, native.NoticePrefix+">")
	const other = "ses_scope_cover_other"
	store := func(subject, topic string) contracts.Envelope {
		t.Helper()
		item := listenerTestEnvelope(topic, "scope-cover-"+id.New())
		msg := &natsgo.Msg{Subject: subject, Header: natsgo.Header{}, Data: marshalListenerEnvelope(t, item)}
		if strings.HasPrefix(subject, native.NoticePrefix) {
			msg.Header.Set(natsgo.MsgIdHdr, writersID(t, native.NoticeKeptMessageID))
		}
		if _, err := js.PublishMsg(msg); err != nil {
			t.Fatalf("store a copy on %s: %v", subject, err)
		}
		return item
	}
	for _, tc := range []struct {
		follow  string
		covered func(session string) []string
	}{
		{"notifications.dispatch.>", func(string) []string {
			return []string{contracts.DispatchIssueSubject(relaySocketProject, relaySocketProject+"-1", "comment.created")}
		}},
		{native.NoticePrefix + ">", func(session string) []string {
			return []string{native.NoticePrefix + relaySocketProject + "." + session}
		}},
	} {
		t.Run(tc.follow, func(t *testing.T) {
			session := "ses_scope_cover_" + id.New()
			standIn := startSessionStandIn(t, rig.url, session, answerDone)
			rig.subscribe(t, consumerRegistration(session, "epoch-1", tc.follow))
			otherAgent := contracts.LegacyAgentSubject(other)
			store(formSubject(t, relaySocketProject, other), contracts.AgentSubject(relaySocketProject, other))
			store(native.NoticePrefix+relaySocketProject+"."+other, otherAgent)
			var want []string
			for _, subject := range tc.covered(session) {
				want = append(want, store(subject, subject).EventID)
			}
			marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(session))
			want = append(want, marker.EventID)
			var got []string
			for _, frame := range standIn.receive(t, len(want)) {
				got = append(got, frame.item.EventID)
			}
			if !slices.Equal(got, want) {
				t.Errorf("the session following %s got %q, want the events its follow covers and the marker, %q, and none of %s's form copies", tc.follow, got, want, other)
			}
		})
	}
}
