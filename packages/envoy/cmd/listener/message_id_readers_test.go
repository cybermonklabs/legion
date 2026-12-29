package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func keyedReaderWriter(t *testing.T, uri string) *bus.Client {
	t.Helper()
	path := filepath.Join(t.TempDir(), "public-message-id-key")
	if err := os.WriteFile(path, []byte(strings.Repeat("19", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	writer, err := bus.Connect([]string{uri}, bus.WithEnvironment(func(name string) (string, bool) {
		if name == bus.MessageIDKeyFileEnvVar {
			return path, true
		}
		return "", false
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(writer.Close)
	return writer
}

func TestAKeylessListenerDrainsAndSweepsBothOrdersOfKeyedWithdrawal(t *testing.T) {
	t.Parallel()
	for _, markFirst := range []bool{false, true} {
		name := "copy-first"
		if markFirst {
			name = "mark-first"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			reader := setupPublishTestClientOn(t, uri, bus.WithEnvironment(func(string) (string, bool) { return "", false }))
			harness := newListenerDeliveryHarnessOn(t, reader)
			d := harness.publishDeps(t)
			d.delivery.wakesWithoutProject = newWakesWithoutProjectCounter(harness.metrics)
			writer := keyedReaderWriter(t, uri)
			ctx := testwait.Context(t)
			const role, holder = "keyless-withdrawal", "ses_keyless_withdrawal"
			item := contracts.MessageEnvelope(contracts.Message{Source: "agent", SourceSession: receiptDaemon, Text: "a real message"}, contracts.RoleTopicPrefix+role, "publish.keyed-withdrawal")
			forwarded := (roleForward{item: item, sessionID: holder}).forwarded()
			original, err := writer.PublishStoredAck(ctx, contracts.LegacyAgentSubject("ses_previous_keyed"), forwarded, bus.ForwardMsgID(item.EventID, contracts.LegacyAgentSubject("ses_previous_keyed")))
			if err != nil {
				t.Fatal(err)
			}
			copy := item
			copy.DedupeKey = bus.TakenFrameDedupeKey(item.DedupeKey, item.Source, original.Sequence)
			mark := withdrawnFrame(forwarded, item.DedupeKey, original.Sequence)
			first, second := copy, mark
			if markFirst {
				first, second = mark, copy
			}
			subject := bus.KeptRoleSubject(role)
			logical := bus.TakenFrameMsgID(item.DedupeKey, role, original.Sequence)
			ack, err := writer.PublishStoredAckKeptFor(ctx, subject, first, logical, bus.Keep{Receipts: true})
			if err != nil {
				t.Fatal(err)
			}
			again, err := writer.PublishStoredAckKeptFor(ctx, subject, second, logical, bus.Keep{Receipts: true})
			if err != nil || !again.Duplicate || ack.Sequence != again.Sequence {
				t.Fatalf("copy/mark arbitration changed: %+v, %+v, %v", ack, again, err)
			}
			withdrawn, err := keptMarkAt(ctx, *d.delivery, role, ack.Sequence)
			if err != nil || withdrawn != markFirst {
				t.Fatalf("keyless mark read = %t, %v; want %t", withdrawn, err, markFirst)
			}
			wakes, err := keptLaneWakesItsRole(ctx, *d.delivery, keptLane{role: role}, 1, time.Now(), 20)
			if err != nil || wakes == markFirst {
				t.Fatalf("keyless sweep wakes = %t, %v; mark-first %t", wakes, err, markFirst)
			}
			before := storedForwards(t, reader, bus.LegionWakeTopic)
			raiseKeptRoleWake(ctx, *d.delivery, role, []keptLaneWait{{lane: keptLane{role: role}, from: 1}})
			wantWakes := before
			if !markFirst {
				wantWakes++
			}
			callerKeyCount(t, reader, bus.LegionWakeTopic, wantWakes)
			callerKeyDrain(t, d, role, holder)
			want := uint64(1)
			if markFirst {
				want = 0
			}
			callerKeyCount(t, reader, contracts.LegacyAgentSubject(holder), want)
			if !markFirst {
				held, err := reader.LastStoredMessage(ctx, contracts.LegacyAgentSubject(holder))
				if err != nil || held.Keep.Receipt.Key != "keyed-withdrawal" || held.Keep.Receipt.Role != role || held.Keep.Receipt.ID == "" {
					t.Fatalf("drain lost the clear receipt: %+v, %v", held.Keep, err)
				}
			}
		})
	}
}

func TestAKeylessListenerNeverDeliversOrWakesForInvalidKeyedMarks(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	reader := setupPublishTestClientOn(t, uri, bus.WithEnvironment(func(string) (string, bool) { return "", false }))
	harness := newListenerDeliveryHarnessOn(t, reader)
	d := harness.publishDeps(t)
	writer := keyedReaderWriter(t, uri)
	ctx := testwait.Context(t)
	for index, metadata := range []string{"", "{", `{"key":"wrong","role":"invalid-keyed-mark","attempt":1,"frame":1}`} {
		role := "invalid-keyed-mark"
		item := contracts.MessageEnvelope(contracts.Message{Source: "agent", Text: ""}, contracts.RoleTopicPrefix+role, "withdrawn.agent.takeover.invalid")
		header := natsgo.Header{natsgo.MsgIdHdr: {"envoy.storage.v1." + strings.Repeat(string(rune('a'+index)), 64)}}
		if metadata != "" {
			header.Set("Envoy-Kept-Copy", metadata)
		}
		ack, err := writer.JS().PublishMsg(&natsgo.Msg{Subject: bus.KeptRoleSubject(role), Header: header, Data: marshalListenerEnvelope(t, item)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := keptMarkAt(ctx, *d.delivery, role, ack.Sequence); err == nil {
			t.Fatalf("invalid metadata %q was accepted", metadata)
		}
	}
	const role, holder = "invalid-keyed-mark", "ses_invalid_keyed_mark"
	wakes, err := keptLaneWakesItsRole(ctx, *d.delivery, keptLane{role: role}, 1, time.Now(), 20)
	if err != nil || wakes {
		t.Fatalf("invalid marks wake the role: %t, %v", wakes, err)
	}
	callerKeyDrain(t, d, role, holder)
	callerKeyCount(t, reader, contracts.LegacyAgentSubject(holder), 0)
}

func TestKeyedExpiryNoticesCarryTheValidatedLogicalAttempt(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	reader := setupPublishTestClientOn(t, uri)
	writer := keyedReaderWriter(t, uri)
	ctx := testwait.Context(t)
	const role = "keyed-expiry-fields"
	item := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "kept"}, contracts.RoleTopicPrefix+role, "dispatch-42")
	_, err := writer.PublishStoredAck(ctx, bus.KeptRoleSubject(role), item, bus.KeptMsgID(item.DedupeKey, role))
	if err != nil {
		t.Fatal(err)
	}
	logical := bus.KeptAttemptMsgID(item.DedupeKey, role, 2) + ":after:1"
	ack, err := writer.PublishStoredAck(ctx, bus.KeptRoleSubject(role), item, logical)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := reader.NextStoredMessage(ctx, bus.KeptRoleSubject(role), ack.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	notice := keptCopyExpiry(role, stored, item, time.Now(), false)
	if notice.Attempt != 2 {
		t.Fatalf("notice lost the validated attempt: %+v", notice)
	}
	if err := writer.PublishKeptCopyExpiry(ctx, notice); err != nil {
		t.Fatal(err)
	}
	held, err := reader.LastStoredMessage(ctx, bus.KeptExpiredSubject(role))
	if err != nil || !strings.HasPrefix(held.MsgID, "envoy.storage.v1.") {
		t.Fatalf("notice uses a clear physical ID: %q, %v", held.MsgID, err)
	}
	var received bus.KeptCopyExpiry
	if err := json.Unmarshal(held.Data, &received); err != nil || received.Attempt != 2 {
		t.Fatalf("keyless notice read: %+v, %v", received, err)
	}
	stored.Keep.Copy, stored.MsgID = nil, "unqualified"
	unknown := keptCopyExpiry(role, stored, item, time.Now(), false)
	if unknown.Attempt != 1 {
		t.Fatalf("legacy default attempt changed: %+v", unknown)
	}
}

func TestAKeyedForwardAndReceiptSurviveAKeylessSessionRelay(t *testing.T) {
	t.Parallel()
	rig := newReceiptRelayRig(t, nil)
	writer := keyedReaderWriter(t, rig.url)
	rig.relays.cfg.publishDeadLetter = writer.PublishStoredAs
	const holder, role, key = "ses_keyed_receipt", "keyed-receipt", "legion-outbox:707"
	session := startSessionStandIn(t, rig.url, holder, nil)
	rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
	item, header, receiptID := owedFrame(role, receiptDaemon, holder, key, true)
	if _, _, err := rig.harness.registry.SetRole(holder, rig.harness.config.machineID, role, false); err != nil {
		t.Fatal(err)
	}
	keep := bus.KeepOf(contracts.LegacyAgentSubject(holder), header)
	ack, err := writer.PublishStoredAckKeptFor(testwait.Context(t), contracts.LegacyAgentSubject(holder), item, header.Get(natsgo.MsgIdHdr), keep)
	if err != nil {
		t.Fatal(err)
	}
	frames := session.receive(t, 1)
	requireFrames(t, frames, item)
	raw, err := rig.harness.client.JS().GetMsg(bus.Stream, ack.Sequence)
	if err != nil || raw.Header.Get(bus.KeptReceiptIDHeader) != receiptID || raw.Header.Get(bus.KeptReceiptKeyHeader) != key || raw.Header.Get(bus.KeptReceiptRoleHeader) != role {
		t.Fatalf("stored forward changed clear receipt metadata: %+v, %v", raw, err)
	}
	session.reply(frames[0], bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, holder, ack.Sequence)
	requireReceipt(t, rig, item, receiptID, key, holder, role)
	held, err := rig.harness.client.LastStoredMessage(context.Background(), receiptReports)
	if err != nil || !strings.HasPrefix(held.MsgID, "envoy.storage.v1.") || held.MsgID == receiptID {
		t.Fatalf("receipt physical identity: %q, %v", held.MsgID, err)
	}
}
