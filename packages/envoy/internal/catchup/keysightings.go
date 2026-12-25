package catchup

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// TransferKeyMissingSeries counts each missing-key sighting that a confirming read confirmed, once.
// A registration of a moved session whose transfer key is missing, names another transfer than the
// session's newest move from legacy to native, or stands at another place than that move where the
// registration would activate the transfer or write its latch back, or is activated at another
// place under a latch at or above the move's place, records a sighting in the replica's memory, one
// per session, and counts nothing: the newest move's transfer id and place as it read them, what the
// key held and whether the latch in the slot record stood at or above the move's place, and logs
// the first three at warning level. A confirming read, 25 seconds or more after the sighting, reads
// the session's newest move from its verified transition history as it then stands, its transfer key
// and the latch in its slot record, the key and the latch each at its stream's leader, and counts the
// sighting, with an error log that names the latch it read, only where that newest move is the one
// the sighting recorded, and the key holds what the sighting recorded, still mismatches, and the
// latch still stands, or still does not, as it did. It clears the sighting where the key no longer
// mismatches or the newest move is another, and records another mismatch against the same move as
// a new first sighting in its place. A key whose newest write is a delete or purge marker, or whose
// subject the leader's index does not list, is absent; a listed subject whose last message the
// leader cannot read is a failed read, tried again 25 seconds later. An uncounted sighting that is
// no counted sighting's replacement, with no confirming read that answered within 10 minutes, is
// dropped. The counter is exported at 0 from the process's start, for the history; no rule reads it.
const TransferKeyMissingSeries = "envoy_catchup_transfer_key_missing_total"

// TransferKeyMissingHeldSeries is a replica's gauge of the sum of the sessions' shares, exported at 0
// from the process's start; EnvoyCatchupTransferKeyMissing fires while it is above 0 on any replica.
// A counted sighting is of the holding-latch case where its confirming read found the key activated,
// naming the newest move's transfer, at another place than the move's, under a latch at or above
// the move's place, and of a refused case otherwise. A sighting that replaces a counted sighting, or
// replaces that counted sighting's uncounted replacement, is that counted sighting's replacement,
// held like it and never dropped. A session's share is 1 where the replica holds, for it, a counted
// sighting of a refused case or that counted sighting's uncounted replacement, and 0 otherwise; a
// replacement that counts takes the share its own case gives. A counted sighting stays held and
// counts nothing more: a registration whose read differs from it starts a confirming read 25
// seconds later, and it is read again once every 10 minutes, so it can end with no registration. A
// restart holds no sighting.
const TransferKeyMissingHeldSeries = "envoy_catchup_transfer_key_missing_held"

// TransferKeyLatchPlaceSeries counts each count of the holding-latch case (TransferKeyMissingHeldSeries),
// which TransferKeyMissingSeries counts too, exported at 0 from the process's start so that its
// first count is a rise: EnvoyCatchupTransferKeyMissing fires on any increase of it over 5 minutes.
const TransferKeyLatchPlaceSeries = "envoy_catchup_transfer_key_latch_place_total"

const (
	keyConfirmWindow = 25 * time.Second
	keyDropWindow    = 10 * time.Minute
)

type keySightings struct {
	mu   sync.Mutex
	held map[string]*keySighting
}

type keySighting struct {
	move     profileGate
	seen     keySeen
	at       time.Time
	due      time.Time
	counted  bool
	replaces bool
	share    int64
	wake     chan struct{}
}

type keySeen struct {
	held       bool
	transferID string
	state      native.TransferState
	place      uint64
	latched    bool
}

func keySeenOf(key native.Transfer, held, latched bool) keySeen {
	seen := keySeen{latched: latched}
	if !held {
		return seen
	}
	seen.held, seen.transferID, seen.state = true, key.TransferID, key.State
	if key.Commit != nil {
		seen.place = key.Commit.Transition.Place
	}
	return seen
}

type keyOutcome string

const (
	keyReadFailed keyOutcome = "failed"
	keyCleared    keyOutcome = "cleared"
	keyCounted    keyOutcome = "counted"
	keyKept       keyOutcome = "kept"
	keyReplaced   keyOutcome = "replaced"
	keyDropped    keyOutcome = "dropped"
)

func (sg *keySighting) droppable() bool {
	return !sg.counted && !sg.replaces
}

func (sg *keySighting) readBy(at time.Time) {
	if at.Before(sg.due) {
		sg.due = at
		select {
		case sg.wake <- struct{}{}:
		default:
		}
	}
}

func (k *keySightings) shares() int64 {
	k.mu.Lock()
	defer k.mu.Unlock()
	var sum int64
	for _, sg := range k.held {
		sum += sg.share
	}
	return sum
}

func (s *Service) sightKey(sid string, gate profileGate, seen keySeen, mismatch bool) {
	now := time.Now()
	s.keys.mu.Lock()
	if held := s.keys.held[sid]; held != nil {
		if held.counted && (!mismatch || gate.transferID != held.move.transferID || gate.place != held.move.place || seen != held.seen) {
			held.readBy(now.Add(s.keyWindow))
		}
		s.keys.mu.Unlock()
		return
	}
	if !mismatch {
		s.keys.mu.Unlock()
		return
	}
	sg := &keySighting{move: gate, seen: seen, at: now, due: now.Add(s.keyWindow), wake: make(chan struct{}, 1)}
	s.keys.held[sid] = sg
	s.keys.mu.Unlock()
	if !s.goTracked(func() { s.followKeySighting(sid) }) {
		s.keys.mu.Lock()
		if s.keys.held[sid] == sg {
			delete(s.keys.held, sid)
		}
		s.keys.mu.Unlock()
		return
	}
	s.logSighting(sid, gate, seen)
}

