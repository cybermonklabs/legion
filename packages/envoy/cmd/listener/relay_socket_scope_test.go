package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	scopeSubjectHeader  = "Envoy-Scope-Subject"
	scopeSubjectRefusal = "scope_subject"
)

func hostFrameNamesScope(frame relayFrameRead) []string {
	var named []string
	for key := range frame.Headers {
		if strings.EqualFold(key, scopeSubjectHeader) {
			named = append(named, key)
		}
	}
	return named
}

func TestTheSocketRefusesAScopeSubjectItCannotTrustAndOwesItsGap(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	owner, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect bus: %v", err)
	}
	t.Cleanup(owner.Close)
	addStreamSubject(t, owner.JS(), native.NoticePrefix+">")
	streamID, err := owner.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream's identity: %v", err)
	}
	rig := newRelaySocketReplica(t, url, relaySocketRigConfig{checkEvery: relaySocketTestCheck})
	met := metrics.New()
	rig.sockets.repositories = &edgeRepositories{withheld: newEdgeWithheldCounter(met)}
	publisher := testnats.Connect(t, url)

	for _, branch := range []string{"an ordinary frame", "a claimed notice"} {
		t.Run(branch, func(t *testing.T) {
			session := "ses_scope_refused_" + strings.ReplaceAll(branch, " ", "_")
			agent := contracts.LegacyAgentSubject(session)
			projectAgent := contracts.AgentSubject(relaySocketProject, session)
			form := native.NoticePrefix + relaySocketProject + "." + session
			client, _ := rig.open(t, session)
			client.subscribeOwn(session)
			reply := relayFrameReceipt(session)
			answers := make(chan *natsgo.Msg, 4)
			if _, err := publisher.ChanSubscribe(reply, answers); err != nil {
				t.Fatalf("watch the frames' receipts: %v", err)
			}
			if err := publisher.FlushWithContext(testwait.Context(t)); err != nil {
				t.Fatalf("flush the receipts' watch: %v", err)
			}
			data := func(shown string) ([]byte, uint64) {
				t.Helper()
				original := marshalListenerEnvelope(t, listenerTestEnvelope(shown, "scope-refused-"+id.New()))
				ack, err := owner.JS().Publish(shown, original)
				if err != nil {
					t.Fatalf("store a message on %s: %v", shown, err)
				}
				if branch == "an ordinary frame" {
					return original, ack.Sequence
				}
				notice, _, err := relayTooLargeNotice(bus.SessionMessage{StreamSeq: ack.Sequence, Subject: shown, Data: original}, streamID, 1<<20+1, 1<<20, 1<<20, relayNoticeTestIssuedAt)
				if err != nil {
					t.Fatalf("build the notice of the message at %d: %v", ack.Sequence, err)
				}
				return notice, ack.Sequence
			}
			next := func(gap bool) {
				t.Helper()
				item := listenerTestEnvelope(agent, "scope-refused-next-"+id.New())
				payload := marshalListenerEnvelope(t, item)
				ack, err := owner.JS().Publish(agent, payload)
				if err != nil {
					t.Fatalf("store the next message: %v", err)
				}
				header := bus.RelayFrameHeader(agent, ack.Sequence, streamID, 1, time.Now(), false, bus.RelayGapRetention)
				if err := publisher.PublishMsg(&natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: reply, Header: header, Data: payload}); err != nil {
					t.Fatalf("publish the next frame: %v", err)
				}
				frame := nextMsgFrame(t, client)
				if got := envelopeOf(t, frame); got.EventID != item.EventID {
					t.Fatalf("the host's next frame carries %s, want %s", got.EventID, item.EventID)
				}
				want := []string(nil)
				if gap {
					want = []string{"true"}
				}
				if got := natsgo.Header(frame.Headers).Values(bus.RelayHeaderGap); !slices.Equal(got, want) {
					t.Errorf("the frame after the refused one carries %s %q, want %q: the refused frame's gap is owed to it", bus.RelayHeaderGap, got, want)
				}
				client.pub(frame.Reply, bus.RelayReplyDone)
				select {
				case answer := <-answers:
					if string(answer.Data) != bus.RelayReplyDone || answer.Header.Get(relayHeaderWithheld) != "" {
						t.Fatalf("the next frame was answered %q (withheld %q), want the host's done", answer.Data, answer.Header.Get(relayHeaderWithheld))
					}
				case <-time.After(listenerWaitBound(t)):
					t.Fatal("the host's answer to the next frame never reached the relay's receipt subject")
				}
			}
			for _, row := range []struct {
				name  string
				shown string
				scope func(natsgo.Header)
			}{
				{"named twice", agent, func(h natsgo.Header) { h[scopeSubjectHeader] = []string{form, form} }},
				{"named in another case", agent, func(h natsgo.Header) { h["Envoy-Scope-subject"] = []string{form} }},
				{"named in its own case and another", agent, func(h natsgo.Header) {
					h[scopeSubjectHeader] = []string{form}
					h["ENVOY-SCOPE-SUBJECT"] = []string{form}
				}},
				{"empty", agent, func(h natsgo.Header) { h[scopeSubjectHeader] = []string{""} }},
				{"a subject that is neither a form nor a project agent subject", agent, func(h natsgo.Header) {
					h[scopeSubjectHeader] = []string{"notifications.dispatch.issue." + relaySocketProject + "-1.comment.created"}
				}},
				{"a three-token agent subject", agent, func(h natsgo.Header) {
					h[scopeSubjectHeader] = []string{contracts.LegacyAgentSubject("ses_scope_refused_previous")}
				}},
				{"a form's prefix naming no session", agent, func(h natsgo.Header) { h[scopeSubjectHeader] = []string{native.NoticePrefix + relaySocketProject} }},
				{"the frame's own Envoy-Subject", projectAgent, func(h natsgo.Header) { h[scopeSubjectHeader] = []string{projectAgent} }},
			} {
				for _, gap := range []bool{false, true} {
					before := withheldCount(t, met, scopeSubjectRefusal)
					payload, seq := data(row.shown)
					header := bus.RelayFrameHeader(row.shown, seq, streamID, 1, time.Now(), gap, bus.RelayGapRetention)
					row.scope(header)
					if err := publisher.PublishMsg(&natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: reply, Header: header, Data: payload}); err != nil {
						t.Fatalf("%s, gap %t: publish the frame: %v", row.name, gap, err)
					}
					select {
					case answer := <-answers:
						if string(answer.Data) != bus.RelayReplyDone || answer.Header.Get(relayHeaderAnswerReason) != scopeSubjectRefusal {
							t.Fatalf("%s, gap %t: the socket answered %q with reason %q, want done with %s", row.name, gap, answer.Data, answer.Header.Get(relayHeaderAnswerReason), scopeSubjectRefusal)
						}
					case frame := <-client.frames:
						t.Fatalf("%s, gap %t: the socket delivered the frame to its host: %s", row.name, gap, frame.raw)
					case <-time.After(listenerWaitBound(t)):
						t.Fatalf("%s, gap %t: the socket neither answered the frame nor delivered it", row.name, gap)
					}
					if got := withheldCount(t, met, scopeSubjectRefusal); got != before+1 {
						t.Errorf("%s, gap %t: the socket counted %d refusals under %s, want %d", row.name, gap, got, scopeSubjectRefusal, before+1)
					}
					next(gap)
				}
			}
			payload, seq := data(agent)
			header := bus.RelayFrameHeader(agent, seq, streamID, 1, time.Now(), false, bus.RelayGapRetention)
			header[scopeSubjectHeader] = []string{form}
			if branch == "an ordinary frame" {
				if err := publisher.PublishMsg(&natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: reply, Header: header, Data: payload}); err != nil {
					t.Fatalf("publish the frame of the session's own form: %v", err)
				}
				frame := nextMsgFrame(t, client)
				if named := hostFrameNamesScope(frame); len(named) > 0 {
					t.Errorf("the host's frame names %v, want the socket to strip every case of %s", named, scopeSubjectHeader)
				}
				client.pub(frame.Reply, bus.RelayReplyDone)
			}
		})
	}
}
