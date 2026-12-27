package catchup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// acknowledgementAge is how much older than step 2's read an acknowledges may be. An equal binding
// of a missing head can come back only after the head was registered, retired after 72 hours with
// no presence, collected more than 72 hours later and its delete marker expired 72 hours after
// that, so this refuses every stale acknowledgement and still lets a slow host's report finish.
const acknowledgementAge = 72 * time.Hour

// ClassKind is what a context's classification lets a request do with it.
type ClassKind uint8

const (
	ClassUnavailable ClassKind = iota
	ClassUnknown
	ClassRetired
	ClassRegistered
)

// ClassInput is what one classification read: Failed marks a read that failed or was partial, and
// Records reads the head subject for the rows the classification reaches.
type ClassInput struct {
	Failed   bool
	Creation *listenerwire.CatchupContextCreation
	Evidence contextstate.Evidence
	Records  contextstate.Records
}

// Class is a classification and the row that decided it. Pair is the resolved pair of a registered
// context, or the retirement record's pair of a retired one.
type Class struct {
	Kind       ClassKind
	Row        int
	Resolution contextstate.Resolution
	Pair       native.ContextRetirementPair
	Change     string
	Watermark  listenerwire.CatchupHeadWatermark
}

// Confirms reports whether the reader must write the confirmation or witness record before it
// answers, copies or acts.
func (c Class) Confirms() bool {
	return c.Kind == ClassRegistered && c.Resolution.WritesWitness()
}

// Classify decides the eight rows of R7 in order. A lost head and a head with no value decide
// before the resolver, since neither may be confirmed, and read no record. The fifth row matches
// nothing: a registration with no witness and no birth pair whose own record has left resolves
// unknown by the resolver's fifth row, and takes the fourth.
func Classify(in ClassInput) Class {
	ev := in.Evidence
	unavailable := Class{Kind: ClassUnavailable, Row: 1}
	if in.Failed || !ev.HistoryRead || !ev.Landed ||
		ev.Again.HeadRevision != ev.HeadRevision || ev.Again.Notifications != ev.History.Identity || ev.Again.Generation != ev.Generation {
		raceTrace("CLASSIFY unavailable failed=%v history=%v landed=%v head=%d again=%d notifications=%v generation=%v", in.Failed, ev.HistoryRead, ev.Landed, ev.HeadRevision, ev.Again.HeadRevision, ev.Again.Notifications == ev.History.Identity, ev.Again.Generation == ev.Generation)
		return unavailable
	}
	h := ev.Head
	if h != nil && h.Lost != "" {
		return Class{Kind: ClassUnknown, Row: 2}
	}
	if h == nil {
		return Class{Kind: ClassUnknown, Row: 3}
	}
	resolution := contextstate.ResolveRegistrationFrom(h.Registration, h.Registration.Identity, ev, in.Records)
	switch resolution.Outcome {
	case listenerwire.CatchupResolutionUnavailable:
		unavailable.Resolution = resolution
		return unavailable
	case listenerwire.CatchupResolutionUnknown:
		return Class{Kind: ClassUnknown, Row: 4, Resolution: resolution}
	}
	if h.Status != listenerwire.CatchupStatusRetired {
		return Class{Kind: ClassRegistered, Row: 8, Resolution: resolution, Pair: *resolution.Pair, Change: h.Registration.ID, Watermark: h.Registration.Watermark}
	}
	pair, retained, err := contextstate.ChangePair(ev, in.Records)
	switch {
	case err != nil:
		unavailable.Resolution = resolution
		return unavailable
	case !retained:
		return Class{Kind: ClassUnknown, Row: 6, Resolution: resolution}
	}
	return Class{Kind: ClassRetired, Row: 7, Resolution: resolution, Pair: pair}
}

// classification is one classification's read: the head it classified, which a step 2 commit is
// conditional on, the bucket's generation and the selected history it read under, the landing of
// the head's value, the generation key's stored time (zero for none), the service's clock at the
// read and the class. failure is why a read failed, for the log.
type classification struct {
	head       head
	generation string
	history    listenerwire.RecoveryChain
	landed     landing
	epoch      headEpoch
	seen       time.Time
	at         time.Time
	class      Class
	failure    error
}

