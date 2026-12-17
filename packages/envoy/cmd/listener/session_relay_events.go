package main

// The delivery events a session relay reports, and the one function that reports them
// (reportDelivery). Each event writes the line it always wrote, and a message marked undeliverable
// its count too, so whatever else records a delivery event is a change to that function alone. The
// one structured event, refused_message_end, is emitted once for each message across a machine's
// pods, through the machine's refusal ledger (endMessage, recordRefusal), by one emitter
// (emitRefusedMessageEnd), which logs it and publishes it to the stream for the recorder that
// reads it. The relay itself is in session_relay.go.

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire"
)

// relayDeliveryEventKind is which delivery event a relayDeliveryEvent is.
type relayDeliveryEventKind uint8

const (
	// relayRefusalHeard: the session's client sent a refusal summary on a frame the relay awaits
	// for it (onReply, parseRelayRefusalSummary).
	relayRefusalHeard relayDeliveryEventKind = iota + 1
	// relayRefusedFrameEnded: a stored message the session refused ended (sessionRelays.refusals),
	// at a done or an undeliverable, when the relay ended it itself, when the session left the
	// relay, or evicted past the cap.
	relayRefusedFrameEnded
	// relayMarkedUndeliverable: the relay ended a message the session's client answered
	// undeliverable (markUndeliverable).
	relayMarkedUndeliverable
	// relayUnheldMessageEnded: a done, or an end the relay made itself, ended a message this relay
	// holds no refusal entry of, whose frame was a redelivery or heard a refusal, so another pod, or
	// an entry an eviction dropped here, may have refused it (onReply, endRefusal).
	relayUnheldMessageEnded
)

// relayDeliveryEvent is one delivery event of sessionID's relay. kind says which, and which other
// fields it fills: summary for relayRefusalHeard; key, refused, delivered, end, at and emit for
// relayRefusedFrameEnded; key, eventID, sourceSession, result, failure, emit and dispatch for
// relayMarkedUndeliverable; key, dispatch, end and heard for relayUnheldMessageEnded.
type relayDeliveryEvent struct {
	kind      relayDeliveryEventKind
	sessionID string
	// summary is the refusal summary the client sent.
	summary relayRefusalSummary
	// key names the stored message.
	key relayRefusal
	// refused is what the relay kept of the refused message, delivered the delivery count of the
	// message's last frame the session answered, end how the message ended and at when, on the
	// relay's clock.
	refused   relayRefused
	delivered uint64
	end       string
	at        time.Time
	// emit says the event ends its message on this relay first (claimMessageEndLocked), so it asks
	// the refusal ledger to emit the message's refused_message_end event (endMessage). A leave and
	// an eviction never set it: the message goes on under the next pod, or ends here later.
	emit bool
	// eventID and sourceSession are the undeliverable message's own, result what the relay did
	// (relayUndeliverableStored and the others), and failure the error that decided it, nil for
	// none. dispatch is the Dispatch delivery the message is.
	eventID       string
	sourceSession string
	result        string
	failure       error
	dispatch      relayDispatchDelivery
	// heard is what the client's refusal replies said on the frame an unheld end ended
	// (relayFrame.heard), none for an end the relay made itself.
	heard relayHeardRefusals
}

// refusalHeardEvent is the event of summary, a refusal summary sessionID's client sent.
func refusalHeardEvent(sessionID string, summary relayRefusalSummary) relayDeliveryEvent {
	return relayDeliveryEvent{kind: relayRefusalHeard, sessionID: sessionID, summary: summary}
}

// refusedFrameEndedEvent is the event of key, a stored message of sessionID the session refused,
// ended at at: end is done when a later frame of it was answered done, undeliverable when the
// client gave up on it (relayReplyUndeliverable), and otherwise how the relay ended it itself or the
// reason the relay lost the session (relayCancelReason). delivered is the delivery count of the
// message's last frame the session answered, and emit says the end emits the message's event.
func refusedFrameEndedEvent(sessionID string, key relayRefusal, refused relayRefused, delivered uint64, end string, at time.Time, emit bool) relayDeliveryEvent {
	return relayDeliveryEvent{kind: relayRefusedFrameEnded, sessionID: sessionID, key: key, refused: refused, delivered: delivered, end: end, at: at, emit: emit}
}

