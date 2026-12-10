package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
)

// The lines a rewrite of a session's entry writes at WARN, each naming the session: one for each
// attempt that fails, and one for each rewrite the stop ends before it landed, or that a cause
// asks for once the rewrites take no more (sessionRewrites.close).
const (
	sessionRewriteRetryLine   = "session entry rewrite failed; it is tried again"
	sessionRewriteStoppedLine = "session entry rewrite not made: the listener stopped"
)

// The waits of sessionRewrites between two attempts of one rewrite: the first after a failed
// attempt, doubling after each one that fails again up to the longest.
const (
	rewriteFirstWait   = time.Second
	rewriteLongestWait = 30 * time.Second
)

// sessionRewrites are the rewrites of a session's entry, unchanged, that a cause met on this
// listener for a session another listener may answer asks for (ask), so that listener's
// compare-and-swap at the revision it keeps is lost and it registers the session in full: each
// attempt is one call of session.SessionRegistry.RewriteUnchanged, whose compare-and-swap is
// counted on sent as it is sent, and an attempt that fails is tried again on clock's timers, after
// rewriteFirstWait, doubling up to rewriteLongestWait. A rewrite ends when a write lands with its
// answer or the entry is gone, since nothing then keeps the session, or when the stop ends it.
//
// It holds at most one pending rewrite for each session, removed when the rewrite ends: a cause
// for a session whose rewrite is between two attempts, or not yet begun, folds into it, since its
// next compare-and-swap is sent after that cause; one that comes while an attempt runs queues one
// attempt more, since that attempt's compare-and-swap may have been sent before the cause.
//
// Each rewrite runs on a context of its own, not a request's, which nothing ends at SIGTERM and
// which carries no deadline: an attempt waits for the bucket's connection while nats.go
// reconnects it, and its read and its compare-and-swap are each bounded by the bus's own wait,
// which is the attempt's own bound. The ordered stop (stopListener) tells the rewrites the stop
// has begun (stopping), so every wait between attempts ends at once and none is taken from then
// on, keeps taking rewrites until every work that can ask for one has ended, then takes no more
// (close) and waits for those held (await) before the main client's drain closes the bucket's
// connection; await's bound ends each rewrite still held, its attempt among them.
//
// A nil sessionRewrites takes no rewrite: every method does nothing.
type sessionRewrites struct {
	registry *session.SessionRegistry
	// clock arms the waits between a rewrite's attempts: the real clock in main, and a fake a test
	// moves itself.
	clock  clock.Clock
	sent   bus.Sent
	logger *logging.Logger

	// cut is closed by stopping, which ends every wait between attempts and every one after it.
	cut     chan struct{}
	cutOnce sync.Once

	// mu guards the fields below. pending is the rewrite of each session that has not ended; idle
	// is closed when pending empties, and made again when it takes a rewrite once more; closed
	// says close has run.
	mu      sync.Mutex
	pending map[string]*pendingRewrite
	idle    chan struct{}
	closed  bool
}

// pendingRewrite is one session's rewrite that has not ended. writing says an attempt runs, and
// again that a cause came while it ran. ctx is the context its attempts and waits run on, and
// cancel ends it once the rewrite has ended, or where await's bound ends the rewrite, which
// removes it from pending.
type pendingRewrite struct {
	writing bool
	again   bool
	ctx     context.Context
	cancel  context.CancelFunc
	// request, where set, is the context each attempt runs on in place of ctx.
	request context.Context
}

// newSessionRewrites is the rewrites of registry's entries, their waits armed on clk and their
// compare-and-swaps counted on sent, their lines written through logger.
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

// ask asks for a rewrite of sessionID's entry, and returns at once: the rewrite runs on a
// goroutine of its own. Once close has run, it writes the stop's line for sessionID instead.
func (s *sessionRewrites) ask(sessionID string) { s.askOn(nil, sessionID) }

// askOn is ask, each attempt of the rewrite run on request where it is set.
func (s *sessionRewrites) askOn(request context.Context, sessionID string) {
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
	p := &pendingRewrite{request: request}
	p.ctx, p.cancel = context.WithCancel(context.Background())
	s.pending[sessionID] = p
	s.mu.Unlock()
	go s.run(sessionID, p)
}

// run makes p, sessionID's rewrite, until it ends.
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

		attempt := p.ctx
		if p.request != nil {
			attempt = p.request
		}
		_, outcome, err := s.registry.RewriteUnchanged(attempt, sessionID, s.sent)

		s.mu.Lock()
		if s.pending[sessionID] != p {
			// await's bound ended the rewrite while the attempt ran, and wrote its line.
			s.mu.Unlock()
			return
		}
		p.writing = false
		// The attempt after a failed one is sent after every cause asked so far, so a cause that
		// came while the failed one ran asks for nothing more.
		again := p.again
		p.again = false
		ended := p.request != nil && p.request.Err() != nil
		if outcome == session.RewriteLanded || outcome == session.RewriteEntryGone || ended {
			if again && !ended {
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

// pause waits wait on the clock before p's next attempt, and not at all once stopping has run; it
// ends early at stopping, or when await's bound ends p.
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

// stopping tells the rewrites that the listener's stop has begun: every wait between two attempts
// ends at once, and an attempt that fails from then on is tried again with none. Rewrites are
// still taken until close.
func (s *sessionRewrites) stopping() {
	if s == nil {
		return
	}
	s.cutOnce.Do(func() { close(s.cut) })
}

// close stops taking rewrites: a cause that asks for one from then on is turned away with the
// stop's line, neither dropped unsaid nor kept waiting. The rewrites already held go on.
func (s *sessionRewrites) close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
}

// await waits until every rewrite held has ended, or ctx ends. Each rewrite still held when ctx
// ends is ended there, its attempt cancelled, with the stop's line naming its session.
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
		// Every rewrite ended as ctx did.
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

// logRewriteFailed writes the line of a failed attempt of sessionID's rewrite, which ended with
// outcome and err.
func logRewriteFailed(logger *logging.Logger, sessionID string, outcome session.RewriteOutcome, err error) {
	attrs := []slog.Attr{slog.String("session_id", sessionID), slog.String("outcome", rewriteFailure(outcome))}
	if err != nil {
		attrs = append(attrs, slog.String("error", err.Error()))
	}
	logger.Warn(sessionRewriteRetryLine, attrs...)
}

// rewriteFailure names how a failed attempt of a rewrite ended, for its line.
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