// classify reads a context's head and classifies it (classifyHead) on conn, its landing wait counted
// under path; with path "" it makes no landing wait and proves the landing by reads alone, as the
// merged view and the stored read do (inForce). A failed read is a class, not an error, so its
// caller answers unavailable; only an ended ctx or an invalid id is an error.
func (s *Service) classify(ctx context.Context, conn *bus.Client, sid, cid string, path landingPath) (classification, error) {
	if _, _, err := headSubjects(sid, cid); err != nil {
		return classification{}, err
	}
	for {
		at := s.now()
		h, err := s.readHead(ctx, conn, sid, cid)
		if err != nil {
			if ctx.Err() != nil {
				return classification{}, ctx.Err()
			}
			return classification{at: at, class: Classify(ClassInput{Failed: true}), failure: err}, nil
		}
		if c, stale, err := s.classifyHead(ctx, conn, h, at, path); err != nil || !stale {
			return c, err
		}
	}
}

func (s *Service) classifyHead(ctx context.Context, conn *bus.Client, h head, at time.Time, path landingPath) (classification, bool, error) {
	return s.classifyHeadWithOpening(ctx, conn, h, at, path, nil)
}

func (s *Service) classifyHeadWithOpening(ctx context.Context, conn *bus.Client, h head, at time.Time, path landingPath, opening *evidenceOpening) (classification, bool, error) {
	_, subject, err := headSubjects(h.sid, h.cid)
	if err != nil {
		return classification{}, false, err
	}
	var reg *listenerwire.CatchupHeadRegistration
	if h.value != nil {
		reg = &h.value.Registration
	}
	read := s.resolutionEvidenceWithOpening(ctx, conn, h, reg, subject, path, opening, func(ev contextstate.Evidence, records contextstate.Records) {
		Classify(ClassInput{Creation: h.creation, Evidence: ev, Records: records})
	})
	if ctx.Err() != nil {
		return classification{}, false, ctx.Err()
	}
	if read.stale {
		return classification{}, true, nil
	}
	h.anchor = read.landed.anchor
	h.minNotificationSeq = max(h.minNotificationSeq, read.landed.last)
	c := classification{
		head: h, generation: read.ev.Generation, history: read.history, landed: read.landed, seen: read.seen, at: at,
		class:   Classify(ClassInput{Failed: read.failure != nil, Creation: h.creation, Evidence: read.ev, Records: read.records}),
		failure: read.failure, epoch: read.epoch,
	}
	s.hooks.classifiedAs(ctx, c)
	return c, false, nil
}

// binding is what c's challenge binds: the request subject's ckey, the bucket's generation, the
// head key's revision, the SHA-256 of the value's bytes as read, the history it read under, the
// reason, for retired the retirement record's pair, and the service's clock at the read.
func (c classification) binding() (native.ContextBinding, error) {
	ckey, err := native.ContextCkey(c.head.sid, c.head.cid)
	if err != nil {
		return native.ContextBinding{}, err
	}
	selected := resolutionHistory(c.history)
	restores := make([]native.ContextHistoryRestore, 0, len(selected.Restores))
	for _, restore := range selected.Restores {
		restores = append(restores, native.ContextHistoryRestore{StreamID: restore.StreamID, RestoredThrough: restore.RestoredThrough})
	}
	history, err := native.ContextHistory(selected.Identity, restores)
	if err != nil {
		return native.ContextBinding{}, err
	}
	state := sha256.Sum256(c.head.body)
	b := native.ContextBinding{
		Context: ckey, Generation: c.generation, Revision: c.head.revision, State: hex.EncodeToString(state[:]),
		History: history, Reason: native.ContextChallengeUnknown, At: c.at,
	}
	switch c.class.Kind {
	case ClassUnknown:
	case ClassRetired:
		b.Reason, b.Retirement = native.ContextChallengeRetired, &native.ContextRetirementPair{Seq: c.class.Pair.Seq, Stream: c.class.Pair.Stream}
	default:
		return native.ContextBinding{}, fmt.Errorf("a context classified by row %d binds no challenge", c.class.Row)
	}
	return b, nil
}

