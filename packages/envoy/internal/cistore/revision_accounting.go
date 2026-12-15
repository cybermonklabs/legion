package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// The checkpoint key of the evidence bucket (D15): a process that joins writes its accounting
// baseline there, by a compare-and-swap of that key alone, and every process's accounting splits its
// segment at that write's stream sequence, so the segments of two processes share that boundary.
const (
	cutKey  = "ci.cut"
	cutKind = "ci-cut"
)

// expirySweepEvery is how often the revision loop's sweep reads the index for source series due:
// at their deadline, or at their backstop, where the bucket's MaxAge removes them unswept (D15).
const expirySweepEvery = time.Minute

// segmentCatchUp bounds the wait of a segment's end for the copy to apply every write the bucket
// stored before it (kvwatch.Watcher.WaitCaughtUp); a segment that ends behind is incomplete.
const segmentCatchUp = 10 * time.Second

// revisionCut is the value of cutKey: the joining process, the stream sequence its accounting's
// baseline applied, and the identity of the snapshot it read (the bucket's stream and the read's
// epoch).
type revisionCut struct {
	Kind     string `json:"kind"`
	Process  string `json:"process"`
	Frontier uint64 `json:"frontier"`
	Snapshot string `json:"snapshot"`
}

// ledgerCounts are a ledger's counts of committed effects (headLedger): the numbers an hour's line
// sums from each series' cumulative ledger, as the differences between the ledgers its watch applied.
type ledgerCounts struct {
	changes, joined, expired uint64
	published                publishedCounts
	failed                   failedCounts
}

func countsOf(l headLedger) ledgerCounts {
	return ledgerCounts{changes: l.Changes, joined: l.Joined, expired: l.Expired, published: l.Published, failed: l.Failed}
}

// minus is c less earlier, and false where a count of c is below earlier's: a counter that went back,
// which no ledger of one series does.
func (c ledgerCounts) minus(earlier ledgerCounts) (ledgerCounts, bool) {
	ok := true
	sub := func(a, b uint64) uint64 {
		if a < b {
			ok = false
			return 0
		}
		return a - b
	}
	d := ledgerCounts{
		changes: sub(c.changes, earlier.changes), joined: sub(c.joined, earlier.joined), expired: sub(c.expired, earlier.expired),
		published: publishedCounts{
			SettledComplete: sub(c.published.SettledComplete, earlier.published.SettledComplete), Settled: sub(c.published.Settled, earlier.published.Settled),
			Complete: sub(c.published.Complete, earlier.published.Complete), Neither: sub(c.published.Neither, earlier.published.Neither),
		},
		failed: failedCounts{
			NoStream: sub(c.failed.NoStream, earlier.failed.NoStream), NoGrant: sub(c.failed.NoGrant, earlier.failed.NoGrant),
			FullStream: sub(c.failed.FullStream, earlier.failed.FullStream), Timeout: sub(c.failed.Timeout, earlier.failed.Timeout), Error: sub(c.failed.Error, earlier.failed.Error),
		},
	}
	return d, ok
}

func (c *ledgerCounts) add(d ledgerCounts) {
	c.changes += d.changes
	c.joined += d.joined
	c.expired += d.expired
	c.published.SettledComplete += d.published.SettledComplete
	c.published.Settled += d.published.Settled
	c.published.Complete += d.published.Complete
	c.published.Neither += d.published.Neither
	c.failed.NoStream += d.failed.NoStream
	c.failed.NoGrant += d.failed.NoGrant
	c.failed.FullStream += d.failed.FullStream
	c.failed.Timeout += d.failed.Timeout
	c.failed.Error += d.failed.Error
}

// total is how many first acknowledged publications p counts, whatever their flags.
func (p publishedCounts) total() uint64 {
	return p.SettledComplete + p.Settled + p.Complete + p.Neither
}

// incompleteReasons are why a segment's accounting is not complete, each one bit, named in its line
// (incompleteNames). A segment with none is complete: its counts and owed boundaries are proven from
// the ledgers its watch applied, and they balance.
type incompleteReasons uint8

const (
	// incompleteSkipped: a transition the watch missed that the segment cannot place, since the
	// head's transition before it was applied in an earlier segment, or a series the process never
	// saw whose effects a later value shows.
	incompleteSkipped incompleteReasons = 1 << iota
	// incompleteLost: a head's owed revisions left the owed index with no receipt to count them,
	// the bucket's MaxAge having removed the series unswept; nothing is inferred from the absence.
	incompleteLost
	// incompleteReset: the bucket was made again under the segment, or the read that ended it was
	// not complete.
	incompleteReset
	// incompleteBehind: the segment ended before the copy had applied every write stored before it.
	incompleteBehind
	// incompleteBoundary: the setting is on and the publishing state holds no eligibility boundary.
	incompleteBoundary
	// incompleteUnbalanced: owed_start + changes - joined - expired is not published + owed_end.
	incompleteUnbalanced
	// incompleteCounter: a series' cumulative counter went back between two ledgers the watch
	// applied.
	incompleteCounter
	// incompleteUnconfirmed: a row a completed read found nothing of owes a revision in the segment,
	// and no leader read since has confirmed whether the bucket still holds its series, so the row
	// stays unproven until a later completed read confirms or loses it.
	incompleteUnconfirmed
)

