package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	leaseRenewEvery  = time.Second
	leaseTTL         = 5 * time.Second
	leaseMargin      = time.Second
	leaseStandbyPoll = 500 * time.Millisecond
)

// leaseReceiveLost must stay well above the time a short loss of the link takes: the loss, the
// longest wait for a redial after it (listenerRedialMax) and the connect.
const leaseReceiveLost = 3 * time.Second

// leaseRetryEvery is the wait after a renewal that failed inside the validity. The holder's last full interval can end 1 s
// before its validity does, so a retry after leaseRenewEvery could miss a link that is back in time.
const leaseRetryEvery = 100 * time.Millisecond

type leaseConfig struct {
	renewEvery  time.Duration
	ttl         time.Duration
	margin      time.Duration
	standbyPoll time.Duration
	receiveLost time.Duration
}

func productionLeaseConfig() leaseConfig {
	return leaseConfig{
		renewEvery:  leaseRenewEvery,
		ttl:         leaseTTL,
		margin:      leaseMargin,
		standbyPoll: leaseStandbyPoll,
		receiveLost: leaseReceiveLost,
	}
}

type leaseAcquisition int

const (
	leaseTakenAbsent leaseAcquisition = iota + 1
	leaseTakenReleased
	leaseTakenExpired
)

func (a leaseAcquisition) String() string {
	switch a {
	case leaseTakenAbsent:
		return "absent"
	case leaseTakenReleased:
		return "released"
	case leaseTakenExpired:
		return "expired"
	default:
		return "none"
	}
}

type leaseStatus struct {
	Holding        bool
	Term           uint64
	How            leaseAcquisition
	ActiveInstance string
	ServiceSince   time.Time
	Settle         bool
	Replaced       uint64
	StaleBinding   bool
	ValidUntil     time.Time
	Ready          bool
	Failing        time.Duration
	FailingReason  string
	Between        *leaseBetween
}

type leaseBetween struct {
	unread         bool
	deliverSubject string
	readAt         time.Time
}

// HandBack is whether Term is a candidate for a clean hand-back (Replaced names the record it
// replaced): it was taken from a released record carrying unsettled and neither ack_wait_owed nor
// stale_binding, so the pod that released it stopped gracefully, NAKed what it held with the
// hand-back delay, left no ack wait owed and had no lost node's binding open beside its own
// subscription. Whether that stop then went through cleanly is not read from the record at all:
// the stopping pod writes a mark for the revision Replaced names once it has, and the term's settle
// hold asks the lease for it (lease.HandBackMarked).
func (s leaseStatus) HandBack() bool { return s.Replaced != 0 }

type leaseTerm struct {
	started       time.Time
	rev           uint64
	replaced      uint64
	beside        bool
	standbySeen   time.Time
	ackWaitOwed   bool
	released      uint64
	releasedStale bool
}

type leaseSighting struct {
	id             string
	boot           string
	deliverSubject string
	rev            uint64
	at             time.Time
}

func sightingOf(record leaseRecord, rev uint64, at time.Time) leaseSighting {
	return leaseSighting{id: record.id(), boot: record.Boot, deliverSubject: record.DeliverSubject, rev: rev, at: at}
}

type leaseClaim struct {
	record   leaseRecord
	rev      uint64
	lost     bool
	landed   bool
	doubtful bool
	resumed  bool
	how      leaseAcquisition
	term     uint64
	replaced leaseSighting
	handBack uint64
}

func (c *leaseClaim) predates(record leaseRecord, rev uint64) bool {
	return record.id() == c.replaced.id && rev <= c.replaced.rev
}

func (c *leaseClaim) floor() uint64 {
	if c.lost {
		return 0
	}
	if !c.landed {
		return c.rev + 1
	}
	return c.rev
}

func (c *leaseClaim) stamp(created time.Time, ttl time.Duration) {
	if !c.record.AcquiredAt.IsZero() {
		return
	}
	c.record.AcquiredAt = created
	if c.replaced.at.IsZero() || c.record.ServiceSince.IsZero() || created.Sub(c.replaced.at) > 2*ttl {
		c.record.ServiceSince = created
	}
}

type lease struct {
	key          string
	handBackKeys string
	standbyKeys  string
	instance     string
	boot         string
	cfg          leaseConfig
	now          func() time.Time
	logger       *logging.Logger
	changes      chan struct{}
	wakes        chan struct{}
	failure      leaseFailure

	watched          leaseSighting
	before           leaseSighting
	lostTo           leaseSighting
	lostOnce         bool
	unreadableRev    uint64
	givenUpRev       uint64
	givenUpAt        time.Time
	receiveDownSince time.Time
	otherRev         uint64
	absentLost       bool
	absentSince      time.Time

	mu             sync.Mutex
	kv             bus.KeyValue
	held           bool
	validUntil     time.Time
	term           uint64
	how            leaseAcquisition
	settle         bool
	ready          bool
	current        leaseTerm
	handOverTerm   uint64
	handOverEnds   time.Time
	record         leaseRecord
	contendFirst   leaseRecord
	seen           leaseSighting
	bindingKnown   bool
	knownRev       uint64
	bucketCreated  time.Time
	lastRead       time.Time
	claim          *leaseClaim
	releasing      bool
	forsaken       string
	released       leaseRecord
	releasedRev    uint64
	drained        bool
	drainedUnbound bool
	deliverSubject string
	between        *leaseBetween
	noted          string
	raisedFor      string
	heldBetween    func()
	giveUpTerm     uint64
	receiveUp      func() bool
	reopen         func(context.Context) (bus.KeyValue, error)
	disconnect     func()
	leaderRequests func(bus.KeyValue) bus.Requester
	unreadable     *metrics.Counter
	storeFull      *metrics.Counter
	reopening      bool
	runCtx         context.Context
	stop           context.CancelFunc
	done           chan struct{}
}

func newLeaseID() string {
	var id [8]byte
	_, _ = rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

func newLease(kv bus.KeyValue, machineID, instance string, cfg leaseConfig, now func() time.Time, logger *logging.Logger, reopen func(context.Context) (bus.KeyValue, error)) *lease {
	return &lease{
		kv:           kv,
		key:          bus.ListenerLeaseKey(machineID),
		handBackKeys: bus.ListenerHandBackPrefix(bus.ListenerDurable(machineID)),
		standbyKeys:  bus.ListenerStandbyPrefix(bus.ListenerDurable(machineID)),
		instance:     instance,
		boot:         newLeaseID(),
		cfg:          cfg,
		now:          now,
		logger:       logger,
		changes:      make(chan struct{}, 1),
		wakes:        make(chan struct{}, 1),
		lastRead:     now(),
		reopen:       reopen,
		leaderRequests: func(kv bus.KeyValue) bus.Requester {
			return bus.ConnRequester{Conn: kv.Conn()}
		},
	}
}

func (l *lease) bucket() bus.KeyValue {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.kv
}

// Start runs the lease until ctx ends or Release stops it: a standby polls and takes the record,
// a holder renews it. receiveUp is the one signal the lease judges this pod's receiving by:
// whether this pod's receive connection is up now, which only the receive loop knows
// (durableReceiver.receiveUp). Start is called once.
func (l *lease) Start(ctx context.Context, receiveUp func() bool) {
	ctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	l.mu.Lock()
	l.stop, l.done, l.runCtx, l.receiveUp = stop, done, ctx, receiveUp
	l.mu.Unlock()
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			timer := time.NewTimer(l.step())
			select {
			case <-ctx.Done():
			case <-timer.C:
			case <-l.wakes:
			}
			timer.Stop()
		}
	}()
}

