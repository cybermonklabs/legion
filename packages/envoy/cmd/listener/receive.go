package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	durableTakeoverAlarmLine  = "lease holder cannot deliver from the durable"
	durableTakeoverAlarmAfter = 135 * time.Second
	durableTakeoverAlarmEvery = 5 * time.Minute
	durablePoll               = time.Second
	inProgressEvery           = 2 * time.Second
	inflightGrace             = 3 * time.Second
	inflightCancelWait        = time.Second
	durableGrantRefusedLine   = "durable consumer refused by the NATS grant; retrying"
	holderLoopsStopWait       = 5 * time.Second
	settlePoll                = 250 * time.Millisecond
	settleMargin              = time.Second
	handBackDelay             = 2 * time.Second
	handBackNaksMax           = 3
	handBackDrainWait         = 2 * time.Second
	handBackRelayWritesWait   = 250 * time.Millisecond
	handBackReleaseWait       = 2 * time.Second
	handBackClearWait         = 250 * time.Millisecond
	handBackReadWait          = 250 * time.Millisecond
	receiveFlushWait          = time.Second
	handBackMax               = inflightGrace + inflightCancelWait + receiveFlushWait + handBackRelayWritesWait + handBackReleaseWait + handBackDrainWait + handBackReadWait + handBackClearWait
	receiveQueueCapacity      = 2 * consumerMaxAckPending
)

var durableTakeoverAlarmAfterBuild string

var listenerDurableTakeoverAlarmAfter = listenerBuildDuration("durableTakeoverAlarmAfterBuild", durableTakeoverAlarmAfterBuild, durableTakeoverAlarmAfter)

type receiveConfig struct {
	settlePoll      time.Duration
	settleCap       time.Duration
	durablePoll     time.Duration
	moveRetry       time.Duration
	alarmAfter      time.Duration
	alarmEvery      time.Duration
	inProgressEvery time.Duration
	inflightGrace   time.Duration
	handBackDelay   time.Duration
}

func productionReceiveConfig() receiveConfig {
	return receiveConfig{
		settlePoll:      settlePoll,
		settleCap:       consumerAckWait + settleMargin,
		durablePoll:     durablePoll,
		moveRetry:       10 * time.Second,
		alarmAfter:      listenerDurableTakeoverAlarmAfter,
		alarmEvery:      durableTakeoverAlarmEvery,
		inProgressEvery: inProgressEvery,
		inflightGrace:   inflightGrace,
		handBackDelay:   handBackDelay,
	}
}

type receiveState int

const (
	receiveStandby receiveState = iota
	receivePreparing
	receiveAwaitingBinding
	receiveActive
)

func (s receiveState) String() string {
	switch s {
	case receivePreparing:
		return listenerwire.ReceivePreparing
	case receiveAwaitingBinding:
		return listenerwire.ReceiveAwaitingBinding
	case receiveActive:
		return "receiving"
	default:
		return "standby"
	}
}

type receiveReport struct {
	State             receiveState
	Subject           string
	SubscriptionValid bool
	NoLease           bool
	Lease             leaseStatus
	Deliverer         bool
	Failing           time.Duration
	FailingReason     string
	Stuck             bool
	Refused           bool
}

type durableReceiverOptions struct {
	client                     *bus.Client
	consumer                   string
	lease                      *lease
	undecided                  *undecidedMessages
	unreadCopies               func() error
	bindings                   *bindEvidenceHolder
	handle                     durableHandler
	relays                     *sessionRelays
	refused                    func(error)
	logger                     *logging.Logger
	timing                     receiveConfig
	observeSessionConsumerEnds func(context.Context) func()
}

type durableReceiver struct {
	durableReceiverOptions
	copyFailure receiveCopyFailure

	reconnects chan struct{}
	clientConn atomic.Pointer[nats.Conn]
	subscribed atomic.Pointer[termSubscription]
	loops      func(ctx context.Context) []<-chan struct{}
	rebindMu   sync.Mutex

	mu             sync.Mutex
	state          receiveState
	term           *receiveTerm
	stop           context.CancelFunc
	done           chan struct{}
	stopBudget     context.Context
	failingSince   time.Time
	failingReason  string
	failingRefused bool
	failAlarm      alarmThrottle
	taking         *durableTake
}

