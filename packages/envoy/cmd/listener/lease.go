package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
)

const (
	leaseRenewEvery  = time.Second
	leaseTTL         = 5 * time.Second
	leaseMargin      = time.Second
	leaseStandbyPoll = 500 * time.Millisecond
)

const leaseReceiveLost = 3 * time.Second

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
	Resumed        bool
}

type lease struct {
	key      string
	instance string
	boot     string
	cfg      leaseConfig
	now      func() time.Time
	logger   *logging.Logger
	changes  chan struct{}
	giveUps  chan struct{}

	seenRev          uint64
	seenAt           time.Time
	lapseSignalled   bool
	failing          bool
	givenUpRev       uint64
	givenUpAt        time.Time
	receiveDownSince time.Time
	absentLost       bool
	absentSince      time.Time

	mu             sync.Mutex
	kv             bus.KeyValue
	held           bool
	rev            uint64
	validUntil     time.Time
	term           uint64
	how            leaseAcquisition
	settle         bool
	resumed        bool
	record         leaseRecord
	deliverSubject string
	staleBinding   bool
	unsettled      bool
	giveUpTerm     uint64
	receiveUp      func() bool
	reopen         func(context.Context) (bus.KeyValue, error)
	reopening      bool
	runCtx         context.Context
	stop           context.CancelFunc
	done           chan struct{}
}

func newLease(kv bus.KeyValue, machineID, instance string, cfg leaseConfig, now func() time.Time, logger *logging.Logger, reopen func(context.Context) (bus.KeyValue, error)) *lease {
	var boot [8]byte
	_, _ = rand.Read(boot[:])
	return &lease{
		kv:       kv,
		key:      bus.ListenerLeaseKey(machineID),
		instance: instance,
		boot:     hex.EncodeToString(boot[:]),
		cfg:      cfg,
		now:      now,
		logger:   logger,
		changes:  make(chan struct{}, 1),
		giveUps:  make(chan struct{}, 1),
		reopen:   reopen,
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
		for {
			timer := time.NewTimer(l.step())
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			case <-l.giveUps:
				timer.Stop()
			}
		}
	}()
}

// Changes signals that the lease was acquired or lost. It holds at most one signal, so changes
// that come faster than the reader collapse into one: the reader reads Status after each signal
// and acts on the state there (a Term that differs from the one it acted on is a new
// acquisition). A loss is signalled when the holder's validity runs out without a renewal (as
// soon as the loop next wakes, which is no later than the validity's end unless a bucket call is
// in flight then), when a renewal finds another pod's record, and on Release. Holding is exact at
// every instant and is what gates each message.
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