// markedUndeliverableEvent is the event of item, the message stored at key that sessionID's client
// answered undeliverable, which the relay ended with result, decided by failure where it is not nil;
// emit says the mark emits the message's event, which it does where it ended no refusal entry.
func markedUndeliverableEvent(sessionID string, key relayRefusal, item contracts.Envelope, result string, failure error, emit bool) relayDeliveryEvent {
	return relayDeliveryEvent{kind: relayMarkedUndeliverable, sessionID: sessionID, key: key, eventID: item.EventID, sourceSession: item.SourceSession,
		result: result, failure: failure, emit: emit, dispatch: dispatchDeliveryOfPayload(item.Source, item.Payload)}
}

// unheldMessageEndedEvent is the event of an end, a done or one the relay made itself, of key, a
// stored message of sessionID this relay holds no refusal entry of, which is the Dispatch delivery
// dispatch, ended with end, its frame having heard heard.
func unheldMessageEndedEvent(sessionID string, key relayRefusal, dispatch relayDispatchDelivery, end string, heard relayHeardRefusals) relayDeliveryEvent {
	return relayDeliveryEvent{kind: relayUnheldMessageEnded, sessionID: sessionID, key: key, dispatch: dispatch, end: end, heard: heard, emit: true}
}

// reportDelivery reports event, the one way a relay reports a delivery event. relay_machine_id on
// each line is the relay set's own, as on the hand-over line (handOver).
//
// A refusal heard writes the summary's fields. A refused message's end writes naks, the naks its
// frames drew, and refusals, the refusals' classes the client sent for it, with or without a nak
// after each; refused_ms runs from the first refusal to at on the relay's clock, and classes names
// the classes the client sent (relayRefusalClassNames), "" for none. A message marked undeliverable
// is counted on envoy_relay_undeliverable_total by its result, and its line is written at ERROR when
// the dead letter was refused for good, with the error that decided its result.
//
// The refused_message_end event of a message is emitted once across the machine's pods
// (endMessage): at its end on a pod, a done after refusals, an undeliverable at its final result,
// an end the relay made itself, or a done of a message with no entry here whose frame was a
// redelivery or heard a refusal (relayUnheldMessageEnded). The end decided first here, under
// framesMu, claims the message on this relay (claimMessageEndLocked, emit), so of two copies that
// end here only it asks the ledger, with what it carries; the ledger's conditional write then lets
// one pod emit. A mark that ended the message's entry emits nothing of its own, so a message
// refused and then given up on emits one. A leave and an eviction emit nothing: the message goes
// on under the next pod, or ends here later with the history the ledger holds. A mark left before
// its dead letter was stored (relayUndeliverableLeft) ended nothing: the message stays on the
// consumer, its entry stays with its refusals, and the mark of its next copy emits the event.
func (m *sessionRelays) reportDelivery(event relayDeliveryEvent) {
	switch event.kind {
	case relayRefusalHeard:
		m.logger.Info("session relay heard how long the session's host could not take frames",
			slog.String("session_id", event.sessionID),
			slog.String("relay_machine_id", m.machineID),
			slog.String("end", event.summary.end),
			slog.Uint64("refused_ms", event.summary.refusedMS),
			slog.Uint64("last_refusal_ms", event.summary.lastRefusalMS),
			slog.Uint64("refusals", event.summary.refusals),
			slog.String("classes", event.summary.classes))
	case relayRefusedFrameEnded:
		m.logger.Info("session relay saw a refused frame end",
			slog.String("session_id", event.sessionID),
			slog.String("relay_machine_id", m.machineID),
			slog.Uint64("stream_seq", event.key.seq),
			slog.Int("naks", event.refused.naks),
			slog.Int("refusals", event.refused.refusals),
			slog.Int64("refused_ms", event.at.Sub(event.refused.firstNak).Milliseconds()),
			slog.Uint64("delivered", event.delivered),
			slog.String("end", event.end),
			slog.String("classes", relayRefusalClassNames(event.refused.classes)))
		if event.emit {
			m.endMessage(relayMessageEnd{sessionID: event.sessionID, key: event.key, dispatch: event.refused.dispatch,
				classes: event.refused.classes, firstRefusalAt: event.refused.firstRefusalAt, lastRefusalAt: event.refused.lastRefusalAt, end: event.end}, false)
		}
	case relayMarkedUndeliverable:
		m.cfg.relayUndeliverable.Inc([2]string{"result", event.result})
		attrs := []slog.Attr{
			slog.String("session_id", event.sessionID),
			slog.String("relay_machine_id", m.machineID),
			slog.Uint64("stream_seq", event.key.seq),
			slog.String("event_id", event.eventID),
			slog.String("source_session", event.sourceSession),
			slog.String("result", event.result),
		}
		level := slog.LevelInfo
		if event.failure != nil {
			attrs = append(attrs, slog.String("error", event.failure.Error()))
			if event.result == relayUndeliverableRefused {
				level = slog.LevelError
			}
		}
		m.logger.LogEvent(level, relayUndeliverableLine, attrs...)
		if event.emit {
			m.endMessage(relayMessageEnd{sessionID: event.sessionID, key: event.key, dispatch: event.dispatch, end: relayReplyUndeliverable}, false)
		}
	case relayUnheldMessageEnded:
		// An end whose frame heard no refusal carries none of its own, and emits only for a record
		// a refusal made, here or on another pod.
		m.endMessage(relayMessageEnd{sessionID: event.sessionID, key: event.key, dispatch: event.dispatch, classes: event.heard.classes,
			firstRefusalAt: event.heard.first, lastRefusalAt: event.heard.last, end: event.end}, !event.heard.any())
	}
	if m.deliveryEvents != nil {
		m.deliveryEvents(event)
	}
}

