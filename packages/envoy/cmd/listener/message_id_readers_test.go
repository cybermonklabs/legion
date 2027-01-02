package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func keyedReaderWriter(t *testing.T, uri string) *bus.Client {
	t.Helper()
	writer, err := bus.Connect([]string{uri}, bus.WithEnvironment(keyedProofEnvironment(t)))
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
			identity := &bus.KeptCopyIdentity{Key: item.DedupeKey, Role: role, Frame: original.Sequence, Attempt: 1}
			logical := identity.LogicalID()
			ack, err := writer.PublishStoredAckKeptFor(ctx, subject, first, logical, bus.Keep{Receipts: true, WriterCopy: identity})
			if err != nil {
				t.Fatal(err)
			}
			again, err := writer.PublishStoredAckKeptFor(ctx, subject, second, logical, bus.Keep{Receipts: true, WriterCopy: identity})
			if err != nil || !again.Duplicate || ack.Sequence != again.Sequence {
				t.Fatalf("copy/mark arbitration changed: %+v, %+v, %v", ack, again, err)
			}
			withdrawn, reaches, err := keptMarkAt(ctx, *d.delivery, role, ack.Sequence)
			if err != nil || withdrawn != markFirst || !reaches {
				t.Fatalf("keyless mark read = %t, a copy that counts %t, %v; want %t on a copy that counts", withdrawn, reaches, err, markFirst)
			}
			wakes, err := keptLaneWakesItsRole(ctx, *d.delivery, keptLaneWait{lane: keptLane{role: role}, from: 1}, time.Now(), 20)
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
	for index, metadata := range []string{"", "{", "1 1 1 0 d3Jvbmc"} {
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
		if withdrawn, reaches, err := keptMarkAt(ctx, *d.delivery, role, ack.Sequence); err != nil || withdrawn || reaches {
			t.Fatalf("a copy with metadata %q reads as a mark %t and as one that reaches the role %t (%v), want neither: nobody delivers that copy", metadata, withdrawn, reaches, err)
		}
	}
	const role, holder = "invalid-keyed-mark", "ses_invalid_keyed_mark"
	wakes, err := keptLaneWakesItsRole(ctx, *d.delivery, keptLaneWait{lane: keptLane{role: role}, from: 1}, time.Now(), 20)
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
	identity := &bus.KeptCopyIdentity{Key: item.DedupeKey, Role: role, Attempt: 1}
	_, err := writer.PublishStoredAckKeptFor(ctx, bus.KeptRoleSubject(role), item, identity.LogicalID(), bus.Keep{WriterCopy: identity})
	if err != nil {
		t.Fatal(err)
	}
	identity = &bus.KeptCopyIdentity{Key: item.DedupeKey, Role: role, Attempt: 2, After: 1}
	ack, err := writer.PublishStoredAckKeptFor(ctx, bus.KeptRoleSubject(role), item, identity.LogicalID(), bus.Keep{WriterCopy: identity})
	if err != nil {
		t.Fatal(err)
	}
	stored, err := reader.NextStoredMessage(ctx, bus.KeptRoleSubject(role), ack.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	notice := keptCopyExpiry(role, stored, item, time.Now(), rolenotice.Drop{Reason: rolenotice.Expired})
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
	unknown := keptCopyExpiry(role, stored, item, time.Now(), rolenotice.Drop{Reason: rolenotice.Expired})
	if unknown.Attempt != 1 {
		t.Fatalf("legacy default attempt changed: %+v", unknown)
	}
}

// A listener that holds the message id key stores a forward notice under the storage id derived
// from the notice's own id (bus.KeptForwardedMsgID), as it stores an expiry notice, so the stored
// id names no role. A second walk's notice of the same copy derives the same id, and the stream
// holds one notice. With the notice's own id stored in its place, the id names the role.
func TestAKeyedListenersForwardNoticeIsStoredOnceUnderAStorageID(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	reader := setupPublishTestClientOn(t, uri)
	writer := keyedReaderWriter(t, uri)
	ctx := testwait.Context(t)
	const role = "keyed-forward-notice"
	notice := bus.KeptCopyForwarded{
		NoticedCopy: bus.NoticedCopy{
			EventID: "evt_keyed_forward", SourceEventID: "dispatch-post:keyed-forward", Role: role,
			DedupeKey: bus.PublishDedupePrefix + "keyed-forward", Sequence: 7, KeptAt: time.Now().UnixMilli(),
		},
		Session: "ses_keyed_forward", ForwardedAt: time.Now().UnixMilli(),
	}
	for range 2 {
		if err := writer.PublishKeptCopyForwarded(ctx, notice); err != nil {
			t.Fatalf("store the forward notice: %v", err)
		}
	}
	var told []bus.StoredMessage
	for seq := uint64(1); ; {
		stored, err := reader.NextStoredMessage(ctx, bus.KeptForwardedSubject(role), seq)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			break
		}
		if err != nil {
			t.Fatalf("read role %s's forward notices after %d: %v", role, seq, err)
		}
		told = append(told, stored)
		seq = stored.Sequence + 1
	}
	if len(told) != 1 || !strings.HasPrefix(told[0].MsgID, "envoy.storage.v1.") || strings.Contains(told[0].MsgID, role) {
		ids := make([]string, 0, len(told))
		for _, stored := range told {
			ids = append(ids, stored.MsgID)
		}
		t.Fatalf("the forward subject holds notices under the ids %q, want one notice under a storage id that names no role", ids)
	}
}