// Contend runs the lease's rounds (step) on the caller's goroutine, before Start, until this
// process holds the record, or reads a record another process holds at another revision than
// its first read of such a record found, or ctx ends, and returns the lease then: the try of a
// pod that joins its machine's lease late, once its NATS grant lets it open the listener state
// bucket (joinDeliveryLease), which takes the lease before it gives up anything it delivers
// without one. A released record is taken at once, and so is an absent one, unless the pod has read
// a record of the key or seen the bucket's stream gone, when it waits for the absence to last a ttl
// (pollAbsent, absentLost). One another process holds is taken as any standby takes it, once its
// acquisition identity and revision have stood unchanged for a full ttl, so the join takes a dead
// holder's record whatever its age and keeps what it delivers on (durableReceiver.joinTerm). A
// revision that moved shows a live holder, which renewed the record, or another standby, which
// took it, and Contend returns with that holder named (leaseStatus.ActiveInstance). It compares
// the revisions its rounds read (otherRev) and no clock. The cost is the wait for that move: a
// join that meets a live holder returns once that holder's next renewal lands, within renewEvery
// and one standby poll, not at its first read. A round whose read failed, or whose take another
// write beat, runs again after the wait it returned, and a round while this pod's receive
// connection is down takes nothing (poll): receiveUp is the receiver's signal, the one Start
// takes, which Contend gives the rounds before the first. The rounds' state is the loop's own
// (step), so Contend runs before Start and never beside it. The first record its rounds find
// another process holding is kept (contendFirst), so the join can tell a holder that already
// received when it first read the bucket from one that took the record after
// (StoodByForAnEarlierReceiver).
func (l *lease) Contend(ctx context.Context, receiveUp func() bool) leaseStatus {
	l.mu.Lock()
	l.receiveUp = receiveUp
	l.mu.Unlock()
	var met uint64
	for {
		wait := l.step()
		status := l.Status()
		if status.Holding {
			return status
		}
		if l.otherRev != 0 {
			if met != 0 && l.otherRev != met {
				return status
			}
			if met == 0 {
				l.mu.Lock()
				l.contendFirst = l.record
				l.mu.Unlock()
			}
			met = l.otherRev
		}
		if clock.Real().Sleep(ctx, wait) != nil {
			return status
		}
	}
}

// Changes signals that a term began, or that the lease loop found one over. It holds at most one
// signal, so the reader reads Status after each one. A term is over at its ValidUntil, which no
// signal announces while a bucket call is unanswered: a reader that must act then keeps a timer of
// its own.
func (l *lease) Changes() <-chan struct{} { return l.changes }

// Holding reports whether this process holds the lease now.
func (l *lease) Holding() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.holdingLocked()
}

func (l *lease) holdingLocked() bool {
	return l.held && l.now().Before(l.validUntil)
}

// UntilLoss is how long is left, on this pod's monotonic clock, before another pod may hold the
// lease while term is this process's hold: the time to the term's loss deadline, the end of its
// validity (validUntil: the start of its last landed renewal + ttl - margin). No standby takes the
// record before it, since a standby takes an unreleased record only once its acquisition identity
// and revision have stood unchanged for a full ttl on its own clock (poll). It is zero once term
// is no longer held: another pod took the record (stepDown, dropClaimLocked), this process
// released it (letGo), its validity ran out (lapse), or a later term began. A relay bounds each
// restart of a session's consumer by it, and the sweep and the session reaper each delete of one
// (sessionRelays.termContext, sessionDelivery.deleteConsumer), as a dispatch intake bounds each
// step of its take-over by its hold's loss deadline (heldDurable.retryHeld).
func (l *lease) UntilLoss(term uint64) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.held || l.term != term {
		return 0
	}
	return max(0, l.validUntil.Sub(l.now()))
}

// UntilHandedOver is how long, on this pod's monotonic clock, this process's relays may still nak
// on a session's consumer what they held under term once term ends, and pass on a session's nak
// or progress (sessionRelays.handOverLeft), which is until another pod may act on that consumer.
// While term is this process's hold it is UntilLoss. Once this process released term itself
// (Release, GiveUp, releaseReceiveLost), it is what is left until handOverEnds: a pod that takes a
// released record waits relayFormerSettle from its acquisition before any of its relays restarts
// a session's consumer (FormerSettleWait), and its acquisition comes after this process cleared
// its hold, so the wait is counted from that clear and shortened by (ttl - margin) / ttl, as the
// validity is against a standby's ttl, for the two pods' clock rates. It never runs past the
// validity the release cut: a release whose write did not land leaves a record a standby takes as
// an expired one, with no wait. It is zero for any other term: one another pod took (stepDown),
// one whose validity ran out, released or not, and one this process never held.
func (l *lease) UntilHandedOver(term uint64) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	switch {
	case l.held && l.term == term:
		return max(0, l.validUntil.Sub(now))
	case l.handOverTerm == term:
		return max(0, l.handOverEnds.Sub(now))
	}
	return 0
}

func (l *lease) endHoldLocked() {
	if l.held {
		now := l.now()
		ends := now.Add(l.handOverWait())
		if l.validUntil.Before(ends) {
			ends = l.validUntil
		}
		l.handOverTerm, l.handOverEnds = l.term, ends
	}
	l.held, l.validUntil = false, time.Time{}
}

func (l *lease) handOverWait() time.Duration {
	return time.Duration(float64(relayFormerSettle) * float64(l.cfg.ttl-l.cfg.margin) / float64(l.cfg.ttl))
}

// Status reads the lease now. Holding and Term belong together: a reader that asks whether its own
// term still holds compares both from one call. ActiveInstance is empty once the record has stood
// unchanged for the TTL.
func (l *lease) Status() leaseStatus {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	status := leaseStatus{
		Holding:      l.held && now.Before(l.validUntil),
		Term:         l.term,
		How:          l.how,
		ServiceSince: l.record.ServiceSince,
		Settle:       l.settle,
		Replaced:     l.current.replaced,
		StaleBinding: l.held && l.claim.record.StaleBinding,
		ValidUntil:   l.validUntil,
		Ready:        l.ready,
		Between:      l.between,
	}
	status.Failing, status.FailingReason = l.failure.status(now)
	if !l.record.Released && now.Sub(l.seen.at) < l.cfg.ttl {
		status.ActiveInstance = l.record.Holder
	}
	return status
}

// SetDeliverSubject records the durable's deliver subject this process receives on, written
// into the record from the next renewal or acquisition on.
func (l *lease) SetDeliverSubject(subject string) {
	l.mu.Lock()
	l.deliverSubject = subject
	l.mu.Unlock()
}

