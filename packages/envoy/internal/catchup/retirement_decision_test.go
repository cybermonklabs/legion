package catchup

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	decisionDeleteAge = 72 * time.Hour
	decisionTrimAge   = 74 * time.Hour
)

func decisionHour(hours float64) time.Time {
	return time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC).Add(time.Duration(hours * float64(time.Hour)))
}

func changeRecord(seq, epoch, revision uint64, hour float64, origin string) sourcedRecord {
	head := &listenerwire.CatchupContextHead{Status: listenerwire.CatchupStatusRetired}
	head.Change.Identity.Origin = origin
	return sourcedRecord{seq: seq, revision: revision, epoch: epoch, at: decisionHour(hour), head: head}
}

func lossMark(seq, epoch, revision uint64, hour float64, origin string, marked uint64) sourcedRecord {
	r := changeRecord(seq, epoch, revision, hour, origin)
	r.head.Change.Identity.Revision, r.head.Lost = &marked, listenerwire.CatchupLostStale
	return r
}

func otherRecord(seq, epoch, revision uint64, hour float64) sourcedRecord {
	return sourcedRecord{seq: seq, revision: revision, epoch: epoch, at: decisionHour(hour)}
}

// recordedReads are the reads of one decision as a pass records them: the bucket's visible records
// from the oldest on, each giving the bucket its next stream, the restores of ENVOY_NOTIFICATIONS,
// the epoch of its source and P, the head's change and revision, the time of the reads in hours
// after the retirement, and every record of the bucket's source, in sequence order, those that hold a
// head being the head subject's. What a row leaves out is the plain case: no restore, the head at its
// commit's own revision, P at the newest record, a proved end and identities read again unchanged.
type recordedReads struct {
	bucket, notifications []listenerwire.RecoveryLink
	source, progress      uint64
	commit                commitPosition
	headRevision          uint64
	hour                  float64
	firstSequence         uint64
	syncLanded, unended   bool
	// unlisted is whether the stream's index listed nothing of the head subject under a young head, and
	// afterRestore the hour of the first message stored after the restore of ENVOY_NOTIFICATIONS, 0 for
	// none held. The head was written at hour 0.
	unlisted     bool
	afterRestore float64
	records      []sourcedRecord
	again        func(*retirementIdentities)
}

