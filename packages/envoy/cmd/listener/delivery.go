package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

const roleForwardDedupePrefix = contracts.RoleForwardDedupePrefix

const roleForwardTimeout = 2 * time.Second

func roleForwardBound() time.Duration {
	return storeRequestWaitOr(roleForwardTimeout)
}

var laneForwardTimeoutBuild string

var listenerLaneForwardTimeout = listenerBuildDuration("laneForwardTimeoutBuild", laneForwardTimeoutBuild, roleForwardBound())

const exceptionPublishFailedLine = "listener exception publish failed"

const listenerDurableOutcomesMetric = "envoy_listener_durable_outcomes_total"

const exceptionPublishInProcessLine = "listener exception publish in process"

const ledgerUnavailableLine = "delivery ledger unavailable"

const lastDeliveryDecidesLine = "listener decides at the stream's last delivery a message another pod's attempt holds"

const durableRetryDelay = 30 * time.Second

func shouldNAKFanoutDelivery(sessionLive bool, err error) bool {
	return err != nil && sessionLive
}

type listenerDeliveryHandlerConfig struct {
	client                     *bus.Client
	edge                       *edgeGrant
	repositoryRenames          ghrename.Renames
	forwardRole                roleForwardStart
	roleForwards               *roleForwarder
	registry                   *store.Registry
	sessions                   *session.SessionRegistry
	followedWakes              *followedWakeMemo
	wakesWithoutProject        *metrics.Counter
	known                      *session.KnownSessions
	machineID                  string
	ledger                     dedupe.Ledger
	ledgerReconnected          func(ctx context.Context) bool
	logger                     *logging.Logger
	messagesReceived           *metrics.Counter
	messagesDelivered          *metrics.Counter
	messagesNAKed              *metrics.Counter
	fanoutUnresponsiveSkips    *metrics.Counter
	deliveryDuration           *metrics.Histogram
	roleKeptExpired            *metrics.Counter
	roleKeptExpiredUnaccounted *metrics.Counter
	roleDeadLetters            *metrics.Counter
	roleReceipts               *metrics.Counter
	roleKeptExpiryNotices      *metrics.Counter
	roleKeptUndecodable        *metrics.Counter
	handoversPending           *metrics.Counter
	outcomes                   *deliveryOutcomes
	roleKeptSweepWalked        *metrics.Counter
	roleKeptSweepPasses        *metrics.Counter
	roleKeptSweepHoldAge       *metrics.Gauge
	takeoverFaults             *takeoverFaultHooks
	takeoverTerm               termFence
	consumerGrant              *consumerGrantAnswer
	keepPublish                keptRolePublish
	publishDeadLetter          func(ctx context.Context, subject string, item contracts.Envelope, msgID string) error
	publishExpiryNotice        func(ctx context.Context, notice bus.KeptCopyExpiry) error
	unplaceableRetryWindow     time.Duration
	consumerHold               time.Duration
	deferredUnplaceable        *unplaceableDeferrals
	roleKeepDrains             *roleKeepGuards
	handoff                    *legionHandoff
	handoffGiveUpWindow        time.Duration
	handoffGiveUpClock         clock.Timeouts
	now                        func() time.Time
	clock                      clock.Clock
	keptScanMax                int
	keptDrainMax               int
}

func (cfg listenerDeliveryHandlerConfig) clk() clock.Clock {
	if cfg.clock == nil {
		return clock.Real()
	}
	return cfg.clock
}

func (cfg listenerDeliveryHandlerConfig) keptScanBound() int {
	if cfg.keptScanMax > 0 {
		return cfg.keptScanMax
	}
	return roleKeepScanMax
}

func (cfg listenerDeliveryHandlerConfig) keptDrainBound() int {
	if cfg.keptDrainMax > 0 {
		return cfg.keptDrainMax
	}
	return roleKeepDrainMax
}

