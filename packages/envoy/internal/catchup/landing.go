package catchup

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/softlimit"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	// landingPoll is how long a landing wait sleeps between two reads at the stream's leader: no
	// event tells a reader that the source stored a record.
	landingPoll = 20 * time.Millisecond
	// landingGrace is how long a landing wait reads the head subject alone before it syncs, since
	// the source stores a value a moment after its write, and a sync costs an ordinary write.
	landingGrace = 200 * time.Millisecond
	// fallbackSkipWindow is how long after h.sync was last stored, with S added, a
	// collection pass's fallback puts no sync of its own and waits for that one: an hour, never the
	// pass interval, so across every replica the collector stores at most one fallback sync in each
	// hour, whatever the replica count and the pass interval.
	fallbackSkipWindow = time.Hour
)

// landingPath is the path that waits for a landing, the label path of the landing waits' counter:
// a change's step 2, the tail check, an owner's retirement or the collection pass.
type landingPath string

const (
	landingStep2      landingPath = "step2"
	landingTailCheck  landingPath = "tail_check"
	landingRetirement landingPath = "retirement"
	landingCollector  landingPath = "collector"
)

// landingPaths are the four paths, whose series the service declares at its start.
var landingPaths = []landingPath{landingStep2, landingTailCheck, landingRetirement, landingCollector}

// errLandingWait is a landing wait that passed landing_wait: the caller answers unavailable with
// the one-second retry, and a commit already written stays committed for its retry to find.
var errLandingWait = errors.New("a head value's record did not land within landing_wait")

// errHeadMoved is a write of a head key refused because another write came first: the caller reads
// the key again.
var errHeadMoved = errors.New("another write of the head key came first")

// errNoRegistrationInForce is a confirmation or a witness record asked of a head that carries lost or
// is a retirement. No reader writes either there: that head's registration is reported to its host
// before an acknowledged registration replaces it, and only that commit clears lost.
var errNoRegistrationInForce = errors.New("the head holds no registration in force to confirm or witness")

// landing is where a head value's record landed: its sequence in ENVOY_NOTIFICATIONS, 0 for a value
// a sync proved landed whose record the read found none of, which names no position and proves
// nothing about the record, since "no message" proves no absence; or stale, a later value of the
// key has landed, so the caller reads the key again. origin is the bucket stream's identity the wait
// read, which a change committed on that value names as its identity's origin; a key with no
// message reads none.
type landing struct {
	seq    uint64
	last   uint64
	anchor landingAnchor
	stale  bool
	origin string
}

// awaitLanding waits until h's value has landed in ENVOY_NOTIFICATIONS, at most landing_wait, and
// counts the wait under path. It reads the head subject's newest record at the stream's leader
// until that names h's revision, a later one (stale) or, past landingGrace, syncs: once the sync
// record has landed every write before it has, so h has landed wherever its record is. A value
// that has nothing to land, a key with no message, has landed. Each decision stands only once both
// streams' recovery state, read again after the record read, gives the epochs it was read under
// (unchangedEpoch).
func (s *Service) awaitLanding(ctx context.Context, conn *bus.Client, h head, path landingPath) (landing, error) {
	return s.landingWait(ctx, conn, h, path, s.currentHeadEpoch)
}

// awaitLandingIn is awaitLanding under epoch, the bucket's source as its caller read it with both
// streams' state, so a classification reads that state once for all its reads of the head subject.
func (s *Service) awaitLandingIn(ctx context.Context, conn *bus.Client, h head, epoch headEpoch, path landingPath) (landing, error) {
	return s.landingWait(ctx, conn, h, path, func(context.Context, *bus.Client) (headEpoch, error) { return epoch, nil })
}

