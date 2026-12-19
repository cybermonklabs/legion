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
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/logging"
)

// The delivery lease's timing. Every pod of one machine runs a lease over one record; the pod
// holding it is the machine's one deliverer and every other pod is a standby. The holder renews
// every leaseRenewEvery and counts itself the holder until the start of its last successful
// renewal + leaseTTL - leaseMargin, on its monotonic clock. A standby reads the record every
// leaseStandbyPoll and takes it once the same revision has stayed unchanged for a full leaseTTL
// on its own monotonic clock, measured from when it first saw that revision, and an absent record
// that may have gone with the bucket's stream once it has stayed absent as long (lease.absentLost).
// No wall clocks are compared: the holder's validity ends at its renewal's start + 4 s, and a
// standby takes no earlier than that write + 5 s, which is safe while the two pods' clock rates
// differ by less than 20 %. Renewing is not the whole of holding: a holder whose receive
// connection has been down for leaseReceiveLost releases the record however well its own renewals
// land, and a standby takes none while its receive connection is down (lease.receiveDown).
const (
	leaseRenewEvery  = time.Second
	leaseTTL         = 5 * time.Second
	leaseMargin      = time.Second
	leaseStandbyPoll = 500 * time.Millisecond
)

// leaseReceiveLost is how long this pod's receive connection may be down before the holder stops
// renewing and releases the record (lease.releaseReceiveLost): a pod that is not receiving the
// durable delivers nothing, however well its own connection to the lease bucket renews.
//
// 3 s is chosen between the two bounds it sits in. Below it: nats.go notices a silent cut in two
// to three seconds (bus.WithSilentCutDetection) and reconnects about a second after that, a
// second attempt about a second later again, so a link that comes back keeps the lease and only
// one that stays down loses it. Above it: the holder reads the signal once a renewEvery, the
// standby takes the released record at its next poll (leaseStandbyPoll) and then holds its
// settle cap (7 s), so a message published as the connection was cut reaches its session about
// 14.5 s after the cut at worst (3 s detection, up to 1 s before the signal is read down, this
// bound, the 0.5 s poll and the 7 s hold, plus the subscribe and the delivery), inside the 15 s
// a hard take-over is bounded at.
const leaseReceiveLost = 3 * time.Second