func (r recordedReads) reads(t *testing.T) retirementReads {
	t.Helper()
	chain := func(stream, identity string, links []listenerwire.RecoveryLink) listenerwire.RecoveryChain {
		links = slices.Clone(links)
		for i := range links {
			links[i].RecoveryID = "restore"
			if links[i].From == "" {
				links[i].From = identity
			}
			identity = links[i].To
		}
		c, err := listenerwire.NewRecoveryChain(stream, identity, links...)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	bucket := chain(contextRecordsStream, "bucket-1", r.bucket)
	notifications := chain(bus.Stream, "notifications-1", r.notifications)
	in := retirementReads{
		history:    newSourceHistory(bucket, notifications, max(r.source, 1), decisionTrimAge),
		change:     listenerwire.CatchupHeadIdentity{Origin: r.commit.origin, Revision: &r.commit.revision},
		serverTime: decisionHour(r.hour), progress: r.progress, headRevision: r.headRevision,
		firstSequence: r.firstSequence, syncLanded: r.syncLanded, ended: !r.unended,
	}
	if in.headRevision == 0 {
		in.headRevision = r.commit.revision
	}
	in.headWritten = decisionHour(0)
	if r.unlisted {
		in.ended, in.unlisted = false, errYoungHeadUnlisted
	}
	if r.afterRestore != 0 {
		in.afterRestore = decisionHour(r.afterRestore)
	}
	for _, record := range r.records {
		if record.head != nil {
			in.records = append(in.records, record)
		}
		if in.firstSequence == 0 {
			in.firstSequence = record.seq
		}
		in.lastSequence = record.seq
		if r.progress == 0 {
			in.progress = record.revision
		}
	}
	if in.lastSequence != 0 {
		conn := &bus.Client{}
		t.Cleanup(conn.AnswerStreamReadsForTest(func(read bus.StreamRead, _ func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
			if read.Stream != bus.Stream || read.Subject != native.ContextPrefix+">" {
				return bus.SubjectMessage{}, fmt.Errorf("unexpected source read %+v", read)
			}
			at := len(r.records) - 1
			if read.Seq != 0 {
				at = slices.IndexFunc(r.records, func(record sourcedRecord) bool { return record.seq >= read.Seq })
			}
			if at < 0 {
				return bus.SubjectMessage{}, bus.ErrNoMessage
			}
			record := r.records[at]
			source := fmt.Sprintf("%s:C=%s %d", contextRecordsStream, contextstate.SourceHash(headSourceConsumerPrefix+strconv.FormatUint(record.epoch, 10)), record.revision)
			return bus.SubjectMessage{Sequence: record.seq, Time: record.at, Header: map[string][]string{streamSourceHeader: {source}}}, nil
		}))
		var err error
		in.sourceFirst, in.atOrAbove, err = sourceAround(in.firstSequence, in.lastSequence, func(from uint64) (sourcedRecord, bool, error) {
			return (&Service{}).nextSourced(t.Context(), conn, in.history, "", from)
		}, func(record sourcedRecord) (int, bool) { return in.history.compareRecord(record, r.commit) })
		if err != nil {
			t.Fatal(err)
		}
	}
	in.again = retirementIdentities{headRevision: in.headRevision, bucket: bucket.Identity, notifications: notifications.Identity}
	if r.again != nil {
		r.again(&in.again)
	}
	return in
}

// The retirement decision over recorded reads: the retirement is committed in the bucket's stream
// bucket-1 at revision 10, at hour 0, where a row names no other, and is due once
// ENVOY_NOTIFICATIONS's server time shows what dates it more than 72 hours old. A row waits where it
// wants nothing.
func TestTheRetirementDecisionOverRecordedReads(t *testing.T) {
	t.Parallel()
	due, waits := retirementDecision{due: true}, retirementDecision{}
	faultWaits, faultDue := retirementDecision{fault: true}, retirementDecision{fault: true, due: true}
	syncs := retirementDecision{fallback: true}
	commit := commitPosition{origin: "bucket-1", revision: 10}
	type link = listenerwire.RecoveryLink

	restore := func(epoch uint64, to, replaced string, hour float64, synced bool, landedThrough uint64) link {
		return link{Epoch: epoch, To: to, ReplacedStreamID: replaced, StartedAt: decisionHour(hour), SyncCompleted: synced, LandedThrough: landedThrough}
	}
	ofSnapshot := func(l link, snapshot string) link { l.From = snapshot; return l }
	cut := func(epoch uint64, to string, hour float64) link {
		return link{Epoch: epoch, To: to, StartedAt: decisionHour(hour), ChainCut: true}
	}
	notificationsRestored := []link{{To: "notifications-2", RestoredThrough: 20}}
	restoredThrough := func(l link, through uint64) []link { l.RestoredThrough = through; return []link{l} }
	afterRemoval := []sourcedRecord{otherRecord(6, 1, 12, 1)}
	faulted := []sourcedRecord{otherRecord(4, 1, 5, -1), otherRecord(6, 1, 12, 1), otherRecord(7, 1, 14, 2)}
	twoOfOneSnapshot := func() []link {
		return []link{restore(2, "bucket-2", "bucket-1", 10, false, 5), ofSnapshot(restore(3, "bucket-3", "bucket-2", 20, true, 0), "bucket-1")}
	}
	afterTwo := []sourcedRecord{otherRecord(8, 2, 9, 12), otherRecord(9, 2, 20, 20), otherRecord(10, 3, 9, 21)}
	rolledBack := func() []link {
		return []link{restore(2, "bucket-2", "bucket-1", 4, true, 0), ofSnapshot(restore(3, "bucket-3", "bucket-2", 5, false, 0), "bucket-1")}
	}
	later := changeRecord(6, 1, 11, 1, "bucket-1")
	lateEarlier := changeRecord(22, 1, 8, 20, "bucket-1")
	lateEarlier.head.Status = listenerwire.CatchupStatusRegistered

	for _, row := range []struct {
		name string
		in   recordedReads
		want retirementDecision
	}{
		{"43a the first record held is past the commit's position", recordedReads{commit: commit, hour: 73, records: []sourcedRecord{otherRecord(9, 1, 12, 2), otherRecord(11, 1, 15, 3)}}, due},

		{"43b a completed sync shows the commit landed", recordedReads{commit: commit, hour: 73, source: 2, bucket: []link{restore(2, "bucket-2", "bucket-1", 71, true, 0)}, records: []sourcedRecord{otherRecord(9, 1, 12, 2), otherRecord(12, 1, 30, 71)}}, due},
		{"43b landed_through shows the commit landed after a failed sync", recordedReads{commit: commit, hour: 73, source: 2, bucket: []link{restore(2, "bucket-2", "bucket-1", 71, false, 10)}, records: []sourcedRecord{otherRecord(9, 1, 12, 2)}}, due},
		{"43b the retirement's record dates it across the restore", recordedReads{commit: commit, hour: 73, source: 2, bucket: []link{restore(2, "bucket-2", "bucket-1", 71, false, 0)}, records: []sourcedRecord{changeRecord(5, 1, 10, 0, "bucket-1"), otherRecord(9, 1, 12, 2)}}, due},

		{"43b a record of the next stream at a reused revision is past the commit", recordedReads{commit: commit, hour: 73, source: 2, bucket: []link{restore(2, "bucket-2", "bucket-1", 71, true, 0)}, records: []sourcedRecord{otherRecord(13, 2, 9, 71.5)}}, due},

		{"43b1 landed_through below the commit, 72 hours after the restore less one", recordedReads{commit: commit, hour: 142, source: 2, bucket: []link{restore(2, "bucket-2", "bucket-1", 71, false, 9)}, records: []sourcedRecord{otherRecord(9, 1, 12, 70), otherRecord(12, 2, 9, 80)}}, waits},
		{"43b1 landed_through below the commit, 72 hours after the restore and one", recordedReads{commit: commit, hour: 144, source: 2, bucket: []link{restore(2, "bucket-2", "bucket-1", 71, false, 9)}, records: []sourcedRecord{otherRecord(12, 2, 9, 80)}}, due},
		{"43b1 no landed_through, 72 hours after the restore less one", recordedReads{commit: commit, hour: 142, source: 2, bucket: []link{restore(2, "bucket-2", "bucket-1", 71, false, 0)}, records: []sourcedRecord{otherRecord(12, 2, 9, 80)}}, waits},
		{"43b1 no landed_through, 72 hours after the restore and one", recordedReads{commit: commit, hour: 144, source: 2, bucket: []link{restore(2, "bucket-2", "bucket-1", 71, false, 0)}, records: []sourcedRecord{otherRecord(12, 2, 9, 80)}}, due},

		{"43b2 the first of two restores decides, before its 72 hours", recordedReads{commit: commit, hour: 60, source: 3, headRevision: 8, bucket: twoOfOneSnapshot(), records: afterTwo}, waits},
		{"43b2 the first of two restores decides, after its 72 hours", recordedReads{commit: commit, hour: 83, source: 3, headRevision: 8, bucket: twoOfOneSnapshot(), records: afterTwo}, due},
		{"43b2 a stalled source leaves the first restore to decide", recordedReads{commit: commit, hour: 60, source: 3, headRevision: 8, bucket: twoOfOneSnapshot(), records: []sourcedRecord{otherRecord(3, 1, 4, -5), otherRecord(9, 2, 20, 20)}}, waits},
		{"43b2 the first record cut from the chain, before 72 hours after the cut", recordedReads{commit: commit, hour: 91, source: 3, headRevision: 8, bucket: []link{ofSnapshot(cut(3, "bucket-3", 20), "bucket-1")}, records: []sourcedRecord{otherRecord(10, 3, 9, 21)}}, waits},
		{"43b2 the first record cut from the chain, after 72 hours after the cut", recordedReads{commit: commit, hour: 93, source: 3, headRevision: 8, bucket: []link{ofSnapshot(cut(3, "bucket-3", 20), "bucket-1")}, records: []sourcedRecord{otherRecord(10, 3, 9, 22)}}, due},

		{"43b2 the second restore's landed_through is not the first's", recordedReads{commit: commit, hour: 60, source: 3, headRevision: 8, bucket: []link{restore(2, "bucket-2", "bucket-1", 10, false, 5), ofSnapshot(restore(3, "bucket-3", "bucket-2", 20, false, 40), "bucket-1")}, records: afterTwo}, waits},

		{"43b3 a head the source skipped is unproved", recordedReads{commit: commit, hour: 20, source: 2, bucket: []link{restore(2, "bucket-2", "bucket-1", 5, false, 9)}, records: []sourcedRecord{otherRecord(6, 1, 12, 1), otherRecord(9, 2, 9, 6)}}, waits},
		{"43b3 a head the source skipped is dated from the restore", recordedReads{commit: commit, hour: 78, source: 2, bucket: []link{restore(2, "bucket-2", "bucket-1", 5, false, 9)}, records: []sourcedRecord{otherRecord(9, 2, 9, 7)}}, due},

		{"43b4 a bucket restore after the first reads", recordedReads{commit: commit, hour: 73, records: []sourcedRecord{otherRecord(9, 1, 12, 2)}, again: func(i *retirementIdentities) { i.bucket = "bucket-2" }}, waits},
		{"43b4 a bucket restore that marked the head after the first reads", recordedReads{commit: commit, hour: 73, records: []sourcedRecord{otherRecord(9, 1, 12, 2)}, again: func(i *retirementIdentities) { i.bucket, i.headRevision = "bucket-2", 11 }}, waits},
		{"43b4 a bucket restore after the first reads counts no fault", recordedReads{commit: commit, hour: 20, records: faulted, again: func(i *retirementIdentities) { i.bucket = "bucket-2" }}, waits},
		{"43b4 a head written after the first reads", recordedReads{commit: commit, hour: 73, records: []sourcedRecord{otherRecord(9, 1, 12, 2)}, again: func(i *retirementIdentities) { i.headRevision = 11 }}, waits},

		{"43b5 the restore whose replaced_stream_id names the commit's stream decides", recordedReads{commit: commit, hour: 71, source: 3, headRevision: 8, bucket: twoOfOneSnapshot(), records: []sourcedRecord{otherRecord(9, 2, 20, 20)}}, waits},

		{"43b6 the record kept past the window places every record held", recordedReads{commit: commitPosition{origin: "bucket-2", revision: 50}, hour: 80, source: 3, bucket: []link{restore(2, "bucket-2", "bucket-1", -2, true, 0), restore(3, "bucket-3", "bucket-2", 74, true, 0)}, records: []sourcedRecord{otherRecord(9, 2, 60, 9), otherRecord(12, 3, 75, 75)}}, due},

		{"43c a source held for 70 hours dates the head from its late record", recordedReads{commit: commit, hour: 141, records: []sourcedRecord{changeRecord(5, 1, 10, 70, "bucket-1")}}, waits},
		{"43c the late record more than 72 hours old", recordedReads{commit: commit, hour: 143, records: []sourcedRecord{changeRecord(5, 1, 10, 70, "bucket-1")}}, due},

		{"43d a restore that keeps the record holds the head", recordedReads{commit: commit, hour: 73, source: 2, notifications: notificationsRestored, syncLanded: true, records: []sourcedRecord{changeRecord(12, 1, 10, 0, "bucket-1"), otherRecord(21, 2, 30, 30)}}, waits},
		{"43d a copy that landed after the restore dates the head", recordedReads{commit: commit, hour: 101, source: 2, notifications: notificationsRestored, syncLanded: true, records: []sourcedRecord{otherRecord(22, 2, 9, 29.5), changeRecord(23, 2, 10, 30, "bucket-1"), otherRecord(24, 2, 30, 30)}}, waits},
		{"43d the copy more than 72 hours old, once the hold ends", recordedReads{commit: commit, hour: 103, source: 2, notifications: notificationsRestored, syncLanded: true, records: []sourcedRecord{changeRecord(23, 2, 10, 30, "bucket-1"), otherRecord(24, 2, 30, 30)}}, due},
		{"43d a dropped record with no copy waits for the hold", recordedReads{commit: commit, hour: 101, source: 2, notifications: notificationsRestored, syncLanded: true, records: []sourcedRecord{otherRecord(21, 2, 30, 30)}}, waits},
		{"43d a dropped record with no copy is due when the hold ends", recordedReads{commit: commit, hour: 103, source: 2, notifications: notificationsRestored, syncLanded: true, records: []sourcedRecord{otherRecord(22, 2, 31, 31)}}, due},
		{"43d no sync landed since the restore", recordedReads{commit: commit, hour: 73, source: 2, progress: 10, notifications: notificationsRestored, records: []sourcedRecord{otherRecord(19, 1, 9, -1), otherRecord(21, 1, 12, 30)}}, syncs},
		{"43d nothing stored since the restore", recordedReads{commit: commit, hour: 73, source: 2, notifications: notificationsRestored, records: []sourcedRecord{otherRecord(19, 1, 9, -1)}}, syncs},
		{"43d a fault seen under the hold counts and waits", recordedReads{commit: commit, hour: 101, source: 2, notifications: notificationsRestored, syncLanded: true, records: []sourcedRecord{changeRecord(21, 2, 8, 28, "bucket-1"), otherRecord(23, 2, 30, 28.5)}}, faultWaits},
		{"43d a late earlier-change record counts no fault under the hold", recordedReads{commit: commit, hour: 50, source: 2, notifications: notificationsRestored, syncLanded: true, records: []sourcedRecord{otherRecord(21, 2, 9, 10), lateEarlier, otherRecord(23, 2, 12, 21)}}, waits},

		{"43e down for 80 hours", recordedReads{commit: commit, hour: 80, records: []sourcedRecord{otherRecord(9, 1, 12, 9)}}, due},
		{"43e not before the retirement's 72 hours", recordedReads{commit: commit, hour: 71, records: []sourcedRecord{changeRecord(5, 1, 10, 0, "bucket-1"), otherRecord(9, 1, 12, 9)}}, waits},
		{"43e the record exactly 72 hours old", recordedReads{commit: commit, hour: 72, records: []sourcedRecord{changeRecord(5, 1, 10, 0, "bucket-1")}}, waits},

		{"43g the head subject's end unproved", recordedReads{commit: commit, hour: 73, unended: true, records: []sourcedRecord{otherRecord(9, 1, 12, 2)}}, waits},

		{"43h a retried retirement is dated by its own record", recordedReads{commit: commitPosition{origin: "bucket-1", revision: 60}, hour: 150, records: []sourcedRecord{lossMark(5, 1, 20, 1, "bucket-1", 10), changeRecord(9, 1, 60, 80, "bucket-1")}}, waits},
		{"43h the retried retirement's own record more than 72 hours old", recordedReads{commit: commitPosition{origin: "bucket-1", revision: 60}, hour: 153, records: []sourcedRecord{changeRecord(9, 1, 60, 80, "bucket-1")}}, due},

		{"43i a store fault counts, and the next record dates the head", recordedReads{commit: commit, hour: 50, records: faulted}, faultWaits},
		{"43i the next record less than 72 hours old", recordedReads{commit: commit, hour: 72.5, records: faulted}, faultWaits},
		{"43i the earlier record gone under a head less than 72 hours old", recordedReads{commit: commit, hour: 71.5, unlisted: true, records: faulted[1:]}, faultWaits},
		{"43i the earlier record gone under a head more than 72 hours old", recordedReads{commit: commit, hour: 72.5, records: faulted[1:]}, due},
		{"43i the next record more than 72 hours old", recordedReads{commit: commit, hour: 73.5, records: faulted}, faultDue},

		{"43j a later change of the current stream", recordedReads{commit: commit, hour: 73, records: []sourcedRecord{otherRecord(4, 1, 5, -1), later}}, waits},

		{"43k a record with no started_at above every cut", recordedReads{commit: commit, hour: 200, source: 2, bucket: []link{{Epoch: 2, To: "bucket-2", ReplacedStreamID: "bucket-1", SyncCompleted: true}}, records: []sourcedRecord{changeRecord(5, 1, 10, 0, "bucket-1"), otherRecord(9, 1, 12, 2)}}, waits},
		{"43k a record that names neither stream nor cut", recordedReads{commit: commit, hour: 200, source: 2, bucket: []link{restore(2, "bucket-2", "", 1, true, 0)}, records: []sourcedRecord{changeRecord(5, 1, 10, 0, "bucket-1"), otherRecord(9, 1, 12, 2)}}, waits},
		{"43k such a record above an older cut", recordedReads{commit: commit, hour: 200, source: 3, bucket: []link{cut(2, "bucket-2", 1), {Epoch: 3, To: "bucket-3", ReplacedStreamID: "bucket-2"}}, records: []sourcedRecord{otherRecord(9, 3, 12, 150)}}, waits},
		{"43k such a record between two cuts, before the newer's 72 hours", recordedReads{commit: commit, hour: 101, source: 4, bucket: []link{cut(2, "bucket-2", 1), {Epoch: 3, To: "bucket-3", ReplacedStreamID: "bucket-2"}, cut(4, "bucket-4", 30)}, records: []sourcedRecord{otherRecord(9, 4, 12, 40)}}, waits},
		{"43k such a record between two cuts, after the newer's 72 hours", recordedReads{commit: commit, hour: 103, source: 4, bucket: []link{cut(2, "bucket-2", 1), {Epoch: 3, To: "bucket-3", ReplacedStreamID: "bucket-2"}, cut(4, "bucket-4", 30)}, records: []sourcedRecord{otherRecord(9, 4, 12, 40)}}, due},
		{"43k an old-form record below its archive's cut, before the cut's 72 hours", recordedReads{commit: commit, hour: 101, source: 3, bucket: []link{{Epoch: 2, To: "bucket-2", ReplacedStreamID: "bucket-1"}, cut(3, "bucket-3", 30)}, records: []sourcedRecord{otherRecord(9, 3, 12, 40)}}, waits},
		{"43k an old-form record below its archive's cut, after the cut's 72 hours", recordedReads{commit: commit, hour: 103, source: 3, bucket: []link{{Epoch: 2, To: "bucket-2", ReplacedStreamID: "bucket-1"}, cut(3, "bucket-3", 30)}, records: []sourcedRecord{otherRecord(9, 3, 12, 40)}}, due},

		{"43l an unanswered restore over two old ones, before its 72 hours", recordedReads{commit: commitPosition{origin: "bucket-3", revision: 10}, hour: 76, source: 4, bucket: []link{restore(3, "bucket-3", "bucket-2", -90, true, 0), cut(4, "bucket-4", 5)}, records: []sourcedRecord{otherRecord(9, 4, 12, 6)}}, waits},
		{"43l an unanswered restore over two old ones, after its 72 hours", recordedReads{commit: commitPosition{origin: "bucket-3", revision: 10}, hour: 78, source: 4, bucket: []link{restore(3, "bucket-3", "bucket-2", -90, true, 0), cut(4, "bucket-4", 5)}, records: []sourcedRecord{otherRecord(9, 4, 12, 7)}}, due},
		{"43l a union with neither replaced_stream_id nor chain_cut", recordedReads{commit: commitPosition{origin: "bucket-3", revision: 10}, hour: 6, source: 4, bucket: []link{restore(3, "bucket-3", "bucket-2", -90, true, 0), restore(4, "bucket-4", "", 5, false, 0)}, records: []sourcedRecord{otherRecord(9, 4, 12, 6)}}, waits},

		{"43m a later change's record rolls the head back", recordedReads{commit: commit, hour: 20, source: 3, headRevision: 9, bucket: rolledBack(), records: []sourcedRecord{later, otherRecord(8, 1, 13, 4), lossMark(10, 3, 9, 5, "bucket-1", 10)}}, waits},
		{"43m a rolled-back head is dated from the restore that ended its stream", recordedReads{commit: commit, hour: 77, source: 3, headRevision: 9, bucket: rolledBack(), records: []sourcedRecord{later, otherRecord(8, 1, 13, 4), lossMark(10, 3, 9, 5, "bucket-1", 10)}}, due},

		{"43n the newest of three cuts dates the head", recordedReads{commit: commit, hour: 119, source: 4, bucket: []link{cut(2, "bucket-2", 0), cut(3, "bucket-3", 24), cut(4, "bucket-4", 48)}, records: []sourcedRecord{otherRecord(9, 4, 12, 49)}}, waits},
		{"43n 72 hours after the newest of three cuts", recordedReads{commit: commit, hour: 121, source: 4, bucket: []link{cut(2, "bucket-2", 0), cut(3, "bucket-3", 24), cut(4, "bucket-4", 48)}, records: []sourcedRecord{otherRecord(9, 4, 12, 50)}}, due},

		{"43o a record of an epoch below a trimmed chain has no position", recordedReads{commit: commitPosition{origin: "bucket-4", revision: 50}, hour: 20, source: 5, bucket: []link{restore(4, "bucket-3", "bucket-2", -80, true, 0), restore(5, "bucket-4", "bucket-3", -2, true, 0)}, notifications: []link{{To: "notifications-2", RestoredThrough: 1}}, records: []sourcedRecord{otherRecord(3, 3, 45, -81), otherRecord(8, 5, 60, 1)}}, waits},
		{"43o a record of an epoch below a cut has no position", recordedReads{commit: commitPosition{origin: "bucket-4", revision: 50}, hour: 20, source: 5, bucket: []link{restore(2, "bucket-2", "bucket-1", -9, true, 0), cut(5, "bucket-4", -2)}, notifications: []link{{To: "notifications-2", RestoredThrough: 1}}, records: []sourcedRecord{otherRecord(3, 3, 45, -8), otherRecord(8, 5, 60, 1)}}, waits},
		{"43o a commit that a completed sync landed is unproved where a record has no position", recordedReads{commit: commitPosition{origin: "bucket-3", revision: 40}, hour: 60, source: 5, bucket: []link{restore(4, "bucket-3", "bucket-2", -80, true, 0), restore(5, "bucket-4", "bucket-3", 2, true, 0)}, notifications: []link{{To: "notifications-2", RestoredThrough: 1}}, records: []sourcedRecord{otherRecord(3, 3, 45, -81), otherRecord(8, 5, 60, 3)}}, waits},

		{"43p a restore of ENVOY_NOTIFICATIONS after the first reads", recordedReads{commit: commit, hour: 73, records: []sourcedRecord{otherRecord(9, 1, 12, 2)}, again: func(i *retirementIdentities) { i.notifications = "notifications-2" }}, waits},
		{"43p a restore of ENVOY_NOTIFICATIONS after the first reads counts no fault", recordedReads{commit: commit, hour: 20, records: faulted, again: func(i *retirementIdentities) { i.notifications = "notifications-2" }}, waits},

		{"43 a loss mark's record dates nothing", recordedReads{commit: commit, hour: 100, source: 2, headRevision: 9, bucket: []link{restore(2, "bucket-2", "bucket-1", 50, false, 0)}, records: []sourcedRecord{lossMark(9, 2, 9, 1, "bucket-1", 10)}}, waits},
		{"43 a trim that dropped the ending restore adds no wait", recordedReads{commit: commit, hour: 160, source: 4, headRevision: 9, bucket: []link{restore(3, "bucket-3", "bucket-2", 80, true, 0), restore(4, "bucket-4", "bucket-3", 158, false, 0)}, records: []sourcedRecord{otherRecord(12, 4, 12, 159)}}, due},
		{"43 a trimmed chain waits for the hold", recordedReads{commit: commit, hour: 160, source: 5, headRevision: 9, bucket: []link{restore(3, "bucket-3", "bucket-2", 80, true, 0), restore(4, "bucket-4", "bucket-3", 158, false, 0)}, notifications: notificationsRestored, syncLanded: true, records: []sourcedRecord{otherRecord(21, 5, 12, 159)}}, waits},
		{"43 the named exception waits for the hold", recordedReads{commit: commit, hour: 78, source: 3, headRevision: 9, bucket: []link{restore(2, "bucket-2", "bucket-1", 5, false, 0)}, notifications: notificationsRestored, syncLanded: true, records: []sourcedRecord{otherRecord(21, 3, 12, 40)}}, waits},
		{"43 no record of the source is held", recordedReads{commit: commit, hour: 200, progress: 14, firstSequence: 30}, syncs},
		{"43 records are held and none at or above the commit's position", recordedReads{commit: commit, hour: 20, progress: 10, records: []sourcedRecord{otherRecord(4, 1, 5, -1)}}, syncs},
		{"43 a head the source has not passed waits for the fallback to land it", recordedReads{commit: commit, hour: 200, headRevision: 30, progress: 12, records: []sourcedRecord{otherRecord(9, 1, 12, 2)}}, syncs},
		{"43 a head the source has not passed, not due once it lands", recordedReads{commit: commit, hour: 50, headRevision: 30, progress: 14, records: faulted}, waits},
		{"43 progress of the epoch before the bucket's restore proves nothing", recordedReads{commit: commitPosition{origin: "bucket-2", revision: 10}, hour: 200, progress: 40, bucket: []link{restore(2, "bucket-2", "bucket-1", -5, true, 0)}, records: []sourcedRecord{otherRecord(9, 1, 40, -6)}}, waits},
		{"43 a change of a stream the chain does not order", recordedReads{commit: commit, hour: 200, source: 3, headRevision: 8, bucket: twoOfOneSnapshot(), records: []sourcedRecord{changeRecord(5, 1, 40, 1, "bucket-unknown"), otherRecord(9, 2, 20, 20)}}, waits},
		{"43 an earlier epoch's record stored after a restore of ENVOY_NOTIFICATIONS is ignored", recordedReads{commit: commit, hour: 103, source: 2, notifications: notificationsRestored, syncLanded: true, records: []sourcedRecord{otherRecord(22, 1, 5, 31), otherRecord(23, 2, 31, 31.5)}}, due},
		{"43 the retirement's own record stored after a restore of ENVOY_NOTIFICATIONS by an earlier epoch's source is ignored", recordedReads{commit: commit, hour: 103, source: 2, notifications: notificationsRestored, syncLanded: true, records: []sourcedRecord{changeRecord(22, 1, 10, 40, "bucket-1"), otherRecord(23, 2, 31, 40.5)}}, due},
		{"43 an earlier epoch's record stored after a bucket restore dates the head", recordedReads{commit: commit, hour: 73, source: 2, bucket: []link{restore(2, "bucket-2", "bucket-1", 0, false, 0)}, records: []sourcedRecord{otherRecord(8, 2, 9, 0.5), changeRecord(9, 1, 10, 24, "bucket-1")}}, waits},

		{"44a the record in force removed while its head is young", recordedReads{commit: commit, hour: 2, unlisted: true, records: afterRemoval}, faultWaits},
		{"44a the same head at 71 hours", recordedReads{commit: commit, hour: 71, unlisted: true, records: afterRemoval}, faultWaits},
		{"44a the same head over 72 hours old", recordedReads{commit: commit, hour: 73, records: afterRemoval}, due},
		{"44a a young head that the source has not passed", recordedReads{commit: commit, hour: 2, unlisted: true, progress: 9, records: afterRemoval}, waits},
		{"44a a young head whose record had not landed before a restore of the bucket", recordedReads{commit: commit, hour: 2, unlisted: true, source: 2, progress: 40, bucket: restoredThrough(restore(2, "bucket-2", "bucket-1", 1, false, 5), 10), records: afterRemoval}, waits},
		{"44a a young head written after a restore of the bucket", recordedReads{commit: commitPosition{origin: "bucket-2", revision: 11}, hour: 2, unlisted: true, source: 2, progress: 40, bucket: restoredThrough(restore(2, "bucket-2", "bucket-1", -1, true, 0), 10), records: afterRemoval}, faultWaits},
		{"44a a young head written before a restore of ENVOY_NOTIFICATIONS", recordedReads{commit: commit, hour: 2, unlisted: true, source: 2, notifications: notificationsRestored, afterRestore: 1, records: []sourcedRecord{otherRecord(19, 1, 9, -1), otherRecord(21, 2, 12, 1)}}, syncs},
		{"44a a young head, with nothing stored since a restore of ENVOY_NOTIFICATIONS", recordedReads{commit: commit, hour: 2, unlisted: true, source: 2, progress: 12, notifications: notificationsRestored, records: []sourcedRecord{otherRecord(19, 1, 9, -1)}}, syncs},
		{"44a a young head written after a restore of ENVOY_NOTIFICATIONS", recordedReads{commit: commit, hour: 2, unlisted: true, source: 2, notifications: notificationsRestored, afterRestore: -1, records: []sourcedRecord{otherRecord(21, 2, 9, -1), otherRecord(23, 2, 12, 1)}}, retirementDecision{fault: true, fallback: true}},
		{"44a a young head, with a sync landed since a restore of ENVOY_NOTIFICATIONS", recordedReads{commit: commit, hour: 2, unlisted: true, source: 2, notifications: notificationsRestored, syncLanded: true, afterRestore: 1, records: []sourcedRecord{otherRecord(19, 1, 9, -1), otherRecord(21, 2, 12, 1)}}, waits},
		{"44a a young head with ENVOY_NOTIFICATIONS restored under the reads", recordedReads{commit: commit, hour: 2, unlisted: true, records: afterRemoval, again: func(i *retirementIdentities) { i.notifications = "notifications-2" }}, waits},
		{"44a a record that landed late removed with no earlier record held", recordedReads{commit: commit, hour: 73, records: []sourcedRecord{otherRecord(6, 1, 12, 72.5)}}, due},
		{"44b a copy removed after a restore of ENVOY_NOTIFICATIONS, under the hold", recordedReads{commit: commit, hour: 71, source: 2, notifications: notificationsRestored, syncLanded: true, records: []sourcedRecord{otherRecord(21, 2, 9, 0), otherRecord(23, 2, 12, 25)}}, waits},
		{"44b a copy removed after a restore of ENVOY_NOTIFICATIONS, once the hold ends", recordedReads{commit: commit, hour: 73, source: 2, notifications: notificationsRestored, syncLanded: true, records: []sourcedRecord{otherRecord(23, 2, 12, 25)}}, due},
		{"44c a later change's record removed", recordedReads{commit: commit, hour: 6, source: 3, headRevision: 9, bucket: rolledBack(), records: []sourcedRecord{otherRecord(8, 1, 13, 4), lossMark(10, 3, 9, 5, "bucket-1", 10)}}, due},
		{"44d a late store removed, before the first restore's 72 hours", recordedReads{commit: commit, hour: 71, source: 3, headRevision: 9, bucket: []link{restore(2, "bucket-2", "bucket-1", 0, false, 0), restore(3, "bucket-3", "bucket-2", 25, false, 0)}, records: []sourcedRecord{lossMark(9, 2, 9, 0, "bucket-1", 10), lossMark(12, 3, 9, 25, "bucket-1", 10)}}, waits},
		{"44d a late store removed, after the first restore's 72 hours", recordedReads{commit: commit, hour: 73, source: 3, headRevision: 9, bucket: []link{restore(2, "bucket-2", "bucket-1", 0, false, 0), restore(3, "bucket-3", "bucket-2", 25, false, 0)}, records: []sourcedRecord{lossMark(12, 3, 9, 25, "bucket-1", 10)}}, due},
		{"44e the head of a young authority part is due, and the collector keeps it", recordedReads{commit: commit, hour: 73, records: []sourcedRecord{otherRecord(6, 1, 12, 72.5)}}, due},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := decideRetirement(row.in.reads(t), decisionDeleteAge); got != row.want {
				t.Errorf("the decision %d hours after the retirement is %+v; want %+v", int(row.in.hour), got, row.want)
			}
		})
	}
}

