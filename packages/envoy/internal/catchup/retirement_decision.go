package catchup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// RetirementRecordFaultsSeries counts the store faults that the retirement decision sees: a
// retirement's own record gone from ENVOY_NOTIFICATIONS before its age, shown by an earlier record of
// the bucket's source still held beside one at or above the retirement's position, or by an empty head
// subject under a head that the source has passed and that is younger than the stream's age. A replica
// counts each retirement's fault once.
const RetirementRecordFaultsSeries = "envoy_catchup_retirement_record_fault_total"

var (
	errNotificationsChanged = errors.New("ENVOY_NOTIFICATIONS's identity differs from the one the pass read before")
	errOldFormRecord        = errors.New("a recovery record of the bucket lacks a fact that dates a retirement")
	errYoungHeadUnlisted    = fmt.Errorf("the stream's index lists no record of a head younger than the stream's age: %w", errReadMissPersisting)
)

type commitPosition struct {
	origin   string
	revision uint64
}

func commitOf(change listenerwire.CatchupHeadIdentity, physical uint64) commitPosition {
	return commitPosition{origin: change.Origin, revision: contextstate.Revision(change, physical)}
}

type sourcedRecord struct {
	seq, revision, epoch uint64
	at                   time.Time
	head                 *listenerwire.CatchupContextHead
}

type retirementIdentities struct {
	headRevision          uint64
	bucket, notifications string
}

type retirementReads struct {
	history                     sourceHistory
	change                      listenerwire.CatchupHeadIdentity
	headRevision                uint64
	firstSequence, lastSequence uint64
	serverTime                  time.Time
	progress                    uint64
	syncLanded                  bool
	ended                       bool
	// unlisted is errYoungHeadUnlisted where the read of the head subject ended on it. headWritten is
	// the head key's last write, and afterRestore, read with unlisted alone, the stored time of the first
	// message stored after ENVOY_NOTIFICATIONS's latest restore, zero where it is not held.
	unlisted                  error
	headWritten, afterRestore time.Time
	records                   []sourcedRecord
	sourceFirst, atOrAbove    *sourcedRecord
	again                     retirementIdentities
}

type retirementDecision struct {
	due, fault, fallback bool
}

// Each restore of either stream begins the source's next epoch, and only a restore of the bucket
// names the epoch it began, so an epoch above the first that no visible bucket record names is one
// that a restore of ENVOY_NOTIFICATIONS began, unless a cut or a trim hides the record that names it.
type sourceHistory struct {
	bucket, notifications listenerwire.RecoveryChain
	restores              []listenerwire.RecoveryLink
	source                uint64
	cut                   listenerwire.RecoveryLink
	trimmed               bool
}

func newSourceHistory(bucket, notifications listenerwire.RecoveryChain, source uint64, trimAge time.Duration) sourceHistory {
	h := sourceHistory{bucket: bucket, notifications: notifications, restores: bucket.Links(), source: source}
	slices.SortFunc(h.restores, func(a, b listenerwire.RecoveryLink) int { return cmp.Compare(a.Epoch, b.Epoch) })
	var oldest, newest time.Time
	for _, restore := range h.restores {
		if restore.ChainCut {
			h.cut = restore
		}
		if restore.StartedAt.IsZero() {
			continue
		}
		if oldest.IsZero() || restore.StartedAt.Before(oldest) {
			oldest = restore.StartedAt
		}
		if restore.StartedAt.After(newest) {
			newest = restore.StartedAt
		}
	}
	h.trimmed = newest.Sub(oldest) > trimAge
	return h
}

func (h sourceHistory) ending(origin string) (listenerwire.RecoveryLink, bool) {
	i := slices.IndexFunc(h.restores, func(r listenerwire.RecoveryLink) bool { return r.ReplacedStreamID == origin })
	if i < 0 {
		return listenerwire.RecoveryLink{}, false
	}
	return h.restores[i], true
}