// leaseConfig carries the lease's timing, so a test of this package shortens it;
// productionLeaseConfig is the only value the listener runs with.
type leaseConfig struct {
	renewEvery  time.Duration
	ttl         time.Duration
	margin      time.Duration
	standbyPoll time.Duration
	// receiveLost is how long the holder's receive connection may be down before it releases the
	// record (leaseReceiveLost).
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

// leaseAcquisition is how a pod took the lease: what the record was when it wrote over it. The
// receive loop acts on it through leaseStatus.Settle. A term taken over an expired record that was
// not released (the holder was killed or lost its node, or this pod's own renewals lapsed and then
// resumed) must settle: the receive loop subscribes at once, beside any push binding, which it
// counts as the dead holder's, and holds what it receives until every message the durable has
// outstanding is in its hands, then delivers it in stream order, so the messages the old holder
// had in hand go before newer ones. So must a term taken from an absent or released record that
// carries stale_binding or unsettled, and one taken from an absent record by a pod that has read or
// written a record of the key, or seen the bucket's stream answer no call, since then: that record
// went with the bucket's stream, deleted and made again empty, and its holder steps down dropping
// what it had in hand (lease.absentLost). A term taken from an absent or released record otherwise
// subscribes and delivers at once, and counts a push-bound durable as a pre-lease build's.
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

// leaseStatus is a lease at one instant.
type leaseStatus struct {
	// Holding is whether this process holds the lease now: it holds the record and is inside its
	// validity on the monotonic clock.
	Holding bool
	// Term counts this process's acquisitions, a resume after its renewals lapsed included, so a
	// term the receive loop subscribed for differs from a later one even when no change between
	// them reached it.
	Term uint64
	// How is how Term's acquisition was taken; zero before the first.
	How leaseAcquisition
	// ActiveInstance is the holder the record names as this process last wrote or read it, empty
	// when there is no record or it is released: a standby's /healthz names it.
	ActiveInstance string
	// ServiceSince is the record's service_since as last written or read, zero when no record
	// carried one.
	ServiceSince time.Time
	// Settle is whether Term must settle before it delivers (leaseAcquisition): it was taken over
	// an expired record, resumed after a lapse, taken from a record carrying stale_binding or
	// unsettled, or taken from an absent record after the bucket lost the one this pod knew.
	Settle bool
	// Replaced is the revision of the lease record Term's acquiring write replaced when Term is a
	// candidate for a clean hand-back (HandBack), and zero for any other term. It is the revision a
	// clean-hand-back mark of the pod before this term is keyed by.
	Replaced uint64
	// Resumed is whether Term is this process's own record resumed after its renewals lapsed (the
	// lapse branch of renew), rather than a record another pod wrote: no other pod held the lease
	// between the term before it and this one. Only the lease knows that, and the receive loop
	// needs it to tell its own resume from a take-over over a dead holder's record, both of which
	// How reports as expired.
	Resumed bool
}

// HandBack is whether Term is a candidate for a clean hand-back (Replaced names the record it
// replaced): it was taken from a released record carrying unsettled and neither ack_wait_owed nor
// stale_binding, so the pod that released it stopped gracefully, NAKed what it held with the
// hand-back delay, left no ack wait owed and had no lost node's binding open beside its own
// subscription. Whether that stop then went through cleanly is not read from the record at all:
// the stopping pod writes a mark for the revision Replaced names once it has, and the term's settle
// hold asks the lease for it (lease.HandBackMarked).
func (s leaseStatus) HandBack() bool { return s.Replaced != 0 }

// leaseTerm is what the lease holds of one term of its hold, set whole as the term begins
// (startTermLocked), so nothing an earlier term recorded outlives it.
type leaseTerm struct {
	// started is when the term began on this pod's monotonic clock, zero before the first term:
	// how long a former holder that released the record has had to settle is read from it
	// (FormerHolder), with no wall clock of another pod or of the server in the comparison.
	started time.Time
	// how, settle, replaced and resumed are leaseStatus's How, Settle, Replaced and Resumed:
	// replaced names the record the term's acquiring write wrote over where the term is a
	// candidate for a clean hand-back, which the mark that would vouch for that hand-back is keyed
	// by (HandBackMarked), and is zero for any other term.
	how      leaseAcquisition
	settle   bool
	replaced uint64
	resumed  bool
	// rev is the revision of the write that began the term, an acquisition or a resume: a standby
	// mark written after it is this term's (StandbyMarked). beside is whether the term subscribed
	// beside a push binding it did not wait out (SubscribedBeside), and standbySeen when this
	// process first read a standby mark for it, zero until then (BesideWait).
	rev         uint64
	beside      bool
	standbySeen time.Time
	// unsettled and receiving are the holder's unsettled and receiving, written into the record
	// from the next renewal or release on (Settled, Unsettle, SetReceiving). ackWaitOwed is the
	// ack wait the term owes its successor, which its release writes as ack_wait_owed: set as a
	// term that must settle begins and by a release that outlasted its bound (Release), and
	// cleared when the term's settle hold ends (Settled). Every settling term owes it until then,
	// a term taken from a hand-back included: the hold's end is what says its predecessor's
	// messages are in hand, whether it ended on the durable's count or on the hand-back's mark.
	unsettled   bool
	receiving   bool
	ackWaitOwed bool
	// released is the revision this term's own release wrote, zero while it has written none,
	// and releasedStale the stale_binding that release carried: the clean-hand-back mark of a
	// graceful stop vouches for that revision, and only a release that found no binding beside
	// its own may be vouched for (MarkHandBack). A term begins with both cleared, so no stop is
	// vouched for by a release an earlier term made - the give-up of a term this pod then took the
	// lease back after, say.
	released      uint64
	releasedStale bool
}

// lease is one pod's view of its machine's delivery lease, the record lease.<durable> in the
// listener state bucket. Start runs it; Holding and Status read it at any time; Changes signals
// each acquisition and each loss; Release gives it up on a graceful stop.
type lease struct {
	key string
	// handBackKeys begins this machine's clean-hand-back marks (bus.ListenerHandBackPrefix): one
	// key per lease revision a graceful stop of this machine vouched for. standbyKeys begins its
	// standby marks (bus.ListenerStandbyPrefix): one key per holder boot a pod that delivered
	// without a lease stood by for (lease_standby.go).
	handBackKeys string
	standbyKeys  string
	instance     string
	boot         string
	cfg          leaseConfig
	now          func() time.Time
	logger       *logging.Logger
	changes      chan struct{}
	// renewals asks the running loop for a renewal now rather than at its next turn
	// (SetReceiving), or to give the lease up (GiveUp).
	renewals chan struct{}

	// The loop's own state, read and written only by step (and by Release once the loop ended):
	// the revision a standby is timing and when it first saw it, whether the holder's lapse has
	// been signalled, whether a streak of failed bucket calls has been logged, the revision
	// of the record this process last released on giving the lease up and when (GiveUp), when
	// this pod's receive connection went down, zero while it is up (receiveDown), whether an
	// absent record is one the bucket lost (absentLost), and when a standby first found such a
	// record absent (absentSince).
	seenRev          uint64
	seenAt           time.Time
	lapseSignalled   bool
	failing          bool
	givenUpRev       uint64
	givenUpAt        time.Time
	receiveDownSince time.Time
	// otherRev is the revision of the record the standby's last read found another process
	// holding (not released, naming a holder and another boot than this process's), zero when
	// that read found none: no record, a released one, one it could not decode, or this
	// process's own write. Contend compares it from round to round; seenRev cannot serve, since
	// poll resets it while the receive connection is down and a take that lost resets it too.
	otherRev uint64
	// absentLost is set once this pod has read or written a record of the key (poll, acquire), or a
	// bucket call of its was answered as the bucket's stream being gone (bucketLost). A record absent
	// after that went with the stream, deleted and made again empty by the first reopen to find it
	// gone, while its holder's term ran on: that holder's next renewal finds the record gone and it
	// steps down, dropping what it had in hand, which the durable sends again only at its ack wait.
	// So such an absent record is taken as one carrying unsettled, and its term settles. It is
	// taken only once it has stayed absent for the ttl (absentSince), as an unreleased record is
	// once it has stayed unchanged that long: the holder whose record went with the stream holds
	// until the start of its last renewal before the loss + ttl - margin, however its renewals
	// fail after it, and a term that settles subscribes to the durable at once, beside that
	// holder's binding, so a take any sooner has two pods receiving and relaying. A pod that has
	// done neither, a machine's first, takes an absent record at once.
	absentLost bool
	// absentSince is when this pod first found the record absent, with absentLost set, in a run of
	// polls that each found it absent; zero otherwise. A poll that reads a record or fails, one
	// made while the receive connection is down, and the take end the run. Unlike a revision, which
	// shows the record did not change across the reads that failed between two that found it, an
	// absence shows nothing of the time between two reads: a record written and lost again in a
	// gap a read failed to see could name a holder still inside its validity.
	absentSince time.Time

	mu sync.Mutex
	// kv is the listener state bucket's handle every call of the lease goes through (bucket),
	// replaced once a reopen of the bucket opens another (reopenBucket).
	kv         bus.KeyValue
	held       bool
	rev        uint64
	validUntil time.Time
	// term counts this process's terms (leaseStatus.Term), and current is the state of the latest,
	// set whole as each begins (startTermLocked).
	term    uint64
	current leaseTerm
	// handOverTerm is the last term this process released while it held it, and handOverEnds the
	// moment until which its relays may still give back what they held under it, with a nak
	// (UntilHandedOver), both set as the release ends the hold (endHoldLocked).
	handOverTerm uint64
	handOverEnds time.Time
	record       leaseRecord
	// contendFirst is the record Contend's rounds first found another process holding, zero when
	// none did (StoodByForAnEarlierReceiver).
	contendFirst   leaseRecord
	deliverSubject string
	// staleBinding is the holder's stale_binding, written into the record from the next renewal or
	// release on (SetStaleBinding). A term taken from a record carries that record's over
	// (acquire), and a resume keeps it.
	staleBinding bool
	// giveUpTerm is the term GiveUp asked the loop to give up.
	giveUpTerm uint64
	// receiveUp is the receiver's signal (Contend, Start). The lease reads nothing of the receiver
	// itself; a lease with no signal, a test's, is never down.
	receiveUp func() bool
	// reopen opens the bucket again once its handle can answer no call (newLease, bucketLost);
	// nil keeps the first handle. reopening is set while a reopen runs, so one runs at a time, and
	// runCtx is the running loop's context, which ends a reopen too (Start).
	reopen    func(context.Context) (bus.KeyValue, error)
	reopening bool
	runCtx    context.Context
	stop      context.CancelFunc
	done      chan struct{}
}

// newLease makes machineID's lease over kv for this process, instance, with timing cfg and now
// as its clock. now must carry a monotonic reading (time.Now in production): the lease only
// subtracts its readings and never compares them with another pod's. reopen opens the listener
// state bucket again once the handle the lease holds can answer no call (bucketLost), on the
// lease's connection, or on one it dials again once that has closed for good (openDeliveryLease),
// and returns the new handle. It runs on a goroutine of the lease's own, one at a time, under the
// running loop's context (reopenBucket), which Release ends, so reopen must end with it, a dial
// still trying included (dialLease). A lease with none, a test's, keeps its first handle.
func newLease(kv bus.KeyValue, machineID, instance string, cfg leaseConfig, now func() time.Time, logger *logging.Logger, reopen func(context.Context) (bus.KeyValue, error)) *lease {
	var boot [8]byte
	_, _ = rand.Read(boot[:]) // crypto/rand.Read never returns an error
	return &lease{
		kv:           kv,
		key:          bus.ListenerLeaseKey(machineID),
		handBackKeys: bus.ListenerHandBackPrefix(bus.ListenerDurable(machineID)),
		standbyKeys:  bus.ListenerStandbyPrefix(bus.ListenerDurable(machineID)),
		instance:     instance,
		boot:         hex.EncodeToString(boot[:]),
		cfg:          cfg,
		now:          now,
		logger:       logger,
		changes:      make(chan struct{}, 1),
		renewals:     make(chan struct{}, 1),
		reopen:       reopen,
	}
}

// bucket is the handle every call on the listener state bucket goes through now.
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
			case <-l.renewals:
				timer.Stop()
			}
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
// (poll, absentLost). One another process holds is taken as any standby takes it, once its
// revision has stood unchanged for a full ttl, so the join takes a dead holder's record whatever
// its age and keeps what it delivers on
// (durableReceiver.joinTerm). A revision that moved shows a live holder, which renewed the
// record, or another standby, which took it, and Contend returns with that holder named
// (leaseStatus.ActiveInstance). It compares the revisions its rounds read (otherRev) and no
// clock. The cost is the wait for that move: a join that meets a live holder returns once that
// holder's next renewal lands, within renewEvery and one standby poll, not at its first read. A
// round whose read failed, or whose take another write beat, runs again after the wait it
// returned, and a round while this pod's receive connection is down takes nothing (poll):
// receiveUp is the receiver's signal, the one Start takes, which Contend gives the rounds before
// the first. The rounds' state is the loop's own (step), so Contend runs before Start and never
// beside it. The first record its rounds find another process holding is kept (contendFirst), so
// the join can tell a holder that already received when it first read the bucket from one that
// took the record after (StoodByForAnEarlierReceiver).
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

