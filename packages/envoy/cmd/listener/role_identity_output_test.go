package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestACallersMintedLookingKeyEndsDistinctKeptMailWithAConflict(t *testing.T) {
	t.Parallel()
	for _, judgment := range []struct {
		name string
		cold bool
	}{
		{"warm", false},
		{"cold", true},
	} {
		t.Run(judgment.name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t)
			rig.claimed(t, passHolder, passRole, "INFRA")
			keys := []string{
				"agent." + passHolder + ".0123456789abcdef0123456789abcdef",
				"publish.0123456789abcdef0123456789abcdef",
			}
			first, conflict := make([]contracts.Envelope, len(keys)), make([]contracts.Envelope, len(keys))
			for i, key := range keys {
				first[i] = passEnvelope(passRole, "agent", passSender, key, "the first sender's words")
				first[i].EventID = rig.route(t, rig.token, first[i], nil).require(t, "the first message", http.StatusOK).taken.EventID
			}
			rig.goesSilent()
			for i, key := range keys {
				conflict[i] = passEnvelope(passRole, "agent", passOther, key, first[i].PayloadSummary)
				if i != 0 {
					conflict[i].SourceSession = passSender
					conflict[i].Payload = "a different complete payload"
				}
				token := rig.namedToken(conflict[i].SourceSession, "INFRA")
				conflict[i].EventID = rig.route(t, token, conflict[i], nil).require(t, "distinct mail under a minted-looking key", http.StatusAccepted).taken.EventID
			}
			following := passEnvelope(passRole, "agent", passSender, "following-"+id.New(), "the following message")
			following.EventID = rig.route(t, rig.token, following, nil).require(t, "the following kept message", http.StatusAccepted).taken.EventID
			awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
			last := rawCopy(t, rig.harness.client, bus.KeptRoleSubject(passRole), following.EventID).Sequence
			delivery := *rig.deps.delivery
			if judgment.cold {
				second := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, rig.url))
				claimRoleFor(t, second.registry, second.sessions, passHolder, passRole, nil)
				delivery = second.config
				delivery.logger = rig.deps.delivery.logger
			} else {
				rig.comesBack(t)
			}
			if err := drainKeptRole(testwait.Context(t), delivery, passRole, time.Now); err != nil {
				t.Fatalf("drain the conflicts and following copy: %v", err)
			}
			for _, item := range conflict {
				rig.requireDeadLetters(t, item, 1)
				lines := passLines(t, rig.harness.logs.String(), map[string]any{"msg": roleDeadLetterStoredLine, "event_id": item.EventID, "reason": "key_conflict"})
				if len(lines) != 1 {
					t.Fatalf("the terminal conflict has %d stored-notice outcomes, want one key_conflict", len(lines))
				}
			}
			want := append(first, following)
			requireInOrder(t, "the holder, without either conflicting message,", rig.forwards(t, passHolder), want...)
			cursor, err := delivery.client.ReadKeptRoleCursor(testwait.Context(t), passRole)
			if err != nil || cursor.Cursor.Kept < last || cursor.Cursor.Claiming != 0 || cursor.Cursor.DeadLetter != "" {
				t.Fatalf("the terminal conflicts left cursor %+v (%v), want it settled through following copy %d", cursor.Cursor, err, last)
			}
			if err := drainKeptRole(testwait.Context(t), delivery, passRole, time.Now); err != nil {
				t.Fatal(err)
			}
			for _, item := range conflict {
				rig.requireDeadLetters(t, item, 1)
			}
		})
	}
}