// challenge is the challenge answer of change for c's class.
func (c classification) challenge(change string) (native.ContextChallenge, error) {
	b, err := c.binding()
	if err != nil {
		return native.ContextChallenge{}, err
	}
	return native.ContextChallenge{Change: change, Challenge: b, GenerationSeen: c.seen}, nil
}

// accepts reports whether acknowledges lets step 2 replace the state c's challenge binds: a binding
// equal to c's in every field but at, its context the request subject's ckey among them, whose at is
// not after c's read and at most acknowledgementAge before it.
func (c classification) accepts(acknowledges *native.ContextBinding) (bool, error) {
	if acknowledges == nil || c.class.Kind != ClassUnknown && c.class.Kind != ClassRetired {
		return false, nil
	}
	b, err := c.binding()
	if err != nil {
		return false, err
	}
	a := *acknowledges
	sameRetirement := (a.Retirement == nil) == (b.Retirement == nil) && (a.Retirement == nil || *a.Retirement == *b.Retirement)
	return a.Context == b.Context && a.Generation == b.Generation && a.Revision == b.Revision && a.State == b.State &&
		a.History == b.History && a.Reason == b.Reason && sameRetirement && !a.At.After(c.at) && c.at.Sub(a.At) <= acknowledgementAge, nil
}

// resolve reads the evidence that classify reads, with no landing wait and no sync, for a reader
// that resolves without classifying. A read that failed is an incomplete read, which gives
// unavailable before the rows.
func (s *Service) resolve(ctx context.Context, conn *bus.Client, h head, reg listenerwire.CatchupHeadRegistration, identity listenerwire.CatchupHeadIdentity) (contextstate.Resolution, error) {
	_, subject, err := headSubjects(h.sid, h.cid)
	if err != nil {
		return contextstate.Resolution{}, err
	}
	read := s.resolutionEvidence(ctx, conn, h, &reg, subject, "", func(ev contextstate.Evidence, records contextstate.Records) {
		contextstate.ResolveRegistrationFrom(reg, identity, ev, records)
	})
	if ctx.Err() != nil {
		return contextstate.Resolution{}, ctx.Err()
	}
	if read.failure != nil {
		unavailable := listenerwire.CatchupResolutionResult{Outcome: listenerwire.CatchupResolutionUnavailable}
		return contextstate.Resolution{CatchupResolutionResult: unavailable, Cause: "an incomplete evidence read: " + read.failure.Error()}, nil
	}
	return contextstate.ResolveRegistrationFrom(reg, identity, read.ev, read.records), nil
}

// evidenceRead is what resolutionEvidence read: the resolver's evidence and the head subject's
// records the decision read, the selected history, the landing of the head's value where it waited
// for it, the generation key's stored time where it classifies, and the API prefix of the epoch its
// record reads ran under, which a collection pass's later reads of the head subject take. stale is a
// value a later one replaced during the landing wait; failure is a read that failed.
type evidenceRead struct {
	ev      contextstate.Evidence
	records contextstate.Records
	history listenerwire.RecoveryChain
	landed  landing
	epoch   headEpoch
	seen    time.Time
	prefix  string
	stale   bool
	failure error
}

type evidenceOpening struct {
	bucket        bus.StreamStatus
	notifications bus.StreamStatus
	history       listenerwire.RecoveryChain
	selected      listenerwire.CatchupResolutionHistory
	historyErr    error
	epoch         headEpoch
	epochErr      error
	landed        *landing
	pageScoped    bool
	failure       error
}

func (o *evidenceOpening) read(ctx context.Context, conn *bus.Client) {
	if o.bucket, o.failure = conn.StreamStatus(ctx, contextRecordsStream, ""); o.failure != nil {
		return
	}
	if o.notifications, o.failure = conn.StreamStatus(ctx, bus.Stream, ""); o.failure != nil {
		return
	}
	o.history, o.historyErr = listenerwire.DecodeRecoveryChain(bus.Stream, o.notifications.ID, o.notifications.Metadata)
	o.epoch, o.epochErr = headEpochOf(o.bucket, o.notifications)
}

func (s *Service) resolutionEvidence(ctx context.Context, conn *bus.Client, h head, reg *listenerwire.CatchupHeadRegistration, subject string, wait landingPath, reach func(contextstate.Evidence, contextstate.Records)) (read evidenceRead) {
	return s.resolutionEvidenceWithOpening(ctx, conn, h, reg, subject, wait, nil, reach)
}

