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

func isControlTopic(topic string) bool {
	return strings.HasPrefix(topic, contracts.RoleTopicPrefix)
}

func isExceptionsTopic(topic string) bool {
	return strings.HasPrefix(topic, bus.ExceptionTopicPrefix)
}

func deliveryExceptionID(eventID, recipientSession, reason string) string {
	fields, _ := json.Marshal([3]string{eventID, recipientSession, reason})
	sum := sha256.Sum256(fields)
	return hex.EncodeToString(sum[:16])
}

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

type ledgerSettle uint8

const (
	settleNone ledgerSettle = iota
	settleClear
	settleRecord
	settleKeep
)

func settleClearIf(clear bool) ledgerSettle {
	if clear {
		return settleClear
	}
	return settleNone
}

type deliveryOutcome struct {
	sessionID    string
	attempt      dedupe.Attempt
	metricStatus string
	duration     *metrics.Timer
	log          func(logger *logging.Logger)

	exceptionReason               string
	fanoutRefusal                 bool
	exceptionFailureClearsAttempt bool

	settle ledgerSettle
	retry  bool
}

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
