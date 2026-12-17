package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

// A standby mark is how a pod that delivered without a lease tells the pod holding the lease that
// it stood by, so that holder's relays may restart a session's consumer that this pod's relays
// may have acted on until then.
//
// A holder whose term must settle (an expired record, or a released one carrying stale_binding or
// unsettled) subscribes beside a push binding it finds rather than waiting it out
// (durableReceiver.serve), and that binding can be a pod of this build that delivers without a
// lease, whose relays act on the session consumers until its join reads the holder's record and
// stands by (durableReceiver.joinTerm), and then for the hand-over bound that decision gives them
// (lease.handOverWait, 800 ms on production timing). The holder cannot tell such a binding from a
// dead or lost holder's lingering connection: nats-server reports a push consumer's binding as one
// flag (ConsumerInfo.PushBound), which the holder's own subscription keeps set. So the pod that
// stands by writes a mark once its relays' term is cleared, and the holder's relays wait, before
// their first restart of a session's consumer, until the holder has read that mark and
// relayFormerSettle has passed since, a wait that ends after the hand-over bound counted from the
// decision, which came before the mark; or, with no mark, until besideCap has passed since the
// holder's acquisition (BesideWait). The cap covers the race the join runs: a pod whose join
// already reads the record when the holder takes it decides at its next poll, by leaseStandbyPoll
// after the take, or once the holder's next renewal lands. It does not cover a pod that first opens
// the bucket after the holder took the lease: a pod whose grant lacked the listener state bucket
// while another pod of its machine held the lease, which the README's grant rule excludes, since a
// wait long enough to cover it (the 30 s retry of the bucket, its join and the bound, about 35 s)
// would hold every take-over beside a lost node's lingering binding past the 15 s a hard take-over
// is bounded at. Such a pod logs leaseJoinedBesideReceiverLine at its decision.
//
// The mark is its own key in the listener state bucket, `standby.<durable>.<holder boot>`
// (bus.ListenerStandbyPrefix), named for the boot of the holder the pod stood by for, as the record
// it read named it. A holder takes a mark only when it names its own boot and the bucket wrote it
// after the holder's acquiring write (entry revisions are the bucket stream's sequence, which the
// lease record shares), so a mark an earlier term of the same process was given is not read as
// this term's. Nothing removes a mark: the bucket's MaxAge (listenerStateMaxAge, 20 minutes) drops
// it.
//
// One key per holder boot is one mark, and the holder's relays wait relayFormerSettle from the
// first they read. That covers every pod that can act on a session's consumer beside the holder
// while at most one pod without a lease receives, as the README's one-pod rule has it: a second
// pod without a lease waits out the first one's push binding before it subscribes
// (durableReceiver.serve), and its relays follow no term until it does (durableReceiver.begin), so
// it acts on no consumer and its join, finding the holder's record, stands it by with no term to
// clear and writes no mark (joinTerm runs only for a term that received). Two pods without a lease
// that receive at once, both having read the durable unbound or one resubscribing after a replaced
// connection (durableReceiver.resubscribe), each write the mark at their decisions, and the
// holder's relays can restart a consumer inside the later pod's hand-over bound. The holder cannot
// wait for every such mark: nothing tells it how many pods stand by, since a join writes nothing to
// the bucket before its decision. That configuration is outside what the listener covers, and not
// for the holder's sake alone: those two pods' relays already act on the same consumers as each
// other before any pod holds the lease.
type standbyMark struct {
	Instance   string `json:"instance"`
	Boot       string `json:"boot"`
	HolderBoot string `json:"holder_boot"`
}

// standbyKey is the key of the mark a pod that stood by writes for the holder with boot holderBoot.
func (l *lease) standbyKey(holderBoot string) string {
	return l.standbyKeys + holderBoot
}

// besideCap is how long after its acquisition a term that subscribed beside a binding keeps its
// relays from restarting a session's consumer when no standby mark comes (BesideWait): a standby
// poll, a renewal and relayFormerSettle, the wait the holder keeps from the decision of a pod
// whose join read the record before or as the holder took it.
func (l *lease) besideCap() time.Duration {
	return l.cfg.standbyPoll + l.cfg.renewEvery + relayFormerSettle
}

// SubscribedBeside records that term, a term that must settle, subscribed beside a push binding it
// did not wait out (durableReceiver.serve), so its relays wait for a standby mark, or besideCap,
// before they restart a session's consumer (BesideWait). A term that is no longer current changes
// nothing, and a second call for the same term keeps a mark it already read.
func (l *lease) SubscribedBeside(term uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.term == term && l.besideTerm != term {
		l.besideTerm, l.standbySeen = term, time.Time{}
	}
}