func wireRoleForwarder(cfg listenerDeliveryHandlerConfig) listenerDeliveryHandlerConfig {
	cfg.roleForwards = newRoleForwarder(cfg)
	return cfg
}

func (cfg listenerDeliveryHandlerConfig) holdsConsumerGrant(ctx context.Context) (bool, error) {
	if cfg.consumerGrant == nil {
		panic("listener configuration without its consumer-grant answer (consumerGrant)")
	}
	return cfg.consumerGrant.holds(ctx)
}

type consumerGrantAnswer struct {
	answer  atomic.Pointer[func(context.Context) (bool, error)]
	refused atomic.Pointer[func() bool]
}

func (a *consumerGrantAnswer) set(holds func(context.Context) (bool, error)) { a.answer.Store(&holds) }

func (a *consumerGrantAnswer) setRefused(refused func() bool) { a.refused.Store(&refused) }

func (a *consumerGrantAnswer) holds(ctx context.Context) (bool, error) {
	holds := a.answer.Load()
	if holds == nil {
		panic("listener consumer-grant answer asked before main.go set it (consumerGrantAnswer.set)")
	}
	return (*holds)(ctx)
}

func (a *consumerGrantAnswer) knownRefused() bool {
	refused := a.refused.Load()
	return refused != nil && (*refused)()
}

type deliveryMode uint8

const (
	coreDelivery deliveryMode = iota
	durableDelivery
)

type deliveryMessage struct {
	data            []byte
	mode            deliveryMode
	msg             *nats.Msg
	ctx             context.Context
	metadata        *nats.MsgMetadata
	heldForConsumer bool
	consumerCopy    bool
}

func (message deliveryMessage) cancelled() bool {
	return message.ctx != nil && message.ctx.Err() != nil
}

func (message deliveryMessage) storedSeq() uint64 {
	if message.metadata == nil {
		return 0
	}
	return message.metadata.Sequence.Stream
}

func (message deliveryMessage) onAgentSubject() bool {
	return message.mode == durableDelivery && strings.HasPrefix(message.msg.Subject, contracts.AgentTopicPrefix)
}

func (message deliveryMessage) lastDelivery() bool {
	return message.metadata != nil && message.metadata.NumDelivered >= consumerMaxDeliver
}

func (message deliveryMessage) finalize(retry bool) {
	if retry {
		message.retryAfter(durableRetryDelay)
		return
	}
	if message.mode != durableDelivery {
		return
	}
	_ = message.msg.Ack()
}

func (message deliveryMessage) retryAfter(delay time.Duration) {
	if message.mode != durableDelivery {
		return
	}
	if message.cancelled() {
		delay = cancelledRetryDelay(message.ctx)
	}
	_ = message.msg.NakWithDelay(delay)
}

func (message deliveryMessage) finish(cfg listenerDeliveryHandlerConfig, retryIn time.Duration) {
	if retryIn > 0 {
		cfg.messagesNAKed.Inc()
		message.retryAfter(retryIn)
	} else {
		message.finalize(false)
	}
}

type durableHandler func(ctx context.Context, msg *nats.Msg)

func jetStreamDeliveryHandler(cfg listenerDeliveryHandlerConfig) durableHandler {
	handler := listenerDeliveryHandler(cfg)
	return func(ctx context.Context, msg *nats.Msg) {
		if isLegionHandoffSubject(msg.Subject) {
			_ = msg.Ack()
			return
		}
		message := deliveryMessage{data: msg.Data, mode: durableDelivery, msg: msg, ctx: ctx}
		if metadata, err := msg.Metadata(); err == nil {
			message.metadata = metadata
			message.heldForConsumer = cfg.deferredUnplaceable.release(metadata.Sequence.Stream)
		}
		verdict, skipped := durableNeedsDelivery(cfg, msg.Subject, message.storedSeq(), message.heldForConsumer)
		switch verdict {
		case durableAcknowledge:
			for range skipped {
				cfg.messagesDelivered.Inc([2]string{"delivery_status", "skipped"})
			}
			_ = msg.Ack()
			return
		case durableHoldForConsumer:
			message.consumerCopy = true
		}
		handler(message)
	}
}