func newDurableReceiver(options durableReceiverOptions) *durableReceiver {
	if options.undecided == nil {
		panic("listener durable receiver built without its undecided-message count (undecided)")
	}
	r := &durableReceiver{
		durableReceiverOptions: options,
		reconnects:             make(chan struct{}, 1),
	}
	r.clientConn.Store(options.client.Connection())
	return r
}

// Start runs the receive loop until Stop, each term of it running loops (receive). Start is called
// once; the lease, when there is one, is started by the caller.
func (r *durableReceiver) Start(loops func(ctx context.Context) []<-chan struct{}) {
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	r.loops = loops
	r.mu.Lock()
	r.stop, r.done = stop, done
	r.mu.Unlock()
	go func() {
		defer close(done)
		r.run(ctx)
	}()
}

// Stop ends receiving in the shutdown's order: the holder-only loops are told to stop, the
// handler takes no more messages, the message in hand gets inflightGrace before its handling is
// cancelled, and a holder hands every message it has not handled back to the next one, releases
// the lease, so a standby takes it at its next poll (durableReceiver.handBack). It returns once
// that is done or ctx ends; a lease left unreleased at ctx's end is taken as an expired one. A
// loop that has already returned is read again at ctx's end (closedWithin), which a hand-back that
// ran to its bounds can have ended first, so a stop that did everything it owed does not report
// itself unfinished. The release here is the one that writes the record when the hand-back's own
// release outlasted its bound.
func (r *durableReceiver) Stop(ctx context.Context) {
	r.mu.Lock()
	stop, done := r.stop, r.done
	r.stopBudget = ctx
	r.mu.Unlock()
	if stop != nil {
		stop()
		if !closedWithin(ctx, done) {
			r.logger.Warn("durable receive loop still settling at shutdown")
		}
	}
	l := r.lease
	if l == nil {
		return
	}
	if err := l.Release(ctx); err != nil {
		r.logger.Warn("listener lease not released; a standby takes it once it expires", slog.String("error", err.Error()))
	}
	clearCtx, cancel := context.WithTimeout(ctx, handBackClearWait)
	defer cancel()
	if err := l.clearDrained(clearCtx); err != nil {
		r.logger.Warn("listener lease subscription evidence not cleared after drain", slog.String("error", err.Error()))
	}
}

type termSubscription struct {
	conn *nats.Conn
}

func (r *durableReceiver) receiveUp() bool {
	connected := r.client.ConnectedConn()
	if connected == nil || r.clientConn.Load() != connected {
		return false
	}
	subscribed := r.subscribed.Load()
	return subscribed == nil || subscribed.conn == connected
}

func (r *durableReceiver) setState(state receiveState) {
	r.mu.Lock()
	r.state = state
	r.mu.Unlock()
}

func (r *durableReceiver) report() receiveReport {
	l := r.lease
	r.mu.Lock()
	report := receiveReport{State: r.state, NoLease: l == nil}
	if t := r.term; t != nil {
		report.Subject = t.subject
		report.SubscriptionValid = t.liveOn(r.clientConn.Load())
	}
	if !r.failingSince.IsZero() {
		report.Failing = time.Since(r.failingSince)
		report.FailingReason = r.failingReason
		report.Stuck = report.Failing >= r.timing.alarmAfter
		report.Refused = r.failingRefused
	}
	r.mu.Unlock()
	if report.FailingReason == "" {
		report.Failing, report.FailingReason = r.copyFailure.status(time.Now())
	}
	if l == nil {
		report.Deliverer = true
		return report
	}
	status := l.Status()
	report.Lease = status
	report.Deliverer = status.Holding ||
		status.ActiveInstance == "" || status.ActiveInstance == l.instance
	return report
}

func (r *durableReceiver) run(ctx context.Context) {
	defer r.followConnection(ctx)()
	var served uint64
	if r.lease == nil {
		r.serve(ctx, ctx, leaseStatus{How: leaseTakenAbsent})
		return
	}
	l := r.lease
	for {
		if status := l.Status(); status.Holding && status.Term != served {
			served = status.Term
			if r.serveTerm(ctx, status) {
				return
			}
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-l.Changes():
		case <-r.reconnects:
		}
	}
}

