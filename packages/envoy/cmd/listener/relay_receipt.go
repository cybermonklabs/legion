package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

const relayReceiptPublishBound = 10 * time.Second

const relayReceiptDeliveries = consumerMaxDeliver

const (
	roleReceiptStoredLine    = "listener sent the receipt of a role message its holder's session took"
	roleReceiptRefusedLine   = "listener refused the receipt of a role message to its sender"
	roleReceiptNotStoredLine = "listener receipt of a role message not stored"
	roleReceiptAgainLine     = "listener receipt of a role message not stored; the session is sent the frame again"
)

type relayRoleReceipt struct {
	owed      bus.KeptReceipt
	item      contracts.Envelope
	storedAt  time.Time
	delivered uint64
}

// settleOwedReceipt publishes the role receipt a message owes (owed) and answers the consumer
// through frame: an acknowledgement once the receipt is stored or given up, a nak for a failure
// that can pass. A message the relay already acknowledged has no frame to answer (nil): no copy of
// it comes again, so it answers nothing and gives up a failure that could pass.
func (m *sessionRelays) settleOwedReceipt(parent context.Context, sessionID string, record *relayRecord, identity *relayIdentity, owed *relayRoleReceipt, frame *relayFrame) time.Time {
	receipt, msgID, daemon := keptRoleReceipt(owed.owed, owed.item, sessionID, owed.storedAt, m.clk().Now())
	attrs := []slog.Attr{slog.String("role", owed.owed.Role), slog.String("event_id", owed.item.EventID),
		slog.String("source_session", owed.item.SourceSession), slog.String("holder", sessionID),
		slog.String("receipt", owed.owed.ID), slog.Uint64("delivered", owed.delivered)}
	answer := func() {
		if frame != nil {
			m.ackFrame(frame)
		}
	}
	err := errors.New("the message's sender is no Legion daemon's session, so its receipt has no report subject")
	if daemon {
		err = deadLetterRefusal(owed.item.SourceSession, receipt)
	}
	if daemon && err == nil {
		ctx, cancel := clock.WithShownTimeout(m.clk(), parent, relayReceiptPublishBound)
		err = m.cfg.publishDeadLetter(ctx, receipt.Topic, receipt, msgID)
		cancel()
		switch {
		case err == nil:
			m.receiptSettled(record, identity)
			m.cfg.roleReceipts.Inc([2]string{"result", "stored"})
			m.logger.Info(roleReceiptStoredLine, attrs...)
			answer()
			return time.Time{}
		case !forwardRefused(err) && owed.delivered < relayReceiptDeliveries && frame != nil:
			m.logger.Warn(roleReceiptAgainLine, append(attrs, slog.String("error", err.Error()))...)
			delay := relayNakDelayFor(m.nakDelay, owed.delivered)
			m.answerConsumer(frame, bus.RelayReplyNak, frame.acker.NakWithDelay(delay))
			return m.clk().Now().Add(delay)
		case !forwardRefused(err):
			m.receiptSettled(record, identity)
			m.cfg.roleReceipts.Inc([2]string{"result", "not_stored"})
			m.logger.Warn(roleReceiptNotStoredLine, append(attrs, slog.String("error", err.Error()))...)
			answer()
			return time.Time{}
		}
	}
	m.receiptSettled(record, identity)
	m.cfg.roleReceipts.Inc([2]string{"result", "refused"})
	m.logger.Error(roleReceiptRefusedLine, append(attrs, slog.String("error", err.Error()))...)
	answer()
	return time.Time{}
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
	err := frame.acker.Ack()
	if err == nil {
		m.framesMu.Lock()
		m.acknowledgedLocked(frame.relay, frame.identity)
		m.framesMu.Unlock()
	}
	m.answerConsumer(frame, bus.RelayReplyDone, err)
}

func (m *sessionRelays) answerConsumer(frame *relayFrame, reply string, err error) {
	if err != nil {
		m.logger.Warn("session relay could not answer the consumer for a frame", slog.String("session_id", frame.run.sessionID), slog.String("reply", reply), slog.String("error", err.Error()))
	}
}