// The first record at or above a position is the one that reading every record in turn finds, at
// the first, a middle and the last record and past them all, in a number of reads that the records
// held, 4,096 of them two sequences apart, do not reach.
func TestTheFirstRecordAtOrAboveAPositionIsFoundByHalving(t *testing.T) {
	t.Parallel()
	const held = 4096
	for _, revision := range []uint64{1, 2, 3, held / 2, held - 1, held, held + 1} {
		reads := 0
		first, atOrAbove, err := sourceAround(1, 2*held, func(from uint64) (sourcedRecord, bool, error) {
			reads++
			next := (from + 1) / 2
			return sourcedRecord{seq: 2 * next, revision: next}, next <= held, nil
		}, func(r sourcedRecord) (int, bool) { return cmp.Compare(r.revision, revision), true })
		if err != nil || first == nil || first.revision != 1 {
			t.Fatalf("the first record held reads as %+v, %v; want revision 1", first, err)
		}
		switch {
		case revision == 1 || revision > held:
			if atOrAbove != nil {
				t.Errorf("the search for revision %d, with revision 1 the first held and %d the last, finds %+v; want none", revision, held, atOrAbove)
			}
		case atOrAbove == nil || atOrAbove.revision != revision:
			t.Errorf("the search for revision %d finds %+v", revision, atOrAbove)
		}
		if reads > 16 {
			t.Errorf("the search for revision %d among %d records made %d reads, want at most 16", revision, held, reads)
		}
	}
}