// endMessage emits end's refused_message_end event, once across the machine's pods: it merges
// what this relay heard of the message's refusals (end's classes and times) into the message's
// record in the refusal ledger and flips the record's emitted from false to true, with one write
// conditioned on the record it read (dedupe.Refusals.Change), and emits only when its own write
// flipped it, with the history the record holds then, every pod's. A record already emitted means
// another end, on this pod or another, emitted the event. recorded says end carries no refusal of
// its own (an unheld end whose frame heard none), so it emits only for a record a refusal made,
// and writes none. The refusals of the message this relay has not yet written (recordRefusal) are
// folded into end first, and end waits for the write in flight, so the record it reads holds every
// refusal heard here: an end whose entry an eviction dropped finds them in the record, in end's
// frame (relayFrame.heard) or in end itself.
//
// A ledger that cannot be read or written is logged at WARN (ledgerUnavailableLine), and end is
// emitted from what this relay heard alone, counted on envoy_relay_refusal_events_unshared_total:
// with a pod's own ledger for want of the refusals bucket's grant (localRefusals), the two cases
// two pods can each emit a message's end, and each such event is counted there. An end with no
// refusal of its own has nothing to emit when the ledger fails.
func (m *sessionRelays) endMessage(end relayMessageEnd, recorded bool) {
	key := dedupe.RefusalKey{StreamID: end.key.streamID, Seq: end.key.seq, SessionID: end.sessionID}
	if pending, folded := m.takePendingRefusals(key); folded {
		end.classes |= pending.classes
		end.firstRefusalAt, end.lastRefusalAt = earlierTime(end.firstRefusalAt, pending.first), laterTime(end.lastRefusalAt, pending.last)
		if !pending.first.IsZero() {
			recorded = false
		}
		<-pending.done
	}
	record, written, err := m.cfg.refusals.Change(key, func(current dedupe.RefusalRecord, found bool) (dedupe.RefusalRecord, bool) {
		if current.Emitted || recorded && !found {
			return current, false
		}
		next := mergeRefusalRecord(current, end.classes, end.firstRefusalAt, end.lastRefusalAt)
		next.Emitted = true
		return next, true
	})
	if err != nil {
		m.logger.Warn(ledgerUnavailableLine, slog.String("operation", "refused_message_end"), slog.String("session_id", end.sessionID),
			slog.Uint64("stream_seq", end.key.seq), slog.String("error", err.Error()))
		if !recorded {
			m.cfg.relayRefusalEventsUnshared.Inc()
			m.emitRefusedMessageEnd(end)
		}
		return
	}
	if !written {
		return
	}
	if refusalLedgerUnshared(m.cfg.refusals) {
		m.cfg.relayRefusalEventsUnshared.Inc()
	}
	end.classes = relayRefusalClassBits(record.Classes)
	end.firstRefusalAt, end.lastRefusalAt = wallMillis(record.FirstRefusalAt), wallMillis(record.LastRefusalAt)
	m.emitRefusedMessageEnd(end)
}