// UntilLoss is how long is left, on this pod's monotonic clock, before another pod may hold the
// lease while term is this process's hold: the time to the term's loss deadline, the end of its
// validity (validUntil: the start of its last landed renewal + ttl - margin). No standby takes the
// record before it, since a standby takes an unreleased record only once its revision has stood
// unchanged for a full ttl on its own clock (poll). It is zero once term is no longer held:
// another pod took the record (stepDown), this process released it (letGo, releaseReceiveLost),
// its validity ran out (a lapse), or a later term began. A relay bounds each restart of a
// session's consumer by it, and the sweep and the session reaper each delete of one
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

// endHoldLocked ends this process's hold for a release it writes next (letGo,
// releaseReceiveLost). A hold it ends records how long the term's relays may still hand it over
// (UntilHandedOver): the successor's settle wait from now, shortened for clock rates
// (handOverWait), and no later than the validity it cuts. Callers must hold l.mu.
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

// handOverWait is how long, from the moment this pod stops acting for a term, its relays may still
// give back what they held under it and pass on a session's nak or progress: relayFormerSettle, the
// wait the pod that takes a released record keeps before it restarts a session's consumer
// (FormerSettleWait), shortened by (ttl - margin) / ttl, as the validity is against a standby's
// ttl, for the two pods' clock rates. A release counts it from the clear of its hold
// (endHoldLocked). The standby decision of a pod that received without a lease counts it from the
// decision, so it ends before that pod's subscription goes relayFormerSettle later, whose end is
// what lets a holder waiting that binding out receive and restart each consumer
// (durableReceiver.joinTerm).
func (l *lease) handOverWait() time.Duration {
	return time.Duration(float64(relayFormerSettle) * float64(l.cfg.ttl-l.cfg.margin) / float64(l.cfg.ttl))
}