func (s *Service) resolutionEvidenceWithOpening(ctx context.Context, conn *bus.Client, h head, reg *listenerwire.CatchupHeadRegistration, subject string, wait landingPath, opening *evidenceOpening, reach func(contextstate.Evidence, contextstate.Records)) (read evidenceRead) {
	read.ev = contextstate.Evidence{Head: h.value, HeadRevision: h.revision, SkewMs: uint64(s.clockSkew.Milliseconds())}
	read.records = contextstate.RecordsOf(contextstate.Evidence{})
	failed := func(err error) evidenceRead {
		read.failure = err
		return read
	}
	if opening == nil {
		var fresh evidenceOpening
		fresh.read(ctx, conn)
		opening = &fresh
	}
	read.ev.Generation = opening.bucket.ID
	if opening.failure != nil {
		return failed(opening.failure)
	}
	read.ev.History.Identity, read.ev.FirstSeq = opening.notifications.ID, opening.notifications.FirstSequence
	read.history = opening.history
	if opening.historyErr != nil {
		return read
	}
	read.ev.History = opening.selected
	if !opening.pageScoped {
		read.ev.History = resolutionHistory(read.history)
	}
	read.ev.HistoryRead = true
	epoch, epochErr := opening.epoch, opening.epochErr
	read.epoch = epoch
	var err error
	if h.revision == 0 || h.marker {
		read.ev.Landed = true
	} else {
		if epochErr != nil {
			return failed(epochErr)
		}
		if reg != nil && contextstate.ReadsSourceFirst(*reg, h.value) {
			if read.ev.SourceFirstRevision, err = s.sourceFirst(ctx, conn, epoch, read.ev.FirstSeq); err != nil {
				return failed(err)
			}
		}
		if wait != "" {
			if wait == landingTailCheck {
				read.landed, err = s.landedByReads(ctx, conn, h, epoch, wait)
			} else {
				read.landed, err = s.awaitLandingIn(ctx, conn, h, epoch, wait)
			}
			if read.landed.stale {
				read.stale = true
				return read
			}
			if err != nil && !errors.Is(err, errLandingWait) && !errors.Is(err, errLandingUnproved) {
				return failed(err)
			}
			read.ev.Landed = err == nil
		} else if opening.landed != nil {
			read.ev.Landed, read.landed = true, *opening.landed
		} else if read.ev.Landed, read.landed, err = s.headLanded(ctx, conn, h, subject, epoch); err != nil {
			return failed(err)
		}
	}
	records := &headRecords{s: s, ctx: ctx, conn: conn, subject: subject, epoch: epoch, epochErr: epochErr, last: read.landed.last, anchor: read.landed.anchor, bounded: h.revision != 0 && !h.marker, read: map[uint64]recordRead{}, found: map[uint64]headRecord{}, firstSeq: read.ev.FirstSeq}
	read.records, read.prefix = records, epoch.apiPrefix
	unchanged := read.ev
	unchanged.Clock = s.now()
	unchanged.Again = listenerwire.CatchupResolutionAgain{HeadRevision: read.ev.HeadRevision, Notifications: read.ev.History.Identity, Generation: read.ev.Generation}
	reach(unchanged, records)
	records.ended = true
	read.ev.Clock = s.now()
	if records.failure != nil {
		return failed(records.failure)
	}
	if wait != "" {
		if read.seen, err = s.generationSeen(ctx, conn, read.ev.Generation); err != nil {
			return failed(err)
		}
	}
	if opening.pageScoped {
		again, err := s.readHeadAgain(ctx, conn, h)
		if err != nil {
			return failed(err)
		}
		read.ev.Again = listenerwire.CatchupResolutionAgain{HeadRevision: again.revision, Notifications: opening.notifications.ID, Generation: opening.bucket.ID}
		return read
	}
	notifications, err := conn.StreamStatus(ctx, bus.Stream, "")
	if err != nil {
		return failed(err)
	}
	read.ev.Again.Notifications = notifications.ID
	again, err := s.readHeadAgain(ctx, conn, h)
	if err != nil {
		return failed(err)
	}
	read.ev.Again.HeadRevision = again.revision
	bucket, err := conn.StreamStatus(ctx, contextRecordsStream, "")
	if err != nil {
		return failed(err)
	}
	read.ev.Again.Generation = bucket.ID
	if read.ev.Again.HeadRevision != read.ev.HeadRevision || read.ev.Again.Notifications != read.ev.History.Identity || read.ev.Again.Generation != read.ev.Generation {
		return read
	}
	if epochErr == nil {
		after, err := headEpochOf(bucket, notifications)
		if err != nil {
			return failed(err)
		}
		if !epoch.same(after) {
			return failed(errEpochChanged)
		}
	}
	return read
}