// landingWait is awaitLanding under the epoch epochOf reads within the wait.
func (s *Service) landingWait(ctx context.Context, conn *bus.Client, h head, path landingPath, epochOf func(context.Context, *bus.Client) (headEpoch, error)) (landing, error) {
	if h.revision == 0 || h.marker {
		return landing{}, nil
	}
	subject, err := native.ContextSubject(h.sid, h.cid)
	if err != nil {
		return landing{}, err
	}
	records := s.records
	started := time.Now()
	defer func() {
		records.landingWaits.Inc([2]string{"path", string(path)})
		records.landingSeconds.Observe(time.Since(started).Seconds())
	}()
	wait, cancel := context.WithTimeout(ctx, s.settings.LandingWait)
	defer cancel()
	epoch, err := epochOf(wait, conn)
	if err != nil {
		return landing{}, s.landingEnded(ctx, wait, err)
	}
	var synced uint64
	for {
		s.hooks.landingReads(wait, subject, h.revision)
		last, held, err := s.lastRecord(wait, conn, subject, epoch.apiPrefix)
		if err != nil {
			return landing{}, s.landingEnded(ctx, wait, err)
		}
		current := held && epoch.current(last)
		switch {
		case current && !last.marker && last.revision == h.revision:
			return s.unchangedEpoch(ctx, wait, conn, epoch, landing{seq: last.seq, last: last.seq, anchor: landingAnchor{identity: epoch.notifications, seq: last.seq}, origin: epoch.origin})
		case current && last.revision > h.revision:
			return s.unchangedEpoch(ctx, wait, conn, epoch, landing{last: last.seq, anchor: landingAnchor{identity: epoch.notifications, seq: last.seq}, stale: true})
		case epoch.restoredValue(h, last, held):
			return s.unchangedEpoch(ctx, wait, conn, epoch, landing{last: last.seq, origin: epoch.origin})
		}
		if synced != 0 {
			anchor, err := s.syncLanded(wait, conn, epoch, synced)
			if err != nil {
				return landing{}, s.landingEnded(ctx, wait, err)
			}
			if anchor.seq != 0 {
				landed, err := s.landedAfterSync(wait, conn, epoch, subject, h)
				if err != nil {
					return landing{}, err
				}
				landed.anchor = anchor
				return s.unchangedEpoch(ctx, wait, conn, epoch, landed)
			}
		} else if time.Since(started) >= landingGrace {
			if synced, err = s.sync(wait, conn); err != nil {
				return landing{}, s.landingEnded(ctx, wait, err)
			}
			continue
		}
		select {
		case <-time.After(landingPoll):
		case <-wait.Done():
			return landing{}, s.landingEnded(ctx, wait, wait.Err())
		}
	}
}

// landingEnded is the error a landing wait that failed with err ends with: errLandingWait once
// landing_wait has passed while ctx lasts, else err.
func (s *Service) landingEnded(ctx, wait context.Context, err error) error {
	if ctx.Err() == nil && wait.Err() != nil {
		return fmt.Errorf("%w (%s): %w", errLandingWait, s.settings.LandingWait, err)
	}
	return err
}

// landedAfterSync decides h's landing once a sync after it has landed: at the head subject's newest
// record when that names h's revision, stale when it names a later one. Any other answer, "no
// message" among them, is a landing of no position (seq 0), which proves only that h landed, by the
// sync: it proves no position and no absence, and every consumer proves its own from reads of its
// own (confirm resolves, a change's search reads the record index, and an evidence scan ends only
// at the subject index, headRecords.proveEnd).
func (s *Service) landedAfterSync(ctx context.Context, conn *bus.Client, epoch headEpoch, subject string, h head) (landing, error) {
	last, held, err := s.lastRecord(ctx, conn, subject, epoch.apiPrefix)
	if err != nil {
		return landing{}, err
	}
	held = held && epoch.current(last)
	switch {
	case held && !last.marker && last.revision == h.revision:
		return landing{seq: last.seq, last: last.seq, origin: epoch.origin}, nil
	case held && last.revision > h.revision:
		return landing{last: last.seq, stale: true}, nil
	}
	return landing{last: last.seq, origin: epoch.origin}, nil
}

// sync puts a nonce to h.sync, an ordinary write, and answers the revision it stored. A put whose
// acknowledgement does not come within recordAttemptWait is put again under a new nonce: any sync
// that lands after a write proves that write landed.
func (s *Service) sync(ctx context.Context, conn *bus.Client) (uint64, error) {
	for {
		body, err := listenerwire.EncodeCatchup(listenerwire.CatchupContextSync{Nonce: id.New()})
		if err != nil {
			return 0, err
		}
		status, err := conn.StreamStatus(ctx, contextRecordsStream, "")
		if err != nil {
			return 0, err
		}
		last := status.LastSequence
		write, err := s.admit(ctx, softlimit.Ordinary, syncCharge(last+1, body))
		if err != nil {
			return 0, err
		}
		attempt, cancel := context.WithTimeout(ctx, recordAttemptWait)
		revision, err := conn.PutKey(attempt, native.ContextRecordsBucket, native.ContextSyncKey, body)
		cancel()
		s.settleOrdinary(write, err, ordinaryWrite{key: native.ContextSyncKey, after: last, body: body, conn: conn}, revision)
		if errors.Is(err, bus.ErrUnacknowledged) && ctx.Err() == nil {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("write the sync record: %w", err)
		}
		return revision, nil
	}
}