// Status reads the lease now.
func (l *lease) Status() leaseStatus {
	l.mu.Lock()
	defer l.mu.Unlock()
	status := leaseStatus{
		Holding:      l.holdingLocked(),
		Term:         l.term,
		How:          l.current.how,
		ServiceSince: l.record.ServiceSince,
		Settle:       l.current.settle,
		Replaced:     l.current.replaced,
		Resumed:      l.current.resumed,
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
// outstanding is in this one's hands, so it clears unsettled from the next renewal or release on
// and the ack wait the term owed its successor with it. A term that is no longer current changes
// nothing.
func (l *lease) Settled(term uint64) {
	l.mu.Lock()
	if l.term == term {
		l.current.unsettled, l.current.ackWaitOwed = false, false
	}
	l.mu.Unlock()
}

// Unsettle records that term's holder handed messages back on a graceful stop, setting unsettled
// from the next renewal or release on, so the next holder settles. A term that is no longer
// current changes nothing.
func (l *lease) Unsettle(term uint64) {
	l.mu.Lock()
	if l.term == term {
		l.current.unsettled = true
	}
	l.mu.Unlock()
}

// SetReceiving records that term's holder has subscribed to the durable's deliver subject, and
// has the running loop renew at once to write receiving, which a pod that stopped gracefully
// waits for before it lets go of the deliver subject (durableReceiver.linger). It clears no ack
// wait: every settling term, one taken from a clean hand-back included, owes its successor one
// until its settle hold ends (Settled). A term that is no longer current changes nothing.
func (l *lease) SetReceiving(term uint64) {
	l.mu.Lock()
	set := l.term == term && !l.current.receiving
	if set {
		l.current.receiving = true
	}
	l.mu.Unlock()
	if set {
		l.wakeLoop()
	}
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
		l.wakeLoop()
	}
}

// Successor reads the record and reports whether another process has taken it since this one
// released it (it names another boot and is not released, or cannot be read) and whether that
// holder's subscription is up (receiving). A pod that stopped gracefully reads it once its own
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
	return taken, taken && record.Receiving, nil
}

// Release stops the lease and, when this process holds the record, marks it released at its
// revision, no longer receiving, keeping service_since, stale_binding and former_boots as they
// stand and writing unsettled and ack_wait_owed as the term stands (leaseTerm.ackWaitOwed), so a
// standby takes it at its next poll with no TTL wait, and settles in its turn when this term had
// not settled or handed messages back. A term whose validity had run out when it was stopped - a
// lapse the renewals never resumed - releases the record unsettled and owing an ack wait,
// whatever its own flags say: the lapse dropped what the term had in hand and what the durable
// pushed it without an ack, and those come back only at their ack wait, as they would have from
// the expired record this release replaces. A record another pod has already taken is left as it
// is, and that is no error. It returns ctx.Err() when ctx ends before the loop has stopped, and
// the write's error when the record could not be marked; either way this process no longer holds
// the lease, and a record left unreleased is taken as an expired one.
//
// A release that gives up on the loop records the term's ack-wait debt before it returns, so any
// later release of that term writes ack_wait_owed (letGo). The caller's stop goes on without the
// record written: the linger that follows reads its own unreleased record, ends "timeout" at its
// floor and lets go of the deliver subject (durableReceiver.handBack), and the release that
// lands after that - the receiver's own stop - writes a record this stop vouches for with no
// clean-hand-back mark, since the deliver subject was already let go. A standby that takes it
// moments later therefore settles for an ack wait, not for the hand-back delay.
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
			l.mu.Lock()
			l.current.ackWaitOwed = true
			l.mu.Unlock()
			return ctx.Err()
		}
	}
	_, err := l.letGo(releaseHeld)
	return err
}

// releaseCause is why a holder releases its record: the record it writes depends on it
// (releasedRecordLocked).
type releaseCause int