var incompleteNames = []struct {
	reason incompleteReasons
	name   string
}{
	{incompleteSkipped, "skipped transition"},
	{incompleteLost, "expiry outcome missing"},
	{incompleteReset, "bucket reset"},
	{incompleteBehind, "behind at its end"},
	{incompleteBoundary, "eligibility boundary unknown"},
	{incompleteUnbalanced, "counts do not balance"},
	{incompleteCounter, "counter went back"},
	{incompleteUnconfirmed, "series unconfirmed"},
}

// names is each reason r holds, by its name, in the order of incompleteNames; empty, not nil, for
// none.
func (r incompleteReasons) names() []string {
	names := []string{}
	for _, n := range incompleteNames {
		if r&n.reason != 0 {
			names = append(names, n.name)
		}
	}
	return names
}

// accounts is the revision loop's accounting of the evidence bucket (D11, D15), fed by the loop's
// watch alone: each count is the difference between two ledgers of one series the watch delivered,
// never a count of a handler's calls or of a write site's apply. Until the watch's first complete
// read it takes each head's ledger as its baseline and counts nothing; from then on it counts in
// segments, each ended at an hour of the loop's clock, at a checkpoint another process writes
// (cutKey), or at the loop's clean stop, and logs one line for each repository at each end.
type accounts struct {
	// counting says the baseline is taken: the first complete read since the start, or since the
	// bucket was made again, has completed.
	counting bool
	// baseline is the stream sequence the baseline applied, and snapshot the identity of the read
	// that took it.
	baseline uint64
	snapshot string
	// applied is the highest stream sequence the watch delivered.
	applied uint64
	// segment numbers the current segment; from and fromSeq are its start, on the loop's clock and
	// as the stream sequence it starts after; startCut is the checkpoint it starts at, 0 for none.
	segment  uint64
	from     time.Time
	fromSeq  uint64
	startCut uint64
	// reasons are the current segment's reasons that hold for every repository.
	reasons incompleteReasons
	// repos is each repository's accounting, by "owner/repo".
	repos map[string]*repoAccount
	// publishing is the publishing state as the watch last delivered it.
	publishing publishingState
	// maxAge is the bucket's MaxAge as the watch's last read found it, which removes a source series'
	// message that long after the leader stored it.
	maxAge time.Duration
	// unconfirmed are the rows the last completed read kept with no leader read confirming their
	// series (unheldLocked): each segment they span is incomplete, until a completed read confirms
	// or loses them.
	unconfirmed map[string]struct{}
}

// repoAccount is one repository's accounting: the revisions its live heads owe now, its live rows,
// and its current segment's counts.
type repoAccount struct {
	owed int64
	rows int
	seg  segmentCounts
}

// segmentCounts are one repository's counts of the current segment: the revisions its heads owed at
// its start, the counts of effects since, the most revisions one head owed in each mode, the
// store's refusals of a change for a full slot at its start (refusalCounts) and the reasons it is not
// complete that hold for this repository alone.
type segmentCounts struct {
	owedStart   int64
	counts      ledgerCounts
	mostJoining uint8
	mostSending uint8
	slotsFull   uint64
	reasons     incompleteReasons
}

// repoLocked is repo's accounting, made where it has none.
func (l *RevisionLoop) repoLocked(repo string) *repoAccount {
	account := l.acct.repos[repo]
	if account == nil {
		account = &repoAccount{seg: segmentCounts{slotsFull: l.store.refusals.count(repo, refusedSlotsFull)}}
		l.acct.repos[repo] = account
	}
	return account
}

// noteMost raises seg's most-owed figure of mode to owed.
func (seg *segmentCounts) noteMost(sending bool, owed uint8) {
	if sending {
		seg.mostSending = max(seg.mostSending, owed)
	} else {
		seg.mostJoining = max(seg.mostJoining, owed)
	}
}

// indexedValue is the ledger and guard telemetry the index reads without retaining evidence.
type indexedValue struct {
	Kind                  string     `json:"kind"`
	Ledger                headLedger `json:"ledger"`
	LegacyGuardAt         int64      `json:"legacy_guard_at"`
	LegacyGuardUnreadable bool       `json:"legacy_guard_unreadable"`
}