// Subscribed records that term's holder has a subscription on the durable's deliver subject, and has
// the lease loop write it at once. The next holder reads it as a binding it may receive beside.
func (l *lease) Subscribed(term uint64) {
	l.mu.Lock()
	claim := l.claimOfLocked(term)
	if claim != nil {
		claim.record.Subscribed = true
	}
	l.mu.Unlock()
	if claim != nil {
		l.wake()
	}
}

func (l *lease) takenLocked(claim *leaseClaim) {
	if claim.record.AcquisitionID == l.raisedFor {
		return
	}
	l.raisedFor = claim.record.AcquisitionID
	if boot := claim.replaced.boot; boot != "" && boot != l.boot && l.heldBetween != nil {
		l.heldBetween()
	}
}

func (l *lease) noteBetweenLocked(claim *leaseClaim, replacedAt time.Time) {
	l.takenLocked(claim)
	if claim.record.AcquisitionID == l.noted {
		return
	}
	l.noted = claim.record.AcquisitionID
	switch claim.replaced.boot {
	case l.boot:
	case "":
		if l.between == nil {
			l.between = &leaseBetween{unread: true}
		}
	default:
		l.between = &leaseBetween{deliverSubject: claim.replaced.deliverSubject, readAt: replacedAt}
	}
}

func (l *lease) relayedAfter(between *leaseBetween) {
	l.mu.Lock()
	if l.between == between {
		l.between = nil
	}
	l.mu.Unlock()
}

// Unsubscribed records that term's holder is ending its subscription because another build can hold
// the durable, and has the lease loop write it at once. The next holder waits a binding it finds out,
// and settles.
func (l *lease) Unsubscribed(term uint64) {
	l.mu.Lock()
	claim := l.claimOfLocked(term)
	if claim != nil {
		claim.record.Subscribed, claim.record.StaleBinding, claim.record.Unsettled = false, false, true
	}
	l.mu.Unlock()
	if claim != nil {
		l.wake()
	}
}

// SetStaleBinding records stale_binding for term: whether an earlier holder's subscription can still
// be on the durable. A term that no longer holds changes nothing.
func (l *lease) SetStaleBinding(term uint64, stale bool) {
	l.mu.Lock()
	if l.holdingLocked() && l.term == term {
		l.claim.record.StaleBinding = stale
	}
	l.mu.Unlock()
}

// Settled records that term's settle hold ended: every message an earlier holder can still have
// outstanding is in this one's hands, so the term no longer owes its successor an ack wait
// (ack_wait_owed). A term that no longer holds changes nothing, since what it held is outstanding
// again.
func (l *lease) Settled(term uint64) {
	l.mu.Lock()
	if l.holdingLocked() && l.term == term {
		l.claim.record.Unsettled = false
		l.current.ackWaitOwed = false
	}
	l.mu.Unlock()
}

// Unsettle records that term leaves messages outstanding, so the next holder settles.
func (l *lease) Unsettle(term uint64) {
	l.mu.Lock()
	if claim := l.claimOfLocked(term); claim != nil {
		claim.record.Unsettled = true
	}
	l.mu.Unlock()
}

func (l *lease) claimOfLocked(term uint64) *leaseClaim {
	if l.claim == nil || term == 0 || l.claim.term != term {
		return nil
	}
	return l.claim
}

// GiveUp has the running loop release term's record, as Release does, and go on as a standby, so
// another pod takes the lease at its next poll: the receive loop gives the lease up when it cannot
// prepare or subscribe to the durable (durableReceiver.abandon). The loop does not take back the
// record it released for two standby polls, time for every other running standby to read and
// take it; a pod that runs alone takes it back after that and tries again. A term that is no
// longer current, or no longer held, changes nothing.
func (l *lease) GiveUp(term uint64) {
	l.mu.Lock()
	set := l.held && l.term == term
	if set {
		l.giveUpTerm = term
	}
	l.mu.Unlock()
	if set {
		l.wake()
	}
}

func (l *lease) wake() {
	select {
	case l.wakes <- struct{}{}:
	default:
	}
}

// Successor reads the record and reports whether another process has taken it since this one
// released it (it names another boot and is not released, or cannot be read) and whether that
// holder's subscription is up (subscribed). A pod that stopped gracefully reads it once its own
// lease is released, so it lets go of the deliver subject only once another pod receives it, or
// once no other pod has taken the lease.
func (l *lease) Successor() (taken, receiving bool, err error) {
	entry, err := l.bucket().Get(l.key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	record, err := decodeLeaseRecord(entry.Value())
	if err != nil {
		return true, false, nil
	}
	taken = record.Boot != l.boot && !record.Released
	return taken, taken && record.Subscribed, nil
}

// Release stops the lease and marks this process's record released, so a standby takes it at its next
// poll with no TTL wait. It returns nil only once the record is released or shown to be another
// pod's: a record whose release failed, or a take whose answer never came, stays owed, and the next
// Release tries it again. A Release during another one leaves the record to that one and returns nil
// at once. The released record keeps the flags and former_boots as they stand. It writes
// ack_wait_owed when the term still owes its successor an ack wait (leaseTerm.ackWaitOwed) or when
// this process no longer holds a valid term as it releases, and a term whose validity had run out
// leaves it unsettled too. No write outlives ctx: once it has ended Release returns its error, and a
// standby takes the record as an expired one.
//
// A release that gives up on the loop records the term's ack-wait debt before it returns, so any
// later release of that term writes ack_wait_owed (letGo). The caller's stop goes on without the
// record written: the linger that follows reads its own unreleased record, ends "timeout" at its
// floor and lets go of the deliver subject (durableReceiver.handBack), and the release that
// lands after that - the receiver's own stop - writes a record this stop vouches for with no
// clean-hand-back mark, since the deliver subject was already let go. A standby that takes it
// moments later therefore settles for an ack wait, not for the hand-back delay.
func (l *lease) Release(ctx context.Context) error {
	l.mu.Lock()
	stop, done := l.stop, l.done
	l.mu.Unlock()
	if stop != nil {
		stop()
		if !closedWithin(ctx, done) {
			l.mu.Lock()
			l.current.ackWaitOwed = true
			l.mu.Unlock()
			return ctx.Err()
		}
	}
	ctx, cancel := context.WithTimeout(ctx, listenerStateRequestWait)
	defer cancel()
	_, err := l.letGo(ctx, false)
	return err
}

// Drained records that this pod's subscription is gone from the durable, over the record its Release
// wrote, and that no earlier one is left when unbound says the durable has no push binding. A record
// another pod has taken since is left as it is.
func (l *lease) Drained(ctx context.Context, unbound bool) error {
	l.mu.Lock()
	l.drained, l.drainedUnbound = true, l.drainedUnbound || unbound
	l.mu.Unlock()
	return l.clearDrained(ctx)
}

// Disconnect closes the lease's own connection, and what it answers closes with that. The close
// waits for a reopen that is still dialling, so a connection dialled across the stop is closed too,
// and it first writes what a cut link may not take, so the caller bounds its wait.
func (l *lease) Disconnect() <-chan struct{} {
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		l.disconnect()
	}()
	return closed
}

