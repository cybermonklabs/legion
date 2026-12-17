package main

// The delivery events a session relay reports, and the one function that reports them
// (reportDelivery). Each event writes the line it always wrote, and a message marked undeliverable
// its count too, so whatever else records a delivery event is a change to that function alone. The
// one structured event, refused_message_end, goes to one emitter (relayEventEmitter), which a
// recorder of Legion's events replaces. The relay itself is in session_relay.go.

import (
	"encoding/json"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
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
)

// relayDeliveryEvent is one delivery event of sessionID's relay. kind says which, and which other
// fields it fills: summary for relayRefusalHeard; key, refused, delivered, end and at for
// relayRefusedFrameEnded; key, eventID, sourceSession, result, failure, refusalEnded and dispatch
// for relayMarkedUndeliverable.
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
	// eventID and sourceSession are the undeliverable message's own, result what the relay did
	// (relayUndeliverableStored and the others), and failure the error that decided it, nil for
	// none. refusalEnded says the undeliverable ended the message's refusal entry, whose end is its
	// refused_message_end event; dispatch is the Dispatch delivery the message is.
	eventID       string
	sourceSession string
	result        string
	failure       error
	refusalEnded  bool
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
// message's last frame the session answered.
func refusedFrameEndedEvent(sessionID string, key relayRefusal, refused relayRefused, delivered uint64, end string, at time.Time) relayDeliveryEvent {
	return relayDeliveryEvent{kind: relayRefusedFrameEnded, sessionID: sessionID, key: key, refused: refused, delivered: delivered, end: end, at: at}
}

// markedUndeliverableEvent is the event of item, the message stored at key that sessionID's client
// answered undeliverable, which the relay ended with result, decided by failure where it is not nil;
// refusalEnded says the undeliverable ended the message's refusal entry.
func markedUndeliverableEvent(sessionID string, key relayRefusal, item contracts.Envelope, result string, failure error, refusalEnded bool) relayDeliveryEvent {
	return relayDeliveryEvent{kind: relayMarkedUndeliverable, sessionID: sessionID, key: key, eventID: item.EventID, sourceSession: item.SourceSession,
		result: result, failure: failure, refusalEnded: refusalEnded, dispatch: dispatchDeliveryOfPayload(item.Source, item.Payload)}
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
// A refused message's end, and the undeliverable mark of a message whose mark ended no refusal
// entry, which a client marks when the message came below one its host took or when the relay saw
// none of its refusals, emit the message's one refused_message_end event (emitRefusedMessageEnd). A
// mark that ended the message's entry emits none of its own, so a message refused and then given up
// on emits one. A mark whose run ended before its dead letter was stored (relayUndeliverableLeft)
// ended nothing: the message stays on the consumer, and the mark of its next copy emits it.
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
		m.emitRefusedMessageEnd(relayMessageEnd{sessionID: event.sessionID, key: event.key, dispatch: event.refused.dispatch,
			classes: event.refused.classes, firstRefusalAt: event.refused.firstRefusalAt, lastRefusalAt: event.refused.lastRefusalAt, end: event.end})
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
		if !event.refusalEnded && event.result != relayUndeliverableLeft {
			m.emitRefusedMessageEnd(relayMessageEnd{sessionID: event.sessionID, key: event.key, dispatch: event.dispatch, end: relayReplyUndeliverable})
		}
	}
	if m.deliveryEvents != nil {
		m.deliveryEvents(event)
	}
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
// the line's comment_id, each at the line's attempt, as the session's client replies to it. Any
// other envelope is no delivery.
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
			Attempt   int    `json:"attempt"`
			CommentID string `json:"comment_id"`
		} `json:"delivery"`
	}
	if json.Unmarshal([]byte(payload), &frame) != nil || frame.Delivery == nil {
		return relayDispatchDelivery{}
	}
	switch frame.Event.Type {
	case "message.created":
		return relayDispatchDelivery{resource: listenerwire.DispatchPostMessage, id: frame.Event.Payload.ID, attempt: frame.Delivery.Attempt}
	case "comment.created":
		return relayDispatchDelivery{resource: listenerwire.DispatchPostComment, id: frame.Delivery.CommentID, attempt: frame.Delivery.Attempt}
	}
	return relayDispatchDelivery{}
}