// Status reads the lease now.
func (l *lease) Status() leaseStatus {
	l.mu.Lock()
	defer l.mu.Unlock()
	status := leaseStatus{
		Holding:      l.holdingLocked(),
		Term:         l.term,
		How:          l.how,
		ServiceSince: l.record.ServiceSince,
		Settle:       l.settle,
		Resumed:      l.resumed,
	}
	if !l.record.Released {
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

// SetStaleBinding records stale_binding for term (leaseFields): whether its holder subscribed
// while the durable was push-bound by a binding it did not wait out, written into the record from
// the next renewal or release on. A term that is no longer current changes nothing.
func (l *lease) SetStaleBinding(term uint64, stale bool) {
	l.mu.Lock()
	if l.term == term {
		l.staleBinding = stale
	}
	l.mu.Unlock()
}

// Settled records that term's settle hold ended: every message the previous holder can still have
// outstanding is in this one's hands, so it clears unsettled from the next renewal or release on.
// A term that is no longer current changes nothing.
func (l *lease) Settled(term uint64) {
	l.mu.Lock()
	if l.term == term {
		l.unsettled = false
	}
	l.mu.Unlock()
}

// Unsettle records that term's holder handed messages back on a graceful stop, setting unsettled
// from the next renewal or release on, so the next holder settles. A term that is no longer
// current changes nothing.
func (l *lease) Unsettle(term uint64) {
	l.mu.Lock()
	if l.term == term {
		l.unsettled = true
	}
	l.mu.Unlock()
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
		select {
		case l.giveUps <- struct{}{}:
		default:
		}
	}
}

// Release stops the lease and, when this process holds the record, marks it released at its
// revision, keeping service_since and stale_binding as they stand and writing unsettled as the
// term stands, so a standby takes it at its next poll with no TTL wait, and settles in its turn
// when this term had not settled or handed messages back. A term whose validity had run out when
// it was stopped - a lapse the renewals never resumed - releases the record unsettled, whatever
// its own flags say: the lapse dropped what the term had in hand and what the durable pushed it
// without an ack, and those come back only at their ack wait, as they would have from the expired
// record this release replaces. A record another pod has already taken is left as it is, and that
// is no error. It returns ctx.Err() when ctx ends before the loop has stopped, and the write's
// error when the record could not be marked; either way this process no longer holds the lease,
// and a record left unreleased is taken as an expired one.
//
// A loop that has already stopped is read again at ctx's end (closedWithin): the wait
// selects over done and ctx, and once ctx has ended it reads done again, so a loop stopped by then
// reads stopped. The receiver's own stop calls Release again with the shutdown context a graceful
// stop can have run out of (durableReceiver.Stop, after handBack's release timed out), and a
// select over a closed done and an ended ctx picks either, so without that second read half of
// those stops would skip the write and leave a standby to wait the record out as an expired one.
func (l *lease) Release(ctx context.Context) error {
	l.mu.Lock()
	stop, done := l.stop, l.done
	l.mu.Unlock()
	if stop != nil {
		stop()
		if !closedWithin(ctx, done) {
			return ctx.Err()
		}
	}
	_, err := l.letGo(releaseHeld)
	return err
}

type releaseCause int

const (
	releaseHeld releaseCause = iota
	releaseReceiveLost
)

func (l *lease) letGo(cause releaseCause) (uint64, error) {
	l.mu.Lock()
	held, rev := l.held, l.rev
	record := l.releasedRecordLocked(cause)
	l.held, l.validUntil = false, time.Time{}
	l.mu.Unlock()
	if !held {
		return 0, nil
	}
	l.signal()
	return l.writeRelease(record, rev)
}

func (l *lease) releasedRecordLocked(cause releaseCause) leaseRecord {
	lapsed := l.held && !l.holdingLocked()
	receiveLost := cause == releaseReceiveLost
	record := l.record
	record.StaleBinding = l.staleBinding || receiveLost
	record.Unsettled = l.unsettled || lapsed || receiveLost
	record.Released = true
	return record
}

func (l *lease) writeRelease(record leaseRecord, rev uint64) (uint64, error) {
	value, err := record.encode()
	if err != nil {
		return 0, fmt.Errorf("encode the released lease record: %w", err)
	}
	next, err := l.bucket().Update(l.key, value, rev)
	switch {
	case err == nil:
		l.mu.Lock()
		l.rev, l.record = next, record
		l.mu.Unlock()
		l.logger.Info("listener lease released", slog.String("lease", l.key), slog.Uint64("revision", next))
		return next, nil
	case bus.IsCASConflict(err):
		return 0, nil
	default:
		return 0, fmt.Errorf("mark lease %s released: %w", l.key, err)
	}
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
		l.receiveDownSince = time.Time{}
		return false, 0
	}
	if l.receiveDownSince.IsZero() {
		l.receiveDownSince = now
	}
	return true, now.Sub(l.receiveDownSince)
}

func (l *lease) step() time.Duration {
	down, lasted := l.receiveDown(l.now())
	l.mu.Lock()
	held, givingUp := l.held, l.held && l.giveUpTerm == l.term
	l.mu.Unlock()
	switch {
	case givingUp:
		return l.giveUp()
	case held && down && lasted >= l.cfg.receiveLost:
		return l.releaseReceiveLost(lasted)
	case held:
		wait := l.renew()
		if down {
			wait = min(wait, l.cfg.receiveLost-lasted)
		}
		return wait
	}
	return l.poll(down)
}

