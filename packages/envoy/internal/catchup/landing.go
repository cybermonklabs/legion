package catchup

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/internal/id"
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
	landingFollows    landingPath = "follows"
)

var landingPaths = []landingPath{landingStep2, landingTailCheck, landingRetirement, landingCollector, landingFollows}

type writeClass int

const (
	writeOrdinary writeClass = iota
	writeSettling
	writeConfirmation
	writeWitnessRecord
	writeCollection
)

func (c writeClass) kind() writeKind {
	switch c {
	case writeSettling:
		return kindHeadRetirement
	case writeConfirmation:
		return kindHeadConfirmation
	case writeWitnessRecord:
		return kindHeadWitnessRecord
	case writeCollection:
		return kindHeadCollection
	}
	return kindHeadCommit
}

// fullBucket is err, the error of an ordinary write, as the unavailable refusal with the
// one-second retry where the full bucket refused the write, which then stored nothing, and err
// otherwise.
func (s *Service) fullBucket(err error) error {
	if !errors.Is(err, bus.ErrBucketFull) {
		return err
	}
	s.logger.Info("catch-up refuses an ordinary write of envoy_context_records that the full bucket refused", "error", err)
	return refusedWith(listenerwire.CatchupRefusalUnavailable)
}

func (s *Service) untilRoom(ctx context.Context, write func(context.Context) error) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := write(ctx)
		if !errors.Is(err, bus.ErrBucketFull) {
			return err
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (s *Service) beforeBucketSend(ctx context.Context, subject string, batch bool) error {
	if err := headWriteError(ctx); err != nil {
		return err
	}
	if s.hooks.bucketSending != nil {
		if err := s.hooks.bucketSending(ctx, subject, batch); err != nil {
			if ended := headWriteError(ctx); ended != nil {
				return ended
			}
			return err
		}
	}
	return headWriteError(ctx)
}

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

// errLandingUnproved is a tail check whose reads prove no landing of its head's value and whose
// wildcard read found no current-epoch record to wait on: the caller answers unavailable with the
// one-second retry at once, and the replica's shared sync (sharedSync) lets a later read prove it.
var errLandingUnproved = errors.New("no read proves the landing of the head's value")

// landedByReads is the tail check's landing of h's value under epoch, proved by reads and counted
// under path. A value at or below the bucket's restored_through has landed. Otherwise the last
// sourced revision (sourcedRevision) at or above h's revision proves that h landed, and the head
// subject's newest record gives h's own record where it names h's revision, or stale where it
// names a later one. While that revision is below h's, h's record may still land: it reads again
// until landing_wait passes, puts no sync and answers errLandingWait. When the wildcard holds no
// current-epoch record, no read proves h: the replica puts its shared sync and the tail check
// answers errLandingUnproved at once, without waiting for that sync. Each decision stands only once
// both streams' recovery state, read again after its reads, gives epoch (unchangedEpoch).
func (s *Service) landedByReads(ctx context.Context, conn *bus.Client, h head, epoch headEpoch, path landingPath) (landing, error) {
	if h.revision == 0 || h.marker {
		return landing{}, nil
	}
	subject, err := native.ContextSubject(h.sid, h.cid)
	if err != nil {
		return landing{}, err
	}
	started := time.Now()
	defer func() {
		s.landingWaits.Inc([2]string{"path", string(path)})
		s.landingSeconds.Observe(time.Since(started).Seconds())
	}()
	if epoch.restoredValue(h) {
		return s.unchangedEpoch(ctx, ctx, conn, epoch, landing{origin: epoch.origin})
	}
	wait, cancel := context.WithTimeout(ctx, s.settings.LandingWait)
	defer cancel()
	for {
		s.hooks.landingReads(wait, subject, h.revision)
		sourced, anchor, err := s.sourcedRevision(wait, conn, epoch)
		if err != nil {
			return landing{}, s.landingEnded(ctx, wait, err)
		}
		if anchor.seq == 0 {
			if _, err := s.sharedSync(ctx, conn); err != nil {
				return landing{}, err
			}
			return landing{}, errLandingUnproved
		}
		if sourced >= h.revision {
			landed, err := s.landedAfterSync(wait, conn, epoch, subject, h)
			if err != nil {
				return landing{}, s.landingEnded(ctx, wait, err)
			}
			landed.anchor = anchor
			return s.unchangedEpoch(ctx, wait, conn, epoch, landed)
		}
		select {
		case <-time.After(landingPoll):
		case <-wait.Done():
			return landing{}, s.landingEnded(ctx, wait, wait.Err())
		}
	}
}

// sourcedRevision is the last sourced revision under epoch: the revision that the newest record of
// notifications.envoy.context.> names, read at the leader of ENVOY_NOTIFICATIONS, where that record
// came through an epoch's consumer that epoch counts (headEpoch.lastSourced), with the record as
// its anchor; an anchor of sequence 0 where the wildcard holds no such record. A revision stands only
// once both streams' recovery state, read again after the wildcard read, gives epoch
// (unchangedEpoch).
func (s *Service) sourcedRevision(ctx context.Context, conn *bus.Client, epoch headEpoch) (uint64, landingAnchor, error) {
	revision, anchor, err := epoch.lastSourced(ctx, conn)
	if err != nil || anchor.seq == 0 {
		return 0, landingAnchor{}, err
	}
	if _, err := s.unchangedEpoch(ctx, ctx, conn, epoch, landing{}); err != nil {
		return 0, landingAnchor{}, err
	}
	return revision, anchor, nil
}

// sharedSync puts the replica's tail-check sync to h.sync, an ordinary write (sync), and answers
// put false, with no write, where this replica put one within the last landing_wait: a sync proves
// the landing of every head below its revision, so every tail check of the replica shares it. It
// never waits for the sync to land.
func (s *Service) sharedSync(ctx context.Context, conn *bus.Client) (put bool, err error) {
	s.sharedSyncMu.Lock()
	if !s.sharedSyncAt.IsZero() && time.Since(s.sharedSyncAt) < s.settings.LandingWait {
		s.sharedSyncMu.Unlock()
		return false, nil
	}
	s.sharedSyncAt = time.Now()
	s.sharedSyncMu.Unlock()
	if _, err := s.sync(ctx, conn); err != nil {
		return false, err
	}
	return true, nil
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
	started := time.Now()
	defer func() {
		s.landingWaits.Inc([2]string{"path", string(path)})
		s.landingSeconds.Observe(time.Since(started).Seconds())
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
		case epoch.restoredValue(h):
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

// landedAfterSync decides h's landing once a sourced record after it, a sync's or a later write's,
// has landed: at the head subject's newest record when that names h's revision, stale when it names
// a later one. Any other answer, "no message" among them, is a landing of no position (seq 0),
// which proves only that h landed: it proves no position and no absence, and every consumer proves
// its own from reads of its own (confirm resolves, a change's search reads the record index, and an
// evidence scan ends only at the subject index, headRecords.proveEnd).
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
// that lands after a write proves that write landed. A put the full bucket refuses is refused
// unavailable (fullBucket).
func (s *Service) sync(ctx context.Context, conn *bus.Client) (uint64, error) {
	for {
		body, err := listenerwire.EncodeCatchup(listenerwire.CatchupContextSync{Nonce: id.New()})
		if err != nil {
			return 0, err
		}
		attempt, cancel := context.WithTimeout(ctx, s.hooks.recordAttemptWait())
		revision, err := conn.PutKey(attempt, native.ContextRecordsBucket, native.ContextSyncKey, body)
		cancel()
		if errors.Is(err, bus.ErrUnacknowledged) && ctx.Err() == nil {
			continue
		}
		if err != nil {
			return 0, s.fullBucket(fmt.Errorf("write the sync record: %w", err))
		}
		return revision, nil
	}
}

// syncLanded reports whether the newest sync record ENVOY_NOTIFICATIONS holds names revision or a
// later one (readKey): none while the subject holds a marker or the leader's index lists none, so
// the wait goes on.
func (s *Service) syncLanded(ctx context.Context, conn *bus.Client, epoch headEpoch, revision uint64) (landingAnchor, error) {
	msg, read, err := s.readKey(ctx, conn, bus.Stream, native.ContextSyncSubject, ReadMissKey)
	if err != nil || read != keyFound {
		return landingAnchor{}, err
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
// window, the collector's skip window (fallbackSkipWindow), plus S before the service's clock, it
// puts nothing and waits for that revision, since that sync proves every head written before it.
// Otherwise it puts a sync conditional on the revision it read, a settling write, sent once more on
// the same condition when its answer does not come; a refused put means another sync came first, so
// it reads h.sync again and waits for that one. The wait is syncLanded's, at most landing_wait, and
// landed is false once that passed. Where restored names a restore of ENVOY_NOTIFICATIONS that no
// sync has landed since, a sync proves nothing until a copy of it lands in the epoch that restore
// began or a later one, so it puts within the window too where the sync it finds has a copy of an
// earlier epoch alone, and waits for one of those epochs.
func (s *Service) fallbackSync(ctx context.Context, conn *bus.Client, window time.Duration, restored restoredSync) (landed bool, err error) {
	revision, at, err := s.syncKey(ctx, conn)
	if err != nil {
		return false, err
	}
	put := revision == 0 || s.now().Sub(at) >= window+s.clockSkew
	if !put && restored.epoch != 0 {
		if put, err = s.syncCopiedBefore(ctx, conn, restored, revision); err != nil {
			return false, err
		}
	}
	if put {
		if revision, err = s.putFallbackSync(ctx, conn, revision); err != nil {
			return false, err
		}
	}
	epoch, err := s.currentHeadEpoch(ctx, conn)
	if err != nil {
		return false, err
	}
	waited := s.hooks.collectorWaits(ctx, 3, s.settings.LandingWait)
	landed, err = s.awaitLanded(ctx, func(wait context.Context) (bool, error) {
		if restored.epoch != 0 {
			return s.syncCopied(wait, conn, restored, func(copied uint64, hash string) bool {
				return copied >= revision && epoch.current(headRecord{epoch: hash})
			})
		}
		anchor, err := s.syncLanded(wait, conn, epoch, revision)
		return anchor.seq != 0, err
	})
	waited(!landed && err == nil)
	return landed, err
}

// syncKey is h.sync's last revision and stored time, read at the leader of the bucket's stream
// (readKey): 0 while the key holds a delete marker or the leader's index lists none, which holds no
// sync, so the fallback's put goes through the guard.
func (s *Service) syncKey(ctx context.Context, conn *bus.Client) (uint64, time.Time, error) {
	msg, read, err := s.readKey(ctx, conn, contextRecordsStream, native.ContextSyncKeySubject, ReadMissKey)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("read the key %s: %w", native.ContextSyncKey, err)
	}
	if read != keyFound {
		return 0, time.Time{}, nil
	}
	return msg.Sequence, msg.Time, nil
}

// putFallbackSync puts a nonce to h.sync conditional on its revision revision, as a settling write,
// and answers the revision a wait proves the pass's heads by: the put's own, or, where the put was
// refused or neither of its two sends was answered, h.sync's revision read again. At revision 0 the
// put goes through the guard (createIfAbsent), at 0 or at a delete marker's revision: a sync the
// guard finds is the one waited for, and a record the leader cannot read, or a refused put whose
// re-read finds the subject empty, which leaves the put unknown, is an error that stores nothing
// more in the pass and leaves the pass's unproved contexts to the next pass.
func (s *Service) putFallbackSync(ctx context.Context, conn *bus.Client, revision uint64) (uint64, error) {
	body, err := listenerwire.EncodeCatchup(listenerwire.CatchupContextSync{Nonce: id.New()})
	if err != nil {
		return 0, err
	}
	put := func(ctx context.Context, expected uint64) (uint64, error) {
		var stored uint64
		err := s.untilRoom(ctx, func(ctx context.Context) error {
			s.hooks.bucketWrites(ctx, native.ContextSyncKeySubject)
			if err := ctx.Err(); err != nil {
				return err
			}
			attempt, cancel := context.WithTimeout(ctx, s.hooks.recordAttemptWait())
			defer cancel()
			if err := s.hooks.conditional(attempt, writeKindAt(revision, kindFallbackSync, kindFallbackSyncAbove), native.ContextSyncKeySubject, expected); err != nil {
				return err
			}
			var err error
			stored, err = conn.UpdateKey(attempt, native.ContextRecordsBucket, native.ContextSyncKey, body, expected)
			return err
		})
		return stored, err
	}
	for sent := 1; ; sent++ {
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
			return 0, fmt.Errorf("write the fallback sync at %d: %w", revision, err)
		case errors.Is(err, bus.ErrWrongLastSequence), errors.Is(err, bus.ErrUnacknowledged) && ctx.Err() == nil:
			current, _, err := s.syncKey(ctx, conn)
			return current, err
		}
		return 0, fmt.Errorf("write the fallback sync at %d: %w", revision, err)
	}
}

// awaitLanded is one landing wait of a collection pass, counted under the collector's path
// (awaitLandedOn).
func (s *Service) awaitLanded(ctx context.Context, landed func(context.Context) (bool, error)) (done bool, err error) {
	return s.awaitLandedOn(ctx, landingCollector, landed)
}

// awaitLandedOn is one landing wait of path: it asks landed every landingPoll until it answers
// true, at most landing_wait, and counts the wait under path. done is false once landing_wait
// passed while ctx lasts.
func (s *Service) awaitLandedOn(ctx context.Context, path landingPath, landed func(context.Context) (bool, error)) (done bool, err error) {
	started := time.Now()
	defer func() {
		s.landingWaits.Inc([2]string{"path", string(path)})
		s.landingSeconds.Observe(time.Since(started).Seconds())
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
			if err := ctx.Err(); err != nil {
				return false, fmt.Errorf("the landing wait ended: %w", err)
			}
			return false, nil
		}
	}
}

// confirm writes the confirmation of h's unconfirmed registration, for a reader that did not
// classify: at h's own landing where h is the registration's own record (contextstate.OwnRecord)
// and that landing names a position, under the identity that first stored that sequence; else at
// the pair the resolver gives the registration (resolve), from its first four rows. A landing that
// names no position proves nothing about the registration's own record, and a registration the
// resolver gives no pair is not confirmed. A head that carries lost or is a retirement is
// errNoRegistrationInForce, with nothing read or written.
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
		return s.confirmAt(ctx, conn, h, *resolution.Pair)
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
	return s.confirmAt(ctx, conn, h, native.ContextRetirementPair{Seq: landed.seq, Stream: stream})
}

// confirmAt writes the confirmation of h's unconfirmed registration at pair, conditional on h's
// revision, a settling write: pair is its birth pair and its witness. A write that came first is
// errHeadMoved, and the reader reads the head again. A head that carries lost or is a retirement is
// errNoRegistrationInForce, with no write.
func (s *Service) confirmAt(ctx context.Context, conn *bus.Client, h head, pair native.ContextRetirementPair) (head, error) {
	return s.settleHead(ctx, conn, h, pair, true)
}

// writeWitness writes pair as the witness of the registration h holds in force: h's value again,
// conditional on h's revision, with nothing else changed but each null revision written as the
// revision it names; a settling write. A refused write is errHeadMoved, and the reader reads the
// head again and resolves again. A head that carries lost or is a retirement is
// errNoRegistrationInForce, with no write.
func (s *Service) writeWitness(ctx context.Context, conn *bus.Client, h head, pair native.ContextRetirementPair) (head, error) {
	return s.settleHead(ctx, conn, h, pair, false)
}

func (s *Service) settleHead(ctx context.Context, conn *bus.Client, h head, pair native.ContextRetirementPair, confirm bool) (head, error) {
	ctx, cancelWrite := headWriteContext(ctx)
	defer cancelWrite()
	first := true
	err := s.untilRoom(ctx, func(ctx context.Context) error {
		if !first {
			current, err := s.readHead(ctx, conn, h.sid, h.cid)
			if err != nil {
				return err
			}
			if current.revision != h.revision {
				return errHeadMoved
			}
			h = current
			if !h.registered() {
				return errNoRegistrationInForce
			}
			resolved, err := s.resolve(ctx, conn, h, h.value.Registration, h.value.Registration.Identity)
			if err != nil {
				return err
			}
			if resolved.Outcome != listenerwire.CatchupResolutionPair {
				return refusedWith(listenerwire.CatchupRefusalUnavailable)
			}
			pair = *resolved.Pair
		}
		first = false
		if !h.registered() {
			return errNoRegistrationInForce
		}
		value := h.kept()
		class := writeWitnessRecord
		if confirm {
			value.Registration.ContextRetirementPair = &pair
			class = writeConfirmation
		}
		value.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: value.Registration.Identity, ContextRetirementPair: pair}
		revision, err := s.writeHead(ctx, conn, h, value, class)
		if err == nil {
			h.revision, h.value, h.body = revision, &value, nil
		}
		return err
	})
	return h, err
}