// relayHeardRefusals is what the client's refusal replies on one frame said (relayFrame.heard):
// the classes, one bit for each place of relayRefusalClasses, and the wall-clock times of the
// first and last refusal they name, zero for none.
type relayHeardRefusals struct {
	classes     uint8
	first, last time.Time
}

// any reports whether the frame heard a refusal.
func (h relayHeardRefusals) any() bool { return !h.first.IsZero() }

// add folds a refusal of classes, whose first and last refusals came at first and last, into h.
func (h *relayHeardRefusals) add(classes uint8, first, last time.Time) {
	h.classes |= classes
	h.first, h.last = earlierTime(h.first, first), laterTime(h.last, last)
}

// addSummary folds summary, a refusal summary heard at now, into h: its classes, and its first and
// last refusal, refused_ms and refused_ms less last_refusal_ms before the episode's end, which is
// now, since the client sends the summary at that end.
func (h *relayHeardRefusals) addSummary(summary relayRefusalSummary, now time.Time) {
	first := now.Add(-time.Duration(summary.refusedMS) * time.Millisecond)
	h.add(relayRefusalClassBits(strings.Split(summary.classes, "+")), first, first.Add(time.Duration(summary.lastRefusalMS)*time.Millisecond))
}

// relayPendingRefusal is what a relay heard of one message's refusals since its ledger writer took
// the last ones (sessionRelays.pendingRefusals): the classes and the wall-clock times of the first
// and last, zero for none, and done, which the writer closes when it returns.
type relayPendingRefusal struct {
	classes     uint8
	first, last time.Time
	done        chan struct{}
}

// relayRefusalKey is the refusal ledger's key of the stored message frame carries, to sessionID.
func relayRefusalKey(sessionID string, frame *relayFrame) dedupe.RefusalKey {
	return dedupe.RefusalKey{StreamID: frame.streamID, Seq: frame.streamSeq, SessionID: sessionID}
}

// queueRefusalLocked adds a refusal of frame's stored message, heard at heardAt on the wall clock
// with classes (none for a nak, which names none), to what the message's ledger writer writes next,
// and reports whether the caller starts that writer (recordRefusal): only when none runs for the
// message, which it counts (sessionRelays.refusalWrites). The caller holds framesMu.
func (m *sessionRelays) queueRefusalLocked(sessionID string, frame *relayFrame, classes uint8, heardAt time.Time) bool {
	key := relayRefusalKey(sessionID, frame)
	pending := m.pendingRefusals[key]
	writer := pending == nil
	if writer {
		if m.pendingRefusals == nil {
			m.pendingRefusals = map[dedupe.RefusalKey]*relayPendingRefusal{}
		}
		pending = &relayPendingRefusal{done: make(chan struct{})}
		m.pendingRefusals[key] = pending
		m.refusalWrites.Add()
	}
	pending.classes |= classes
	pending.first, pending.last = earlierTime(pending.first, heardAt), laterTime(pending.last, heardAt)
	return writer
}

