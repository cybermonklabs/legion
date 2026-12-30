package main

import (
	"context"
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
	"github.com/sjawhar/envoy/internal/metrics"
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
			rig, counted := newPassRig(t), metrics.New()
			outcomes := newDeliveryOutcomes(counted)
			rig.deps.delivery.outcomes = outcomes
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
				delivery.logger, delivery.outcomes = rig.deps.delivery.logger, outcomes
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
			once := outcomeCounts{outcomeSeries(outcomeDeadLetter): float64(len(conflict))}
			requireCounts(t, counted, once)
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
			requireCounts(t, counted, once)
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

const mintedSizeRole = "legion-infra-infra-10-reviewer"
const mintedSizeHolder = "ses_receipt_holder"
const mintedSizeToken = "receipt-size-daemon"

func mintedSizeCopy(t *testing.T, key string, mainFits bool) (*passRig, *bus.Client, contracts.Envelope) {
	t.Helper()
	const calibrationRole = "legion-infra-infra-99-reviewer"
	client, url := recordSizeBus(t, 0, answeredRequests(t), answeredPublishes(t))
	rig := &passRig{privateRig: newPrivateRigWith(t, privateRigOptions{url: url})}
	rig.deps.delivery.logger = rig.harness.config.logger
	rig.token = rig.namedToken(passSender, "INFRA")
	rig.broker.Says(mintedSizeToken, daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
	item := passEnvelope(calibrationRole, "agent", passDaemonSession, key, "the receipt-bearing boundary")
	item.Payload = "m"
	accepted := rig.route(t, mintedSizeToken, item, map[string]any{"handoff": false}).require(t, "the size calibration", http.StatusAccepted)
	raw := rawCopy(t, client, bus.KeptRoleSubject(calibrationRole), accepted.taken.EventID)
	if raw.Header.Get(bus.KeptKeyedHeader) != "true" || raw.Header.Get(receiptsWire) != "true" || raw.Header.Get(originWire) != item.Topic {
		t.Fatalf("the calibration lacks its keyed, receipt or origin metadata: %v", raw.Header)
	}
	var kept contracts.Envelope
	if err := json.Unmarshal(raw.Data, &kept); err != nil {
		t.Fatal(err)
	}
	subject := contracts.LegacyAgentSubject(mintedSizeHolder)
	main := kept
	main.DedupeKey = contracts.RoleForwardDedupeKey(kept, mintedSizeHolder)
	at, epoch := time.Now().UnixMilli(), int64(1000000000000000)
	main.KeptAt, main.HolderEpoch = &at, &epoch
	msgID := bus.KeyedMsgID(main, subject)
	header := natsgo.Header{
		natsgo.MsgIdHdr:       {msgID},
		"Envoy-Keep-Since":    {"1000000000000"},
		"Envoy-Keep-Receipts": {"true"},
		"Envoy-Receipt-Id":    {receiptKeyPrefix + calibrationRole + "." + msgID},
		"Envoy-Receipt-Key":   {strings.TrimPrefix(key, "publish.")},
		"Envoy-Receipt-Role":  {calibrationRole},
	}
	room := int(client.Conn.MaxPayload()) - storedBytes(header, marshalListenerEnvelope(t, main)) + 1
	if mainFits {
		room -= 15
	} else {
		room += 20
	}
	if room <= 0 {
		t.Fatalf("the calibrated main form leaves no payload room: %d", room)
	}
	main.Payload = sizedPayload(room)
	mainBytes := storedBytes(header, marshalListenerEnvelope(t, main))
	eventHeader := maps.Clone(header)
	eventID := bus.ForwardMsgID(kept.EventID, subject)
	eventHeader.Set(natsgo.MsgIdHdr, eventID)
	eventHeader.Set("Envoy-Receipt-Id", receiptKeyPrefix+calibrationRole+"."+eventID)
	eventBytes := storedBytes(eventHeader, marshalListenerEnvelope(t, main))
	prefixed := main
	prefixed.DedupeKey = roleForwardDedupePrefix + kept.DedupeKey
	prefixedID := bus.KeyedMsgID(prefixed, subject)
	prefixedHeader := maps.Clone(header)
	prefixedHeader.Set(natsgo.MsgIdHdr, prefixedID)
	prefixedHeader.Set("Envoy-Receipt-Id", receiptKeyPrefix+calibrationRole+"."+prefixedID)
	prefixedBytes := storedBytes(prefixedHeader, marshalListenerEnvelope(t, prefixed))
	limit := int(client.Conn.MaxPayload())
	if eventBytes > limit || prefixedBytes <= limit || (mainBytes <= limit) != mainFits {
		t.Fatalf("the physical boundary is wrong: main=%d event=%d prefixed=%d cap=%d main_fits=%t", mainBytes, eventBytes, prefixedBytes, limit, mainFits)
	}
	item.Topic, item.Payload = contracts.RoleTopicPrefix+mintedSizeRole, sizedPayload(room)
	return rig, client, item
}

func mintedSizeLetters(t *testing.T, rig *passRig, eventID string) int {
	t.Helper()
	count := 0
	for _, item := range rig.copies(t, bus.LegionReportSubject("INFRA")) {
		if item.SourceEventID == eventID && strings.HasPrefix(item.DedupeKey, deadLetterKeyPrefix) {
			count++
		}
	}
	return count
}

func requireMintedSizePending(t *testing.T, rig *passRig, role string) {
	t.Helper()
	sleeps := clocktest.New(time.Now())
	delivery := *rig.deps.delivery
	delivery.clock = clocktest.TimeoutsAtGiveUp(t, sleeps)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	ended := startDrain(ctx, delivery, role, time.Now)
	_, end := endedOrAsleep(t, sleeps, ended)
	if !end.paused {
		t.Fatalf("the event-ID-only minted copy ended (%v), want it pending before expiry", end.err)
	}
	cancel()
	testwait.Receive(t, "the stopped pending drain", ended)
}

func requireMintedSizeConflict(t *testing.T, rig *passRig, eventID string) {
	t.Helper()
	if got := mintedSizeLetters(t, rig, eventID); got != 1 {
		t.Fatalf("the distinct copy has %d dead letters, want one key_conflict", got)
	}
	if lines := passLines(t, rig.harness.logs.String(), map[string]any{"msg": roleDeadLetterStoredLine, "event_id": eventID, "reason": "key_conflict"}); len(lines) != 1 {
		t.Fatalf("the distinct copy has %d key_conflict outcomes, want one", len(lines))
	}
}

func TestAFreshEventIDOnlyMintedCopyWaitsThenExpiresOnceAndUnblocksTheLane(t *testing.T) {
	t.Parallel()
	for name, key := range map[string]string{
		"publish": "publish.0123456789abcdef0123456789abcdef",
		"agent":   "agent." + mintedSizeHolder + ".0123456789abcdef0123456789abcdef",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, client, item := mintedSizeCopy(t, key, false)
			item.EventID = rig.route(t, mintedSizeToken, item, map[string]any{"handoff": false}).require(t, "the event-ID-only copy", http.StatusAccepted).taken.EventID
			first := rawCopy(t, client, bus.KeptRoleSubject(mintedSizeRole), item.EventID)
			awaitKeptHandoversIdle(t, rig.deps.delivery, mintedSizeRole)
			claimRoleFor(t, rig.harness.registry, rig.harness.sessions, mintedSizeHolder, mintedSizeRole, nil)
			requireMintedSizePending(t, rig, mintedSizeRole)
			if got := copiesOf(storedEnvelopes(t, client, contracts.LegacyAgentSubject(mintedSizeHolder)), item.EventID); got != 0 {
				t.Fatalf("the pending copy reached the holder %d times, want none", got)
			}
			if got := mintedSizeLetters(t, rig, item.EventID); got != 0 {
				t.Fatalf("the pending copy has %d letters, want none without conflict or expiry evidence", got)
			}
			cursor, err := client.ReadKeptRoleCursor(testwait.Context(t), mintedSizeRole)
			if err != nil || cursor.Cursor.Kept >= first.Sequence {
				t.Fatalf("the pending cursor is %+v (%v), want it before %d", cursor.Cursor, err, first.Sequence)
			}
			expires := func() time.Time { return time.Now().Add(roleKeepWindow + time.Minute) }
			if err := drainKeptRole(testwait.Context(t), *rig.deps.delivery, mintedSizeRole, expires); err != nil {
				t.Fatal(err)
			}
			if got := mintedSizeLetters(t, rig, item.EventID); got != 1 {
				t.Fatalf("the expired copy has %d letters, want exactly one expiry letter", got)
			}
			if lines := passLines(t, rig.harness.logs.String(), map[string]any{"msg": roleDeadLetterStoredLine, "event_id": item.EventID, "reason": "expired"}); len(lines) != 1 {
				t.Fatalf("the expired copy has %d expiry outcomes, want one", len(lines))
			}
			rig.released(t, mintedSizeHolder, mintedSizeRole)
			following := passEnvelope(mintedSizeRole, "agent", passSender, "following-"+id.New(), "following the expiry")
			following.EventID = rig.route(t, rig.token, following, nil).require(t, "the following kept copy", http.StatusAccepted).taken.EventID
			last := rawCopy(t, client, bus.KeptRoleSubject(mintedSizeRole), following.EventID).Sequence
			awaitKeptHandoversIdle(t, rig.deps.delivery, mintedSizeRole)
			claimRoleFor(t, rig.harness.registry, rig.harness.sessions, mintedSizeHolder, mintedSizeRole, nil)
			if err := drainKeptRole(testwait.Context(t), *rig.deps.delivery, mintedSizeRole, time.Now); err != nil {
				t.Fatal(err)
			}
			if err := drainKeptRole(testwait.Context(t), *rig.deps.delivery, mintedSizeRole, expires); err != nil {
				t.Fatal(err)
			}
			requireInOrder(t, "the holder after expiry", rig.forwards(t, mintedSizeHolder), following)
			if got := mintedSizeLetters(t, rig, item.EventID); got != 1 {
				t.Fatalf("the re-drain has %d expiry letters, want exactly one", got)
			}
			cursor, err = client.ReadKeptRoleCursor(testwait.Context(t), mintedSizeRole)
			if err != nil || cursor.Cursor.Kept < last || cursor.Cursor.Claiming != 0 || cursor.Cursor.DeadLetter != "" {
				t.Fatalf("the following-copy cursor is %+v (%v), want settled through %d", cursor.Cursor, err, last)
			}
		})
	}
}

