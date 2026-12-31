package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
)

type plantedCopy struct {
	name, subject string
	data          func(t *testing.T, forward contracts.Envelope) []byte
}

func undecodableCopy(*testing.T, contracts.Envelope) []byte { return []byte("no envelope") }

func (r *passRig) plants(t *testing.T, subject string, data []byte, msgID string) uint64 {
	t.Helper()
	message := &natsgo.Msg{Subject: subject, Data: data, Header: natsgo.Header{natsgo.MsgIdHdr: {msgID}}}
	ack, err := r.harness.client.JS().PublishMsg(message, natsgo.Context(testwait.Context(t)))
	if err != nil || ack.Duplicate {
		t.Fatalf("UNKNOWN: plant a copy on %s: %+v, %v; want it stored", subject, ack, err)
	}
	return ack.Sequence
}

func (r *passRig) drainsItsLane(t *testing.T) {
	t.Helper()
	if err := drainKeptRole(testwait.Context(t), *r.deps.delivery, passRole, time.Now); err != nil {
		t.Fatalf("drain the role's kept lane: %v", err)
	}
	if head, err := readKeptLaneHead(testwait.Context(t), r.harness.client, keptLane{role: passRole}); err != nil || head.left {
		t.Fatalf("the drain left the lane %+v (%v), want it drained", head, err)
	}
}

func TestAKeptMessagePassesACopyThatCannotBeItsOwn(t *testing.T) {
	t.Parallel()
	const ordinary, minted, daemon, older, post = "own-key-", bus.PublishDedupePrefix, "legion-outbox:", "older-", "dispatch-post-"
	agent := contracts.LegacyAgentSubject(passHolder)
	undecodable := plantedCopy{"a copy that nobody can decode", agent, undecodableCopy}
	elsewhere := plantedCopy{"a copy on another subject", contracts.AgentSubject("INFRA", passHolder), marshalListenerEnvelope}
	another := plantedCopy{"another message", agent, func(t *testing.T, forward contracts.Envelope) []byte {
		forward.DedupeKey += "-other"
		return marshalListenerEnvelope(t, forward)
	}}
	for _, row := range []struct {
		name, key string
		planted   []plantedCopy
		conflict  bool
	}{
		{"an ordinary key", ordinary, []plantedCopy{undecodable}, false},
		{"an ordinary key", ordinary, []plantedCopy{elsewhere}, false},
		{"an ordinary key", ordinary, []plantedCopy{another}, false},
		{"an ordinary key, twice", ordinary, []plantedCopy{undecodable, elsewhere}, false},
		{"the daemon's key", daemon, []plantedCopy{undecodable}, false},
		{"the daemon's key", daemon, []plantedCopy{elsewhere}, false},
		{"a copy that an older listener kept", older, []plantedCopy{undecodable}, false},
		{"a copy that an older listener kept", older, []plantedCopy{elsewhere}, false},
		{"Dispatch's post", post, []plantedCopy{undecodable}, false},
		{"Dispatch's post", post, []plantedCopy{elsewhere}, false},
		{"a minted key", minted, []plantedCopy{another}, false},
		{"a minted key", minted, []plantedCopy{undecodable}, true},
		{"a minted key", minted, []plantedCopy{elsewhere}, true},
	} {
		t.Run(row.name+", "+row.planted[len(row.planted)-1].name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t)
			item := passEnvelope(passRole, "agent", passSender, row.key+id.New(), "the kept message")
			keep := func() string {
				return rig.route(t, rig.token, item, nil).require(t, "the message for a silent holder", http.StatusAccepted).taken.EventID
			}
			forwardID := bus.KeyedMsgID
			switch row.key {
			case daemon:
				rig.broker.Says("daemon", daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
				item.SourceSession = passDaemonSession
				keep = func() string {
					return rig.route(t, "daemon", item, nil).require(t, "the daemon's message for a silent holder", http.StatusAccepted).taken.EventID
				}
			case older:
				forwardID = func(forward contracts.Envelope, subject string) string {
					return bus.ForwardMsgID(forward.EventID, subject)
				}
				keep = func() string {
					if _, err := keepRoleMessage(*rig.deps.delivery, passRole, item, bus.ForwardKeep(item.Topic, bus.Keep{})); err != nil {
						t.Fatalf("keep the message as an older listener does: %v", err)
					}
					return item.EventID
				}
			case post:
				item = passPost(passRole)
				keep = func() string {
					return rig.send(t, passOf(t, passDispatch(), item)).require(t, "Dispatch's post for a silent holder", http.StatusAccepted).taken.EventID
				}
			}
			rig.claimed(t, passHolder, passRole, "INFRA")
			rig.goesSilent()
			forward := item
			forward.DedupeKey = roleForwardDedupePrefix + item.DedupeKey
			msgID := forwardID(forward, agent)
			forward.PayloadSummary = "words of the planted copy"
			planted := 0
			for _, other := range row.planted {
				msgID = withdrawnForwardMsgID(msgID, rig.plants(t, other.subject, other.data(t, forward), msgID))
				if other.subject == agent {
					planted++
				}
			}
			item.EventID = keep()
			awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
			rig.comesBack(t)
			rig.drainsItsLane(t)
			sent := rig.stored(t, agent)[planted:]
			if row.conflict {
				if len(sent) != 0 {
					t.Fatalf("the holder was sent %d messages past the planted copy, want none under a key that its host may remember", len(sent))
				}
				rig.requireDeadLetters(t, item, 1)
				return
			}
			if len(sent) != 1 || sent[0].MsgID != msgID || sent[0].Keep.Origin != item.Topic {
				t.Fatalf("the holder was sent %+v past the planted copy, want one message under %s with the origin %s", sent, msgID, item.Topic)
			}
			var got contracts.Envelope
			if err := json.Unmarshal(sent[0].Data, &got); err != nil {
				t.Fatal(err)
			}
			if got.EventID != item.EventID || got.PayloadSummary != item.PayloadSummary {
				t.Fatalf("the holder was sent %+v, want the kept message's own words and event %s", got, item.EventID)
			}
			if item.SourceSession != "" {
				rig.requireDeadLetters(t, item, 0)
			}
		})
	}
}

func TestAKeptRepeatIsNotHeldUpByARecordOfACopyThatCannotBeItsOwn(t *testing.T) {
	t.Parallel()
	agent := contracts.LegacyAgentSubject(passHolder)
	for _, other := range []plantedCopy{
		{"a copy that nobody can decode", agent, undecodableCopy},
		{"a copy on another subject", contracts.AgentSubject("INFRA", passHolder), marshalListenerEnvelope},
	} {
		t.Run(other.name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t)
			rig.claimed(t, passHolder, passRole, "INFRA")
			first := passEnvelope(passRole, "agent", passSender, "own-key-"+id.New(), "a message that comes twice")
			rig.sendsItsOwn(t, &first, http.StatusOK)
			planted := rig.plants(t, other.subject, other.data(t, first), "planted-"+id.New())
			before := len(rig.stored(t, agent))
			rig.goesSilent()
			again := first
			rig.sendsItsOwn(t, &again, http.StatusAccepted)
			awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
			rig.deps.delivery.dedupeCache.RecordForward(forwardDigest(passHolder, first.SourceSession, first.DedupeKey, first), passHolder, planted)
			rig.comesBack(t)
			rig.drainsItsLane(t)
			if after := rig.stored(t, agent); len(after) != before {
				t.Fatalf("the holder's subject holds %d messages, want the %d from before: the message came once already", len(after), before)
			}
			rig.requireDeadLetters(t, again, 0)
		})
	}
}
