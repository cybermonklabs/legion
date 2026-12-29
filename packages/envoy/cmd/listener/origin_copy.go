package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	originCopyLane     = "lane"
	originCopyRoute    = "route"
	originCopyKeep     = "keep"
	originCopyDrain    = "drain"
	originCopyLate     = "late"
	originCopyRelay    = "relay"
	originCopyTakeover = "takeover"
	originCopyHandover = "handover"

	originCopyTooLargeLine  = "listener ended a message whose copy is too large with its required headers"
	originDroppedLine       = "listener sends a copy without the header that names the subject it was first published on, since only that header took it past the server's max payload"
	publishersHandOverLine  = "listener handed over a publisher's copy that was first published on an agent subject"
	keptIdentityRefusedLine = "listener ended a retained message whose kept-copy identity was refused"
)

func newOriginCopiesTooLargeCounter(met *metrics.Registry) *metrics.FixedCounter {
	return met.NewFixedCounter("envoy_origin_copies_too_large_total",
		"Messages the listener ended because their copy exceeds the server's max payload with required origin or kept-copy identity headers, by path: lane, takeover, handover, relay or drain. One message can count more than once, at one listener too, since each takeover of the role and each listener that tries the copy counts it. Each count has a log line: at WARN where the listener sent the sender a dead letter, else at ERROR; the drain's is always at ERROR, and its dead letter has a count and a line of its own",
		metrics.Label{Name: "path", Values: []string{originCopyLane, originCopyTakeover, originCopyHandover, originCopyRelay, originCopyDrain}})
}

func newOriginsDroppedCounter(met *metrics.Registry) *metrics.FixedCounter {
	return met.NewFixedCounter("envoy_origin_headers_dropped_total",
		"Messages the listener sent a copy of without the Envoy-Origin-Subject header because only that header took the copy past the server's max payload, by path (lane, route, keep, drain, late, relay, takeover or handover) and the source the message claims, other for a source no envelope has. Counted before the send, whatever comes of it. Each is logged at WARN",
		metrics.Label{Name: "path", Values: []string{originCopyLane, originCopyRoute, originCopyKeep, originCopyDrain, originCopyLate, originCopyRelay, originCopyTakeover, originCopyHandover}},
		metrics.Label{Name: "source", Values: listenerwire.EnvelopeSources()})
}

func originCopyTooLarge(err error) bool {
	var origin *bus.OriginTooLargeError
	var metadata *bus.KeptMetadataTooLargeError
	return errors.As(err, &origin) || errors.As(err, &metadata)
}

func retainedCopyRefused(err error) bool {
	return originCopyTooLarge(err) || errors.Is(err, bus.ErrInvalidKeptIdentity)
}

type droppedCopy struct{ eventID, source string }

func originDropReport(cfg listenerDeliveryHandlerConfig, path, origin string) func(contracts.Envelope) {
	var reported []droppedCopy
	return func(item contracts.Envelope) {
		sent := droppedCopy{eventID: item.EventID, source: item.Source}
		if slices.Contains(reported, sent) {
			return
		}
		reported = append(reported, sent)
		cfg.originsDropped.Inc(path, item.Source)
		cfg.logger.Warn(originDroppedLine,
			slog.String("path", path),
			slog.String("source", item.Source),
			slog.String("origin_subject", origin),
			slog.String("event_id", item.EventID),
			slog.String("topic", item.Topic))
	}
}

func reportOriginCopyTooLarge(cfg listenerDeliveryHandlerConfig, level slog.Level, path, origin string, seq uint64, item contracts.Envelope, attrs ...slog.Attr) {
	cfg.originCopiesTooLarge.Inc(path)
	cfg.logger.LogEvent(level, originCopyTooLargeLine,
		append([]slog.Attr{
			slog.String("path", path),
			slog.String("origin_subject", origin),
			slog.String("event_id", item.EventID),
			slog.String("source_session", item.SourceSession),
			slog.String("topic", item.Topic),
			slog.Uint64("sequence", seq),
		}, attrs...)...)
}

type endedOriginCopy struct {
	path, origin   string
	role, replaced string
	sequence       uint64
	item           contracts.Envelope
	refusal        error
}

func (e endedOriginCopy) sentTo() string {
	if e.role != "" {
		return "role " + e.role
	}
	return "session " + e.replaced
}

func (e endedOriginCopy) told() (addressed, received string) {
	if e.role != "" {
		if e.path != originCopyLane || errors.Is(e.refusal, errRepeatTooLarge) {
			received = rolenotice.FormerHolder
		}
		return e.sentTo(), received
	}
	session := sessionNamedBy(e.origin)
	if session == "" {
		return "a session", "The session that the message was sent to, or a session that replaced it, may have received the message."
	}
	return "session " + session, "Session " + session + ", or a session that replaced it, may have received the message."
}

