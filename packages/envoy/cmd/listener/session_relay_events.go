package main

// The delivery events a session relay reports, and the one function that reports them
// (reportDelivery). Each event writes the line it always wrote, and a message marked undeliverable
// its count too, so whatever else records a delivery event is a change to that function alone. The
// one structured event, refused_message_end, is emitted once for each message across a machine's
// pods, through the machine's refusal ledger (endMessage, recordRefusal), and goes to one emitter
// (relayEventEmitter), which a recorder of Legion's events replaces. The relay itself is in
// session_relay.go.

import (
	"encoding/json"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/logging"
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
	// relayUnheldMessageEnded: a done ended a message this relay holds no refusal entry of, whose
	// frame was a redelivery or heard a refusal, so another pod, or an entry an eviction dropped
	// here, may have refused it (onReply).
	relayUnheldMessageEnded
)

// relayDeliveryEvent is one delivery event of sessionID's relay. kind says which, and which other
// fields it fills: summary for relayRefusalHeard; key, refused, delivered, end, at and emit for
// relayRefusedFrameEnded; key, eventID, sourceSession, result, failure, emit and dispatch for
// relayMarkedUndeliverable; key and dispatch for relayUnheldMessageEnded.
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

// unheldMessageEndedEvent is the event of a done of key, a stored message of sessionID this relay
// holds no refusal entry of, which is the Dispatch delivery dispatch.
func unheldMessageEndedEvent(sessionID string, key relayRefusal, dispatch relayDispatchDelivery) relayDeliveryEvent {
	return relayDeliveryEvent{kind: relayUnheldMessageEnded, sessionID: sessionID, key: key, dispatch: dispatch, emit: true}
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
		m.endMessage(relayMessageEnd{sessionID: event.sessionID, key: event.key, dispatch: event.dispatch, end: relayReplyDone}, true)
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
// its own (relayUnheldMessageEnded), so it emits only for a record a refusal made, and writes none.
//
// A ledger that cannot be read or written is logged at WARN (ledgerUnavailableLine), and end is
// emitted from what this relay heard alone, counted on envoy_relay_refusal_events_unshared_total:
// the one case two pods can each emit a message's end. An end with no refusal of its own emits
// nothing then.
func (m *sessionRelays) endMessage(end relayMessageEnd, recorded bool) {
	key := dedupe.RefusalKey{StreamID: end.key.streamID, Seq: end.key.seq, SessionID: end.sessionID}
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
	end.classes = relayRefusalClassBits(record.Classes)
	end.firstRefusalAt, end.lastRefusalAt = wallMillis(record.FirstRefusalAt), wallMillis(record.LastRefusalAt)
	m.emitRefusedMessageEnd(end)
}

// recordRefusal merges a refusal of key, a stored message of sessionID, heard at heardAt on the
// wall clock with classes (none for a nak, which names none), into the message's record in the
// refusal ledger, off onReply's callback (sessionRelays.refusalWrites), so the pod the session
// moves to ends the message with this history. A record already emitted is left as it is. A
// ledger that fails is logged at WARN: an end on this pod still carries the refusal, from the
// relay's own entry.
func (m *sessionRelays) recordRefusal(sessionID string, key relayRefusal, classes uint8, heardAt time.Time) {
	defer m.refusalWrites.Done()
	_, _, err := m.cfg.refusals.Change(dedupe.RefusalKey{StreamID: key.streamID, Seq: key.seq, SessionID: sessionID},
		func(current dedupe.RefusalRecord, _ bool) (dedupe.RefusalRecord, bool) {
			if current.Emitted {
				return current, false
			}
			return mergeRefusalRecord(current, classes, heardAt, heardAt), true
		})
	if err != nil {
		m.logger.Warn(ledgerUnavailableLine, slog.String("operation", "refusal_history"), slog.String("session_id", sessionID),
			slog.Uint64("stream_seq", key.seq), slog.String("error", err.Error()))
	}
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

// emitRefusedMessageEnd hands end to the relay's emitter: emitter, or, where none is set, the one
// that writes the listener's log (relayLogEmitter), which every listener uses today.
func (m *sessionRelays) emitRefusedMessageEnd(end relayMessageEnd) {
	if m.emitter != nil {
		m.emitter.refusedMessageEnd(end)
		return
	}
	relayLogEmitter{logger: m.logger}.refusedMessageEnd(end)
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

// relayEventEmitter takes each refused_message_end event a relay emits. The listener's log is the
// one emitter today (relayLogEmitter); a recorder of Legion's events replaces it.
type relayEventEmitter interface {
	refusedMessageEnd(end relayMessageEnd)
}

// relayLogEmitter writes each event as one structured record of logger, whose message is
// refused_message_end: session_id, stream_id and stream_seq; dispatch_delivery, its resource
// (message or comment), id and attempt, for a Dispatch delivery alone; classes, in the
// measurement's order, "" for none; first_refusal_at and last_refusal_at, wall-clock milliseconds,
// only when a refusal was heard; and end.
type relayLogEmitter struct {
	logger *logging.Logger
}

func (e relayLogEmitter) refusedMessageEnd(end relayMessageEnd) {
	attrs := []slog.Attr{
		slog.String("session_id", end.sessionID),
		slog.String("stream_id", end.key.streamID),
		slog.Uint64("stream_seq", end.key.seq),
		slog.String("classes", relayRefusalClassNames(end.classes)),
		slog.String("end", end.end),
	}
	if end.dispatch.resource != "" {
		attrs = append(attrs, slog.Group("dispatch_delivery",
			slog.String("resource", end.dispatch.resource),
			slog.String("id", end.dispatch.id),
			slog.Int("attempt", end.dispatch.attempt)))
	}
	if !end.firstRefusalAt.IsZero() {
		attrs = append(attrs, slog.Int64("first_refusal_at", end.firstRefusalAt.UnixMilli()), slog.Int64("last_refusal_at", end.lastRefusalAt.UnixMilli()))
	}
	e.logger.Info("refused_message_end", attrs...)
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
