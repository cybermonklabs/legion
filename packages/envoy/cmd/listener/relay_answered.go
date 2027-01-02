package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
)

const heldAnswerLapse = 2 * bus.SessionConsumerAckWait

type answerWrite struct {
	first bool
	ended chan struct{}
	err   error
}

type heldRelayAnswer struct {
	waitsUntil time.Time
	frame      *relayFrame
}

func (f *relayFrame) expiryKey() session.ExpiryKey {
	return session.ExpiryKey{StreamID: f.streamID, Sequence: f.streamSeq}
}

func (m *sessionRelays) writeAnswerLocked(sessionID string, key session.ExpiryKey, acknowledges bool) *answerWrite {
	write := &answerWrite{
		first: acknowledges && m.expiryAnswerMarked(sessionID) && m.reserveAnswerLocked(sessionID, key),
		ended: make(chan struct{}),
	}
	m.lines.Go(func() {
		defer close(write.ended)
		if write.err = m.settleAnswered(sessionID, key); write.err != nil {
			return
		}
		m.framesMu.Lock()
		defer m.framesMu.Unlock()
		for _, held := range m.heldAnswers[sessionID] {
			held.waitsUntil = time.Time{}
		}
	})
	return write
}

func (m *sessionRelays) reserveAnswerLocked(sessionID string, key session.ExpiryKey) bool {
	now := m.clk().Now()
	answers := m.heldAnswers[sessionID]
	for other, held := range answers {
		if other != key && now.Before(held.waitsUntil) {
			return false
		}
	}
	if answers == nil {
		if m.heldAnswers == nil {
			m.heldAnswers = map[string]map[session.ExpiryKey]*heldRelayAnswer{}
		}
		answers = map[session.ExpiryKey]*heldRelayAnswer{}
		m.heldAnswers[sessionID] = answers
	}
	if answers[key] == nil {
		answers[key] = &heldRelayAnswer{}
	}
	answers[key].waitsUntil = now.Add(heldAnswerLapse)
	return true
}

func (m *sessionRelays) dropHeldAnswerLocked(sessionID string, key session.ExpiryKey) {
	delete(m.heldAnswers[sessionID], key)
	if len(m.heldAnswers[sessionID]) == 0 {
		delete(m.heldAnswers, sessionID)
	}
}

func (m *sessionRelays) acknowledgeAnswered(frame *relayFrame) {
	if write := frame.write; write != nil {
		if write.first || !frame.probed {
			<-write.ended
		}
		if m.holdsAnswer(frame) {
			m.logger.Info("session relay holds the acknowledgement of an answered message until the session's record takes the answer; the listener answers the message itself when it comes again",
				slog.String("session_id", frame.run.sessionID), slog.Uint64("stream_seq", frame.streamSeq))
			return
		}
	}
	m.answerConsumer(frame, bus.RelayReplyDone, frame.acker.Ack())
}

func (m *sessionRelays) settleArchitectWithheld(parent context.Context, frame *relayFrame) time.Time {
	ctx, cancel := clock.WithShownTimeout(m.clk(), parent, relayReceiptPublishBound)
	defer cancel()
	request := bus.ControllerArchitectReturnRequest{
		SessionID: frame.run.sessionID, StreamID: frame.streamID, Sequence: frame.streamSeq,
		MessageID: frame.architectID, PrivacyDenied: true,
	}
	if err := returnControllerArchitectCopy(ctx, m.cfg.client, m.machineID, m.cfg.edge != nil, request); err != nil {
		m.logger.Warn("could not return an architect notice withheld by the relay socket",
			slog.String("session_id", request.SessionID), slog.Uint64("sequence", request.Sequence), slog.Any("error", err))
		m.framesMu.Lock()
		m.replyCountedLocked(frame.receiptOf(false), bus.RelayReplyNak, true, withheldProjectNotHeld)
		m.framesMu.Unlock()
		delay := relayNakDelayFor(m.nakDelay, frame.delivered)
		m.answerConsumer(frame, bus.RelayReplyNak, frame.acker.NakWithDelay(delay))
		return m.clk().Now().Add(delay)
	}
	m.settleWithheld(request.SessionID, request.StreamID, request.Sequence)
	m.framesMu.Lock()
	m.replyCountedLocked(frame.receiptOf(false), bus.RelayReplyDone, true, withheldProjectNotHeld)
	m.framesMu.Unlock()
	m.answerConsumer(frame, bus.RelayReplyDone, frame.acker.Ack())
	return time.Time{}
}