func TestASameHolderAgentKeyRepeatPrecedesANewModeRefusal(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	rig.registersTaking(t, "steer")
	requireStatus(t, rig.claimAs(t, rig.namedToken(passHolder, "INFRA"), passHolder, passRole), http.StatusOK, "the holder's claim")
	delivery := wireRoleForwarder(rig.harness.config)
	rig.deps.delivery = &delivery
	first := passEnvelope(passRole, "agent", passSender, "agent."+passHolder+".retry", "the already delivered steer")
	first.Payload = `{"delivery":{"mode":"steer"}}`
	coreNATSDeliveryHandler(delivery)(&natsgo.Msg{Subject: first.Topic, Data: marshalListenerEnvelope(t, first)})
	delivery.roleForwards.settled(t)
	stored := rig.one(t, contracts.LegacyAgentSubject(passHolder))
	if stored.DedupeKey != first.DedupeKey {
		t.Fatalf("the core-lane forward carries %q, want the unprefixed same-holder key %q", stored.DedupeKey, first.DedupeKey)
	}
	rig.goesSilent()
	again := first
	again.EventID = id.New()
	rig.sendsItsOwn(t, &again, http.StatusAccepted)
	awaitKeptHandoversIdle(t, &delivery, passRole)
	rig.registersTaking(t)
	rig.awaitLaneDrained(t)
	rig.requireDeadLetters(t, again, 0)
	requireInOrder(t, "the holder whose delivery mode changed,", rig.forwards(t, passHolder), first)
}

