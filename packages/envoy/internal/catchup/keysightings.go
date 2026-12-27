package catchup

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// TransferKeyMissingSeries counts each missing-key sighting that a confirming read confirmed, once.
// A registration of a moved session whose transfer key is missing, names another transfer than the
// session's newest move from legacy to native or another session, or stands at another place than
// that move where the registration would activate the transfer or write its latch back, or is
// activated at another place under a latch at or above the move's place, records a sighting in the
// replica's memory, one per session, and counts nothing: the newest move's transfer id and place as
// it read them, what the key held, the session it names among it, and whether the latch in the slot
// record stood at or above the move's place, and logs the first three at warning level. A confirming
// read, 25 seconds or more after the sighting, reads the session's newest move from its verified
// transition history as it then stands, its transfer key and the latch in its slot record, the key
// and the latch each at its stream's leader, and counts the sighting, with an error log that names
// the latch it read, only where that newest move is the one the sighting recorded, and the key holds
// what the sighting recorded, still mismatches, and the latch still stands, or still does not, as it
// did. It clears the sighting where the key no longer mismatches or the newest move is another, and
// records another mismatch against the same move as a new first sighting in its place. A registration
// that finds a mismatch while the read is under way may have read the key after it, so where the read
// clears the sighting, that mismatch is the session's new first sighting, from the time the
// registration found it. A key whose newest write is a delete or purge marker, or whose subject the
// leader's index does not list, is absent; a listed subject whose last message the leader cannot read
// is a failed read, tried again 25 seconds later. An uncounted sighting that is no counted sighting's
// replacement, with no confirming read that answered within 10 minutes, is dropped, also where a read
// begun within them answers after them. One loop of each replica makes its confirming reads, one at a
// time. An `open` key at another place than the move's, under no latch at or above the move's place,
// mismatches only where it would activate, that is, where it names the source stream of
// ENVOY_NOTIFICATIONS' identity now; the replica reads that identity at most once a confirming window,
// and every such confirming read of that window takes its answer, or fails with it where it failed.
// The counter is exported at 0 from the process's start, for the history; no rule reads it.
const TransferKeyMissingSeries = "envoy_catchup_transfer_key_missing_total"

// TransferKeyMissingHeldSeries is a replica's gauge of the sum of the sessions' shares, exported at 0
// from the process's start; EnvoyCatchupTransferKeyMissing fires while it is above 0 on any replica.
// A counted sighting is of the holding-latch case where its confirming read found the key activated,
// naming the newest move's transfer and the session, at another place than the move's, under a latch
// at or above the move's place, and of a refused case otherwise. A sighting that replaces a counted
// sighting, or replaces that counted sighting's uncounted replacement, is that counted sighting's
// replacement, held like it and never dropped. A session's share is 1 where the replica holds, for
// it, a counted sighting of a refused case or that counted sighting's uncounted replacement, and 0
// otherwise; a replacement that counts takes the share its own case gives. A counted sighting stays
// held and counts nothing more: a registration that reads another newest move, one refused since its
// session is back on legacy among them, or whose read of the key differs from it, has a confirming
// read 25 seconds later, also where it came while another read of the sighting was under way, and it
// is read again once every 10 minutes, so it can end with no registration. A restart holds no
// sighting.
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
	mu        sync.Mutex
	held      map[string]*keySighting
	wake      chan struct{}
	source    string
	sourceErr error
	sourceAt  time.Time
}

type keySighting struct {
	move     profileGate
	seen     keySeen
	at       time.Time
	due      time.Time
	counted  bool
	replaces bool
	share    int64
	reading  bool
	during   *keySighting
}

type keySeen struct {
	held       bool
	transferID string
	sessionID  string
	state      native.TransferState
	place      uint64
	latched    bool
}