// decodeIndexed reads data, a value of a head's source key where source is set, else of its sending
// key: the ledger of the transition that wrote it (a source series' own, or the sending state's it
// carries where that is the later transition, each decompressed, inflateSource), or the receipt
// where it is a series' expiry receipt.
func decodeIndexed(source bool, data []byte) (indexedValue, *expiredReceipt, error) {
	var sending []byte
	if source {
		var err error
		if data, sending, _, err = inflateSource(data); err != nil {
			return indexedValue{}, nil, err
		}
	}
	var value indexedValue
	if err := json.Unmarshal(data, &value); err != nil {
		return indexedValue{}, nil, err
	}
	if source && value.Kind == receiptKind {
		var receipt expiredReceipt
		if err := json.Unmarshal(data, &receipt); err != nil {
			return indexedValue{}, nil, err
		}
		return indexedValue{}, &receipt, nil
	}
	if sending != nil {
		var sent indexedValue
		if err := json.Unmarshal(sending, &sent); err != nil {
			return indexedValue{}, nil, err
		}
		if sent.Ledger.Series == value.Ledger.Series && sent.Ledger.Transition > value.Ledger.Transition {
			value.Ledger = sent.Ledger
		}
	}
	return value, nil, nil
}

// applyHeadLocked takes one delivered value of a head's state into the index and the accounting. A
// value no newer than the one the row applied of its key, a read's delivery again, changes nothing. A
// source key's marker, which no writer of this build leaves, is its series gone (loseLocked). The
// head's newest value gives its row its ledger (applyLedgerLocked), or its series' receipt
// (applyReceiptLocked). Only a source value of the row's own series, its series or its receipt, marks
// the row seen by the read (completeReadLocked): another series' value, as the receipt a head's
// later series leaves for days, is no evidence the bucket holds the row's, nor is a sending state,
// which outlives no source of its series.
func (l *RevisionLoop) applyHeadLocked(entry kvwatch.Entry, key string, source bool, head cievidence.Head) {
	row := l.rows[key]
	if row != nil && (source && entry.Revision <= row.sourceRev || !source && entry.Revision <= row.sentRev) {
		if source && keySeries(entry.Key) == row.series {
			row.read = l.read
		}
		return
	}
	if entry.Op != kvwatch.OpPut {
		if source && row != nil {
			l.loseLocked(key, row)
		}
		return
	}
	value, receipt, err := decodeIndexed(source, entry.Value)
	if err != nil {
		l.log.Warn("ci revisions index passed over a value", "key", entry.Key, "revision", entry.Revision, "error", err.Error())
		return
	}
	if receipt != nil {
		if row != nil && receipt.Series == row.series {
			row.read = l.read
		}
		l.applyReceiptLocked(entry, row, head, receipt)
		return
	}
	own := value.Ledger
	if row == nil {
		row = &revisionRow{head: head}
		l.rows[key] = row
		l.repoLocked(head.Owner+"/"+head.Repo).rows++
	}
	newest := entry.Revision >= max(row.sourceRev, row.sentRev)
	if source {
		row.sourceRev = entry.Revision
		// The source series' deadline, by its message's own stored time, and the backstop at which
		// the bucket's MaxAge removes that message.
		row.deadline, row.backstop = sourceDeadline(own, entry.Created, l.store.lifetime).UnixNano(), 0
		if l.acct.maxAge > 0 {
			row.backstop = entry.Created.Add(l.acct.maxAge).UnixNano()
		}
	} else {
		row.sentRev = entry.Revision
	}
	if newest {
		l.applyLedgerLocked(entry, row, own)
	}
	if source {
		row.legacyGuardAt, row.legacyGuardUnreadable = value.LegacyGuardAt, value.LegacyGuardUnreadable
	}
	if source && own.Series == row.series {
		row.read = l.read
	}
	l.settleLocked(key, row)
}

// keySeries is the series a source key names. A value the row already applied is not decoded again,
// so whether it is of the row's own series, and may mark the row read, comes from its key.
func keySeries(key string) string {
	parts := strings.SplitN(key, ".", 6)
	if len(parts) < 6 {
		return ""
	}
	return parts[5]
}

