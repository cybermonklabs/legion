package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
)

type deliveryExceptionPayload struct {
	OriginalTopic    string `json:"original_topic"`
	EventID          string `json:"event_id"`
	Reason           string `json:"reason"`
	RecipientSession string `json:"recipient_session,omitempty"`
	PayloadSummary   string `json:"payload_summary"`
	Payload          string `json:"payload"`
	DedupeKey        string `json:"dedupe_key"`
	Source           string `json:"source"`
	SourceSession    string `json:"source_session"`
}

// isControlTopic reports whether topic is a role lane, whose undeliverable message raises a
// delivery exception whatever its outcome names. A message on an agent subject raises none: the
// session's own consumer delivers it, and the listener decides one for a session with no record
// (decideNoRecordAgentMessage): it offers the message to that session's stopped Legion agent's
// daemon first, and reports the session's wake only where it hands nothing off; a hand-off,
// published or failed, reports no wake.
func isControlTopic(topic string) bool {
	return strings.HasPrefix(topic, contracts.RoleTopicPrefix)
}

func isExceptionsTopic(topic string) bool {
	return strings.HasPrefix(topic, bus.ExceptionTopicPrefix)
}

// deliveryExceptionID is the id of the exception reporting that the delivery of the event eventID
// to recipientSession ended in reason: 32 hex of the sha256 of the three, the shape of a minted
// id. A redelivery that ends the same way publishes the same exception, so every repeat carries
// one id and one dedupe key (bus.DeliveryExceptionDedupePrefix and the id), and the stream, which
// publishes a delivery exception under a MsgId of that key, stores it once.
func deliveryExceptionID(eventID, recipientSession, reason string) string {
	fields, _ := json.Marshal([3]string{eventID, recipientSession, reason})
	sum := sha256.Sum256(fields)
	return hex.EncodeToString(sum[:16])
}

// deliveryExceptionEnvelope builds one exception envelope keyed to the original topic
// (ExceptionTopicPrefix+item.Topic). It is the one place the shape the Legion daemon's consumer
// decodes (packages/daemon/internal/daemon/notice_exceptions.go, roleLaneException) is written, so
// the delivery path (publishDeliveryException) and the publish route's unheld-role refusal
// (publishRefusalException, role_lane_refusal.go) cannot drift apart.
//
// The exception carries the original machine payload, so a large original would make an envelope
// past the server's max payload, which NATS refuses whole (bus.ErrTooLarge). The delivery path has
// always carried it and keeps doing so; a caller that must not fail that way passes a bound, and a
// payload past it is left out rather than carried (payload_summary still names the message).
// bound 0 carries the payload whatever its size.
func deliveryExceptionEnvelope(item contracts.Envelope, reason, recipientSession string, bound int) (contracts.Envelope, error) {
	carried := item.Payload
	if bound > 0 && len(carried) > bound {
		carried = ""
	}
	payload, err := json.Marshal(deliveryExceptionPayload{
		OriginalTopic:    item.Topic,
		EventID:          item.EventID,
		Reason:           reason,
		RecipientSession: recipientSession,
		PayloadSummary:   item.PayloadSummary,
		Payload:          carried,
		DedupeKey:        item.DedupeKey,
		Source:           item.Source,
		SourceSession:    item.SourceSession,
	})
	if err != nil {
		return contracts.Envelope{}, fmt.Errorf("marshal delivery exception: %w", err)
	}
	exceptionID := deliveryExceptionID(item.EventID, recipientSession, reason)
	exception := contracts.Envelope{
		EventID:        exceptionID,
		Source:         "envoy",
		SourceEventID:  item.EventID,
		Topic:          bus.ExceptionTopicPrefix + item.Topic,
		DedupeKey:      bus.DeliveryExceptionDedupePrefix + exceptionID,
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "delivery exception: " + reason,
		Payload:        string(payload),
		TraceID:        id.New(),
	}
	if err := exception.Validate(); err != nil {
		return contracts.Envelope{}, fmt.Errorf("validate delivery exception: %w", err)
	}
	return exception, nil
}