// generationAt is the epoch that began the bucket generation epoch belongs to, 0 for the first.
func (h sourceHistory) generationAt(epoch uint64) (began uint64, known bool) {
	if epoch == 0 || epoch < h.cut.Epoch {
		return 0, false
	}
	for _, restore := range h.restores {
		if restore.Epoch <= epoch {
			began = restore.Epoch
		}
	}
	return began, began != 0 || h.cut.Epoch == 0 && !h.trimmed
}

func (h sourceHistory) generationOf(origin string) (began uint64, known bool) {
	if restore, ok := h.bucket.LinkTo(origin); ok {
		return restore.Epoch, true
	}
	if len(h.restores) == 0 {
		return 0, origin == h.bucket.Identity
	}
	return 0, h.restores[0].ReplacedStreamID == origin
}

func (h sourceHistory) compareCommits(a, b commitPosition) (order int, known bool) {
	switch {
	case a.origin == b.origin:
		return cmp.Compare(a.revision, b.revision), true
	case a.origin == h.bucket.Identity:
		return 1, true
	case b.origin == h.bucket.Identity:
		return -1, true
	}
	first, firstKnown := h.generationOf(a.origin)
	second, secondKnown := h.generationOf(b.origin)
	return cmp.Compare(first, second), firstKnown && secondKnown
}

func (h sourceHistory) compareRecord(r sourcedRecord, commit commitPosition) (order int, known bool) {
	held, placed := h.generationAt(r.epoch)
	began, known := h.generationOf(commit.origin)
	return cmp.Or(cmp.Compare(held, began), cmp.Compare(r.revision, commit.revision)), placed && known
}

func (h sourceHistory) sourced(record headRecord) sourcedRecord {
	return sourcedRecord{seq: record.seq, revision: record.revision, epoch: epochOfHash(record.epoch, h.source), at: record.at, head: record.value}
}

func (h sourceHistory) begunByBucket(epoch uint64) bool {
	return slices.ContainsFunc(h.restores, func(r listenerwire.RecoveryLink) bool { return r.Epoch == epoch })
}

func (h sourceHistory) notificationsEpoch() (uint64, bool) {
	for epoch := h.source; epoch > 1; epoch-- {
		if !h.begunByBucket(epoch) {
			return epoch, true
		}
	}
	return 0, false
}

func (h sourceHistory) storedLate(r sourcedRecord) bool {
	identity := h.notifications.Identity
	for epoch := h.source; epoch > 1; epoch-- {
		if h.begunByBucket(epoch) {
			continue
		}
		if _, known := h.generationAt(epoch); !known {
			return false
		}
		restore, ok := h.notifications.LinkTo(identity)
		if !ok {
			return false
		}
		if r.epoch == epoch-1 && r.seq > restore.RestoredThrough {
			return true
		}
		identity = restore.From
	}
	return false
}

func (r retirementReads) changed() error {
	switch {
	case r.again.bucket != r.history.bucket.Identity:
		return errGenerationChanged
	case r.again.notifications != r.history.notifications.Identity:
		return errNotificationsChanged
	case r.again.headRevision != r.headRevision:
		return errHeadMoved
	}
	return nil
}

// replacedBy reports whether record, which holds a head, is of a change that decideRetirement takes to
// have replaced the head.
func (r retirementReads) replacedBy(record sourcedRecord) bool {
	order, known := r.history.compareCommits(commitOf(record.head.Change.Identity, record.revision), commitOf(r.change, r.headRevision))
	return known && order > 0 && !r.history.storedLate(record)
}

// ownRecord is the retirement's own record in r.records, ignoring any late store of an earlier
// notifications epoch, or nil where none is held.
func (r retirementReads) ownRecord() *sourcedRecord {
	commit := commitOf(r.change, r.headRevision)
	for i := range r.records {
		record := &r.records[i]
		if record.head != nil && !r.history.storedLate(*record) && commitOf(record.head.Change.Identity, record.revision) == commit && contextstate.OwnRecord(record.head, record.revision) {
			return record
		}
	}
	return nil
}

