package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/logging"
)

const unplaceableDeferralCap = consumerMaxAckPending / 4

const defaultUnplaceableRetryWindow = 60 * time.Second

func unplaceableDeferralExpiry(window time.Duration) time.Duration {
	return max(window, 0) + max(unplaceableDeferralSlack, 2*listenerConsumerAckWait())
}

const unplaceableDeferralSlack = 120 * time.Second

type unplaceableDeferrals struct {
	mu           sync.Mutex
	expiry       time.Duration
	held         map[uint64]time.Time
	unread       map[uint64]time.Time
	consumerHeld map[uint64]time.Time
	now          func() time.Time
}

func newUnplaceableDeferrals(window time.Duration) *unplaceableDeferrals {
	return &unplaceableDeferrals{
		expiry:       unplaceableDeferralExpiry(window),
		held:         make(map[uint64]time.Time, unplaceableDeferralCap),
		unread:       make(map[uint64]time.Time),
		consumerHeld: make(map[uint64]time.Time),
		now:          time.Now,
	}
}

func (d *unplaceableDeferrals) take(seq uint64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.takeLocked(seq)
}

func (d *unplaceableDeferrals) holdForConsumer(seq uint64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.takeLocked(seq) {
		return false
	}
	d.consumerHeld[seq] = d.now().Add(d.expiry)
	return true
}

func (d *unplaceableDeferrals) takeLocked(seq uint64) bool {
	now := d.now()
	d.sweepLocked(now)
	if _, ok := d.held[seq]; !ok && len(d.held) >= unplaceableDeferralCap {
		return false
	}
	d.held[seq] = now.Add(d.expiry)
	return true
}

func (d *unplaceableDeferrals) release(seq uint64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.held, seq)
	expiry, marked := d.consumerHeld[seq]
	return marked && d.now().Before(expiry)
}

func (d *unplaceableDeferrals) consumerHoldsWaiting(since time.Time, hold time.Duration) []uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	var waiting []uint64
	for seq, slotExpiry := range d.held {
		markExpiry, marked := d.consumerHeld[seq]
		if !marked || !now.Before(markExpiry) {
			continue
		}
		taken := slotExpiry.Add(-d.expiry)
		if !taken.Before(since) && now.Before(taken.Add(hold)) {
			waiting = append(waiting, seq)
		}
	}
	return waiting
}

func (d *unplaceableDeferrals) firstUnread(seq uint64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	d.sweepLocked(now)
	_, marked := d.unread[seq]
	d.unread[seq] = now.Add(d.expiry)
	return !marked
}

func (d *unplaceableDeferrals) size() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sweepLocked(d.now())
	return len(d.held)
}

func (d *unplaceableDeferrals) sweepLocked(now time.Time) {
	for _, entries := range []map[uint64]time.Time{d.held, d.unread, d.consumerHeld} {
		for seq, expiry := range entries {
			if !now.Before(expiry) {
				delete(entries, seq)
			}
		}
	}
}

func (cfg listenerDeliveryHandlerConfig) agentWait() time.Duration {
	return max(cfg.unplaceableRetryWindow, 0)
}

func noRecordAgentDelivery(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, attempt dedupe.Attempt) {
	if metadata := message.metadata; metadata != nil && metadata.NumDelivered == 1 && cfg.agentWait() > 0 {
		if cfg.deferredUnplaceable.take(metadata.Sequence.Stream) {
			sendAgentMessageBack(cfg, message, item, sessionID, attempt)
			return
		}
		cfg.logger.DeliveryLog(slog.LevelWarn, agentWaitUnheldLine, sessionID, item.Topic, item.EventID, "deferral_cap",
			slog.String("reason", "deferral_cap"), slog.Int("cap", unplaceableDeferralCap))
	}
	decideNoRecordAgentMessage(cfg, message, item, sessionID, attempt)
}

const agentWaitUnheldLine = "listener could not hold a message for the agent wait"

func decideNoRecordAgentMessage(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, attempt dedupe.Attempt) {
	if envoyReceipt(item) {
		acknowledgeConsumerCopy(cfg, message, item, sessionID, nil, attempt)
		return
	}
	if metadata := message.metadata; metadata != nil && readsSessionConsumers(cfg) {
		took, err := consumerTookCopy(cfg, sessionID, metadata.Sequence.Stream)
		if err != nil {
			cfg.logger.DeliveryLog(slog.LevelWarn, "listener could not read how far the session's consumer has read, so it decides the message as one the consumer did not take",
				sessionID, item.Topic, item.EventID, "consumer_unread", slog.String("error", err.Error()))
		}
		if took {
			acknowledgeConsumerCopy(cfg, message, item, sessionID, nil, attempt)
			return
		}
	}
	offered, read := offerAgentDeliveryToLegion(cfg, message, item, sessionID, attempt)
	if offered {
		return
	}
	reportNoRecordWake(cfg, message, item, sessionID, read, attempt)
}

func reportNoRecordWake(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, read legionEntryRead, attempt dedupe.Attempt) {
	if cfg.edge != nil {
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    sessionID,
			attempt:      attempt,
			metricStatus: "wake_left_to_shared",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelInfo, "edge listener left the agent wake to the shared listeners", sessionID, item.Topic, item.EventID, "wake_left_to_shared")
			},
			settle: settleRecord,
		})
		message.finalize(false)
		return
	}
	project := agentWakeProject(context.Background(), cfg.clk(), cfg.handoff, sessionID, read)
	project.count(cfg.wakesWithoutProject, wakeKindAgent)
	err := storeAgentWake(cfg.clk(), cfg.client, cfg.logger, sessionID, bus.MsgIDKey(item), project)
	if err == nil {
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    sessionID,
			attempt:      attempt,
			metricStatus: "wake_reported",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelInfo, "listener agent wake reported", sessionID, item.Topic, item.EventID, "wake_reported")
			},
			settle: settleRecord,
		})
		message.finalize(false)
		return
	}
	if metadata := message.metadata; metadata != nil && metadata.NumDelivered < consumerMaxDeliver {
		cfg.deferredUnplaceable.take(metadata.Sequence.Stream)
		sendAgentMessageBack(cfg, message, item, sessionID, attempt)
		return
	}
	cfg.logger.DeliveryLog(slog.LevelWarn, "listener agent wake not stored", sessionID, item.Topic, item.EventID, "wake_not_stored",
		slog.String("error", err.Error()))
	cfg.ledger.Keep(attempt)
	message.finalize(false)
}

func unreadAgentDelivery(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, readErr error, attempt dedupe.Attempt) {
	metadata := message.metadata
	if metadata == nil || cfg.deferredUnplaceable.firstUnread(metadata.Sequence.Stream) {
		cfg.logger.DeliveryLog(slog.LevelWarn, "listener agent record unread", sessionID, item.Topic, item.EventID, "record_unread",
			slog.String("error", readErr.Error()))
	}
	if metadata == nil || metadata.NumDelivered >= consumerMaxDeliver {
		decideNoRecordAgentMessage(cfg, message, item, sessionID, attempt)
		return
	}
	cfg.deferredUnplaceable.take(metadata.Sequence.Stream)
	sendAgentMessageBack(cfg, message, item, sessionID, attempt)
}

func sendAgentMessageBack(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, attempt dedupe.Attempt) {
	clearLedgerAttempt(cfg, item, attempt)
	cfg.messagesNAKed.Inc()
	message.retryAfter(cfg.agentWait())
}