func TestAReceiptBearingDirectKeySizeFallbackKeepsTheWholeMessage(t *testing.T) {
	t.Parallel()
	const role, holder, token = "legion-infra-infra-10-reviewer", "ses_receipt_holder", "receipt-size-daemon"
	client, url := recordSizeBus(t, 0, answeredRequests(t), answeredPublishes(t))
	rig := &passRig{privateRig: newPrivateRigWith(t, privateRigOptions{url: url})}
	rig.token = rig.namedToken(passSender, "INFRA")
	rig.broker.Says(token, daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
	item := passEnvelope(role, "agent", passDaemonSession, "agent."+holder+"."+strings.Repeat("k", 1000), "the full receipt-bearing message")
	item.Payload = "m"
	calibration := rig.route(t, token, item, map[string]any{"handoff": false}).require(t, "receipt-bearing calibration", http.StatusAccepted)
	raw := rawCopy(t, client, bus.KeptRoleSubject(role), calibration.taken.EventID)
	if raw.Header.Get(bus.KeptKeyedHeader) != "true" || raw.Header.Get(receiptsWire) != "true" || raw.Header.Get(originWire) != item.Topic {
		t.Fatalf("the calibration lacks its keyed, receipt or origin metadata: %v", raw.Header)
	}
	var kept contracts.Envelope
	if err := json.Unmarshal(raw.Data, &kept); err != nil {
		t.Fatal(err)
	}
	subject := contracts.LegacyAgentSubject(holder)
	forward := kept
	at, epoch := time.Now().UnixMilli(), int64(1000000000000000)
	forward.KeptAt, forward.HolderEpoch = &at, &epoch
	msgID := bus.ForwardMsgID(kept.EventID, subject)
	header := natsgo.Header{
		natsgo.MsgIdHdr:       {msgID},
		"Envoy-Keep-Since":    {"1000000000000"},
		"Envoy-Keep-Receipts": {"true"},
		"Envoy-Receipt-Id":    {receiptKeyPrefix + role + "." + msgID},
		"Envoy-Receipt-Key":   {item.DedupeKey},
		"Envoy-Receipt-Role":  {role},
	}
	room := int(client.Conn.MaxPayload()) - storedBytes(header, marshalListenerEnvelope(t, forward)) + len(item.Payload) - 9
	if room <= 0 {
		t.Fatalf("the receipt-bearing fallback leaves no payload room: %d", room)
	}
	item.DedupeKey = strings.TrimSuffix(item.DedupeKey, "k") + "x"
	item.Payload = sizedPayload(room)
	accepted := rig.route(t, token, item, map[string]any{"handoff": false}).require(t, "the full receipt-bearing kept message", http.StatusAccepted)
	full := rawCopy(t, client, bus.KeptRoleSubject(role), accepted.taken.EventID)
	if full.Header.Get(bus.KeptKeyedHeader) != "true" || full.Header.Get(receiptsWire) != "true" || full.Header.Get(originWire) != item.Topic {
		t.Fatalf("the full kept copy lacks its keyed, receipt or origin metadata: %v", full.Header)
	}
	retried := rig.route(t, token, item, map[string]any{"handoff": false}).require(t, "the sender retry while its full message is kept", http.StatusAccepted)
	following := passEnvelope(role, "agent", passSender, "following-"+id.New(), "mail behind the receipt-bearing frame")
	following.EventID = rig.route(t, rig.token, following, nil).require(t, "the following kept message", http.StatusAccepted).taken.EventID
	last := rawCopy(t, client, bus.KeptRoleSubject(role), following.EventID).Sequence
	awaitKeptHandoversIdle(t, rig.deps.delivery, role)
	claimRoleFor(t, rig.harness.registry, rig.harness.sessions, holder, role, nil)
	sleeps := clocktest.New(time.Now())
	delivery := *rig.deps.delivery
	delivery.clock = clocktest.TimeoutsAtGiveUp(t, sleeps)
	ended := startDrain(testwait.Context(t), delivery, role, time.Now)
	if _, end := endedOrAsleep(t, sleeps, ended); end.paused || end.err != nil {
		t.Fatalf("drain the fitting receipt-bearing fallback ended with %v or waited to retry (%t), want the whole message delivered", end.err, end.paused)
	}
	stored := rawCopy(t, client, subject, accepted.taken.EventID)
	var held contracts.Envelope
	if err := json.Unmarshal(stored.Data, &held); err != nil || held.Payload != item.Payload || held.PayloadSummary != item.PayloadSummary || held.DedupeKey != item.DedupeKey {
		t.Fatalf("the fallback holds %d payload bytes, key %q and summary %q (%v), want all %d bytes under the original key and summary", len(held.Payload), held.DedupeKey, held.PayloadSummary, err, len(item.Payload))
	}
	if stored.Header.Get(natsgo.MsgIdHdr) != bus.ForwardMsgID(accepted.taken.EventID, subject) {
		t.Fatalf("the fitting fallback has storage id %q, want the event-id form", stored.Header.Get(natsgo.MsgIdHdr))
	}
	receipt := bus.KeepOf(subject, stored.Header).Receipt
	if receipt.Key != item.DedupeKey || receipt.Role != role || receipt.ID != receiptKeyPrefix+role+"."+stored.Header.Get(natsgo.MsgIdHdr) || stored.Header.Get(receiptsWire) != "true" {
		t.Fatalf("the fitting fallback lost its receipt: %+v, headers %v", receipt, stored.Header)
	}
	if got := stored.Header.Get(originWire); got != "" && got != item.Topic {
		t.Fatalf("the fallback changed its origin to %q, want %q or the dispensable header omitted", got, item.Topic)
	}
	header = maps.Clone(stored.Header)
	header.Del(originWire)
	if size := storedBytes(header, stored.Data); size > int(client.Conn.MaxPayload()) || size+len(roleForwardDedupePrefix) <= int(client.Conn.MaxPayload()) {
		t.Fatalf("the main-form fallback occupies %d bytes at cap %d, want it fitting with no room for the forward-key prefix", size, client.Conn.MaxPayload())
	}
	rawCopy(t, client, subject, following.EventID)
	cursor, err := client.ReadKeptRoleCursor(testwait.Context(t), role)
	if err != nil || cursor.Cursor.Kept < last || cursor.Cursor.Claiming != 0 {
		t.Fatalf("the receipt-bearing fallback left cursor %+v (%v), want progress through %d", cursor.Cursor, err, last)
	}
	named := rawCopy(t, client, subject, retried.taken.EventID)
	if err := json.Unmarshal(named.Data, &held); err != nil || held.Payload != item.Payload || held.PayloadSummary != item.PayloadSummary {
		t.Fatalf("the retry answer names event %q with %d payload bytes and summary %q (%v), want the complete holder copy", retried.taken.EventID, len(held.Payload), held.PayloadSummary, err)
	}
}
