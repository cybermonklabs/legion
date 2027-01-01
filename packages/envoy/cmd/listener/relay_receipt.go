package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

const relayReceiptPublishBound = 10 * time.Second

const relayReceiptDeliveries = consumerMaxDeliver

const (
	roleReceiptStoredLine    = "listener sent the receipt of a role message its holder's session took"
	roleReceiptRefusedLine   = "listener refused the receipt of a role message to its sender"
	roleReceiptNotStoredLine = "listener receipt of a role message not stored"
	roleReceiptAgainLine     = "listener receipt of a role message not stored; the session is sent the frame again"

	controllerFeedReceiptFullLine = "listener could not store a controller feed receipt because the receipt store is full; " +
		"the holder's session took the feed, so the listener acknowledges it and Dispatch sends it again only once the holder's mailbox no longer holds it"
)

func (m *sessionRelays) settleOwedReceipt(parent context.Context, frame *relayFrame) time.Time {
	sessionID := frame.run.sessionID
	sender := frame.item.SourceSession
	if frame.receipt.Project != "" {
		sender = ciphertoken.LegionDaemonSessionPrefix + frame.receipt.Project
	}
	receipt, msgID, daemon := keptRoleReceipt(frame.receipt, frame.item, sessionID, frame.storedAt, m.clk().Now())
	attrs := []slog.Attr{slog.String("role", frame.receipt.Role), slog.String("event_id", frame.item.EventID),
		slog.String("source_session", frame.item.SourceSession), slog.String("holder", sessionID),
		slog.String("receipt", frame.receipt.ID), slog.Uint64("delivered", frame.delivered)}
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
			m.cfg.roleReceipts.Inc([2]string{"result", "stored"})
			m.logger.Info(roleReceiptStoredLine, attrs...)
			m.acknowledgeAnswered(frame)
			return time.Time{}
		case !forwardRefused(err) && frame.delivered < relayReceiptDeliveries:
			m.logger.Warn(roleReceiptAgainLine, append(attrs, slog.String("error", err.Error()))...)
			delay := relayNakDelayFor(m.nakDelay, frame.delivered)
			m.answerConsumer(frame, bus.RelayReplyNak, frame.acker.NakWithDelay(delay))
			return m.clk().Now().Add(delay)
		case !forwardRefused(err):
			m.cfg.roleReceipts.Inc([2]string{"result", "not_stored"})
			m.logger.Warn(roleReceiptNotStoredLine, append(attrs, slog.String("error", err.Error()))...)
			m.acknowledgeAnswered(frame)
			return time.Time{}
		}
	}
	m.cfg.roleReceipts.Inc([2]string{"result", "refused"})
	m.logger.Error(roleReceiptRefusedLine, append(attrs, slog.String("error", err.Error()))...)
	m.acknowledgeAnswered(frame)
	return time.Time{}
}

// settleControllerFeedReceipt stores the receipt of a feed the holder's session took, then
// acknowledges the frame. A receipt the store refuses as full (bus.ErrControllerFeedReceiptsFull)
// is logged and counted, and the frame is acknowledged as well: the session has the feed, and a
// retry stores nothing until the store has room, so sending the feed again would only repeat it to
// the holder and hold one of its consumer's unacknowledged messages. Dispatch's custody, which finds
// no receipt, sends the feed again only once the holder's mailbox no longer holds a copy. Any other
// failure gives the frame back with the nak ladder's delay, so the feed is sent again and the
// receipt written at its next acceptance.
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
	if err == nil {
		if frame.receipt.ID != "" {
			return m.settleOwedReceipt(parent, frame)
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
	if reply == bus.RelayReplyDone && frame.withheld {
		m.framesMu.Lock()
		m.withheldLocked(frame.relay, frame.streamID, frame.streamSeq)
		m.framesMu.Unlock()
	}
}