func (l *lease) releasedWithStaleBinding() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.releasedRev != 0 && l.released.StaleBinding
}

func (l *lease) clearDrained(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, listenerStateRequestWait)
	defer cancel()
	l.mu.Lock()
	record, rev, drained, unbound := l.released, l.releasedRev, l.drained, l.drainedUnbound
	l.mu.Unlock()
	if !drained || rev == 0 {
		return nil
	}
	cleared := record
	cleared.Subscribed = false
	cleared.StaleBinding = record.StaleBinding && !unbound
	if cleared.Subscribed != record.Subscribed || cleared.StaleBinding != record.StaleBinding {
		entry, behind, err := l.read(ctx, rev)
		switch {
		case err != nil:
			return fmt.Errorf("read the released lease %s: %w", l.key, err)
		case behind:
			return fmt.Errorf("read the released lease %s: %w", l.key, errLeaseUnproven)
		case entry.Revision() == rev && recordOf(entry).id() == record.id():
			_, err := l.write(ctx, cleared, rev)
			if bus.WrongLastSequenceAtZero(err) {
				standing, readErr := l.standingAfter(ctx, err)
				switch {
				case readErr != nil:
					err = readErr
				case standing == rev:
					err = l.bucket().ExpectedEmptyRefusal(l.key, err)
				}
			}
			if err != nil && !bus.IsCASConflict(err) {
				return fmt.Errorf("clear the binding of the released lease %s: %w", l.key, err)
			}
		}
	}
	l.mu.Lock()
	if l.releasedRev == rev {
		l.releasedRev = 0
	}
	l.mu.Unlock()
	return nil
}

func (l *lease) letGo(ctx context.Context, receiveLost bool) (uint64, error) {
	l.mu.Lock()
	wasHeld, holding := l.held, l.holdingLocked()
	owed := l.claim != nil && !l.releasing
	if claim := l.claim; owed {
		l.releasing = true
		if claim.term != 0 && (receiveLost || !holding) {
			claim.record.Unsettled = true
		}
		claim.record.AckWaitOwed = receiveLost || !holding || l.current.ackWaitOwed
		l.forsaken = claim.record.AcquisitionID
		l.releasedRev = 0
	}
	l.endHoldLocked()
	l.mu.Unlock()
	if wasHeld {
		l.signal()
	}
	if !owed {
		return 0, nil
	}
	rev, err := l.finishRelease(ctx, holding)
	l.mu.Lock()
	l.releasing = false
	l.mu.Unlock()
	return rev, err
}

func (l *lease) finishRelease(ctx context.Context, holding bool) (uint64, error) {
	for {
		var rev uint64
		if !holding {
			place, at, err := l.locate(ctx)
			switch place {
			case leaseUnproven:
				return 0, fmt.Errorf("read lease %s to release it: %w", l.key, err)
			case leaseElsewhere:
				return l.releaseDone(), nil
			}
			rev = at
		}
		l.mu.Lock()
		claim := l.claim
		record := claim.record
		if holding {
			rev = claim.rev
		}
		l.mu.Unlock()
		holding = false
		record.Released = true
		next, err := l.write(ctx, record, rev)
		if err == nil {
			l.mu.Lock()
			l.claim, l.bindingKnown = nil, record.bound()
			l.record, l.released, l.releasedRev = record, record, next
			if claim.term != 0 && claim.term == l.term {
				l.current.released, l.current.releasedStale = next, record.StaleBinding
			}
			l.mu.Unlock()
			return l.releaseDone(), nil
		}
		l.doubt(claim)
		place, at, _ := l.locate(ctx)
		if place == leaseUntaken && contended(err) {
			if waitErr := clock.Real().Sleep(ctx, leaseReadBackSpacing); waitErr != nil {
				return 0, fmt.Errorf("mark lease %s released: %w", l.key, waitErr)
			}
			continue
		}
		if place != leaseElsewhere && (place != leaseOurs || at <= rev) {
			return 0, fmt.Errorf("mark lease %s released: %w", l.key, err)
		}
	}
}

func (l *lease) releaseDone() uint64 {
	l.mu.Lock()
	rev := l.releasedRev
	l.mu.Unlock()
	if rev != 0 {
		l.recovered()
		l.logger.Info("listener lease released", slog.String("lease", l.key), slog.Uint64("revision", rev))
	}
	return rev
}

func (l *lease) signal() {
	select {
	case l.changes <- struct{}{}:
	default:
	}
}

func (l *lease) receiveDown(now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	up := l.receiveUp
	l.mu.Unlock()
	if up == nil || up() {
		if !l.receiveDownSince.IsZero() {
			l.watched = leaseSighting{}
		}
		l.receiveDownSince = time.Time{}
		return false, 0
	}
	if l.receiveDownSince.IsZero() {
		l.receiveDownSince = now
	}
	return true, now.Sub(l.receiveDownSince)
}

func (l *lease) callContext(within time.Duration) (context.Context, context.CancelFunc) {
	l.mu.Lock()
	ctx := l.runCtx
	l.mu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	bounded, cancel := context.WithTimeout(ctx, within)
	conn := l.bucket().Conn()
	if conn == nil {
		return bounded, cancel
	}
	call, stop := bus.EndsWithConnection(bounded, conn)
	return call, func() {
		stop()
		cancel()
	}
}

func (l *lease) step() time.Duration {
	down, lasted := l.receiveDown(l.now())
	l.mu.Lock()
	held, holding := l.held, l.holdingLocked()
	givingUp := held && l.giveUpTerm == l.term
	l.mu.Unlock()
	switch {
	case givingUp:
		return l.giveUp()
	case held && down && lasted >= l.cfg.receiveLost:
		if !holding {
			l.lapse()
		}
		return l.releaseReceiveLost(lasted)
	case holding:
		wait := l.renew()
		if down {
			wait = min(wait, l.cfg.receiveLost-lasted)
		}
		return wait
	case held:
		l.lapse()
	}
	return l.poll(down, lasted)
}

func (l *lease) lapse() {
	l.mu.Lock()
	l.held, l.validUntil = false, time.Time{}
	l.claim.record.Unsettled = true
	l.mu.Unlock()
	l.logger.Warn("listener lease lapsed: its renewals failed for the lease's validity", slog.String("lease", l.key))
	l.signal()
}

func (l *lease) giveUp() time.Duration {
	ctx, cancel := l.callContext(listenerStateRequestWait)
	defer cancel()
	rev, err := l.letGo(ctx, false)
	if err != nil {
		l.logger.Warn("listener lease not released; a standby takes it once it expires", slog.String("error", err.Error()))
		l.noteFailure("release", err)
	}
	return l.standDown(rev)
}

func (l *lease) releaseReceiveLost(down time.Duration) time.Duration {
	ctx, cancel := l.callContext(listenerStateRequestWait)
	defer cancel()
	rev, err := l.letGo(ctx, true)
	if err != nil {
		l.noteFailure("release after the receive connection went down", err)
		return l.standDown(0)
	}
	if rev != 0 {
		l.logger.Warn("listener lease released: the receive connection is down",
			slog.String("lease", l.key), slog.Int64("down_ms", down.Milliseconds()),
			slog.Uint64("revision", rev))
	}
	return l.standDown(rev)
}

