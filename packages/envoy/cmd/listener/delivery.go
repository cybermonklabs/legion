package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const roleForwardDedupePrefix = contracts.RoleForwardDedupePrefix

const roleForwardTimeout = 2 * time.Second

func roleForwardBound() time.Duration {
	return storeRequestWaitOr(roleForwardTimeout)
}

var laneForwardTimeoutBuild string

var listenerLaneForwardTimeout = listenerBuildDuration("laneForwardTimeoutBuild", laneForwardTimeoutBuild, roleForwardBound())

const (
	exceptionPublishFailedLine = "listener exception publish failed"
	keptExceptionPublishedLine = "listener exception published after it was kept"
	roleSubjectRefusedLine     = "listener ended a role message published on a subject that is malformed or holds a wildcard, which no copy of it can name as its origin"
	forgedTopicRefusedLine     = "listener refused a forged message: its topic or role mark names what the subject it is stored on does not, or cannot be read, or its envelope holds a doubled field"
)

const exceptionTries = 3

const listenerDurableOutcomesMetric = "envoy_listener_durable_outcomes_total"

const ledgerUnavailableLine = "delivery ledger unavailable"

const lastDeliveryDecidesLine = "listener decides at the stream's last delivery a message another pod's attempt holds"

func shouldNAKFanoutDelivery(sessionLive bool, err error) bool {
	return err != nil && sessionLive
}