// applyLedgerLocked moves row to own, the ledger of the head's newest value, delivered in entry. A
// post-deadline value (postDeadline, judged by its own stored time) is taken as the series stood
// before it (headLedger.before): its delta is no change and is not counted, and the receipt that
// follows it counts the owed revisions it continued. While counting, the difference between own's
// counts and the row's is the segment's; a transition the watch missed is placed in the segment
// only where the row's last transition was applied in it, else the segment is incomplete, and the
// most-owed figures take the series' peak (headLedger.Peak) for the transitions missed. A new series
// of the head where the row's series ended with no receipt the watch applied loses the old one's owed
// revisions to no count.
func (l *RevisionLoop) applyLedgerLocked(entry kvwatch.Entry, row *revisionRow, own headLedger) {
	repo := l.repoLocked(row.head.Owner + "/" + row.head.Repo)
	late := postDeadline(own, entry.Created)
	accepted := own
	if late {
		accepted = own.before()
	}
	if own.Series != row.series {
		if row.series != "" && !row.expired && row.count > 0 && l.acct.counting {
			repo.seg.reasons |= incompleteLost
		}
		repo.owed -= int64(row.count)
		row.series, row.seriesRev, row.transition, row.counts, row.count, row.expired = own.Series, entry.Revision, 0, ledgerCounts{}, 0, false
		row.legacyGuardAt, row.legacyGuardUnreadable = 0, false
	} else if own.Transition <= row.transition {
		return
	}
	// A transition the watch missed lies between the row's last and own's predecessor. It is placed
	// in this segment only where the row's last transition was applied in it.
	gap := own.Predecessor != row.transition
	if gap && row.segment != l.acct.segment && l.acct.counting {
		repo.seg.reasons |= incompleteSkipped
	}
	count := uint8(min(len(accepted.Owed), len(row.owed)))
	if l.acct.counting {
		delta, ok := countsOf(accepted).minus(row.counts)
		if !ok {
			repo.seg.reasons |= incompleteCounter
		}
		repo.seg.counts.add(delta)
		if gap {
			repo.seg.noteMost(false, own.Peak.Joining)
			repo.seg.noteMost(true, own.Peak.Sending)
		}
		repo.seg.noteMost(accepted.Mode == modeSending, count)
	}
	repo.owed += int64(count) - int64(row.count)
	row.transition, row.counts, row.count = accepted.Transition, countsOf(accepted), count
	row.owed = [2]owedRange{}
	copy(row.owed[:], accepted.Owed)
	row.sending = accepted.Mode == modeSending
	row.segment = l.acct.segment
}

// applyReceiptLocked takes the expiry receipt of a head's series, delivered in entry, into its row
// (row nil where the index holds none). It counts the receipt's effect on the series' ledger, the
// revisions it expired while owed among them, logs the expiry line, and keeps the row as a tombstone
// of that series until the segment ends, so the receipt delivered again counts nothing. A receipt of
// a series the index holds no row of is one the accounting already applied, or took in its baseline,
// where it is no newer than the segment's start; a newer one is of a series the watch never saw,
// whose effects the segment cannot place.
func (l *RevisionLoop) applyReceiptLocked(entry kvwatch.Entry, row *revisionRow, head cievidence.Head, receipt *expiredReceipt) {
	repoName := head.Owner + "/" + head.Repo
	if row == nil || receipt.Series != row.series {
		if l.acct.counting && entry.Revision > l.acct.fromSeq && (row == nil || entry.Revision > row.seriesRev) {
			l.repoLocked(repoName).seg.reasons |= incompleteSkipped
		}
		return
	}
	repo := l.repoLocked(repoName)
	row.sourceRev = entry.Revision
	if row.expired {
		return
	}
	predecessor := receipt.Ledger.Predecessor
	if receipt.Excluded != nil && receipt.Excluded.Transition == predecessor {
		predecessor = receipt.Excluded.Predecessor
	}
	if l.acct.counting {
		gap := predecessor != row.transition
		if gap && row.segment != l.acct.segment {
			repo.seg.reasons |= incompleteSkipped
		}
		delta, ok := countsOf(receipt.Ledger).minus(row.counts)
		if !ok {
			repo.seg.reasons |= incompleteCounter
		}
		repo.seg.counts.add(delta)
		if gap {
			repo.seg.noteMost(false, receipt.Ledger.Peak.Joining)
			repo.seg.noteMost(true, receipt.Ledger.Peak.Sending)
		}
		revisions := append([]owedRange{}, receipt.Revisions...)
		l.log.Info("ci revision expired",
			slog.String("repo", head.Owner+"/"+head.Repo), slog.String("sha", head.SHA), slog.String("series", receipt.Series),
			slog.Uint64("expiry_transition", receipt.Ledger.Transition), slog.Uint64("source_seq", receipt.Seq), slog.Any("revisions", revisions),
			slog.Int("count", receipt.Count), slog.String("last_change_at", receipt.LastChange.UTC().Format(time.RFC3339Nano)),
			slog.String("expired_at", receipt.ExpiredAt.UTC().Format(time.RFC3339Nano)), slog.String("recorded_at", entry.Created.UTC().Format(time.RFC3339Nano)))
	}
	repo.owed -= int64(row.count)
	row.transition, row.counts, row.count, row.owed = receipt.Ledger.Transition, countsOf(receipt.Ledger), 0, [2]owedRange{}
	row.expired, row.deadline, row.backstop = true, 0, 0
	row.legacyGuardAt, row.legacyGuardUnreadable = 0, false
	row.segment = l.acct.segment
}

