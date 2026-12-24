package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
)

const roleForwardWaitLimit = 4096

const roleLaneSlowConsumerInterval = 5 * time.Second

type roleForward struct {
	item        contracts.Envelope
	sessionID   string
	holderEpoch uint64
	resolvedAt  time.Time
	origin      string
}

type roleForwarder struct {
	cfg     listenerDeliveryHandlerConfig
	slots   chan struct{}
	pending inflight

	mu     sync.Mutex
	queues map[string][]roleForward
}

func newRoleForwarder(cfg listenerDeliveryHandlerConfig) *roleForwarder {
	return &roleForwarder{cfg: cfg, slots: make(chan struct{}, roleForwardWaitLimit), queues: map[string][]roleForward{}}
}

func (f roleForward) forwarded() contracts.Envelope {
	forwarded := f.item
	forwarded.DedupeKey = contracts.RoleForwardDedupeKey(f.item, f.sessionID)
	forwarded.HolderEpoch = envelopeHolderEpoch(f.holderEpoch)
	return forwarded
}

func envelopeHolderEpoch(epoch uint64) *int64 {
	if epoch == 0 || epoch > math.MaxInt64 {
		return nil
	}
	value := int64(epoch)
	return &value
}

func (f roleForward) msgID(subject string) string {
	if bus.KeyNamesTheMessage(f.item) {
		return bus.ForwardMsgID(bus.MsgIDKey(f.forwarded()).String(), subject)
	}
	return bus.ForwardMsgID(f.item.EventID, subject)
}

func (f *roleForwarder) enqueue(forward roleForward) {
	f.slots <- struct{}{}
	f.pending.Add()
	f.mu.Lock()
	queue, running := f.queues[forward.sessionID]
	f.queues[forward.sessionID] = append(queue, forward)
	f.mu.Unlock()
	if !running {
		go f.publish(forward.sessionID)
	}
}

func (f *roleForwarder) publish(sessionID string) {
	for {
		f.mu.Lock()
		queue := f.queues[sessionID]
		if len(queue) == 0 {
			delete(f.queues, sessionID)
			f.mu.Unlock()
			return
		}
		forward := queue[0]
		queue[0] = roleForward{}
		f.queues[sessionID] = queue[1:]
		f.mu.Unlock()

		if roles.ResolutionTooOld(forward.resolvedAt, f.cfg.now()) {
			refreshed, ok := refreshStaleRoleForward(f.cfg, forward)
			if !ok {
				f.release()
				continue
			}
			forward = refreshed
		}
		subject := contracts.LegacyAgentSubject(forward.sessionID)
		msgID := forward.msgID(subject)
		wait, err := f.cfg.forwardRole(context.Background(), subject, forward.forwarded(), msgID, listenerLaneForwardTimeout, bus.ForwardKeep(forward.origin, bus.Keep{}))
		if err != nil {
			f.finish(forward, msgID, err)
			continue
		}
		go func() {
			_, err := wait()
			f.finish(forward, msgID, lateForwardFailure(f.cfg, forward, err))
		}()
	}
}

func lateForwardFailure(cfg listenerDeliveryHandlerConfig, forward roleForward, err error) error {
	if err != nil || !roles.ForwardStoredTooLate(forward.resolvedAt, cfg.now(), listenerLaneForwardTimeout) {
		return err
	}
	return fmt.Errorf("%w: resolved %s ago, the fence is %s and the wait %s",
		roles.ErrForwardStoredTooLate, cfg.now().Sub(forward.resolvedAt), roles.ForwardFenceAge, listenerLaneForwardTimeout)
}

func refreshStaleRoleForward(cfg listenerDeliveryHandlerConfig, forward roleForward) (roleForward, bool) {
	item := forward.item
	cfg.attemptCache.Clear(bus.MsgIDKey(item), forward.sessionID)
	cfg.logger.LogEvent(slog.LevelInfo, "listener role forward resolves its role's holder again: its resolution is too old to forward on",
		slog.String("event_id", item.EventID),
		slog.String("session_id", forward.sessionID),
		slog.String("topic", item.Topic),
		slog.Duration("age", cfg.now().Sub(forward.resolvedAt)))
	return resolveRoleForward(cfg, item, forward.origin)
}

