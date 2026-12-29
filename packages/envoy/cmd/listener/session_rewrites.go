package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
)

const (
	sessionRewriteRetryLine   = "session entry rewrite failed; it is tried again"
	sessionRewriteStoppedLine = "session entry rewrite not made: the listener stopped"
)

const (
	rewriteFirstWait   = time.Second
	rewriteLongestWait = 30 * time.Second
)

type sessionRewrites struct {
	registry *session.SessionRegistry
	clock    clock.Clock
	sent     bus.Sent
	logger   *logging.Logger

	cut     chan struct{}
	cutOnce sync.Once

	mu      sync.Mutex
	pending map[string]*pendingRewrite
	idle    chan struct{}
	closed  bool
}

type pendingRewrite struct {
	writing bool
	again   bool
	ctx     context.Context
	cancel  context.CancelFunc
}

func newSessionRewrites(registry *session.SessionRegistry, clk clock.Clock, sent bus.Sent, logger *logging.Logger) *sessionRewrites {
	return &sessionRewrites{
		registry: registry,
		clock:    clk,
		sent:     sent,
		logger:   logger,
		cut:      make(chan struct{}),
		pending:  map[string]*pendingRewrite{},
	}
}

func (s *sessionRewrites) ask(sessionID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		s.logger.Warn(sessionRewriteStoppedLine, slog.String("session_id", sessionID))
		return
	}
	if p, ok := s.pending[sessionID]; ok {
		if p.writing {
			p.again = true
		}
		s.mu.Unlock()
		return
	}
	if len(s.pending) == 0 {
		s.idle = make(chan struct{})
	}
	p := &pendingRewrite{}
	p.ctx, p.cancel = context.WithCancel(context.Background())
	s.pending[sessionID] = p
	s.mu.Unlock()
	go s.run(sessionID, p)
}

func (s *sessionRewrites) run(sessionID string, p *pendingRewrite) {
	defer p.cancel()
	wait := rewriteFirstWait
	for {
		s.mu.Lock()
		if s.pending[sessionID] != p {
			s.mu.Unlock()
			return
		}
		p.writing = true
		s.mu.Unlock()

		_, outcome, err := s.registry.RewriteUnchanged(p.ctx, sessionID, s.sent)

		s.mu.Lock()
		if s.pending[sessionID] != p {
			s.mu.Unlock()
			return
		}
		p.writing = false
		again := p.again
		p.again = false
		if outcome == session.RewriteLanded || outcome == session.RewriteEntryGone {
			if again {
				s.mu.Unlock()
				wait = rewriteFirstWait
				continue
			}
			delete(s.pending, sessionID)
			if len(s.pending) == 0 {
				close(s.idle)
			}
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()
		logRewriteFailed(s.logger, sessionID, outcome, err)
		s.pause(p, wait)
		wait = min(2*wait, rewriteLongestWait)
	}
}

func (s *sessionRewrites) pause(p *pendingRewrite, wait time.Duration) {
	select {
	case <-s.cut:
		return
	default:
	}
	timer := s.clock.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C():
	case <-s.cut:
	case <-p.ctx.Done():
	}
}

func (s *sessionRewrites) stopping() {
	if s == nil {
		return
	}
	s.cutOnce.Do(func() { close(s.cut) })
}

func (s *sessionRewrites) close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
}

func (s *sessionRewrites) await(ctx context.Context) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if len(s.pending) == 0 {
		s.mu.Unlock()
		return
	}
	idle := s.idle
	s.mu.Unlock()
	select {
	case <-idle:
		return
	case <-ctx.Done():
	}
	s.mu.Lock()
	select {
	case <-idle:
		s.mu.Unlock()
		return
	default:
	}
	ended := make([]string, 0, len(s.pending))
	for sessionID, p := range s.pending {
		p.cancel()
		delete(s.pending, sessionID)
		ended = append(ended, sessionID)
	}
	close(s.idle)
	s.mu.Unlock()
	for _, sessionID := range ended {
		s.logger.Warn(sessionRewriteStoppedLine, slog.String("session_id", sessionID))
	}
}

func logRewriteFailed(logger *logging.Logger, sessionID string, outcome session.RewriteOutcome, err error) {
	attrs := []slog.Attr{slog.String("session_id", sessionID), slog.String("outcome", rewriteFailure(outcome))}
	if err != nil {
		attrs = append(attrs, slog.String("error", err.Error()))
	}
	logger.Warn(sessionRewriteRetryLine, attrs...)
}

func rewriteFailure(outcome session.RewriteOutcome) string {
	switch outcome {
	case session.RewriteRefused:
		return "refused: another write of the entry landed between the read and the compare-and-swap"
	case session.RewriteAnswerLost:
		return "answer lost: the compare-and-swap may have landed"
	default:
		return "read failed: no compare-and-swap was sent"
	}
}