func (r *durableReceiver) serveTerm(ctx context.Context, status leaseStatus) bool {
	l := r.lease
	termCtx, cancel := context.WithCancel(ctx)
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		for {
			now := l.Status()
			if !now.Holding || now.Term != status.Term {
				cancel()
				return
			}
			expiry := time.NewTimer(max(now.ValidUntil.Sub(l.now()), 0))
			select {
			case <-termCtx.Done():
				expiry.Stop()
				return
			case <-l.Changes():
			case <-expiry.C:
			}
			expiry.Stop()
		}
	}()
	defer func() {
		cancel()
		<-watched
	}()
	return r.serve(ctx, termCtx, status)
}

func (r *durableReceiver) serve(ctx, termCtx context.Context, status leaseStatus) bool {
	defer r.followCopies(termCtx)()
	for {
		again, stop := r.serveOnce(ctx, termCtx, status)
		if !again {
			return stop
		}
		status.StaleBinding, status.Settle = false, true
	}
}

func (r *durableReceiver) serveOnce(ctx, termCtx context.Context, status leaseStatus) (again, stop bool) {
	defer r.setState(receiveStandby)
	defer r.succeeded()
	l := r.lease
	start := time.Now()
	settle := status.Settle
	beside, loggedBeside, loggedSettle := status.StaleBinding, false, false
	r.setState(receivePreparing)
	observeBeforeBind(termCtx)
	if termCtx.Err() != nil {
		return false, false
	}
	acquisition := r.bindings.acquire()
	defer acquisition.discard()
	if l != nil {
		acquisition.underLease(l.Status().Between, func(info *nats.ConsumerInfo) bool {
			foreign, err := anotherBuildsDurable(r.client, r.consumer, info)
			return err == nil && foreign
		})
	}
	var info *nats.ConsumerInfo
	var name, subject string
	take := &durableTake{start: start}
	r.mu.Lock()
	r.taking = take
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.taking = nil
		r.mu.Unlock()
	}()
	refused := newRefusedBackoff(r.timing.durablePoll)
	for {
		var err error
		if info, err = r.prepare(termCtx, durableRead, acquisition); err != nil {
			return false, r.abandon(err, status)
		}
		if info.PushBound {
			take.bound()
			foreign, err := anotherBuildsDurable(r.client, r.consumer, info)
			if err != nil {
				return false, r.abandon(fmt.Errorf("%w: %w", errListenerDurableRefused, err), status)
			}
			if foreign {
				beside = false
				if l != nil {
					l.SetStaleBinding(status.Term, false)
				}
			}
		}
		if info.PushBound && !beside {
			if err := r.awaitUnbound(termCtx, acquisition, take); err != nil {
				return false, r.abandon(err, status)
			}
			continue
		}
		if !info.PushBound {
			beside = false
			if l != nil {
				l.SetStaleBinding(status.Term, false)
			}
		}
		if info.PushBound && !loggedBeside {
			loggedBeside = true
			r.logger.Info("durable still push-bound by an earlier lease holder; receiving beside it", slog.String("consumer", r.consumer))
		}
		r.setState(receivePreparing)
		if info, err = r.prepare(termCtx, durableRead, nil); err != nil {
			return false, r.abandon(err, status)
		}
		if info.PushBound {
			take.bound()
			foreign, err := anotherBuildsDurable(r.client, r.consumer, info)
			if err != nil {
				return false, r.abandon(fmt.Errorf("%w: %w", errListenerDurableRefused, err), status)
			}
			if foreign {
				beside = false
				if l != nil {
					l.SetStaleBinding(status.Term, false)
				}
			}
		}
		if !info.PushBound {
			beside = false
			if l != nil {
				l.SetStaleBinding(status.Term, false)
			}
		}
		if info.PushBound && !beside {
			continue
		}
		if name, subject, err = r.takeSubject(termCtx, take, info); err != nil {
			return false, r.abandon(err, status)
		}
		if subject == "" {
			continue
		}
		settle = status.Settle || l != nil && info.NumAckPending > 0
		var hold time.Duration
		if settle {
			hold = r.timing.settleCap
			if l != nil {
				l.Unsettle(status.Term)
			}
			if !loggedSettle {
				loggedSettle = true
				r.logger.Info(settleHoldLine,
					slog.String("consumer", r.consumer), slog.String("lease", status.How.String()), slog.String("cap", hold.String()))
			}
		}
		attempt := time.Now()
		r.undecided.begin(info.NumAckPending, info.Delivered.Stream, attempt)
		err = r.begin(termCtx, name, subject, hold, status.Term, acquisition)
		if err == nil {
			r.succeeded()
			break
		}
		if errors.Is(err, errDurableHeld) {
			var held *durableClaimHeld
			if errors.As(err, &held) && held.unbound {
				if take.refused.IsZero() {
					take.refused = time.Now()
				}
			} else {
				take.bound()
			}
			r.overdue(take, err.Error())
			if clock.Real().Sleep(termCtx, durableProbeConfirm) != nil {
				return false, false
			}
			continue
		}
		wait := r.timing.durablePoll
		switch {
		case errors.Is(err, bus.ErrSubscriptionRefused):
			wait = refused.take()
			r.logger.Error(durableGrantRefusedLine, slog.String("consumer", r.consumer),
				slog.String("subject", subject), slog.String("error", err.Error()), slog.String("retry_in", wait.String()))
		case errors.Is(err, bus.ErrPublishDenied):
			wait = refused.take()
			r.logger.Error(durableGrantRefusedLine, slog.String("consumer", r.consumer),
				slog.String("subject", refusedSubject(err)), slog.String("error", err.Error()), slog.String("retry_in", wait.String()))
		default:
			r.logger.Warn("durable subscribe failed; retrying", slog.String("consumer", r.consumer), slog.String("error", err.Error()))
		}
		r.overdue(take, fmt.Errorf("subscribe to the durable's deliver subject: %w", err).Error())
		if r.failed(attempt, fmt.Errorf("subscribe to the durable's deliver subject: %w", err)) {
			return false, r.abandon(errDurableStuck, status)
		}
		if clock.Real().Sleep(termCtx, wait) != nil {
			return false, false
		}
	}
	r.mu.Lock()
	r.taking = nil
	r.mu.Unlock()
	taken := "unavailable"
	if l != nil {
		taken = status.How.String()
	}
	r.logger.Info("durable receiving",
		slog.String("consumer", r.consumer),
		slog.String("deliver_subject", subject),
		slog.String("lease", taken),
		slog.Int64("waited_ms", time.Since(start).Milliseconds()),
		slog.Bool("settle", settle),
	)
	return r.receive(ctx, termCtx), false
}