// syncLanded reports whether the newest sync record ENVOY_NOTIFICATIONS holds names revision or a
// later one.
func (s *Service) syncLanded(ctx context.Context, conn *bus.Client, epoch headEpoch, revision uint64) (landingAnchor, error) {
	msg, err := conn.LastBySubject(ctx, bus.Stream, native.ContextSyncSubject)
	if errors.Is(err, bus.ErrNoMessage) {
		return landingAnchor{}, nil
	}
	if err != nil {
		return landingAnchor{}, err
	}
	if op := headerValue(msg.Header, kvOperationHeader); op == kvDeleted || op == kvPurged {
		return landingAnchor{}, nil
	}
	sourced, hash, valid := sourceOrigin(msg.Header, epoch.apiPrefix)
	if !valid || sourced < revision || !epoch.current(headRecord{epoch: hash}) {
		return landingAnchor{}, nil
	}
	if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextSync](msg.Data); err != nil {
		return landingAnchor{}, err
	}
	if _, err := s.unchangedEpoch(ctx, ctx, conn, epoch, landing{}); err != nil {
		return landingAnchor{}, err
	}
	return landingAnchor{identity: epoch.notifications, seq: msg.Sequence}, nil
}

// fallbackSync is a collection pass's one fallback sync, on conn, the pass's attempt for it: at most
// one sync, two puts and one wait. It reads h.sync at the leader; when the key was stored less than
// fallbackSkipWindow plus S before the service's clock, it puts nothing and waits for that revision,
// since that sync proves every head written before it. Otherwise it puts a sync conditional on the
// revision it read, a settling write from the reserve, sent once more on the same condition when
// its answer does not come; a refused put means another sync came first, so it reads h.sync again
// and waits for that one. The wait is syncLanded's, at most landing_wait, and landed is false once
// that passed.
func (s *Service) fallbackSync(ctx context.Context, conn *bus.Client) (landed bool, err error) {
	revision, at, err := s.syncKey(ctx, conn)
	if err != nil {
		return false, err
	}
	if revision == 0 || s.now().Sub(at) >= fallbackSkipWindow+s.clockSkew {
		if revision, err = s.putFallbackSync(ctx, conn, revision); err != nil {
			return false, err
		}
	}
	epoch, err := s.currentHeadEpoch(ctx, conn)
	if err != nil {
		return false, err
	}
	return s.awaitLanded(ctx, func(wait context.Context) (bool, error) {
		anchor, err := s.syncLanded(wait, conn, epoch, revision)
		return anchor.seq != 0, err
	})
}

// syncKey is h.sync's last revision and stored time, read at the leader of the bucket's stream: 0
// while the key holds no message or a delete marker, which holds no sync.
func (s *Service) syncKey(ctx context.Context, conn *bus.Client) (uint64, time.Time, error) {
	msg, err := conn.LastBySubject(ctx, contextRecordsStream, native.ContextSyncKeySubject)
	if errors.Is(err, bus.ErrNoMessage) {
		return 0, time.Time{}, nil
	}
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("read the key %s: %w", native.ContextSyncKey, err)
	}
	if markerMessage(msg) {
		return 0, time.Time{}, nil
	}
	return msg.Sequence, msg.Time, nil
}

