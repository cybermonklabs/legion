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
	ends    context.Context
	endEnds context.CancelFunc

	mu     sync.Mutex
	queues map[string][]roleForward
}

func newRoleForwarder(cfg listenerDeliveryHandlerConfig) *roleForwarder {
	ends, endEnds := context.WithCancel(context.Background())
	f := &roleForwarder{cfg: cfg, slots: make(chan struct{}, roleForwardWaitLimit), ends: ends, endEnds: endEnds, queues: map[string][]roleForward{}}
	f.cfg.roleForwards = f
	return f
}

func (f *roleForwarder) endsUntilStop() context.Context {
	if f == nil || testerCtrl("new-stop-ends-background") {
		return context.Background()
	}
	return f.ends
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
		wait, err := f.cfg.client.StartCopy(context.Background(), subject, forward.forwarded(), msgID, forward.keep(), listenerLaneForwardTimeout, f.cfg.forwardRole)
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
	if testerCtrl("gap-refresh-origin-topic") {
		return resolveRoleForward(cfg, item, item.Topic)
	}
	return resolveRoleForward(cfg, item, forward.origin)
}

func (f *roleForwarder) release() {
	<-f.slots
	f.pending.Done()
}

func (f *roleForwarder) finish(forward roleForward, msgID string, err error) {
	defer f.release()
	if err != nil && endLaneCopyTooLarge(f.cfg, forward.ending(msgID), err) {
		f.cfg.attemptCache.Clear(bus.MsgIDKey(forward.item), forward.sessionID)
		return
	}
	finishRoleForward(f.cfg, forward, err)
}

func (f roleForward) keep() bus.Keep {
	return bus.ForwardKeep(f.origin, bus.Keep{})
}

func (f roleForward) ending(msgID string) endingCopy {
	role, _ := roleOfLaneTopic(f.item.Topic)
	return endingCopy{target: copyTarget{role: role}, id: unstoredIdentity(msgID, f.keep()), item: f.item}
}

func forwardCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
	wait, err := cfg.client.StartCopy(ctx, subject, item, msgID, keep, roleForwardBound(), cfg.forwardRole)
	if err != nil {
		return bus.StoredAck{}, err
	}
	return wait()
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
	endEnds := time.AfterFunc(laneEndStopBound, l.forwards.endEnds)
	defer func() {
		endEnds.Stop()
		l.forwards.endEnds()
	}()
	if l.client != nil {
		if err := l.client.Drain(timeout); err != nil {
			logger.Warn("role lane drain error", slog.String("error", err.Error()))
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), listenerLaneForwardTimeout)
	defer cancel()
	if !l.forwards.wait(ctx) {
		logger.Warn("role forwards still waiting at shutdown", slog.Int("outstanding", l.forwards.pending.count()))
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