// loseLocked lets go the row of a head whose state the bucket no longer holds, with no receipt the
// watch applied (a read that found none of it, of a series of which the stream's leader holds
// nothing either; a marker; or a sweep that found its source missing): its owed revisions leave the
// owed index, uncounted, and the segment is incomplete where it owed any.
// A series that no receipt ended logs its end here (ci revision expiry outcome missing), with its
// logical deadline, as a receipt's logs ci revision expired: the unreadable heads' set closes each
// series by one of the two.
func (l *RevisionLoop) loseLocked(key string, row *revisionRow) {
	repo := l.repoLocked(row.head.Owner + "/" + row.head.Repo)
	if row.count > 0 && !row.expired && l.acct.counting {
		repo.seg.reasons |= incompleteLost
	}
	if !row.expired {
		l.log.Warn("ci revision expiry outcome missing", "repo", row.head.Owner+"/"+row.head.Repo, "sha", row.head.SHA, "series", row.series,
			"owed", row.count, "expired_at", time.Unix(0, row.deadline).UTC().Format(time.RFC3339Nano))
	}
	repo.owed -= int64(row.count)
	repo.rows--
	delete(l.rows, key)
	delete(l.acct.unconfirmed, key)
}

// beginReadLocked starts a read of the bucket in the accounting. A read of a bucket made again ends
// the segment incomplete, and the accounting takes its baseline again at that read's completion; the
// new bucket's stream sequences number from 1 again, so its applied position starts over.
func (l *RevisionLoop) beginReadLocked(read kvwatch.Read) {
	l.acct.maxAge = read.MaxAge
	if !read.Recreated {
		return
	}
	if l.acct.counting {
		l.endSegmentLocked(l.clock.Now(), l.acct.applied, 0, incompleteReset)
		l.acct.counting = false
	}
	l.acct.applied = 0
}

// completeReadLocked ends a read that delivered every value of the bucket: the row of each head it
// found nothing of, whose series the stream's leader holds nothing of either (unheldLocked), is lost
// (loseLocked), one whose series no leader read confirmed leaves its hour incomplete where it owes,
// and every live head that owes is queued again, even where the read delivered no newer value. The
// first complete read takes the accounting's baseline, starts its first segment and has the loop
// write its checkpoint (writeCut).
func (l *RevisionLoop) completeReadLocked(read kvwatch.Read) {
	var unread []string
	for key, row := range l.rows {
		if row.read != l.read {
			unread = append(unread, key)
		} else if row.count > 0 {
			l.settleLocked(key, row)
		}
	}
	gone, unconfirmed := l.unheldLocked(unread)
	for _, key := range gone {
		l.loseLocked(key, l.rows[key])
	}
	if l.acct.unconfirmed == nil {
		l.acct.unconfirmed = make(map[string]struct{})
	}
	clear(l.acct.unconfirmed)
	for _, key := range unconfirmed {
		l.acct.unconfirmed[key] = struct{}{}
		if row := l.rows[key]; row.count > 0 && !row.expired && l.acct.counting {
			l.repoLocked(row.head.Owner + "/" + row.head.Repo).seg.reasons |= incompleteUnconfirmed
		}
	}
	if l.acct.counting {
		return
	}
	l.acct.counting = true
	l.acct.baseline = l.acct.applied
	l.acct.snapshot = read.Stream.UTC().Format(time.RFC3339Nano) + "/" + fmt.Sprint(read.Epoch)
	l.startSegmentLocked(l.clock.Now(), l.acct.applied, 0)
	// Each row's state is the first segment's start: a transition the watch misses after it lies in
	// that segment or a later one.
	for _, row := range l.rows {
		row.segment = l.acct.segment
	}
	select {
	case l.cutWake <- struct{}{}:
	default:
	}
}

// unheldReads bounds the leader reads of one completed read in flight at once: they run while the
// index's lock is held, so they keep that hold short without a burst on the stream's leader.
const unheldReads = 16