func coreNATSDeliveryHandler(cfg listenerDeliveryHandlerConfig) nats.MsgHandler {
	handler := listenerDeliveryHandler(cfg)
	return func(msg *nats.Msg) {
		handler(deliveryMessage{data: msg.Data, mode: coreDelivery})
	}
}

func clearLedgerAttempt(cfg listenerDeliveryHandlerConfig, item contracts.Envelope, attempt dedupe.Attempt) {
	if err := cfg.ledger.Clear(attempt); err != nil {
		cfg.logger.Warn(ledgerUnavailableLine, slog.String("operation", "clear"), slog.String("topic", item.Topic), slog.String("event_id", item.EventID), slog.String("error", err.Error()))
	}
}

func recordLedgerAttempt(cfg listenerDeliveryHandlerConfig, item contracts.Envelope, sessionID string, attempt dedupe.Attempt) {
	if err := cfg.ledger.Record(attempt); err != nil {
		cfg.logger.Warn(ledgerUnavailableLine, slog.String("operation", "record"), slog.String("session_id", sessionID),
			slog.String("event_id", item.EventID), slog.String("dedupe_key", item.DedupeKey), slog.String("error", err.Error()))
	}
}

func ledgerAttempt(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string) (attempt dedupe.Attempt, deliver bool, retryIn time.Duration) {
	return askLedger(cfg, message, item, sessionID, false)
}

func reportLedgerAttempt(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string) (attempt dedupe.Attempt, deliver bool, retryIn time.Duration) {
	return askLedger(cfg, message, item, sessionID, message.lastDelivery())
}

func askLedger(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, decideAtLast bool) (attempt dedupe.Attempt, deliver bool, retryIn time.Duration) {
	durable := message.mode == durableDelivery
	key := bus.MsgIDKey(item).String()
	attempt, err := cfg.ledger.Attempt(key, sessionID)
	if err != nil && durable && cfg.ledgerReconnected != nil {
		ctx := message.ctx
		if ctx == nil {
			ctx = context.Background()
		}
		if cfg.ledgerReconnected(ctx) {
			first := err
			if attempt, err = cfg.ledger.Attempt(key, sessionID); err == nil {
				cfg.logger.Info("delivery ledger answered once its connection was back", slog.String("session_id", sessionID), slog.String("event_id", item.EventID), slog.String("first_error", first.Error()))
			}
		}
	}
	if err != nil {
		retry := durable && !decideAtLast
		attrs := []slog.Attr{slog.String("operation", "attempt"), slog.String("session_id", sessionID), slog.String("topic", item.Topic), slog.String("event_id", item.EventID), slog.Bool("retry", retry)}
		if decideAtLast {
			attrs = append(attrs, slog.Bool("last_delivery", true))
		}
		cfg.logger.Warn(ledgerUnavailableLine, append(attrs, slog.String("error", err.Error()))...)
		if retry {
			return dedupe.Attempt{}, false, durableRetryDelay
		}
		return dedupe.Attempt{}, true, 0
	}
	if attempt.Verdict == dedupe.Proceed {
		return attempt, true, 0
	}
	if attempt.Verdict == dedupe.Deferred && decideAtLast {
		cfg.logger.DeliveryLog(slog.LevelWarn, lastDeliveryDecidesLine, sessionID, item.Topic, item.EventID, "last_delivery",
			slog.String("dedupe_key", item.DedupeKey), slog.String("ledger", attempt.Verdict.String()))
		return dedupe.Attempt{}, true, 0
	}
	metricStatus, line, status := "dedupe", "listener dedupe skip", "dedupe"
	switch attempt.Verdict {
	case dedupe.InFlight:
		line, status = "listener attempt-dedupe skip", "skipped"
	case dedupe.Deferred:
		metricStatus, line, status = "deferred", "listener delivery deferred to another pod's attempt", "deferred"
		if durable {
			retryIn = attempt.RetryIn
		}
	}
	if strings.HasPrefix(item.Topic, contracts.RoleTopicPrefix) && !message.onAgentSubject() {
		line = "listener role dedupe skip"
	}
	applyDeliveryOutcome(cfg, item, deliveryOutcome{
		sessionID:    sessionID,
		metricStatus: metricStatus,
		log: func(logger *logging.Logger) {
			logger.DeliveryLog(slog.LevelInfo, line, sessionID, item.Topic, item.EventID, status, slog.String("dedupe_key", item.DedupeKey), slog.String("ledger", attempt.Verdict.String()))
		},
	})
	return attempt, false, retryIn
}