func TestAShorterSameHolderMintedKeyArrivesWhileItsPrefixedFormDoesNotFit(t *testing.T) {
	t.Parallel()
	key := "agent." + mintedSizeHolder + ".1123456789abcdef0123456789abcdef"
	rig, client, item := mintedSizeCopy(t, key, true)
	item.EventID = rig.route(t, mintedSizeToken, item, map[string]any{"handoff": false}).require(t, "the main-fitting copy", http.StatusAccepted).taken.EventID
	awaitKeptHandoversIdle(t, rig.deps.delivery, mintedSizeRole)
	claimRoleFor(t, rig.harness.registry, rig.harness.sessions, mintedSizeHolder, mintedSizeRole, nil)
	sleeps := clocktest.New(time.Now())
	delivery := *rig.deps.delivery
	delivery.clock = clocktest.TimeoutsAtGiveUp(t, sleeps)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	ended := startDrain(ctx, delivery, mintedSizeRole, time.Now)
	if _, end := endedOrAsleep(t, sleeps, ended); end.paused || end.err != nil {
		t.Fatalf("the main-fitting copy ended with %v or paused (%t), want delivery", end.err, end.paused)
	}
	subject := contracts.LegacyAgentSubject(mintedSizeHolder)
	raw := rawCopy(t, client, subject, item.EventID)
	var held contracts.Envelope
	if err := json.Unmarshal(raw.Data, &held); err != nil || held.Payload != item.Payload || held.PayloadSummary != item.PayloadSummary || held.DedupeKey != key || held.KeptAt == nil || held.HolderEpoch == nil {
		t.Fatalf("the main-fitting holder copy lost content or metadata: %v", err)
	}
	wantID := bus.KeyedMsgID(held, subject)
	if raw.Header.Get(natsgo.MsgIdHdr) != wantID {
		t.Fatalf("the shorter main form has storage id %q, want its own keyed id %q", raw.Header.Get(natsgo.MsgIdHdr), wantID)
	}
	receipt := bus.KeepOf(subject, raw.Header).Receipt
	if receipt.ID != receiptKeyPrefix+mintedSizeRole+"."+wantID || receipt.Key != key || receipt.Role != mintedSizeRole || raw.Header.Get(receiptsWire) != "true" {
		t.Fatalf("the main-fitting copy lost its receipt: %+v, headers %v", receipt, raw.Header)
	}
	header := maps.Clone(raw.Header)
	header.Del(originWire)
	size := storedBytes(header, raw.Data)
	if limit := int(client.Conn.MaxPayload()); size > limit || size+3*len(roleForwardDedupePrefix) <= limit {
		t.Fatalf("the main form occupies %d bytes at cap %d, want only the shorter keyed form to fit", size, limit)
	}
	if origin := raw.Header.Get(originWire); origin != "" && origin != item.Topic {
		t.Fatalf("the main-fitting copy changed origin to %q", origin)
	}
}