func (r retirementReads) passedHead() bool {
	current, _ := r.history.bucket.Restore()
	return r.history.source >= current.Epoch && r.progress >= r.headRevision
}

// landedSinceRestores reports whether the source stored the head's record in ENVOY_NOTIFICATIONS as it
// is now: it passed the head, and neither stream was restored since the head's write. A restore can
// leave out a record, and the source passes a head that a restored bucket kept without storing it. A
// restore of ENVOY_NOTIFICATIONS keeps no time, so only the first message stored after it tells that
// the head came later, or that message's age-out, which outlasts a young head.
func (r retirementReads) landedSinceRestores() bool {
	if current, restored := r.history.bucket.Restore(); restored && r.headRevision <= current.RestoredThrough {
		return false
	}
	restore, restored := r.history.notifications.Restore()
	since := restored && r.firstSequence <= restore.RestoredThrough+1 && (r.afterRestore.IsZero() || !r.afterRestore.Before(r.headWritten))
	return !since && r.passedHead()
}

func decideRetirement(r retirementReads, deleteAge time.Duration) retirementDecision {
	h := r.history
	if _, old := heldOldFormRecord(h.bucket); old || r.changed() != nil {
		return retirementDecision{}
	}
	restore, restored := h.notifications.Restore()
	recent := restored && r.firstSequence <= restore.RestoredThrough+1
	decided := retirementDecision{fallback: recent && !r.syncLanded}
	if !r.ended {
		decided.fault = r.unlisted != nil && r.landedSinceRestores()
		return decided
	}
	old := func(at time.Time) bool { return !recent && r.serverTime.Sub(at) > deleteAge }
	commit := commitOf(r.change, r.headRevision)
	governed := commit.origin != h.bucket.Identity
	ending, visible := h.ending(commit.origin)

	named := func() bool {
		started := ending.StartedAt
		if !visible || started.IsZero() {
			if h.cut.Epoch == 0 {
				return !visible && !recent
			}
			started = h.cut.StartedAt
		}
		return !started.IsZero() && old(started)
	}

	if own := r.ownRecord(); own != nil {
		decided.due = old(own.at)
		return decided
	}
	var others []sourcedRecord
	for _, record := range r.records {
		if record.head == nil || h.storedLate(record) {
			continue
		}
		if commitOf(record.head.Change.Identity, record.revision) != commit {
			others = append(others, record)
		}
	}
	replaced, earlier := false, false
	for _, record := range others {
		order, known := h.compareCommits(commitOf(record.head.Change.Identity, record.revision), commit)
		if !known {
			return decided
		}
		replaced = replaced || order > 0
		earlier = earlier || order < 0 && record.seq > restore.RestoredThrough
	}
	if replaced {
		decided.due = governed && named()
		return decided
	}
	if recent && (!r.syncLanded || r.lastSequence <= restore.RestoredThrough) {
		return decided
	}

	landed := false
	if governed {
		landed = visible && (ending.SyncCompleted || commit.revision <= ending.LandedThrough)
	} else {
		landed = r.passedHead()
	}
	first, firstKnown := 0, true
	if r.sourceFirst != nil {
		first, firstKnown = h.compareRecord(*r.sourceFirst, commit)
	}
	above, aboveKnown := 0, true
	if r.atOrAbove != nil {
		above, aboveKnown = h.compareRecord(*r.atOrAbove, commit)
	}
	positioned := decided
	switch {
	case r.sourceFirst == nil:
		positioned.fallback = true
	case first > 0:
		positioned.due = !recent
	case first == 0:
	case r.atOrAbove == nil || above < 0:
		positioned.fallback = true
	default:
		positioned.fault, positioned.due = true, old(r.atOrAbove.at)
	}
	placed := firstKnown && aboveKnown
	switch {
	case landed && placed && recent && !earlier:
	case landed && placed:
		return positioned
	case governed:
		decided.due = named()
	default:
		// The fallback sync proves the landing that keeps a head from being due.
		decided.fallback = decided.fallback || placed && positioned.due
	}
	return decided
}

