package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

// relayReceiptPublishBound limits a receipt publish. A pause probe can have less
// time left in its enclosing call budget.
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
// (takeOverFrame) is acknowledged with no done from the session, and sends no receipt; the copy a
// takeover makes owes one of its own at its next holder. A message whose frame NATS refused as too
// large to relay goes to the session as a notice in its place, under a reply subject of the
// notice's own (noticeReply), whose done settles the message and sends no receipt, since the
// session never receives the message; a done for a whole frame of it, which a probe can send
// before or after a notice, still sends one. An edge listener's relay socket answers a frame it
// withholds from its session done with the Envoy-Relay-Withheld header (relayHeaderWithheld),
// which sends no receipt either.
// A session of an edge listener that answers a frame done sends its receipt as any other does: the
// edge's grant publishes the report subject of each project it serves (natsgrant.Edge). The
// receipt goes to the sending daemon's project (daemonReports), not the role's; the two are one
// while a daemon publishes to its own project's roles, as the notice core does. A receipt of a
// daemon's message to a role of a project the edge serves, from a daemon of a project it does not,
// is refused by NATS, logged at ERROR and not sent again. A
// done means the session's client wrote the frame or gave it up (relayReplyDone): a client that
// could not show a message after its host's retries shows the session a failure notice naming it,
// and answers done, so its receipt says the session holds the message, readable in its inbox.
//
// The receipt (keptRoleReceipt) names the session, so a sender learns which session took its
// message, and goes on the report subject of the daemon that sent it (daemonReports). A frame whose
// sender is no daemon's session has no such subject and sends none, refused for good. The stream
// storing it is counted stored on envoy_role_receipts_total, logged at INFO, and the frame
// acknowledged; a relay that restarts with that publish in flight sends it again, and counts and
// logs it again, under the same id, which the stream keeps once. A receipt the stream would refuse
// for good is not published, as a dead letter is not (deadLetterRefusal: a sender that is not one
// subject token), and one the stream refused for good (forwardRefused) is not sent again: each is
// counted refused, logged at ERROR, and the frame acknowledged. A receipt that failed for a reason
// that can pass has the frame sent again after its delay (relayNakDelayFor), so the session
// answers it done again, as Envoy's at-least-once delivery allows (R4), and the receipt is sent
// again under the same id, which the stream keeps once; once the frame has been delivered
// relayReceiptDeliveries times in all, however many of those were the receipt's tries, the next
// failure is counted not_stored, logged at WARN, and the frame acknowledged.
//
// The reply callback runs it in a separate goroutine. A pause probe runs it before rewinding
// and uses the returned retry deadline so a new consumer cannot bypass NAK's delay.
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
			// Another listener may already have recreated the consumer under the same name.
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

// answerConsumer logs err, the consumer's refusal of the answer reply sent for frame, as onReply
// logs its own.
func (m *sessionRelays) answerConsumer(frame *relayFrame, reply string, err error) {
	if err != nil {
		m.logger.Warn("session relay could not answer the consumer for a frame", slog.String("session_id", frame.run.sessionID), slog.String("reply", reply), slog.String("error", err.Error()))
	}
}