func listenerDeliveryHandler(cfg listenerDeliveryHandlerConfig) func(deliveryMessage) {
	if cfg.deferredUnplaceable == nil {
		panic("listener delivery handler built without its deferral set (deferredUnplaceable)")
	}
	if cfg.roleKeepDrains == nil {
		panic("listener delivery handler built without its kept-lane drain guards (roleKeepDrains)")
	}
	if cfg.followedWakes == nil {
		panic("listener delivery handler built without its followed-topic wake memo (followedWakes)")
	}
	return func(message deliveryMessage) {
		var item contracts.Envelope
		if err := decodeStoredEnvelope(message.data, &item); err != nil {
			cfg.logger.Error("listener decode failed", slog.String("error", err.Error()))
			message.finalize(false)
			return
		}
		if message.consumerCopy {
			decideConsumerCopy(cfg, message, item, agentSubjectSession(message.msg.Subject), nil)
			return
		}
		cfg.messagesReceived.Inc([2]string{"source", item.Source}, [2]string{"topic_prefix", metrics.TopicPrefix(item.Topic)})
		cfg.logger.Info("listener received", slog.String("source", item.Source), slog.String("source_session", item.SourceSession), slog.String("topic", item.Topic), slog.String("event_id", item.EventID), slog.String("payload_summary", item.PayloadSummary))
		if message.onAgentSubject() && item.Topic != message.msg.Subject {
			agentSubjectDelivery(cfg, message, item, agentSubjectSession(message.msg.Subject))
			return
		}
		switch {
		case strings.HasPrefix(item.Topic, contracts.RoleTopicPrefix):
			roleTopicDelivery(cfg, message, item)
		case strings.HasPrefix(item.Topic, contracts.AgentTopicPrefix):
			agentSubjectDelivery(cfg, message, item, agentSubjectSession(item.Topic))
		default:
			fanoutDelivery(cfg, message, item)
		}
	}
}

type roleLaneClaims struct {
	claims roles.ClaimStore
	clock  clock.Timeouts
}

func (c roleLaneClaims) RoleClaim(ctx context.Context, role string) (store.RoleClaim, error) {
	readCtx, cancel := clock.WithShownTimeout(c.clock, ctx, listenerClaimReadTimeout)
	defer cancel()
	return c.claims.RoleClaim(readCtx, role)
}