func (l *lease) giveUp() time.Duration {
	rev, err := l.letGo(releaseHeld)
	if err != nil {
		l.logger.Warn("listener lease not released; a standby takes it once it expires", slog.String("error", err.Error()))
		l.bucketLost(err)
	}
	return l.standDown(rev)
}

func (l *lease) standDown(rev uint64) time.Duration {
	l.seenRev, l.lapseSignalled = 0, false
	l.givenUpRev, l.givenUpAt = rev, l.now()
	return l.cfg.standbyPoll
}

func (l *lease) releaseReceiveLost(down time.Duration) time.Duration {
	next, err := l.letGo(releaseReceiveLost)
	if err != nil {
		l.noteFailure("release after the receive connection went down", err)
		return l.standDown(0)
	}
	l.logger.Warn("listener lease released: the receive connection is down",
		slog.String("lease", l.key), slog.Int64("down_ms", down.Milliseconds()),
		slog.Uint64("revision", next))
	return l.standDown(next)
}

// MUTATION, a red control and never merged: a loaded runner's late renewals. In the gave-up row
// each pod renews 600 ms late at the third and thirtieth renewals of each term; pod-a of the
// never-subscribed rows renews 600 ms late at every fifth renewal; pod-b of the two stop rows
// renews 500 ms late at its first term's first renewal, the one its take ends with.
var lateRenewals = struct {
	sync.Mutex
	count map[string]int
}{count: map[string]int{}}

func lateRenewal(l *lease) {
	l.mu.Lock()
	term := l.term
	l.mu.Unlock()
	id := fmt.Sprintf("%s/%s/%d", l.key, l.instance, term)
	lateRenewals.Lock()
	lateRenewals.count[id]++
	perTerm := lateRenewals.count[id]
	lateRenewals.count[l.key+"/"+l.instance]++
	n := lateRenewals.count[l.key+"/"+l.instance]
	lateRenewals.Unlock()
	switch {
	case l.key == "lease.listener-box-gave-up":
		if perTerm == 3 || perTerm == 30 {
			time.Sleep(600 * time.Millisecond)
		}
	case l.instance == "pod-a" && (l.key == "lease.listener-box-handback-giveup" || l.key == "lease.listener-box-handback-stop"):
		if n%5 == 3 {
			time.Sleep(600 * time.Millisecond)
		}
	case l.instance == "pod-b" && term == 1 && n == 1 &&
		(l.key == "lease.listener-box-stop-in-ack-wait-hold" || l.key == "lease.listener-box-stop-in-hold"):
		time.Sleep(500 * time.Millisecond)
	}
}

func (l *lease) renew() time.Duration {
	lateRenewal(l)
	start := l.now()
	l.mu.Lock()
	lapsed := !start.Before(l.validUntil)
	record, rev := l.record, l.rev
	record.DeliverSubject = l.deliverSubject
	record.StaleBinding, record.Unsettled = l.staleBinding, l.unsettled || lapsed
	l.mu.Unlock()
	if lapsed && !l.lapseSignalled {
		l.lapseSignalled = true
		l.logger.Warn("listener lease lapsed: its renewals failed for the lease's validity", slog.String("lease", l.key))
		l.signal()
	}
	value, err := record.encode()
	if err != nil {
		l.noteFailure("encode", err)
		return l.cfg.renewEvery
	}
	next, err := l.bucket().Update(l.key, value, rev)
	if bus.IsCASConflict(err) {
		own, mine, err := l.ownRevision()
		if err != nil {
			l.noteFailure("read after a conflict", err)
			return l.cfg.renewEvery
		}
		if mine {
			l.mu.Lock()
			l.rev = own
			l.mu.Unlock()
			return 0
		}
		l.stepDown()
		return 0
	}
	if err != nil {
		l.noteFailure("renew", err)
		l.mu.Lock()
		wait := max(min(l.cfg.renewEvery, l.validUntil.Sub(l.now())), 0)
		l.mu.Unlock()
		if wait == 0 && l.lapseSignalled {
			wait = l.cfg.renewEvery
		}
		return wait
	}
	l.recovered()
	l.lapseSignalled = false
	l.mu.Lock()
	l.rev, l.record = next, record
	l.validUntil = start.Add(l.cfg.ttl - l.cfg.margin)
	if lapsed {
		l.resumeTermLocked()
	}
	term := l.term
	l.mu.Unlock()
	if lapsed {
		l.logger.Info("listener lease resumed: a renewal after its validity found its own record current",
			slog.String("lease", l.key), slog.Uint64("term", term), slog.Uint64("revision", next))
		l.signal()
	}
	return l.cfg.renewEvery
}