type restoredSync struct {
	epoch, source, through uint64
	prefix                 string
}

type retirementDating struct {
	retirementDecision
	sync restoredSync
}

// dateRetirement decides whether the retired head of a is due. Beside errYoungHeadUnlisted, which
// dates nothing, it answers the fallback sync that a restore of ENVOY_NOTIFICATIONS needs, since that
// sync rests on the restore and not on the read of the head subject.
func (p *collectionPass) dateRetirement(ctx context.Context, conn *bus.Client, a *collection, bucket bus.StreamStatus) (retirementDating, error) {
	s := p.c.s
	reads, sync, err := p.readRetirement(ctx, conn, a, bucket)
	if err != nil {
		return retirementDating{}, err
	}
	if err := reads.changed(); err != nil {
		return retirementDating{}, err
	}
	decided := decideRetirement(reads, p.c.deleteAge)
	if commit := commitOf(reads.change, reads.headRevision); decided.fault && s.collections.firstFault(a.sid, a.cid, commit) {
		s.retirementRecordFaults.Inc()
		s.logger.Warn("catch-up's collection pass found a retirement's own record gone from ENVOY_NOTIFICATIONS before its age", "session", a.sid, "context", a.cid, "origin", commit.origin, "revision", commit.revision)
	}
	return retirementDating{retirementDecision: decided, sync: sync}, reads.unlisted
}

func (p *collectionPass) readRetirement(ctx context.Context, conn *bus.Client, a *collection, bucket bus.StreamStatus) (retirementReads, restoredSync, error) {
	s := p.c.s
	failed := func(err error) (retirementReads, restoredSync, error) { return retirementReads{}, restoredSync{}, err }
	chain, err := listenerwire.DecodeRecoveryChain(contextRecordsStream, bucket.ID, bucket.Metadata)
	if err != nil {
		return failed(err)
	}
	if record, old := heldOldFormRecord(chain); old {
		return failed(fmt.Errorf("%w: %s", errOldFormRecord, listenerwire.CatchupRecoveryMetadataPrefix+record.To))
	}
	notifications, err := conn.StreamStatus(ctx, bus.Stream, "")
	if err != nil {
		return failed(fmt.Errorf("read the state of %s: %w", bus.Stream, err))
	}
	if notifications.ID != p.notifications {
		return failed(errNotificationsChanged)
	}
	history, err := listenerwire.DecodeRecoveryChain(bus.Stream, notifications.ID, notifications.Metadata)
	if err != nil {
		return failed(err)
	}
	source, _, err := sourceEpoch(notifications.Sources)
	if err != nil {
		return failed(err)
	}
	_, subject, err := headSubjects(a.sid, a.cid)
	if err != nil {
		return failed(err)
	}
	prefix := sourcePrefix(notifications.Sources)
	reads := retirementReads{
		history: newSourceHistory(chain, history, source, p.c.deleteAge+2*p.c.passHour),
		change:  a.h.value.Change.Identity, headRevision: a.h.revision, headWritten: a.h.at,
		firstSequence: notifications.FirstSequence, lastSequence: notifications.LastSequence,
		serverTime: s.hooks.serverTimeOf(notifications.ServerTime), progress: sourceProgress(notifications.Sources, source),
	}

	var sync restoredSync
	if restore, restored := history.Restore(); restored && notifications.FirstSequence <= restore.RestoredThrough+1 {
		if epoch, known := reads.history.notificationsEpoch(); known {
			sync = restoredSync{epoch: epoch, source: source, through: restore.RestoredThrough, prefix: prefix}
			if reads.syncLanded, err = s.syncCopied(ctx, conn, sync, func(uint64, string) bool { return true }); err != nil {
				return failed(err)
			}
			if reads.syncLanded {
				sync = restoredSync{}
			}
		}
	}

	if notifications.LastSequence != 0 {
		records, err := p.headSubjectRecords(ctx, conn, a.h, subject, prefix, notifications, retirementSearchStart(history, a.h.value.Registration), func(record headRecord) bool {
			return reads.replacedBy(reads.history.sourced(record))
		})
		switch {
		case errors.Is(err, errYoungHeadUnlisted):
			reads.unlisted = err
			if reads.afterRestore, err = s.firstStoredAfter(ctx, conn, history); err != nil {
				return failed(err)
			}
		case err != nil:
			return failed(err)
		default:
			if err := s.readSource(ctx, conn, &reads, prefix, records); err != nil {
				return failed(err)
			}
		}
	}
	reads.ended = reads.unlisted == nil

	again, err := s.readHead(ctx, conn, a.sid, a.cid)
	if err != nil {
		return failed(err)
	}
	if bucket, err = conn.StreamStatus(ctx, contextRecordsStream, ""); err != nil {
		return failed(fmt.Errorf("read the identity of %s again: %w", contextRecordsStream, err))
	}
	if notifications, err = conn.StreamStatus(ctx, bus.Stream, ""); err != nil {
		return failed(fmt.Errorf("read the identity of %s again: %w", bus.Stream, err))
	}
	reads.again = retirementIdentities{headRevision: again.revision, bucket: bucket.ID, notifications: notifications.ID}
	return reads, sync, nil
}