func resolveCoreRoleHolder(cfg listenerDeliveryHandlerConfig, item contracts.Envelope, role string) (string, uint64, session.SessionEntry, bool) {
	resolved, err := roles.ResolveHolder(context.Background(), roleLaneClaims{cfg.registry, cfg.clk()}, roleHolderSessions{cfg.sessions, cfg.clk()}, role)
	sessionID := resolved.Holder
	var failure *roles.ReadError
	if err != nil && !errors.As(err, &failure) {
		failure = &roles.ReadError{Step: roles.ClaimRead, Err: err}
	}
	if err == nil {
		if resolved.State == roles.Live {
			return sessionID, resolved.HolderEpoch, resolved.Entry, true
		}
		if reason, keepable := roleKeptReason(resolved); keepable && keepRoleLaneMessage(cfg, role, item, reason, sessionID) {
			return "", 0, session.SessionEntry{}, false
		}
		if resolved.State == roles.Unclaimed {
			applyDeliveryOutcome(cfg, item, deliveryOutcome{
				metricStatus: "skipped",
				log: func(logger *logging.Logger) {
					logger.DeliveryLog(slog.LevelWarn, "listener role has no holder", "", item.Topic, item.EventID, "skipped")
				},
				exceptionReason: "no_holder",
			})
			return "", 0, session.SessionEntry{}, false
		}
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    sessionID,
			metricStatus: "failed",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelWarn, "listener role holder is not live", sessionID, item.Topic, item.EventID, "failed")
			},
			exceptionReason: "delivery_failed",
		})
		return "", 0, session.SessionEntry{}, false
	}
	switch failure.Step {
	case roles.ClaimRead:
		if keepRoleLaneMessage(cfg, role, item, roleClaimUnread, "") {
			cfg.logger.Warn("listener role holder lookup failed, so the message was kept until a claim read answers",
				slog.String("role", role),
				slog.String("event_id", item.EventID),
				slog.String("error", failure.Err.Error()))
			return "", 0, session.SessionEntry{}, false
		}
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			metricStatus: "failed",
			log: func(logger *logging.Logger) {
				logger.Error("listener role holder lookup failed", slog.String("role", role), slog.String("error", failure.Err.Error()))
			},
			exceptionReason: "delivery_failed",
		})
	case roles.SessionRead:
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    sessionID,
			metricStatus: "failed",
			log: func(logger *logging.Logger) {
				logger.Error("listener role holder session lookup failed", slog.String("role", role), slog.String("session_id", sessionID), slog.String("error", failure.Err.Error()))
			},
			exceptionReason: "delivery_failed",
		})
	}
	return "", 0, session.SessionEntry{}, false
}

func roleTopicDelivery(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope) {
	if strings.HasPrefix(item.DedupeKey, roleForwardDedupePrefix) {
		message.finalize(false)
		return
	}
	if lane, ok := strings.CutPrefix(item.Topic, contracts.RoleTopicPrefix); ok {
		cfg.registry.ReadRole(lane, roles.Valid)
	}
	if forward, ok := resolveRoleForward(cfg, message, item); ok {
		cfg.roleForwards.enqueue(forward)
	}
	message.finalize(false)
}

func resolveRoleForward(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope) (roleForward, bool) {
	lane := strings.TrimPrefix(item.Topic, contracts.RoleTopicPrefix)
	if err := roleLaneProjectError(lane); err != nil {
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			metricStatus: "skipped",
			log: func(logger *logging.Logger) {
				logger.Warn("listener role lane refused a role named under a project it does not work for; no holder is sent it",
					slog.String("topic", item.Topic), slog.String("event_id", item.EventID), slog.String("error", err.Error()))
			},
			exceptionReason: "no_holder",
		})
		return roleForward{}, false
	}
	role, _ := roleOfLaneTopic(item.Topic)
	resolvedAt := cfg.now()
	sessionID, holderEpoch, holder, ok := resolveCoreRoleHolder(cfg, item, role)
	if !ok {
		return roleForward{}, false
	}
	verdict := beforeForward(item, sessionID, holder, nil)
	if verdict.kind == forwardEcho {
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    sessionID,
			metricStatus: "skipped",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelInfo, "listener skip role echo", sessionID, item.Topic, item.EventID, "skipped")
			},
		})
		return roleForward{}, false
	}
	attempt, deliver, _ := ledgerAttempt(cfg, message, item, sessionID)
	if !deliver {
		return roleForward{}, false
	}
	if verdict.kind != forwardAllowed {
		outcome := refusedRoleForwardOutcome(verdict, item, sessionID, roleLaneRefusalLines, slog.LevelWarn)
		outcome.attempt, outcome.settle = attempt, settleClear
		applyDeliveryOutcome(cfg, item, outcome)
		return roleForward{}, false
	}
	return roleForward{item: item, sessionID: sessionID, holderEpoch: holderEpoch, attempt: attempt, resolvedAt: resolvedAt}, true
}