// firstRecordTime is the server-stored time of the record at seq, ENVOY_NOTIFICATIONS's first
// sequence as a STREAM.INFO reading gave it, read again by a message get at the leader; nil where
// the get finds no record there.
func (s *Service) firstRecordTime(ctx context.Context, conn *bus.Client, seq uint64) (*time.Time, error) {
	var at *time.Time
	if seq != 0 {
		msg, err := conn.MessageAt(ctx, bus.Stream, seq)
		switch {
		case err == nil:
			at = &msg.Time
		case !errors.Is(err, bus.ErrNoMessage):
			return nil, fmt.Errorf("read the record at %s's first sequence %d: %w", bus.Stream, seq, err)
		}
	}
	if answer := s.hooks.evidenceFirstRecord; answer != nil {
		return answer(ctx, seq, at)
	}
	return at, nil
}

// sourceFirst is the source revision of the first record of a current epoch of the bucket's source
// in ENVOY_NOTIFICATIONS at or after from (contextstate.SourceFirst), 0 for none.
func (s *Service) sourceFirst(ctx context.Context, conn *bus.Client, epoch headEpoch, from uint64) (uint64, error) {
	revision, err := contextstate.SourceFirst(sourceRecords{s: s, ctx: ctx, conn: conn, epoch: epoch}, from)
	if err != nil {
		return 0, err
	}
	if answer := s.hooks.evidenceSourceFirst; answer != nil {
		return answer(ctx, revision)
	}
	return revision, nil
}

// sourceRecords reads the records of the bucket's source in ENVOY_NOTIFICATIONS forward at the
// leader, on the head subjects and the sync subject: each at the revision its source header names,
// current when an epoch the landing counts stored it. A message no source stored is passed over.
type sourceRecords struct {
	s     *Service
	ctx   context.Context
	conn  *bus.Client
	epoch headEpoch
}

func (r sourceRecords) Next(from uint64) (contextstate.Record, bool, error) {
	for {
		msg, err := r.s.nextStored(r.ctx, r.conn, bus.Stream, native.ContextPrefix+">", from, ReadMissHead)
		if errors.Is(err, bus.ErrNoMessage) {
			return contextstate.Record{}, false, nil
		}
		if err != nil {
			return contextstate.Record{}, false, fmt.Errorf("read the records of %s> from %d: %w", native.ContextPrefix, from, err)
		}
		if revision, hash, ok := sourceOrigin(msg.Header, r.epoch.apiPrefix); ok {
			record := listenerwire.CatchupResolutionRecord{Seq: msg.Sequence, Revision: revision}
			return contextstate.Record{CatchupResolutionRecord: record, Current: r.epoch.current(headRecord{epoch: hash})}, true, nil
		}
		from = msg.Sequence + 1
	}
}

// headRecords is the head subject of one evidence read, read at the leader of ENVOY_NOTIFICATIONS
// under the epoch the read began with; epochErr, where that epoch did not read, fails each record
// read. The caller's decision runs twice, once to read what it needs and once after the reads again,
// so each read is kept, the first record's time among them; once the reads have ended, a read the
// first run did not make fails, since making it then would follow the consistency check. The
// landing's last record bounds misses without forcing the resolver to scan beyond its own decision
// point. found keeps each record a read answered or passed over, by its sequence, for the
// back-pointer of the record after it.
type headRecords struct {
	s         *Service
	ctx       context.Context
	conn      *bus.Client
	subject   string
	epoch     headEpoch
	epochErr  error
	last      uint64
	anchor    landingAnchor
	bounded   bool
	read      map[uint64]recordRead
	found     map[uint64]headRecord
	firstSeq  uint64
	firstTime *time.Time
	firstRead bool
	firstErr  error
	ended     bool
	failure   error
}