func (f *roleForwarder) release() {
	<-f.slots
	f.pending.Done()
}

func (f *roleForwarder) finish(forward roleForward, msgID string, err error) {
	defer f.release()
	var tooLarge *bus.MessageTooLargeError
	if errors.As(err, &tooLarge) {
		if err = endTooLargeRoleForward(f.cfg, forward, msgID, tooLarge); err == nil {
			return
		}
	}
	finishRoleForward(f.cfg, forward, err)
}

const (
	roleForwardTooLargeLine           = "listener ended a role forward too large to store with its holder's notice"
	roleForwardDeadLetterStoredLine   = "listener stored a dead letter for a role forward too large to store"
	roleForwardDeadLetterRefusedLine  = "listener could not send the dead letter of a role forward too large to store"
	roleForwardTooLargeNoticeIDPrefix = "role-forward-too-large\x00"
)

func endTooLargeRoleForward(cfg listenerDeliveryHandlerConfig, forward roleForward, msgID string, refusal *bus.MessageTooLargeError) error {
	role, _ := roleOfLaneTopic(forward.item.Topic)
	subject := contracts.LegacyAgentSubject(forward.sessionID)
	forwarded := forward.forwarded()
	data, err := json.Marshal(forwarded)
	if err != nil {
		return fmt.Errorf("%w; encode the forward for its holder's notice: %w", refusal, err)
	}
	forwardID := keyedEventID(roleForwardTooLargeNoticeIDPrefix + msgID)
	notice, err := tooLargeNotice(forwardID, tooLargeCopy{item: forwarded, subject: subject, data: data,
		recipient: forward.sessionID, origin: forward.origin, role: role}, refusal)
	if err == nil {
		_, err = cfg.forwardAndWait(context.Background(), subject, notice, bus.ForwardMsgID(notice.DedupeKey, subject), roleForwardBound(), bus.ForwardKeep(forward.origin, bus.Keep{}))
	}
	if err != nil && !forwardRefused(err) {
		return fmt.Errorf("%w; store the holder's notice in its place: %w", refusal, err)
	}
	item := forward.item
	attrs := []slog.Attr{slog.String("role", role), slog.String("notice_event_id", forwardID), slog.String("error", refusal.Error())}
	if err != nil {
		attrs = append(attrs, slog.String("notice_error", err.Error()))
	}
	applyDeliveryOutcome(cfg, item, deliveryOutcome{
		sessionID:    forward.sessionID,
		metricStatus: "failed",
		log: func(logger *logging.Logger) {
			logger.DeliveryLog(slog.LevelWarn, roleForwardTooLargeLine, forward.sessionID, item.Topic, item.EventID, "failed", attrs...)
		},
		recordDedupe: true,
	})
	if bus.ClassifyKeptCopy(item) == bus.KeptCopySession {
		sendRoleForwardDeadLetter(cfg, role, forwardID, item)
	}
	return nil
}

func sendRoleForwardDeadLetter(cfg listenerDeliveryHandlerConfig, role, forwardID string, item contracts.Envelope) {
	dropped := cfg.now()
	key := deadLetterKeyPrefix + role + "." + forwardID
	drop := keptRoleDrop{reason: deadLetterTooLarge}
	letter := contracts.Envelope{
		EventID:        keyedEventID(key),
		Source:         "envoy",
		SourceEventID:  item.EventID,
		Topic:          contracts.LegacyAgentSubject(item.SourceSession),
		DedupeKey:      key,
		IssuedAt:       dropped.UnixMilli(),
		PayloadSummary: "Envoy dropped your message to role " + role + ": " + drop.summary() + ".",
		Payload: strings.Join([]string{
			"Envoy dropped a message that you published to role " + role + ".",
			"The event ID of the message is " + item.EventID + ".",
			keptCopyNamed(item),
			"Envoy dropped the message at " + dropped.UTC().Format(time.RFC3339) + ".",
			drop.explanation(),
			"The key of the message is " + sendersKey(item.DedupeKey) + ". " + deadLetterNewKey,
		}, "\n"),
		TraceID: id.New(),
	}
	refused := deadLetterRefusal(item.SourceSession, letter)
	if refused == nil {
		ctx, cancel := clock.WithShownTimeout(cfg.clk(), context.Background(), roleForwardBound())
		refused = cfg.publishDeadLetter(ctx, letter.Topic, letter, key)
		cancel()
	}
	reportKeptCopyEnd(cfg, keptCopyVerdict{}, keptCopyEndReport{
		counter:     cfg.roleDeadLetters,
		deadLetter:  true,
		storedLine:  roleForwardDeadLetterStoredLine,
		refusedLine: roleForwardDeadLetterRefusedLine,
		attrs: []slog.Attr{
			slog.String("role", role),
			slog.String("event_id", item.EventID),
			slog.String("source_session", item.SourceSession),
			slog.String("reason", string(drop.reason)),
			slog.String("dead_letter_event_id", letter.EventID),
		},
	}, refused)
}