func (r *durableReceiver) receive(ctx, termCtx context.Context) (again bool) {
	r.mu.Lock()
	t := r.term
	r.mu.Unlock()
	loopsCtx, stopLoops := context.WithCancel(context.Background())
	var loops []<-chan struct{}
	if r.loops != nil {
		loops = r.loops(loopsCtx)
	}
	var retry <-chan time.Time
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	refused := newRefusedBackoff(r.timing.durablePoll)
	end := func() {
		stopped := time.Now()
		stopLoops()
		r.end(ctx)
		waitLoops(r.logger, loops, stopped.Add(holderLoopsStopWait))
	}
	for {
		select {
		case <-termCtx.Done():
			end()
			return false
		case <-t.leave:
			end()
			return true
		case <-r.reconnects:
		case <-retry:
		}
		if timer != nil {
			timer.Stop()
		}
		retry = nil
		if wait := r.repair(termCtx, &refused); wait > 0 {
			if timer == nil {
				timer = time.NewTimer(wait)
			} else {
				timer.Reset(wait)
			}
			retry = timer.C
		} else {
			refused = newRefusedBackoff(r.timing.durablePoll)
		}
	}
}

const settleHoldLine = "listener lease term must settle; receiving at once and holding what arrives until the durable's outstanding messages are in hand"