func (l *lease) standDown(rev uint64) time.Duration {
	l.watched = leaseSighting{}
	l.givenUpRev, l.givenUpAt = rev, l.now()
	return l.cfg.standbyPoll
}

func (l *lease) renew() time.Duration {
	l.mu.Lock()
	claim, left := l.claim, l.validUntil.Sub(l.now())
	doubtful := claim.doubtful
	l.mu.Unlock()
	ctx, cancel := l.callContext(left)
	defer cancel()
	if doubtful {
		if place, _, _ := l.locate(ctx); place == leaseElsewhere {
			return l.stepDown()
		}
	}
	start := l.now()
	l.mu.Lock()
	claim.record.DeliverSubject = l.deliverSubject
	record, rev := claim.record, claim.rev
	l.mu.Unlock()
	next, err := l.write(ctx, record, rev)
	if err != nil {
		l.doubt(claim)
		if bus.IsCASConflict(err) {
			switch place, at, _ := l.locate(ctx); {
			case place == leaseElsewhere:
				return l.stepDown()
			case place == leaseOurs && at > rev:
				return 0
			}
		}
		l.noteFailure("renew", err)
		return l.untilRetry()
	}
	l.mu.Lock()
	claim.rev, claim.doubtful = next, false
	now := l.now()
	l.record, l.seen = record, sightingOf(record, next, now)
	holding := now.Before(l.validUntil)
	if holding {
		l.validUntil = start.Add(l.cfg.ttl - l.cfg.margin)
	}
	l.mu.Unlock()
	l.recovered()
	if !holding {
		return 0
	}
	return l.cfg.renewEvery
}

func (l *lease) untilRetry() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return max(min(leaseRetryEvery, l.validUntil.Sub(l.now())), 0)
}

func (l *lease) stepDown() time.Duration {
	l.mu.Lock()
	l.held, l.validUntil = false, time.Time{}
	l.mu.Unlock()
	l.watched = leaseSighting{}
	l.logger.Warn("listener lease lost: another listener holds it", slog.String("lease", l.key))
	l.signal()
	return 0
}

const (
	leaseStream           = "KV_" + bus.ListenerStateBucket
	leaseUnreadableWriter = "listener_lease"
)

func leaseUnreadableSeries() []bus.UnreadableSeries {
	return []bus.UnreadableSeries{{Stream: leaseStream, Writer: leaseUnreadableWriter}}
}

func (l *lease) subject() string { return "$KV." + bus.ListenerStateBucket + "." + l.key }

func (l *lease) leader() bus.JetStreamAPI {
	return bus.JetStreamAPI{Requests: l.leaderRequests(l.bucket()), Unreadable: l.unreadable}
}

// write puts record at rev. At 0 it asks the bucket's leader first (bus.CreateIfAbsent), since a read
// answers "no record" also for one that the server cannot read.
func (l *lease) write(ctx context.Context, record leaseRecord, rev uint64) (uint64, error) {
	if rev > 0 {
		return l.put(ctx, record, rev)
	}
	return bus.CreateIfAbsent(ctx, l.leader(), leaseStream, l.subject(), leaseUnreadableWriter, func(ctx context.Context, expected uint64) (uint64, error) {
		return l.put(ctx, record, expected)
	})
}

// writeLost puts record where no read found one for a whole TTL. A pod that holds the lease writes a new
// record within that time, so this write needs no question to the leader before it.
func (l *lease) writeLost(ctx context.Context, record leaseRecord) (uint64, error) {
	next, err := l.put(ctx, record, 0)
	if !bus.WrongLastSequenceAtZero(err) {
		return next, err
	}
	if _, readErr := l.standingAfter(ctx, err); readErr != nil {
		return 0, readErr
	}
	return 0, l.bucket().ExpectedEmptyRefusal(l.key, err)
}

// standingAfter is the revision of the lease's record at the bucket's leader, 0 for none, after a write
// that the leader refused as "wrong last sequence: 0". That refusal names no newer record: the leader
// found no record to read, or could not read the one that stands (bus.WrongLastSequenceAtZero).
func (l *lease) standingAfter(ctx context.Context, refused error) (uint64, error) {
	read, err := bus.ReadSubject(ctx, l.leader(), leaseStream, l.subject(), leaseUnreadableWriter)
	if err != nil {
		return 0, fmt.Errorf("%w (the stream answered %q)", err, refused.Error())
	}
	if read.Marker {
		return 0, nil
	}
	return read.Seq, nil
}

// countFull counts a write that the full bucket refused. The lease has a connection of its own, which no
// bus.Client serves, so its bucket handle counts nothing.
func (l *lease) countFull(method string, err error) {
	if store, full := bus.FullStoreName(err); full {
		l.storeFull.Inc([2]string{"store", store}, [2]string{"method", method})
	}
}

func (l *lease) put(ctx context.Context, record leaseRecord, rev uint64) (uint64, error) {
	value, err := record.encode()
	if err != nil {
		return 0, fmt.Errorf("encode the lease record: %w", err)
	}
	var next uint64
	method := "update"
	if rev == 0 {
		method = "create"
		next, err = l.bucket().CreateWithin(ctx, l.key, value)
	} else {
		next, err = l.bucket().UpdateWithin(ctx, l.key, value, rev)
	}
	l.countFull(method, err)
	if err != nil {
		if lost := context.Cause(ctx); errors.Is(lost, bus.ErrRequestLostWithConnection) {
			return next, lost
		}
		return next, err
	}
	l.mu.Lock()
	l.knownRev, l.lastRead = next, l.now()
	l.mu.Unlock()
	return next, nil
}

// contended reports whether another write of the lease refused this one.
func contended(err error) bool {
	return bus.IsCASConflict(err) || errors.Is(err, bus.ErrSubjectExists) || errors.Is(err, bus.ErrWriteUnknown)
}

func noStreamTook(err error) bool {
	return errors.Is(err, nats.ErrNoStreamResponse) || errors.Is(err, jetstream.ErrNoStreamResponse) ||
		errors.Is(err, nats.ErrStreamNotFound) || errors.Is(err, jetstream.ErrStreamNotFound)
}

func (l *lease) doubt(claim *leaseClaim) {
	l.mu.Lock()
	claim.doubtful = true
	l.mu.Unlock()
}

const (
	leaseReadBackTries   = 5
	leaseReadBackSpacing = 50 * time.Millisecond
)

