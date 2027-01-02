package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/newidentity"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type toldSession struct {
	streamID string
	position uint64
	gapTold  bool
	told     int
}

func (s *toldSession) names(streamID string) {
	if streamID == s.streamID {
		return
	}
	if s.position != 0 {
		s.told++
	}
	s.streamID, s.position = streamID, 0
}

func (s *toldSession) takes(frame relayedFrame) {
	if frame.msg.Header.Get(bus.RelayHeaderGap) == "true" && !s.gapTold {
		s.told++
	}
	s.gapTold = false
	s.names(frame.msg.Header.Get(bus.RelayHeaderStreamID))
	s.position = max(s.position, frame.seq)
}

func (s *toldSession) registers(t *testing.T, rig *relayRig, sessionID string) {
	t.Helper()
	delivery := map[string]any{"consumer": true, "epoch": "epoch-1"}
	if s.position != 0 {
		delivery["resume"] = map[string]any{"stream_id": s.streamID, "seq": s.position}
	}
	body, err := json.Marshal(map[string]any{"session_id": sessionID, "self_subscribed": true, "topics": []string{}, "delivery": delivery})
	if err != nil {
		t.Fatal(err)
	}
	answer := rig.subscribe(t, string(body))
	t.Logf("registration %s answers %s", body, answer.raw)
	before := s.told
	s.names(answer.Delivery.StreamID)
	if gap := answer.Delivery.Gap; gap != nil && *gap {
		s.told, s.gapTold = before+1, true
	}
	if answer.Delivery.ConsumerStart > 1 {
		s.position = max(s.position, answer.Delivery.ConsumerStart-1)
	}
}

func listenerAgain(t *testing.T, rig *relayRig) *relayRig {
	t.Helper()
	testwait.Returns(t, "the listener to stop", func() { rig.relays.stop(testwait.Context(t)) })
	started := newRelayRigUnownedOn(t, relayRigClient(t, rig.url), rig.url, relayPauseFirst, relayPauseMax)
	started.relays.setOwned(endlessTerm())
	return started
}

func TestASessionOnTodaysPathWhereFanoutsStoresGetNewIdentities(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, lost string
		told       int
	}{
		{"the log lost messages", bus.Stream, 1},
		{"the mailboxes alone lost messages", native.MailboxStream, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := newRelayRig(t)
			const sessionID = "ses_new_identity"
			agent := contracts.LegacyAgentSubject(sessionID)
			if _, err := rig.harness.client.JS().AddStream(&natsgo.StreamConfig{
				Name: native.MailboxStream, Subjects: []string{native.SessionMailboxPrefix + ">"}, Metadata: map[string]string{bus.StreamIDMetadataKey: "mailboxes"},
			}); err != nil {
				t.Fatal(err)
			}
			standIn, told := startSessionStandIn(t, rig.url, sessionID, nil), &toldSession{}
			takes := func(reply string, want contracts.Envelope) relayedFrame {
				t.Helper()
				frame := standIn.next(t, want)
				t.Logf("frame %d %v", frame.seq, frame.msg.Header)
				told.takes(frame)
				standIn.reply(frame, bus.RelayReplyReceived)
				if reply != "" {
					standIn.reply(frame, reply)
				}
				return frame
			}
			told.registers(t, rig, sessionID)
			first, _ := rig.storeEvent(t, agent)
			takes(bus.RelayReplyDone, first)
			unconfirmed, _ := rig.storeEvent(t, agent)
			open := takes("", unconfirmed)

			lost := map[string]string{bus.Stream: rig.streamID(t), native.MailboxStream: "mailboxes"}[c.lost]
			connection := rig.harness.client.Conn
			plan, err := newidentity.Read(testwait.Context(t), newidentity.Hub{Log: connection, Mailboxes: connection, Notes: func(context.Context) ([]newidentity.Note, error) {
				return []newidentity.Note{{Key: "sign.0", Revision: 1, NotedAt: time.Now(), Sign: native.FanoutSign{Store: lost + ".loss", Seq: 1, StoredAt: uint64(time.Now().UnixMilli())}}}, nil
			}})
			if err != nil {
				t.Fatal(err)
			}
			if err := plan.Write(testwait.Context(t), func(newidentity.Renewal) {}); err != nil {
				t.Fatal(err)
			}

			standIn.reply(open, bus.RelayReplyNak)
			takes(bus.RelayReplyDone, unconfirmed)
			for round := range 4 {
				if round == 1 {
					rig = listenerAgain(t, rig)
				}
				next, _ := rig.storeEvent(t, agent)
				takes(bus.RelayReplyDone, next)
				told.registers(t, rig, sessionID)
			}
			rig.noneThroughMarker(t, standIn, sessionID)
			if told.told != c.told {
				t.Errorf("the session is told %d times that mail may be missing, want %d", told.told, c.told)
			}
		})
	}
}
