package main

// What a relay does with a frame its session's client answered undeliverable (onReply): the
// client gave the frame's message to its host for as long as the client waits, the host refused it
// each time, and the client gives the host the next message instead. The relay tells the session
// that sent the message, with a dead letter on that session's agent subject, and acks the message.
// The relay itself is in session_relay.go.

import (
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
)

// The results of a message marked undeliverable, which its line names and
// envoy_relay_undeliverable_total counts.
const (
	// relayUndeliverableStored: the stream holds the message's dead letter, stored now or by an
	// earlier copy (a duplicate the stream drops is no error), and the message is acked.
	relayUndeliverableStored = "stored"
	// relayUndeliverableRefused: the stream refuses the dead letter for good, or it could never be
	// stored (deadLetterRefusal); the message is acked, and the line is written at ERROR.
	relayUndeliverableRefused = "refused"
	// relayUndeliverableNotAddressed: no dead letter is owed (relayUndeliverableOwed), and the
	// message is acked at once.
	relayUndeliverableNotAddressed = "not_addressed"
	// relayUndeliverableLeft: the run that sent the frame was stopped, replaced or returned, or
	// this pod's receive term was over, before the dead letter was stored, and the message is not
	// acked. It stays on the session's consumer, which delivers it again to the session's next
	// run, on this pod or the one that takes the receive term over, and the client answers that
	// copy undeliverable again.
	relayUndeliverableLeft = "left"
)

// relayUndeliverableLine is the one line a message marked undeliverable writes (reportDelivery).
const relayUndeliverableLine = "session relay marked a message undeliverable"

// errRelayTermOver is why a dead-letter try did not start: the receive term this pod serves is
// over, or another pod may hold the machine's lease (sessionRelays.termContext).
var errRelayTermOver = errors.New("this pod's receive term is over, or another pod may hold the machine's lease")

// markUndeliverable ends the message of frame, which its session's client answered undeliverable,
// off onReply's callback. It stores the message's dead letter when one is owed
// (relayUndeliverableOwed, storeUndeliverableLetter), and acks the message only then, so a
// listener that stops between the two leaves the message on the consumer for the client to answer
// again, and the sender is told. A message owed no letter is acked at once. The ack follows no
// receive term, as a done does (sessionRelays.termContext): the client gave the message up, and the
// letter's message id makes every pod's copy of it one letter; each try of the letter starts under
// the term (storeUndeliverableLetter).
//
// At a final result, stored, refused or not_addressed, the mark ends the message's refusal entry,
// if one stands, with end undeliverable (its line), and reports the result (reportDelivery), which
// writes one line naming it and counts it on envoy_relay_undeliverable_total. The end emits the
// message's refused_message_end event through the refusal ledger (endMessage) when it is the
// message's first end here (claimMessageEndLocked, decided with the entry's take under one lock):
// with the entry's history where one stands, else with the history the ledger holds, which a pod
// the session left, or an eviction here, left there. A left mark ends nothing and emits no event:
// the entry keeps the message's refusals for the mark of its next copy. Both reports come before
// the ack, so a reader that saw the ack sees the lines. refused says the relay heard the session
// refuse the message (its entry, or a refusal reply on frame), which the letter's reason follows.
func (m *sessionRelays) markUndeliverable(frame *relayFrame, refused bool) {
	defer m.undeliverables.Done()
	recipient := frame.run.sessionID
	item := frame.envelope()
	result := relayUndeliverableNotAddressed
	var failure error
	if relayUndeliverableOwed(recipient, frame.subject, item) {
		key := relayUndeliverableKey(recipient, frame.streamID, frame.streamSeq)
		letter := relayUndeliverableLetter(recipient, frame.storedAt, item, key, refused)
		if failure = deadLetterRefusal(item.SourceSession, letter); failure != nil {
			result = relayUndeliverableRefused
		} else {
			result, failure = m.storeUndeliverableLetter(frame, letter, key)
		}
	}
	stored := relayRefusal{streamID: frame.streamID, seq: frame.streamSeq}
	var ended relayRefused
	entryEnded, entryEmit, markEmit := false, false, false
	if result != relayUndeliverableLeft {
		m.framesMu.Lock()
		_, refused, held := m.takeRefusalLocked(frame)
		first := m.claimMessageEndLocked(recipient, stored)
		m.framesMu.Unlock()
		if held {
			ended, entryEnded, entryEmit = refused, true, first
		} else {
			markEmit = first
		}
	}
	if entryEnded {
		m.reportDelivery(refusedFrameEndedEvent(recipient, stored, ended, frame.delivered, relayReplyUndeliverable, m.clk().Now(), entryEmit))
	}
	m.reportDelivery(markedUndeliverableEvent(recipient, stored, item, result, failure, markEmit))
	if result != relayUndeliverableLeft {
		if err := frame.acker.Ack(); err != nil {
			m.logger.Warn("session relay could not acknowledge a message its session answered undeliverable; the consumer delivers it again, and the client answers it undeliverable again",
				slog.String("session_id", recipient), slog.Uint64("stream_seq", frame.streamSeq), slog.String("error", err.Error()))
		}
	}
}