func (r *durableReceiver) prepare(ctx context.Context, reach durableReach, acquisition *bindAcquisition) (*nats.ConsumerInfo, error) {
	failing := false
	refused := newRefusedBackoff(r.timing.durablePoll)
	var sentinel string
	sentinelChanged := func(err error) {
		reason, _ := sentinelRefusal(err)
		if reason == sentinel {
			return
		}
		if reason == "" {
			r.logger.Info("the selection bucket's sentinel no longer refuses the listener's durable",
				slog.String("bucket", consumernames.SessionBucket), slog.String("key", consumernames.SentinelKey), slog.String("was", sentinel))
		} else {
			r.logger.Error("the listener's durable waits on the selection bucket's sentinel",
				slog.String("bucket", consumernames.SessionBucket), slog.String("key", consumernames.SentinelKey),
				slog.String("reason", reason), slog.String("error", err.Error()))
		}
		sentinel = reason
	}
	for {
		attempt := time.Now()
		info, step, err := attemptListenerDurable(ctx, r.client, r.consumer, reach, acquisition, "")
		sentinelChanged(err)
		if err == nil {
			if failing {
				r.logger.Info("durable consumer read recovered", slog.String("consumer", r.consumer))
			}
			if r.lease != nil {
				r.lease.SetDeliverSubject(info.Config.DeliverSubject)
			}
			return info, nil
		}
		if errors.Is(err, errListenerDurableRefused) {
			return nil, err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		err = fmt.Errorf("%s the durable consumer: %w", step, err)
		wait := r.timing.durablePoll
		switch {
		case errors.Is(err, bus.ErrPublishDenied):
			wait = refused.take()
			r.logger.Error(durableGrantRefusedLine,
				slog.String("consumer", r.consumer),
				slog.String("subject", refusedSubject(err)),
				slog.String("error", err.Error()),
				slog.String("retry_in", wait.String()))
		case !failing:
			line := "durable consumer preparation failed; retrying"
			if step == "read" {
				line = "durable consumer read failed; retrying"
			}
			r.logger.Warn(line, slog.String("consumer", r.consumer), slog.String("step", step), slog.String("error", err.Error()))
		}
		failing = true
		if r.failed(attempt, err) {
			return nil, errDurableStuck
		}
		if err := clock.Real().Sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

func (r *durableReceiver) awaitUnbound(ctx context.Context, acquisition *bindAcquisition, take *durableTake) error {
	r.setState(receiveAwaitingBinding)
	r.logger.Info("durable is push-bound by a subscriber without the lease; waiting for its binding to end",
		slog.String("consumer", r.consumer))
	start := time.Now()
	for {
		if err := clock.Real().Sleep(ctx, r.timing.durablePoll); err != nil {
			return err
		}
		info, err := r.prepare(ctx, durableRead, acquisition)
		if err != nil {
			return err
		}
		r.succeeded()
		if !info.PushBound {
			r.logger.Info("durable push binding ended", slog.String("consumer", r.consumer), slog.Int64("waited_ms", time.Since(start).Milliseconds()))
			return nil
		}
		r.overdue(take, "another subscriber holds the durable's push binding")
	}
}

func (r *durableReceiver) begin(termCtx context.Context, name, subject string, hold time.Duration, term uint64, acquisition *bindAcquisition) error {
	t := &receiveTerm{
		receiver:  r,
		subject:   subject,
		bindCtx:   termCtx,
		queue:     make(chan *nats.Msg, receiveQueueCapacity),
		unsettled: map[*nats.Msg]struct{}{},
		closing:   make(chan struct{}),
		handled:   make(chan struct{}),
		stopped:   make(chan struct{}),
		leave:     make(chan struct{}),
		logger:    r.logger,
		hold:      hold,
		leaseTerm: term,
		holding:   hold > 0,
	}
	handling, cancel := context.WithCancelCause(context.Background())
	t.handling, t.cancel = context.WithValue(handling, durableReplyContextKey{}, t), cancel
	t.stopObserving = func() {}
	if r.observeSessionConsumerEnds != nil {
		t.stopObserving = r.observeSessionConsumerEnds(termCtx)
	}
	if err := r.subscribe(termCtx, t, name, subject, acquisition); err != nil {
		t.stopObserving()
		t.cancel(nil)
		return err
	}
	if r.lease != nil {
		r.lease.SetDeliverSubject(subject)
		r.lease.Subscribed(term)
	}
	r.mu.Lock()
	if err := termCtx.Err(); err != nil {
		_ = t.sub.Unsubscribe()
		r.subscribed.Store(nil)
		r.mu.Unlock()
		t.stopObserving()
		t.cancel(nil)
		return err
	}
	r.term, r.state = t, receiveActive
	r.mu.Unlock()
	r.relays.setOwned(true)
	if r.lease != nil && acquisition != nil {
		r.lease.relayedAfter(acquisition.between)
	}
	go t.handle(r)
	go t.keepAlive(r.timing.inProgressEvery)
	return nil
}

func (r *durableReceiver) repair(ctx context.Context, refused *refusedBackoff) time.Duration {
	r.mu.Lock()
	t, conn := r.term, r.clientConn.Load()
	stale := t != nil && !t.liveOn(conn)
	r.mu.Unlock()
	if t == nil {
		return 0
	}
	if !stale {
		return r.repairInPlace(ctx, t, conn)
	}
	attempt := time.Now()
	err := r.resubscribe(ctx)
	switch {
	case err == nil || ctx.Err() != nil:
		return 0
	case grantRefused(err):
		r.mu.Lock()
		if r.term == t {
			r.subscribed.Store(&termSubscription{conn: conn})
		}
		r.mu.Unlock()
		wait := refused.take()
		r.logger.Error(durableGrantRefusedLine, slog.String("consumer", r.consumer),
			slog.String("subject", refusedSubject(err)), slog.String("error", err.Error()), slog.String("retry_in", wait.String()))
		r.failed(attempt, err)
		return wait
	case errors.Is(err, bus.ErrMarkerUnread):
		r.logger.Warn("durable resubscribe waits for the cutover marker; retrying", slog.String("consumer", r.consumer), slog.String("error", err.Error()))
		r.failed(attempt, err)
		return r.timing.durablePoll
	}
	r.logger.Warn("durable resubscribe failed; retrying", slog.String("consumer", r.consumer), slog.String("error", err.Error()))
	r.failed(attempt, err)
	return r.timing.durablePoll
}

func (r *durableReceiver) resubscribe(ctx context.Context) error {
	r.rebindMu.Lock()
	defer r.rebindMu.Unlock()
	r.mu.Lock()
	t := r.term
	if t == nil {
		r.mu.Unlock()
		return nil
	}
	own := t.subject
	r.mu.Unlock()
	bindCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(t.bindCtx, cancel)
	defer stop()
	defer cancel()
	observeBeforeBind(bindCtx)
	if err := openDurableMarker(bindCtx, r.client); err != nil {
		return fmt.Errorf("subscribe to the durable consumer: %w", err)
	}
	r.mu.Lock()
	if r.term != t || t.bindCtx.Err() != nil || bindCtx.Err() != nil {
		r.mu.Unlock()
		return nil
	}
	acquisition := r.bindings.acquire()
	t.rebinding = acquisition
	r.mu.Unlock()
	defer acquisition.discard()
	conn := r.clientConn.Load()
	reconnects, err := receiveReconnects(bindCtx, conn)
	if err != nil {
		return err
	}
	info, step, err := attemptListenerDurable(bindCtx, r.client, r.consumer, durableRead, acquisition, own)
	if err != nil {
		return fmt.Errorf("%s the durable consumer: %w", step, err)
	}
	keep, err := r.keepsDurable(t, conn, reconnects, info)
	if err != nil {
		return err
	}
	if !keep {
		r.leaveDurable(t)
		return nil
	}
	if info, err = r.correctJudged(bindCtx, t, conn, reconnects, info); err != nil {
		if errors.Is(err, errDurableHeld) {
			return nil
		}
		return fmt.Errorf("correct the policy of the durable consumer: %w", err)
	}
	if err := r.client.MarkerUnread(); err != nil {
		return fmt.Errorf("subscribe to the durable consumer: %w", err)
	}
	subject := info.Config.DeliverSubject
	r.mu.Lock()
	if r.term != t || t.bindCtx.Err() != nil || bindCtx.Err() != nil {
		r.mu.Unlock()
		return nil
	}
	old := t.sub
	t.sub, t.judgedOn = nil, nil
	r.subscribed.Store(&termSubscription{})
	r.mu.Unlock()
	if old != nil {
		_ = old.Unsubscribe()
	}
	if err := r.subscribe(bindCtx, t, info.Name, subject, acquisition); err != nil {
		if errors.Is(err, errDurableHeld) {
			r.leaveDurable(t)
			return nil
		}
		return fmt.Errorf("subscribe to the durable's deliver subject: %w", err)
	}
	r.succeeded()
	r.mu.Lock()
	t.rebinding = nil
	r.mu.Unlock()
	if r.lease != nil {
		r.lease.SetDeliverSubject(subject)
		r.lease.Subscribed(t.leaseTerm)
	}
	r.logger.Info("durable resubscribed", slog.String("consumer", r.consumer), slog.String("deliver_subject", subject))
	return nil
}

func (r *durableReceiver) subscribe(ctx context.Context, t *receiveTerm, name, subject string, acquisition *bindAcquisition) error {
	conn := r.clientConn.Load()
	if err := openDurableMarker(ctx, r.client); err != nil {
		return err
	}
	r.mu.Lock()
	current := r.term
	r.mu.Unlock()
	intake := t.intake
	if acquisition != nil {
		ready := make(chan struct{})
		defer close(ready)
		intake = func(msg *nats.Msg) {
			<-ready
			t.intake(msg)
		}
	}
	sub, err := r.client.SubscribeAccepted(ctx, func() *nats.Conn { return conn }, subject, func() (*nats.Subscription, error) {
		return conn.Subscribe(subject, r.client.OwnMessages(conn, bus.Stream, name, intake))
	})
	var reconnects uint64
	if err == nil {
		if reconnects, err = receiveReconnects(ctx, conn); err == nil {
			err = r.claimDurable(ctx, name, subject)
		}
	}
	if err != nil {
		if sub != nil {
			_ = sub.Unsubscribe()
		}
		return err
	}
	r.mu.Lock()
	select {
	case <-t.leave:
		r.mu.Unlock()
		_ = sub.Unsubscribe()
		return errDurableHeld
	default:
	}
	if r.term != current || ctx.Err() != nil || t.bindCtx.Err() != nil || r.clientConn.Load() != conn {
		r.mu.Unlock()
		_ = sub.Unsubscribe()
		if err := ctx.Err(); err != nil {
			return err
		}
		return nats.ErrConnectionClosed
	}
	t.sub, t.conn, t.subject = sub, conn, subject
	t.judgedOn, t.judgedReconnects = conn, reconnects
	r.subscribed.Store(&termSubscription{conn: conn})
	r.mu.Unlock()
	acquisition.bound(subject)
	return nil
}

func (t *receiveTerm) liveOn(conn *nats.Conn) bool {
	return t.sub != nil && t.sub.IsValid() && t.conn == conn
}

func (report receiveReport) deliversHere(info *nats.ConsumerInfo) bool {
	return info.PushBound && info.Config.DeliverSubject == report.Subject
}

func (r *durableReceiver) probe(ctx context.Context) error {
	for read := range 2 {
		if read > 0 && clock.Real().Sleep(ctx, durableProbeConfirm) != nil {
			return nil
		}
		r.mu.Lock()
		t, conn, active, refused := r.term, r.clientConn.Load(), r.state == receiveActive, r.failingRefused
		r.mu.Unlock()
		if !active || refused {
			return nil
		}
		reconnects, err := receiveReconnects(ctx, conn)
		if err != nil {
			return nil
		}
		info, err := listenerDurable(ctx, r.client, r.consumer)
		switch {
		case errors.Is(err, errListenerDurableRefused):
			return err
		case err != nil:
			return nil
		case info == nil:
			return nats.ErrConsumerNotFound
		}
		report := r.report()
		if report.State != receiveActive {
			return nil
		}
		if report.SubscriptionValid && report.deliversHere(info) {
			err = r.correctReceived(ctx, t, conn, reconnects, info)
			if read == 0 && errors.Is(err, bus.ErrMarkerUnread) {
				if err = openDurableMarker(ctx, r.client); err == nil {
					continue
				}
			}
			return err
		}
	}
	return errDurableUnbound
}

func waitLoops(logger *logging.Logger, loops []<-chan struct{}, deadline time.Time) {
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	for _, done := range loops {
		if !closedWithin(ctx, done) {
			logger.Warn("a holder-only loop was still running when receiving ended")
			return
		}
	}
}