type recordRead struct {
	record contextstate.Record
	found  bool
	err    error
}

var errUnreadRecord = errors.New("a record the evidence read did not read")

func (r *headRecords) Next(from uint64) (contextstate.Record, bool, error) {
	if got, ok := r.read[from]; ok {
		return got.record, got.found, got.err
	}
	if r.ended {
		return contextstate.Record{}, false, errUnreadRecord
	}
	got := r.next(from)
	r.read[from] = got
	if got.err != nil && r.failure == nil {
		r.failure = got.err
	}
	return got.record, got.found, got.err
}

func (r *headRecords) FirstRecordTime() (*time.Time, error) {
	if r.firstRead {
		return r.firstTime, r.firstErr
	}
	if r.ended {
		return nil, errUnreadRecord
	}
	r.firstTime, r.firstErr = r.s.firstRecordTime(r.ctx, r.conn, r.firstSeq)
	r.firstRead = true
	if r.firstErr != nil && r.failure == nil {
		r.failure = r.firstErr
	}
	return r.firstTime, r.firstErr
}

// next is the first record at or after from that a source of the bucket stored, current when an
// epoch the landing counts stored it. A delete or purge marker is passed over: it holds no
// registration, and the evidence holds none. A record read after the one the scan read last, or a
// marker after it, is checked against it, and one read with none before it for a back-pointer of
// its own (followsRecord); where its back-pointer names another revision, or none, the subject is
// read again (readPassedOver) and the first record that read passed over is the answer.
func (r *headRecords) next(from uint64) recordRead {
	if r.epochErr != nil {
		return recordRead{err: r.epochErr}
	}
	if !r.bounded {
		last, err := r.conn.LastBySubject(r.ctx, bus.Stream, r.subject)
		if err != nil && !errors.Is(err, bus.ErrNoMessage) {
			return recordRead{err: err}
		}
		r.last, r.bounded = last.Sequence, true
	}
	prev, known := r.found[from-1]
	for {
		if counted := r.s.hooks.evidenceRecordReads; counted != nil {
			counted(r.ctx, r.subject, from)
		}
		msg, err := r.s.nextStored(r.ctx, r.conn, bus.Stream, r.subject, from, ReadMissHead)
		if errors.Is(err, bus.ErrNoMessage) {
			if from <= r.last {
				return recordRead{err: fmt.Errorf("the evidence scan of %s read no message from %d below its known last record %d: %w", r.subject, from, r.last, err)}
			}
			return recordRead{err: r.proveEnd()}
		}
		if err != nil {
			return recordRead{err: err}
		}
		h, sourced, err := headRecordOf(msg, r.epoch.apiPrefix)
		var corrupt corruptHeadRecord
		if errors.As(err, &corrupt) {
			record := listenerwire.CatchupResolutionRecord{Seq: corrupt.seq, Revision: corrupt.revision, Corrupt: true}
			return recordRead{record: contextstate.Record{CatchupResolutionRecord: record, Current: r.epoch.current(headRecord{epoch: corrupt.epoch})}, found: true}
		}
		if err != nil {
			return recordRead{err: err}
		}
		if !sourced {
			from = msg.Sequence + 1
			continue
		}
		read := []headRecord{h}
		if !followsRecord(prev, known, h) {
			if !known {
				prev = headRecord{seq: max(from, 1) - 1}
			}
			passed, err := r.s.readPassedOver(r.ctx, r.conn, r.subject, r.epoch.apiPrefix, prev, h)
			if err != nil {
				return recordRead{err: err}
			}
			read = append(passed, h)
		}
		for _, record := range read {
			r.found[record.seq] = record
			if !record.marker {
				resolution := listenerwire.CatchupResolutionRecord{Seq: record.seq, Revision: record.revision, Head: record.value}
				return recordRead{record: contextstate.Record{CatchupResolutionRecord: resolution, Current: r.epoch.current(record)}, found: true}
			}
			prev, known = record, true
		}
		from = msg.Sequence + 1
	}
}

// errNoProgressAnchor ends a scan of a head subject that read no message when the read holds no
// source progress to check the stream's subject index against.
var errNoProgressAnchor = errors.New("source-progress anchor")

