package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestALiveHolderForwardTooLargeOnlyForItsOriginLineReachesTheHolderAsANoticeAndTheNextForwardFollows(t *testing.T) {
	t.Parallel()
	const limit = 8 << 10
	const role, holder, sender = "live-forward-size", "ses_live_forward_size_holder", "ses_live_forward_size_sender"
	listener := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, testnats.URL(t), bus.WithMaxPayloadCap(limit)))
	claimRoleWith(t, listener, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
	_, epoch, err := readRoleClaimHolder(testwait.Context(t), listener.config, role)
	if err != nil {
		t.Fatalf("read %s's claim: %v", role, err)
	}
	topic := contracts.RoleTopicPrefix + role
	agent := contracts.LegacyAgentSubject(holder)

	large := listenerCopy(role, sender, "a role message near the limit")
	large.Payload = "x"
	stored := func(header natsgo.Header) int {
		forward := roleForward{item: large, sessionID: holder, holderEpoch: epoch}
		header.Set(natsgo.MsgIdHdr, forward.msgID(agent))
		return bus.MessageBytes(&natsgo.Msg{Header: header, Data: marshalListenerEnvelope(t, forward.forwarded())})
	}
	large.Payload = strings.Repeat("x", 1+limit-stored(natsgo.Header{}))
	if bytes := stored(natsgo.Header{}); bytes != limit {
		t.Fatalf("UNKNOWN: the forward with no origin line takes %d bytes, want exactly the limit of %d", bytes, limit)
	}
	refused := stored(natsgo.Header{originWire: {topic}})
	if refused <= limit {
		t.Fatalf("UNKNOWN: the forward with its origin line takes %d bytes, within the limit of %d", refused, limit)
	}
	exceptions, err := listener.client.Conn.SubscribeSync(bus.ExceptionTopicPrefix + topic)
	if err != nil {
		t.Fatalf("subscribe to the role's exceptions: %v", err)
	}
	t.Cleanup(func() { _ = exceptions.Unsubscribe() })
	if err := listener.client.Conn.Flush(); err != nil {
		t.Fatalf("flush the exception subscription: %v", err)
	}

	deliver := func(cfg listenerDeliveryHandlerConfig, item contracts.Envelope) {
		t.Helper()
		coreNATSDeliveryHandler(cfg)(&natsgo.Msg{Subject: topic, Data: marshalListenerEnvelope(t, item)})
		cfg.roleForwards.settled(t)
	}
	deliver(listener.config, large)
	another := listener.config
	another.dedupeCache = dedupe.New[bus.MsgKey](10 * time.Minute)
	another.attemptCache = dedupe.New[bus.MsgKey](5 * time.Minute)
	t.Cleanup(another.dedupeCache.Stop)
	t.Cleanup(another.attemptCache.Stop)
	var noticeAcks []bus.StoredAck
	forward := another.forwardRole
	another.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
		wait, err := forward(ctx, subject, item, msgID, timeout, keep)
		if err != nil || item.Source != "envoy" {
			return wait, err
		}
		return func() (bus.StoredAck, error) {
			ack, err := wait()
			if err == nil {
				noticeAcks = append(noticeAcks, ack)
			}
			return ack, err
		}, nil
	}
	letterPublishes := 0
	publishLetter := another.publishDeadLetter
	another.publishDeadLetter = func(ctx context.Context, subject string, letter contracts.Envelope, msgID string) error {
		letterPublishes++
		return publishLetter(ctx, subject, letter, msgID)
	}
	deliver(wireTestRoleForwarder(t, another), large)
	next := listenerCopy(role, sender, "the next role message")
	deliver(listener.config, next)

	frames := sentTo(t, listener.client, holder)
	if len(frames) != 2 {
		t.Fatalf("the holder's subject holds %+v, want the notice of %s once, then %s", frames, large.EventID, next.EventID)
	}
	notice := frames[0]
	var payload relayTooLargePayload
	if err := json.Unmarshal([]byte(notice.Payload), &payload); err != nil || notice.Source != "envoy" || payload.Reason != "too_large" ||
		payload.EventID != large.EventID || payload.OriginalTopic != topic || payload.MaxPayload != limit || payload.FrameSize != int64(refused) {
		t.Fatalf("the holder's first message = %+v, payload %+v (%v); want envoy's notice that %s on %s took %d bytes against the limit of %d",
			notice, payload, err, large.EventID, topic, refused, limit)
	}
	if frames[1].EventID != next.EventID || frames[1].PayloadSummary != next.PayloadSummary {
		t.Fatalf("the holder's second message = %+v, want the next role message %s whole", frames[1], next.EventID)
	}
	requireOrigin(t, "the holder's notice", originsOf(t, listener.client, agent, notice.EventID), topic)

	letters := sentTo(t, listener.client, sender)
	if len(letters) != 1 || letters[0].Source != "envoy" || letters[0].SourceEventID != large.EventID ||
		!strings.HasPrefix(letters[0].DedupeKey, deadLetterKeyPrefix) || !strings.Contains(letters[0].Payload, "too large") {
		t.Fatalf("the sender's subject holds %+v, want one dead letter saying %s was too large", letters, large.EventID)
	}
	if len(noticeAcks) != 1 || !noticeAcks[0].Duplicate || letterPublishes != 1 {
		t.Fatalf("a listener that had not seen the forward stored its notice with acks %+v and published %d dead letters; want one notice store the stream takes as a duplicate and one dead letter publish",
			noticeAcks, letterPublishes)
	}
	noException(t, exceptions)
}