func (l *lease) read(ctx context.Context, floor uint64) (entry nats.KeyValueEntry, behind bool, err error) {
	defer func() {
		if behind || err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
			return
		}
		l.mu.Lock()
		l.lastRead = l.now()
		l.mu.Unlock()
	}()
	var state bus.StreamState
	checked := false
	for try := 1; ; try++ {
		entry, err := l.bucket().GetWithin(ctx, l.key)
		eventline.APIError("lease.read", "DIRECT.GET", err)
		missing := errors.Is(err, nats.ErrKeyNotFound)
		if err != nil && !missing {
			return entry, false, err
		}
		l.mu.Lock()
		created, known := l.bucketCreated, l.knownRev
		l.mu.Unlock()
		if created.IsZero() || !missing && entry.Revision() < max(floor, known) {
			if !checked {
				var stateErr error
				state, stateErr = l.bucketState(ctx)
				if stateErr != nil {
					return nil, false, stateErr
				}
				checked = true
			}
			remade := !created.IsZero() && (!state.Created.Equal(created) || state.LastSeq < known)
			l.mu.Lock()
			l.bucketCreated = state.Created
			if remade {
				l.forgetBucketLocked()
				floor = 0
				known = 0
			}
			l.mu.Unlock()
			if remade {
				entry, err = l.bucket().GetWithin(ctx, l.key)
				eventline.APIError("lease.read", "DIRECT.GET", err)
				return entry, false, err
			}
		}
		behind := floor > 0 && (missing || entry.Revision() < floor) || !missing && known > 0 && entry.Revision() < known
		if !behind || try == leaseReadBackTries || clock.Real().Sleep(ctx, leaseReadBackSpacing) != nil {
			return entry, behind, err
		}
	}
}

func (l *lease) bucketState(ctx context.Context) (bus.StreamState, error) {
	state, err := l.bucket().ReadStreamState(ctx)
	eventline.APIError("lease.bucketState", "STREAM.INFO", err)
	if err == nil && (!state.FromLeader || state.Created.IsZero()) {
		err = errors.New("the lease bucket's stream metadata did not prove its current incarnation")
	}
	if err != nil {
		err = fmt.Errorf("read the stream metadata of lease bucket %s: %w", bus.ListenerStateBucket, err)
		l.noteFailure("read bucket state", err)
	}
	return state, err
}

func (l *lease) forgetBucketLocked() {
	if l.claim != nil {
		l.claim.lost = true
	}
	l.before = l.seen
	l.record, l.seen, l.knownRev = leaseRecord{}, leaseSighting{}, 0
	l.releasedRev = 0
}

type leasePlace int

const (
	leaseUnproven leasePlace = iota
	leaseUntaken
	leaseOurs
	leaseElsewhere
)

var errLeaseUnproven = errors.New("the bucket answered no record as new as the one this pod wrote")

var errLeaseWinnerUnseen = errors.New("the server holds a newer record, which this pod's reads do not show")

func recordOf(entry nats.KeyValueEntry) leaseRecord {
	record, err := decodeLeaseRecord(entry.Value())
	if err != nil {
		return leaseRecord{}
	}
	return record
}

func (l *lease) locate(ctx context.Context) (leasePlace, uint64, error) {
	l.mu.Lock()
	claim := l.claim
	if claim == nil {
		l.mu.Unlock()
		return leaseElsewhere, 0, nil
	}
	floor := claim.floor()
	l.mu.Unlock()
	entry, behind, err := l.read(ctx, floor)
	seen := l.now()
	if errors.Is(err, nats.ErrKeyNotFound) {
		return leaseUntaken, 0, nil
	}
	if err != nil {
		return leaseUnproven, 0, err
	}
	record, rev := recordOf(entry), entry.Revision()
	older := claim.predates(record, rev)
	l.mu.Lock()
	defer l.mu.Unlock()
	if claim.lost {
		behind = false
	}
	switch {
	case !claim.lost && !claim.landed && older && (claim.rev == 0 || claim.rev == rev):
		return leaseUntaken, rev, nil
	case behind || older && !claim.lost:
		return leaseUnproven, rev, errLeaseUnproven
	case l.owns(record):
		l.adoptLocked(claim, record, entry)
		return leaseOurs, rev, nil
	case record.Released && record.id() == claim.record.id():
		l.released, l.releasedRev = record, rev
	}
	l.dropClaimLocked()
	l.sightLocked(record, rev, seen)
	return leaseElsewhere, rev, nil
}

func (l *lease) owns(record leaseRecord) bool {
	return record.Boot == l.boot && !record.Released
}

func (l *lease) adoptLocked(claim *leaseClaim, record leaseRecord, entry nats.KeyValueEntry) {
	if record.AcquisitionID != claim.record.AcquisitionID {
		if l.forsaken == claim.record.AcquisitionID {
			l.forsaken = record.AcquisitionID
		}
		claim.record = record
		claim.record.StaleBinding = record.bound()
		claim.record.Subscribed, claim.record.Unsettled = false, true
		claim.replaced.id, claim.handBack = "", 0
	}
	claim.rev, claim.landed, claim.doubtful, claim.lost = entry.Revision(), true, false, false
	l.noteBetweenLocked(claim, entry.Created())
}

func (l *lease) dropClaimLocked() {
	l.bindingKnown = l.claim.record.bound()
	l.claim, l.held, l.validUntil = nil, false, time.Time{}
}

func (l *lease) sightLocked(record leaseRecord, rev uint64, at time.Time) (moved, older bool) {
	l.knownRev = max(l.knownRev, rev)
	id := record.id()
	same := id == l.seen.id
	if same && rev <= l.seen.rev {
		return false, rev < l.seen.rev
	}
	l.ready = l.ready || same && !record.Released && record.Boot != l.boot
	l.record, l.seen, l.lostOnce = record, sightingOf(record, rev, at), false
	l.bindingKnown = record.bound()
	return true, false
}

func (l *lease) poll(down bool, lasted time.Duration) time.Duration {
	ctx, cancel := l.callContext(listenerStateRequestWait)
	defer cancel()
	var floor uint64
	l.mu.Lock()
	if l.claim != nil && l.claim.landed && !l.claim.lost {
		floor = l.claim.rev
	}
	l.mu.Unlock()
	entry, behind, err := l.read(ctx, floor)
	at := l.now()
	if errors.Is(err, nats.ErrKeyNotFound) {
		return l.pollAbsent(at, down)
	}
	l.absentSince = time.Time{}
	if err != nil {
		l.noteFailure("read", err)
		return l.cfg.standbyPoll
	}
	if behind {
		l.mu.Lock()
		lastRead := l.lastRead
		l.mu.Unlock()
		if at.Sub(lastRead) >= l.cfg.ttl {
			l.noteFailure("read", errLeaseUnproven)
		}
		return l.cfg.standbyPoll
	}
	l.absentLost = true
	rev := entry.Revision()
	record, err := decodeLeaseRecord(entry.Value())
	if err != nil {
		if rev != l.unreadableRev {
			l.unreadableRev = rev
			l.logger.Warn("listener lease record unreadable", slog.String("lease", l.key),
				slog.Uint64("revision", rev), slog.String("error", err.Error()))
		}
		record = leaseRecord{}
	}
	l.otherRev = 0
	if !record.Released && record.Holder != "" && record.Boot != l.boot {
		l.otherRev = rev
	}
	if l.owns(record) {
		return l.pollOwn(entry, record, down, lasted)
	}
	l.mu.Lock()
	claim, lost := l.claim, false
	olderKnown := rev < l.knownRev
	outdated := claim != nil && claim.rev == 0 && claim.predates(record, rev)
	if claim != nil && (claim.lost || !outdated && (claim.landed || rev > claim.rev)) {
		lost = claim.term != 0 && claim.record.AcquisitionID != l.forsaken
		l.dropClaimLocked()
	}
	if record.Released && record.Boot == l.boot && record.AcquisitionID == l.forsaken && rev > l.givenUpRev {
		l.givenUpRev, l.givenUpAt = rev, at
	}
	moved, older := l.sightLocked(record, rev, at)
	l.mu.Unlock()
	if lost {
		return l.stepDown()
	}
	if moved && !record.Released {
		l.recovered()
	}
	if down {
		switch {
		case older || olderKnown:
		case record.Released:
			l.watched = leaseSighting{}
		case l.watched.id != record.id() || l.watched.rev != rev:
			l.watched = sightingOf(record, rev, at)
		}
		if l.watched.id != "" && at.Sub(l.watched.at) < l.cfg.ttl {
			l.recovered()
		} else {
			l.noteFailure("take", errLeaseReceiveDown)
		}
		return l.cfg.standbyPoll
	}
	switch {
	case older:
		return l.cfg.standbyPoll
	case olderKnown:
		return l.cfg.standbyPoll
	case record.Released && rev == l.givenUpRev && at.Sub(l.givenUpAt) < 2*l.cfg.standbyPoll:
		return l.cfg.standbyPoll
	case record.Released:
		return l.acquire(entry, record, leaseTakenReleased)
	case l.watched.id != record.id() || l.watched.rev != rev:
		l.watched = sightingOf(record, rev, at)
		return l.cfg.standbyPoll
	case at.Sub(l.watched.at) < l.cfg.ttl:
		return l.cfg.standbyPoll
	default:
		return l.acquire(entry, record, leaseTakenExpired)
	}
}