// The record after a gap counts as a later change's only where the decision takes it so: not one of
// the head's own commit, of an earlier change, of a change that the visible chain does not order, or
// one that an earlier epoch's source stored after the restore of ENVOY_NOTIFICATIONS that ended it.
func TestARecordReplacesARetirementOnlyWhereTheDecisionTakesItSo(t *testing.T) {
	t.Parallel()
	bucketRestore := []listenerwire.RecoveryLink{{To: "bucket-2", Epoch: 2, ReplacedStreamID: "bucket-1", StartedAt: decisionHour(5)}}
	for _, row := range []struct {
		name   string
		reads  recordedReads
		record sourcedRecord
		want   bool
	}{
		{"a later change of the same bucket", recordedReads{commit: commitPosition{"bucket-1", 10}}, changeRecord(7, 1, 11, 1, "bucket-1"), true},
		{"a change of the bucket restored since", recordedReads{commit: commitPosition{"bucket-1", 10}, bucket: bucketRestore, source: 2}, changeRecord(7, 2, 9, 6, "bucket-2"), true},
		{"the head's own commit", recordedReads{commit: commitPosition{"bucket-1", 10}}, changeRecord(7, 1, 10, 1, "bucket-1"), false},
		{"an earlier change", recordedReads{commit: commitPosition{"bucket-1", 10}}, changeRecord(7, 1, 9, -1, "bucket-1"), false},
		{"a change the chain does not order", recordedReads{commit: commitPosition{"bucket-0", 10}, bucket: bucketRestore, source: 2}, changeRecord(7, 1, 11, 1, "bucket-1"), false},
		{
			"a later change stored late",
			recordedReads{commit: commitPosition{"bucket-1", 10}, notifications: []listenerwire.RecoveryLink{{To: "notifications-2", RestoredThrough: 6}}, source: 2},
			changeRecord(7, 1, 11, 1, "bucket-1"), false,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := row.reads.reads(t).replacedBy(row.record); got != row.want {
				t.Errorf("replacedBy(%+v) = %t, want %t", row.record, got, row.want)
			}
		})
	}
}

