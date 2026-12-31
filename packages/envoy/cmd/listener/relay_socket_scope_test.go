package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	natsgo "github.com/nats-io/nats.go"
)

const (
	scopeSubjectHeader  = "Envoy-Scope-Subject"
	scopeSubjectRefusal = "scope_subject"
	scopeNoticeLimit    = 4 << 10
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
	rig := newRelaySocketReplica(t, url, relaySocketRigConfig{checkEvery: relaySocketTestCheck, connectOptions: []bus.ConnectOption{bus.WithMaxPayloadCap(scopeNoticeLimit)}})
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
			if err := publisher.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the receipts' watch: %v", err)
			}
			stored := func(shown, origin string) ([]byte, uint64) {
				t.Helper()
				item := listenerTestEnvelope(shown, "scope-refused-"+id.New())
				if branch == "a claimed notice" {
					item.PayloadSummary = strings.Repeat("s", scopeNoticeLimit)
				}
				original := marshalListenerEnvelope(t, item)
				msg := &natsgo.Msg{Subject: shown, Header: natsgo.Header{}, Data: original}
				if origin != "" {
					msg.Header.Set(native.HeaderOriginSubject, origin)
				}
				ack, err := owner.JS().PublishMsg(msg)
				if err != nil {
					t.Fatalf("store a message on %s: %v", shown, err)
				}
				return original, ack.Sequence
			}
			frameData := func(shown string, original []byte, seq uint64, header natsgo.Header) []byte {
				t.Helper()
				if branch == "an ordinary frame" {
					return original
				}
				headerBytes := int64(bus.MessageBytes(&natsgo.Msg{Header: header}))
				if frame := int64(len(original)) + headerBytes; frame <= scopeNoticeLimit {
					t.Fatalf("UNKNOWN: the message at %d reaches the session in a frame of %d bytes, which the max payload of %d takes: it is no message too large to relay", seq, frame, scopeNoticeLimit)
				}
				notice, _, err := newTooLargeMessage(bus.SessionMessage{StreamSeq: seq, Subject: shown, Data: original}, streamID,
					int64(len(original))+headerBytes, scopeNoticeLimit, relayNoticeTestIssuedAt).fitting(scopeNoticeLimit - headerBytes)
				if err != nil {
					t.Fatalf("build the notice of the message at %d: %v", seq, err)
				}
				return notice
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
				name   string
				shown  string
				scope  func(natsgo.Header)
				reason string
			}{
				{"named twice", agent, func(h natsgo.Header) { h[scopeSubjectHeader] = []string{form, form} }, scopeSubjectRefusal},
				{"named in another case", agent, func(h natsgo.Header) { h["Envoy-Scope-subject"] = []string{form} }, scopeSubjectRefusal},
				{"named in its own case and another", agent, func(h natsgo.Header) {
					h[scopeSubjectHeader] = []string{form}
					h["ENVOY-SCOPE-SUBJECT"] = []string{form}
				}, scopeSubjectRefusal},
				{"empty", agent, func(h natsgo.Header) { h[scopeSubjectHeader] = []string{""} }, scopeSubjectRefusal},
				{"a subject no listener's forward was first published on", agent, func(h natsgo.Header) {
					h[scopeSubjectHeader] = []string{"notifications.dispatch.issue." + relaySocketProject + "-1.comment.created"}
				}, scopeSubjectRefusal},
				{"a role subject that names no project", agent, func(h natsgo.Header) {
					h[scopeSubjectHeader] = []string{contracts.RoleTopicPrefix + "reviewer"}
				}, scopeSubjectRefusal},
				{"a role subject of a project the socket holds, with an empty last token", agent, func(h natsgo.Header) {
					h[scopeSubjectHeader] = []string{contracts.RoleTopicPrefix + relaySocketProject + "."}
				}, scopeSubjectRefusal},
				{"a wildcard over the roles of a project the socket holds", agent, func(h natsgo.Header) {
					h[scopeSubjectHeader] = []string{contracts.RoleTopicPrefix + relaySocketProject + ".*"}
				}, scopeSubjectRefusal},
				{"an agent subject with a space in its session", agent, func(h natsgo.Header) {
					h[scopeSubjectHeader] = []string{contracts.AgentTopicPrefix + "bad id"}
				}, scopeSubjectRefusal},
				{"a form's prefix naming no session", agent, func(h natsgo.Header) { h[scopeSubjectHeader] = []string{native.NoticePrefix + relaySocketProject} }, scopeSubjectRefusal},
				{"the frame's own Envoy-Subject", projectAgent, func(h natsgo.Header) { h[scopeSubjectHeader] = []string{projectAgent} }, scopeSubjectRefusal},
				{"a project agent subject beside another project's agent subject, which no origin is trusted on", contracts.AgentSubject(relaySocketOtherProject, session), func(h natsgo.Header) {
					h[scopeSubjectHeader] = []string{projectAgent}
				}, scopeSubjectRefusal},
				{"no scope subject on a frame shown under a per-session form", form, func(natsgo.Header) {}, withheldShownFormSubject},
			} {
				for _, gap := range []bool{false, true} {
					before := withheldCount(t, met, row.reason)
					original, seq := stored(row.shown, "")
					header := bus.RelayFrameHeader(row.shown, seq, streamID, 1, time.Now(), gap, bus.RelayGapRetention)
					row.scope(header)
					if err := publisher.PublishMsg(&natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: reply, Header: header, Data: frameData(row.shown, original, seq, header)}); err != nil {
						t.Fatalf("%s, gap %t: publish the frame: %v", row.name, gap, err)
					}
					select {
					case answer := <-answers:
						if string(answer.Data) != bus.RelayReplyDone || answer.Header.Get(relayHeaderAnswerReason) != row.reason {
							t.Fatalf("%s, gap %t: the socket answered %q with reason %q, want done with %s", row.name, gap, answer.Data, answer.Header.Get(relayHeaderAnswerReason), row.reason)
						}
					case frame := <-client.frames:
						t.Errorf("%s, gap %t: the socket delivered the frame to its host: %.300s", row.name, gap, frame.raw)
						client.pub(frame.Reply, bus.RelayReplyDone)
						select {
						case <-answers:
						case <-time.After(listenerWaitBound(t)):
							t.Fatalf("%s, gap %t: the host's answer to the delivered frame never reached the relay's receipt subject", row.name, gap)
						}
						continue
					case <-time.After(listenerWaitBound(t)):
						t.Fatalf("%s, gap %t: the socket neither answered the frame nor delivered it", row.name, gap)
					}
					if got := withheldCount(t, met, row.reason); got != before+1 {
						t.Errorf("%s, gap %t: the socket counted %d refusals under %s, want %d", row.name, gap, got, row.reason, before+1)
					}
					next(gap)
				}
			}
			original, seq := stored(agent, form)
			header := bus.RelayFrameHeader(agent, seq, streamID, 1, time.Now(), false, bus.RelayGapRetention)
			header[scopeSubjectHeader] = []string{form}
			if err := publisher.PublishMsg(&natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: reply, Header: header, Data: frameData(agent, original, seq, header)}); err != nil {
				t.Fatalf("publish the frame of a copy first published on the session's own form: %v", err)
			}
			frame := nextMsgFrame(t, client)
			if named := hostFrameNamesScope(frame); len(named) > 0 {
				t.Errorf("the host's frame names %v, want the socket to strip every case of %s", named, scopeSubjectHeader)
			}
			client.pub(frame.Reply, bus.RelayReplyDone)
		})
	}
}