// unheldLocked sorts keys, rows a completed read found nothing of, by whether the stream's leader
// holds their series (holdsSeries): gone, those whose series it holds nothing of; and unconfirmed,
// those whose leader read failed or that RecordWait left unread, which the next read judges again.
// A read finds nothing of a series whose every message a write replaced before the read reached it:
// that write lies past the read's stream read, and the watch delivers it only once the read has
// completed, so its row stays for it, in neither answer. The leader reads run while the caller
// holds the index's lock, and no delivery comes meanwhile, since the watch hands the cache one hook
// at a time.
func (l *RevisionLoop) unheldLocked(keys []string) (gone, unconfirmed []string) {
	if len(keys) == 0 {
		return nil, nil
	}
	type series struct {
		head cievidence.Head
		id   string
	}
	rows := make([]series, len(keys))
	for i, key := range keys {
		rows[i] = series{l.rows[key].head, l.rows[key].series}
	}
	ctx, cancel := l.store.clock.WithTimeout(context.Background(), RecordWait)
	defer cancel()
	const (
		unknown = iota
		held
		unheld
	)
	verdicts := make([]uint8, len(keys))
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(len(keys), unheldReads) {
		wg.Go(func() {
			for i := int(next.Add(1) - 1); i < len(keys); i = int(next.Add(1) - 1) {
				switch found, err := l.holdsSeries(ctx, rows[i].head, rows[i].id); {
				case err != nil:
				case found:
					verdicts[i] = held
				default:
					verdicts[i] = unheld
				}
			}
		})
	}
	wg.Wait()
	for i, key := range keys {
		switch verdicts[i] {
		case unknown:
			unconfirmed = append(unconfirmed, key)
		case unheld:
			gone = append(gone, key)
		}
	}
	return gone, unconfirmed
}

// holdsSeries reports whether the stream's leader holds a value of head's series: the series' own
// source key, whether the series or its receipt, or a sending state of the series. Another series'
// value is no evidence of this one, since a receipt of it keeps its key for days after this series
// is gone.
func (l *RevisionLoop) holdsSeries(ctx context.Context, head cievidence.Head, series string) (bool, error) {
	if series == "" {
		return false, nil
	}
	msg, ok, err := l.store.lastOnLeader(ctx, evidenceSubject(head, sourceKeyPrefix+series))
	if err != nil || ok && len(msg.Data) > 0 {
		return err == nil, err
	}
	if msg, ok, err = l.store.lastOnLeader(ctx, evidenceSubject(head, sentKey)); err != nil || !ok || len(msg.Data) == 0 {
		return false, err
	}
	var sent sentValue
	if err := json.Unmarshal(msg.Data, &sent); err != nil {
		return false, err
	}
	return sent.Series == series, nil
}

// applyCutLocked splits the segment at a checkpoint (cutKey) the watch delivered at seq: the lines of
// the segment end there, and the next starts there, so every process's segments share it.
func (l *RevisionLoop) applyCutLocked(seq uint64) {
	if l.acct.counting && seq > l.acct.fromSeq {
		l.endSegmentLocked(l.clock.Now(), seq, seq, 0)
	}
}

// endSegmentLocked ends the current segment at to on the loop's clock and at the stream sequence
// toSeq, at the checkpoint cut where it is one, with reasons besides its own, logs its line for each
// repository (logSegmentLocked), and starts the next there.
func (l *RevisionLoop) endSegmentLocked(to time.Time, toSeq, cut uint64, reasons incompleteReasons) {
	l.logSegmentLocked(to, toSeq, cut, reasons)
	l.startSegmentLocked(to, toSeq, cut)
}

// startSegmentLocked starts a segment at from and after the stream sequence fromSeq, at the
// checkpoint cut where it is one: each repository's owed revisions now are its owed_start, each live
// head's owed revisions its first most-owed figures, each row a read kept unconfirmed marks the
// segment incomplete where it owes, and the tombstones of the segment before are let go, with each
// repository that holds no live head and owes nothing.
func (l *RevisionLoop) startSegmentLocked(from time.Time, fromSeq, cut uint64) {
	l.acct.segment++
	l.acct.from, l.acct.fromSeq, l.acct.startCut, l.acct.reasons = from, fromSeq, cut, 0
	for repo, account := range l.acct.repos {
		account.seg = segmentCounts{owedStart: account.owed, slotsFull: l.store.refusals.count(repo, refusedSlotsFull)}
	}
	for key, row := range l.rows {
		repo := l.acct.repos[row.head.Owner+"/"+row.head.Repo]
		if row.expired {
			repo.rows--
			delete(l.rows, key)
			continue
		}
		repo.seg.noteMost(row.sending, row.count)
	}
	for key := range l.acct.unconfirmed {
		row := l.rows[key]
		if row == nil {
			delete(l.acct.unconfirmed, key)
		} else if row.count > 0 {
			l.acct.repos[row.head.Owner+"/"+row.head.Repo].seg.reasons |= incompleteUnconfirmed
		}
	}
	for repo, account := range l.acct.repos {
		if account.rows <= 0 && account.owed == 0 {
			delete(l.acct.repos, repo)
		}
	}
}

