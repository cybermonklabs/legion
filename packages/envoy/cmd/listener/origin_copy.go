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

	originCopyTooLargeLine  = "listener ended a message whose copy is too large for the server's max payload"
	originDroppedLine       = "listener sends a copy without the header that names the subject it was first published on, since only that header took it past the server's max payload"
	publishersHandOverLine  = "listener handed over a publisher's copy that was first published on an agent subject"
	keptIdentityRefusedLine = "listener ended a retained message whose kept-copy identity was refused"

	originSizeNoticeKeyPrefix     = rolenotice.KeyPrefix + "origin."
	originSizeNoticeExplanation   = "The message fits the message bus only without the header that says where it was first published. A reader needs that header to tell who may see the message, so Envoy does not deliver it without the header."
	outgrownCopyNoticeExplanation = "Envoy adds data to a message when it copies the message. With that data, the message is too large for the message bus, so Envoy could not copy it."
)

func newOriginCopiesTooLargeCounter(met *metrics.Registry) *metrics.FixedCounter {
	return met.NewFixedCounter("envoy_origin_copies_too_large_total",
		"Messages the listener ended because their copy does not fit the server's max payload, by path: lane, takeover, handover, relay or drain. The lane and the relay end only a message whose copy would fit without the Envoy-Origin-Subject header, which a reader needs to tell who may see the message, or without the header that holds its kept-copy identity. One message can count more than once, at one listener too, since each takeover of the role and each listener that tries the copy counts it. Each is logged at ERROR, or at WARN where the path sends the sender a dead letter; the drain always logs ERROR, and its dead letter has a count and a line of its own",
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

func copyTooLarge(err error) bool {
	var refused *bus.MessageTooLargeError
	return errors.As(err, &refused)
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
	subject        string
	addressed      string
	sequence       uint64
	delivered      uint64
	item           contracts.Envelope
	refusal        error
}

func (e endedOriginCopy) sentTo() string {
	if e.role != "" {
		return "role " + e.role
	}
	return "session " + e.replaced
}

func (e endedOriginCopy) counted() countedDelivery {
	return countedDelivery{streamSeq: e.sequence, subject: e.subject, role: e.role, session: e.replaced, deliveryCount: e.delivered}
}

func (e endedOriginCopy) told() (addressed, received string) {
	if e.role != "" {
		if e.path != originCopyLane || errors.Is(e.refusal, errRepeatTooLarge) {
			received = rolenotice.FormerHolder
		}
		return rolenotice.ShownValue(e.sentTo()), received
	}
	session := rolenotice.ShownValue(contracts.SubjectSession(e.addressed))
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
		path, err := chooseSessionNoticePath(ctx, cfg, e.item.SourceSession)
		if err != nil && !errors.Is(err, errNoticeLaneRequired) {
			return err
		}
		if err == nil && path.onLane {
			letter, key, err = identifyNotice(letter, newNoticeIdentity())
			if err != nil {
				return err
			}
		}
		refusal := err
		if refusal == nil {
			refusal = publishOriginSizeNotice(ctx, cfg, path, letter, key)
			var unsent originNoticeUnsent
			if errors.As(refusal, &unsent) && !forwardRefused(unsent.err) && !keptPermitRefused(unsent.err) &&
				!errors.Is(unsent.err, bus.ErrAutomaticDeliveryNotStarted) {
				return fmt.Errorf("send %s the dead letter of its message %s to %s: %w", e.item.SourceSession, e.item.EventID, e.sentTo(), unsent.err)
			}
		}
		if refusal != nil {
			attrs = append(attrs, slog.String("dead_letter_refused", refusal.Error()), slog.String("dead_letter_message_id", key))
			if size, known := endedMessageBytes(e.refusal); known {
				attrs = append(attrs, slog.Int64("size_bytes", size))
			}
		} else {
			level = slog.LevelWarn
			cfg.outcomes.deadLetter(e.counted())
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

func endedMessageBytes(refusal error) (int64, bool) {
	var tooLarge *bus.MessageTooLargeError
	if !errors.As(refusal, &tooLarge) {
		return 0, false
	}
	if tooLarge.Data > 0 {
		return tooLarge.Data, true
	}
	return tooLarge.Size, true
}

func publishOriginSizeNotice(ctx context.Context, cfg listenerDeliveryHandlerConfig, path sessionNoticePath, letter contracts.Envelope, key string) error {
	if err := deadLetterRefusal(path.session, letter); err != nil {
		return err
	}
	if !cfg.controllerDeliveryGate {
		return fmt.Errorf("automatic origin-size notice requires controller delivery admission while %s is off", bus.ControllerDeliveryGateEnvVar)
	}
	letter.ControllerDelivery = contracts.ControllerDeliveryRoutine
	if err := cfg.client.RelayFrameTooLarge(path.subject, letter, key, bus.Keep{}); err != nil {
		return err
	}
	cfg.publishDeadLetter = func(ctx context.Context, subject string, notice contracts.Envelope, messageID string) error {
		if cfg.publishAutomatic != nil {
			_, err := cfg.publishAutomatic(ctx, path.session, subject, notice, messageID, bus.Keep{})
			return err
		}
		_, err := cfg.client.PublishAutomaticEnvelopeWithin(ctx, path.session, subject, notice, messageID, bus.Keep{}, roleForwardBound())
		return err
	}
	if err := path.publish(ctx, cfg, letter, key); err != nil {
		return originNoticeUnsent{err: err}
	}
	return nil
}

type originNoticeUnsent struct{ err error }

func (e originNoticeUnsent) Error() string { return e.err.Error() }

func (e originNoticeUnsent) Unwrap() error { return e.err }

func (e endedOriginCopy) deadLetter(at time.Time) (contracts.Envelope, string) {
	why := outgrownCopyNoticeExplanation
	var origin *bus.OriginTooLargeError
	if errors.As(e.refusal, &origin) {
		why = originSizeNoticeExplanation
	}
	key := originSizeNoticeKeyPrefix + id.Keyed(e.sentTo()+"\x00"+e.item.EventID)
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
	var metadata *bus.KeptMetadataTooLargeError
	if errors.As(e.refusal, &metadata) {
		why = "The message and its required kept-copy identity metadata exceed the message bus's size limit. Envoy does not store a copy without that metadata."
	}
	cause := "it is too large for the message bus"
	if identityRefused {
		cause = "Envoy could not validate its kept-copy identity"
		why = "The message's role and key do not match the identity of a copy Envoy can keep. Envoy did not store that copy."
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
			why,
			remedy,
		}, "\n"),
		TraceID: id.New(),
	}, key
}

func endLaneMessage(cfg listenerDeliveryHandlerConfig, role, origin string, sequence uint64, item contracts.Envelope, refusal error) {
	ended := endedOriginCopy{path: originCopyLane, role: role, origin: origin, subject: origin, sequence: sequence, item: item, refusal: refusal}
	if err := ended.end(context.Background(), cfg); err != nil {
		reportOriginCopyTooLarge(cfg, slog.LevelError, originCopyLane, origin, sequence, item, slog.String("sent_to", ended.sentTo()), slog.String("error", errors.Join(refusal, err).Error()))
	}
}