// putFallbackSync puts a nonce to h.sync conditional on its revision revision, as a settling write,
// and answers the revision a wait proves the pass's heads by: the put's own, or, where the put was
// refused or neither of its two sends was answered, h.sync's revision read again. At revision 0 the
// put goes through the guard (createIfAbsent), at 0 or at a delete marker's revision: a sync the
// guard finds is the one waited for, and a record the leader cannot read, or a put the guard leaves
// unknown, is an error, which leaves the pass's unproved contexts to the next pass.
func (s *Service) putFallbackSync(ctx context.Context, conn *bus.Client, revision uint64) (uint64, error) {
	body, err := listenerwire.EncodeCatchup(listenerwire.CatchupContextSync{Nonce: id.New()})
	if err != nil {
		return 0, err
	}
	put := func(ctx context.Context, expected uint64) (uint64, error) {
		s.hooks.bucketWrites(ctx, native.ContextSyncKeySubject)
		attempt, cancel := context.WithTimeout(ctx, recordAttemptWait)
		defer cancel()
		return conn.UpdateKey(attempt, native.ContextRecordsBucket, native.ContextSyncKey, body, expected)
	}
	for sent := 1; ; sent++ {
		if _, err := s.admit(ctx, softlimit.Settling, syncCharge(uint64(native.JSONSequenceMax), body)); err != nil {
			return 0, err
		}
		var stored uint64
		if revision == 0 {
			stored, err = s.createIfAbsent(ctx, conn, contextRecordsStream, native.ContextSyncKeySubject, kindFallbackSync, put)
		} else {
			stored, err = put(ctx, revision)
		}
		var found *bus.SubjectExistsError
		switch {
		case err == nil:
			return stored, nil
		case errors.As(err, &found):
			return found.Seq, nil
		case errors.Is(err, bus.ErrUnacknowledged) && sent < 2 && ctx.Err() == nil:
			continue
		case errors.Is(err, bus.ErrCreateUnknown):
		case errors.Is(err, bus.ErrWrongLastSequence), errors.Is(err, bus.ErrUnacknowledged) && ctx.Err() == nil:
			current, _, err := s.syncKey(ctx, conn)
			return current, err
		}
		return 0, fmt.Errorf("write the fallback sync at %d: %w", revision, err)
	}
}

// awaitLanded is one landing wait of a collection pass: it asks landed every landingPoll until it
// answers true, at most landing_wait, and counts the wait under the collector's path. done is false
// once landing_wait passed while ctx lasts.
func (s *Service) awaitLanded(ctx context.Context, landed func(context.Context) (bool, error)) (done bool, err error) {
	records := s.records
	started := time.Now()
	defer func() {
		records.landingWaits.Inc([2]string{"path", string(landingCollector)})
		records.landingSeconds.Observe(time.Since(started).Seconds())
	}()
	wait, cancel := context.WithTimeout(ctx, s.settings.LandingWait)
	defer cancel()
	for {
		done, err := landed(wait)
		if err != nil {
			if ctx.Err() == nil && wait.Err() != nil {
				return false, nil
			}
			return false, err
		}
		if done {
			return true, nil
		}
		select {
		case <-time.After(landingPoll):
		case <-wait.Done():
			return false, ctx.Err()
		}
	}
}

// confirm writes the confirmation of h's unconfirmed registration, for a reader that did not
// classify: at h's own landing where h is the registration's own record (contextstate.OwnRecord)
// and that landing names a position, under the identity that first stored that sequence, with that
// pair as its witness; else at the pair the resolver gives the registration (resolve), its witness too
// unless the expiry fallback gave it. A landing that names no position proves nothing about the
// registration's own record, so the fallback's position comes only from the resolver's sixth row,
// and a registration the resolver gives no pair is not confirmed. A head that carries lost or is a
// retirement is errNoRegistrationInForce, with nothing read or written.
func (s *Service) confirm(ctx context.Context, conn *bus.Client, h head, landed landing) (head, error) {
	if !h.registered() {
		return head{}, errNoRegistrationInForce
	}
	if landed.seq == 0 || !contextstate.OwnRecord(h.value, h.revision) {
		resolution, err := s.resolve(ctx, conn, h, h.value.Registration, h.value.Registration.Identity)
		if err != nil {
			return head{}, err
		}
		if resolution.Outcome != listenerwire.CatchupResolutionPair {
			return head{}, fmt.Errorf("the registration %s of %s.%s resolves %s, with no pair to confirm: %s", h.value.Registration.ID, h.sid, h.cid, resolution.Outcome, resolution.Cause)
		}
		return s.confirmAt(ctx, conn, h, *resolution.Pair, !resolution.Fallback())
	}
	status, err := conn.StreamStatus(ctx, bus.Stream, "")
	if err != nil {
		return head{}, fmt.Errorf("read the state of %s: %w", bus.Stream, err)
	}
	chain, err := listenerwire.DecodeRecoveryChain(bus.Stream, status.ID, status.Metadata)
	if err != nil {
		return head{}, fmt.Errorf("read the recovery records of %s: %w", bus.Stream, err)
	}
	stream, err := native.RegistrationStream(chain.FirstStored(status.ID, landed.seq))
	if err != nil {
		return head{}, fmt.Errorf("the registration_stream of %s's identity: %w", bus.Stream, err)
	}
	return s.confirmAt(ctx, conn, h, native.ContextRetirementPair{Seq: landed.seq, Stream: stream}, true)
}

