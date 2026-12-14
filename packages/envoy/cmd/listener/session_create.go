package main

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
)

// sessionCreateGrace is how long a registration waits for the create of its session's consumer
// (consumerFor) before it answers without it, inside what is left of the registration's budget. A
// create the hub serves at once lands well inside it and is answered as one that landed. One that
// walks the stream for a start far back can take the hub seconds (nats-server v2.15.1's
// NumPendingMulti and LoadNextMsgMulti, server/filestore.go, hold the store's read lock across
// their block loads): that one lands in the background, and the registration is answered at the
// start it will land at.
const sessionCreateGrace = 500 * time.Millisecond

// repairAfterCreate names, for the log, the repair a create that landed after its registration
// answered makes (landCreate).
const repairAfterCreate = "create"

// sessionCreates is the session consumer creates that registrations sent (consumerFor): at most
// one per session at a time, from the registration that fixed its start until its landing steps
// have run (landCreate), and the start of each create that did not land, which the session's next
// registration creates again. Both are this listener's alone, as the session's lock is.
type sessionCreates struct {
	mu      sync.Mutex
	running map[string]*sessionCreate
	failed  map[string]failedCreate
	// work counts the creates sent off a registration's goroutine, which the shutdown waits for
	// before it drains the connection they run on (awaitCreates).
	work inflight
}

// sessionCreate is one create of a session's consumer sent by a registration.
type sessionCreate struct {
	// planned is the start the create was fixed at (bus.SessionConsumerCreate.Start): every
	// registration answered while the create runs is answered at it.
	planned bus.SessionConsumerStart
	// done is closed once start, mayHaveWritten and err hold the create's outcome.
	done           chan struct{}
	start          bus.SessionConsumerStart
	mayHaveWritten bool
	err            error
}

// failedCreate is a create that did not land: the start a registration was answered at, and why.
type failedCreate struct {
	start uint64
	cause string
}

// begin records c as sessionID's running create.
func (s *sessionCreates) begin(sessionID string, c *sessionCreate) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running == nil {
		s.running = map[string]*sessionCreate{}
	}
	s.running[sessionID] = c
}

// runningCreate is sessionID's create that has not run its landing steps yet, or nil.
func (s *sessionCreates) runningCreate(sessionID string) *sessionCreate {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running[sessionID]
}

// end takes c off the running creates, and reports whether it was still there: a create is ended
// once, by the registration that saw it land inside its grace or else by its own landing steps.
func (s *sessionCreates) end(sessionID string, c *sessionCreate) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running[sessionID] != c {
		return false
	}
	delete(s.running, sessionID)
	return true
}

// wait waits, within ctx, for sessionID's running create to have its outcome, and returns at once
// when none runs. It waits for the create's call alone and not for its landing steps, which take
// the session's lock its caller holds.
func (s *sessionCreates) wait(ctx context.Context, sessionID string) {
	if c := s.runningCreate(sessionID); c != nil {
		closedWithin(ctx, c.done)
	}
}

// failedStart is the start of sessionID's last create that did not land, if one did not.
func (s *sessionCreates) failedStart(sessionID string) (failedCreate, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	failed, ok := s.failed[sessionID]
	return failed, ok
}

// fail keeps start, the start a create of sessionID that did not land was answered at, for the
// session's next registration to create the consumer at.
func (s *sessionCreates) fail(sessionID string, start uint64, cause string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed == nil {
		s.failed = map[string]failedCreate{}
	}
	s.failed[sessionID] = failedCreate{start: start, cause: cause}
}

// forget drops sessionID's failed start: its consumer stands, or the session is gone.
func (s *sessionCreates) forget(sessionID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.failed, sessionID)
}

// sendCreate sends create, the create of sessionID's consumer its registration fixed, under the
// session's lock its caller holds, and waits for it within sessionCreateGrace and what is left of
// ctx, the registration's budget. It reports the create's outcome when it came within that wait,
// and otherwise landed false: the create goes on off the registration's goroutine, on a bound of
// its own, and its landing steps run once it has its outcome (landCreate). Once the shutdown has
// begun to wait for those creates (awaitCreates), the create is sent on ctx and waited for, as
// every create was before this wait existed.
func (m *sessionDelivery) sendCreate(ctx context.Context, d *listenerDeps, sessionID string, create *bus.SessionConsumerCreate) (c *sessionCreate, landed bool) {
	c = &sessionCreate{planned: create.Start, done: make(chan struct{})}
	m.creates.begin(sessionID, c)
	send := func(ctx context.Context) {
		c.start, c.mayHaveWritten, c.err = m.createConsumer(ctx, sessionID, create)
		close(c.done)
	}
	if !m.creates.work.TryGo(func() {
		ctx, cancel := clock.WithShownTimeout(m.clk(), context.Background(), m.registrationCallBudgetOr())
		send(ctx)
		cancel()
		m.landCreate(d, sessionID, c)
	}) {
		send(ctx)
	}
	graceCtx, cancel := clock.WithShownTimeout(m.clk(), ctx, sessionCreateGrace)
	defer cancel()
	if !closedWithin(graceCtx, c.done) {
		return c, false
	}
	return c, m.creates.end(sessionID, c)
}