func TestAKeyedForwardAndReceiptSurviveAKeylessSessionRelay(t *testing.T) {
	t.Parallel()
	rig := newReceiptRelayRig(t, nil)
	writer := keyedReaderWriter(t, rig.url)
	rig.relays.cfg.publishDeadLetter = writer.PublishOwnNotice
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

func TestARelayReceiptCannotOccupyAnotherPublicationsStoredIdentity(t *testing.T) {
	t.Parallel()
	for _, keyed := range []bool{false, true} {
		name := "clear"
		if keyed {
			name = "keyed"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newReceiptRelayRig(t, nil)
			writer := rig.harness.client
			if keyed {
				writer = keyedReaderWriter(t, rig.url)
			}
			rig.relays.cfg.publishDeadLetter = writer.PublishOwnNotice
			const holder, role, key = "ses_receipt_identity", "receipt-identity", "legion-outbox:708"
			const replayID = "replay:check_run:receipt-epoch:71"
			session := startSessionStandIn(t, rig.url, holder, answerDone)
			rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
			item, header, _ := owedFrame(role, receiptDaemon, holder, key, true)
			item.SourceSession = ""
			header.Set(bus.KeptReceiptIDHeader, replayID)
			header.Set(bus.KeptReceiptProjectHeader, "EXAMPLE")
			seq := storeOwed(t, rig, holder, item, header)
			requireFrames(t, session.receive(t, 1), item)
			awaitAcked(t, rig.consumers, holder, seq)

			replay := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "the real replay"}, contracts.LegacyAgentSubject("ses_real_replay"), replayID)
			ack, err := writer.PublishStoredAck(testwait.Context(t), replay.Topic, replay, replayID)
			if err != nil || ack.Duplicate {
				t.Fatalf("the receipt occupied the replay identity: %+v, %v", ack, err)
			}
			stored, err := writer.NextStoredMessage(testwait.Context(t), replay.Topic, ack.Sequence)
			if err != nil || string(stored.Data) != string(marshalListenerEnvelope(t, replay)) {
				t.Fatalf("the replay was replaced by a receipt: %+v, %v", stored, err)
			}
			if receipts := reportsOn(t, rig.harness.client, receiptReports); len(receipts) != 0 {
				t.Fatalf("the listener stored a receipt under an unrelated identity: %+v", receipts)
			}
		})
	}
}