func TestAMintedSizeBoundaryJudgesDistinctMailInBothOrders(t *testing.T) {
	t.Parallel()
	const otherRole = "legion-infra-infra-11-reviewer"
	for _, family := range []string{"publish", "agent"} {
		for _, smallFirst := range []bool{true, false} {
			order := "boundary_then_small"
			if smallFirst {
				order = "small_then_boundary"
			}
			t.Run(family+"/"+order, func(t *testing.T) {
				t.Parallel()
				key := "publish.2123456789abcdef0123456789abcdef"
				if family == "agent" {
					key = "agent." + mintedSizeHolder + ".2123456789abcdef0123456789abcdef"
				}
				rig, client, boundary := mintedSizeCopy(t, key, family == "agent")
				small := passEnvelope(otherRole, "agent", passDaemonSession, key, "a distinct small message")
				keepSmall := func() {
					t.Helper()
					if _, err := keepRoleMessage(*rig.deps.delivery, otherRole, small, bus.ForwardKeep(small.Topic, bus.Keep{Receipts: true})); err != nil {
						t.Fatal(err)
					}
				}
				keepBoundary := func() {
					t.Helper()
					boundary.EventID = rig.route(t, mintedSizeToken, boundary, map[string]any{"handoff": false}).require(t, "the boundary copy", http.StatusAccepted).taken.EventID
					awaitKeptHandoversIdle(t, rig.deps.delivery, mintedSizeRole)
				}
				keepSmall()
				keepBoundary()
				cold := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, rig.url))
				claimRoleFor(t, cold.registry, cold.sessions, mintedSizeHolder, mintedSizeRole, nil)
				claimRoleFor(t, cold.registry, cold.sessions, mintedSizeHolder, otherRole, nil)
				delivery := cold.config
				delivery.logger = rig.deps.delivery.logger
				rig.deps.delivery = &delivery
				drainSmall := func() {
					t.Helper()
					if err := drainKeptRole(testwait.Context(t), delivery, otherRole, time.Now); err != nil {
						t.Fatal(err)
					}
				}
				drainBoundary := func() {
					t.Helper()
					if family == "publish" {
						requireMintedSizePending(t, rig, mintedSizeRole)
					} else if err := drainKeptRole(testwait.Context(t), delivery, mintedSizeRole, time.Now); err != nil {
						t.Fatal(err)
					}
				}
				if smallFirst {
					drainSmall()
					drainBoundary()
				} else {
					drainBoundary()
					drainSmall()
				}
				want := small
				if family == "publish" {
					if got := mintedSizeLetters(t, rig, boundary.EventID); got != 0 {
						t.Fatalf("the pending boundary copy has %d letters, want none", got)
					}
					if err := drainKeptRole(testwait.Context(t), delivery, mintedSizeRole, func() time.Time { return time.Now().Add(roleKeepWindow + time.Minute) }); err != nil {
						t.Fatal(err)
					}
					if got := mintedSizeLetters(t, rig, boundary.EventID); got != 1 {
						t.Fatalf("the expired boundary copy has %d letters, want one", got)
					}
				} else if smallFirst {
					requireMintedSizeConflict(t, rig, boundary.EventID)
				} else {
					requireMintedSizeConflict(t, rig, small.EventID)
					want = boundary
				}
				requireInOrder(t, "the holder with no silently suppressed distinct mail", rig.forwards(t, mintedSizeHolder), want)
				following := passEnvelope(mintedSizeRole, "agent", passSender, "following-"+id.New(), "after the boundary outcome")
				if _, err := keepRoleMessage(delivery, mintedSizeRole, following, bus.ForwardKeep(following.Topic, bus.Keep{})); err != nil {
					t.Fatal(err)
				}
				last := rawCopy(t, client, bus.KeptRoleSubject(mintedSizeRole), following.EventID).Sequence
				if err := drainKeptRole(testwait.Context(t), delivery, mintedSizeRole, time.Now); err != nil {
					t.Fatal(err)
				}
				requireInOrder(t, "the holder after the following copy", rig.forwards(t, mintedSizeHolder), want, following)
				cursor, err := client.ReadKeptRoleCursor(testwait.Context(t), mintedSizeRole)
				if err != nil || cursor.Cursor.Kept < last || cursor.Cursor.Claiming != 0 || cursor.Cursor.DeadLetter != "" {
					t.Fatalf("the size-boundary cursor is %+v (%v), want settled through %d", cursor.Cursor, err, last)
				}
			})
		}
	}
}

