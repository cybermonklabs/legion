package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

const relayReceiptPublishBound = 10 * time.Second

const relayReceiptDeliveries = consumerMaxDeliver

const (
	roleReceiptStoredLine    = "listener sent the receipt of a role message its holder's session took"
	roleReceiptRefusedLine   = "listener refused the receipt of a role message to its sender"
	roleReceiptNotStoredLine = "listener receipt of a role message not stored"
	roleReceiptAgainLine     = "listener receipt of a role message not stored; the session is sent the frame again"
)

func (m *sessionRelays) settleOwedReceipt(parent context.Context, frame *relayFrame) time.Time {
	sessionID := frame.run.sessionID
	receipt, msgID, daemon := keptRoleReceipt(frame.receipt, frame.item, sessionID, frame.storedAt, m.clk().Now())
	attrs := []slog.Attr{slog.String("role", frame.receipt.Role), slog.String("event_id", frame.item.EventID),
		slog.String("source_session", frame.item.SourceSession), slog.String("holder", sessionID),
		slog.String("receipt", frame.receipt.ID), slog.Uint64("delivered", frame.delivered)}
	err := errors.New("the message's sender is no Legion daemon's session, so its receipt has no report subject")
	if daemon {
		err = deadLetterRefusal(frame.item.SourceSession, receipt)
	}
	if daemon && err == nil {
		ctx, cancel := clock.WithShownTimeout(m.clk(), parent, relayReceiptPublishBound)
		err = m.cfg.publishDeadLetter(ctx, receipt.Topic, receipt, msgID)
		cancel()
		switch {
		case err == nil:
			m.cfg.roleReceipts.Inc([2]string{"result", "stored"})
			m.logger.Info(roleReceiptStoredLine, attrs...)
			m.answerConsumer(frame, relayReplyDone, frame.acker.Ack())
			return time.Time{}
		case !forwardRefused(err) && frame.delivered < relayReceiptDeliveries:
			delay := relayNakDelayFor(m.nakDelay, frame.delivered)
			m.framesMu.Lock()
			disowned := frame.run.disowned
			m.framesMu.Unlock()
			if disowned || m.handOverLeft() <= 0 {
				m.logger.Warn("listener receipt not stored; left the frame to the next relay", append(attrs, slog.String("error", err.Error()))...)
				return time.Time{}
			}
			m.answerConsumer(frame, relayReplyNak, frame.acker.NakWithDelay(delay))
			m.logger.Warn(roleReceiptAgainLine, append(attrs, slog.String("error", err.Error()))...)
			return m.clk().Now().Add(delay)
		case !forwardRefused(err):
			m.cfg.roleReceipts.Inc([2]string{"result", "not_stored"})
			m.logger.Warn(roleReceiptNotStoredLine, append(attrs, slog.String("error", err.Error()))...)
			m.answerConsumer(frame, relayReplyDone, frame.acker.Ack())
			return time.Time{}
		}
	}
	m.cfg.roleReceipts.Inc([2]string{"result", "refused"})
	m.logger.Error(roleReceiptRefusedLine, append(attrs, slog.String("error", err.Error()))...)
	m.answerConsumer(frame, relayReplyDone, frame.acker.Ack())
	return time.Time{}
}

func (m *sessionRelays) answerConsumer(frame *relayFrame, reply string, err error) {
	if err != nil {
		m.logger.Warn("session relay could not answer the consumer for a frame", slog.String("session_id", frame.run.sessionID), slog.String("reply", reply), slog.String("error", err.Error()))
	}
}