type listenerDeliveryHandlerConfig struct {
	client                      *bus.Client
	probeRequest                coreRequest
	storedReader                storedReader
	laneRefused                 *metrics.Counter
	sourceRefused               *metrics.FixedCounter
	originCopiesTooLarge        *metrics.FixedCounter
	originsDropped              *metrics.FixedCounter
	mailList                    *mailList
	edge                        *edgeGrant
	private                     *privateProjects
	besideDispatch              bool
	repositoryRenames           ghrename.Renames
	forwardRole                 roleForwardStart
	roleForwards                *roleForwarder
	registry                    *store.Registry
	sessions                    *session.SessionRegistry
	followedWakes               *followedWakeMemo
	reports                     *reportKeeper
	undecided                   *undecidedMessages
	wakesWithoutProject         *metrics.Counter
	known                       *session.KnownSessions
	recipients                  *nativeRecipients
	machineID                   string
	ledger                      dedupe.Ledger
	ledgerReconnected           func(ctx context.Context) bool
	logger                      *logging.Logger
	messagesReceived            *metrics.Counter
	messagesDelivered           *metrics.Counter
	messagesNAKed               *metrics.Counter
	fanoutUnresponsiveSkips     *metrics.Counter
	deliveryDuration            *metrics.Histogram
	roleKeptExpired             *metrics.Counter
	roleKeptExpiredUnaccounted  *metrics.Counter
	roleDeadLetters             *metrics.Counter
	roleReceipts                *metrics.Counter
	roleKeptExpiryNotices       *metrics.Counter
	roleKeptUndecodable         *metrics.Counter
	handoversPending            *metrics.Counter
	outcomes                    *deliveryOutcomes
	roleKeptSweepWalked         *metrics.Counter
	roleKeptSweepPasses         *metrics.Counter
	roleKeptSweepRecordFailures *metrics.Counter
	roleKeptSweepStretchReads   *metrics.Counter
	roleKeptSweepFloorGaveUp    *metrics.Counter
	roleKeptGivenUpCapped       *metrics.Counter
	roleKeptNoticesUnavailable  *metrics.Counter
	keptGivenUp                 *keptGivenUpBudget
	roleKeptSweepHoldAge        *metrics.Gauge
	keptIndex                   *keptLaneIndex
	takeoverFaults              *takeoverFaultHooks
	takeoverTerm                termFence
	consumerGrant               *consumerGrantAnswer
	keepPublish                 keptRolePublish
	sides                       *roleSides
	roleLaneElsewhere           *metrics.Counter
	publishDeadLetter           func(ctx context.Context, subject string, item contracts.Envelope, msgID string) error
	publishExpiryNotice         func(ctx context.Context, notice bus.KeptCopyExpiry) error
	unplaceableRetryWindow      time.Duration
	wakeStore                   wakeStore
	consumerHold                time.Duration
	deferredUnplaceable         *unplaceableDeferrals
	roleKeepDrains              *roleKeepGuards
	privateProjects             func() (projects []string, readable bool)
	handoff                     *legionHandoff
	handoffGiveUpWindow         time.Duration
	handoffGiveUpClock          clock.Timeouts
	now                         func() time.Time
	clock                       clock.Clock
	keptScanMax                 int
	placeAge                    time.Duration
	keptDrainMax                int
	keptPassReadsMax            int
	keptReads                   *keptReadPacer
	keptFloorAge                time.Duration
	keptFloorBytes              uint64
	keptSearchMax               uint64
	keptWalkSlowRead            time.Duration
	sweeping                    bool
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

func (cfg listenerDeliveryHandlerConfig) keptPassReadBound() int {
	if cfg.keptPassReadsMax > 0 {
		return cfg.keptPassReadsMax
	}
	return roleKeepPassReads
}

func (cfg listenerDeliveryHandlerConfig) keptReadFloorAge() time.Duration {
	if cfg.keptFloorAge > 0 {
		return cfg.keptFloorAge
	}
	return keptCopySweepWarnAge(maxRoleKeepWindow)
}

func (cfg listenerDeliveryHandlerConfig) keptReadBytesBound() uint64 {
	if cfg.keptFloorBytes > 0 {
		return cfg.keptFloorBytes
	}
	return keptReadBytesMax
}

func (cfg listenerDeliveryHandlerConfig) keptSearchBound() uint64 {
	return cmp.Or(cfg.keptSearchMax, keptSearchReach)
}

// keptWalkSlowReadBound is the time past which one read ends the sweep's walk of the kept copies
// (walkKeptCopiesPaced): roleKeepSlowRead, unless keptWalkSlowRead is set, as by a test that holds a
// read of the walk on purpose.
func (cfg listenerDeliveryHandlerConfig) keptWalkSlowReadBound() time.Duration {
	return cmp.Or(cfg.keptWalkSlowRead, roleKeepSlowRead)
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

const durableRetryDelay = 30 * time.Second

type deliveryMessage struct {
	frame           copyrules.StoredFrame
	mode            deliveryMode
	subject         string
	msg             *nats.Msg
	durable         string
	ctx             context.Context
	metadata        *nats.MsgMetadata
	heldForConsumer bool
	consumerCopy    bool
}

type durableReplyKind uint8

const (
	durableAck durableReplyKind = iota
	durableNak
	durableProgress
	durableGiveUp
)

var durableOutcomes = [...]eventline.AckOutcome{durableAck: eventline.AckAck, durableNak: eventline.AckNak, durableGiveUp: eventline.AckGiveUp}

type durableReplyContextKey struct{}

var (
	durableAckBody      = []byte("+ACK")
	durableNakBody      = []byte("-NAK")
	durableProgressBody = []byte("+WPI")
)

func answerDurable(ctx context.Context, durable string, msg *nats.Msg, kind durableReplyKind, delay time.Duration) error {
	if ctx != nil {
		if term, ok := ctx.Value(durableReplyContextKey{}).(*receiveTerm); ok {
			return term.answer(msg, kind, delay)
		}
	}
	return publishDurableAnswer(nil, durable, msg, kind, delay)
}

func publishDurableAnswer(client *bus.Client, durable string, msg *nats.Msg, kind durableReplyKind, delay time.Duration) error {
	if err := sendDurableAnswer(client, msg, kind, delay); err != nil || kind == durableProgress {
		return err
	}
	metadata, _ := msg.Metadata()
	eventline.NewDurableAck(durable, msg.Subject, metadata, durableOutcomes[kind]).Write()
	return nil
}

func sendDurableAnswer(client *bus.Client, msg *nats.Msg, kind durableReplyKind, delay time.Duration) error {
	if client == nil {
		switch kind {
		case durableAck, durableGiveUp:
			return msg.Ack()
		case durableProgress:
			return msg.InProgress()
		default:
			return msg.NakWithDelay(delay)
		}
	}
	body := durableAckBody
	switch kind {
	case durableProgress:
		body = durableProgressBody
	case durableNak:
		body = durableNakBody
		if delay > 0 {
			var delayed [64]byte
			body = append(delayed[:0], `-NAK {"delay":`...)
			body = strconv.AppendInt(body, delay.Nanoseconds(), 10)
			body = append(body, '}')
		}
	}
	return client.Connection().Publish(msg.Reply, body)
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
	return message.mode == durableDelivery && strings.HasPrefix(message.subject, contracts.AgentTopicPrefix)
}

func (message deliveryMessage) finalize(retry bool) {
	if retry {
		message.retryAfter(durableRetryDelay)
		return
	}
	message.answer(durableAck, 0)
}

func (message deliveryMessage) answer(kind durableReplyKind, delay time.Duration) {
	if message.mode == durableDelivery {
		_ = answerDurable(message.ctx, message.durable, message.msg, kind, delay)
	}
}

func (message deliveryMessage) retryAfter(delay time.Duration) {
	switch {
	case message.cancelled():
		delay = cancelledRetryDelay(message.ctx)
	case message.metadata != nil && message.metadata.NumDelivered >= consumerMaxDeliver:
		delay = durableRetryDelay
	}
	message.answer(durableNak, delay)
}

func (message deliveryMessage) finish(cfg listenerDeliveryHandlerConfig, retryIn time.Duration) {
	if retryIn > 0 {
		cfg.messagesNAKed.Inc()
		message.retryAfter(retryIn)
	} else {
		message.finalize(false)
	}
}

func (cfg listenerDeliveryHandlerConfig) lastTry(message deliveryMessage) bool {
	metadata := message.metadata
	return metadata == nil || metadata.NumDelivered >= consumerMaxDeliver && !message.cancelled() && !cfg.undecided.youngTerm(cfg.now())
}

const lastTryFailedLine = "listener ended a message whose last try failed"

func (cfg listenerDeliveryHandlerConfig) retryFailed(message deliveryMessage, item contracts.Envelope) {
	if message.metadata != nil && cfg.lastTry(message) {
		cfg.logger.Warn(lastTryFailedLine, slog.String("topic", item.Topic), slog.String("event_id", item.EventID),
			slog.Uint64("stream_seq", message.storedSeq()), slog.Uint64("delivered", message.metadata.NumDelivered))
		message.answer(durableGiveUp, 0)
		return
	}
	cfg.messagesNAKed.Inc()
	message.finalize(true)
}

type durableHandler func(ctx context.Context, msg *nats.Msg)

func durableEndsUnread(client *bus.Client, subject string) bool {
	return isLegionHandoffSubject(subject) || strings.HasPrefix(subject, contracts.PrivatePrefix) ||
		bus.ListenerOwnLaneOf(subject) != "" || bus.IsReaderOwnLane(subject) ||
		client.SourceCheckEnabled() && senderUnjudged(subject)
}

func jetStreamDeliveryHandler(cfg listenerDeliveryHandlerConfig) durableHandler {
	if cfg.undecided == nil {
		panic("listener durable handler built without its undecided-message count (undecided)")
	}
	handler := listenerDeliveryHandler(cfg)
	durable := bus.ListenerDurable(cfg.machineID)
	return func(ctx context.Context, msg *nats.Msg) {
		message := deliveryMessage{mode: durableDelivery, subject: msg.Subject, msg: msg, durable: durable, ctx: ctx}
		if metadata, err := msg.Metadata(); err == nil {
			message.metadata = metadata
			cfg.undecided.arrive(metadata.Sequence.Stream, metadata.NumDelivered, cfg.now)
			message.heldForConsumer = cfg.deferredUnplaceable.release(metadata.Sequence.Stream)
		}
		if durableEndsUnread(cfg.client, msg.Subject) {
			message.finalize(false)
			return
		}
		if durableLaneRefused(cfg, message) {
			return
		}
		if sourceDeliveryRefused(cfg, message) {
			return
		}
		checked, refusal := copyrules.ReadStoredFrame(msg.Subject, msg.Data)
		if refusal != "" {
			if refuseDelivery(cfg, durableDelivery, msg, refusal) {
				message.finalize(false)
			}
			return
		}
		message.frame = checked
		verdict, skipped := durableNeedsDelivery(cfg, msg.Subject, message.storedSeq(), message.heldForConsumer)
		if verdict == durableUndecided {
			if cfg.undecided.sendBack(cfg, message) {
				return
			}
			verdict, skipped = followedTopicNeedsDelivery(cfg, msg.Subject, message.storedSeq())
		}
		switch verdict {
		case durableAcknowledge:
			for range skipped {
				cfg.messagesDelivered.Inc([2]string{"delivery_status", "skipped"})
			}
			message.finalize(false)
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
		if sourceDeliveryRefused(cfg, deliveryMessage{mode: coreDelivery, subject: msg.Subject, msg: msg}) {
			return
		}
		frame, refusal := copyrules.ReadStoredFrame(msg.Subject, msg.Data)
		if refusal != "" {
			refuseDelivery(cfg, coreDelivery, msg, refusal)
			return
		}
		handler(deliveryMessage{frame: frame, mode: coreDelivery, subject: frame.Subject()})
	}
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
	payload, err := json.Marshal(listenerwire.RoleLaneException{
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

func newExceptionReport(cfg listenerDeliveryHandlerConfig, kind string, item contracts.Envelope, reason, recipientSession string, bound int, lost func(owned contracts.Envelope)) (*listenerReport, bool) {
	client, logger, clk := cfg.client, cfg.logger, cfg.reports.clock
	item.Topic, item.EventID = strings.Clone(item.Topic), strings.Clone(item.EventID)
	var forget func()
	if lost != nil {
		owned := contracts.Envelope{Topic: item.Topic, EventID: item.EventID}
		forget = func() { lost(owned) }
	}
	exception, err := deliveryExceptionEnvelope(item, reason, recipientSession, bound)
	if err != nil {
		logger.Error(exceptionPublishFailedLine, slog.String("kind", kind), slog.String("topic", item.Topic),
			slog.String("event_id", item.EventID), slog.String("error", err.Error()))
		if forget != nil {
			forget()
		}
		return nil, false
	}
	attrs := []slog.Attr{slog.String("topic", item.Topic), slog.String("event_id", item.EventID)}
	core := client.UsesCoreTransport(exception.Topic)
	return &listenerReport{
		kind:      kind,
		topic:     exception.Topic,
		key:       exception.DedupeKey,
		attrs:     attrs,
		logger:    logger,
		lostLine:  exceptionPublishFailedLine,
		lostLevel: slog.LevelError,
		bytes:     reportBytes(exception, item.Topic, item.EventID, item.DedupeKey, recipientSession),
		core:      core,
		send: func(ctx context.Context) error {
			ctx, cancel := clock.WithShownTimeout(clk, ctx, bus.PublishBound)
			defer cancel()
			var err error
			if core {
				_, err = client.PublishAckAsKeptFor(ctx, exception.Topic, exception, bus.KeyedMsgID(exception, exception.Topic), bus.Keep{})
			} else {
				err = storeException(ctx, clk, client, exception)
			}
			if err != nil {
				return fmt.Errorf("publish delivery exception: %w", err)
			}
			return nil
		},
		sent: func(tries int) {
			if tries > 1 {
				logger.Info(keptExceptionPublishedLine, append(slices.Clip(attrs), slog.String("dedupe_key", exception.DedupeKey), slog.Int("attempts", tries))...)
			}
		},
		lost: forget,
	}, true
}

func storeException(whole context.Context, clk clock.Clock, client *bus.Client, exception contracts.Envelope) error {
	msgID := bus.KeyedMsgID(exception, exception.Topic)
	for try := 1; ; try++ {
		ctx, cancel := clock.WithShownTimeout(clk, whole, bus.PublishBound/exceptionTries)
		_, err := publishPastInProcess(ctx, clk, func() (bus.StoredAck, error) {
			return client.PublishAckAsKeptFor(ctx, exception.Topic, exception, msgID, bus.Keep{})
		})
		unanswered := ctx.Err() != nil || mayHaveStored(err) || errors.Is(err, nats.ErrNoStreamResponse)
		cancel()
		if err == nil || !unanswered || try == exceptionTries || whole.Err() != nil {
			return err
		}
	}
}

func clearLedgerAttempt(cfg listenerDeliveryHandlerConfig, item contracts.Envelope, attempt dedupe.Attempt) {
	if err := cfg.ledger.Clear(attempt); err != nil {
		cfg.logger.Warn(ledgerUnavailableLine, slog.String("operation", "clear"), slog.String("topic", item.Topic), slog.String("event_id", item.EventID), slog.String("error", err.Error()))
	}
}

func recordLedgerAttempt(cfg listenerDeliveryHandlerConfig, item contracts.Envelope, sessionID string, attempt dedupe.Attempt, forwards ...dedupe.Forward) {
	if err := cfg.ledger.Record(attempt, forwards...); err != nil {
		cfg.logger.Warn(ledgerUnavailableLine, slog.String("operation", "record"), slog.String("session_id", sessionID),
			slog.String("event_id", item.EventID), slog.String("dedupe_key", item.DedupeKey), slog.String("error", err.Error()))
	}
}

func ledgerAttempt(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, intended ...dedupe.Forward) (attempt dedupe.Attempt, deliver bool, retryIn time.Duration) {
	return askLedger(cfg, message, item, sessionID, false, intended...)
}

func reportLedgerAttempt(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string) (attempt dedupe.Attempt, deliver bool, retryIn time.Duration) {
	return askLedger(cfg, message, item, sessionID, message.metadata != nil && cfg.lastTry(message))
}

func askLedger(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, decideAtLast bool, intended ...dedupe.Forward) (attempt dedupe.Attempt, deliver bool, retryIn time.Duration) {
	durable := message.mode == durableDelivery
	key := bus.MsgIDKey(item).String()
	attempt, err := cfg.ledger.Attempt(key, sessionID, intended...)
	if err != nil && durable && cfg.ledgerReconnected != nil {
		ctx := message.ctx
		if ctx == nil {
			ctx = context.Background()
		}
		if cfg.ledgerReconnected(ctx) {
			first := err
			if attempt, err = cfg.ledger.Attempt(key, sessionID, intended...); err == nil {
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

	exceptionReason string
	fanoutRefusal   bool

	settle ledgerSettle
	retry  bool
}

func applyDeliveryOutcome(cfg listenerDeliveryHandlerConfig, item contracts.Envelope, outcome deliveryOutcome) bool {
	if outcome.settle == settleKeep {
		cfg.ledger.Keep(outcome.attempt)
	}
	if outcome.metricStatus != "" {
		cfg.messagesDelivered.Inc([2]string{"delivery_status", outcome.metricStatus})
		if outcome.duration != nil {
			outcome.duration.ObserveDuration(cfg.deliveryDuration, [2]string{"delivery_status", outcome.metricStatus})
		}
	}
	if outcome.log != nil {
		outcome.log(cfg.logger)
	}
	if outcome.exceptionReason != "" && !isExceptionsTopic(item.Topic) && (isControlTopic(item.Topic) || outcome.fanoutRefusal) {
		if !cfg.edge.publishesException(item) {
			cfg.edge.withhold(cfg.logger, item, outcome.exceptionReason)
		} else {
			var lost func(contracts.Envelope)
			if outcome.settle == settleKeep {
				attempt := outcome.attempt.Clone()
				lost = func(owned contracts.Envelope) { clearLedgerAttempt(cfg, owned, attempt) }
			}
			if report, ok := newExceptionReport(cfg, reportKindDelivery, item, outcome.exceptionReason, outcome.sessionID, 0, lost); ok {
				cfg.reports.send(context.Background(), report)
			}
		}
	}
	switch outcome.settle {
	case settleClear:
		clearLedgerAttempt(cfg, item, outcome.attempt)
	case settleRecord:
		recordLedgerAttempt(cfg, item, outcome.sessionID, outcome.attempt)
	}
	return outcome.retry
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
	if cfg.reports == nil {
		panic("listener delivery handler built without its report keeper (reports)")
	}
	return func(message deliveryMessage) {
		if !cfg.reports.raising.TryAdd() {
			return
		}
		defer cfg.reports.raising.Done()
		if refusal := message.frame.Refusal(); refusal != "" {
			refuseStoredFrame(cfg, message.subject, nil, refusal)
			message.finalize(false)
			return
		}
		checked := message.frame
		var item contracts.Envelope
		if err := decodeStoredEnvelope(checked.Data(), &item); err != nil {
			cfg.logger.Error("listener decode failed", slog.String("topic", message.subject), slog.String("event_id", item.EventID), slog.String("error", err.Error()))
			message.finalize(false)
			return
		}
		if message.consumerCopy {
			decideConsumerCopy(cfg, message, item, agentSubjectSession(message.subject), nil)
			return
		}
		cfg.messagesReceived.Inc([2]string{"source", item.Source}, [2]string{"topic_prefix", metrics.TopicPrefix(item.Topic)})
		cfg.logger.Info("listener received", slog.String("source", item.Source), slog.String("source_session", item.SourceSession), slog.String("topic", item.Topic), slog.String("event_id", item.EventID))
		if message.mode == coreDelivery {
			writeCoreLaneRoleSend(item)
		}
		if endsRoleMessageUnlessConcrete(cfg, message.mode, message.subject, item) {
			message.finalize(false)
			return
		}
		if form, ok := contracts.PerSessionFormOf(message.subject); ok {
			formDelivery(cfg, message, item, form.Session)
			return
		}
		role, marked := checked.Role(), checked.Marked()
		switch {
		case message.onAgentSubject() && item.Topic != message.subject:
			agentSubjectDelivery(cfg, message, item, agentSubjectSession(message.subject))
		case role != "" && !marked:
			roleTopicDelivery(cfg, message, item)
		case strings.HasPrefix(item.Topic, contracts.AgentTopicPrefix):
			agentSubjectDelivery(cfg, message, item, agentSubjectSession(item.Topic))
		default:
			fanoutDelivery(cfg, message, item)
		}
	}
}

func refuseDelivery(cfg listenerDeliveryHandlerConfig, mode deliveryMode, msg *nats.Msg, refusal string) (refused bool) {
	if !cfg.reports.raising.TryAdd() {
		return false
	}
	defer cfg.reports.raising.Done()
	item := (roleframe.Frame{Data: msg.Data}).Envelope()
	if mode == coreDelivery {
		writeCoreLaneRoleSend(item)
	}
	if !endsRoleMessageUnlessConcrete(cfg, mode, msg.Subject, item) {
		refuseStoredFrame(cfg, msg.Subject, msg.Data, refusal)
	}
	return true
}

func endsRoleMessageUnlessConcrete(cfg listenerDeliveryHandlerConfig, mode deliveryMode, subject string, item contracts.Envelope) bool {
	return (mode == coreDelivery || strings.HasPrefix(item.Topic, contracts.RoleTopicPrefix)) && endsUnlessConcrete(cfg, subject, item)
}

func refuseStoredFrame(cfg listenerDeliveryHandlerConfig, subject string, data []byte, refusal string) {
	item := (roleframe.Frame{Data: data}).Envelope()
	if lane, roleSubject := strings.CutPrefix(subject, contracts.RoleTopicPrefix); roleSubject {
		if err := roleLaneProjectError(lane); err != nil {
			item.Topic = subject
			applyDeliveryOutcome(cfg, item, deliveryOutcome{metricStatus: "skipped", exceptionReason: "no_holder",
				log: func(logger *logging.Logger) {
					logger.Warn("listener role lane refused a role named under a project it does not work for; no holder is sent it",
						slog.String("subject", subject), slog.String("event_id", item.EventID), slog.String("error", err.Error()))
				}})
			return
		}
	}
	refuseForgedTopic(cfg, item, subject, refusal)
}

func writeCoreLaneRoleSend(item contracts.Envelope) {
	lane, isRole := strings.CutPrefix(item.Topic, contracts.RoleTopicPrefix)
	if !isRole || strings.HasPrefix(item.DedupeKey, roleForwardDedupePrefix) {
		return
	}
	eventline.NewRoleSend(eventline.ViaCoreLane, cmp.Or(store.RoleClaimKeyOf(lane), lane), eventline.CallerCoreUnverified, item.SourceSession).Write()
}

func endsUnlessConcrete(cfg listenerDeliveryHandlerConfig, subject string, item contracts.Envelope) bool {
	if bus.ConcreteSubject(subject) {
		return false
	}
	applyDeliveryOutcome(cfg, item, deliveryOutcome{metricStatus: "skipped", log: func(logger *logging.Logger) {
		logger.Warn(roleSubjectRefusedLine, slog.String("event_id", item.EventID), slog.String("source", item.Source),
			slog.String("source_session", item.SourceSession), slog.String("subject", subject))
	}})
	return true
}

func refuseForgedTopic(cfg listenerDeliveryHandlerConfig, item contracts.Envelope, subject, reason string) {
	applyDeliveryOutcome(cfg, item, deliveryOutcome{metricStatus: "skipped", log: func(logger *logging.Logger) {
		logger.Warn(forgedTopicRefusedLine, slog.String("subject", subject), slog.String("topic", item.Topic),
			slog.String("role", item.Role), slog.String("event_id", item.EventID), slog.String("source", item.Source),
			slog.String("source_session", item.SourceSession), slog.String("reason", reason))
	}})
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

func resolveCoreRoleHolder(cfg listenerDeliveryHandlerConfig, item contracts.Envelope, role, origin string, sequence uint64) (string, uint64, session.SessionEntry, bool) {
	cfg.noteLaneMessageElsewhere(role, item)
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
		if reason, keepable := roleKeptReason(role, resolved); keepable && keepRoleLaneMessage(cfg, role, item, origin, sequence, reason, sessionID) {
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
		if keepRoleLaneMessage(cfg, role, item, origin, sequence, roleClaimUnread, "") {
			cfg.logger.Warn("listener role holder lookup failed; the message was kept until a claim read answers, or ended where its copy may not be stored",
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
		applyDeliveryOutcome(cfg, item, deliveryOutcome{metricStatus: "skipped", log: func(logger *logging.Logger) {
			logger.Warn("listener refused a role message carrying its reserved forward key", slog.String("subject", message.subject),
				slog.String("event_id", item.EventID), slog.String("reason", "reserved_forward_key"))
		}})
		message.finalize(false)
		return
	}
	if lane, ok := strings.CutPrefix(item.Topic, contracts.RoleTopicPrefix); ok {
		cfg.registry.ReadRole(lane, roles.Valid)
	}
	if forward, ok := resolveRoleForward(cfg, message, item, message.frame, message.storedSeq()); ok {
		cfg.roleForwards.enqueue(forward)
	}
	message.finalize(false)
}

func resolveRoleForward(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, frame copyrules.StoredFrame, sequence uint64) (roleForward, bool) {
	if refusal := frame.Refusal(); refusal != "" {
		refuseForgedTopic(cfg, item, frame.Subject(), refusal)
		return roleForward{}, false
	}
	lane, origin := frame.Lane(), frame.Subject()
	claim, err := contracts.RoleClaimOf(lane)
	if err != nil {
		judged := item
		judged.Topic = contracts.RoleTopicPrefix + lane
		applyDeliveryOutcome(cfg, judged, deliveryOutcome{
			metricStatus: "skipped",
			log: func(logger *logging.Logger) {
				logger.Warn("listener role lane refused a role named under a project it does not work for; no holder is sent it",
					slog.String("subject", origin), slog.String("topic", item.Topic), slog.String("event_id", item.EventID), slog.String("error", err.Error()))
			},
			exceptionReason: "no_holder",
		})
		return roleForward{}, false
	}
	role := claim.Key
	resolvedAt := cfg.now()
	sessionID, holderEpoch, holder, ok := resolveCoreRoleHolder(cfg, item, role, origin, sequence)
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
	forward := roleForward{item: item, sessionID: sessionID, holderEpoch: holderEpoch, resolvedAt: resolvedAt, origin: origin, frame: frame, sequence: sequence}
	attempt, deliver, _ := ledgerAttempt(cfg, message, item, sessionID, forward.intent()...)
	if !deliver {
		return roleForward{}, false
	}
	if verdict.kind != forwardAllowed {
		outcome := refusedRoleForwardOutcome(verdict, item, sessionID, roleLaneRefusalLines, slog.LevelWarn)
		outcome.attempt, outcome.settle = attempt, settleClear
		applyDeliveryOutcome(cfg, item, outcome)
		return roleForward{}, false
	}
	forward.attempt = attempt
	return forward, true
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

func finishRoleForward(cfg listenerDeliveryHandlerConfig, forward roleForward, err error, recorded []dedupe.Forward, attrs ...slog.Attr) {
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
		})
		recordForwarded(cfg, sessionID, item, forward.attempt, recorded)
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

func decideAgentMessage(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, read agentSessionRead) {
	deliveryTimer := metrics.NewTimer()
	outcome := session.HandleAgentMessage(cfg.machineID, read.interest, read.err, func() bool { return readsSessionConsumers(cfg) })
	switch outcome {
	case session.AgentOwnedElsewhere:
		cfg.logger.DeliveryLog(slog.LevelDebug, "listener agent session owned by another listener", sessionID, item.Topic, item.EventID, "owned_elsewhere")
		message.finalize(false)
		return
	case session.AgentHasRecord:
		if cfg.edge == nil && !envoyReceipt(item) && cfg.recipients.movedAway(sessionID, read.entry) && decidedOnNewPath(cfg, message, item, sessionID, read.entry, true, dedupe.Attempt{}) {
			return
		}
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
	if outcome == session.AgentNoRecord {
		noRecordAgentDelivery(cfg, message, item, sessionID, attempt)
		return
	}
	unreadAgentDelivery(cfg, message, item, sessionID, read.err, attempt)
}

type followedTopicVerdict uint8

const (
	takeFollowedTopic followedTopicVerdict = iota
	followedTopicEcho
	followedTopicModeUnreadable
	followedTopicModeNotAdvertised
)

func judgeFollowedTopic(sessions *session.SessionRegistry, sessionID string, item contracts.Envelope, mode string, modeErr error) (followedTopicVerdict, *session.SessionEntry, error) {
	var target *session.SessionEntry
	if entry, err := sessions.Get(sessionID); err == nil {
		target = &entry
	}
	if item.SourceSession != "" && item.SourceSession == sessionID {
		return followedTopicEcho, target, nil
	}
	if modeErr != nil {
		return followedTopicModeUnreadable, target, modeErr
	}
	if target == nil {
		return takeFollowedTopic, nil, nil
	}
	if mode != "" && !slices.Contains(target.Capabilities, mode) {
		return followedTopicModeNotAdvertised, target, errors.New("the session does not advertise delivery mode " + mode)
	}
	return takeFollowedTopic, target, nil
}

func fanoutRefusalOutcome(sessionID string, item contracts.Envelope, verdict followedTopicVerdict, mode string, attempt dedupe.Attempt, keep bool) deliveryOutcome {
	settle := settleClear
	if keep {
		settle = settleKeep
	}
	switch verdict {
	case followedTopicEcho:
		return deliveryOutcome{
			sessionID:    sessionID,
			metricStatus: "skipped",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelInfo, "listener skip echo", sessionID, item.Topic, item.EventID, "skipped")
			},
		}
	case followedTopicModeUnreadable:
		return deliveryOutcome{
			sessionID:    sessionID,
			attempt:      attempt,
			metricStatus: "failed",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelWarn, "listener delivery mode cannot be read unambiguously", sessionID, item.Topic, item.EventID, "failed")
			},
			exceptionReason: "delivery_failed",
			fanoutRefusal:   true,
			settle:          settle,
		}
	default:
		return deliveryOutcome{
			sessionID:    sessionID,
			attempt:      attempt,
			metricStatus: "failed",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelWarn, "listener subscriber does not advertise delivery mode", sessionID, item.Topic, item.EventID, "failed", slog.String("mode", mode))
			},
			exceptionReason: "delivery_failed",
			fanoutRefusal:   true,
			settle:          settle,
		}
	}
}

const storedBeforeReaderLine = "listener skipped a message stored before the session's consumer starts"

func fanoutDelivery(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope) {
	items := cfg.registry.Match(cfg.machineID, item.Topic)
	sendBack, wakeLost := reportFollowedWakes(cfg, message, item, items)
	if sendBack {
		cfg.messagesNAKed.Inc()
		message.finalize(true)
		return
	}
	end := durableAck
	if wakeLost {
		end = durableGiveUp
	}
	if len(items) == 0 {
		cfg.logger.Info("listener no matching interests", slog.String("topic", item.Topic))
		message.answer(end, 0)
		return
	}
	mode, modeErr := native.DeliveryMode(item.Payload)

	var failed bool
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
		deliveryTimer := metrics.NewTimer()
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
		if relayed {
			applyDeliveryOutcome(cfg, item, deliveryOutcome{
				sessionID:    interest.SessionID,
				metricStatus: "skipped",
				duration:     &deliveryTimer,
			})
			continue
		}
		if errors.Is(err, session.ErrBeforeConsumerStart) {
			applyDeliveryOutcome(cfg, item, deliveryOutcome{
				sessionID:    interest.SessionID,
				metricStatus: "skipped",
				duration:     &deliveryTimer,
				log: func(logger *logging.Logger) {
					logger.DeliveryLog(slog.LevelInfo, storedBeforeReaderLine, interest.SessionID, item.Topic, item.EventID, "skipped",
						slog.Uint64("stream_seq", message.storedSeq()), slog.Uint64("consumer_start", target.ConsumerStart))
				},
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
			failed = true
		}
	}
	if deadDeliveries > 0 {
		cfg.logger.Info("listener skipped dead session deliveries", slog.String("topic", item.Topic), slog.Int("count", deadDeliveries))
	}
	switch {
	case failed:
		cfg.retryFailed(message, item)
	case retryIn > 0:
		message.finish(cfg, retryIn)
	default:
		message.answer(end, 0)
	}
}