// takePendingRefusals takes, for an end of key's message, what its ledger writer has not yet
// written, leaving the writer nothing more to write, and answers it with the writer's done, if a
// writer runs.
func (m *sessionRelays) takePendingRefusals(key dedupe.RefusalKey) (relayPendingRefusal, bool) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	pending := m.pendingRefusals[key]
	if pending == nil {
		return relayPendingRefusal{}, false
	}
	taken := *pending
	pending.classes, pending.first, pending.last = 0, time.Time{}, time.Time{}
	return taken, true
}

// recordRefusal is the one ledger writer of key's message, off onReply's callback
// (sessionRelays.refusalWrites): it takes what the relay heard of the message's refusals since its
// last write (queueRefusalLocked) and merges it into the message's record in the refusal ledger,
// again while more comes, so the pod the session moves to ends the message with this history, and
// returns once nothing is left to write. A record already emitted is left as it is. A ledger that
// fails is logged at WARN: an end on this pod still carries the refusals, from the relay's own
// entry.
func (m *sessionRelays) recordRefusal(key dedupe.RefusalKey) {
	defer m.refusalWrites.Done()
	for {
		m.framesMu.Lock()
		pending := m.pendingRefusals[key]
		merge := *pending
		if merge.first.IsZero() {
			delete(m.pendingRefusals, key)
			close(pending.done)
			m.framesMu.Unlock()
			return
		}
		pending.classes, pending.first, pending.last = 0, time.Time{}, time.Time{}
		m.framesMu.Unlock()
		_, _, err := m.cfg.refusals.Change(key, func(current dedupe.RefusalRecord, _ bool) (dedupe.RefusalRecord, bool) {
			if current.Emitted {
				return current, false
			}
			return mergeRefusalRecord(current, merge.classes, merge.first, merge.last), true
		})
		if err != nil {
			m.logger.Warn(ledgerUnavailableLine, slog.String("operation", "refusal_history"), slog.String("session_id", key.SessionID),
				slog.Uint64("stream_seq", key.Seq), slog.String("error", err.Error()))
		}
	}
}

// earlierTime is the earlier of a and b, where zero is none.
func earlierTime(a, b time.Time) time.Time {
	if a.IsZero() || !b.IsZero() && b.Before(a) {
		return b
	}
	return a
}

// laterTime is the later of a and b, where zero is none.
func laterTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// mergeRefusalRecord is record with classes added to its classes, in relayRefusalClasses' order,
// and first and last folded into its times: the earlier first refusal and the later last one,
// where zero is none.
func mergeRefusalRecord(record dedupe.RefusalRecord, classes uint8, first, last time.Time) dedupe.RefusalRecord {
	record.Classes = relayRefusalClassList(relayRefusalClassBits(record.Classes) | classes)
	if !first.IsZero() && (record.FirstRefusalAt == 0 || first.UnixMilli() < record.FirstRefusalAt) {
		record.FirstRefusalAt = first.UnixMilli()
	}
	if !last.IsZero() && last.UnixMilli() > record.LastRefusalAt {
		record.LastRefusalAt = last.UnixMilli()
	}
	return record
}