func TestASessionsOwnSubjectCannotOweAnotherHoldersReceipt(t *testing.T) {
	t.Parallel()
	for _, keyed := range []bool{false, true} {
		name := "clear"
		if keyed {
			name = "keyed"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newReceiptRelayRig(t, nil)
			writer := rig.harness.client
			if keyed {
				writer = keyedReaderWriter(t, rig.url)
			}
			rig.relays.cfg.publishDeadLetter = writer.PublishOwnNotice
			const holder, role, key = "ses_receipt_subject", "receipt-subject", "legion-outbox:709"
			session := startSessionStandIn(t, rig.url, holder, nil)
			rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
			item, header, receiptID := owedFrame(role, receiptDaemon, holder, key, true)
			if _, _, err := rig.harness.registry.SetRole(holder, rig.harness.config.machineID, role, false); err != nil {
				t.Fatal(err)
			}
			own := item
			own.Topic = contracts.AgentSubject("EXAMPLE", holder)
			header.Set(natsgo.MsgIdHdr, "session-receipt-copy")
			forged, err := rig.harness.client.JS().PublishMsg(&natsgo.Msg{Subject: own.Topic, Header: header, Data: marshalListenerEnvelope(t, own)})
			if err != nil {
				t.Fatal(err)
			}
			frame := session.receive(t, 1)[0]
			requireFrames(t, []relayedFrame{frame}, own)
			session.reply(frame, bus.RelayReplyDone)
			awaitAcked(t, rig.consumers, holder, forged.Sequence)
			if receipts := reportsOn(t, rig.harness.client, receiptReports); len(receipts) != 0 {
				t.Fatalf("a session-owned subject generated a holder receipt: %+v", receipts)
			}

			_, genuineHeader, _ := owedFrame(role, receiptDaemon, holder, key, true)
			keep := bus.KeepOf(contracts.LegacyAgentSubject(holder), genuineHeader)
			genuine, err := writer.PublishStoredAckKeptFor(testwait.Context(t), contracts.LegacyAgentSubject(holder), item, genuineHeader.Get(natsgo.MsgIdHdr), keep)
			if err != nil || genuine.Duplicate {
				t.Fatalf("the real forward was already stored: %+v, %v", genuine, err)
			}
			frame = session.receive(t, 1)[0]
			requireFrames(t, []relayedFrame{frame}, item)
			session.reply(frame, bus.RelayReplyDone)
			awaitAcked(t, rig.consumers, holder, genuine.Sequence)
			requireReceipt(t, rig, item, receiptID, key, holder, role)
		})
	}
}

func TestASendersReceiptRequestOnARolesSubjectOwesNoReceipt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		keyed, kept bool
	}{
		{"clear, to the holder", false, false},
		{"keyed, to the holder", true, false},
		{"clear, to the next holder", false, true},
		{"keyed, to the next holder", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newReceiptRelayRig(t, nil)
			writer := rig.harness.client
			if row.keyed {
				writer = keyedReaderWriter(t, rig.url)
			}
			rig.relays.cfg.publishDeadLetter = writer.PublishOwnNotice
			cfg := rig.harness.config
			cfg.keepPublish, cfg.forwardRole = writer.PublishStoredAckKeptFor, startRoleForward(writer, clock.Real(), servesEachRole)
			cfg = wireTestRoleForwarder(t, cfg)
			const holder, role = "ses_receipt_role_subject", "receipt-role-subject"
			session := startSessionStandIn(t, rig.url, holder, nil)
			rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
			claim := func() {
				t.Helper()
				if _, _, err := rig.harness.registry.SetRole(holder, rig.harness.config.machineID, role, false); err != nil {
					t.Fatal(err)
				}
			}
			if !row.kept {
				claim()
			}
			item, header, _ := owedFrame(role, receiptDaemon, holder, "legion-outbox:710", true)
			coreNATSDeliveryHandler(cfg)(&natsgo.Msg{Subject: item.Topic, Header: header, Data: marshalListenerEnvelope(t, item)})
			if row.kept {
				testwait.Eventually(t, "the message to be kept for the role's next holder", func() bool {
					return len(storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(role))) == 1
				})
				claim()
				if err := drainKeptRole(testwait.Context(t), cfg, role, time.Now); err != nil {
					t.Fatal(err)
				}
			}
			frame := session.receive(t, 1)[0]
			requireFrames(t, []relayedFrame{frame}, item)
			session.reply(frame, bus.RelayReplyDone)
			awaitAcked(t, rig.consumers, holder, frame.seq)
			if receipts := reportsOn(t, rig.harness.client, receiptReports); len(receipts) != 0 {
				t.Fatalf("a sender's receipt request on the role's subject was answered: %+v", receipts)
			}
		})
	}
}