// writeHead writes value to h's key, conditional on h's revision, as class, the value naming that
// revision as its expected_revision. A write that came first is errHeadMoved; a write whose answer
// does not come within recordAttemptWait is bus.ErrUnacknowledged, which the caller resolves by
// reading the key again, finding its change where it landed. An ordinary write the full bucket
// refuses is refused unavailable (fullBucket).
func (s *Service) writeHead(ctx context.Context, conn *bus.Client, h head, value listenerwire.CatchupContextHead, class writeClass) (uint64, error) {
	ctx, cancelWrite := headWriteContext(ctx)
	defer cancelWrite()
	value.ExpectedRevision = h.revision
	body, err := listenerwire.EncodeCatchup(value)
	if err != nil {
		return 0, fmt.Errorf("encode the head of %s.%s: %w", h.sid, h.cid, err)
	}
	key, err := native.ContextHeadKey(h.sid, h.cid)
	if err != nil {
		return 0, err
	}
	var revision uint64
	write := func(ctx context.Context) error {
		s.hooks.bucketWrites(ctx, keyPrefix()+key)
		if err := s.beforeBucketSend(ctx, keyPrefix()+key, false); err != nil {
			return err
		}
		attempt, cancel := context.WithTimeout(ctx, s.hooks.recordAttemptWait())
		defer cancel()
		if err := s.hooks.conditional(attempt, class.kind(), keyPrefix()+key, h.revision); err != nil {
			return err
		}
		var err error
		revision, err = conn.UpdateKey(attempt, native.ContextRecordsBucket, key, body, h.revision)
		return err
	}
	if class == writeSettling {
		err = s.untilRoom(ctx, write)
	} else {
		err = write(ctx)
	}
	if errors.Is(err, bus.ErrWrongLastSequence) || errors.Is(err, bus.ErrSubjectInFlight) {
		return 0, errHeadMoved
	}
	if err != nil {
		err = fmt.Errorf("write the head of %s.%s at %d: %w", h.sid, h.cid, h.revision, err)
		if class == writeOrdinary {
			return 0, s.fullBucket(err)
		}
		return 0, err
	}
	return revision, nil
}