// confirmAt writes the confirmation of h's unconfirmed registration at pair, conditional on h's
// revision, a settling write: pair is its birth pair, and its witness too where witness, a pair of
// the registration's own record; the expiry fallback's confirmation writes none. A write that came
// first is errHeadMoved, and the reader reads the head again. A head that carries lost or is a
// retirement is errNoRegistrationInForce, with no write.
func (s *Service) confirmAt(ctx context.Context, conn *bus.Client, h head, pair native.ContextRetirementPair, witness bool) (head, error) {
	if !h.registered() {
		return head{}, errNoRegistrationInForce
	}
	value := h.kept()
	value.Registration.ContextRetirementPair = &pair
	if witness {
		value.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: value.Registration.Identity, ContextRetirementPair: pair}
	}
	revision, err := s.writeHead(ctx, conn, h, value, softlimit.Settling, nil, 0)
	if err != nil {
		return head{}, err
	}
	h.revision, h.value, h.body = revision, &value, nil
	return h, nil
}

// writeWitness writes pair as the witness of the registration h holds in force: h's value again,
// conditional on h's revision, with nothing else changed but each null revision written as the
// revision it names; a settling write from the reserve. A refused write is errHeadMoved, and the
// reader reads the head again and resolves again. A head that carries lost or is a retirement is
// errNoRegistrationInForce, with no write.
func (s *Service) writeWitness(ctx context.Context, conn *bus.Client, h head, pair native.ContextRetirementPair) (head, error) {
	if !h.registered() {
		return head{}, errNoRegistrationInForce
	}
	value := h.kept()
	value.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: value.Registration.Identity, ContextRetirementPair: pair}
	revision, err := s.writeHead(ctx, conn, h, value, softlimit.Settling, nil, 0)
	if err != nil {
		return head{}, err
	}
	h.revision, h.value, h.body = revision, &value, nil
	return h, nil
}

// writeHead writes value to h's key, conditional on h's revision, admitted as class at the record's
// stored size and reserve more: one of the bus's key updates, or the registration's append that is
// also conditional on the bucket stream's last sequence, where streamLast is not nil. Only that
// append knows the revision it lands at; any other write is charged at the largest revision a key
// can take, so its charge is never below its record's. A write that came first is errHeadMoved; a
// write whose answer does not come within recordAttemptWait is bus.ErrUnacknowledged, which the
// caller resolves by reading the key again, finding its change where it landed.
func (s *Service) writeHead(ctx context.Context, conn *bus.Client, h head, value listenerwire.CatchupContextHead, class softlimit.Class, streamLast *uint64, reserve uint64) (uint64, error) {
	body, err := listenerwire.EncodeCatchup(value)
	if err != nil {
		return 0, fmt.Errorf("encode the head of %s.%s: %w", h.sid, h.cid, err)
	}
	key, err := native.ContextHeadKey(h.sid, h.cid)
	if err != nil {
		return 0, err
	}
	revision := uint64(native.JSONSequenceMax)
	if streamLast != nil {
		revision = *streamLast + 1
	}
	charge, err := headCharge(h.sid, h.cid, revision, body)
	if err != nil {
		return 0, err
	}
	write, err := s.admit(ctx, class, charge+reserve)
	if err != nil {
		return 0, err
	}
	s.hooks.bucketWrites(ctx, keyPrefix()+key)
	attempt, cancel := context.WithTimeout(ctx, recordAttemptWait)
	defer cancel()
	if streamLast != nil {
		revision, err = conn.UpdateKeyAtStreamSequence(attempt, native.ContextRecordsBucket, key, body, h.revision, *streamLast)
	} else {
		revision, err = conn.UpdateKey(attempt, native.ContextRecordsBucket, key, body, h.revision)
	}
	if class == softlimit.Ordinary {
		s.settleOrdinary(write, err, ordinaryWrite{key: key, after: h.revision, conditional: true, body: body}, revision)
	}
	if errors.Is(err, bus.ErrWrongLastSequence) {
		return 0, errHeadMoved
	}
	if err != nil {
		return 0, fmt.Errorf("write the head of %s.%s at %d: %w", h.sid, h.cid, h.revision, err)
	}
	return revision, nil
}
