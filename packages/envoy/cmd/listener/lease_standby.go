package main

import (
	"context"
	"time"
)

type standbyMark struct {
	Instance   string `json:"instance"`
	Boot       string `json:"boot"`
	HolderBoot string `json:"holder_boot"`
}

func (l *lease) standbyKey(holderBoot string) string {
	return l.standbyKeys + holderBoot
}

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
	if l.term == term && !l.current.beside {
		l.current.beside, l.current.standbySeen = true, time.Time{}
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
	if !l.current.beside {
		return 0
	}
	if !l.current.standbySeen.IsZero() {
		return max(0, l.current.standbySeen.Add(relayFormerSettle).Sub(l.now()))
	}
	return max(0, l.current.started.Add(l.besideCap()).Sub(l.now()))
}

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
	return l.term == term && l.current.beside && l.current.standbySeen.IsZero() && l.now().Before(l.current.started.Add(l.besideCap()))
}

// StandbyMarked reads the standby mark for this process's boot and reports whether one is there
// that names this boot and was written after term's acquiring write. The first it finds for the
// current term is recorded as read now, which starts the relays' relayFormerSettle (BesideWait). A
// term that is no longer current asks the bucket nothing. A read that fails is reported with false
// and its error, so the relays wait on to besideCap. ctx bounds the read, which is one bucket call.
func (l *lease) StandbyMarked(ctx context.Context, term uint64) (bool, error) {
	l.mu.Lock()
	current, acquired := l.term == term, l.current.rev
	l.mu.Unlock()
	if !current {
		return false, nil
	}
	var mark standbyMark
	entry, err := l.readMark(ctx, "standby mark", l.standbyKey(l.boot), &mark)
	if entry == nil || err != nil {
		return false, err
	}
	if mark.HolderBoot != l.boot || entry.Revision() <= acquired {
		return false, nil
	}
	l.mu.Lock()
	if l.term == term && l.current.beside && l.current.standbySeen.IsZero() {
		l.current.standbySeen = l.now()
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
	if err := l.writeMark(ctx, "standby mark", l.standbyKey(record.Boot), mark); err != nil {
		return false, err
	}
	return true, nil
}

// StoodByForAnEarlierReceiver reports whether the holder this process's join stood by for was
// already holding the lease and receiving when the join first read the record: the first record
// Contend's rounds found another process holding names the same boot as the record the decision
// read, and carries subscribed. That holder subscribed while this pod delivered without a lease beside
// it, before this pod could read the bucket, so its relays may have restarted session consumers
// this pod's relays were acting on, which no standby mark can cover (the configuration the README's
// grant rule excludes). A join whose first read found a dead or absent record, which the holder
// then took, reports false.
func (l *lease) StoodByForAnEarlierReceiver() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	first := l.contendFirst
	return first.Subscribed && first.Boot != "" && first.Boot == l.record.Boot && !l.record.Released
}