// logSegmentLocked logs the current segment's line for each repository, "ci revisions hour", with the
// fields D11 names: the repository, the process, the setting and the epoch, the segment's interval on
// the loop's clock and by stream sequence, the baseline and the checkpoint, whether it is complete
// and each reason it is not, its counts (changes, joined, published by flags, failed by reason,
// expired, slots_full), the owed revisions at both ends, the ages of the oldest owed revision and of
// its eligibility, the eligibility boundary, and the most revisions one head owed while joining and
// while sending. A line whose counts do not balance (owed_start + changes - joined - expired =
// published + owed_end) is incomplete, and so is every line while the setting is on and the
// publishing state holds no eligibility boundary.
func (l *RevisionLoop) logSegmentLocked(to time.Time, toSeq, cut uint64, reasons incompleteReasons) {
	if cut == 0 {
		cut = l.acct.startCut
	}
	pub := l.acct.publishing
	oldest := map[string]uint64{}
	for _, row := range l.rows {
		for _, owed := range row.owed[:row.count] {
			repo := row.head.Owner + "/" + row.head.Repo
			if at, ok := oldest[repo]; !ok || owed.LowestSeq < at {
				oldest[repo] = owed.LowestSeq
			}
		}
	}
	repos := make([]string, 0, len(l.acct.repos))
	for repo := range l.acct.repos {
		repos = append(repos, repo)
	}
	sort.Strings(repos)
	eligibleFrom := ""
	if !pub.EligibleFrom.IsZero() {
		eligibleFrom = pub.EligibleFrom.UTC().Format(time.RFC3339Nano)
	}
	for _, repo := range repos {
		account := l.acct.repos[repo]
		seg, c := account.seg, account.seg.counts
		why := reasons | l.acct.reasons | seg.reasons
		if seg.owedStart+int64(c.changes)-int64(c.joined)-int64(c.expired) != int64(c.published.total())+account.owed || account.owed < 0 || seg.owedStart < 0 {
			why |= incompleteUnbalanced
		}
		if l.send && pub.EligibleFrom.IsZero() {
			why |= incompleteBoundary
		}
		var owedAge, eligibleAge int64
		if at, ok := oldest[repo]; ok {
			since := time.UnixMicro(int64(min(at, math.MaxInt64)))
			owedAge = max(int64(to.Sub(since)/time.Second), 0)
			if l.send && !pub.EligibleFrom.IsZero() && pub.RefusingSince.IsZero() {
				eligibleAge = max(int64(to.Sub(maxTime(since, pub.EligibleFrom))/time.Second), 0)
			}
		}
		l.log.Info("ci revisions hour",
			slog.String("repo", repo), slog.String("process", l.holder), slog.String("setting", settingWord(l.send)), slog.Uint64("epoch", pub.Epoch),
			slog.String("from", l.acct.from.UTC().Format(time.RFC3339Nano)), slog.String("to", to.UTC().Format(time.RFC3339Nano)),
			slog.Uint64("from_seq", l.acct.fromSeq), slog.Uint64("to_seq", toSeq), slog.Uint64("baseline_seq", l.acct.baseline), slog.Uint64("checkpoint", cut),
			slog.Bool("complete", why == 0), slog.Any("incomplete", why.names()),
			slog.Uint64("changes", c.changes), slog.Uint64("joined", c.joined),
			slog.Group("published", slog.Uint64("settled_complete", c.published.SettledComplete), slog.Uint64("settled", c.published.Settled),
				slog.Uint64("complete", c.published.Complete), slog.Uint64("neither", c.published.Neither)),
			slog.Group("failed", slog.Uint64("no_stream", c.failed.NoStream), slog.Uint64("no_grant", c.failed.NoGrant), slog.Uint64("full_stream", c.failed.FullStream),
				slog.Uint64("timeout", c.failed.Timeout), slog.Uint64("error", c.failed.Error)),
			slog.Uint64("expired", c.expired), slog.Uint64("slots_full", l.store.refusals.count(repo, refusedSlotsFull)-seg.slotsFull),
			slog.Int64("owed_start", seg.owedStart), slog.Int64("owed_end", account.owed),
			slog.Int64("oldest_owed_seconds", owedAge), slog.Int64("oldest_eligible_seconds", eligibleAge), slog.String("eligible_from", eligibleFrom),
			slog.Int("most_owed_joining", int(seg.mostJoining)), slog.Int("most_owed_sending", int(seg.mostSending)))
	}
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// untilHour is how long from now to the next hour of the clock.
func untilHour(now time.Time) time.Duration {
	return now.Truncate(time.Hour).Add(time.Hour).Sub(now)
}

// keepAccounts is the loop's accounting and expiry until ctx ends: at each hour of the loop's clock it
// ends the segment (endSegment), every expirySweepEvery it expires the series due (sweepDue), and
// once the first baseline is taken it writes the process's checkpoint (writeCut).
func (l *RevisionLoop) keepAccounts(ctx context.Context) {
	defer close(l.accountsDone)
	hour := l.clock.NewTimer(untilHour(l.clock.Now()))
	defer hour.Stop()
	sweep := l.clock.NewTimer(expirySweepEvery)
	defer sweep.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-hour.C():
			l.endSegment(ctx)
			hour.Reset(untilHour(l.clock.Now()))
		case <-sweep.C():
			if l.store.sweepHook == nil || l.store.sweepHook() {
				l.sweepDue(ctx, l.clock.Now())
			}
			sweep.Reset(expirySweepEvery)
		case <-l.cutWake:
			l.writeCut(ctx)
		}
	}
}