// The record of the registration that a head names has left ENVOY_NOTIFICATIONS once the stream
// begins after it. Where a restore cut that record, it lands again, so it has left only once the
// stream begins after the first sequence stored since the restore, and not while none is.
func TestARegistrationsRecordHasLeftOnlyWithEachPlaceItCanLandAt(t *testing.T) {
	t.Parallel()
	const registeredAt = 40
	pair := func(identity string) *native.ContextRetirementPair {
		digest, err := native.RegistrationStream(identity)
		if err != nil {
			t.Fatal(err)
		}
		return &native.ContextRetirementPair{Stream: digest, Seq: registeredAt}
	}
	for _, row := range []struct {
		name            string
		restoredThrough uint64
		first, last     uint64
		left            bool
	}{
		{"held", 0, 40, 60, false},
		{"aged out", 0, 41, 60, true},
		{"kept by a restore and held", 50, 40, 60, false},
		{"kept by a restore and aged out", 50, 41, 60, true},
		{"cut by a restore with nothing stored after it", 30, 31, 30, false},
		{"cut by a restore whose first message after it is held", 30, 31, 60, false},
		{"cut by a restore that is no longer recent", 30, 32, 60, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			status := bus.StreamStatus{ID: "notifications-1", FirstSequence: row.first, LastSequence: row.last}
			if row.restoredThrough != 0 {
				record, err := listenerwire.EncodeCatchup(listenerwire.CatchupRecoveryRecord{RecoveryID: "restore", PreviousStreamID: "notifications-1", StreamID: "notifications-2", RestoredThrough: row.restoredThrough})
				if err != nil {
					t.Fatal(err)
				}
				status.ID, status.Metadata = "notifications-2", map[string]string{listenerwire.CatchupRecoveryMetadataPrefix + "notifications-2": string(record)}
			}
			h := head{value: &listenerwire.CatchupContextHead{}}
			h.value.Registration.ContextRetirementPair = pair("notifications-1")
			err := h.registrationLeft(status)
			if row.left != (err == nil) || err != nil && !errors.Is(err, errReadMissPersisting) {
				t.Errorf("registrationLeft from %d = %v, want it left %t, and else a persisting miss", row.first, err, row.left)
			}
		})
	}
}