func (f *roleForwarder) outstanding() int {
	return len(f.slots)
}

func (f *roleForwarder) wait(ctx context.Context) bool {
	return f.pending.wait(ctx)
}

func startRoleForward(client *bus.Client, clk clock.Timeouts) roleForwardStart {
	return func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
		ctx, cancel := clock.WithShownTimeout(clk, context.WithoutCancel(ctx), timeout)
		forward, err := client.StartRequestStoredWithin(ctx, subject, item, msgID, keep)
		if err != nil {
			cancel()
			return nil, err
		}
		return func() (bus.StoredAck, error) {
			defer cancel()
			return publishPastInProcess(ctx, clock.Real(), func() (bus.StoredAck, error) {
				if forward == nil {
					var err error
					if forward, err = client.StartRequestStoredWithin(ctx, subject, item, msgID, keep); err != nil {
						return bus.StoredAck{}, err
					}
				}
				ack, err := forward.Wait()
				forward = nil
				return ack, err
			})
		}, nil
	}
}

type roleForwardStart func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error)

type roleLane struct {
	client    *bus.Client
	forwards  *roleForwarder
	stopWatch func()
}

func startRoleLane(cfg config.Service, edge *edgeGrant, handler nats.MsgHandler, forwards *roleForwarder, met *metrics.Registry, logger *logging.Logger, start *natsStart) (roleLane, error) {
	if edge != nil {
		logger.Info("role lane not subscribed: an edge listener takes no role message; a shared listener forwards each to its holder's agent subject")
		return roleLane{forwards: forwards}, nil
	}
	client, queue, err := bus.ConnectRoleLane(cfg.NATSURLs, cfg.MachineID, handler, start.options()...)
	if err != nil {
		return roleLane{}, err
	}
	logger.Info("role lane subscribed", slog.String("subject", contracts.RoleTopicPrefix+">"), slog.String("queue", queue))
	met.NewGaugeFunc("envoy_role_lane_slow_consumers", "Slow-consumer errors the role lane's connection has reported", func() int64 {
		return int64(client.SlowConsumers())
	})
	watchCtx, stopWatch := context.WithCancel(context.Background())
	go watchRoleLaneSlowConsumers(watchCtx, client, logger, roleLaneSlowConsumerInterval)
	return roleLane{client: client, forwards: forwards, stopWatch: stopWatch}, nil
}

func (l roleLane) drain(logger *logging.Logger, timeout time.Duration) {
	if l.stopWatch != nil {
		l.stopWatch()
	}
	if l.client != nil {
		if err := l.client.Drain(timeout); err != nil {
			logger.Warn("role lane drain error", slog.String("error", err.Error()))
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), listenerLaneForwardTimeout)
	defer cancel()
	if !l.forwards.wait(ctx) {
		logger.Warn("role forwards still waiting at shutdown", slog.Int("outstanding", l.forwards.outstanding()))
	}
}

func watchRoleLaneSlowConsumers(ctx context.Context, lane *bus.Client, logger *logging.Logger, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var seen uint64
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if count := lane.SlowConsumers(); count != seen {
			logger.Warn("role lane slow consumers", slog.Uint64("total", count), slog.Uint64("new", count-seen))
			seen = count
		}
	}
}