// wallMillis is ms, wall-clock milliseconds, as a time, the zero time for 0.
func wallMillis(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// emitRefusedMessageEnd is the one emitter of refused_message_end events: it writes the event as
// one structured record of the listener's log, whose message is refused_message_end, and publishes
// it to the stream (publishRefusedMessageEnd), the payload holding the same fields (refusedMessageEndFields).
func (m *sessionRelays) emitRefusedMessageEnd(end relayMessageEnd) {
	fields := refusedMessageEndFields(end)
	attrs := []slog.Attr{
		slog.String("session_id", fields.SessionID),
		slog.String("stream_id", fields.StreamID),
		slog.Uint64("stream_seq", fields.StreamSeq),
		slog.String("classes", fields.Classes),
		slog.String("end", fields.End),
	}
	if d := fields.DispatchDelivery; d != nil {
		attrs = append(attrs, slog.Group("dispatch_delivery", slog.String("resource", d.Resource), slog.String("id", d.ID), slog.Int("attempt", d.Attempt)))
	}
	if fields.FirstRefusalAt != nil {
		attrs = append(attrs, slog.Int64("first_refusal_at", *fields.FirstRefusalAt), slog.Int64("last_refusal_at", *fields.LastRefusalAt))
	}
	m.logger.Info(refusedMessageEndLine, attrs...)
	m.publishRefusedMessageEnd(fields)
}

// The lines of a refused_message_end event (emitRefusedMessageEnd, publishRefusedMessageEnd).
const (
	// refusedMessageEndLine is the event's own structured record.
	refusedMessageEndLine = "refused_message_end"
	// refusedMessageEndUnpublishedLine is the WARN when the event's publish to the stream fails,
	// with its cause, denied or failed, and the error.
	refusedMessageEndUnpublishedLine = "session relay could not publish a refused message's end to the stream; its log record stands"
)

// refusedMessageEndEvent is the refused_message_end event's fields, as its log record names them
// and as its published payload holds them: session_id, the session the message was relayed to;
// stream_id and stream_seq, the stored message; dispatch_delivery, its resource (message or
// comment), id and attempt, for a Dispatch delivery alone; classes, in the measurement's order,
// "" for none; first_refusal_at and last_refusal_at, wall-clock milliseconds, only when a refusal
// was heard; and end.
type refusedMessageEndEvent struct {
	SessionID        string                         `json:"session_id"`
	StreamID         string                         `json:"stream_id"`
	StreamSeq        uint64                         `json:"stream_seq"`
	DispatchDelivery *refusedMessageEndDispatchItem `json:"dispatch_delivery,omitempty"`
	Classes          string                         `json:"classes"`
	FirstRefusalAt   *int64                         `json:"first_refusal_at,omitempty"`
	LastRefusalAt    *int64                         `json:"last_refusal_at,omitempty"`
	End              string                         `json:"end"`
}

// refusedMessageEndDispatchItem is the Dispatch delivery a refused message was.
type refusedMessageEndDispatchItem struct {
	Resource string `json:"resource"`
	ID       string `json:"id"`
	Attempt  int    `json:"attempt"`
}

// refusedMessageEndFields is end's fields (refusedMessageEndEvent).
func refusedMessageEndFields(end relayMessageEnd) refusedMessageEndEvent {
	fields := refusedMessageEndEvent{
		SessionID: end.sessionID, StreamID: end.key.streamID, StreamSeq: end.key.seq,
		Classes: relayRefusalClassNames(end.classes), End: end.end,
	}
	if end.dispatch.resource != "" {
		fields.DispatchDelivery = &refusedMessageEndDispatchItem{Resource: end.dispatch.resource, ID: end.dispatch.id, Attempt: end.dispatch.attempt}
	}
	if !end.firstRefusalAt.IsZero() {
		first, last := end.firstRefusalAt.UnixMilli(), end.lastRefusalAt.UnixMilli()
		fields.FirstRefusalAt, fields.LastRefusalAt = &first, &last
	}
	return fields
}

// publishRefusedMessageEnd stores fields, a refused_message_end event, as an envelope from Envoy
// on the session's subject of the refused-message end lane (bus.RefusedMessageEndSubject, the
// session named by its token), whose payload is the fields' JSON, under the message id
// envoy.refused_message_end.<session>.<stream id>.<sequence>, its dedupe key, so the stream keeps
// one event of a message for its duplicate window whatever number of pods publish it. LINUX-2194's
// recorder reads the lane. A publish that fails is not tried again: the log record stands, and the
// failure is logged at WARN and counted on envoy_relay_refusal_events_unpublished_total by cause.
func (m *sessionRelays) publishRefusedMessageEnd(fields refusedMessageEndEvent) {
	if m.cfg.publishRefusedMessageEnd == nil {
		return
	}
	subject := bus.RefusedMessageEndSubject(dedupe.SessionToken(fields.SessionID))
	msgID := "envoy.refused_message_end." + fields.SessionID + "." + fields.StreamID + "." + strconv.FormatUint(fields.StreamSeq, 10)
	payload, _ := json.Marshal(fields)
	item := contracts.Envelope{
		EventID: keyedEventID(msgID),
		// The event names its message by stream and sequence, so its source is its own message id.
		SourceEventID:  msgID,
		Source:         "envoy",
		Topic:          subject,
		DedupeKey:      msgID,
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "Session " + fields.SessionID + " refused a message, which ended " + fields.End + ".",
		Payload:        string(payload),
		TraceID:        id.New(),
	}
	ctx, cancel := context.WithTimeout(context.Background(), listenerSendRequestBudget)
	defer cancel()
	err := m.cfg.publishRefusedMessageEnd(ctx, subject, item, msgID)
	if err == nil {
		return
	}
	cause := "failed"
	if errors.Is(err, bus.ErrPublishDenied) {
		cause = "denied"
	}
	m.cfg.relayRefusalEventsUnpublished.Inc([2]string{"cause", cause})
	m.logger.Warn(refusedMessageEndUnpublishedLine, slog.String("session_id", fields.SessionID), slog.String("stream_id", fields.StreamID),
		slog.Uint64("stream_seq", fields.StreamSeq), slog.String("cause", cause), slog.String("error", err.Error()))
}

// claimMessageEndLocked records that key, a stored message of sessionID, ends now on this relay,
// and reports whether this is its first end here, the one that asks the refusal ledger to emit its
// refused_message_end event (sessionRelays.ended, endMessage). The caller holds framesMu, in the
// critical section that decides the end.
func (m *sessionRelays) claimMessageEndLocked(sessionID string, key relayRefusal) bool {
	ended := m.ended[sessionID]
	if ended == nil {
		if m.ended == nil {
			m.ended = map[string]*relayEndedSet{}
		}
		ended = &relayEndedSet{keys: map[relayRefusal]struct{}{}}
		m.ended[sessionID] = ended
	}
	return ended.add(key)
}

// forgetMessageEnds drops the messages of sessionID that ended on this relay, once the session has
// left it: no copy of them comes here, and the ledger's record of each says whether its event was
// emitted, for the relay the session moves to and for this one if the session comes back.
func (m *sessionRelays) forgetMessageEnds(sessionID string) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	delete(m.ended, sessionID)
}

