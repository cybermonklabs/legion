package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

// relayReceiptPublishBound bounds the publish of one receipt (settleOwedReceipt) on the relay's
// clock: the frame waits for its answer before it is acknowledged or sent again, and no caller
// waits on it.
const relayReceiptPublishBound = 10 * time.Second

// relayReceiptDeliveries is the delivery of a frame at which a receipt that failed for a reason
// that can pass is sent no more (settleOwedReceipt): the session consumer has no delivery limit of
// its own (bus.SessionConsumers carries MaxDeliver -1), so without this a stream that never stores
// the receipt would have the session sent the frame for good. It is the durable's own limit
// (consumerMaxDeliver).
const relayReceiptDeliveries = consumerMaxDeliver

// The lines a receipt's send writes (settleOwedReceipt).
const (
	roleReceiptStoredLine    = "listener sent the receipt of a role message its holder's session took"
	roleReceiptRefusedLine   = "listener refused the receipt of a role message to its sender"
	roleReceiptNotStoredLine = "listener receipt of a role message not stored"
	roleReceiptAgainLine     = "listener receipt of a role message not stored; the session is sent the frame again"
)

// settleOwedReceipt ends a frame the session answered done that owes its sender a receipt
// (relayFrame.receipt, owedReceipt): the relay sends the receipt where it reads the session's
// answer, and only there, since an acknowledgement of the session's consumer does not mean the
// session received the frame. A frame the relay copies away to the role's next holder
// (takeOverFrame), one NATS refused as too large to relay (passTooLarge) and one an edge withholds
// from its socket are acknowledged with no done from the session, and send no receipt; the copy a
// takeover makes owes one of its own at its next holder.
//
// The receipt (keptRoleReceipt) names the session, so a sender learns which session took its
// message. The stream storing it is counted stored on envoy_role_receipts_total, logged at INFO, and
// the frame acknowledged. A receipt the stream would refuse for good is not published, as a dead
// letter is not (deadLetterRefusal: a sender that is not one subject token names another session's
// subject, or none), and one the stream refused for good (forwardRefused) is not sent again: each
// is counted refused, logged at ERROR, and the frame acknowledged. A receipt that failed for a
// reason that can pass has the frame sent again after its delay (relayNakDelayFor), so the
// session answers it done again, as Envoy's at-least-once delivery allows (R4), and the receipt is
// sent again under the same id, which the stream keeps once; at the frame's relayReceiptDeliveries
// th delivery it is counted not_stored, logged at WARN, and the frame acknowledged.
//
// It runs off the reply callback (onReply), counted in lines, so a publish that waits holds up no
// other session's reply, and a stop waits for it.
func (m *sessionRelays) settleOwedReceipt(frame *relayFrame) {
	sessionID := frame.run.sessionID
	receipt, msgID := keptRoleReceipt(frame.receipt, frame.item, sessionID, frame.storedAt, m.clk().Now())
	attrs := []slog.Attr{slog.String("role", frame.receipt.Role), slog.String("event_id", frame.item.EventID),
		slog.String("source_session", frame.item.SourceSession), slog.String("holder", sessionID),
		slog.String("receipt", frame.receipt.ID), slog.Uint64("delivered", frame.delivered)}
	err := deadLetterRefusal(frame.item.SourceSession, receipt)
	if err == nil {
		ctx, cancel := clock.WithShownTimeout(m.clk(), context.Background(), relayReceiptPublishBound)
		err = m.cfg.publishDeadLetter(ctx, receipt.Topic, receipt, msgID)
		cancel()
		switch {
		case err == nil:
			m.cfg.roleReceipts.Inc([2]string{"result", "stored"})
			m.logger.Info(roleReceiptStoredLine, attrs...)
			m.answerConsumer(frame, relayReplyDone, frame.acker.Ack())
			return
		case !forwardRefused(err) && frame.delivered < relayReceiptDeliveries:
			m.logger.Warn(roleReceiptAgainLine, append(attrs, slog.String("error", err.Error()))...)
			m.answerConsumer(frame, relayReplyNak, frame.acker.NakWithDelay(relayNakDelayFor(m.nakDelay, frame.delivered)))
			return
		case !forwardRefused(err):
			m.cfg.roleReceipts.Inc([2]string{"result", "not_stored"})
			m.logger.Warn(roleReceiptNotStoredLine, append(attrs, slog.String("error", err.Error()))...)
			m.answerConsumer(frame, relayReplyDone, frame.acker.Ack())
			return
		}
	}
	m.cfg.roleReceipts.Inc([2]string{"result", "refused"})
	m.logger.Error(roleReceiptRefusedLine, append(attrs, slog.String("error", err.Error()))...)
	m.answerConsumer(frame, relayReplyDone, frame.acker.Ack())
}

// answerConsumer logs err, the consumer's refusal of the answer reply sent for frame, as onReply
// logs its own.
func (m *sessionRelays) answerConsumer(frame *relayFrame, reply string, err error) {
	if err != nil {
		m.logger.Warn("session relay could not answer the consumer for a frame", slog.String("session_id", frame.run.sessionID), slog.String("reply", reply), slog.String("error", err.Error()))
	}
}
