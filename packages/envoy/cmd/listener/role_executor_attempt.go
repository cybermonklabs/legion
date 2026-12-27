package main

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var errExecutorAttemptEnded = errors.New("role executor: physical connection ended")

type roleExecutorAttempts struct {
	machine   string
	client    *bus.Client
	configure func(*bus.Client) listenerDeliveryHandlerConfig
	clock     clock.Clock
	logger    *logging.Logger
}

func newRoleExecutorAttempts(machine string, cfg listenerDeliveryHandlerConfig) roleExecutorAttempts {
	now := cfg.now
	if now == nil {
		now = cfg.clk().Now
	}
	return roleExecutorAttempts{
		machine: machine,
		client:  cfg.client,
		clock:   cfg.clk(),
		logger:  cfg.logger,
		configure: func(client *bus.Client) listenerDeliveryHandlerConfig {
			if !cfg.roleControlCutover {
				return listenerDeliveryHandlerConfig{
					client: client, machineID: machine, keepPublish: client.PublishStoredAckKeptFor,
					roleTurns:      listenerRoleTurns(client, bus.ListenerSpelling(machine)),
					executorHolder: executorHolderPolicy(client, cfg),
					logger:         cfg.logger, clock: cfg.clock, now: now,
				}
			}
			attempt := cfg
			attempt.client = client
			attempt.machineID = machine
			attempt.keepPublish = client.PublishStoredAckKeptFor
			attempt.publishDeadLetter = client.PublishStoredAs
			attempt.publishExpiryNotice = client.PublishKeptCopyExpiry
			attempt.forwardRole = startRoleForward(client, cfg.clk())
			attempt.roleTurns = listenerRoleTurns(client, bus.ListenerSpelling(machine))
			attempt.executorHolder = executorHolderPolicy(client, cfg)
			attempt.now = now
			return attempt
		},
	}
}

func (s roleExecutorAttempts) start(parent context.Context) func() {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.run(ctx)
	}()
	return sync.OnceFunc(func() { cancel(); <-done })
}

func (s roleExecutorAttempts) run(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		served, err := s.serve(ctx)
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, bus.ErrSubscriptionRefused) {
			if s.logger != nil {
				s.logger.Warn("trusted role executor not subscribed: NATS refused the subscription; legacy routes remain active",
					slog.String("subject", native.RoleExecuteSubject),
					slog.String("queue", native.RoleExecuteQueue),
					slog.String("error", err.Error()))
			}
			return
		}
		if served {
			backoff = time.Second
		}
		if err != nil && s.logger != nil {
			s.logger.Warn("trusted role executor attempt ended; legacy routes remain active",
				slog.String("error", err.Error()),
				slog.Duration("retry_in", backoff))
		}
		if err := s.clock.Sleep(ctx, backoff); err != nil {
			return
		}
		backoff = min(2*backoff, 30*time.Second)
	}
}

func (s roleExecutorAttempts) serve(ctx context.Context) (bool, error) {
	client, err := s.client.NewAttempt(ctx)
	if err != nil {
		return false, err
	}
	defer client.Close()
	attempt, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-client.Done():
			cancel()
		case <-attempt.Done():
		}
	}()
	cfg := s.configure(client)
	stop, err := startRoleExecutor(attempt, s.machine, cfg)
	if err != nil {
		return false, err
	}
	defer func() {
		cancel()
		stop()
	}()
	if !cfg.roleControlCutover {
		select {
		case <-ctx.Done():
		case <-client.Done():
		}
		return true, errExecutorAttemptEnded
	}
	cfg.roleContext = attempt
	registry, err := store.Open(attempt, client.Connection(), store.WithClock(time.Now), store.WithLogger(cfg.logger.Slog()), store.WithRequestWait(storeRequestWait()))
	if err != nil {
		return true, err
	}
	defer registry.EndWatch(context.Background())
	live, horizon, ttl := session.LiveWindow, session.GoneHorizon, session.BucketMaxAge
	if cfg.sessions != nil {
		live, horizon = cfg.sessions.Windows()
		ttl = cfg.sessions.TTL()
	}
	sessions, err := session.OpenSessionRegistry(attempt, client.Connection(),
		session.WithSessionClock(time.Now), session.WithSessionTTL(ttl),
		session.WithSessionLiveWindow(live), session.WithSessionGoneHorizon(horizon),
		session.WithSessionLogger(cfg.logger.Slog()), session.WithSessionRequestWait(storeRequestWait()))
	if err != nil {
		return true, err
	}
	defer sessions.EndWatch(context.Background())
	known, err := session.OpenKnownSessions(attempt, client.Connection(),
		session.WithKnownSessionClock(time.Now), session.WithKnownSessionLogger(cfg.logger.Slog()),
		session.WithKnownSessionOpenWait(storeRequestWait()), session.WithKnownSessionServeWait(storeRequestWait()))
	if err != nil {
		return true, err
	}
	defer known.EndWatch(context.Background())
	cfg.registry, cfg.sessions, cfg.known = registry, sessions, known
	cfg.consumerGrant = &consumerGrantAnswer{}
	cfg.consumerGrant.set(func(ctx context.Context) (bool, error) {
		err := client.ProbeConsumerCalls(ctx)
		return err == nil, err
	})
	cfg.roleKeepDrains = &roleKeepGuards{handovers: attempt, cancel: cancel}
	defer func() {
		cfg.roleKeepDrains.end()
		cfg.roleKeepDrains.running.Wait()
	}()
	var laneMu sync.Mutex
	laneStopped := false
	handler := coreNATSDeliveryHandler(cfg)
	sub, err := client.Connection().QueueSubscribe(contracts.RoleTopicPrefix+">", bus.RoleLaneQueue, func(msg *nats.Msg) {
		laneMu.Lock()
		defer laneMu.Unlock()
		if !laneStopped && attempt.Err() == nil {
			handler(msg)
		}
	})
	if err != nil {
		return true, err
	}
	defer func() {
		cancel()
		_ = sub.Unsubscribe()
		laneMu.Lock()
		laneStopped = true
		laneMu.Unlock()
	}()
	if err := sub.SetPendingLimits(bus.RoleLanePendingMsgs, bus.RoleLanePendingBytes); err != nil {
		_ = sub.Unsubscribe()
		return true, err
	}
	if err := client.Connection().FlushWithContext(attempt); err != nil {
		_ = sub.Unsubscribe()
		return true, err
	}
	if err := client.Connection().LastError(); errors.Is(err, nats.ErrPermissionViolation) {
		_ = sub.Unsubscribe()
		return true, errors.Join(bus.ErrSubscriptionRefused, err)
	}
	done := startKeptRoleSweep(attempt, cfg, roleWakeInterval, sweepPhase(s.machine+" kept role sweep", roleWakeInterval))
	defer func() {
		cancel()
		<-done
	}()
	select {
	case <-ctx.Done():
	case <-client.Done():
	}
	return true, errExecutorAttemptEnded
}
