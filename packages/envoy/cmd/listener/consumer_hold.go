package main

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dedupe"
)

const consumerCopyHold = 9 * time.Second

func (cfg listenerDeliveryHandlerConfig) copyHold() time.Duration {
	if cfg.consumerHold > 0 {
		return cfg.consumerHold
	}
	return consumerCopyHold
}

func consumerFloorReadBound() time.Duration {
	return deliverySessionReadBound()
}

func readsSessionConsumers(cfg listenerDeliveryHandlerConfig) bool {
	if cfg.edge != nil {
		return false
	}
	ctx, cancel := clock.WithShownTimeout(cfg.clk(), context.Background(), consumerFloorReadBound())
	defer cancel()
	holds, _ := cfg.holdsConsumerGrant(ctx)
	return holds || !cfg.consumerGrant.knownRefused()
}

func decideConsumerCopy(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, timer *metrics.Timer) {
	metadata := message.metadata
	if metadata == nil || envoyReceipt(item) {
		acknowledgeConsumerCopy(cfg, message, item, sessionID, timer, dedupe.Attempt{})
		return
	}
	reads := readsSessionConsumers(cfg)
	if !message.heldForConsumer {
		if !reads {
			acknowledgeConsumerCopy(cfg, message, item, sessionID, timer, dedupe.Attempt{})
			return
		}
		if cfg.lastTry(message) {
			cfg.logger.DeliveryLog(slog.LevelWarn, consumerCopyUnheldLine, sessionID, item.Topic, item.EventID, "last_delivery",
				slog.String("reason", "last_delivery"), slog.Uint64("delivered", metadata.NumDelivered))
		} else if cfg.deferredUnplaceable.holdForConsumer(metadata.Sequence.Stream) {
			cfg.messagesNAKed.Inc()
			message.retryAfter(cfg.copyHold())
			return
		} else {
			cfg.logger.DeliveryLog(slog.LevelWarn, consumerCopyUnheldLine, sessionID, item.Topic, item.EventID, "deferral_cap",
				slog.String("reason", "deferral_cap"), slog.Int("cap", unplaceableDeferralCap))
		}
	}
	if !reads {
		cfg.logger.DeliveryLog(slog.LevelWarn, "listener can no longer read the session's consumer, so the copy it holds reports the session's wake",
			sessionID, item.Topic, item.EventID, "consumer_unreadable")
		reportConsumerCopyWake(cfg, message, item, sessionID, sessionID)
		return
	}
	took, err := consumerTookCopy(cfg, sessionID, metadata.Sequence.Stream)
	if err != nil {
		cfg.logger.DeliveryLog(slog.LevelWarn, "listener got no answer when it asked how far the session's consumer has read, so the listener reports the session's wake now",
			sessionID, item.Topic, item.EventID, "consumer_unread", slog.String("error", err.Error()))
	}
	if took {
		acknowledgeConsumerCopy(cfg, message, item, sessionID, timer, dedupe.Attempt{})
		return
	}
	reportConsumerCopyWake(cfg, message, item, sessionID, sessionID)
}

func reportConsumerCopyWake(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID, woken string) {
	attempt, deliver, retryIn := reportLedgerAttempt(cfg, message, item, sessionID)
	if !deliver {
		message.finish(cfg, retryIn)
		return
	}
	reportNoRecordWake(cfg, message, item, sessionID, woken, legionEntryRead{}, attempt)
}

const consumerCopyUnheldLine = "listener could not hold a copy for its session's consumer"

func acknowledgeConsumerCopy(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, timer *metrics.Timer, attempt dedupe.Attempt) {
	applyDeliveryOutcome(cfg, item, deliveryOutcome{
		sessionID:    sessionID,
		attempt:      attempt,
		metricStatus: "skipped",
		duration:     timer,
		settle:       settleClear,
	})
	message.finalize(false)
}

func envoyReceipt(item contracts.Envelope) bool {
	return item.Source == "envoy" && strings.HasPrefix(item.DedupeKey, receiptKeyPrefix)
}

func consumerTookCopy(cfg listenerDeliveryHandlerConfig, sessionID string, seq uint64) (bool, error) {
	ctx, cancel := clock.WithShownTimeout(cfg.clk(), context.Background(), consumerFloorReadBound())
	defer cancel()
	floor, known, err := cfg.client.SessionReadFloor(ctx, sessionID)
	return err == nil && known && floor >= seq, err
}