const (
	// releaseHeld is a release of the term as it stands: a stop (Release) or a give-up (giveUp).
	releaseHeld releaseCause = iota
	// releaseReceiveLost is a release because this pod's receive connection is down
	// (releaseReceiveLost).
	releaseReceiveLost
)

// letGo ends this process's hold and, when it held the record, marks the record released at its
// revision, as releasedRecordLocked writes it for cause: no longer receiving, keeping
// service_since and former_boots as they stand, unsettled and ack_wait_owed set when the term had
// lapsed (Release), unsettled, ack_wait_owed and stale_binding set for releaseReceiveLost, and
// every flag as the term stands otherwise. It ends the hold as endHoldLocked does, and the change
// is signalled once the hold has ended and before the write goes out, so the receive loop ends the
// term while a slow write is in flight. It records the revision it wrote and the stale_binding it
// wrote there, which a clean-hand-back mark of this stop would vouch for (MarkHandBack). It
// returns the released record's revision, or zero when it wrote none: it did not hold the record,
// another pod had already taken it (no error), or the write failed (its error).
func (l *lease) letGo(cause releaseCause) (uint64, error) {
	l.mu.Lock()
	held, rev := l.held, l.rev
	record := l.releasedRecordLocked(cause)
	l.endHoldLocked()
	l.mu.Unlock()
	if !held {
		return 0, nil
	}
	l.signal()
	return l.writeRelease(record, rev)
}

// releasedRecordLocked is the record a release of this term writes: the record as this process
// last wrote or read it, marked released and no longer receiving, keeping service_since and
// former_boots as they stand and writing stale_binding, unsettled and ack_wait_owed as the term
// stands, but for the two releases that owe the next holder a full ack wait whatever the term's
// own flags said. A term whose validity had run out writes unsettled and ack_wait_owed: what it
// had in hand comes back only at the ack wait. A release for a receive connection that is down
// (releaseReceiveLost) writes those two and stale_binding, on a term that has not lapsed at all:
// what the durable pushed to the lost connection comes back only at its ack wait, and that
// connection's subscription can still be bound at the server. Callers must hold l.mu.
func (l *lease) releasedRecordLocked(cause releaseCause) leaseRecord {
	receiveLost := cause == releaseReceiveLost
	owesAckWait := l.held && !l.holdingLocked() || receiveLost
	record := l.record
	record.StaleBinding = l.staleBinding || receiveLost
	record.Unsettled, record.AckWaitOwed = l.current.unsettled || owesAckWait, l.current.ackWaitOwed || owesAckWait
	record.Receiving = false
	record.Released = true
	return record
}

// writeRelease writes record, a released record of this term, over revision rev, and records the
// revision it wrote and the stale_binding it wrote there, which a clean-hand-back mark of a stop
// would vouch for (MarkHandBack). It returns the released record's revision, or zero when it
// wrote none: another pod had already taken the record (no error), or the write failed (its
// error).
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
		l.current.released, l.current.releasedStale = next, record.StaleBinding
		l.mu.Unlock()
		l.logger.Info("listener lease released", slog.String("lease", l.key), slog.Uint64("revision", next))
		return next, nil
	case bus.IsCASConflict(err):
		return 0, nil
	default:
		return 0, fmt.Errorf("mark lease %s released: %w", l.key, err)
	}
}

// signal records a change for Changes, without waiting for a reader.
func (l *lease) signal() {
	select {
	case l.changes <- struct{}{}:
	default:
	}
}

// wakeLoop asks the running loop for a turn now rather than at its next (renewals: a renewal for
// SetReceiving, a release for GiveUp), without waiting for it.
func (l *lease) wakeLoop() {
	select {
	case l.renewals <- struct{}{}:
	default:
	}
}

// receiveDown reports whether this pod's receive connection is down at now and how long it has
// been down. It is the one place the receiver's signal is judged (Start), for the
// holder's release (releaseReceiveLost) and the standby's take (poll) alike, and only the loop
// calls it, so the moment it went down needs no lock. A connection that is up forgets that
// moment, so a reconnect inside the bound costs the holder nothing and the next cut is timed
// from itself.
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

// step does one round of the lease, renewing it as the holder, giving it up when GiveUp asked for
// the current term, releasing it when this pod's receive connection has been down for the bound,
// or reading and maybe taking it as a standby, and returns how long to wait before the next. It
// is where the receiver's signal is read, once a round, for the holder and the standby alike
// (receiveDown).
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
			// Wake at the bound rather than at the next renewal, so the release lands at it:
			// every renewal past it renews a record this pod delivers nothing from.
			wait = min(wait, l.cfg.receiveLost-lasted)
		}
		return wait
	}
	return l.poll(down)
}

// giveUp releases the record as letGo does and leaves the loop a standby that does not take that
// released revision back for two standby polls (GiveUp). A record the release could not mark is
// taken, by this process too, once it expires.
func (l *lease) giveUp() time.Duration {
	rev, err := l.letGo(releaseHeld)
	if err != nil {
		l.logger.Warn("listener lease not released; a standby takes it once it expires", slog.String("error", err.Error()))
		l.bucketLost(err)
	}
	return l.standDown(rev)
}

// standDown leaves the loop a standby after this term let the record go at revision rev, zero
// when no release was written: the loop reads the record afresh, does not take rev back for two
// standby polls (poll), and times its next round at the standby poll it returns. Only the loop
// calls it, as it calls giveUp and releaseReceiveLost, so the fields it writes need no lock.
func (l *lease) standDown(rev uint64) time.Duration {
	l.seenRev, l.lapseSignalled = 0, false
	l.givenUpRev, l.givenUpAt = rev, l.now()
	return l.cfg.standbyPoll
}