func TestARecoveryCarrierMustNameTheStoredEventsSenderAndProvenance(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		change   func(*contracts.Envelope)
		conflict bool
	}{
		{"same_owned_event", func(*contracts.Envelope) {}, false},
		{"another_sender", func(item *contracts.Envelope) { item.SourceSession = passOther }, true},
		{"another_source", func(item *contracts.Envelope) { item.Source = "slack" }, true},
		{"another_source_event", func(item *contracts.Envelope) { item.SourceEventID = "another-source-event" }, true},
		{"a_non_role_topic", func(item *contracts.Envelope) { item.Topic = "notifications.team.recovery" }, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			item := passEnvelope(passRole, "agent", passSender, "publish."+id.New(), "the complete original")
			item.Payload = "the complete payload of the stored original"
			forward := roleForward{item: item, sessionID: passHolder}.forwarded()
			subject := contracts.LegacyAgentSubject(passHolder)
			ack, err := harness.client.PublishStoredAckKeptFor(testwait.Context(t), subject, forward, bus.KeyedMsgID(forward, subject), bus.ForwardKeep(item.Topic, bus.Keep{}))
			if err != nil {
				t.Fatal(err)
			}
			carrier := forward
			carrier.Payload = ""
			row.change(&carrier)
			conflict, err := keyTakenByAnother(testwait.Context(t), harness.config, passRole, passHolder, bus.Keep{}, carrier, ack.Sequence)
			if err != nil || conflict != row.conflict {
				t.Fatalf("recovery carrier conflict=%t (%v), want %t after sender/provenance judgment", conflict, err, row.conflict)
			}
		})
	}
}
