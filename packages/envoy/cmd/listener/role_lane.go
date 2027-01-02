package main

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/roles"
)

const roleForwardWaitLimit = 4096

const roleLaneSlowConsumerInterval = 5 * time.Second

type roleForward struct {
	item        contracts.Envelope
	sessionID   string
	holderEpoch uint64
	attempt     dedupe.Attempt
	resolvedAt  time.Time
	origin      string
	frame       copyrules.StoredFrame
	sequence    uint64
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
		return bus.KeyedMsgID(f.forwarded(), subject)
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

		if roles.ResolutionTooOld(forward.resolvedAt, f.cfg.now()) || !f.cfg.sides.of(roleframe.RoleOf(forward.item)).listener() {
			refreshed, ok := refreshStaleRoleForward(f.cfg, forward)
			if !ok {
				f.release()
				continue
			}
			forward = refreshed
		}
		subject := contracts.LegacyAgentSubject(forward.sessionID)
		if role, exactOrigin := roleframe.RoleOfTopic(forward.origin); exactOrigin {
			forward.item = classifyLegacyRoleCopy(forward.item, role)
		}
		item, keep := forward.forwarded(), bus.ForwardKeep(forward.origin, bus.Keep{})
		keep.OriginDropped = originDropReport(f.cfg, originCopyLane, forward.origin)
		if err := f.cfg.checkRoleForwardDelivery(subject, item); err != nil {
			f.finish(forward, err)
			continue
		}
		if ordinaryRoleDelivery(item) {
			ctx, cancel := clock.WithShownTimeout(f.cfg.clk(), context.Background(), listenerLaneForwardTimeout)
			_, err := f.cfg.publishAutomaticEnvelope(ctx, forward.sessionID, subject, item, forward.storedAs(keep, item, forward.msgID(subject)), keep)
			cancel()
			if originCopyTooLarge(err) {
				go f.endTooLarge(forward, err)
				continue
			}
			f.finish(forward, lateForwardFailure(f.cfg, forward, err))
			continue
		}
		wait, err := f.cfg.forwardRole(context.Background(), subject, item, forward.storedAs(keep, item, forward.msgID(subject)), listenerLaneForwardTimeout, keep)
		if originCopyTooLarge(err) {
			go f.endTooLarge(forward, err)
			continue
		}
		if err != nil {
			f.finish(forward, err)
			continue
		}
		go func() {
			ack, err := wait()
			if err = lateForwardFailure(f.cfg, forward, err); err != nil {
				f.finish(forward, err)
				return
			}
			var recorded []dedupe.Forward
			if forward.attempt.Verdict == dedupe.Proceed {
				recorded = laneForwardRecord(f.cfg, forward, item, ack)
			}
			finishRoleForward(f.cfg, forward, nil, recorded)
			f.release()
		}()
	}
}

func laneForwardRecord(cfg listenerDeliveryHandlerConfig, forward roleForward, forwarded contracts.Envelope, ack bus.StoredAck) []dedupe.Forward {
	if ack.Duplicate && !publisherNamesMessage(forward.item) {
		ctx, cancel := clock.WithShownTimeout(cfg.clk(), context.Background(), roleForwardTimeout)
		defer cancel()
		held, _, err := readHoldersCopy(ctx, cfg, forward.sessionID, ack.Sequence)
		if err != nil {
			cfg.logger.LogEvent(slog.LevelDebug, "listener could not read the copy that its role forward repeated",
				slog.String("event_id", forward.item.EventID),
				slog.String("session_id", forward.sessionID),
				slog.Uint64("sequence", ack.Sequence),
				slog.String("error", err.Error()))
			return nil
		}
		forwarded = held
	}
	return forwardRecord(forward.sessionID, forward.item, forwarded, ack.Sequence)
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
	clearLedgerAttempt(cfg, item, forward.attempt)
	cfg.logger.LogEvent(slog.LevelInfo, "listener role forward resolves its role's holder again: its resolution is too old to forward on",
		slog.String("event_id", item.EventID),
		slog.String("session_id", forward.sessionID),
		slog.String("topic", item.Topic),
		slog.Duration("age", cfg.now().Sub(forward.resolvedAt)))
	return resolveRoleForward(cfg, deliveryMessage{mode: coreDelivery}, item, forward.frame, forward.sequence)
}