// releaseReceiveLost stops renewing and releases the record of a holder whose receive connection
// has been down for cfg.receiveLost (receiveDown), down: this pod receives nothing of the
// durable, so the machine's lease must go to a pod that can. The record goes unsettled and owing
// its successor an ack wait whatever this term's own flags stood at, as a lapse's release does,
// and carries stale_binding, which this release sets (releasedRecordLocked): what the durable
// pushed to the lost connection comes back only at its ack wait, and that connection's
// subscription can still be bound at the server. So the pod that takes it settles for the full
// ack wait, subscribing at once beside that binding, and no clean-hand-back mark is written for a
// release no hand-over went through (MarkHandBack). The loop does not take the record back for two
// standby polls, as a give-up does, and takes none at all while the connection stays down (poll).
//
// The hold ends before the release is written (letGo, endHoldLocked), so Holding reads false
// before the write goes out, and the relays' settle and hand-back from then on are held to the
// successor's settle wait (UntilHandedOver). A release that lands while its reply is slow or lost
// hands the record to a standby that can subscribe at once, and this pod already counts itself no
// holder by then, so when its receive connection comes back in place the two do not both deliver a
// message. A record another pod has already taken writes nothing and is no error: the revision
// logged is then zero. A release the bucket does not take is noted (noteFailure) and this pod
// stands down all the same, with no renewal: a standby takes the record it leaves unreleased as an
// expired one once that has lain unchanged for the ttl, and settles. In every case the change is
// signalled before the write goes out, and the receive loop ends the term as it ends any lost
// lease, dropping the subscription on the dead connection with no hand-back possible on it
// (durableReceiver.endLost).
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