func (s *Service) logSighting(sid string, move profileGate, seen keySeen) {
	s.logger.Warn("catch-up sighted a moved session's transfer key missing, naming another transfer or standing at another place than its newest move from legacy to native; a confirming read counts it only if it still stands",
		"session", sid, "transfer_id", move.transferID, "place", move.place,
		"key_held", seen.held, "key_transfer_id", seen.transferID, "key_state", string(seen.state), "key_place", seen.place)
}

func (s *Service) followKeySighting(sid string) {
	ctx, stop := serviceboot.FromStop(context.Background(), s.stop)
	defer stop()
	for {
		now := time.Now()
		s.keys.mu.Lock()
		sg := s.keys.held[sid]
		if sg.droppable() && !now.Before(sg.at.Add(s.keyDrop)) {
			delete(s.keys.held, sid)
			s.keys.mu.Unlock()
			s.logger.Warn("catch-up dropped a missing-key sighting that no confirming read answered within the drop window", "session", sid, "transfer_id", sg.move.transferID, "place", sg.move.place)
			s.hooks.keySightingSettled(sid, keyDropped)
			return
		}
		due, wake := sg.due, sg.wake
		s.keys.mu.Unlock()
		if due.After(now) {
			timer := time.NewTimer(due.Sub(now))
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-wake:
				timer.Stop()
			case <-timer.C:
			}
			continue
		}
		read := s.readKeySighting(ctx, sid, sg.move)
		if ctx.Err() != nil {
			return
		}
		outcome, next := s.settleKeySighting(sid, sg, read)
		switch outcome {
		case keyReadFailed:
			s.logger.Warn("catch-up's confirming read of a missing-key sighting failed; it reads again", "session", sid, "transfer_id", sg.move.transferID, "error", read.err)
		case keyCleared:
			s.logger.Info("catch-up cleared a missing-key sighting: its confirming read found no mismatch or another newest move", "session", sid, "transfer_id", sg.move.transferID, "place", sg.move.place)
		case keyReplaced:
			s.logSighting(sid, sg.move, read.seen)
		case keyCounted:
			latchTransfer, latchPlace := "", uint64(0)
			if read.latch != nil {
				latchTransfer, latchPlace = read.latch.Transfer, read.latch.Place
			}
			s.logger.Error("catch-up confirmed a moved session's transfer key missing, naming another transfer or standing at another place than its newest move from legacy to native",
				"session", sid, "transfer_id", sg.move.transferID, "place", sg.move.place,
				"key_held", read.seen.held, "key_transfer_id", read.seen.transferID, "key_state", string(read.seen.state), "key_place", read.seen.place,
				"latch_held", read.latch != nil, "latch_transfer_id", latchTransfer, "latch_place", latchPlace, "holding_latch", read.holding)
		}
		s.hooks.keySightingSettled(sid, outcome)
		if !next {
			return
		}
	}
}

type keyReading struct {
	err      error
	sameMove bool
	mismatch bool
	holding  bool
	seen     keySeen
	latch    *listenerwire.CatchupSlotLatch
}

func (s *Service) readKeySighting(ctx context.Context, sid string, move profileGate) keyReading {
	ctx, cancel := context.WithTimeout(ctx, requestWait)
	defer cancel()
	reading, err := s.history.ReadProfile(ctx, sid)
	if err == nil {
		err = reading.check()
	}
	if err != nil {
		return keyReading{err: fmt.Errorf("read the session's verified transition history: %w", err)}
	}
	newest := reading.NewestMove
	if newest == nil {
		return keyReading{}
	}
	transferID, _ := native.ParseTransitionReason(newest.Reason)
	if transferID != move.transferID || newest.Place != move.place {
		return keyReading{}
	}
	s.mu.Lock()
	store := s.store
	s.mu.Unlock()
	if store == nil {
		return keyReading{err: errors.New("the replica holds no storage connection")}
	}
	slots, _, err := s.readSlots(ctx, store, sid)
	if err != nil {
		return keyReading{err: err}
	}
	key, held, err := s.transferKey(ctx, store, sid)
	if err != nil {
		return keyReading{err: err}
	}
	verdict, err := s.judgeKey(ctx, store, sid, move, key, held, slots.Latch)
	if err != nil {
		return keyReading{err: err}
	}
	return keyReading{
		sameMove: true,
		mismatch: verdict.mismatch(),
		holding:  verdict == keyHeldBackAtOtherPlace,
		seen:     keySeenOf(key, held, latchHolds(slots.Latch, move.place)),
		latch:    slots.Latch,
	}
}

func (s *Service) settleKeySighting(sid string, sg *keySighting, read keyReading) (keyOutcome, bool) {
	now := time.Now()
	s.keys.mu.Lock()
	defer s.keys.mu.Unlock()
	switch {
	case read.err != nil:
		sg.due = now.Add(s.keyWindow)
		if drop := sg.at.Add(s.keyDrop); sg.droppable() && drop.Before(sg.due) {
			sg.due = drop
		}
		return keyReadFailed, true
	case !read.sameMove || !read.mismatch:
		delete(s.keys.held, sid)
		return keyCleared, false
	case read.seen != sg.seen:
		s.keys.held[sid] = &keySighting{move: sg.move, seen: read.seen, at: now, due: now.Add(s.keyWindow), replaces: !sg.droppable(), share: sg.share, wake: sg.wake}
		return keyReplaced, true
	case sg.counted:
		sg.due = now.Add(s.keyDrop)
		return keyKept, true
	}
	sg.counted, sg.share, sg.due = true, 1, now.Add(s.keyDrop)
	s.transferKeyMissing.Inc()
	if read.holding {
		sg.share = 0
		s.transferKeyLatchPlace.Inc()
	}
	return keyCounted, true
}
