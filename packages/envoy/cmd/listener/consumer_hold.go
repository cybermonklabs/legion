package main

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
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
		acknowledgeConsumerCopy(cfg, message, item, sessionID, timer)
		return
	}
	reads := readsSessionConsumers(cfg)
	if !message.heldForConsumer {
		if !reads {
			acknowledgeConsumerCopy(cfg, message, item, sessionID, timer)
			return
		}
		if metadata.NumDelivered >= consumerMaxDeliver {
			cfg.logger.DeliveryLog(slog.LevelWarn, consumerCopyUnheldLine, sessionID, item.Topic, item.EventID, "last_delivery",
				slog.String("reason", "last_delivery"), slog.Uint64("delivered", metadata.NumDelivered))
		} else if cfg.deferredUnplaceable.holdForConsumer(metadata.Sequence.Stream) {
			cfg.attemptCache.Clear(bus.MsgIDKey(item), sessionID)
			cfg.messagesNAKed.Inc()
			message.finalizeAfter(cfg.copyHold())
			return
		} else {
			cfg.logger.DeliveryLog(slog.LevelWarn, consumerCopyUnheldLine, sessionID, item.Topic, item.EventID, "deferral_cap",
				slog.String("reason", "deferral_cap"), slog.Int("cap", unplaceableDeferralCap))
			reportNoRecordWake(cfg, message, item, sessionID, legionEntryRead{})
			return
		}
	}
	if !reads {
		cfg.logger.DeliveryLog(slog.LevelWarn, "listener can no longer read the session's consumer, so the copy it holds reports the session's wake",
			sessionID, item.Topic, item.EventID, "consumer_unreadable")
		reportNoRecordWake(cfg, message, item, sessionID, legionEntryRead{})
		return
	}
	took, err := consumerTookCopy(cfg, sessionID, metadata.Sequence.Stream)
	if err != nil {
		cfg.logger.DeliveryLog(slog.LevelWarn, "listener could not read how far the session's consumer has read, so the copy it holds reports the session's wake",
			sessionID, item.Topic, item.EventID, "consumer_unread", slog.String("error", err.Error()))
	}
	if took {
		acknowledgeConsumerCopy(cfg, message, item, sessionID, timer)
		return
	}
	reportNoRecordWake(cfg, message, item, sessionID, legionEntryRead{})
}

const consumerCopyUnheldLine = "listener could not hold a copy for its session's consumer"

func acknowledgeConsumerCopy(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, timer *metrics.Timer) {
	applyDeliveryOutcome(cfg, item, deliveryOutcome{
		sessionID:    sessionID,
		metricStatus: "skipped",
		duration:     timer,
		clearAttempt: true,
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