// createConsumer sends create for sessionID, again while the hub answers it 503 err_code 10008
// within ctx (retryLeaderless), and answers the consumer it created. A create whose answer did not
// come back, one so answered and one that met a consumer another call created first may each have
// left the consumer standing, so the consumer is read once on a bound of its own: one that stands
// is the create's outcome, and err is then nil. mayHaveWritten reports a create answered 10008.
func (m *sessionDelivery) createConsumer(ctx context.Context, sessionID string, create *bus.SessionConsumerCreate) (bus.SessionConsumerStart, bool, error) {
	var start bus.SessionConsumerStart
	mayHaveWritten := false
	err := m.retryLeaderless(ctx, sessionID, func() (err error) {
		start, err = m.consumers.Create(ctx, create)
		mayHaveWritten = mayHaveWritten || errors.Is(err, bus.ErrConsumerWriteUnconfirmed)
		return err
	})
	if err == nil || (!mayHaveWritten && consumerCallAnswered(err) && !errors.Is(err, jetstream.ErrConsumerExists)) {
		return start, mayHaveWritten, err
	}
	readCtx, cancel := clock.WithShownTimeout(m.clk(), context.WithoutCancel(ctx), m.registrationCallBudgetOr())
	defer cancel()
	info, readErr := m.consumers.Info(readCtx, sessionID)
	if readErr != nil {
		return start, mayHaveWritten, err
	}
	// The consumer that stands has delivered nothing this listener knows of, so its floor is
	// taken as the sequence before its start: a repair that creates it again then skips nothing.
	found := create.Start
	found.CreatedAt, found.StartSeq, found.AckFloor = info.Created, info.Config.OptStartSeq, info.Config.OptStartSeq-1
	return found, mayHaveWritten, nil
}

// landCreate runs the landing steps of c, a create of sessionID's consumer that its registration
// answered without (sendCreate), under the session's lock, once the create has its outcome. A
// create the registration took inside its grace, or that a later one ended, has none to run.
//
// A create that landed makes the repair a registration makes once it has written the session's
// entry (repairRegistered), which that registration skipped while the create ran: it sets the
// newest interest row's filter, an unsubscribe or a later registration having changed the row
// meanwhile, and does nothing for a session the bucket no longer holds, a stop or a delete having
// run meanwhile. Then it starts the session's relay, which a restart made meanwhile left ended
// (sessionRelays.restart).
//
// A create that did not land keeps the start it was planned at, which its registration answered
// the session, and the session's next registration creates the consumer there (consumerFor) and
// says why in its answer's warnings. A relay restart does not create it: that start is no restart's
// pending start (bus.SessionConsumers.RestartAtFloor).
func (m *sessionDelivery) landCreate(d *listenerDeps, sessionID string, c *sessionCreate) {
	unlock := m.locks.lock(sessionID)
	defer unlock()
	if !m.creates.end(sessionID, c) {
		return
	}
	if c.err != nil {
		m.grantRefusal("create a session consumer", sessionID, c.err)
		m.creates.fail(sessionID, c.planned.StartSeq, c.err.Error())
		m.logger.Warn("session consumer create did not land after its registration answered; the session's next registration creates it at the start it was answered",
			slog.String("session_id", sessionID), slog.Uint64("consumer_start", c.planned.StartSeq),
			slog.Bool("may_have_written", c.mayHaveWritten), slog.String("error", c.err.Error()))
		return
	}
	m.granted()
	m.creates.forget(sessionID)
	m.logger.Info("session consumer create landed after its registration answered",
		slog.String("session_id", sessionID), slog.Uint64("consumer_start", c.start.StartSeq))
	ctx, cancel := clock.WithShownTimeout(m.clk(), context.Background(), sessionConsumerCallTimeout)
	defer cancel()
	m.repairRegistered(ctx, d, sessionID, c.start.AckFloor, repairAfterCreate)
	if m.relay != nil {
		m.relay.registered(sessionID, false, m.mark())
	}
}

// failedCreateWarning is the warning of a registration that creates its session's consumer again
// at the start an earlier create that did not land was answered (consumerFor).
func failedCreateWarning(failed failedCreate) string {
	return "the last create of this session's consumer did not land (" + failed.cause +
		"); this registration creates it again at the start that registration was answered"
}

// awaitCreates stops sending creates off a registration's goroutine and waits, within ctx, for
// those already sent (sendCreate). The shutdown calls it once the HTTP server has stopped, before
// it drains the session-consumer connection those creates run on. A create still running when ctx
// ends is left to the drain: its session's next registration, on whatever listener, finds the
// consumer or creates it.
func (m *sessionDelivery) awaitCreates(ctx context.Context) {
	if m == nil {
		return
	}
	m.creates.work.CloseAdmission()
	if !m.creates.work.wait(ctx) {
		m.logger.Warn("a session consumer create was still running at shutdown; the session's next registration finds the consumer or creates it")
	}
}
