package main

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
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
			return listenerDeliveryHandlerConfig{
				client:         client,
				machineID:      machine,
				keepPublish:    client.PublishStoredAckKeptFor,
				roleTurns:      listenerRoleTurns(client, bus.ListenerSpelling(machine)),
				executorHolder: executorHolderPolicy(client, cfg),
				logger:         cfg.logger,
				clock:          cfg.clock,
				now:            now,
			}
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
	stop, err := startRoleExecutor(ctx, s.machine, s.configure(client))
	if err != nil {
		return false, err
	}
	select {
	case <-ctx.Done():
	case <-client.Done():
	}
	stop()
	return true, errExecutorAttemptEnded
}
