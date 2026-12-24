package main

import (
	"context"
	"strconv"
)

type handBackMark struct {
	Instance string `json:"instance"`
	Boot     string `json:"boot"`
	Revision uint64 `json:"revision"`
}

func (l *lease) handBackKey(revision uint64) string {
	return l.handBackKeys + strconv.FormatUint(revision, 10)
}

// MarkHandBack writes the clean-hand-back mark for the record this process released, so the pod
// that took that record ends its settle hold at the hand-back delay rather than an ack wait
// (HandBackMarked). The caller vouches for what it alone knows - its linger ended with another
// pod receiving, its drain was confirmed, and the message in hand's handler returned - and the
// lease for what it knows: it writes nothing unless the release of the term being stopped wrote
// a record (a release that outlasted its bound wrote none, and the late release that follows it
// is past the linger; a release an earlier term made is cleared when this one starts,
// startTermLocked) and that record carried no stale binding, in which case what a lost node's
// binding held comes back only at its ack wait. It reports whether the mark was written. ctx
// bounds the write, which is one bucket call; a write that fails is the caller's to log, and
// costs the next holder its ack wait and no more.
func (l *lease) MarkHandBack(ctx context.Context) (bool, error) {
	l.mu.Lock()
	revision, stale := l.current.released, l.current.releasedStale
	mark := handBackMark{Instance: l.instance, Boot: l.boot, Revision: revision}
	l.mu.Unlock()
	if revision == 0 || stale {
		return false, nil
	}
	if err := l.writeMark(ctx, "hand-back mark", l.handBackKey(revision), mark); err != nil {
		return false, err
	}
	return true, nil
}

// HandBackMarked reports whether the pod that released the record term was taken from marked that
// hand-over clean (MarkHandBack). It is the one judgement of a hand-back there is: a term that is
// no candidate (leaseStatus.HandBack), or is no longer the current term, is not marked and asks
// the bucket nothing. A read that fails is reported with false, so the caller holds on: a settle
// hold that cannot read the mark waits as long as any other, which is what a message that reached
// no subscriber needs.
func (l *lease) HandBackMarked(ctx context.Context, term uint64) (bool, error) {
	l.mu.Lock()
	revision := l.current.replaced
	candidate := l.term == term && revision != 0
	l.mu.Unlock()
	if !candidate {
		return false, nil
	}
	var mark handBackMark
	entry, err := l.readMark(ctx, "hand-back mark", l.handBackKey(revision), &mark)
	if entry == nil || err != nil {
		return false, err
	}
	return mark.Revision == revision, nil
}
