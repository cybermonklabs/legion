package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARelaySocketRechecksTheStoredNoticeRecipientBeforeForwarding(t *testing.T) {
	t.Parallel()
	const limit = 4 << 10
	const sessionID = "ses_notice_recipient"
	owner := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	rig := newRelaySocketReplica(t, owner.url, relaySocketRigConfig{
		checkEvery:     relaySocketTestCheck,
		connectOptions: []bus.ConnectOption{bus.WithMaxPayloadCap(limit)},
	})
	subject := contracts.LegacyAgentSubject(sessionID)
	var original contracts.Envelope
	if err := json.Unmarshal(routed(t, issueEvent("PRIV", "comment.created", comment("PRIV-1", "private body")), subject, ""), &original); err != nil {
		t.Fatal(err)
	}
	original.PayloadSummary = strings.Repeat("private summary ", limit)
	data := marshalListenerEnvelope(t, original)
	stored, err := owner.harness.client.JS().Publish(subject, data)
	if err != nil {
		t.Fatal(err)
	}
	streamID, err := owner.harness.client.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	header := bus.RelayFrameHeader(subject, stored.Sequence, streamID, 1, time.Now(), false, bus.RelayGapRetention)
	headerBytes := int64(bus.MessageBytes(&natsgo.Msg{Header: header}))
	noticeOf := func(data []byte) []byte {
		t.Helper()
		notice, _, err := newTooLargeMessage(bus.SessionMessage{Subject: subject, StreamSeq: stored.Sequence, Data: data}, streamID,
			int64(len(data))+headerBytes, limit, relayNoticeTestIssuedAt).fitting(limit - headerBytes)
		if err != nil {
			t.Fatal(err)
		}
		return notice
	}
	notice := noticeOf(data)
	var allowed atomic.Bool
	var readable atomic.Pointer[json.RawMessage]
	checked := make(chan bus.SessionMessage, 4)
	rig.sockets.recipient = func(_ context.Context, receiving string, message bus.SessionMessage) frameVerdict {
		if receiving != sessionID {
			t.Errorf("recipient check named %q, want %q", receiving, sessionID)
		}
		checked <- message
		if !allowed.Load() {
			return frameGivesBack()
		}
		return frameVerdict{action: framePass, projected: readable.Load()}
	}
	client, _ := rig.open(t, sessionID)
	client.subscribeOwn(sessionID)
	reply := relayFrameReceipt(sessionID)
	receipts, err := owner.harness.client.Connection().SubscribeSync(reply)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = receipts.Unsubscribe() })
	if err := owner.harness.client.Connection().FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	publish := func(payload []byte) {
		t.Helper()
		if err := owner.harness.client.Connection().PublishMsg(&natsgo.Msg{Subject: bus.DeliverSubject(sessionID), Reply: reply, Header: header, Data: payload}); err != nil {
			t.Fatal(err)
		}
	}
	publish(notice)
	judged := testwait.Receive(t, "the stored original's recipient check", checked)
	if judged.Subject != subject || judged.StreamSeq != stored.Sequence || !bytes.Equal(judged.Data, data) {
		t.Fatalf("the recipient check received %s at %d: %.200s, want the stored original at %d", judged.Subject, judged.StreamSeq, judged.Data, stored.Sequence)
	}
	refused, err := receipts.NextMsgWithContext(testwait.Context(t))
	if err != nil || string(refused.Data) != bus.RelayReplyNak {
		t.Fatalf("the denied notice's receipt = %v (%v), want nak", refused, err)
	}
	marker := listenerTestEnvelope(subject, "notice-recipient-marker")
	publish(marshalListenerEnvelope(t, marker))
	if got := envelopeOf(t, client.next(listenerWaitBound(t))); got.EventID != marker.EventID {
		t.Fatalf("the socket leaked %s before the marker %s", got.EventID, marker.EventID)
	}
	allowed.Store(true)
	publish(notice)
	if got := client.next(listenerWaitBound(t)); !bytes.Equal(got.data(t), notice) {
		t.Fatalf("the recovered notice = %.200s, want the original notice unchanged", got.data(t))
	}
	original.PayloadSummary = strings.Repeat("readable summary ", limit)
	narrowed := json.RawMessage(marshalListenerEnvelope(t, original))
	readable.Store(&narrowed)
	publish(notice)
	publish(noticeOf(narrowed))
	if got := client.next(listenerWaitBound(t)); !bytes.Equal(got.data(t), noticeOf(narrowed)) {
		t.Fatalf("the notice after Dispatch narrowed the message = %.200s, want only the one built from what the receiver may read", got.data(t))
	}
}

func TestANoticeAppliesDispatchBeforeTheSocketsFinalCut(t *testing.T) {
	t.Parallel()
	const limit, sessionID = 4 << 10, "ses_notice_three_cuts"
	rig := newClaimedNoticeRig(t, limit, sessionID, "PUB")
	subject := contracts.LegacyAgentSubject(sessionID)
	data := crossedEvent(t, subject, strings.Repeat("t", limit), "MID-1", "ALT-1")
	seq := rig.store(t, subject, data)
	header := crossedHeader(subject, rig.streamID, seq, "MID PUB")
	registered := crossedCut(t, sessionID, subject, data, "MID", "PUB")
	judged := 0
	rig.socket.sockets.recipient = func(_ context.Context, receiving string, message bus.SessionMessage) frameVerdict {
		judged++
		if receiving != sessionID || message.StreamSeq != seq || !bytes.Equal(message.Data, registered) {
			t.Errorf("Dispatch was asked about %s at %d: %s, want the source event after its registration cut", receiving, message.StreamSeq, message.Data)
		}
		if !bytes.Contains(message.Data, []byte(`\"project\"`)) || !bytes.Contains(message.Data, []byte("MID-1")) {
			t.Errorf("Dispatch received the final socket projection instead of the source event: %s", message.Data)
		}
		return framePasses()
	}
	notice := rig.notice(t, subject, seq, registered, header)
	verdict, err := rig.socket.noticeVerdict(&natsgo.Msg{Header: header, Data: notice}, subject)
	if err != nil || verdict.action != framePass || judged != 1 {
		t.Fatalf("the notice was not judged once before projection: %+v, %v, checks=%d", verdict, err, judged)
	}
	plain := crossedHeader(subject, rig.streamID, seq)
	want := rig.notice(t, subject, seq, crossedEvent(t, subject, strings.Repeat("t", limit)), plain)
	if got := verdict.data(notice); !bytes.Equal(got, want) {
		t.Fatalf("the notice after all three cuts = %s, want %s", got, want)
	}
}