func (e endedOriginCopy) end(ctx context.Context, cfg listenerDeliveryHandlerConfig) error {
	attrs := []slog.Attr{slog.String("sent_to", e.sentTo()), slog.String("error", e.refusal.Error())}
	level := slog.LevelError
	if _, publishers := contracts.PublisherOf(e.item.Source); e.item.SourceSession != "" && !publishers {
		letter, key := e.deadLetter(cfg.now())
		refusal := deadLetterRefusal(e.item.SourceSession, letter)
		if refusal == nil {
			refusal = cfg.publishDeadLetter(ctx, letter.Topic, letter, key)
			if refusal != nil && !forwardRefused(refusal) {
				return fmt.Errorf("send %s the dead letter of its message %s to %s: %w", e.item.SourceSession, e.item.EventID, e.sentTo(), refusal)
			}
		}
		if refusal != nil {
			attrs = append(attrs, slog.String("dead_letter_refused", refusal.Error()))
		} else {
			level = slog.LevelWarn
			attrs = append(attrs, slog.String("dead_letter_event_id", letter.EventID))
		}
	}
	if errors.Is(e.refusal, bus.ErrInvalidKeptIdentity) {
		cfg.logger.LogEvent(slog.LevelError, keptIdentityRefusedLine,
			append([]slog.Attr{
				slog.String("path", e.path),
				slog.String("origin_subject", e.origin),
				slog.String("event_id", e.item.EventID),
				slog.String("source_session", e.item.SourceSession),
				slog.String("topic", e.item.Topic),
				slog.Uint64("sequence", e.sequence),
			}, attrs...)...)
	} else {
		reportOriginCopyTooLarge(cfg, level, e.path, e.origin, e.sequence, e.item, attrs...)
	}
	return nil
}

func (e endedOriginCopy) deadLetter(at time.Time) (contracts.Envelope, string) {
	key := rolenotice.KeyPrefix + "origin." + id.Keyed(e.sentTo()+"\x00"+e.item.EventID)
	addressed, received := e.told()
	eventID := rolenotice.ShownEventID(e.item.EventID)
	identityRefused := errors.Is(e.refusal, bus.ErrInvalidKeptIdentity)
	ended, remedy := "dropped", rolenotice.SendAgain(!identityRefused, received != "")
	if e.role != "" {
		remedy = rolenotice.ReadRole + " " + remedy
	}
	if received != "" {
		ended, remedy = "did not hand on", received+" "+remedy
	}
	explanation := "The message fits the message bus only without the header that says where it was first published. A reader needs that header to tell who may see the message, so Envoy does not deliver it without the header."
	var metadata *bus.KeptMetadataTooLargeError
	if errors.As(e.refusal, &metadata) {
		explanation = "The message and its required kept-copy identity metadata exceed the message bus's size limit. Envoy does not store a copy without that metadata."
	}
	cause := "it is too large for the message bus"
	if identityRefused {
		cause = "Envoy could not validate its kept-copy identity"
		explanation = "The message's role and key do not match the identity of a copy Envoy can keep. Envoy did not store that copy."
	}
	return contracts.Envelope{
		EventID:        id.Keyed(key),
		Source:         "envoy",
		SourceEventID:  eventID,
		Topic:          contracts.LegacyAgentSubject(e.item.SourceSession),
		DedupeKey:      key,
		IssuedAt:       at.UnixMilli(),
		PayloadSummary: "Envoy " + ended + " your message to " + addressed + ": " + cause + ".",
		Payload: strings.Join([]string{
			"Envoy " + ended + " a message to " + addressed + " that names your session as its sender.",
			"The event ID of the message is " + eventID + ".",
			explanation,
			remedy,
		}, "\n"),
		TraceID: id.New(),
	}, key
}

func endLaneMessage(cfg listenerDeliveryHandlerConfig, role, origin string, item contracts.Envelope, refusal error) {
	ctx, cancel := context.WithTimeout(context.Background(), roleForwardTimeout)
	defer cancel()
	ended := endedOriginCopy{path: originCopyLane, role: role, origin: origin, item: item, refusal: refusal}
	if err := ended.end(ctx, cfg); err != nil {
		reportOriginCopyTooLarge(cfg, slog.LevelError, originCopyLane, origin, 0, item, slog.String("sent_to", ended.sentTo()), slog.String("error", errors.Join(refusal, err).Error()))
	}
}