func roleLaneProjectError(lane string) error {
	_, err := contracts.RoleClaimOf(lane)
	return err
}

type roleForwardRefusalLines struct {
	echo             string
	repeat           string
	modeUnreadable   string
	modeUnadvertised string
}

var roleLaneRefusalLines = roleForwardRefusalLines{
	echo:             "listener skip role echo",
	repeat:           "listener role dedupe skip",
	modeUnreadable:   "listener role delivery mode cannot be read unambiguously",
	modeUnadvertised: "listener role holder does not advertise delivery mode",
}

func refusedRoleForwardOutcome(verdict forwardVerdict, item contracts.Envelope, sessionID string, lines roleForwardRefusalLines, failedLevel slog.Level, extra ...slog.Attr) deliveryOutcome {
	outcome := deliveryOutcome{sessionID: sessionID}
	line, level, attrs := "", failedLevel, extra
	switch verdict.kind {
	case forwardEcho:
		line, level, outcome.metricStatus = lines.echo, slog.LevelInfo, "skipped"
	case forwardRepeat:
		line, level, outcome.metricStatus = lines.repeat, slog.LevelInfo, "dedupe"
		attrs = append(attrs, slog.String("dedupe_key", item.DedupeKey))
	case forwardModeUnreadable:
		line, outcome.metricStatus, outcome.exceptionReason = lines.modeUnreadable, "failed", "delivery_failed"
	case forwardModeUnadvertised:
		line, outcome.metricStatus, outcome.exceptionReason = lines.modeUnadvertised, "failed", "delivery_failed"
		attrs = append(attrs, slog.String("mode", verdict.mode))
	}
	status := outcome.metricStatus
	outcome.log = func(logger *logging.Logger) {
		logger.DeliveryLog(level, line, sessionID, item.Topic, item.EventID, status, attrs...)
	}
	return outcome
}

func finishRoleForward(cfg listenerDeliveryHandlerConfig, forward roleForward, err error, attrs ...slog.Attr) {
	item, sessionID := forward.item, forward.sessionID
	switch {
	case err == nil:
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    sessionID,
			attempt:      forward.attempt,
			metricStatus: "delivered",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelInfo, "listener role forwarded", sessionID, item.Topic, item.EventID, "delivered", attrs...)
			},
			settle: settleRecord,
		})
	default:
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    sessionID,
			attempt:      forward.attempt,
			metricStatus: "failed",
			log: func(logger *logging.Logger) {
				failed := append(attrs, slog.String("error", err.Error()))
				if errors.Is(err, bus.ErrWindowEndedBeforePublish) {
					failed = append(failed, slog.Bool("window_ended_before_publish", true))
				}
				logger.DeliveryLog(slog.LevelError, "listener role forward failed", sessionID, item.Topic, item.EventID, "failed", failed...)
			},
			exceptionReason: "delivery_failed",
			settle:          settleClear,
		})
	}
}

const deliverySessionReadTimeout = 2 * time.Second

func deliverySessionReadBound() time.Duration {
	return storeRequestWaitOr(deliverySessionReadTimeout)
}

func agentSubjectDelivery(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string) {
	decideAgentMessage(cfg, message, item, sessionID, readAgentSession(cfg, item, sessionID))
}

type agentSessionRead struct {
	interest *store.Interest
	entry    session.SessionEntry
	err      error
}

