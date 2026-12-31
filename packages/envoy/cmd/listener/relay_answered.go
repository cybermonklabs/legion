package main

import (
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
)

const heldAnswerLapse = 2 * bus.SessionConsumerAckWait

// heldRelayAnswer is an answer that the session's record has to take before the consumer hears of it. settling is the
// answered frame while a goroutine of its own writes the answer and then acknowledges the message, which leaves nothing
// to do where the message comes again meanwhile. frame is the one by which the listener answers the message itself when
// it comes again after that.
type heldRelayAnswer struct {
	waitsUntil time.Time
	settling   *relayFrame
	frame      *relayFrame
}

func (f *relayFrame) expiryKey() session.ExpiryKey {
	return session.ExpiryKey{StreamID: f.streamID, Sequence: f.streamSeq}
}

// reserveAnswerLocked returns the held answer to frame where the session's record has to take that answer before the
// consumer hears of it, and nil where it has not. So it is with the first answer after a notice, and with each answer to
// a message that was shown again: only the answer itself takes that one off the record. The answer to a probe is settled
// by its relay, which can end first, so nothing counts as settling it.
func (m *sessionRelays) reserveAnswerLocked(frame *relayFrame) *heldRelayAnswer {
	if selectedControl == "recorded" {
		return m.reserveAnswerLockedControlRecorded(frame)
	}
	if selectedControl == "settling" {
		return m.reserveAnswerLockedControlSettling(frame)
	}
	sessionID, key := frame.run.sessionID, frame.expiryKey()
	record, known := m.cfg.known.Get(sessionID)
	again := record.Expiry.ShownAgain(key)
	if !known || record.Expiry == nil || !record.Expiry.Told && !again {
		return nil
	}
	now := m.clk().Now()
	answers := m.heldAnswers[sessionID]
	for other, held := range answers {
		if !again && other != key && now.Before(held.waitsUntil) {
			return nil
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
	if !frame.probed {
		answers[key].settling = frame
	}
	return answers[key]
}

func (m *sessionRelays) dropHeldAnswerLocked(sessionID string, key session.ExpiryKey) {
	delete(m.heldAnswers[sessionID], key)
	if len(m.heldAnswers[sessionID]) == 0 {
		delete(m.heldAnswers, sessionID)
	}
}

func (m *sessionRelays) acknowledgeAnswered(frame *relayFrame) {
	if selectedControl == "order-held" {
		m.acknowledgeAnsweredControlOrderHeld(frame)
		return
	}
	if selectedControl == "shown" {
		m.acknowledgeAnsweredControlShown(frame)
		return
	}
	if write := frame.write; write != nil {
		if frame.recordedFirst || !frame.probed {
			<-write.ended
		}
		if m.holdsAnswer(frame) {
			m.logger.Info("session relay holds the acknowledgement of an answered message until the session's record takes the answer; the listener answers the message itself when it comes again",
				slog.String("session_id", frame.run.sessionID), slog.Uint64("stream_seq", frame.streamSeq))
			return
		}
	}
	if m.shownSince(frame) {
		m.logger.Info("session relay does not acknowledge a message that the host withheld from the session, since it has been shown again; the answer to its last delivery settles it",
			slog.String("session_id", frame.run.sessionID), slog.Uint64("stream_seq", frame.streamSeq))
		return
	}
	m.answerConsumer(frame, bus.RelayReplyDone, frame.acker.Ack())
}

func (m *sessionRelays) shownSince(frame *relayFrame) bool {
	if frame.withheld == nil {
		return false
	}
	record, _ := m.cfg.known.Get(frame.run.sessionID)
	return frame.takenSince || record.Expiry.ShownAfter(frame.expiryKey(), *frame.withheld)
}

func (m *sessionRelays) holdsAnswer(frame *relayFrame) bool {
	sessionID, key := frame.run.sessionID, frame.expiryKey()
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if frame.recordedFirst && frame.write.err != nil {
		if held := m.reserveAnswerLocked(frame); held != nil {
			held.settling, held.frame = nil, frame
			if frame.withheld != nil {
				m.withheldLocked(frame.relay, frame.streamID, frame.streamSeq)
			}
			return true
		}
	}
	m.dropHeldAnswerLocked(sessionID, key)
	return false
}

func (m *sessionRelays) keepAnswer(frame *relayFrame) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if held := m.heldAnswers[frame.run.sessionID][frame.expiryKey()]; held != nil {
		held.frame = frame
	}
}

func (m *sessionRelays) answersRepeat(run *relayRun, streamID string, msg bus.SessionMessage) bool {
	repeat := &relayFrame{run: run, acker: msg.SessionAcker, subject: msg.Subject, delivered: msg.Delivered,
		streamID: streamID, streamSeq: msg.StreamSeq, storedAt: msg.StoredAt}
	if !m.answerHeld(repeat) {
		return false
	}
	repeat.delivery, _ = m.expiryWithheld(run.sessionID, repeat.expiryKey(), msg.ConsumerSeq)
	if repeat.withheld != nil {
		repeat.withheld = &repeat.delivery
	} else {
		m.repeatAnswered(run.sessionID, repeat.expiryKey())
	}
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if held := m.heldAnswers[run.sessionID][repeat.expiryKey()]; held == nil || held.settling == nil {
		m.answerAgainLocked(repeat)
	}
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
	answered := held.settling
	if answered == nil {
		answered = held.frame
	}
	if answered == nil || !answered.storedAt.Equal(repeat.storedAt) {
		m.dropHeldAnswerLocked(sessionID, key)
		return false
	}
	repeat.withheld = answered.withheld
	return true
}

func (m *sessionRelays) answerAgainLocked(frame *relayFrame) {
	sessionID, key := frame.run.sessionID, frame.expiryKey()
	frame.write, frame.recordedFirst = nil, false
	if m.expiryAnswerCounts(sessionID, key) {
		frame.recordedFirst = m.reserveAnswerLocked(frame) != nil
		frame.write = m.writeAnswerLocked(sessionID, key, frame.withheld)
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
	if selectedControl == "order-judged" {
		m.judgeAnsweredControlOrderJudged(sessionID)
		return
	}
	ctx, cancel := clock.WithShownTimeout(m.clk(), m.ctx, relayRestartCallBudget())
	defer cancel()
	if err := m.judgeExpiry(ctx, sessionID); err != nil && m.ctx.Err() == nil {
		m.logger.Info("session relay could not judge the session's expired mail after its last answer to old mail; the next cycle asks again",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
	}
}

// markedElsewhere reports whether another listener can have shown the message of receipt and marked it on the session's
// record, a mark that the copy of the record here can still be without. So it is with a message that can have been
// handed out before, and with one that the consumer can have handed out again since its frame went out.
func (m *sessionRelays) markedElsewhere(receipt relayReceipt) bool {
	return receipt.mail.StreamID != "" &&
		(receipt.handedOut || receipt.sending > 1 || m.clk().Now().Sub(receipt.sentAt) >= bus.SessionConsumerAckWait)
}

// keepWithheldLocked keeps the token of a sending that a socket withheld for as long as a socket takes a host's word
// under it. Another socket of the session can have passed the same sending on, and the host's word outranks the
// withheld answer.
func (m *sessionRelays) keepWithheldLocked(token string, receipt relayReceipt) {
	record := receipt.relay
	if record == nil || record.ended || receipt.mail.StreamID == "" {
		return
	}
	now := m.clk().Now()
	for len(record.withheld) > 0 && (now.Sub(record.withheld[0].at) > relaySocketReplyWindow || len(record.withheld) >= relaySocketMaxReplies) {
		delete(m.forgotten, record.withheld[0].subject)
		record.withheld = record.withheld[1:]
	}
	if m.forgotten == nil {
		m.forgotten = map[string]relayReceipt{}
	}
	receipt.withheld = true
	m.forgotten[token] = receipt
	record.withheld = append(record.withheld, forwardedReply{subject: token, at: now})
}

// hostAfterWithheldLocked takes the host's word under a token whose message a socket's withheld answer has settled. The
// consumer waits for that message no more, so from the host's first word to its done the session's record alone says
// that the message is owed.
func (m *sessionRelays) hostAfterWithheldLocked(token string, receipt relayReceipt, reply string) {
	if selectedControl == "host-late" {
		m.hostAfterWithheldLockedControlHostLate(token, receipt, reply)
		return
	}
	if selectedControl == "still-held" {
		m.hostAfterWithheldLockedControlStillHeld(token, receipt, reply)
		return
	}
	record, key := receipt.relay, receipt.mail.Key()
	switch {
	case reply == bus.RelayReplyDone:
		delete(m.forgotten, token)
		m.expiryAnsweredLocked(record, key, nil)
		m.writeAnswerLocked(receipt.sessionID, key, nil)
	case !receipt.heard:
		receipt.heard = true
		m.forgotten[token] = receipt
		delete(record.expiry.unshown, key.Sequence)
		m.dropHeldAnswerLocked(receipt.sessionID, key)
		shown := receipt.mail
		shown.Shown = &receipt.delivery
		m.queueAnswerLocked(receipt.sessionID, owedAnswer{key: key, shown: &shown})
	}
}

func (m *sessionRelays) hostAfterWithheldLockedControlHostLate(token string, receipt relayReceipt, reply string) {
	record, key := receipt.relay, receipt.mail.Key()
	switch {
	case reply == bus.RelayReplyDone:
		delete(m.forgotten, token)
		m.expiryAnsweredLocked(record, key, nil)
		m.writeAnswerLocked(receipt.sessionID, key, nil)
	case !receipt.heard:
		receipt.heard = true
		m.forgotten[token] = receipt
		delete(record.expiry.unshown, key.Sequence)
		m.dropHeldAnswerLocked(receipt.sessionID, key)
		shown := receipt.mail
		shown.Shown = &receipt.delivery
		_ = shown
	}
}

func (m *sessionRelays) acknowledgeAnsweredControlOrderHeld(frame *relayFrame) {
	if write := frame.write; write != nil {
		if frame.recordedFirst || !frame.probed {
			<-write.ended
		}
		for record, _ := m.cfg.known.Get(frame.run.sessionID); write.err != nil && record.Expiry.Told; record, _ = m.cfg.known.Get(frame.run.sessionID) {
			time.Sleep(10 * time.Millisecond)
		}
		if m.holdsAnswer(frame) {
			m.logger.Info("session relay holds the acknowledgement of an answered message until the session's record takes the answer; the listener answers the message itself when it comes again",
				slog.String("session_id", frame.run.sessionID), slog.Uint64("stream_seq", frame.streamSeq))
			return
		}
	}
	if m.shownSince(frame) {
		m.logger.Info("session relay does not acknowledge a message that the host withheld from the session, since it has been shown again; the answer to its last delivery settles it",
			slog.String("session_id", frame.run.sessionID), slog.Uint64("stream_seq", frame.streamSeq))
		return
	}
	m.answerConsumer(frame, bus.RelayReplyDone, frame.acker.Ack())
}

func (m *sessionRelays) judgeAnsweredControlOrderJudged(sessionID string) {
	if held, ok := heldJudgements.LoadAndDelete(m); ok {
		<-held.(chan struct{})
	}
	ctx, cancel := clock.WithShownTimeout(m.clk(), m.ctx, relayRestartCallBudget())
	defer cancel()
	if err := m.judgeExpiry(ctx, sessionID); err != nil && m.ctx.Err() == nil {
		m.logger.Info("session relay could not judge the session's expired mail after its last answer to old mail; the next cycle asks again",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
	}
}

func (m *sessionRelays) reserveAnswerLockedControlRecorded(frame *relayFrame) *heldRelayAnswer {
	sessionID, key := frame.run.sessionID, frame.expiryKey()
	record, known := m.cfg.known.Get(sessionID)
	again := false
	if !known || record.Expiry == nil || !record.Expiry.Told && !again {
		return nil
	}
	now := m.clk().Now()
	answers := m.heldAnswers[sessionID]
	for other, held := range answers {
		if !again && other != key && now.Before(held.waitsUntil) {
			return nil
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
	if !frame.probed {
		answers[key].settling = frame
	}
	return answers[key]
}

func (m *sessionRelays) reserveAnswerLockedControlSettling(frame *relayFrame) *heldRelayAnswer {
	sessionID, key := frame.run.sessionID, frame.expiryKey()
	record, known := m.cfg.known.Get(sessionID)
	again := record.Expiry.ShownAgain(key)
	if !known || record.Expiry == nil || !record.Expiry.Told && !again {
		return nil
	}
	now := m.clk().Now()
	answers := m.heldAnswers[sessionID]
	for other, held := range answers {
		if !again && other != key && now.Before(held.waitsUntil) {
			return nil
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
	if false && !frame.probed {
		answers[key].settling = frame
	}
	return answers[key]
}

func (m *sessionRelays) acknowledgeAnsweredControlShown(frame *relayFrame) {
	if write := frame.write; write != nil {
		if frame.recordedFirst || !frame.probed {
			<-write.ended
		}
		if m.holdsAnswer(frame) {
			m.logger.Info("session relay holds the acknowledgement of an answered message until the session's record takes the answer; the listener answers the message itself when it comes again",
				slog.String("session_id", frame.run.sessionID), slog.Uint64("stream_seq", frame.streamSeq))
			return
		}
	}
	if false && m.shownSince(frame) {
		m.logger.Info("session relay does not acknowledge a message that the host withheld from the session, since it has been shown again; the answer to its last delivery settles it",
			slog.String("session_id", frame.run.sessionID), slog.Uint64("stream_seq", frame.streamSeq))
		return
	}
	m.answerConsumer(frame, bus.RelayReplyDone, frame.acker.Ack())
}

func (m *sessionRelays) hostAfterWithheldLockedControlStillHeld(token string, receipt relayReceipt, reply string) {
	record, key := receipt.relay, receipt.mail.Key()
	switch {
	case reply == bus.RelayReplyDone:
		delete(m.forgotten, token)
		m.expiryAnsweredLocked(record, key, nil)
		m.writeAnswerLocked(receipt.sessionID, key, nil)
	case !receipt.heard:
		receipt.heard = true
		m.forgotten[token] = receipt
		delete(record.expiry.unshown, key.Sequence)
		shown := receipt.mail
		shown.Shown = &receipt.delivery
		m.queueAnswerLocked(receipt.sessionID, owedAnswer{key: key, shown: &shown})
	}
}
