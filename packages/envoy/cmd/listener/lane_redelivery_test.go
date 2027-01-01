package main

import (
	"math"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const laneRedeliveryAckWait = 3 * time.Second

type laneRedelivery struct {
	rig     *relayRig
	proxy   *testnats.Proxy
	standIn *sessionStandIn
	session string
	item    contracts.Envelope
	seq     uint64
	frames  []relayedFrame
}

func startLaneRedelivery(t *testing.T, session string) *laneRedelivery {
	t.Helper()
	url := testnats.URL(t)
	proxy := testnats.StartProxy(t, url)
	rig := relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, proxy.URL(), nil, nil), url, relayPauseFirst, relayPauseMax, nil)
	rig.relays.receiptWait = math.MaxInt64
	rig.relays.delivery.consumers.SetAckWait(laneRedeliveryAckWait)
	rig.relays.setOwned(endlessTerm())
	captureLaneSubjects(t, rig.harness.client.JS())
	standIn := startSessionStandIn(t, rig.url, session, answerDone)
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	first, firstSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(session))
	requireFrames(t, standIn.receive(t, 1), first)
	awaitAcked(t, rig.consumers, session, firstSeq)
	return &laneRedelivery{rig: rig, proxy: proxy, standIn: standIn, session: session}
}

func (r *laneRedelivery) store(t *testing.T, subject string, form func(nonce string) (string, error)) {
	t.Helper()
	r.item = listenerTestEnvelope(contracts.LegacyAgentSubject(r.session), "")
	r.item.Source = "envoy"
	msg := natsgo.NewMsg(subject)
	msg.Header.Set(natsgo.MsgIdHdr, writersID(t, form))
	msg.Data = marshalListenerEnvelope(t, r.item)
	ack, err := r.rig.harness.client.JS().PublishMsg(msg)
	if err != nil {
		t.Fatalf("store the writer's message on %s: %v", subject, err)
	}
	r.seq = ack.Sequence
}

func (r *laneRedelivery) next(t *testing.T) relayedFrame {
	t.Helper()
	for {
		frame := r.standIn.receive(t, 1)[0]
		if frame.seq == r.seq {
			r.frames = append(r.frames, frame)
			return frame
		}
	}
}

func (r *laneRedelivery) untilRedelivered(t *testing.T) relayedFrame {
	t.Helper()
	for {
		frame := r.next(t)
		count := frame.msg.Header.Get(bus.RelayHeaderDelivered)
		delivered, err := strconv.ParseUint(count, 10, 64)
		if err != nil {
			t.Fatalf("%s's frame at %d carries %s %q: %v", r.session, frame.seq, bus.RelayHeaderDelivered, count, err)
		}
		if delivered >= 2 {
			return frame
		}
	}
}

func (r *laneRedelivery) requireShownOnce(t *testing.T) {
	t.Helper()
	awaitAcked(t, r.rig.consumers, r.session, r.seq)
	marker, _ := r.rig.storeEvent(t, contracts.LegacyAgentSubject(r.session))
	for frame := r.standIn.receive(t, 1)[0]; frame.item.EventID != marker.EventID; frame = r.standIn.receive(t, 1)[0] {
		if frame.seq == r.seq {
			r.frames = append(r.frames, frame)
		}
	}
	for _, frame := range r.frames {
		if frame.item.EventID != r.item.EventID {
			t.Errorf("%s's frame at %d with %s %s carries event %s, want the writer's %s, by which a host shows the message once",
				r.session, frame.seq, bus.RelayHeaderDelivered, frame.msg.Header.Get(bus.RelayHeaderDelivered), frame.item.EventID, r.item.EventID)
		}
	}
}

func TestAServerRedeliveryOfALaneMessageKeepsItsWritersEventID(t *testing.T) {
	t.Parallel()
	for _, lane := range []struct {
		name    string
		subject func(t *testing.T, session string) string
		form    func(nonce string) (string, error)
	}{
		{"broker_wake", brokerWakeOf, native.BrokerWakeMessageID},
		{"notice", func(t *testing.T, session string) string { return noticeLaneOf(t, laneProject, session) }, native.NoticeKeptMessageID},
	} {
		t.Run(lane.name+"_silent_host", func(t *testing.T) {
			t.Parallel()
			r := startLaneRedelivery(t, "ses_lane_redeliver_silent_"+lane.name)
			r.standIn.silent.Store(true)
			r.store(t, lane.subject(t, r.session), lane.form)
			redelivered := r.untilRedelivered(t)
			r.standIn.silent.Store(false)
			r.standIn.reply(redelivered, bus.RelayReplyReceived)
			r.standIn.reply(redelivered, bus.RelayReplyDone)
			r.requireShownOnce(t)
		})

		t.Run(lane.name+"_lost_ack", func(t *testing.T) {
			t.Parallel()
			r := startLaneRedelivery(t, "ses_lane_redeliver_lost_ack_"+lane.name)
			held := r.proxy.Withhold("", "+ACK")
			t.Cleanup(held.Release)
			r.store(t, lane.subject(t, r.session), lane.form)
			r.next(t)
			testwait.Receive(t, "the relay's ack of the first delivery to stand behind the proxy", held.Held())
			testwait.Eventually(t, "the relay to take the server's redelivery as answered from the delivery ledger", func() bool {
				logs, fields := r.rig.harness.logs.String(), map[string]any{"session_id": r.session, "stream_seq": float64(r.seq)}
				return len(linesIn(logs, relayAnsweredBeforeLine, fields))+len(linesIn(logs, relayAnsweredBeforeUnacked, fields)) > 0
			})
			held.Release()
			r.requireShownOnce(t)
			if len(r.frames) != 1 {
				t.Fatalf("%s was handed the message at %d %d times after its acknowledgement was lost, want once: the delivery ledger holds its answer", r.session, r.seq, len(r.frames))
			}
		})
	}
}