func readAgentSession(cfg listenerDeliveryHandlerConfig, item contracts.Envelope, sessionID string) agentSessionRead {
	var read agentSessionRead
	if interest, err := cfg.registry.Get(context.Background(), sessionID); err == nil {
		read.interest = &interest
	}
	readBound := deliverySessionReadBound()
	read.entry, _, read.err = liveSessionEntry(context.Background(), cfg.clk(), cfg.sessions, sessionID, readBound, notGone, cfg.sessions.Refresh)
	if read.err != nil && !errors.Is(read.err, nats.ErrKeyNotFound) {
		cfg.logger.Warn("listener agent delivery could not read the session's record within its bound",
			slog.String("session_id", sessionID),
			slog.String("event_id", item.EventID),
			slog.Duration("bound", readBound),
			slog.String("error", read.err.Error()))
	}
	return read
}

// decideAgentMessage decides a message on sessionID's agent subject from read. The session's own
// consumer delivers every such message, relayed by the listener that owns the session, so this
// path delivers nothing: it acts on what session.HandleAgentMessage answers. A session another
// listener's row names is that listener's to decide, so this one acknowledges the message
// silently. A session whose record says its own consumer holds the copy has it held in the stream
// until that consumer takes it, and the copy's wake reported where it did not
// (decideConsumerCopy); a record that names no such consumer is acknowledged as a skip, since the
// consumer the session's next registration starts delivers the copy. A session with no record
// waits once and is then decided (noRecordAgentDelivery, decideNoRecordAgentMessage): a stopped
// Legion agent the Legion agent registry names, whose project answers, has the message handed to
// its daemon with no wake, and any other session gets one wake report. That holds also when the
// session's row names this listener, as a released Legion role's row does until the reaper stops
// or deletes it. A stopped row names no listener and leaves the decision to the record. A read of
// the record that did not answer sends the message back for the wait, and the stream's last
// delivery decides it as one with no record (unreadAgentDelivery).
//
// A message this listener answers for - a session with no record, or one whose record it could
// not read - asks the delivery ledger before it acts on it: a redelivery a lost ACK brings, or a
// copy another pod reads, is skipped rather than waited on, handed off or reported a second time,
// on this pod or the one that takes delivery over. The two routes this listener hands nothing to
// are settled before that ask and cost no ledger write at all: a session with a record, whose
// consumer's relay delivers the message, and a session another listener owns. A record of either
// would say this listener delivered a message it handed to nobody, and the relay, which asks the
// ledger for nothing, would be judged by it. The exception is a copy its session's consumer holds
// whose decision reports the session's wake - one held that the consumer did not take, or one
// that finds the hold's cap reached: it asks the ledger before that report as this path does here
// (decideConsumerCopy, reportConsumerCopyWake), and the hold and a copy the consumer took write
// nothing.
func decideAgentMessage(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, read agentSessionRead) {
	deliveryTimer := metrics.NewTimer()
	outcome := session.HandleAgentMessage(cfg.machineID, read.interest, read.err)
	switch outcome {
	case session.AgentOwnedElsewhere:
		cfg.logger.DeliveryLog(slog.LevelDebug, "listener agent session owned by another listener", sessionID, item.Topic, item.EventID, "owned_elsewhere")
		message.finalize(false)
		return
	case session.AgentHasRecord:
		// The session's own consumer holds this message, or the consumer its next registration
		// starts will. A copy that consumer holds (SessionEntry.ConsumerHoldsStored) is held in
		// the stream until it takes it, and reported where it did not (decideConsumerCopy); one
		// no consumer of the session holds is acknowledged, and the relay of the consumer the
		// session's next registration starts delivers it. Neither asks the ledger here: this path
		// handed the message to nobody.
		if read.entry.ConsumerHoldsStored(message.storedSeq()) {
			decideConsumerCopy(cfg, message, item, sessionID, &deliveryTimer)
			return
		}
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    sessionID,
			metricStatus: "skipped",
			duration:     &deliveryTimer,
		})
		message.finalize(false)
		return
	}
	attempt, deliver, retryIn := reportLedgerAttempt(cfg, message, item, sessionID)
	if !deliver {
		message.finish(cfg, retryIn)
		return
	}
	if message.cancelled() {
		cfg.logger.DeliveryLog(slog.LevelWarn, "listener agent delivery cancelled at shutdown", sessionID, item.Topic, item.EventID, "retry")
		sendAgentMessageBack(cfg, message, item, sessionID, attempt)
		return
	}
	if outcome == session.AgentNoRecord {
		noRecordAgentDelivery(cfg, message, item, sessionID, attempt)
		return
	}
	unreadAgentDelivery(cfg, message, item, sessionID, read.err, attempt)
}