// relayEndedSet is one session's stored messages that ended on this relay, in the order they did,
// at most relayRefusalsMax: the consumer holds no more delivered and unacknowledged, so a message
// past that many is acked, and no copy of it comes. Under sessionRelays.framesMu.
type relayEndedSet struct {
	order []relayRefusal
	keys  map[relayRefusal]struct{}
}

// add records key and reports whether the set did not hold it, dropping the oldest key past
// relayRefusalsMax.
func (s *relayEndedSet) add(key relayRefusal) bool {
	if _, held := s.keys[key]; held {
		return false
	}
	s.keys[key] = struct{}{}
	s.order = append(s.order, key)
	if len(s.order) > relayRefusalsMax {
		delete(s.keys, s.order[0])
		s.order = s.order[1:]
	}
	return true
}

// prune drops the keys a consumer started at start no longer holds unacknowledged: those of
// another stream, and those at or below its ack floor, which no copy of comes again
// (sessionRelays.pruneRefusals). It reports whether the set is empty after.
func (s *relayEndedSet) prune(start bus.SessionConsumerStart) bool {
	s.order = slices.DeleteFunc(s.order, func(key relayRefusal) bool {
		gone := key.streamID != start.StreamID || key.seq <= start.AckFloor
		if gone {
			delete(s.keys, key)
		}
		return gone
	})
	return len(s.order) == 0
}

