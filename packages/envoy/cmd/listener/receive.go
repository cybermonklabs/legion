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
	lingerPoll                = 250 * time.Millisecond
	lingerMax                 = 3 * time.Second
	lingerUntaken             = 2 * leaseStandbyPoll
	handBackDrainWait         = 2 * time.Second
	handBackRelayWritesWait   = 250 * time.Millisecond
	handBackProbesWait        = handBackRelayWritesWait / 2
	handBackReleaseWait       = 2 * time.Second
	handBackClearWait         = 250 * time.Millisecond
	handBackReadWait          = 250 * time.Millisecond
	handBackMarkWait          = handBackClearWait
	handBackReadEvery         = 20 * time.Millisecond
	receiveFlushWait          = time.Second
	handBackMax               = inflightGrace + inflightCancelWait +
		max(lingerMax, receiveFlushWait+handBackRelayWritesWait+handBackReleaseWait+lingerUntaken+lingerPoll) +
		handBackDrainWait + handBackReadWait + handBackClearWait + handBackMarkWait
	receiveQueueCapacity = 2 * consumerMaxAckPending
)

var durableTakeoverAlarmAfterBuild string

var listenerDurableTakeoverAlarmAfter = listenerBuildDuration("durableTakeoverAlarmAfterBuild", durableTakeoverAlarmAfterBuild, durableTakeoverAlarmAfter)

type receiveConfig struct {
	settlePoll        time.Duration
	settleCap         time.Duration
	handBackSettleCap time.Duration
	durablePoll       time.Duration
	moveRetry         time.Duration
	alarmAfter        time.Duration
	alarmEvery        time.Duration
	inProgressEvery   time.Duration
	inflightGrace     time.Duration
	handBackDelay     time.Duration
	lingerPoll        time.Duration
	lingerMax         time.Duration
	lingerUntaken     time.Duration
	handBackRead      time.Duration
}