func (l *lease) startTermLocked(how leaseAcquisition, settle bool) {
	l.term++
	l.how = how
	l.settle, l.resumed = settle, false
	l.unsettled = settle
}

func (l *lease) resumeTermLocked() {
	l.startTermLocked(leaseTakenExpired, true)
	l.resumed = true
}

func (l *lease) stepDown() {
	l.mu.Lock()
	l.held, l.rev, l.validUntil = false, 0, time.Time{}
	l.mu.Unlock()
	l.seenRev, l.lapseSignalled = 0, false
	l.logger.Warn("listener lease lost: another listener holds it", slog.String("lease", l.key))
	l.signal()
}

func (l *lease) ownRevision() (uint64, bool, error) {
	entry, err := l.bucket().Get(l.key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	record, err := decodeLeaseRecord(entry.Value())
	if err != nil {
		return 0, false, nil
	}
	return entry.Revision(), record.Boot == l.boot && !record.Released, nil
}

func (l *lease) poll(down bool) time.Duration {
	entry, err := l.bucket().Get(l.key)
	seen := l.now()
	if errors.Is(err, nats.ErrKeyNotFound) {
		l.recovered()
		l.mu.Lock()
		l.record = leaseRecord{}
		l.mu.Unlock()
		l.seenRev = 0
		switch {
		case down:
			l.absentSince = time.Time{}
			return l.cfg.standbyPoll
		case !l.absentLost:
			return l.acquire(nil, leaseRecord{}, leaseTakenAbsent)
		case l.absentSince.IsZero():
			l.absentSince = seen
			return l.cfg.standbyPoll
		case seen.Sub(l.absentSince) < l.cfg.ttl:
			return l.cfg.standbyPoll
		}
		l.absentSince = time.Time{}
		var lost leaseRecord
		lost.Unsettled = true
		return l.acquire(nil, lost, leaseTakenAbsent)
	}
	l.absentSince = time.Time{}
	if err != nil {
		l.noteFailure("read", err)
		return l.cfg.standbyPoll
	}
	l.recovered()
	l.absentLost = true
	record, err := decodeLeaseRecord(entry.Value())
	if err != nil {
		if entry.Revision() != l.seenRev {
			l.logger.Warn("listener lease record unreadable", slog.String("lease", l.key),
				slog.Uint64("revision", entry.Revision()), slog.String("error", err.Error()))
		}
		record = leaseRecord{}
	}
	l.mu.Lock()
	l.record = record
	l.mu.Unlock()
	switch {
	case down:
		l.seenRev = 0
		return l.cfg.standbyPoll
	case record.Released && entry.Revision() == l.givenUpRev && seen.Sub(l.givenUpAt) < 2*l.cfg.standbyPoll:
		return l.cfg.standbyPoll
	case record.Released:
		return l.acquire(entry, record, leaseTakenReleased)
	case entry.Revision() != l.seenRev:
		l.seenRev, l.seenAt = entry.Revision(), seen
		return l.cfg.standbyPoll
	case seen.Sub(l.seenAt) < l.cfg.ttl:
		return l.cfg.standbyPoll
	default:
		return l.acquire(entry, record, leaseTakenExpired)
	}
}

func (l *lease) acquire(previous nats.KeyValueEntry, record leaseRecord, how leaseAcquisition) time.Duration {
	start := l.now()
	l.mu.Lock()
	record.DeliverSubject = l.deliverSubject
	l.mu.Unlock()
	record.Holder, record.Boot, record.Released, record.AcquiredAt = l.instance, l.boot, false, time.Time{}
	settle := how == leaseTakenExpired || record.StaleBinding || record.Unsettled
	record.Unsettled = settle
	value, err := record.encode()
	if err != nil {
		l.noteFailure("encode", err)
		return l.cfg.standbyPoll
	}
	var rev uint64
	kv := l.bucket()
	if previous == nil {
		rev, err = kv.Create(l.key, value)
	} else {
		rev, err = kv.Update(l.key, value, previous.Revision())
	}
	if bus.IsCASConflict(err) {
		l.seenRev = 0
		return 0
	}
	if err != nil {
		l.noteFailure("take", err)
		return l.cfg.standbyPoll
	}
	written, err := l.readBack(kv, rev, previous == nil)
	if err != nil || written.Revision() != rev {
		l.seenRev, l.seenAt = rev, l.now()
		switch {
		case err == nil && written.Revision() > rev, previous != nil && errors.Is(err, nats.ErrKeyNotFound):
			return 0
		case err == nil, errors.Is(err, nats.ErrKeyNotFound):
			return l.cfg.standbyPoll
		}
		l.noteFailure("read back", err)
		return l.cfg.standbyPoll
	}
	record.AcquiredAt = written.Created()
	if previous == nil || record.ServiceSince.IsZero() || written.Created().Sub(previous.Created()) > 2*l.cfg.ttl {
		record.ServiceSince = written.Created()
	}
	l.absentLost = true
	l.mu.Lock()
	l.held, l.rev, l.record = true, rev, record
	l.validUntil = start.Add(l.cfg.ttl - l.cfg.margin)
	l.startTermLocked(how, settle)
	l.staleBinding = record.StaleBinding
	term := l.term
	l.mu.Unlock()
	l.seenRev, l.lapseSignalled = 0, false
	l.logger.Info("listener lease acquired", slog.String("lease", l.key), slog.String("from", how.String()),
		slog.Uint64("term", term), slog.Uint64("revision", rev), slog.Time("service_since", record.ServiceSince),
		slog.Bool("settle", settle), slog.Bool("stale_binding", record.StaleBinding))
	l.signal()
	return l.renew()
}

const (
	leaseReadBackTries   = 5
	leaseReadBackSpacing = 50 * time.Millisecond
)

func (l *lease) readBack(kv bus.KeyValue, rev uint64, created bool) (nats.KeyValueEntry, error) {
	for read := 1; ; read++ {
		written, err := kv.Get(l.key)
		behind := err == nil && written.Revision() < rev || created && errors.Is(err, nats.ErrKeyNotFound)
		if !behind || read == leaseReadBackTries {
			return written, err
		}
		time.Sleep(leaseReadBackSpacing)
	}
}

func (l *lease) noteFailure(action string, err error) {
	l.bucketLost(err)
	if l.failing {
		return
	}
	l.failing = true
	l.logger.Warn("listener lease state unavailable", slog.String("lease", l.key),
		slog.String("action", action), slog.String("error", err.Error()))
}

func (l *lease) recovered() {
	if !l.failing {
		return
	}
	l.failing = false
	l.logger.Info("listener lease state available again", slog.String("lease", l.key))
}

const (
	leaseBucketReopenFailedLine = "listener lease bucket reopen failed; retrying"
	leaseBucketReopenedLine     = "listener lease bucket reopened"
)

func (l *lease) bucketLost(err error) {
	closed := errors.Is(err, nats.ErrConnectionClosed)
	if !closed && !errors.Is(err, nats.ErrNoResponders) && !errors.Is(err, nats.ErrNoStreamResponse) {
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
		if errors.Is(err, errListenerStateRefused) {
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