// relayMessageEnd is one refused_message_end event: a stored message, key, relayed to sessionID,
// that the session refused and that ended, or that became undeliverable with no refusal the relay
// heard. dispatch is the Dispatch delivery it is, the zero one for any other message; classes the
// refusal classes the relay heard, one bit for each place of relayRefusalClasses; firstRefusalAt
// and lastRefusalAt the wall-clock times of the first and last of them, zero for none; and end
// what its per-message line names, or undeliverable.
type relayMessageEnd struct {
	sessionID      string
	key            relayRefusal
	dispatch       relayDispatchDelivery
	classes        uint8
	firstRefusalAt time.Time
	lastRefusalAt  time.Time
	end            string
}

// relayDispatchDelivery is the Dispatch delivery a stored message is: the resource, a message or a
// comment (listenerwire.DispatchPostMessage, DispatchPostComment), its id and the delivery's
// attempt; the zero one, resource "", for any other message.
type relayDispatchDelivery struct {
	resource string
	id       string
	attempt  int
}

// relayDispatchDeliveryOf is the Dispatch delivery data, a stored message's bytes, is
// (dispatchDeliveryOfPayload), the zero one for bytes that are no envelope.
func relayDispatchDeliveryOf(data []byte) relayDispatchDelivery {
	var stored struct {
		Source  string `json:"source"`
		Payload string `json:"payload"`
	}
	if json.Unmarshal(data, &stored) != nil {
		return relayDispatchDelivery{}
	}
	return dispatchDeliveryOfPayload(stored.Source, stored.Payload)
}

// dispatchDeliveryOfPayload is the Dispatch delivery an envelope from source with payload is: a
// targeted Dispatch frame, {event, delivery}, as the frame contract reads one
// (contracts.DispatchPayloadIsEvent, which holds the shapes of a message's and a comment's delivery
// line): a message.created event with a message's line is the message's delivery, named by the
// event's message id, and a comment.created event with a comment's line the comment's, named by
// the line's comment_id, each at the line's attempt, as the session's client replies to it. The
// attempt is read as the contract reads an integer, so 2, 2.0 and 2e0 are each attempt 2. Any other
// envelope is no delivery.
func dispatchDeliveryOfPayload(source, payload string) relayDispatchDelivery {
	if source != "dispatch" || !contracts.DispatchPayloadIsEvent([]byte(payload)) {
		return relayDispatchDelivery{}
	}
	var frame struct {
		Event struct {
			Type    string `json:"type"`
			Payload struct {
				ID string `json:"id"`
			} `json:"payload"`
		} `json:"event"`
		Delivery *struct {
			Attempt   json.Number `json:"attempt"`
			CommentID string      `json:"comment_id"`
		} `json:"delivery"`
	}
	if json.Unmarshal([]byte(payload), &frame) != nil || frame.Delivery == nil {
		return relayDispatchDelivery{}
	}
	attempt, integral := contractInteger(frame.Delivery.Attempt)
	if !integral {
		return relayDispatchDelivery{}
	}
	switch frame.Event.Type {
	case "message.created":
		return relayDispatchDelivery{resource: listenerwire.DispatchPostMessage, id: frame.Event.Payload.ID, attempt: attempt}
	case "comment.created":
		return relayDispatchDelivery{resource: listenerwire.DispatchPostComment, id: frame.Delivery.CommentID, attempt: attempt}
	}
	return relayDispatchDelivery{}
}

// contractInteger reads number as the frame contract reads an integer (contracts' jsonShape): a
// finite float64 with no fraction, which the contract bounds to 1 through 2^53-1 for an attempt, so
// the conversion is exact.
func contractInteger(number json.Number) (int, bool) {
	value, err := strconv.ParseFloat(number.String(), 64)
	if err != nil || math.IsInf(value, 0) || value != math.Trunc(value) {
		return 0, false
	}
	return int(value), true
}