// publishDeliveryException publishes item's delivery exception for reason, on the transport its
// own lane takes (bus.Client.Publish): the stream stores the lane of a team topic, and a role
// lane's exception keeps core NATS, since no stream subject captures it. Core NATS keeps nothing:
// on it the report of a team message would reach only a reader subscribed at that moment, where
// the stream's copy reaches a session's consumer whenever that session comes back. No message on
// an agent subject raises one: the session's own consumer delivers it, and one for a session with
// no record is offered to that session's stopped Legion agent's daemon first, with the session's
// wake reported only where nothing is handed off; a hand-off, published or failed, reports no
// wake (decideNoRecordAgentMessage).
//
// Publish judges the lane's transport once, on the deployed stream's subjects, read again where
// the subjects the client holds leave the lane uncaptured (bus.Client.PublishTakesJetStream), and
// publishes on that judgement (bus.Client.PublishAckWithin). On a lane it takes JetStream for, the
// exception's own dedupe key, envoy.exception.<deliveryExceptionID of the event, the recipient and
// the reason>, is its Nats-Msg-Id (bus.namesItsDeliveryException), so one report raised again - by
// a redelivery, or by another pod of the machine reading the same message after a take-over - is
// stored once, and two different reports are stored as two. A clustered stream still storing an
// earlier publish of the same report refuses this one as still in process under it
// (bus.ErrDuplicateInProcess), which applyDeliveryOutcome logs apart from a failure
// (exceptionPublishInProcessLine) and settles as a failure, never as a stored report.
//
// The publish keeps its own connection wait and carries the original payload. A kept-lane
// walk makes this report outside the role's keep guard so a lost connection cannot hold the lock.
func publishDeliveryException(client *bus.Client, item contracts.Envelope, reason, recipientSession string) error {
	exception, err := deliveryExceptionEnvelope(item, reason, recipientSession, 0)
	if err != nil {
		return err
	}
	if err := client.Publish(exception); err != nil {
		return fmt.Errorf("publish delivery exception: %w", err)
	}
	return nil
}

// ledgerSettle is what a delivery outcome does with the pair's delivery-ledger attempt. settleNone
// is its zero value, so an outcome that settles nothing names nothing.
type ledgerSettle uint8

const (
	// settleNone settles nothing. It is the outcome with no attempt of this process to settle:
	// a skip taken before the ledger was asked, a recipient whose own consumer relays the
	// message, a role whose holder never resolved.
	settleNone ledgerSettle = iota
	// settleClear gives the attempt up (dedupe.Ledger.Clear), so a retry delivers the pair again.
	settleClear
	// settleRecord records the pair delivered in the ledger (dedupe.Ledger.Record).
	settleRecord
	// settleKeep keeps the attempt (dedupe.Ledger.Keep): a delivery whose outcome is unknown, or a
	// pair this delivery disposed of for good, so a further delivery of the message within
	// dedupe.AttemptedAge is an attempt-dedupe skip.
	settleKeep
)

// settleClearIf is settleClear when clear and settleNone otherwise, for the two outcomes whose
// settlement the failure they carry decides.
func settleClearIf(clear bool) ledgerSettle {
	if clear {
		return settleClear
	}
	return settleNone
}

