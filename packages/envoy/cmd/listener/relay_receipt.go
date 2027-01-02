package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
)

const relayReceiptPublishBound = 10 * time.Second

const relayReceiptDeliveries = consumerMaxDeliver

const (
	roleReceiptStoredLine    = "listener sent the receipt of a role message its holder's session took"
	roleReceiptRefusedLine   = "listener refused the receipt of a role message to its sender"
	roleReceiptNotStoredLine = "listener receipt of a role message not stored"
	roleReceiptAgainLine     = "listener receipt of a role message not stored; the session is sent the frame again"
	roleReceiptLeftLine      = "listener receipt not stored; left the frame to the next relay"

	controllerFeedReceiptFullLine = "listener could not store a controller feed receipt because the receipt store is full; " +
		"the holder's session took the feed, so the listener acknowledges it and Dispatch sends it again only once the holder's mailbox no longer holds it"
)

type relayRoleReceipt struct {
	owed      bus.KeptReceipt
	item      contracts.Envelope
	storedAt  time.Time
	delivered uint64
}

type roleReceiptResult uint8

const (
	roleReceiptStored roleReceiptResult = iota
	roleReceiptRefused
	roleReceiptNotStored
	roleReceiptAgain
)

func (r roleReceiptResult) label() string {
	switch r {
	case roleReceiptStored:
		return "stored"
	case roleReceiptRefused:
		return "refused"
	}
	return "not_stored"
}

func (m *sessionRelays) settleOwedReceipt(ctx context.Context, sessionID string, record *relayRecord, identity *relayIdentity, owed *relayRoleReceipt, frame *relayFrame) time.Time {
	answer, comesAgain := m.sendOwedReceipt(ctx, sessionID, record, identity, owed, frame)
	if answer == bus.RelayReplyDone {
		m.acknowledgeAnswered(frame)
	}
	return comesAgain
}

func (m *sessionRelays) sendOwedReceipt(parent context.Context, sessionID string, record *relayRecord, identity *relayIdentity, owed *relayRoleReceipt, frame *relayFrame) (answer string, comesAgain time.Time) {
	sender := owed.item.SourceSession
	if owed.owed.Project != "" {
		sender = ciphertoken.LegionDaemonSessionPrefix + owed.owed.Project
	}
	receipt, msgID, daemon := keptRoleReceipt(owed.owed, owed.item, sessionID, owed.storedAt, m.clk().Now())
	delivered := owed.delivered
	if frame != nil {
		delivered = frame.delivered
	}
	attrs := []slog.Attr{slog.String("role", owed.owed.Role), slog.String("event_id", owed.item.EventID),
		slog.String("source_session", owed.item.SourceSession), slog.String("holder", sessionID),
		slog.String("receipt", owed.owed.ID), slog.Uint64("delivered", delivered)}
	result := roleReceiptRefused
	err := errors.New("the message's sender is no Legion daemon's session, so its receipt has no report subject")
	if daemon {
		err = noticeRefusal(sender, receipt)
	}
	if daemon && err == nil {
		ctx, cancel := clock.WithShownTimeout(m.clk(), parent, relayReceiptPublishBound)
		err = m.cfg.publishDeadLetter(ctx, receipt.Topic, receipt, msgID)
		cancel()
		switch {
		case err == nil:
			result = roleReceiptStored
		case !forwardRefused(err):
			result = roleReceiptNotStored
		}
	}
	m.framesMu.Lock()
	counted, answer := m.receiptResultLocked(record, identity, frame, result)
	disowned := false
	if frame != nil && answer != bus.RelayReplyDone {
		m.dropHeldAnswerLocked(sessionID, frame.expiryKey())
		disowned = frame.run.disowned
	}
	m.framesMu.Unlock()
	left := answer == bus.RelayReplyNak && (disowned || m.handOverLeft() <= 0)
	switch {
	case left:
		m.logger.Warn(roleReceiptLeftLine, append(attrs, slog.String("error", err.Error()))...)
		return "", time.Time{}
	case counted == roleReceiptAgain:
		m.logger.Warn(roleReceiptAgainLine, append(attrs, slog.String("error", err.Error()))...)
	case counted == roleReceiptStored:
		m.logger.Info(roleReceiptStoredLine, attrs...)
	case counted == roleReceiptRefused:
		m.logger.Error(roleReceiptRefusedLine, append(attrs, slog.String("error", err.Error()))...)
	case counted == roleReceiptNotStored:
		m.logger.Warn(roleReceiptNotStoredLine, append(attrs, slog.String("error", err.Error()))...)
	}
	if counted != roleReceiptAgain {
		m.cfg.roleReceipts.Inc([2]string{"result", counted.label()})
	}
	if answer != bus.RelayReplyNak {
		return answer, time.Time{}
	}
	delay := relayNakDelayFor(m.nakDelay, frame.delivered)
	m.answerConsumer(frame, bus.RelayReplyNak, frame.acker.NakWithDelay(delay))
	return answer, m.clk().Now().Add(delay)
}