func (m *sessionRelays) holdsAnswer(frame *relayFrame) bool {
	sessionID, key := frame.run.sessionID, frame.expiryKey()
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if frame.write.first && frame.write.err != nil && m.expiryAnswerMarked(sessionID) && m.reserveAnswerLocked(sessionID, key) {
		m.heldAnswers[sessionID][key].frame = frame
		if frame.withheld {
			m.withheldLocked(frame.relay, frame.streamID, frame.streamSeq)
		}
		return true
	}
	m.dropHeldAnswerLocked(sessionID, key)
	return false
}

func (m *sessionRelays) answersRepeat(run *relayRun, streamID string, msg bus.SessionMessage) bool {
	repeat := &relayFrame{run: run, acker: msg.SessionAcker, subject: msg.Subject, delivered: msg.Delivered,
		streamID: streamID, streamSeq: msg.StreamSeq, storedAt: msg.StoredAt}
	if !m.answerHeld(repeat) {
		return false
	}
	m.expirySettled(run.sessionID, repeat.expiryKey())
	if !repeat.withheld {
		m.repeatAnswered(run.sessionID, repeat.expiryKey())
	}
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	m.answerAgainLocked(repeat)
	return true
}

func (m *sessionRelays) answerHeld(repeat *relayFrame) bool {
	sessionID, key := repeat.run.sessionID, repeat.expiryKey()
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	held := m.heldAnswers[sessionID][key]
	if held == nil {
		return false
	}
	if held.frame == nil || !held.frame.storedAt.Equal(repeat.storedAt) {
		m.dropHeldAnswerLocked(sessionID, key)
		return false
	}
	repeat.withheld = held.frame.withheld
	return true
}

func (m *sessionRelays) answerAgainLocked(frame *relayFrame) {
	sessionID, key := frame.run.sessionID, frame.expiryKey()
	frame.write = nil
	if m.expiryAnswerCountsLocked(sessionID, key) {
		frame.write = m.writeAnswerLocked(sessionID, key, true)
	} else {
		m.dropHeldAnswerLocked(sessionID, key)
	}
	m.lines.Go(func() { m.acknowledgeAnswered(frame) })
}

func (m *sessionRelays) retryHeldAnswers() {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	for _, answers := range m.heldAnswers {
		for _, held := range answers {
			if held.frame != nil {
				again := *held.frame
				held.frame = nil
				m.answerAgainLocked(&again)
			}
		}
	}
}

func (m *sessionRelays) judgeAfterAnswer(sessionID string) {
	m.framesMu.Lock()
	_, judging := m.judgingAnswers[sessionID]
	if m.judgingAnswers == nil {
		m.judgingAnswers = map[string]bool{}
	}
	m.judgingAnswers[sessionID] = judging
	m.framesMu.Unlock()
	if judging {
		return
	}
	m.lines.Go(func() {
		for again := true; again; again = m.judgesAnswerAgain(sessionID) {
			m.judgeAnswered(sessionID)
		}
	})
}

func (m *sessionRelays) judgesAnswerAgain(sessionID string) bool {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if m.judgingAnswers[sessionID] && m.ctx.Err() == nil {
		m.judgingAnswers[sessionID] = false
		return true
	}
	delete(m.judgingAnswers, sessionID)
	return false
}

func (m *sessionRelays) judgeAnswered(sessionID string) {
	ctx, cancel := clock.WithShownTimeout(m.clk(), m.ctx, relayRestartCallBudget())
	defer cancel()
	if err := m.judgeExpiry(ctx, sessionID); err != nil && m.ctx.Err() == nil {
		m.logger.Info("session relay could not judge the session's expired mail after its last answer to old mail; the next cycle asks again",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
	}
}