// renew rewrites the holder's record at the revision it last wrote. A renewal that lands counts
// from its own start; one that started after the validity ran out is a resume, a new term taken
// as over an expired record, which must settle and so writes unsettled, owes its successor an ack
// wait until its settle hold ends, and has not subscribed yet and so writes receiving false. The
// resume is this process's own record (Resumed), which the receive loop tells from a take-over
// over another pod's expired record. A wrong revision means another pod took the record, and this
// process steps down; any other failure is retried every renewEvery, sooner when the validity ends
// first, so its end is signalled, and at once when the validity ran out during the failed call and
// its end is not signalled yet: the next round signals it.
func (l *lease) renew() time.Duration {
	start := l.now()
	l.mu.Lock()
	lapsed := !start.Before(l.validUntil)
	record, rev := l.record, l.rev
	record.DeliverSubject = l.deliverSubject
	record.StaleBinding, record.Unsettled = l.staleBinding, l.current.unsettled || lapsed
	record.Receiving = l.current.receiving && !lapsed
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
			// An earlier renewal landed though its reply was lost: the record is this process's
			// own write, so renew again at that revision. The validity is not extended until a
			// renewal's reply arrives.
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

// startTermLocked begins a term of this process's hold, whichever way it was taken: the take of a
// record (acquire) and the resume of this process's own after its renewals lapsed
// (resumeTermLocked). t says how the term was taken, whether it must settle, the revision its
// acquiring write replaced where it is a candidate for a clean hand-back, and whether it is a
// resume (leaseTerm); it counts the term and replaces the last term's state with t as one value,
// so nothing an earlier term recorded outlives it: no term has subscribed, released a record or
// subscribed beside a binding when it starts, and its stop marks a hand-back only for a record
// its own release wrote (MarkHandBack). It sets what follows from settle, a term that must settle
// being unsettled and owing its successor an ack wait from here until its settle hold ends
// (Settled), stamps the term's start on this pod's monotonic clock, which is how long a former
// holder that released the record has had to settle (FormerHolder), and records the revision of
// the write that began it (l.rev, which both callers set first), after which a standby mark for it
// is written (StandbyMarked). acquire records stale_binding itself, which it carries over from the
// record it took. Callers must hold l.mu.
func (l *lease) startTermLocked(t leaseTerm) {
	l.term++
	t.started, t.rev = l.now(), l.rev
	t.unsettled, t.ackWaitOwed = t.settle, t.settle
	l.current = t
}

// resumeTermLocked begins the term of this process's own record resumed after its renewals lapsed
// (renew). It is taken as over an expired record, which must settle and is no candidate for a
// clean hand-back, and marked a resume (leaseStatus.Resumed), so the receive loop tells it from a
// take-over over a dead holder's record. Callers must hold l.mu.
func (l *lease) resumeTermLocked() {
	l.startTermLocked(leaseTerm{how: leaseTakenExpired, settle: true, resumed: true})
}

// stepDown ends the holder's hold after a renewal found another pod's record.
func (l *lease) stepDown() {
	l.mu.Lock()
	l.held, l.rev, l.validUntil = false, 0, time.Time{}
	l.mu.Unlock()
	l.seenRev, l.lapseSignalled = 0, false
	l.logger.Warn("listener lease lost: another listener holds it", slog.String("lease", l.key))
	l.signal()
}

// ownRevision reads the record after a renewal's conflict and reports its revision and whether it
// is this process's own unreleased write (its boot), which only a renewal whose reply was lost
// leaves behind.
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

// poll reads the record as a standby and takes it when it is absent (Create), released (Update
// at its revision, at once) or unchanged for a full ttl since this process first saw its
// revision (Update at that revision). The released revision this process wrote on giving the
// lease up it takes only two standby polls after that (GiveUp), so another standby takes it first.
// An absent record after this pod has known one, or seen the bucket's stream gone, is taken only
// once it has stayed absent for a full ttl since this process first found it absent, and as one
// carrying unsettled, so its term settles (absentLost, absentSince); any other absent record is
// taken at once. Each read records the revision of a record another process holds, for Contend
// (otherRev).
//
// down is whether this pod's receive connection is down (receiveDown): it then reads the record,
// so its /healthz still names the holder, and takes none, since a pod that receives nothing would
// hold the machine's lease and deliver nothing from it. It forgets the revision or the absence it
// was timing with it, so once the connection is back it stands by again from that poll on.
func (l *lease) poll(down bool) time.Duration {
	entry, err := l.bucket().Get(l.key)
	seen := l.now()
	if errors.Is(err, nats.ErrKeyNotFound) {
		l.recovered()
		l.mu.Lock()
		l.record = leaseRecord{}
		l.mu.Unlock()
		l.seenRev, l.otherRev = 0, 0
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
		// An unreadable record is taken as one that is not released, once it stays unchanged for
		// the ttl, and nothing of it is kept.
		if entry.Revision() != l.seenRev {
			l.logger.Warn("listener lease record unreadable", slog.String("lease", l.key),
				slog.Uint64("revision", entry.Revision()), slog.String("error", err.Error()))
		}
		record = leaseRecord{}
	}
	l.mu.Lock()
	l.record = record
	l.mu.Unlock()
	l.otherRev = 0
	if !record.Released && record.Holder != "" && record.Boot != l.boot {
		l.otherRev = entry.Revision()
	}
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

// acquire writes this process's record over previous (nil: none) and, once it reads back the
// write's server timestamp, holds the lease from the write's start. service_since starts again
// at that timestamp when no record was there, when it carried none, or when its last write is
// more than two ttl older than this one, since then no pod of the machine was serving; otherwise
// it is kept. stale_binding is carried over, ack_wait_owed is read and written false, unsettled is
// written when the term must settle (leaseAcquisition), and receiving is written false until the
// term subscribes. A term that must settle owes its successor an ack wait from here until its
// settle hold ends, a term taken from a clean hand-back included (SetReceiving, Settled). A
// released record carrying unsettled and neither ack_wait_owed nor stale_binding makes the term a
// candidate for a clean hand-back, and the revision it replaces is what the stopping pod's mark
// for that hand-back is keyed by (HandBackMarked). former_boots adds previous's boot
// to previous's own (formerBoots): the acquiring write stamps it with previous's timestamp, the
// latest server time known before it, and once the write's own timestamp is read back it is
// stamped with that. The record is renewed at
// once to store service_since, acquired_at and that stamp. The write is read back by key, a direct
// get on the key's own subject, which the listener's grant allows; a get by revision is a direct
// get on the stream's bare subject, which it does not. A direct get may be answered by any copy of
// the bucket, and a copy stands up to a write behind its leader, so a read back of the write from
// one that has not caught up is read again (readBack). A read back that finds a revision above the
// write's means another write landed after it: the lease is not held and the record is polled
// again at once. A write whose timestamp cannot be read back, a copy still behind at readBack's
// last read included, is not counted as held: the record then expires as any unreleased one does,
// and a standby, this one included, takes it after the ttl. A copy still behind is read again a
// standby poll later, not at once: a read at once would come from that same copy, find the record
// from before the take, write over it and lose the compare-and-set to the take itself, round after
// round with no wait for as long as the copy lags.
func (l *lease) acquire(previous nats.KeyValueEntry, record leaseRecord, how leaseAcquisition) time.Duration {
	start := l.now()
	l.mu.Lock()
	record.DeliverSubject = l.deliverSubject
	l.mu.Unlock()
	before := record
	if previous != nil {
		record.FormerBoots = formerBoots(before, l.boot, previous.Created())
	}
	record.Holder, record.Boot, record.Released, record.AcquiredAt = l.instance, l.boot, false, time.Time{}
	settle := how == leaseTakenExpired || record.StaleBinding || record.Unsettled
	record.Unsettled, record.AckWaitOwed, record.Receiving = settle, false, false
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
			// Another write landed after the take, or a delete after its update: read the record
			// again at once.
			return 0
		case err == nil, errors.Is(err, nats.ErrKeyNotFound):
			// The copy that answers is still behind the take at readBack's last read.
			return l.cfg.standbyPoll
		}
		l.noteFailure("read back", err)
		return l.cfg.standbyPoll
	}
	record.AcquiredAt = written.Created()
	if previous != nil {
		record.FormerBoots = formerBoots(before, l.boot, written.Created())
	}
	if previous == nil || record.ServiceSince.IsZero() || written.Created().Sub(previous.Created()) > 2*l.cfg.ttl {
		record.ServiceSince = written.Created()
	}
	// A released record carrying unsettled, no debt and no stale binding is a candidate for a
	// clean hand-back: the pod that released it stopped gracefully, NAKed what it held with the
	// hand-back delay, left no ack wait owed and had no lost node's binding open beside its own
	// subscription. Nothing here says that stop went on to hand the deliver subject over: the
	// stopping pod writes a mark for this revision once it has, and the term's settle hold reads
	// it (HandBackMarked). A record that carries a debt or a stale binding is no candidate
	// however fresh it is, and one this term replaced is a candidate however old.
	handBack := how == leaseTakenReleased && before.Unsettled && !before.AckWaitOwed && !before.StaleBinding
	var replaced uint64
	if handBack {
		replaced = previous.Revision()
	}
	l.absentLost = true
	l.mu.Lock()
	l.held, l.rev, l.record = true, rev, record
	l.validUntil = start.Add(l.cfg.ttl - l.cfg.margin)
	l.startTermLocked(leaseTerm{how: how, settle: settle, replaced: replaced})
	l.staleBinding = record.StaleBinding
	term := l.term
	l.mu.Unlock()
	l.seenRev, l.lapseSignalled = 0, false
	l.logger.Info("listener lease acquired", slog.String("lease", l.key), slog.String("from", how.String()),
		slog.Uint64("term", term), slog.Uint64("revision", rev), slog.Time("service_since", record.ServiceSince),
		slog.Bool("settle", settle), slog.Bool("stale_binding", record.StaleBinding),
		slog.Bool("hand_back", handBack), slog.Uint64("replaced", replaced))
	l.signal()
	return l.renew()
}