func fanoutDelivery(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope) {
	items := cfg.registry.Match(cfg.machineID, item.Topic)
	if reportFollowedWakes(cfg, message, item, items) {
		cfg.messagesNAKed.Inc()
		message.finalize(true)
		return
	}
	if len(items) == 0 {
		cfg.logger.Info("listener no matching interests", slog.String("topic", item.Topic))
		message.finalize(false)
		return
	}
	mode, modeErr := payloadDeliveryMode(item.Payload)

	var retryIn time.Duration
	var deadDeliveries int
	for _, interest := range items {
		if skipLeftOutInterest(cfg.logger, interest, item.Topic) {
			continue
		}
		verdict, target, _ := judgeFollowedTopic(cfg.sessions, interest.SessionID, item, mode, modeErr)
		if verdict == followedTopicEcho {
			applyDeliveryOutcome(cfg, item, fanoutRefusalOutcome(interest.SessionID, item, verdict, mode, dedupe.Attempt{}, false))
			continue
		}
		if verdict == takeFollowedTopic || verdict == followedTopicModeNotAdvertised {
			if targetEntry, targetState := cfg.sessions.Lookup(interest.SessionID); targetState == session.Unresponsive {
				cfg.fanoutUnresponsiveSkips.Inc()
				applyDeliveryOutcome(cfg, item, deliveryOutcome{
					sessionID:    interest.SessionID,
					metricStatus: "unresponsive",
					log: func(logger *logging.Logger) {
						logger.DeliveryLog(slog.LevelInfo, "listener skip unresponsive session", interest.SessionID, item.Topic, item.EventID, "unresponsive", slog.Int64("last_seen", targetEntry.UpdatedAt))
					},
				})
				continue
			}
		}
		err := session.Resolve(item, interest.SessionID, target, message.storedSeq(), cfg.client.DeployedStreamCaptures(item.Topic))
		relayed := err == nil
		var attempt dedupe.Attempt
		if !relayed && verdict != takeFollowedTopic {
			var deliver bool
			var wait time.Duration
			if attempt, deliver, wait = reportLedgerAttempt(cfg, message, item, interest.SessionID); !deliver {
				retryIn = max(retryIn, wait)
				continue
			}
		}
		if verdict != takeFollowedTopic {
			keep := target != nil && !relayed
			applyDeliveryOutcome(cfg, item, fanoutRefusalOutcome(interest.SessionID, item, verdict, mode, attempt, keep))
			continue
		}
		deliveryTimer := metrics.NewTimer()
		if relayed {
			applyDeliveryOutcome(cfg, item, deliveryOutcome{
				sessionID:    interest.SessionID,
				metricStatus: "skipped",
				duration:     &deliveryTimer,
			})
			continue
		}
		retryable := shouldNAKFanoutDelivery(target != nil, err)
		if !retryable {
			deadDeliveries++
		}
		if applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    interest.SessionID,
			attempt:      attempt,
			metricStatus: "failed",
			duration:     &deliveryTimer,
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelError, "listener delivery failed", interest.SessionID, item.Topic, item.EventID, "failed", slog.String("error", err.Error()))
			},
			settle: settleClearIf(retryable),
			retry:  retryable,
		}) {
			retryIn = max(retryIn, durableRetryDelay)
		}
	}
	if deadDeliveries > 0 {
		cfg.logger.Info("listener skipped dead session deliveries", slog.String("topic", item.Topic), slog.Int("count", deadDeliveries))
	}
	message.finish(cfg, retryIn)
}