func (f *roleForwarder) release() {
	<-f.slots
	f.pending.Done()
}

// finish keeps a message whose role left the listener after its holder was resolved: nobody sends it again, since it
// came over core NATS.
func (f *roleForwarder) finish(forward roleForward, err error) {
	defer f.release()
	if away, ok := awayOf(err); ok {
		clearLedgerAttempt(f.cfg, forward.item, forward.attempt)
		f.cfg.noteLaneMessageElsewhere(away.role, forward.item)
		if keepRoleLaneMessage(f.cfg, away.role, forward.item, forward.origin, forward.sequence, roleClaimUnread, "") {
			return
		}
	}
	if role, exactOrigin := roleframe.RoleOfTopic(forward.origin); err != nil && exactOrigin &&
		ordinaryRoleDelivery(forward.item) && (!f.cfg.controllerDeliveryGate || keptPermitRefused(err)) &&
		keepRoleLaneMessage(f.cfg, role, forward.item, forward.origin, forward.sequence, roleDeliveryHold, forward.sessionID) {
		return
	}
	finishRoleForward(f.cfg, forward, err, nil)
}

func (f *roleForwarder) endTooLarge(forward roleForward, err error) {
	clearLedgerAttempt(f.cfg, forward.item, forward.attempt)
	role, _ := roleframe.RoleOfTopic(forward.item.Topic)
	endLaneMessage(f.cfg, role, forward.origin, forward.sequence, forward.item, err)
	f.release()
}

func (f *roleForwarder) outstanding() int {
	return len(f.slots)
}

func (f *roleForwarder) wait(ctx context.Context) bool {
	return f.pending.wait(ctx)
}

func startRoleForward(client *bus.Client, clk clock.Timeouts, serves func(role string) error) roleForwardStart {
	start := func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (*bus.PendingForward, error) {
		if role := roleframe.RoleOf(item); role != "" {
			if err := serves(role); err != nil {
				return nil, err
			}
		}
		return client.StartRequestStoredWithin(ctx, subject, item, msgID, keep)
	}
	return func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
		ctx, cancel := clock.WithShownTimeout(clk, context.WithoutCancel(ctx), timeout)
		forward, err := start(ctx, subject, item, msgID, keep)
		if err != nil {
			cancel()
			return nil, err
		}
		return func() (bus.StoredAck, error) {
			defer cancel()
			return publishPastInProcess(ctx, clock.Real(), func() (bus.StoredAck, error) {
				if forward == nil {
					var err error
					if forward, err = start(ctx, subject, item, msgID, keep); err != nil {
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

func startRoleLane(cfg config.Service, edge *edgeGrant, handler nats.MsgHandler, forwards *roleForwarder, met *metrics.Registry, logger *logging.Logger, start *natsStart) roleLane {
	if edge != nil {
		logger.Info("role lane not subscribed: an edge listener takes no role message; a shared listener forwards each to its holder's agent subject")
		return roleLane{forwards: forwards}
	}
	var queue string
	client := openStartConnection(logger, start, "role lane connection failed; retrying", "core role subscription failed", roleLaneRefusedLine, func() (*bus.Client, error) {
		laneClient, laneQueue, err := bus.ConnectRoleLane(cfg.NATSURLs, cfg.MachineID, handler, start.options()...)
		queue = laneQueue
		return laneClient, err
	})
	logger.Info("role lane subscribed", slog.String("subject", contracts.RoleTopicPrefix+">"), slog.String("queue", queue))
	met.NewGaugeFunc("envoy_role_lane_slow_consumers", "Slow-consumer errors the role lane's connection has reported", func() int64 {
		return int64(client.SlowConsumers())
	})
	watchCtx, stopWatch := context.WithCancel(context.Background())
	go watchRoleLaneSlowConsumers(watchCtx, client, logger, roleLaneSlowConsumerInterval)
	return roleLane{client: client, forwards: forwards, stopWatch: stopWatch}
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