// proveEnd checks the stream's subject index at source progress already observed by this read.
func (r *headRecords) proveEnd() error {
	if r.anchor.seq == 0 {
		return fmt.Errorf("the evidence scan of %s ended without a %w", r.subject, errNoProgressAnchor)
	}
	status, err := r.conn.StreamStatus(r.ctx, bus.Stream, r.subject)
	if err != nil {
		return err
	}
	if answer := r.s.hooks.evidenceStatus; answer != nil {
		if status, err = answer(r.ctx, r.subject, status); err != nil {
			return err
		}
	}
	if status.ID != r.anchor.identity || status.LastSequence < r.anchor.seq {
		return fmt.Errorf("the subject index for %s at %s/%d does not cover its landing anchor %s/%d", r.subject, status.ID, status.LastSequence, r.anchor.identity, r.anchor.seq)
	}
	epoch, named, err := sourceEpoch(status.Sources)
	if err != nil {
		return err
	}
	if epoch != r.epoch.source || named != r.epoch.sourceNamed {
		return fmt.Errorf("the subject index for %s names another source epoch %d", r.subject, epoch)
	}
	if _, listed := status.Subjects[r.subject]; listed {
		return fmt.Errorf("the evidence scan missed %s while its filtered index still lists it", r.subject)
	}
	return nil
}

// generationSeen is the stored time of generation's key (listenerwire.CatchupGenerationKey), the
// server's timestamp of its message, or the zero time while the key does not exist. The read waits
// at most recordAttemptWait, so a read that draws no answer fails within the operation's bound and
// the request answers unavailable.
func (s *Service) generationSeen(ctx context.Context, conn *bus.Client, generation string) (time.Time, error) {
	key, err := listenerwire.CatchupGenerationKey(generation)
	if err != nil {
		return time.Time{}, err
	}
	attempt, cancel := context.WithTimeout(ctx, s.hooks.recordAttemptWait())
	defer cancel()
	msg, held, err := s.keyValue(attempt, conn, contextRecordsStream, keyPrefix()+key)
	if err != nil {
		return time.Time{}, fmt.Errorf("read the generation key %s: %w", key, err)
	}
	if !held {
		return time.Time{}, nil
	}
	return msg.Time, nil
}

// headLanded retains separate subject and source-progress evidence for later lazy scans.
func (s *Service) headLanded(ctx context.Context, conn *bus.Client, h head, subject string, epoch headEpoch) (bool, landing, error) {
	if h.revision == 0 || h.marker {
		return true, landing{}, nil
	}
	last, held, err := s.lastRecordAgain(ctx, conn, subject, epoch.apiPrefix, h)
	if err != nil {
		return false, landing{}, err
	}
	proof := landing{last: last.seq, origin: epoch.origin}
	if held && epoch.current(last) && !last.marker && last.revision == h.revision {
		proof.seq, proof.anchor = last.seq, landingAnchor{identity: epoch.notifications, seq: last.seq}
		return true, proof, nil
	}
	if epoch.restoredValue(h) {
		return true, proof, nil
	}
	through, anchor, err := epoch.lastSourced(ctx, conn)
	if err != nil || through < h.revision || anchor.seq == 0 {
		return false, proof, err
	}
	proof.anchor = anchor
	return true, proof, nil
}

// resolutionHistory is chain in the walk's order, newest restore first; records the walk does not
// reach follow, since they still name identities a pair may hold.
func resolutionHistory(chain listenerwire.RecoveryChain) listenerwire.CatchupResolutionHistory {
	history := listenerwire.CatchupResolutionHistory{Identity: chain.Identity}
	record := func(link listenerwire.RecoveryLink) {
		history.Restores = append(history.Restores, listenerwire.CatchupRecoveryRecord{RecoveryID: link.RecoveryID, PreviousStreamID: link.From, StreamID: link.To, RestoredThrough: link.RestoredThrough})
	}
	walked := map[string]bool{}
	for id := chain.Identity; !walked[id]; {
		link, ok := chain.LinkTo(id)
		if !ok {
			break
		}
		walked[id] = true
		record(link)
		id = link.From
	}
	for _, link := range chain.Links() {
		if !walked[link.To] {
			record(link)
		}
	}
	return history
}