// BesideWait is how long this pod's relays must still wait before they restart a session's consumer
// because the current term subscribed beside a binding (SubscribedBeside): until relayFormerSettle
// after this process read a standby mark for the term (StandbyMarked), or, with none read, until
// besideCap after the term's acquisition. It is zero for a term that subscribed beside nothing, and
// once the wait has passed.
func (l *lease) BesideWait() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.besideTerm == 0 || l.besideTerm != l.term {
		return 0
	}
	if !l.standbySeen.IsZero() {
		return max(0, l.standbySeen.Add(relayFormerSettle).Sub(l.now()))
	}
	return max(0, l.termStarted.Add(l.besideCap()).Sub(l.now()))
}

// relayRestartWait is how long a relay of the pod holding l must still wait before it restarts a
// session's consumer at its ack floor (sessionRelays.formerSettle): while a former holder that
// released the lease may still be settling the frames it had unanswered (FormerSettleWait), and
// while a term that subscribed beside a binding waits for the standby mark of a pod that delivered
// without a lease there (BesideWait). A pod without a lease waits for nothing.
func relayRestartWait(l *lease) time.Duration {
	if l == nil {
		return 0
	}
	return max(l.FormerSettleWait(), l.BesideWait())
}

// AwaitsStandbyMark reports whether term is the current term, subscribed beside a binding, has read
// no standby mark yet and is still inside besideCap: while it does, a read of the mark can still
// change what its relays wait for (durableReceiver.watchStandbyMark).
func (l *lease) AwaitsStandbyMark(term uint64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.term == term && l.besideTerm == term && l.standbySeen.IsZero() && l.now().Before(l.termStarted.Add(l.besideCap()))
}

// StandbyMarked reads the standby mark for this process's boot and reports whether one is there
// that names this boot and was written after term's acquiring write. The first it finds for the
// current term is recorded as read now, which starts the relays' relayFormerSettle (BesideWait). A
// term that is no longer current asks the bucket nothing. A read that fails is reported with false
// and its error, so the relays wait on to besideCap. ctx bounds the read, which is one bucket call.
func (l *lease) StandbyMarked(ctx context.Context, term uint64) (bool, error) {
	l.mu.Lock()
	current, acquired := l.term == term, l.termRev
	l.mu.Unlock()
	if !current {
		return false, nil
	}
	key := l.standbyKey(l.boot)
	entry, _, err := bus.BoundedOn(ctx, l.kv, func() (nats.KeyValueEntry, error) { return l.kv.Get(key) })
	if errors.Is(err, nats.ErrKeyNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the standby mark %s: %w", key, err)
	}
	var mark standbyMark
	if err := json.Unmarshal(entry.Value(), &mark); err != nil {
		return false, fmt.Errorf("decode the standby mark %s: %w", key, err)
	}
	if mark.HolderBoot != l.boot || entry.Revision() <= acquired {
		return false, nil
	}
	l.mu.Lock()
	if l.term == term && l.besideTerm == term && l.standbySeen.IsZero() {
		l.standbySeen = l.now()
	}
	l.mu.Unlock()
	return true, nil
}

// MarkStandby writes the standby mark for the holder the lease record named as this process's join
// last read it, the holder its decision stood by for (durableReceiver.joinTerm), so that holder's
// relays, which may have started beside this pod's binding, restart a session's consumer only once
// this pod's relays can no longer act on it. It writes nothing for a record that names no other
// process's unreleased hold. It reports whether the mark was written. ctx bounds the write, which
// is one bucket call; a write that fails is the caller's to log, and leaves the holder's relays to
// wait besideCap from its acquisition instead.
func (l *lease) MarkStandby(ctx context.Context) (bool, error) {
	l.mu.Lock()
	record := l.record
	mark := standbyMark{Instance: l.instance, Boot: l.boot, HolderBoot: record.Boot}
	l.mu.Unlock()
	if record.Released || record.Holder == "" || record.Boot == "" || record.Boot == l.boot {
		return false, nil
	}
	value, err := json.Marshal(mark)
	if err != nil {
		return false, fmt.Errorf("encode the standby mark: %w", err)
	}
	key := l.standbyKey(record.Boot)
	if _, _, err := bus.BoundedOn(ctx, l.kv, func() (uint64, error) { return l.kv.PutWithin(ctx, key, value) }); err != nil {
		return false, fmt.Errorf("write the standby mark %s: %w", key, err)
	}
	return true, nil
}

// StoodByForAnEarlierReceiver reports whether the holder this process's join stood by for was
// already holding the lease and receiving when the join first read the record: the first record
// Contend's rounds found another process holding names the same boot as the record the decision
// read, and says receiving. That holder subscribed while this pod delivered without a lease beside
// it, before this pod could read the bucket, so its relays may have restarted session consumers
// this pod's relays were acting on, which no standby mark can cover (the configuration the README's
// grant rule excludes). A join whose first read found a dead or absent record, which the holder
// then took, reports false.
func (l *lease) StoodByForAnEarlierReceiver() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	first := l.contendFirst
	return first.Receiving && first.Boot != "" && first.Boot == l.record.Boot && !l.record.Released
}
