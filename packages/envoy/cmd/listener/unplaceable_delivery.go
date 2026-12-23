package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
)

const unplaceableDeferralCap = consumerMaxAckPending / 4

const defaultUnplaceableRetryWindow = 60 * time.Second

func unplaceableDeferralExpiry(window time.Duration) time.Duration {
	return max(window, 0) + 2*listenerConsumerAckWait()
}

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

func noRecordAgentDelivery(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string) {
	if metadata := message.metadata; metadata != nil && metadata.NumDelivered == 1 && cfg.agentWait() > 0 {
		if cfg.deferredUnplaceable.take(metadata.Sequence.Stream) {
			sendAgentMessageBack(cfg, message, item, sessionID)
			return
		}
		cfg.logger.DeliveryLog(slog.LevelWarn, agentWaitUnheldLine, sessionID, item.Topic, item.EventID, "deferral_cap",
			slog.String("reason", "deferral_cap"), slog.Int("cap", unplaceableDeferralCap))
	}
	decideNoRecordAgentMessage(cfg, message, item, sessionID)
}

const agentWaitUnheldLine = "listener could not hold a message for the agent wait"

func decideNoRecordAgentMessage(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string) {
	if envoyReceipt(item) {
		acknowledgeConsumerCopy(cfg, message, item, sessionID, nil)
		return
	}
	if metadata := message.metadata; metadata != nil && readsSessionConsumers(cfg) {
		took, err := consumerTookCopy(cfg, sessionID, metadata.Sequence.Stream)
		if err != nil {
			cfg.logger.DeliveryLog(slog.LevelWarn, "listener could not read how far the session's consumer has read, so it decides the message as one the consumer did not take",
				sessionID, item.Topic, item.EventID, "consumer_unread", slog.String("error", err.Error()))
		}
		if took {
			acknowledgeConsumerCopy(cfg, message, item, sessionID, nil)
			return
		}
	}
	if cfg.edge != nil {
		decideStoppedAgentMessage(cfg, message, item, sessionID)
		return
	}
	heard, err := probeRelaySubject(context.Background(), cfg.clk(), cfg.client, cfg.probeRequest, sessionID)
	switch verdict := judgeSession(sessionReading{heard: heard}); {
	case verdict.runs():
		heldForRunningSession(cfg, message, item, sessionID)
	case verdict == sessionUnread:
		cfg.logger.DeliveryLog(slog.LevelWarn, "listener could not probe the session's relay subject",
			sessionID, item.Topic, item.EventID, "probe_unread", slog.String("error", err.Error()))
		if !waitsAgain(cfg, message, item, sessionID) {
			decideStoppedAgentMessage(cfg, message, item, sessionID)
		}
	default:
		decideStoppedAgentMessage(cfg, message, item, sessionID)
	}
}

// decideStoppedAgentMessage decides a message for a stopped session with no record: it offers the
// message to the session's Legion daemon (offerAgentDeliveryToLegion), and reports the session's
// wake where no daemon took it (reportNoRecordWake).
func decideStoppedAgentMessage(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string) {
	offered, read := offerAgentDeliveryToLegion(cfg, message, item, sessionID)
	if offered {
		return
	}
	reportNoRecordWake(cfg, message, item, sessionID, read)
}

// heldForRunningSession keeps a message for a session with no record whose plugin answers the
// probe of its relay subject: the session runs, so the message is neither handed off nor woken
// for, and its consumer, the one its next registration starts among them, delivers it. It waits
// again where it can (waitsAgain), so a session that stops answering meanwhile is decided again at
// its next delivery. Otherwise, since a running session is owed nothing to decide at once, it is
// acknowledged as a skip, as a copy of a session with a record is.
func heldForRunningSession(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string) {
	if waitsAgain(cfg, message, item, sessionID) {
		return
	}
	applyDeliveryOutcome(cfg, item, deliveryOutcome{sessionID: sessionID, metricStatus: "skipped", clearAttempt: true})
	message.finalize(false)
}

// waitsAgain sends a message for a session with no record back for another agent wait where it
// can: below the stream's last delivery (consumerMaxDeliver), with a wait to take, and with a slot
// of the deferral cap (unplaceableDeferralCap). It reports whether the message waits. One the cap
// leaves no slot writes the cap's WARN (agentWaitUnheldLine) once.
func waitsAgain(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string) bool {
	metadata := message.metadata
	if metadata == nil || metadata.NumDelivered >= consumerMaxDeliver || cfg.agentWait() <= 0 {
		return false
	}
	if cfg.deferredUnplaceable.take(metadata.Sequence.Stream) {
		sendAgentMessageBack(cfg, message, item, sessionID)
		return true
	}
	// A first delivery comes here only after noRecordAgentDelivery found the cap full and wrote
	// its WARN.
	if metadata.NumDelivered > 1 {
		cfg.logger.DeliveryLog(slog.LevelWarn, agentWaitUnheldLine, sessionID, item.Topic, item.EventID, "deferral_cap",
			slog.String("reason", "deferral_cap"), slog.Int("cap", unplaceableDeferralCap))
	}
	return false
}

func reportNoRecordWake(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, read legionEntryRead) {
	if cfg.edge != nil {
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    sessionID,
			metricStatus: "wake_left_to_shared",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelInfo, "edge listener left the agent wake to the shared listeners", sessionID, item.Topic, item.EventID, "wake_left_to_shared")
			},
		})
		message.finalize(false)
		return
	}
	project := agentWakeProject(context.Background(), cfg.clk(), cfg.handoff, sessionID, read)
	project.count(cfg.wakesWithoutProject, wakeKindAgent)
	err := storeAgentWake(cfg.clk(), cfg.client, cfg.logger, sessionID, item.DedupeKey, project)
	if err == nil {
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    sessionID,
			metricStatus: "wake_reported",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelInfo, "listener agent wake reported", sessionID, item.Topic, item.EventID, "wake_reported")
			},
		})
		message.finalize(false)
		return
	}
	if metadata := message.metadata; metadata != nil && metadata.NumDelivered < consumerMaxDeliver {
		cfg.deferredUnplaceable.take(metadata.Sequence.Stream)
		sendAgentMessageBack(cfg, message, item, sessionID)
		return
	}
	cfg.logger.DeliveryLog(slog.LevelWarn, "listener agent wake not stored", sessionID, item.Topic, item.EventID, "wake_not_stored",
		slog.String("error", err.Error()))
	message.finalize(false)
}

func unreadAgentDelivery(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, readErr error) {
	metadata := message.metadata
	if metadata == nil || cfg.deferredUnplaceable.firstUnread(metadata.Sequence.Stream) {
		cfg.logger.DeliveryLog(slog.LevelWarn, "listener agent record unread", sessionID, item.Topic, item.EventID, "record_unread",
			slog.String("error", readErr.Error()))
	}
	if metadata == nil || metadata.NumDelivered >= consumerMaxDeliver {
		decideNoRecordAgentMessage(cfg, message, item, sessionID)
		return
	}
	cfg.deferredUnplaceable.take(metadata.Sequence.Stream)
	sendAgentMessageBack(cfg, message, item, sessionID)
}

func sendAgentMessageBack(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string) {
	cfg.attemptCache.Clear(bus.MsgIDKey(item), sessionID)
	cfg.messagesNAKed.Inc()
	message.finalizeAfter(cfg.agentWait())
}
