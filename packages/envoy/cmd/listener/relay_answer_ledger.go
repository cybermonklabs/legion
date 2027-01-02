package main

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/session"
)

const (
	relayAnswerNotRecordedLine = "session relay could not record in the delivery ledger that the session answered a message; if this pod stops before the server has the acknowledgement, the next relay hands the session that message again"
	relayAnswerUnreadLine      = "session relay could not read the delivery ledger for a message the consumer sent again; it hands the message to the session, which can see it twice"
	relayAnsweredBeforeLine    = "session relay acknowledged a message the session answered through an earlier relay, whose acknowledgement the server did not have, rather than hand it to the session again"
	relayAnsweredBeforeUnacked = "session relay did not hand the session again a message it answered through an earlier relay, but the server did not confirm the acknowledgement; the consumer sends the message again once its ack wait passes, and the relay reads the delivery ledger for it again"
	relayHandOverDonesUnacked  = "session relay ended its hand-over before the acknowledgement of each done its session sent returned; the consumer sends a message whose acknowledgement the server did not get again, and the next relay acks it from the delivery ledger where the ledger holds its answer"

	relayHandOverDoneAcksWait = 4 * time.Second
)

func relayAnswerKey(streamID string, sequence uint64, storedAt time.Time) string {
	return contracts.RelayAnswerKeyPrefix + streamID + "." + strconv.FormatUint(sequence, 10) + "." + strconv.FormatInt(storedAt.UnixNano(), 10)
}

func takesRelayAnswerKey(item contracts.Envelope) bool {
	return strings.HasPrefix(bus.MsgIDKey(item).String(), contracts.RelayAnswerKeyPrefix)
}

func (m *sessionRelays) answerLedger() *dedupe.KV {
	switch ledger := m.cfg.ledger.(type) {
	case *dedupe.KV:
		return ledger
	case *dedupe.Joining:
		return ledger.KV()
	}
	return nil
}

func (m *sessionRelays) recordAnswer(frame *relayFrame) {
	ledger := m.answerLedger()
	if ledger == nil || frame.withheld != nil {
		return
	}
	if err := ledger.Answered(relayAnswerKey(frame.streamID, frame.streamSeq, frame.storedAt), frame.run.sessionID); err != nil {
		m.logger.Warn(relayAnswerNotRecordedLine, slog.String("session_id", frame.run.sessionID),
			slog.Uint64("stream_seq", frame.streamSeq), slog.String("error", err.Error()))
	}
}

func ackAnswered(acker bus.SessionAcker) error {
	if synced, ok := acker.(interface{ AckSync() error }); ok {
		return synced.AckSync()
	}
	return acker.Ack()
}

func (m *sessionRelays) awaitDoneAcks(stop context.Context, run *relayRun) bool {
	m.framesMu.Lock()
	acked := run.ackEnded
	m.framesMu.Unlock()
	if acked == nil {
		return true
	}
	select {
	case <-acked:
		return true
	case <-stop.Done():
		return false
	}
}

func (m *sessionRelays) answeredBefore(run *relayRun, held relayHeldMessage, msg bus.SessionMessage, start bus.SessionConsumerStart, bound bus.ConsumerBound) bool {
	ledger := m.answerLedger()
	if ledger == nil || msg.Delivered <= 1 && msg.StreamSeq > max(start.PriorDelivered, start.HandedOut) {
		return false
	}
	streamID := held.key.streamID
	answered, err := ledger.WasAnswered(relayAnswerKey(streamID, msg.StreamSeq, msg.StoredAt), run.sessionID)
	if err != nil {
		m.logger.Warn(relayAnswerUnreadLine, slog.String("session_id", run.sessionID),
			slog.Uint64("stream_seq", msg.StreamSeq), slog.String("error", err.Error()))
		return false
	}
	if !answered {
		return false
	}
	acker := termAcker{SessionAcker: msg.SessionAcker, bound: bound}
	attrs := []slog.Attr{slog.String("session_id", run.sessionID), slog.Uint64("stream_seq", msg.StreamSeq), slog.Uint64("delivered", msg.Delivered)}
	if !acker.holds() {
		m.logger.Warn(relayAnsweredBeforeUnacked, append(attrs, slog.String("error", bus.ErrSessionConsumerBound.Error()))...)
		return true
	}
	key := session.ExpiryKey{StreamID: streamID, Sequence: msg.StreamSeq}
	m.expiryWithheld(run.sessionID, key, msg.ConsumerSeq)
	m.repeatAnswered(run.sessionID, key)
	if err := acker.AckSync(); err != nil {
		m.logger.Warn(relayAnsweredBeforeUnacked, append(attrs, slog.String("error", err.Error()))...)
		return true
	}
	m.acknowledged(held)
	m.logger.Info(relayAnsweredBeforeLine, attrs...)
	return true
}