// relayUndeliverableOwed reports whether item, stored on subject and relayed to recipient, is owed a
// dead letter: a session sent it to recipient, so the stream stored it on one of recipient's agent
// subject forms (contracts.TopicForms), which a direct send and a role message the role's arbiter
// forwarded to its holder are both stored on; it names the session that sent it (source_session);
// and it is from no source but a session's, which keeps two sessions from sending each other dead
// letters without end. A message on a topic recipient follows was not sent to recipient, and a
// GitHub event, a daemon notice and a dead letter name no sending session.
func relayUndeliverableOwed(recipient, subject string, item contracts.Envelope) bool {
	if item.SourceSession == "" || item.Source == "envoy" {
		return false
	}
	for _, form := range contracts.TopicForms(contracts.LegacyAgentSubject(recipient)) {
		if subject == form {
			return true
		}
	}
	return false
}

// relayUndeliverableKey is the dead letter's message id and dedupe key for the message stored at seq
// on the stream streamID, which recipient's client answered undeliverable: one for each message,
// whatever number of copies, runs or pods send its letter.
func relayUndeliverableKey(recipient, streamID string, seq uint64) string {
	return "envoy.undeliverable." + recipient + "." + streamID + "." + strconv.FormatUint(seq, 10)
}

// relayUndeliverableLetter is the dead letter of item, a message the stream stored at storedAt that
// recipient's client answered undeliverable, under key, issued now on the wall clock, as every
// envelope's issued_at is. It has the form of a role's dead letter (keptRoleDeadLetter): a stored
// envelope from source envoy on the sender's agent subject, with no source_session of its own,
// source_event_id naming the message, and an event id that is key's (keyedEventID). Its text names
// the recipient, the message's event id, the message (keptCopyNamed), when the stream stored it,
// why Envoy did not deliver it, and tells the sender to send it again as a new message. The reason
// is what the relay heard: refused, the session refused the message for longer than Envoy waits;
// else no refusal came, so the client gave the message up because it reached the session after a
// later message of the session, which the session had taken.
func relayUndeliverableLetter(recipient string, storedAt time.Time, item contracts.Envelope, key string, refused bool) contracts.Envelope {
	reason, summary := "The session refused the message for longer than Envoy waits. The session gets the messages after it.",
		"the session refused it for longer than Envoy waits."
	if !refused {
		reason, summary = "The message reached the session after a later message of the session, which the session had taken, and a session takes its messages in order.",
			"it reached the session after a later message, and a session takes its messages in order."
	}
	text := strings.Join([]string{
		"Envoy did not deliver a message that you sent to session " + recipient + ".",
		"The event ID of the message is " + item.EventID + ".",
		keptCopyNamed(item),
		"Envoy stored the message at " + storedAt.UTC().Format(time.RFC3339) + ".",
		reason,
		deadLetterNewKey,
	}, "\n")
	return contracts.Envelope{
		EventID:        keyedEventID(key),
		Source:         "envoy",
		SourceEventID:  item.EventID,
		Topic:          contracts.LegacyAgentSubject(item.SourceSession),
		DedupeKey:      key,
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "Envoy did not deliver your message to session " + recipient + ": " + summary,
		Payload:        text,
		TraceID:        id.New(),
	}
}

// storeUndeliverableLetter publishes letter under msgID through the delivery configuration's dead
// letter publish, each try within listenerSendRequestBudget, and answers the result and the error
// that decided it. A publish that fails for a reason that can pass is tried again after
// relayRetryFirst, doubling to relayRetryMax, and the message's ack wait is started again before
// each wait (InProgress), since a wait can come near the consumer's ack wait, while no other pod may
// act on the session's consumer (handOverLeft) and the session is still this listener's
// (relayRun.disowned), as the session's own progress is (onReply); a refusal for good
// (forwardRefused) is not tried again. It tries only while the run that sent frame lasts
// (relayRun.ctx), which the end of the receive term, a new epoch, the session leaving, the run's
// own return and the listener's stop all end, and each try starts under the receive term
// (termContext), so a pod past its term, or past its lease's loss deadline before its run is
// cancelled, starts none. Either answers relayUndeliverableLeft.
func (m *sessionRelays) storeUndeliverableLetter(frame *relayFrame, letter contracts.Envelope, msgID string) (string, error) {
	ctx := frame.run.ctx
	wait := relayRetryFirst
	for {
		termCtx, endTerm, current := m.termContext(ctx)
		if !current {
			return relayUndeliverableLeft, errRelayTermOver
		}
		try, cancel := clock.WithShownTimeout(m.clk(), termCtx, listenerSendRequestBudget)
		err := m.cfg.publishDeadLetter(try, letter.Topic, letter, msgID)
		cancel()
		endTerm()
		switch {
		case err == nil:
			return relayUndeliverableStored, nil
		case forwardRefused(err):
			return relayUndeliverableRefused, err
		case ctx.Err() != nil:
			return relayUndeliverableLeft, err
		}
		m.logger.Warn("session relay could not store the dead letter of a message its session answered undeliverable; trying again",
			slog.String("session_id", frame.run.sessionID), slog.Uint64("stream_seq", frame.streamSeq),
			slog.Duration("retry_in", wait), slog.String("error", err.Error()))
		m.framesMu.Lock()
		disowned := frame.run.disowned
		m.framesMu.Unlock()
		if !disowned && m.handOverLeft() > 0 {
			if progress := frame.acker.InProgress(); progress != nil {
				m.logger.Warn("session relay could not keep the ack wait of a message its session answered undeliverable while its dead letter is tried again",
					slog.String("session_id", frame.run.sessionID), slog.Uint64("stream_seq", frame.streamSeq), slog.String("error", progress.Error()))
			}
		}
		if m.clk().Sleep(ctx, wait) != nil {
			return relayUndeliverableLeft, err
		}
		wait = min(2*wait, relayRetryMax)
	}
}