// endSegment ends the current segment at the stream sequence the copy has applied, once it has
// caught up with every write the bucket stored before now (kvwatch.Watcher.WaitCaughtUp, within
// segmentCatchUp); a segment that ends behind is incomplete. Before the baseline it logs nothing.
func (l *RevisionLoop) endSegment(ctx context.Context) {
	progress, err := l.watcher.WaitCaughtUp(ctx, segmentCatchUp)
	behind := incompleteReasons(0)
	if err != nil || !progress.CaughtUp {
		behind = incompleteBehind
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.acct.counting {
		l.endSegmentLocked(l.clock.Now(), l.acct.applied, 0, behind)
	}
}

// sweepDue expires each source series the index holds that is due at now, the loop's clock at each
// sweep: past its deadline, or past its backstop, where the bucket's MaxAge removes its message
// (Store.expireHead). Every process sweeps, so expiry runs while the setting is off too; the head
// fence lets one receipt commit. A head whose source series the bucket no longer holds, with no
// receipt, leaves the owed index uncounted (loseLocked). A failed expiry stays due and is tried again
// at the next sweep.
func (l *RevisionLoop) sweepDue(ctx context.Context, now time.Time) {
	at := now.UnixNano()
	l.mu.Lock()
	var due []revisionHead
	for key, row := range l.rows {
		if !row.expired && row.deadline != 0 && (at >= row.deadline || row.backstop != 0 && at >= row.backstop) {
			due = append(due, revisionHead{key, row.head})
		}
	}
	l.mu.Unlock()
	for _, head := range due {
		if ctx.Err() != nil {
			return
		}
		outcome, err := l.store.expireHead(ctx, head.head)
		switch {
		case err != nil:
			if ctx.Err() == nil {
				l.log.Warn("ci revision expiry not written", "repo", head.head.Owner+"/"+head.head.Repo, "sha", head.head.SHA, "error", err.Error())
			}
		case outcome == expiryMissing:
			l.mu.Lock()
			if row := l.rows[head.key]; row != nil && !row.expired {
				l.loseLocked(head.key, row)
			}
			l.mu.Unlock()
		}
	}
}

// writeCut writes the process's checkpoint (cutKey) once its accounting's baseline is taken: its
// identity, the stream sequence the baseline applied and the identity of the snapshot it read, by a
// compare-and-swap of that key alone, never under a head fence. Every process's watch splits its
// segment at the write (applyCutLocked). The key holds one value, overwritten by each process that
// joins. Each write is sent under ctx, bounded by RecordWait (bus.KeyValue.CreateWithin and
// UpdateWithin).
func (l *RevisionLoop) writeCut(ctx context.Context) {
	if l.store.cutHook != nil && !l.store.cutHook() {
		return
	}
	l.mu.Lock()
	cut := revisionCut{Kind: cutKind, Process: l.holder, Frontier: l.acct.baseline, Snapshot: l.acct.snapshot}
	l.mu.Unlock()
	data, err := json.Marshal(cut)
	if err != nil {
		return
	}
	ctx, cancel := l.store.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	kv := l.store.evidence
	for attempt := 0; attempt < 3 && ctx.Err() == nil; attempt++ {
		entry, err := kv.GetFromLeader(ctx, cutKey)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound), errors.Is(err, jetstream.ErrKeyNotFound):
			_, err = kv.CreateWithin(ctx, cutKey, data)
		case err != nil:
		default:
			_, err = kv.UpdateWithin(ctx, cutKey, data, entry.Revision())
		}
		if err == nil {
			return
		}
		if !bus.IsCASConflict(err) && !errors.Is(err, nats.ErrKeyExists) {
			l.log.Warn("ci revisions checkpoint not written", "error", err.Error())
			return
		}
	}
}