func productionReceiveConfig() receiveConfig {
	return receiveConfig{
		settlePoll:        settlePoll,
		settleCap:         consumerAckWait + settleMargin,
		handBackSettleCap: handBackDelay + settleMargin,
		durablePoll:       durablePoll,
		moveRetry:         10 * time.Second,
		alarmAfter:        listenerDurableTakeoverAlarmAfter,
		alarmEvery:        durableTakeoverAlarmEvery,
		inProgressEvery:   inProgressEvery,
		inflightGrace:     inflightGrace,
		handBackDelay:     handBackDelay,
		lingerPoll:        lingerPoll,
		lingerMax:         lingerMax,
		lingerUntaken:     lingerUntaken,
		handBackRead:      handBackReadWait,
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
	undecided                  *undecidedMessages
	unreadCopies               func() error
	bindings                   *bindEvidenceHolder
	handle                     durableHandler
	relays                     *sessionRelays
	consumerHolds              func(since time.Time) []uint64
	refused                    func(error)
	logger                     *logging.Logger
	timing                     receiveConfig
	observeSessionConsumerEnds func(context.Context) func()
}

type durableReceiver struct {
	durableReceiverOptions
	copyFailure receiveCopyFailure

	lease         atomic.Pointer[lease]
	joined        atomic.Pointer[lease]
	joinCtx       context.Context
	joinCancel    context.CancelFunc
	stopJoining   context.CancelFunc
	joinTried     chan struct{}
	adopted       leaseStatus
	reconnects    chan struct{}
	clientConn    atomic.Pointer[nats.Conn]
	subscribed    atomic.Pointer[termSubscription]
	reconnectedAt atomic.Int64
	loops         func(ctx context.Context) []<-chan struct{}
	rebindMu      sync.Mutex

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

func newDurableReceiver(options durableReceiverOptions, startLease *lease) *durableReceiver {
	if options.undecided == nil {
		panic("listener durable receiver built without its undecided-message count (undecided)")
	}
	r := &durableReceiver{
		durableReceiverOptions: options,
		reconnects:             make(chan struct{}, 1),
	}
	r.lease.Store(startLease)
	r.joinCtx, r.joinCancel = context.WithCancel(context.Background())
	r.clientConn.Store(options.client.Connection())
	return r
}

func (r *durableReceiver) join(l *lease) {
	r.joined.Store(l)
	r.joinCancel()
}

func (r *durableReceiver) startJoin(try func(ctx context.Context) *lease) {
	ctx, stop := context.WithCancel(context.Background())
	tried := make(chan struct{})
	r.mu.Lock()
	r.stopJoining, r.joinTried = stop, tried
	r.mu.Unlock()
	go func() {
		defer close(tried)
		defer stop()
		if l := try(ctx); l != nil {
			r.join(l)
		}
	}()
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
// the lease, so a standby takes it at its next poll, and keeps its subscription until the next
// holder receives (durableReceiver.handBack). It returns once that is done or ctx ends; a lease
// left unreleased at ctx's end is taken as an expired one. A loop that has already returned is read
// again at ctx's end (closedWithin), which a hand-back that ran to its bounds can have ended first,
// so a stop that did everything it owed does not report itself unfinished. The release here is the
// one that writes the record when the hand-back's own release outlasted its bound, and it writes
// the ack-wait debt that release recorded (lease.Release).
//
// A pod still trying to join its machine's lease (startJoin) has that try ended first, and Stop
// waits for it to return, within ctx, before it stops the receive loop: a join that completes
// after the stop began would otherwise take the record and renew it until the process exits,
// which leaves a standby to wait it out as an expired one. The try returns once its context ends,
// from a wait between two of its tries too, so no such wait spends ctx, and after at most the
// round of the lease it made that is in flight then, or that lease's first round when none had
// begun (startJoin, lease.Contend). A lease the try handed over before it returned is
// taken up by the receive loop, whose term then ends as any term of the lease does, or, when the
// loop did not take it up (join), is released here all the same.
func (r *durableReceiver) Stop(ctx context.Context) {
	r.mu.Lock()
	stop, done, stopJoining, joinTried := r.stop, r.done, r.stopJoining, r.joinTried
	r.stopBudget = ctx
	r.mu.Unlock()
	if stopJoining != nil {
		stopJoining()
		if !closedWithin(ctx, joinTried) {
			r.logger.Warn("listener lease join still running at shutdown; a lease it takes after this is left to expire")
		}
	}
	if stop != nil {
		stop()
		if !closedWithin(ctx, done) {
			r.logger.Warn("durable receive loop still settling at shutdown")
		}
	}
	l := r.lease.Load()
	if l == nil {
		l = r.joined.Load()
	}
	if l == nil {
		return
	}
	if err := l.Release(ctx); err != nil {
		r.logger.Warn("listener lease not released; a standby takes it once it expires", slog.String("error", err.Error()))
	}
	unbound := false
	if l.drainedBesideABinding() {
		readCtx, cancel := context.WithTimeout(ctx, r.timing.handBackRead)
		unbound = r.awaitsUnbound(readCtx)
		cancel()
	}
	clearCtx, cancel := context.WithTimeout(ctx, handBackClearWait)
	defer cancel()
	clear := l.clearDrained
	if unbound {
		clear = func(ctx context.Context) error { return l.Drained(ctx, true) }
	}
	if err := clear(clearCtx); err != nil {
		r.logger.Warn("listener lease subscription evidence not cleared after drain", slog.String("error", err.Error()))
	}
}

func (r *durableReceiver) awaitStopped(ctx context.Context) bool {
	r.mu.Lock()
	done := r.done
	r.mu.Unlock()
	return done == nil || closedWithin(ctx, done)
}

func (r *durableReceiver) copiesHeld() []uint64 {
	if r.consumerHolds == nil {
		return nil
	}
	return r.consumerHolds(time.Unix(0, r.reconnectedAt.Load()))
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

func (r *durableReceiver) standbyUnlessReceiving() {
	r.mu.Lock()
	if r.term == nil {
		r.state = receiveStandby
	}
	r.mu.Unlock()
}

func (r *durableReceiver) report() receiveReport {
	l := r.lease.Load()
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
	if r.lease.Load() == nil {
		refused := r.serve(ctx, ctx, leaseStatus{How: leaseTakenAbsent})
		if refused || (ctx.Err() != nil && !r.adopted.Holding) {
			return
		}
		r.lease.CompareAndSwap(nil, r.joined.Load())
		if r.adopted.Holding {
			served = r.adopted.Term
			if r.serveTerm(ctx, r.adopted, r.adopt) {
				return
			}
		}
	}
	l := r.lease.Load()
	for {
		if status := l.Status(); status.Holding && status.Term != served {
			served = status.Term
			if r.serveTerm(ctx, status, r.serve) {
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

func (r *durableReceiver) serveTerm(ctx context.Context, status leaseStatus, serve func(ctx, termCtx context.Context, status leaseStatus) bool) bool {
	l := r.lease.Load()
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
	return serve(ctx, termCtx, status)
}

func (r *durableReceiver) serve(ctx, termCtx context.Context, status leaseStatus) bool {
	return r.serveFrom(ctx, termCtx, status, r.serveOnce)
}

func (r *durableReceiver) serveFrom(ctx, termCtx context.Context, status leaseStatus, step func(ctx, termCtx context.Context, status leaseStatus) (again, stop bool)) bool {
	defer r.followCopies(termCtx)()
	for {
		again, stop := step(ctx, termCtx, status)
		if !again {
			return stop
		}
		status.StaleBinding, status.Settle = false, true
		step = r.serveOnce
	}
}

func (r *durableReceiver) serveOnce(ctx, termCtx context.Context, status leaseStatus) (again, stop bool) {
	defer r.standbyUnlessReceiving()
	defer r.succeeded()
	l := r.lease.Load()
	prepCtx := termCtx
	if l == nil {
		var cancel context.CancelFunc
		prepCtx, cancel = context.WithCancel(termCtx)
		defer cancel()
		defer context.AfterFunc(r.joinCtx, cancel)()
	}
	start := time.Now()
	settle := status.Settle
	beside, loggedBeside, loggedSettle := status.StaleBinding, false, false
	r.setState(receivePreparing)
	observeBeforeBind(prepCtx)
	if prepCtx.Err() != nil {
		return false, false
	}
	acquisition := r.bindings.acquire()
	defer acquisition.discard()
	if l != nil {
		acquisition.underLease(l.Status().Between, anotherBuildsDurable)
	}
	var info *nats.ConsumerInfo
	var subject string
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
		if info, err = r.prepare(prepCtx, durableRead, acquisition); err != nil {
			return false, r.abandon(err, status)
		}
		if info.PushBound {
			take.bound()
			if anotherBuildsDurable(info) {
				beside = false
				if l != nil {
					l.SetStaleBinding(status.Term, false)
				}
			}
		}
		if info.PushBound && !beside {
			if err := r.awaitUnbound(prepCtx, acquisition, take); err != nil {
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
		if info, err = r.prepare(prepCtx, durableRead, nil); err != nil {
			return false, r.abandon(err, status)
		}
		if info.PushBound {
			take.bound()
			if anotherBuildsDurable(info) {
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
		if subject, err = r.takeSubject(prepCtx, take, info); err != nil {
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
					slog.String("consumer", r.consumer), slog.String("lease", status.How.String()), slog.String("cap", hold.String()),
					slog.Bool("hand_back", status.HandBack()))
			}
		}
		attempt := time.Now()
		r.undecided.begin(info.NumAckPending, info.Delivered.Stream, attempt)
		if beside && l != nil && !status.HandBack() {
			l.SubscribedBeside(status.Term)
		}
		err = r.begin(termCtx, subject, hold, status.Term, acquisition)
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
			if clock.Real().Sleep(prepCtx, durableProbeConfirm) != nil {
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
		if clock.Real().Sleep(prepCtx, wait) != nil {
			return false, false
		}
	}
	r.mu.Lock()
	r.taking = nil
	r.mu.Unlock()
	if beside && l != nil && !status.HandBack() {
		go r.watchStandbyMark(termCtx, l, status.Term)
	}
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
	var joined <-chan struct{}
	if r.lease.Load() == nil {
		joined = r.joinCtx.Done()
	}
	finish := func(end func(context.Context)) {
		stopped := time.Now()
		stopLoops()
		end(ctx)
		waitLoops(r.logger, loops, stopped.Add(holderLoopsStopWait))
	}
	for {
		select {
		case <-termCtx.Done():
			finish(r.end)
			return false
		case <-t.leave:
			finish(r.end)
			return true
		case <-joined:
			if termCtx.Err() != nil {
				finish(r.end)
			} else {
				finish(r.joinTerm)
			}
			return false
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

func (r *durableReceiver) joinTerm(ctx context.Context) {
	l := r.joined.Load()
	status := l.Status()
	r.mu.Lock()
	if status.Holding {
		r.term.leaseTerm.Store(status.Term)
	}
	r.lease.Store(l)
	r.mu.Unlock()
	if status.Holding {
		r.adopted = status
		r.relays.setOwned(leaseRelayTerm(ctx, l, status.Term))
		r.logger.Info(leaseJoinedHolderLine,
			slog.String("consumer", r.consumer), slog.String("lease", status.How.String()), slog.Uint64("term", status.Term))
		return
	}
	r.logger.Info(leaseJoinedStandbyLine, slog.String("consumer", r.consumer), slog.String("active_instance", status.ActiveInstance))
	if l.StoodByForAnEarlierReceiver() {
		r.logger.Error(leaseJoinedBesideReceiverLine, slog.String("consumer", r.consumer), slog.String("active_instance", status.ActiveInstance))
	}
	decided := time.Now()
	ends := decided.Add(l.handOverWait())
	r.relays.clearOwned(func() time.Duration { return max(0, time.Until(ends)) })
	markCtx, cancel := context.WithTimeout(ctx, listenerStateRequestWait)
	if _, err := l.MarkStandby(markCtx); err != nil && ctx.Err() == nil {
		r.logger.Warn("standby mark not written; a holder that received beside this pod's binding restarts the session consumers at its cap instead",
			slog.String("consumer", r.consumer), slog.String("error", err.Error()))
	}
	cancel()
	_ = clock.Real().Sleep(ctx, time.Until(decided.Add(relayFormerSettle)))
	r.end(ctx)
}

func leaseRelayTerm(ctx context.Context, l *lease, term uint64) *relayTerm {
	status := l.Status()
	return &relayTerm{ctx: ctx,
		untilLoss:  func() time.Duration { return l.UntilLoss(term) },
		handedOver: func() time.Duration { return l.UntilHandedOver(term) },
		expired:    status.Term == term && status.How == leaseTakenExpired}
}

const (
	leaseJoinedHolderLine         = "listener lease joined: this pod took it and goes on receiving the durable on its subscription"
	leaseJoinedStandbyLine        = "listener lease joined: another pod holds it, so this pod stops delivering and stands by"
	leaseJoinedBesideReceiverLine = "listener delivered without a lease beside another pod that held the lease and received: both pods' relays may have acted on the same session consumers; run one pod per machine id while its NATS grant lacks the listener state bucket"
)

func (r *durableReceiver) watchStandbyMark(ctx context.Context, l *lease, term uint64) {
	failing := false
	for l.AwaitsStandbyMark(term) {
		marked, err := l.StandbyMarked(ctx, term)
		if marked {
			r.logger.Info("standby mark read: the pod beside this term's subscription stood by, so its relays restart session consumers relayFormerSettle from now",
				slog.String("consumer", r.consumer))
			return
		}
		if err != nil && ctx.Err() == nil && !failing {
			failing = true
			r.logger.Warn("standby mark unread; the relays wait to their cap", slog.String("consumer", r.consumer), slog.String("error", err.Error()))
		}
		if clock.Real().Sleep(ctx, r.timing.settlePoll) != nil {
			return
		}
	}
}

func (r *durableReceiver) adopt(ctx, termCtx context.Context, status leaseStatus) bool {
	return r.serveFrom(ctx, termCtx, status, r.adoptOnce)
}

func (r *durableReceiver) adoptOnce(ctx, termCtx context.Context, status leaseStatus) (again, stop bool) {
	l := r.lease.Load()
	r.mu.Lock()
	term, subject := r.term, r.term.subject
	term.bindCtx = termCtx
	r.mu.Unlock()
	l.SetDeliverSubject(subject)
	l.Subscribed(status.Term)
	if status.Settle {
		r.logger.Info(settleHoldLine,
			slog.String("consumer", r.consumer), slog.String("lease", status.How.String()), slog.String("cap", r.timing.settleCap.String()),
			slog.Bool("hand_back", status.HandBack()), slog.Bool("adopted", true))
		term.askSettle()
	}
	r.relays.setOwned(leaseRelayTerm(termCtx, l, status.Term))
	return r.receive(ctx, termCtx), false
}

const settleHoldLine = "listener lease term must settle; receiving at once and holding what arrives until the durable's outstanding messages are in hand"

func (r *durableReceiver) prepare(ctx context.Context, reach durableReach, acquisition *bindAcquisition) (*nats.ConsumerInfo, error) {
	failing := false
	refused := newRefusedBackoff(r.timing.durablePoll)
	for {
		attempt := time.Now()
		info, step, err := attemptListenerDurable(ctx, r.client, r.consumer, reach, acquisition, "")
		if err == nil {
			if failing {
				r.logger.Info("durable consumer read recovered", slog.String("consumer", r.consumer))
			}
			if l := r.lease.Load(); l != nil {
				l.SetDeliverSubject(info.Config.DeliverSubject)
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

func (r *durableReceiver) begin(termCtx context.Context, subject string, hold time.Duration, term uint64, acquisition *bindAcquisition) error {
	t := &receiveTerm{
		receiver:    r,
		subject:     subject,
		bindCtx:     termCtx,
		queue:       make(chan *nats.Msg, receiveQueueCapacity),
		unsettled:   map[*nats.Msg]struct{}{},
		closing:     make(chan struct{}),
		handled:     make(chan struct{}),
		stopped:     make(chan struct{}),
		leave:       make(chan struct{}),
		logger:      r.logger,
		hold:        hold,
		holding:     hold > 0,
		settleAsked: make(chan struct{}),
	}
	t.leaseTerm.Store(term)
	handling, cancel := context.WithCancelCause(context.Background())
	t.handling, t.cancel = context.WithValue(handling, durableReplyContextKey{}, t), cancel
	t.stopObserving = func() {}
	if r.observeSessionConsumerEnds != nil {
		t.stopObserving = r.observeSessionConsumerEnds(termCtx)
	}
	if err := r.subscribe(termCtx, t, subject, acquisition); err != nil {
		t.stopObserving()
		t.cancel(nil)
		return err
	}
	l := r.lease.Load()
	if l != nil {
		l.SetDeliverSubject(subject)
		l.Subscribed(term)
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
	relaying := &relayTerm{ctx: termCtx}
	if l != nil {
		relaying = leaseRelayTerm(termCtx, l, term)
	}
	r.relays.setOwned(relaying)
	if l != nil && acquisition != nil {
		l.relayedAfter(acquisition.between)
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
	own, termBindCtx := t.subject, t.bindCtx
	r.mu.Unlock()
	bindCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(termBindCtx, cancel)
	defer stop()
	defer cancel()
	observeBeforeBind(bindCtx)
	r.mu.Lock()
	if r.term != t || t.bindCtx != termBindCtx || termBindCtx.Err() != nil || bindCtx.Err() != nil {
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
	if !r.keepsDurable(t, conn, reconnects, info) {
		r.leaveDurable(t)
		return nil
	}
	if info, err = r.correctJudged(bindCtx, t, conn, reconnects, info); err != nil {
		if errors.Is(err, errDurableHeld) {
			return nil
		}
		return fmt.Errorf("correct the policy of the durable consumer: %w", err)
	}
	subject := info.Config.DeliverSubject
	r.mu.Lock()
	if r.term != t || t.bindCtx != termBindCtx || termBindCtx.Err() != nil || bindCtx.Err() != nil {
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
	if err := r.subscribe(bindCtx, t, subject, acquisition); err != nil {
		if errors.Is(err, errDurableHeld) {
			r.leaveDurable(t)
			return nil
		}
		return fmt.Errorf("subscribe to the durable's deliver subject: %w", err)
	}
	r.succeeded()
	r.mu.Lock()
	t.rebinding = nil
	l, term := r.lease.Load(), t.leaseTerm.Load()
	r.mu.Unlock()
	if l != nil {
		l.SetDeliverSubject(subject)
		l.Subscribed(term)
	}
	r.logger.Info("durable resubscribed", slog.String("consumer", r.consumer), slog.String("deliver_subject", subject))
	return nil
}

func (r *durableReceiver) subscribe(ctx context.Context, t *receiveTerm, subject string, acquisition *bindAcquisition) error {
	conn := r.clientConn.Load()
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
		return conn.Subscribe(subject, r.client.OwnMessages(conn, bus.Stream, r.consumer, intake))
	})
	var reconnects uint64
	if err == nil {
		if reconnects, err = receiveReconnects(ctx, conn); err == nil {
			err = r.claimDurable(ctx, subject)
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