func (l *lease) pollAbsent(at time.Time, down bool) time.Duration {
	l.otherRev = 0
	l.mu.Lock()
	if l.seen.id != "" {
		l.before = l.seen
	}
	l.record, l.seen = leaseRecord{}, leaseSighting{}
	if l.claim != nil {
		l.bindingKnown = l.claim.record.bound()
	}
	lost := leaseRecord{leaseFields: leaseFields{StaleBinding: l.bindingKnown, Unsettled: true}}
	l.mu.Unlock()
	switch {
	case down:
		l.noteFailure("take", errLeaseReceiveDown)
		l.absentSince = time.Time{}
		return l.cfg.standbyPoll
	case !l.absentLost:
		return l.acquire(nil, leaseRecord{}, leaseTakenAbsent)
	case l.absentSince.IsZero():
		l.absentSince = at
		return l.cfg.standbyPoll
	case at.Sub(l.absentSince) < l.cfg.ttl:
		return l.cfg.standbyPoll
	}
	return l.acquire(nil, lost, leaseTakenAbsent)
}

var errLeaseReceiveDown = errors.New("this pod's receive connection is down and no other pod holds the lease")

func (l *lease) pollOwn(entry nats.KeyValueEntry, record leaseRecord, down bool, lasted time.Duration) time.Duration {
	l.mu.Lock()
	if l.claim == nil {
		l.claim = &leaseClaim{record: record, how: leaseTakenExpired}
		l.claim.record.StaleBinding = record.bound()
		l.claim.record.Subscribed, l.claim.record.Unsettled = false, true
	}
	l.adoptLocked(l.claim, record, entry)
	forsaken := record.AcquisitionID == l.forsaken
	l.mu.Unlock()
	switch {
	case forsaken:
		ctx, cancel := l.callContext(listenerStateRequestWait)
		defer cancel()
		rev, err := l.letGo(ctx, false)
		if err != nil {
			l.noteFailure("release", err)
			return l.cfg.standbyPoll
		}
		return l.standDown(rev)
	case down && lasted >= l.cfg.receiveLost:
		return l.releaseReceiveLost(lasted)
	default:
		return l.resume(entry.Created())
	}
}

func (l *lease) resume(created time.Time) time.Duration {
	ctx, cancel := l.callContext(listenerStateRequestWait)
	defer cancel()
	start := l.now()
	l.mu.Lock()
	claim := l.claim
	if claim.term != 0 {
		claim.how, claim.resumed, claim.term, claim.handBack = leaseTakenExpired, true, 0, 0
		claim.record.StaleBinding = claim.record.bound()
		claim.record.Subscribed, claim.record.Unsettled, claim.record.AckWaitOwed = false, true, false
	}
	claim.stamp(created, l.cfg.ttl)
	claim.record.DeliverSubject = l.deliverSubject
	record, rev := claim.record, claim.rev
	l.mu.Unlock()
	next, err := l.write(ctx, record, rev)
	if err != nil {
		l.doubt(claim)
		if bus.IsCASConflict(err) {
			return l.lostRace(leaseSighting{id: record.id(), rev: rev}, "renew", err)
		}
		l.noteFailure("renew", err)
		return l.cfg.renewEvery
	}
	if !l.hold(claim, next, start) {
		return 0
	}
	return l.cfg.renewEvery
}

func (l *lease) acquire(previous nats.KeyValueEntry, record leaseRecord, how leaseAcquisition) time.Duration {
	start := l.now()
	ctx, cancel := l.callContext(l.cfg.ttl - l.cfg.margin)
	defer cancel()
	l.mu.Lock()
	claim := &leaseClaim{how: how, replaced: l.before}
	l.mu.Unlock()
	before := record
	claim.replaced.at = time.Time{}
	if claim.replaced.boot == l.boot {
		claim.replaced.boot = ""
	}
	if previous != nil {
		claim.rev = previous.Revision()
		claim.replaced = sightingOf(record, claim.rev, previous.Created())
		record.FormerBoots = formerBoots(before, l.boot, previous.Created())
		if how == leaseTakenReleased && before.Unsettled && !before.AckWaitOwed && !before.StaleBinding {
			claim.handBack = claim.rev
		}
	}
	if record.AcquiredAt.IsZero() {
		record.ServiceSince = time.Time{}
	}
	record.StaleBinding = record.bound()
	record.Unsettled = record.Unsettled || record.StaleBinding || how == leaseTakenExpired
	record.Subscribed, record.Released, record.AcquiredAt, record.AckWaitOwed = false, false, time.Time{}, false
	record.Holder, record.Boot, record.AcquisitionID = l.instance, l.boot, newLeaseID()
	l.mu.Lock()
	record.DeliverSubject = l.deliverSubject
	claim.record = record
	l.claim = claim
	l.mu.Unlock()
	unseen := !l.absentLost
	var rev uint64
	var err error
	if how == leaseTakenAbsent && !unseen {
		rev, err = l.writeLost(ctx, record)
	} else {
		rev, err = l.write(ctx, record, claim.rev)
	}
	if err != nil {
		l.doubt(claim)
		newer := errors.Is(err, bus.ErrSubjectExists)
		if newer || unseen && errors.Is(err, bus.ErrUnreadableSubject) {
			// The pod that wrote the record that this one did not read may hold the lease, so the next
			// take waits out its term, as after a lost record.
			l.absentLost, l.absentSince = true, start
			if newer {
				return 0
			}
			return l.cfg.standbyPoll
		}
		if !contended(err) {
			l.noteFailure("take", err)
			return l.cfg.standbyPoll
		}
		if place, _, _ := l.locate(ctx); place == leaseOurs {
			return 0
		}
		return l.lostRace(claim.replaced, "take", err)
	}
	l.absentLost, l.absentSince = true, time.Time{}
	l.mu.Lock()
	claim.rev, claim.landed, claim.lost = rev, true, false
	l.takenLocked(claim)
	l.knownRev, l.releasedRev = rev, 0
	if how == leaseTakenAbsent {
		l.bucketCreated = time.Time{}
	}
	l.mu.Unlock()
	written, behind, err := l.read(ctx, rev)
	switch {
	case behind:
		return l.cfg.standbyPoll
	case err != nil:
		l.noteFailure("read back", err)
		return l.cfg.standbyPoll
	case written.Revision() > rev || recordOf(written).id() != record.id():
		l.mu.Lock()
		l.dropClaimLocked()
		l.mu.Unlock()
		return 0
	}
	l.mu.Lock()
	claim.stamp(written.Created(), l.cfg.ttl)
	if previous != nil {
		claim.record.FormerBoots = formerBoots(before, l.boot, written.Created())
	}
	l.noteBetweenLocked(claim, written.Created())
	l.mu.Unlock()
	if !l.hold(claim, rev, start) {
		return 0
	}
	return l.renew()
}