func (s *Service) readSource(ctx context.Context, conn *bus.Client, r *retirementReads, prefix string, records []headRecord) error {
	h := r.history
	for _, record := range records {
		r.records = append(r.records, h.sourced(record))
	}
	if r.ownRecord() != nil {
		return nil
	}
	commit := commitOf(r.change, r.headRevision)
	var err error
	r.sourceFirst, r.atOrAbove, err = sourceAround(r.firstSequence, r.lastSequence, func(from uint64) (sourcedRecord, bool, error) {
		return s.nextSourced(ctx, conn, h, prefix, from)
	}, func(record sourcedRecord) (int, bool) { return h.compareRecord(record, commit) })
	return err
}

func (s *Service) firstStoredAfter(ctx context.Context, conn *bus.Client, history listenerwire.RecoveryChain) (time.Time, error) {
	restore, restored := history.Restore()
	if !restored {
		return time.Time{}, nil
	}
	msg, err := conn.MessageAt(ctx, bus.Stream, restore.RestoredThrough+1)
	if errors.Is(err, bus.ErrNoMessage) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("read the first message of %s stored after its restore: %w", bus.Stream, err)
	}
	return msg.Time, nil
}

func sourceProgress(sources []bus.StreamSource, epoch uint64) uint64 {
	for _, source := range sources {
		if source.Name == contextRecordsStream && (epoch == 0 || source.Consumer == headSourceConsumerPrefix+strconv.FormatUint(epoch, 10)) {
			return source.Progress
		}
	}
	return 0
}

func epochOfHash(hash string, source uint64) uint64 {
	if hash == "" {
		return 0
	}
	for epoch := source; epoch > 0 && source-epoch < maxHeadEpochs; epoch-- {
		if contextstate.SourceHash(headSourceConsumerPrefix+strconv.FormatUint(epoch, 10)) == hash {
			return epoch
		}
	}
	return 0
}