// leaseReadBackTries bounds the reads of a take's write back from a copy that has not caught up
// with it (lease.readBack), leaseReadBackSpacing apart: a copy that answers a direct get stands up
// to one write behind the stream's leader and catches up within milliseconds, so 200 ms of reads
// cost the holder's validity little and outlast that lag many times over.
const (
	leaseReadBackTries   = 5
	leaseReadBackSpacing = 50 * time.Millisecond
)

// readBack reads the record a take wrote at revision rev back by key on kv, created saying the take
// was a create of a key that held no record. Once a compare-and-set has landed at rev, every later
// write of the key lands above it, so a read of a lower revision, or of no record just after this
// pod's own create, came from a copy behind the stream's leader, and is made again, up to
// leaseReadBackTries reads leaseReadBackSpacing apart. It returns the last read's entry and error:
// rev is the write's own, a revision above it a write that landed after it, and anything else a
// read back that never caught up or failed, which acquire counts as no hold.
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

// noteFailure logs the first failed bucket call of a streak, and has the bucket opened again when
// the failure says its handle can answer no call (bucketLost); recovered logs the streak's end.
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

// writeMark writes mark, as JSON, under key, one bucket call within ctx: a clean-hand-back mark
// (MarkHandBack) or a standby mark (MarkStandby). what names the mark in the error.
func (l *lease) writeMark(ctx context.Context, what, key string, mark any) error {
	value, err := json.Marshal(mark)
	if err != nil {
		return fmt.Errorf("encode the %s: %w", what, err)
	}
	kv := l.bucket()
	if _, _, err := bus.BoundedOn(ctx, kv, func() (uint64, error) { return kv.PutWithin(ctx, key, value) }); err != nil {
		return fmt.Errorf("write the %s %s: %w", what, key, err)
	}
	return nil
}

// readMark reads the mark under key into mark, one bucket call within ctx, and returns the entry
// it decoded: nil, with no error, for a key the bucket has not got. what names the mark in the
// error.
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

// The lines the lease logs as it opens its bucket again (reopenBucket).
const (
	// leaseBucketReopenFailedLine is a try that failed, at WARN, or at ERROR when the NATS grant
	// refused the bucket, with the error and the wait before the next try.
	leaseBucketReopenFailedLine = "listener lease bucket reopen failed; retrying"
	// leaseBucketReopenedLine is the open that succeeded, at INFO.
	leaseBucketReopenedLine = "listener lease bucket reopened"
)

// bucketLost starts a reopen of the bucket's handle when err, a failed bucket call's, says that
// handle may answer no call again: its connection has closed for good (nats.ErrConnectionClosed),
// as nats.go closes one whose nkey the server refused twice in a row, or the bucket's stream may be
// gone, which a read answers with no responders and a write with no stream (nats.ErrNoResponders,
// nats.ErrNoStreamResponse). A stream electing a leader answers a read the same, so for those two
// the reopen first reads whether the stream is gone (reopenBucket). Either of them also has an
// absent record found later taken as one that must settle (absentLost): the stream may have gone
// with the record. A reopen already running, a lease given no way to reopen (newLease) and one
// whose loop has not started start none. The calls go on through the old handle meanwhile and fail
// as before, so a holder's validity runs out and its loss is signalled as any lapse's. Only the
// loop calls it.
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

// reopenBucket opens the bucket again (newLease's reopen) until an open succeeds or ctx, the
// running loop's, ends, and makes the handle it opened the one every later call goes through
// (bucket). kv is the handle whose call failed, and closed whether that call found its connection
// closed for good. A call that did not is reopened for only once a read of kv's stream says it is
// gone (bus.KeyValue.StreamGone): a stream that stands, electing a leader or with a leader again,
// takes kv's calls once it serves, and is opened no more. A failed try is logged with
// leaseBucketReopenFailedLine, at WARN, or at ERROR when the NATS grant refuses the bucket
// (errListenerStateRefused), and tried again after a refusedBackoff's wait, as a start step's
// refused tries wait. A try that ctx ended, which Release ends, is tried no more and logs nothing:
// nothing tries it again.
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
