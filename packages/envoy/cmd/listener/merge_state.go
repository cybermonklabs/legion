package main

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/mergestate"
)

type mergeStateReadiness struct {
	listener       atomic.Pointer[mergestate.Listener]
	missed         atomic.Bool
	opened         chan struct{}
	requireDurable bool
}

func newMergeStateReadiness(requireDurable bool) *mergeStateReadiness {
	return &mergeStateReadiness{opened: make(chan struct{}), requireDurable: requireDurable}
}

func (s *mergeStateReadiness) Observe(ctx context.Context, event string, body map[string]any) error {
	s.missed.Store(true)
	if listener := s.listener.Load(); listener != nil {
		return listener.Observe(ctx, event, body)
	}
	if s.requireDurable && (event == "push" || event == "pull_request") {
		return errors.New("merge-state store is not open")
	}
	return nil
}

func (s *mergeStateReadiness) open(ctx context.Context, listener *mergestate.Listener, open func(context.Context) error, logger *slog.Logger) {
	defer close(s.opened)
	if retryMergeState(ctx, open, logger) {
		s.listener.Store(listener)
		if s.missed.Load() {
			retryMergeState(ctx, listener.RefreshSubscribed, logger)
		}
	}
}

func (s *mergeStateReadiness) startPushes(ctx context.Context, client mergestate.Watched) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-s.opened
		listener := s.listener.Load()
		if listener == nil {
			return
		}
		watching, stopWatching := context.WithCancel(context.WithoutCancel(ctx))
		watched := make(chan struct{})
		go func() {
			defer close(watched)
			listener.WatchPushes(watching, client)
		}()
		listener.RunPushes(ctx)
		stopWatching()
		<-watched
	}()
	return done
}

func (s *mergeStateReadiness) run(ctx context.Context, logger *slog.Logger) {
	select {
	case <-ctx.Done():
		return
	case <-s.opened:
	}
	listener := s.listener.Load()
	if listener == nil {
		return
	}
	if retryMergeState(ctx, listener.RefreshSubscribed, logger) {
		logger.Info("listener merge state ready")
		listener.Run(ctx)
	}
}

func retryMergeState(ctx context.Context, attempt func(context.Context) error, logger *slog.Logger) bool {
	delay := time.Second
	for ctx.Err() == nil {
		err := attempt(ctx)
		if err == nil {
			return true
		}
		if ctx.Err() == nil {
			logger.Warn("merge-state store unavailable; existing webhooks remain open", "error", err, "retry_after", delay)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
		delay = min(2*delay, time.Minute)
	}
	return false
}
