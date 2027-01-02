package main

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/visible"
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
	wakeRetried  map[uint64]time.Time
	now          func() time.Time
}

func newUnplaceableDeferrals(window time.Duration) *unplaceableDeferrals {
	return &unplaceableDeferrals{
		expiry:       unplaceableDeferralExpiry(window),
		held:         make(map[uint64]time.Time, unplaceableDeferralCap),
		unread:       make(map[uint64]time.Time),
		consumerHeld: make(map[uint64]time.Time),
		wakeRetried:  make(map[uint64]time.Time),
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

func (d *unplaceableDeferrals) firstUnread(seq uint64) bool { return d.first(d.unread, seq) }

func (d *unplaceableDeferrals) firstWakeRetry(seq uint64) bool { return d.first(d.wakeRetried, seq) }

func (d *unplaceableDeferrals) first(marks map[uint64]time.Time, seq uint64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	d.sweepLocked(now)
	_, marked := marks[seq]
	marks[seq] = now.Add(d.expiry)
	return !marked
}

func (d *unplaceableDeferrals) size() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sweepLocked(d.now())
	return len(d.held)
}

func (d *unplaceableDeferrals) sweepLocked(now time.Time) {
	for _, entries := range []map[uint64]time.Time{d.held, d.unread, d.consumerHeld, d.wakeRetried} {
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

func (cfg listenerDeliveryHandlerConfig) noRecordWait(message deliveryMessage) time.Duration {
	if cfg.lastTry(message) {
		return 0
	}
	window := cfg.agentWait()
	if message.metadata.NumDelivered == 1 {
		return window
	}
	return min(window, window-cfg.now().Sub(message.metadata.Timestamp))
}

func noRecordAgentDelivery(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, attempt dedupe.Attempt) {
	if wait := cfg.noRecordWait(message); wait > 0 && sendBackHeld(cfg, message, item, sessionID, attempt, wait) {
		return
	}
	decideNoRecordAgentMessage(cfg, message, item, sessionID, attempt)
}

func sendBackHeld(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, attempt dedupe.Attempt, wait time.Duration) bool {
	if cfg.deferredUnplaceable.take(message.metadata.Sequence.Stream) {
		sendAgentMessageBackAfter(cfg, message, item, sessionID, attempt, wait)
		return true
	}
	cfg.logger.DeliveryLog(slog.LevelWarn, agentWaitUnheldLine, sessionID, item.Topic, item.EventID, "deferral_cap",
		slog.String("reason", "deferral_cap"), slog.Int("cap", unplaceableDeferralCap))
	return false
}

const agentWaitUnheldLine = "listener could not hold a message for the agent wait"

func decideNoRecordAgentMessage(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, attempt dedupe.Attempt) {
	if envoyReceipt(item) {
		acknowledgeConsumerCopy(cfg, message, item, sessionID, nil, attempt)
		return
	}
	if metadata := message.metadata; metadata != nil && readsSessionConsumers(cfg) {
		took, err := consumerTookCopy(cfg, sessionID, metadata.Sequence.Stream)
		if took {
			acknowledgeConsumerCopy(cfg, message, item, sessionID, nil, attempt)
			return
		}
		if err != nil {
			cfg.logger.DeliveryLog(slog.LevelWarn, consumerUnreadLine, sessionID, item.Topic, item.EventID, "consumer_unread",
				slog.String("error", err.Error()), slog.Uint64("delivered", metadata.NumDelivered))
			if sendBackBeforeLast(cfg, message, item, sessionID, attempt) {
				return
			}
		}
	}
	if cfg.edge != nil {
		decideStoppedAgentMessage(cfg, message, item, sessionID, attempt)
		return
	}
	if decidedOnNewPath(cfg, message, item, sessionID, session.SessionEntry{}, false, attempt) {
		return
	}
	heard, err := probeRelaySubject(context.Background(), cfg.clk(), cfg.client, cfg.probeRequest, sessionID)
	switch verdict := judgeSession(sessionReading{heard: heard}); {
	case verdict.runs():
		heldForRunningSession(cfg, message, item, sessionID, attempt)
	case verdict == sessionUnread:
		cfg.logger.DeliveryLog(slog.LevelWarn, "listener could not probe the session's relay subject",
			sessionID, item.Topic, item.EventID, "probe_unread", slog.String("error", err.Error()))
		if !waitsAgain(cfg, message, item, sessionID, attempt) {
			decideStoppedAgentMessage(cfg, message, item, sessionID, attempt)
		}
	default:
		decideStoppedAgentMessage(cfg, message, item, sessionID, attempt)
	}
}

func decidedOnNewPath(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, entry session.SessionEntry, registered bool, attempt dedupe.Attempt) bool {
	recipient := cfg.recipients.look(context.Background(), sessionID, entry, registered)
	if recipient.path == onNewPath {
		recipient = cfg.recipients.present(context.Background(), sessionID, recipient)
	}
	woken, agent := recipient.woken(sessionID, legionEntryRead{})
	switch {
	case recipient.path == onOldPath:
		return false
	case recipient.err != nil && !errors.Is(recipient.err, errRecipientAbsenceUnknown) && sendBackBeforeLast(cfg, message, item, sessionID, attempt):
		return true
	case recipient.runs:
		acknowledgeConsumerCopy(cfg, message, item, sessionID, nil, attempt)
	case registered:
		reportConsumerCopyWake(cfg, message, item, sessionID, woken)
	default:
		reportNoRecordWake(cfg, message, item, sessionID, woken, agent, attempt)
	}
	return true
}

func decideStoppedAgentMessage(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, attempt dedupe.Attempt) {
	scope, verdict := message.scope(sessionID), framePasses()
	asksLogin := scope.copied.Login != "" || errors.Is(scope.text.EventErr, frameprojects.ErrProtectedProjectsUnread)
	if cfg.private != nil || asksLogin || visible.HasPrivateName(scope.subject, scope.origin) {
		verdict = cfg.private.handOffVerdict(scope)
	}
	if verdict.action == frameGiveBack && !cfg.lastTry(message) && sendBackHeld(cfg, message, item, sessionID, attempt, cfg.agentWait()) {
		return
	}
	// The offer reads the registry too.
	if verdict.action != framePass || cfg.wakeStore().waitsForEntry(unreadWakeProject) && cfg.handoff.agentRegistry().entriesUnread(cfg.clk()) {
		reportNoRecordWake(cfg, message, item, sessionID, sessionID, legionEntryRead{}, attempt)
		return
	}
	offered, read := offerAgentDeliveryToLegion(cfg, message, item, sessionID, attempt)
	if offered {
		return
	}
	reportNoRecordWake(cfg, message, item, sessionID, sessionID, read, attempt)
}

func heldForRunningSession(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, attempt dedupe.Attempt) {
	if waitsAgain(cfg, message, item, sessionID, attempt) {
		return
	}
	applyDeliveryOutcome(cfg, item, deliveryOutcome{sessionID: sessionID, attempt: attempt, metricStatus: "skipped", settle: settleClear})
	message.finalize(false)
}

func waitsAgain(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, attempt dedupe.Attempt) bool {
	metadata := message.metadata
	if metadata == nil || metadata.NumDelivered >= consumerMaxDeliver || cfg.agentWait() <= 0 {
		return false
	}
	if cfg.deferredUnplaceable.take(metadata.Sequence.Stream) {
		sendAgentMessageBack(cfg, message, item, sessionID, attempt)
		return true
	}
	if metadata.NumDelivered > 1 {
		cfg.logger.DeliveryLog(slog.LevelWarn, agentWaitUnheldLine, sessionID, item.Topic, item.EventID, "deferral_cap",
			slog.String("reason", "deferral_cap"), slog.Int("cap", unplaceableDeferralCap))
	}
	return false
}

const consumerUnreadLine = "listener could not read how far the session's consumer has read"

func (message deliveryMessage) scope(reader string) copyScope {
	var header nats.Header
	if message.msg != nil {
		header = message.msg.Header
	}
	return checkedCopyScope(reader, bus.KeepOf(message.subject, header).Origin, message.frame)
}

func reportNoRecordWake(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID, woken string, read legionEntryRead, attempt dedupe.Attempt) {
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
	project := cfg.wakeStore().agentWakeProject(context.Background(), cfg.clk(), cfg.handoff, woken, read)
	if cfg.wakeStore().waitsForEntry(project) && cfg.holdForEntry(message) {
		logWakeRetry(cfg, message, item, sessionID, errWakeProjectUnread)
		sendAgentMessageBack(cfg, message, item, sessionID, attempt)
		return
	}
	project.count(cfg.wakesWithoutProject, wakeKindAgent)
	err := cfg.wakeStore().storeAgentWake(cfg.clk(), cfg.client, cfg.logger, woken, bus.MsgIDKey(item), project)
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
	if sendBackBeforeLast(cfg, message, item, sessionID, attempt) {
		logWakeRetry(cfg, message, item, sessionID, err)
		return
	}
	cfg.logger.DeliveryLog(slog.LevelWarn, "listener agent wake not stored", sessionID, item.Topic, item.EventID, "wake_not_stored",
		slog.String("error", err.Error()))
	cfg.ledger.Keep(attempt)
	message.answer(durableGiveUp, 0)
}

// wakeEntryDeliveries is at how many deliveries of a stored message its wake waits for the entry. The
// message's later tries are for a store that fails.
const wakeEntryDeliveries = 2

// holdForEntry tells whether message may wait for the entry of its wake's session, and takes the place that
// it then needs. A message sent back stays one of the durable's pending ones for its whole wait, and a
// durable full of them hands over no message of any project.
func (cfg listenerDeliveryHandlerConfig) holdForEntry(message deliveryMessage) bool {
	metadata := message.metadata
	return metadata != nil && metadata.NumDelivered <= wakeEntryDeliveries && cfg.deferredUnplaceable.take(metadata.Sequence.Stream)
}

const wakeRetriedLine = "listener sends a message back until its wake is stored"

// logWakeRetry writes one line for each message, however often it is sent back and for however many
// sessions. The line leaves out a topic that may be a private project's.
func logWakeRetry(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, err error) {
	if cfg.deferredUnplaceable.firstWakeRetry(message.metadata.Sequence.Stream) {
		cfg.logger.DeliveryLog(slog.LevelWarn, wakeRetriedLine, sessionID, cfg.wakeStore().shownTopic(wakeProject{}, item.Topic), item.EventID, "wake_retried",
			slog.String("error", err.Error()))
	}
}

func unreadAgentDelivery(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, readErr error, attempt dedupe.Attempt) {
	metadata := message.metadata
	if metadata == nil || cfg.deferredUnplaceable.firstUnread(metadata.Sequence.Stream) {
		cfg.logger.DeliveryLog(slog.LevelWarn, "listener agent record unread", sessionID, item.Topic, item.EventID, "record_unread",
			slog.String("error", readErr.Error()))
	}
	if !sendBackBeforeLast(cfg, message, item, sessionID, attempt) {
		decideNoRecordAgentMessage(cfg, message, item, sessionID, attempt)
	}
}

func sendBackBeforeLast(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, attempt dedupe.Attempt) bool {
	if cfg.lastTry(message) {
		return false
	}
	cfg.deferredUnplaceable.take(message.metadata.Sequence.Stream)
	sendAgentMessageBack(cfg, message, item, sessionID, attempt)
	return true
}

func sendAgentMessageBack(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, attempt dedupe.Attempt) {
	sendAgentMessageBackAfter(cfg, message, item, sessionID, attempt, cfg.agentWait())
}

func sendAgentMessageBackAfter(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, attempt dedupe.Attempt, wait time.Duration) {
	clearLedgerAttempt(cfg, item, attempt)
	cfg.messagesNAKed.Inc()
	message.retryAfter(wait)
}