func (l *lease) lostRace(over leaseSighting, action string, err error) time.Duration {
	now := l.now()
	if !l.lostOnce || l.lostTo.id != over.id || l.lostTo.rev != over.rev {
		l.lostOnce, l.lostTo = true, leaseSighting{id: over.id, rev: over.rev, at: now}
		return 0
	}
	if now.Sub(l.lostTo.at) >= l.cfg.ttl {
		if !bus.WrongLastSequenceAtZero(err) && !errors.Is(err, bus.ErrWriteUnknown) {
			err = fmt.Errorf("%w: %w", errLeaseWinnerUnseen, err)
		}
		l.noteFailure(action, err)
	}
	return l.cfg.standbyPoll
}

func (l *lease) hold(claim *leaseClaim, rev uint64, start time.Time) bool {
	l.mu.Lock()
	claim.rev, claim.landed, claim.doubtful, claim.lost = rev, true, false, false
	l.knownRev = rev
	now, until := l.now(), start.Add(l.cfg.ttl-l.cfg.margin)
	if !now.Before(until) {
		l.mu.Unlock()
		return false
	}
	l.term++
	claim.term = l.term
	l.held, l.validUntil, l.ready = true, until, true
	l.how, l.settle = claim.how, claim.record.Unsettled
	l.current = leaseTerm{started: now, rev: rev, replaced: claim.handBack, ackWaitOwed: l.settle}
	record, resumed, term, settle, replaced := claim.record, claim.resumed, l.term, l.settle, claim.handBack
	l.record, l.seen = record, sightingOf(record, rev, now)
	l.mu.Unlock()
	l.watched, l.lostOnce = leaseSighting{}, false
	l.recovered()
	if resumed {
		l.logger.Info("listener lease resumed: a renewal after its validity found its own record current",
			slog.String("lease", l.key), slog.Uint64("term", term), slog.Uint64("revision", rev),
			slog.Bool("stale_binding", record.StaleBinding))
	} else {
		l.logger.Info("listener lease acquired", slog.String("lease", l.key), slog.String("from", claim.how.String()),
			slog.Uint64("term", term), slog.Uint64("revision", rev), slog.Time("service_since", record.ServiceSince),
			slog.Bool("settle", settle), slog.Bool("stale_binding", record.StaleBinding),
			slog.Bool("hand_back", replaced != 0), slog.Uint64("replaced", replaced))
	}
	l.signal()
	return true
}

func (l *lease) noteFailure(action string, err error) {
	l.mu.Lock()
	ctx := l.runCtx
	l.mu.Unlock()
	if ctx != nil && ctx.Err() != nil {
		return
	}
	l.bucketLost(err)
	l.failure.record(l.now(), action, err, l.logger, l.key, l.instance)
}

func (l *lease) recovered() {
	l.failure.clear(l.logger, l.key)
}

func (l *lease) writeMark(ctx context.Context, what, key string, mark any) error {
	value, err := json.Marshal(mark)
	if err != nil {
		return fmt.Errorf("encode the %s: %w", what, err)
	}
	kv := l.bucket()
	if _, _, err := bus.BoundedOn(ctx, kv, func() (uint64, error) { return kv.PutWithin(ctx, key, value) }); err != nil {
		l.countFull("put", err)
		return fmt.Errorf("write the %s %s: %w", what, key, err)
	}
	return nil
}

func (l *lease) readMark(ctx context.Context, what, key string, mark any) (nats.KeyValueEntry, error) {
	kv := l.bucket()
	entry, _, err := bus.BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.Get(key) })
	if errors.Is(err, nats.ErrKeyNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the %s %s: %w", what, key, err)
	}
	if err := json.Unmarshal(entry.Value(), mark); err != nil {
		return nil, fmt.Errorf("decode the %s %s: %w", what, key, err)
	}
	return entry, nil
}

const (
	leaseBucketReopenFailedLine = "listener lease bucket reopen failed; retrying"
	leaseBucketReopenedLine     = "listener lease bucket reopened"
)

func (l *lease) bucketLost(err error) {
	closed := errors.Is(err, nats.ErrConnectionClosed)
	if !closed && !errors.Is(err, nats.ErrNoResponders) && !noStreamTook(err) {
		return
	}
	if !closed {
		l.absentLost = true
	}
	l.mu.Lock()
	ctx, kv := l.runCtx, l.kv
	start := l.reopen != nil && ctx != nil && !l.reopening
	if start {
		l.reopening = true
	}
	l.mu.Unlock()
	if start {
		go l.reopenBucket(ctx, kv, closed)
	}
}

func (l *lease) reopenBucket(ctx context.Context, kv bus.KeyValue, closed bool) {
	defer func() {
		l.mu.Lock()
		l.reopening = false
		l.mu.Unlock()
	}()
	if !closed && !kv.StreamGone(ctx) {
		return
	}
	backoff := newRefusedBackoff(refusedRetryFirst)
	for ctx.Err() == nil {
		opened, err := l.reopen(ctx)
		if err == nil {
			l.mu.Lock()
			l.kv = opened
			l.mu.Unlock()
			l.logger.Info(leaseBucketReopenedLine, slog.String("lease", l.key), slog.String("bucket", bus.ListenerStateBucket))
			return
		}
		if ctx.Err() != nil {
			return
		}
		level := slog.LevelWarn
		if errors.Is(err, errListenerStateRefused) || errors.Is(err, bus.ErrStreamNotMade) {
			level = slog.LevelError
		}
		wait := backoff.take()
		l.logger.LogEvent(level, leaseBucketReopenFailedLine, slog.String("lease", l.key),
			slog.String("bucket", bus.ListenerStateBucket), slog.String("error", err.Error()),
			slog.String("retry_in", wait.String()))
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
}