func roleReceiptItem(item contracts.Envelope) contracts.Envelope {
	kept := contracts.Envelope{EventID: item.EventID, Source: item.Source, SourceSession: item.SourceSession,
		KeptAt: item.KeptAt, PayloadSummary: item.PayloadSummary}
	if item.Source == "dispatch" {
		kept.Payload = item.Payload
	}
	return kept
}

func (m *sessionRelays) ackFrame(frame *relayFrame) {
	held := relayHeldMessage{record: frame.relay, key: relayIdentityKey{streamID: frame.streamID, seq: frame.streamSeq}, identity: frame.identity}
	if held.identity == nil {
		m.framesMu.Lock()
		held.identity = frame.relay.messageLocked(held.key)
		m.framesMu.Unlock()
	}
	err := frame.acker.Ack()
	if err == nil {
		m.acknowledged(held)
	}
	m.answerConsumer(frame, bus.RelayReplyDone, err)
}

// settleControllerFeedReceipt stores the receipt of a feed the holder's session took, then
// acknowledges the frame. A receipt the store refuses as full (bus.ErrControllerFeedReceiptsFull)
// is logged and counted, and the frame is acknowledged as well: the session has the feed, and a
// retry stores nothing until the store has room, so sending the feed again would only repeat it to
// the holder and hold one of its consumer's unacknowledged messages. Dispatch's custody, which finds
// no receipt, sends the feed again only once the holder's mailbox no longer holds a copy. Where no
// receipt store exists (nats.ErrStreamNotFound), as before ENVOY_CONTROLLER_FEED_RECEIPTS is
// provisioned, the frame is acknowledged as a listener without receipts acknowledges it, and
// nothing is logged. Any other failure gives the frame back with the nak ladder's delay, so the feed
// is sent again and the receipt written at its next acceptance.
func (m *sessionRelays) settleControllerFeedReceipt(parent context.Context, frame *relayFrame) time.Time {
	ctx, cancel := clock.WithShownTimeout(m.clk(), parent, relayReceiptPublishBound)
	defer cancel()
	receipt := bus.ControllerFeedReceipt{Recipient: frame.run.sessionID, StreamID: frame.streamID, Sequence: frame.streamSeq}
	var err error
	if m.cfg.edge == nil {
		err = m.cfg.client.StoreControllerFeedReceipt(ctx, frame.feed, receipt)
	} else {
		err = sendControllerFeedIntake(ctx, m.cfg.client, frame.feed.Project, bus.ListenerSpelling(m.machineID), controllerFeedIntake{
			ControllerFeedReceipt: receipt, controllerFeedProof: frame.feedProof,
		})
	}
	if errors.Is(err, bus.ErrControllerFeedReceiptsFull) {
		m.cfg.feedReceiptsFull.Inc()
		m.logger.Error(controllerFeedReceiptFullLine,
			slog.String("role", frame.feed.Role), slog.Int64("event_id", frame.feed.EventID),
			slog.String("holder", frame.run.sessionID), slog.Any("error", err))
		err = nil
	}
	if errors.Is(err, nats.ErrStreamNotFound) {
		err = nil
	}
	if err == nil {
		m.framesMu.Lock()
		owed := m.receiptInFrameLocked(frame)
		m.framesMu.Unlock()
		if owed != nil {
			return m.settleOwedReceipt(parent, frame.run.sessionID, frame.relay, frame.identity, owed, frame)
		}
		m.acknowledgeAnswered(frame)
		return time.Time{}
	}
	m.logger.Warn("listener could not store a controller feed receipt; the consumer will deliver the feed again",
		slog.String("role", frame.feed.Role), slog.Int64("event_id", frame.feed.EventID),
		slog.String("holder", frame.run.sessionID), slog.Any("error", err))
	delay := relayNakDelayFor(m.nakDelay, frame.delivered)
	m.answerConsumer(frame, bus.RelayReplyNak, frame.acker.NakWithDelay(delay))
	return m.clk().Now().Add(delay)
}

func (m *sessionRelays) answerConsumer(frame *relayFrame, reply string, err error) {
	if err != nil {
		m.logger.Warn("session relay could not answer the consumer for a frame", slog.String("session_id", frame.run.sessionID), slog.String("reply", reply), slog.String("error", err.Error()))
		return
	}
	if reply == bus.RelayReplyDone && frame.withheld != nil {
		m.framesMu.Lock()
		m.withheldLocked(frame.relay, frame.streamID, frame.streamSeq)
		m.framesMu.Unlock()
	}
}