func keySeenOf(key native.Transfer, held, latched bool) keySeen {
	seen := keySeen{latched: latched}
	if !held {
		return seen
	}
	seen.held, seen.transferID, seen.sessionID, seen.state = true, key.TransferID, key.SessionID, key.State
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

func (k *keySightings) readBy(sg *keySighting, at time.Time) {
	if !sg.due.IsZero() && !at.Before(sg.due) {
		return
	}
	sg.due = at
	select {
	case k.wake <- struct{}{}:
	default:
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
		if !mismatch || gate != held.move || seen != held.seen {
			s.keys.readBy(held, now.Add(s.keyWindow))
		}
		if mismatch && held.reading && held.during == nil {
			held.during = &keySighting{move: gate, seen: seen, at: now, due: now.Add(s.keyWindow)}
		}
		s.keys.mu.Unlock()
		return
	}
	if !mismatch {
		s.keys.mu.Unlock()
		return
	}
	sg := &keySighting{move: gate, seen: seen, at: now}
	s.keys.held[sid] = sg
	s.keys.readBy(sg, now.Add(s.keyWindow))
	s.keys.mu.Unlock()
	s.logSighting(sid, gate, seen)
}

func (s *Service) sightMove(sid string, gate profileGate) {
	s.keys.mu.Lock()
	defer s.keys.mu.Unlock()
	if held := s.keys.held[sid]; held != nil && gate != held.move {
		s.keys.readBy(held, time.Now().Add(s.keyWindow))
	}
}

func (s *Service) logSighting(sid string, move profileGate, seen keySeen) {
	s.logger.Warn("catch-up sighted a moved session's transfer key missing, naming another transfer or session or standing at another place than its newest move from legacy to native; a confirming read counts it only if it still stands",
		"session", sid, "transfer_id", move.transferID, "place", move.place,
		"key_held", seen.held, "key_transfer_id", seen.transferID, "key_session", seen.sessionID, "key_state", string(seen.state), "key_place", seen.place)
}

func (s *Service) startKeySightings(ctx context.Context) {
	sightCtx, stop := serviceboot.FromStop(context.WithoutCancel(ctx), s.stop)
	if !s.goTracked(func() {
		defer stop()
		s.followKeySightings(sightCtx)
	}) {
		stop()
	}
}

func (s *Service) followKeySightings(ctx context.Context) {
	for {
		now := time.Now()
		sid, sg, dropped, next := s.takeKeySighting(now)
		switch {
		case sg == nil:
			if !s.awaitKeySightings(ctx, next) {
				return
			}
		case dropped:
			s.reportKeySighting(sid, sg, keyDropped, keyReading{}, nil, now)
		default:
			read := s.readKeySighting(ctx, sid, sg)
			if ctx.Err() != nil {
				return
			}
			settled := time.Now()
			outcome, successor := s.settleKeySighting(sid, sg, read, settled)
			s.reportKeySighting(sid, sg, outcome, read, successor, settled)
		}
	}
}

func (s *Service) takeKeySighting(now time.Time) (string, *keySighting, bool, time.Time) {
	s.keys.mu.Lock()
	defer s.keys.mu.Unlock()
	var sid string
	var sg *keySighting
	var at, next time.Time
	for id, held := range s.keys.held {
		when := held.due
		if drop := held.at.Add(s.keyDrop); held.droppable() && drop.Before(when) {
			when = drop
		}
		if when.After(now) {
			if next.IsZero() || when.Before(next) {
				next = when
			}
			continue
		}
		if sg == nil || when.Before(at) {
			sid, sg, at = id, held, when
		}
	}
	switch {
	case sg == nil:
		return "", nil, false, next
	case sg.droppable() && !now.Before(sg.at.Add(s.keyDrop)):
		delete(s.keys.held, sid)
		return sid, sg, true, time.Time{}
	}
	sg.due, sg.reading = time.Time{}, true
	return sid, sg, false, time.Time{}
}

func (s *Service) awaitKeySightings(ctx context.Context, next time.Time) bool {
	var due <-chan time.Time
	if !next.IsZero() {
		timer := time.NewTimer(time.Until(next))
		defer timer.Stop()
		due = timer.C
	}
	select {
	case <-ctx.Done():
		return false
	case <-s.keys.wake:
	case <-due:
	}
	return true
}

func (s *Service) reportKeySighting(sid string, sg *keySighting, outcome keyOutcome, read keyReading, successor *keySighting, at time.Time) {
	switch outcome {
	case keyDropped:
		s.logger.Warn("catch-up dropped a missing-key sighting that no confirming read answered within the drop window", "session", sid, "transfer_id", sg.move.transferID, "place", sg.move.place)
	case keyReadFailed:
		s.logger.Warn("catch-up's confirming read of a missing-key sighting failed; it reads again", "session", sid, "transfer_id", sg.move.transferID, "error", read.err)
	case keyCleared:
		s.logger.Info("catch-up cleared a missing-key sighting: its confirming read found no mismatch or another newest move", "session", sid, "transfer_id", sg.move.transferID, "place", sg.move.place)
	case keyCounted:
		latchTransfer, latchPlace := "", uint64(0)
		if read.latch != nil {
			latchTransfer, latchPlace = read.latch.Transfer, read.latch.Place
		}
		s.logger.Error("catch-up confirmed a moved session's transfer key missing, naming another transfer or session or standing at another place than its newest move from legacy to native",
			"session", sid, "transfer_id", sg.move.transferID, "place", sg.move.place,
			"key_held", read.seen.held, "key_transfer_id", read.seen.transferID, "key_session", read.seen.sessionID, "key_state", string(read.seen.state), "key_place", read.seen.place,
			"latch_held", read.latch != nil, "latch_transfer_id", latchTransfer, "latch_place", latchPlace, "holding_latch", read.holding)
	}
	if successor != nil {
		s.logSighting(sid, successor.move, successor.seen)
	}
	s.hooks.keySightingSettled(sid, outcome, at)
}

type keyReading struct {
	err      error
	sameMove bool
	mismatch bool
	holding  bool
	seen     keySeen
	latch    *listenerwire.CatchupSlotLatch
}

func (s *Service) readKeySighting(ctx context.Context, sid string, sg *keySighting) keyReading {
	deadline := time.Now().Add(requestWait)
	if drop := sg.at.Add(s.keyDrop); sg.droppable() && drop.Before(deadline) {
		deadline = drop
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	reading, err := s.verifiedReading(ctx, sid)
	if err != nil {
		return keyReading{err: fmt.Errorf("read the session's verified transition history: %w", err)}
	}
	if reading.moveGate() != sg.move {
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
	verdict := judgeKey(sid, sg.move, key, held, slots.Latch)
	if key.State == native.TransferOpen && verdict == keyAtOtherPlace {
		identity, err := s.sightingSource(ctx, store)
		if err != nil {
			return keyReading{err: err}
		}
		if verdict, err = judgeOpenSource(key, identity, verdict); err != nil {
			return keyReading{err: err}
		}
	}
	return keyReading{
		sameMove: true,
		mismatch: verdict.mismatch(),
		holding:  verdict == keyHeldBackAtOtherPlace,
		seen:     keySeenOf(key, held, latchHolds(slots.Latch, sg.move.place)),
		latch:    slots.Latch,
	}
}

func (s *Service) sightingSource(ctx context.Context, conn *bus.Client) (string, error) {
	if now := time.Now(); s.keys.sourceAt.IsZero() || now.Sub(s.keys.sourceAt) >= s.keyWindow {
		s.keys.sourceAt = now
		s.keys.source, s.keys.sourceErr = s.notificationsIdentity(ctx, conn)
	}
	return s.keys.source, s.keys.sourceErr
}

func (s *Service) settleKeySighting(sid string, sg *keySighting, read keyReading, now time.Time) (keyOutcome, *keySighting) {
	s.keys.mu.Lock()
	defer s.keys.mu.Unlock()
	during := sg.during
	sg.reading, sg.during = false, nil
	readAfter := func(wait time.Duration) time.Time {
		if at := now.Add(wait); sg.due.IsZero() || at.Before(sg.due) {
			return at
		}
		return sg.due
	}
	switch {
	case sg.droppable() && !now.Before(sg.at.Add(s.keyDrop)):
		delete(s.keys.held, sid)
		return keyDropped, nil
	case read.err != nil:
		sg.due = readAfter(s.keyWindow)
		return keyReadFailed, nil
	case !read.sameMove || !read.mismatch:
		if during == nil {
			delete(s.keys.held, sid)
		} else {
			s.keys.held[sid] = during
		}
		return keyCleared, during
	case read.seen != sg.seen:
		replacement := &keySighting{move: sg.move, seen: read.seen, at: now, due: now.Add(s.keyWindow), replaces: !sg.droppable(), share: sg.share}
		s.keys.held[sid] = replacement
		return keyReplaced, replacement
	case sg.counted:
		sg.due = readAfter(s.keyDrop)
		return keyKept, nil
	}
	sg.counted, sg.share, sg.due = true, 1, readAfter(s.keyDrop)
	s.transferKeyMissing.Inc()
	if read.holding {
		sg.share = 0
		s.transferKeyLatchPlace.Inc()
	}
	return keyCounted, nil
}