// A source that was stopped stores only the newest of the writes it missed, so the record of a later
// change can name a revision that the stream never held. replaced says which records are of a later
// change than h's and count for the decision, and a gap before one of those is no miss: from there on
// only h's own record can date h, and a gap that hides that record leaves h standing longer. A gap
// before any other record can hide the one that decides.
func (p *collectionPass) headSubjectRecords(ctx context.Context, conn *bus.Client, h head, subject, prefix string, through bus.StreamStatus, from uint64, replaced func(headRecord) bool) ([]headRecord, error) {
	s := p.c.s
	var records []headRecord
	last := headRecord{seq: from - 1}
	for {
		record, found, err := s.nextRecord(ctx, conn, subject, last.seq+1, prefix)
		if err != nil {
			return nil, err
		}
		if !found {
			return records, s.recordsEnded(ctx, conn, h, through.ID, through.LastSequence, subject, last.seq+1)
		}
		if !followsRecord(last, len(records) != 0, record) {
			passed, err := s.passedOver(ctx, conn, subject, prefix, last, record)
			unmet := (*unmetBackPointer)(nil)
			if skipped := errors.As(err, &unmet) && unmet.between == 0 && replaced(record); err != nil && !skipped {
				return nil, s.countUnmet(err)
			}
			records = append(records, passed...)
		}
		records, last = append(records, record), record
	}
}

func (s *Service) nextSourced(ctx context.Context, conn *bus.Client, h sourceHistory, prefix string, from uint64) (sourcedRecord, bool, error) {
	for {
		msg, err := s.nextStored(ctx, conn, bus.Stream, native.ContextPrefix+">", from, ReadMissHead)
		if errors.Is(err, bus.ErrNoMessage) {
			return sourcedRecord{}, false, nil
		}
		if err != nil {
			return sourcedRecord{}, false, fmt.Errorf("read the records of %s> from %d: %w", native.ContextPrefix, from, err)
		}
		if revision, hash, ok := sourceOrigin(msg.Header, prefix); ok {
			record := sourcedRecord{seq: msg.Sequence, revision: revision, epoch: epochOfHash(hash, h.source), at: msg.Time}
			if !h.storedLate(record) {
				return record, true, nil
			}
		}
		from = msg.Sequence + 1
	}
}

// The source stores its records in the order of their positions, so the first record at or above a
// position is found by halving the sequences after the first record, in reads that grow with the
// logarithm of the records held and not with their number.
func sourceAround(from, through uint64, next func(uint64) (sourcedRecord, bool, error), position func(sourcedRecord) (int, bool)) (first, atOrAbove *sourcedRecord, err error) {
	record, found, err := next(from)
	if err != nil || !found || record.seq > through {
		return nil, nil, err
	}
	if order, known := position(record); !known || order >= 0 {
		return &record, nil, nil
	}
	for low, high := record.seq+1, through; low <= high; {
		middle := low + (high-low)/2
		candidate, found, err := next(middle)
		if err != nil {
			return nil, nil, err
		}
		if !found || candidate.seq > high {
			high = middle - 1
			continue
		}
		order, known := position(candidate)
		if !known {
			return &record, &candidate, nil
		}
		if order < 0 {
			low = candidate.seq + 1
			continue
		}
		atOrAbove, high = &candidate, middle-1
	}
	return &record, atOrAbove, nil
}

func (s *Service) syncCopied(ctx context.Context, conn *bus.Client, r restoredSync, counts func(revision uint64, hash string) bool) (bool, error) {
	for from := r.through + 1; ; {
		msg, err := s.nextStored(ctx, conn, bus.Stream, native.ContextSyncSubject, from, ReadMissKey)
		if errors.Is(err, bus.ErrNoMessage) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("read the records of %s from %d: %w", native.ContextSyncSubject, from, err)
		}
		if revision, hash, ok := sourceOrigin(msg.Header, r.prefix); ok && epochOfHash(hash, r.source) >= r.epoch && counts(revision, hash) {
			return true, nil
		}
		from = msg.Sequence + 1
	}
}

func (s *Service) syncCopiedBefore(ctx context.Context, conn *bus.Client, r restoredSync, revision uint64) (bool, error) {
	msg, read, err := s.readKey(ctx, conn, bus.Stream, native.ContextSyncSubject, ReadMissKey)
	if err != nil || read != keyFound {
		return false, err
	}
	copied, hash, ok := sourceOrigin(msg.Header, r.prefix)
	return ok && copied == revision && epochOfHash(hash, r.source) < r.epoch, nil
}