// deliveryOutcome bundles one delivery attempt's bookkeeping: the metrics
// label to record, the log line to emit, whether to publish a delivery
// exception (and how an exception-publish failure should be treated), and
// how to settle the pair's delivery-ledger attempt. Each branch of the three
// delivery paths in delivery.go (roleTopicDelivery, agentSubjectDelivery and
// fanoutDelivery) produces one of these, and applyDeliveryOutcome performs its
// side effects. A ledger write made outside an outcome - the clear of a stale
// role forward's attempt before it resolves again (role_lane.go), the kept
// lane's clears (role_keep.go), an unplaceable delivery's keep or clear
// (unplaceable_delivery.go) and the publish route's record
// (listenerDeps.confirm) - clears and records through the same helpers
// (clearLedgerAttempt, recordLedgerAttempt), so a write that fails is logged
// one way wherever it is made; a keep cannot fail.
type deliveryOutcome struct {
	// sessionID is the recipient the outcome is about, named in its exception; "" when there is
	// none (e.g. a role that was never assigned a holder).
	sessionID string
	// attempt is the pair's delivery-ledger attempt that settle and exceptionFailureClearsAttempt
	// settle; the zero Attempt (a pair delivered without the ledger, or one the listener asks the
	// ledger nothing for) settles nothing.
	attempt dedupe.Attempt
	// metricStatus is the messagesDelivered "delivery_status" label; ""
	// skips the increment entirely.
	metricStatus string
	// duration, when non-nil, is observed against cfg.deliveryDuration under
	// metricStatus (only the direct-agent and fanout paths time attempts).
	duration *metrics.Timer
	// log renders this outcome's operator-facing line; nil emits nothing.
	log func(logger *logging.Logger)

	// exceptionReason, when non-empty, publishes a delivery exception via
	// publishDeliveryException for control topics. fanoutRefusal publishes one for this terminal
	// fanout outcome on any topic, each on the transport its own lane takes. An edge listener
	// withholds one whose lane its grant does not publish (edgeGrant.publishesException), and the
	// outcome is otherwise applied as it would be had the exception gone out.
	exceptionReason string
	fanoutRefusal   bool
	// exceptionFailureClearsAttempt makes an exception-publish failure settle the ledger attempt
	// settleClear, whatever settle below names.
	exceptionFailureClearsAttempt bool

	// settle is how this outcome settles the pair's ledger attempt; settling nothing
	// (settleNone) is the zero value, which an outcome with no attempt of its own leaves unset.
	settle ledgerSettle
	// retry is whether this outcome asks for the attempt to be retried
	// (NAKed).
	retry bool
}

// applyDeliveryOutcome performs the bookkeeping every delivery attempt
// shares — metrics, duration, logging, exception publication, and
// settling the ledger attempt — and reports whether the attempt should be
// retried (NAKed).
func applyDeliveryOutcome(cfg listenerDeliveryHandlerConfig, item contracts.Envelope, outcome deliveryOutcome) bool {
	if outcome.metricStatus != "" {
		cfg.messagesDelivered.Inc([2]string{"delivery_status", outcome.metricStatus})
		if outcome.duration != nil {
			outcome.duration.ObserveDuration(cfg.deliveryDuration, [2]string{"delivery_status", outcome.metricStatus})
		}
	}
	if outcome.log != nil {
		outcome.log(cfg.logger)
	}
	settle := outcome.settle
	if outcome.exceptionReason != "" && !isExceptionsTopic(item.Topic) && (isControlTopic(item.Topic) || outcome.fanoutRefusal) {
		if !cfg.edge.publishesException(item) {
			cfg.edge.withhold(cfg.logger, item, outcome.exceptionReason)
		} else if err := publishDeliveryException(cfg.client, item, outcome.exceptionReason, outcome.sessionID); err != nil {
			if errors.Is(err, bus.ErrDuplicateInProcess) {
				cfg.logger.Warn(exceptionPublishInProcessLine, slog.String("error", err.Error()), slog.String("topic", item.Topic))
			} else {
				cfg.logger.Error(exceptionPublishFailedLine, slog.String("error", err.Error()), slog.String("topic", item.Topic))
			}
			if outcome.exceptionFailureClearsAttempt {
				settle = settleClear
			}
		}
	}
	switch settle {
	case settleClear:
		clearLedgerAttempt(cfg, item, outcome.attempt)
	case settleRecord:
		recordLedgerAttempt(cfg, item, outcome.sessionID, outcome.attempt)
	case settleKeep:
		cfg.ledger.Keep(outcome.attempt)
	}
	return outcome.retry
}
