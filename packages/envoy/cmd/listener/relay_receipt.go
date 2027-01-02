package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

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
)

type relayRoleReceipt struct {
	owed      bus.KeptReceipt
	item      contracts.Envelope
	storedAt  time.Time
	delivered uint64
	copied    roleCopy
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
	if owed.copied.id != "" {
		return m.sendRoleCopyReceipt(parent, sessionID, record, identity, owed.copied, frame)
	}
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
	counted, answer, left := m.receiptResult(sessionID, record, identity, frame, result)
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
	return answer, m.nakForReceipt(frame, answer)
}

func (m *sessionRelays) receiptResult(sessionID string, record *relayRecord, identity *relayIdentity, frame *relayFrame, result roleReceiptResult) (counted roleReceiptResult, answer string, left bool) {
	m.framesMu.Lock()
	counted, answer = m.receiptResultLocked(record, identity, frame, result)
	disowned := false
	if frame != nil && answer != bus.RelayReplyDone {
		m.dropHeldAnswerLocked(sessionID, frame.expiryKey())
		disowned = frame.run.disowned
	}
	m.framesMu.Unlock()
	return counted, answer, answer == bus.RelayReplyNak && (disowned || m.handOverLeft() <= 0)
}

func (m *sessionRelays) receiptTaken(sessionID, streamID string, sequence uint64) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	key := relayIdentityKey{streamID: streamID, seq: sequence}
	for record := range m.expiryRecordsLocked(sessionID, streamID) {
		if identity := record.messageLocked(key); identity != nil && identity.role == relayRoleOwed {
			m.receiptResultLocked(record, identity, nil, roleReceiptStored)
		}
	}
}

func (m *sessionRelays) nakForReceipt(frame *relayFrame, answer string) (comesAgain time.Time) {
	if answer != bus.RelayReplyNak {
		return time.Time{}
	}
	delay := relayNakDelayFor(m.nakDelay, frame.delivered)
	m.answerConsumer(frame, bus.RelayReplyNak, frame.acker.NakWithDelay(delay))
	return m.clk().Now().Add(delay)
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
