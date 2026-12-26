//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The retirement decision of R7 on the rig of (26), a test or more for each lettered case of (43), on
// a retirementRig's clock: a retirement lands at hour 0 where a case names no other. The bucket's
// recovery records are the test's, in the forms that storage's restore writes.

// The head subject holds no record, and the first record of the source held is past the commit's
// position: the retirement's own record left by age, so the head goes in that pass, which counts no
// fault. An hour before, that record is still held and dates the retirement without a read of the
// source's positions, by the server's time alone: a replica whose clock is an hour ahead keeps it too.
func TestTheRetirementDecisionDatesARetiredHead43a(t *testing.T) {
	for _, ahead := range []time.Duration{0, time.Hour} {
		t.Run(fmt.Sprintf("the replica's clock ahead by %s", ahead), func(t *testing.T) {
			s := newRetirementRig(t, -1, 0)
			s.ahead = ahead
			s.start(1)
			c := s.register(0)
			s.at(0)
			s.retireLanded(c)
			s.at(1)
			s.sync()
			sourceReads := 0
			defer s.answers(func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				if read.Stream == bus.Stream && read.Subject == native.ContextPrefix+">" && read.Seq != 0 {
					sourceReads++
				}
				return leader()
			})()
			s.keeps(71, 71.5)
			if sourceReads != 0 {
				t.Fatalf("the passes read %d source positions while the retirement's own record dates it, want none", sourceReads)
			}
			s.at(72.4)
			s.holdsNoRecord(c)
			s.goes(c, 72.5)
			s.counted(0)
		})
	}
}

// A restore of the bucket 71 hours after the retirement, whose sync completed, or failed with the
// snapshot taken after the source passed the commit, which landed_through shows. The restore's facts
// show the commit landed, so the head goes by hour 74 though the retirement's own record has left,
// and though the failed sync leaves a loss mark on the head whose record is young.
func TestTheRetirementDecisionDatesARetiredHead43b(t *testing.T) {
	for _, run := range []struct {
		name   string
		form   func(through uint64) restoreForm
		marked bool
	}{
		{"the sync completed", func(uint64) restoreForm { return syncCompleted }, false},
		{"the sync failed after the source passed the commit", landedThrough, true},
	} {
		t.Run(run.name, func(t *testing.T) {
			s := newRetirementRig(t, -1, 1)
			c := s.register(0)
			s.at(0)
			s.retireLanded(c)
			s.at(70)
			through := s.sync()
			snapshot := snapshotBucket(t, s.r)
			s.at(71)
			s.restoreBucket(snapshot, run.form(through))
			if marked := s.r.writer.Head(c.sid, c.ctx).Value.Lost != ""; marked != run.marked {
				t.Fatalf("the restore left a loss mark on the head: %t, want %t", marked, run.marked)
			}
			s.keeps(71.5)
			s.goes(c, 72.5)
			s.counted(0)
		})
	}
}

// The restore of (43b) with a failed sync whose snapshot's progress is below the commit's revision,
// and one whose snapshot carries no progress. Nothing shows the commit landed, though the source
// stored a later record of the same stream, so the head is due 72 hours after the restore's
// started_at and never before.
func TestTheRetirementDecisionDatesARetiredHead43b1(t *testing.T) {
	for _, progress := range []bool{true, false} {
		t.Run(fmt.Sprintf("the snapshot carries a progress %t", progress), func(t *testing.T) {
			s := newRetirementRig(t, -1, 1)
			c := s.register(0)
			s.at(0)
			retired := s.retireLanded(c)
			s.at(70)
			s.sync()
			snapshot := snapshotBucket(t, s.r)
			s.at(71)
			if progress {
				s.restoreBucket(snapshot, landedThrough(retired.Revision-1))
			} else {
				s.restoreBucket(snapshot)
			}
			s.keeps(71.5, 74, 142.9)
			s.goes(c, 143.1)
			s.counted(0)
		})
	}
}

// Two restores of the bucket from one snapshot, 10 and 20 hours after the retirement: the first's
// sync failed with the snapshot's progress below the commit, the second's completed. The first
// replaced the stream the commit was written in, so it alone decides, and the head is due 72 hours
// after its started_at, never within 72 hours of the commit, whether or not a stopped source left
// the commit without a record. With the first record cut from the chain, the head is dated from the
// second's started_at.
func TestTheRetirementDecisionDatesARetiredHead43b2(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		for _, cut := range []bool{false, true} {
			t.Run(fmt.Sprintf("the source stopped %t, the first record cut %t", stopped, cut), func(t *testing.T) {
				s, c, _ := restoredTwiceFromOneSnapshot(t, stopped, cut)
				due := 82.0
				if cut {
					due = 92
				}
				s.keeps(21, 73, due-0.1)
				s.goes(c, due+0.1)
				s.counted(0)
			})
		}
	}
}

// restoredTwiceFromOneSnapshot is the schedule of (43b2) and (43b5) through its second restore: a
// context retired at hour 0, with the source stopped before where stopped, and the bucket restored
// from one snapshot at hour 10, its sync failed, and at hour 20, its sync completed and every
// revision of the stream it replaced landed, or, where cut, over a replaced stream that does not
// answer, whose chain it loses. It returns the context and the retirement as it was committed.
func restoredTwiceFromOneSnapshot(t *testing.T, stopped, cut bool) (*retirementRig, *contextClient, catchuptest.StoredHead) {
	t.Helper()
	s := newRetirementRig(t, -1, 1)
	c := s.register(0)
	if stopped {
		pauseHeadSource(t, s.r, 1)
	}
	s.at(0)
	retired := s.retire(c)
	if !stopped {
		s.landed(c.contextSubject(), retired.Revision)
	}
	snapshot := snapshotBucket(t, s.r)
	s.at(10)
	s.restoreBucket(snapshot, landedThrough(retired.Revision-1))
	s.at(12)
	through := s.sync()
	s.at(20)
	if cut {
		s.restoreBucket(snapshot, cutsTheChain)
	} else {
		s.restoreBucket(snapshot, syncCompleted, landedThrough(through))
	}
	s.sync()
	return s, c, retired
}

// A retirement that the live bucket replaced while the source was stopped, so that the source skips
// it and stores the change that replaced it, restored from a snapshot that holds it with a failed
// sync: its commit is unproved, though the source passed its revision, and the named exception dates
// it from the restore's started_at, while the later change's record is held and after it has left.
// The later change's record names the skipped one, which counts no read miss where a record of the
// context's registration, 2 hours old, is still held before it.
func TestTheRetirementDecisionDatesARetiredHead43b3(t *testing.T) {
	for _, registered := range []float64{-100, -2} {
		t.Run(fmt.Sprintf("registered at hour %v", registered), func(t *testing.T) {
			s := newRetirementRig(t, registered, 1)
			c := s.register(0)
			s.at(-1)
			pauseHeadSource(t, s.r, 1)
			s.at(0)
			retired := s.retire(c)
			snapshot := snapshotBucket(t, s.r)
			s.at(0.5)
			replaced := s.commit(c, newChangeID(), listenerwire.CatchupChangeRegistration)
			resumeAfterHeadReplacement(t, s.r, 1, replaced.Revision)
			s.landed(c.contextSubject(), replaced.Revision)
			s.skipped(c, retired.Revision)
			s.at(4)
			s.sync()
			s.at(5)
			s.restoreBucket(snapshot, landedThrough(retired.Revision-1))
			s.keeps(20, 60)
			if held := s.r.writer.Records(c.sid, c.ctx)[0].Revision < retired.Revision; held != (registered == -2) {
				t.Fatalf("at hour 60 a record of the registration of hour %v is held: %t", registered, held)
			}
			s.keeps(73.5, 76.9)
			s.goes(c, 77.1)
			s.counted(0)
			s.missed(0)
		})
	}
}

// A retirement whose own record a store fault removed, on a head subject where the source skipped an
// earlier registration and stored the one that replaced it, before the retirement: the gap before a
// record of an earlier change is a persisting read miss at each pass, which decides nothing and
// counts no fault.
func TestARecordOfAnEarlierChangeThatNamesASkippedOneIsAReadMiss(t *testing.T) {
	s := newRetirementRig(t, -3, 1)
	c := s.register(0)
	s.at(-2)
	pauseHeadSource(t, s.r, 1)
	skipped := s.commit(c, newChangeID(), listenerwire.CatchupChangeRegistration)
	s.at(-1)
	replaced := s.commit(c, newChangeID(), listenerwire.CatchupChangeRegistration)
	resumeAfterHeadReplacement(t, s.r, 1, replaced.Revision)
	s.landed(c.contextSubject(), replaced.Revision)
	s.skipped(c, skipped.Revision)
	s.at(0)
	retired := s.retireLanded(c)
	s.at(1)
	s.sync()
	s.storeFault(c, retired.Value.Change.ID)
	s.keeps(20)
	s.counted(0)
	s.missed(1)
	s.keeps(60)
	s.counted(0)
	s.missed(2)
}

// A restore of the bucket that lands between the decision's first reads and its reads again, with
// and without a loss mark on the head: the pass decides nothing, over a head that those first reads
// find due and over one whose own record a store fault removed, and counts no fault.
func TestTheRetirementDecisionDatesARetiredHead43b4(t *testing.T) {
	for _, marked := range []bool{false, true} {
		for _, faulted := range []bool{false, true} {
			t.Run(fmt.Sprintf("a loss mark %t, a store fault %t", marked, faulted), func(t *testing.T) {
				crossedDecision(t, faulted, func(s *retirementRig, c *contextClient) {
					identity, boundary, epoch := s.r.writer.ContextRecordsIdentity(), s.bucketLast(), s.detachSource()
					if marked {
						s.markLoss(c, false)
					}
					writeBucketRecords(t, s.r, s.restoreRecord(identity, identity, boundary, epoch, syncCompleted))
					catchuptest.AttachHeadSource(t, s.r.cluster, epoch, boundary+1)
				})
			})
		}
	}
}

// crossedDecision runs the steps of one pass over a retired head with restore made in the step that
// decides, at its first read of the source's records, after the decision's first reads and its read
// of the head subject to a proved end, and fails t unless the pass decides nothing after it and
// counts no fault. Without restore the fourth step
// would find the head due, or, where faulted, the third would count the store fault that removed the
// retirement's record.
func crossedDecision(t *testing.T, faulted bool, restore func(s *retirementRig, c *contextClient)) {
	t.Helper()
	s := newRetirementRig(t, -1, 1)
	c := s.register(0)
	s.at(0)
	retired := s.retireLanded(c)
	s.at(1)
	s.sync()
	deciding := 2
	if faulted {
		s.storeFault(c, retired.Value.Change.ID)
		deciding = 1
		s.at(3)
	} else {
		s.at(72.5)
	}
	ctx := testnats.Context(t)
	p, err := passCollector(s.replicas[0]).ScanContext(ctx, c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	crossed, last := false, uint64(0)
	for n, step := range []func(context.Context) error{p.Prove, p.Fallback, p.Collect, p.DeleteHeads} {
		if n == deciding {
			defer s.answers(func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				if !crossed && read.Stream == bus.Stream && read.Subject == native.ContextPrefix+">" && read.Seq != 0 {
					crossed = true
					restore(s, c)
					last = s.bucketLast()
				}
				return leader()
			})()
		}
		if err := step(ctx); err != nil && n < deciding {
			t.Fatalf("step %d, before the restore: %v", n+2, err)
		}
	}
	if !crossed {
		t.Fatal("the step that decides read none of the source's records")
	}
	s.decidedNothing("the pass that the restore crossed", last)
	s.counted(0)
}

// Two restores of the bucket from one snapshot, the first's sync failed and the second's completed,
// over a commit the source never stored: both records name the snapshot's identity as their
// previous_stream_id, and only the first's replaced_stream_id names the commit's origin, so the
// first decides, and the head stays through 72 hours from the commit and from that restore's start.
func TestTheRetirementDecisionDatesARetiredHead43b5(t *testing.T) {
	s, c, retired := restoredTwiceFromOneSnapshot(t, true, false)
	records, origin := s.bucketRecords(), retired.Value.Change.Identity.Origin
	if len(records) != 2 || records[0].PreviousStreamID != origin || records[1].PreviousStreamID != origin || records[0].ReplacedStreamID != origin || records[1].ReplacedStreamID == origin {
		t.Fatalf("the bucket holds the records %+v, want two of one snapshot of %s, the first alone replacing it", records, origin)
	}
	s.keeps(21, 71.9, 81.9)
	s.goes(c, 82.1)
	s.counted(0)
}

// A restore of the bucket 76 hours after an earlier one, with every replica stopped from hour 2 to
// hour 80. The earlier record is older than the 74 hours a chain keeps and stays as the newest one
// past them, so it places the record its generation's source stored at hour 9, and the head goes in
// the first pass after the return.
func TestTheRetirementDecisionDatesARetiredHead43b6(t *testing.T) {
	s := newRetirementRig(t, -4, 1)
	c := s.register(0)
	s.at(-2)
	s.restoreBucket(snapshotBucket(t, s.r), syncCompleted)
	s.at(0)
	s.retireLanded(c)
	s.at(2)
	s.stop()
	s.at(9)
	s.sync()
	s.at(74)
	s.restoreBucket(snapshotBucket(t, s.r), syncCompleted)
	s.at(75)
	s.sync()
	s.at(80)
	s.start(1)
	s.goes(c, 80.1)
	s.counted(0)
}

// The source stopped from an hour before the retirement to 70 hours after it: the record that the
// source stores then dates the retirement, so the head goes no earlier than hour 142, though its own
// write is more than 72 hours old from hour 72.
func TestTheRetirementDecisionDatesARetiredHead43c(t *testing.T) {
	s := newRetirementRig(t, -2, 1)
	c := s.register(0)
	s.at(-1)
	pauseHeadSource(t, s.r, 1)
	s.at(0)
	retired := s.retire(c)
	s.keeps(1, 69.9)
	s.at(70)
	resumeHeadSource(t, s.r, 1)
	s.landed(c.contextSubject(), retired.Revision)
	s.keeps(72.5, 141.9)
	s.goes(c, 142.1)
	s.counted(0)
}

// A restore of ENVOY_NOTIFICATIONS ten hours after the retirement that keeps the retirement's
// record, one that drops it and whose source stores a later copy, and two that drop it with the
// commit's revision at or below the restore's start, so that no copy comes, the second from an
// archive that the registration's records had left too, so that the head subject lists nothing under
// the young head. The first pass after each puts a sync, though the run that keeps the record put
// h.sync 36 minutes before: the copy of that one carries the epoch before the restore's and proves
// nothing. Where no copy comes the stream has stored nothing since the restore, and the pass puts its
// sync without waiting for a record. In the last run a restore of the bucket follows before any pass,
// and the sync that its epoch's source then copies counts, being of a later epoch than the restore's,
// so no pass puts another. The head then waits until the first record stored after the restore, the
// copy or the sync's, has left by age, and goes in the next pass.
func TestTheRetirementDecisionDatesARetiredHead43d(t *testing.T) {
	for _, run := range []struct {
		name                   string
		registered, archivedAt float64
		copied, sync           bool
	}{
		{"the restore keeps the record", -1, 9.6, false, true},
		{"the restore drops the record and its source stores a copy", -1, -0.5, true, false},
		{"the restore drops the record at or below its start", -1, -0.5, false, false},
		{"the restore drops the record, and the registration's had left", -100, -0.5, false, false},
	} {
		t.Run(run.name, func(t *testing.T) {
			s := newRetirementRig(t, run.registered, 1)
			c := s.register(0)
			var archive testnats.StreamSnapshot
			if run.archivedAt < 0 {
				s.at(run.archivedAt)
				archive = notificationsArchive(t, s.r)
			}
			s.at(0)
			retired := s.retireLanded(c)
			if run.sync {
				s.at(9.5)
				s.sync()
			}
			if run.archivedAt > 0 {
				s.at(run.archivedAt)
				archive = notificationsArchive(t, s.r)
			}
			s.at(10)
			from := s.bucketLast() + 1
			if run.copied {
				from = retired.Revision
			}
			s.restoreNotifications(archive, from)
			if run.copied {
				s.landed(c.contextSubject(), retired.Revision)
			} else if stored := s.storedSinceTheRestore(); stored != 0 {
				t.Fatalf("%s stored %d messages since its restore, want none before the first pass", bus.Stream, stored)
			}
			before := syncPut(t, s.r)
			s.keeps(10.1)
			if syncPut(t, s.r) == before {
				t.Fatalf("the first pass after the restore put no sync over h.sync at %d, no copy of which carries the restore's epoch", before)
			}
			s.keeps(72.5, 81.9)
			s.goes(c, 82.5)
			s.counted(0)
		})
	}
	t.Run("a restore of the bucket follows, whose source copies a sync", func(t *testing.T) {
		s := newRetirementRig(t, -1, 1)
		c := s.register(0)
		s.at(0)
		s.retireLanded(c)
		s.at(9.6)
		archive := notificationsArchive(t, s.r)
		s.at(10)
		s.restoreNotifications(archive, s.bucketLast()+1)
		s.at(10.2)
		s.restoreBucket(snapshotBucket(t, s.r), syncCompleted)
		s.at(10.3)
		put := s.sync()
		s.keeps(12)
		if found := syncPut(t, s.r); found != put {
			t.Fatalf("the pass put a sync at %d over the one at %d, which has a copy in the later epoch that the bucket's restore began", found, put)
		}
		s.keeps(72.5, 82.2)
		s.goes(c, 82.5)
		s.counted(0)
	})
}

// storedSinceTheRestore is how many messages ENVOY_NOTIFICATIONS has stored since its latest restore.
func (s *retirementRig) storedSinceTheRestore() uint64 {
	s.t.Helper()
	status, err := s.operator().StreamStatus(testnats.Context(s.t), bus.Stream, "")
	if err != nil {
		s.t.Fatal(err)
	}
	chain, err := listenerwire.DecodeRecoveryChain(bus.Stream, status.ID, status.Metadata)
	if err != nil {
		s.t.Fatal(err)
	}
	restore, restored := chain.Restore()
	if !restored {
		s.t.Fatalf("%s holds no restore that gave it the identity %s", bus.Stream, status.ID)
	}
	return status.LastSequence - restore.RestoredThrough
}

// Two replicas pass together every half hour for three hours after a restore of ENVOY_NOTIFICATIONS
// whose source is stopped, as in (26o). The h.sync they find first has a copy of the epoch before
// the restore's alone, so the first round stores one sync though that h.sync is half an hour old.
// The sync then has no copy, and the passes wait for it under the hour's skip window: they store at
// most one in each hour more. Once the source stores the last, the passes take it and put none.
func TestTheRetirementDecisionDatesARetiredHead43dSourceStopped(t *testing.T) {
	s := newRetirementRig(t, -1, 2)
	c := s.register(0)
	s.at(0)
	s.retireLanded(c)
	s.keeps(9.4)
	s.at(9.5)
	s.sync()
	s.at(9.6)
	archive := notificationsArchive(t, s.r)
	s.at(10)
	s.restoreNotifications(archive, s.bucketLast()+1)
	pauseHeadSource(t, s.r, 2)
	for round, want := range []uint64{1, 0, 0, 1, 0, 0, 1} {
		hour := 10.1 + 0.5*float64(round)
		s.at(hour)
		before := s.bucketLast()
		s.passTogether()
		if stored := s.bucketLast() - before; stored != want {
			t.Fatalf("the two passes at hour %v stored %d syncs, want %d", hour, stored, want)
		}
		s.decidedNothing(fmt.Sprintf("the two passes at hour %v", hour), before)
	}
	resumeHeadSource(t, s.r, 2)
	s.landed(native.ContextSyncSubject, syncPut(t, s.r))
	before := s.bucketLast()
	s.keeps(13.3)
	if last := s.bucketLast(); last != before {
		t.Fatalf("the passes that found a copy in the restore's epoch wrote the bucket from %d to %d, want nothing put", before, last)
	}
	s.counted(0)
}

// passTogether runs a pass of each replica at once, each replica's put on h.sync withheld at its
// pinned proxy until every pass holds one or has ended without one, so the passes read one h.sync.
func (s *retirementRig) passTogether() {
	s.t.Helper()
	held, done := make([]*testnats.Withheld, len(s.replicas)), make([]chan error, len(s.replicas))
	for n, a := range s.replicas {
		s.watch(a)
		held[n], done[n] = a.pinned.Withhold(native.ContextSyncKeySubject, ""), make(chan error, 1)
	}
	for n, a := range s.replicas {
		go func() {
			done[n] <- passCollector(a).Pass(context.WithValue(testnats.Context(s.t), casePass{}, true))
		}()
	}
	ended := make([]bool, len(s.replicas))
	for n := range s.replicas {
		select {
		case <-held[n].Held():
		case err := <-done[n]:
			ended[n] = true
			if err != nil {
				s.t.Fatal(err)
			}
		case <-testnats.Context(s.t).Done():
			s.t.Fatal("a pass neither put h.sync nor ended")
		}
	}
	for n := range s.replicas {
		held[n].Release()
	}
	for n, a := range s.replicas {
		if ended[n] {
			continue
		}
		if err := testwait.Receive(s.t, "replica "+a.name+"'s pass", done[n]); err != nil {
			s.t.Fatal(err)
		}
	}
}

// A late copy of the h.sync that a pass finds after a restore of ENVOY_NOTIFICATIONS, of the epoch
// before the restore's, whose source an operator removed only then. Where the sync has a copy in the
// restore's epoch too, stored before the late one, the pass takes that sync and puts no new one;
// where the late copy is its only one, it proves nothing and the pass puts a new one, though the
// sync is half an hour old. The head goes as after any such restore.
func TestTheRetirementDecisionDatesARetiredHead43dLateCopy(t *testing.T) {
	for _, copied := range []bool{true, false} {
		t.Run(fmt.Sprintf("the sync has a copy in the restore's epoch %t", copied), func(t *testing.T) {
			s := newRetirementRig(t, -1, 1)
			c := s.register(0)
			s.at(0)
			s.retireLanded(c)
			s.at(9.5)
			s.sync()
			s.at(9.6)
			archive := notificationsArchive(t, s.r)
			earlier := s.r.streamInfo(bus.Stream).Config.Sources
			pauseHeadSource(t, s.r, 1)
			syncNow(t, s.r)
			put := syncPut(t, s.r)
			s.at(10)
			s.restoreNotifications(archive, s.bucketLast()+1)
			if copied {
				s.at(10.05)
				put = s.sync()
			}
			s.storesLate(earlier, native.ContextSyncSubject, put)
			s.keeps(10.1)
			found := syncPut(t, s.r)
			if (found == put) != copied {
				t.Fatalf("the pass found h.sync at %d and left it at %d; want a new sync put %t", put, found, !copied)
			}
			if !copied {
				s.landed(native.ContextSyncSubject, found)
			}
			s.keeps(72.5, 81.9)
			s.goes(c, 82.5)
			s.counted(0)
		})
	}
}

// storesLate gives ENVOY_NOTIFICATIONS the source earlier of the first epoch, which is paused,
// beside the current one, as an operator who removes it late leaves it, until it has stored its
// record of subject at revision, the newest of subject then, and takes it off again.
func (s *retirementRig) storesLate(earlier []*jetstream.StreamSource, subject string, revision uint64) {
	s.t.Helper()
	current := s.r.streamInfo(bus.Stream).Config
	sources := func(sources []*jetstream.StreamSource) {
		config := current
		config.Sources = sources
		if _, err := s.r.js.UpdateStream(testnats.Context(s.t), config); err != nil {
			s.t.Fatal(err)
		}
	}
	sources(slices.Concat(current.Sources, earlier))
	resumeHeadSource(s.t, s.r, 1)
	want := contextstate.SourceOrigin{Revision: revision, ConsumerHash: contextstate.SourceHash(catchuptest.HeadSourceConsumer(1))}
	testwait.Until(s.t, fmt.Sprintf("the first epoch's source to store its record of %s at %d last", subject, revision), func() (string, bool) {
		msg, err := s.operator().LastBySubject(testnats.Context(s.t), bus.Stream, subject)
		if errors.Is(err, bus.ErrNoMessage) {
			return "no record", false
		}
		if err != nil {
			s.t.Fatal(err)
		}
		origin, ok := contextstate.ReadSourceOrigin(headerValueOf(msg.Header, "Nats-Stream-Source"), catchuptest.ContextRecordsStream, "")
		return fmt.Sprintf("%+v at %d", origin, msg.Sequence), ok && origin == want
	})
	pauseHeadSource(s.t, s.r, 1)
	sources(current.Sources)
}

// A retirement that the first epoch's source, stopped before it, stores only ten hours after a
// restore of ENVOY_NOTIFICATIONS ended that epoch, since an operator removed that source only then.
// The decision passes over the late record: as the retirement's own it does not date the head, and
// as the first record of the source held, once the restore's have left, it does not keep the head
// waiting. The head goes once the first record stored after the restore has left by age.
func TestTheRetirementDecisionDatesARetiredHead43dLateRecord(t *testing.T) {
	s := newRetirementRig(t, -1, 1)
	c := s.register(0)
	s.at(-0.5)
	archive := notificationsArchive(t, s.r)
	earlier := s.r.streamInfo(bus.Stream).Config.Sources
	pauseHeadSource(t, s.r, 1)
	s.at(0)
	retired := s.retire(c)
	s.at(10)
	s.restoreNotifications(archive, s.bucketLast()+1)
	s.keeps(10.1)
	s.landed(native.ContextSyncSubject, syncPut(t, s.r))
	s.at(20)
	s.storesLate(earlier, c.contextSubject(), retired.Revision)
	s.at(21)
	s.sync()
	s.keeps(21.1, 72.5, 81.9)
	s.goes(c, 82.5)
	s.counted(0)
}

// Every replica stopped from the retirement until 80 hours after it, while the source goes on: the
// head goes in the first pass on the return, which counts no fault. A return at hour 71 finds the
// retirement's record, and the head stays until hour 72.
func TestTheRetirementDecisionDatesARetiredHead43e(t *testing.T) {
	for _, returned := range []float64{80, 71} {
		t.Run(fmt.Sprintf("back at hour %v", returned), func(t *testing.T) {
			s := newRetirementRig(t, -1, 1)
			c := s.register(0)
			s.at(0)
			s.retireLanded(c)
			s.stop()
			s.at(9)
			s.sync()
			s.at(returned)
			s.start(1)
			if returned < 72 {
				s.keeps(returned+0.1, 71.9)
				returned = 72
			}
			s.goes(c, returned+0.1)
			s.counted(0)
		})
	}
}

// A read of the head subject that fails, over a head that is due, and one that answers "no message"
// below the retirement's own record, which the leader's index still lists, so that the read does not
// prove its end, while an earlier and a later record of the source are held. Each pass decides
// nothing and counts no fault, and the next, whose reads answer, decides.
func TestTheRetirementDecisionDatesARetiredHead43g(t *testing.T) {
	t.Run("a read that fails", func(t *testing.T) {
		s := newRetirementRig(t, -1, 1)
		c := s.register(0)
		s.at(0)
		s.retireLanded(c)
		s.at(1)
		s.sync()
		failed := 0
		answered := s.answers(func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
			if read.Stream == bus.Stream && read.Subject == c.contextSubject() && read.Seq != 0 {
				failed++
				return bus.SubjectMessage{}, errors.New("the leader does not answer")
			}
			return leader()
		})
		s.keeps(72.5)
		answered()
		if failed == 0 {
			t.Fatal("the pass read none of the head subject")
		}
		s.goes(c, 72.6)
		s.counted(0)
	})
	t.Run("a read that does not prove its end", func(t *testing.T) {
		s := newRetirementRig(t, -1, 1)
		c := s.register(0)
		s.at(0)
		retired := s.retireLanded(c)
		own := s.landed(c.contextSubject(), retired.Revision)
		s.at(1)
		s.sync()
		missed := 0
		answered := s.answers(func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
			msg, err := leader()
			if read.Stream == bus.Stream && read.Subject == c.contextSubject() && err == nil && msg.Sequence == own {
				missed++
				return bus.SubjectMessage{}, noMessage
			}
			return msg, err
		})
		s.keeps(3)
		answered()
		if missed == 0 {
			t.Fatal("the pass read none of the retirement's own record")
		}
		s.counted(0)
		s.keeps(71.9)
		s.goes(c, 72.1)
		s.counted(0)
	})
}

// A retirement whose record aged out is retried at hour 80 under its change id, which commits it
// again with a new identity: the head is dated from that commit's own record, not from an older
// record of the same change id, which a collection record repeated at hour 9 and which expiry, that
// lags, still holds past 72 hours.
func TestTheRetirementDecisionDatesARetiredHead43h(t *testing.T) {
	s := newRetirementRig(t, -1, 1)
	c := s.register(0)
	s.at(0)
	first := s.retireLanded(c)
	s.at(9)
	repeat := *first.Value
	contextstate.NameRevisions(&repeat, first.Revision)
	repeat.Collect = &listenerwire.CatchupHeadCollect{Keys: 1}
	s.landed(c.contextSubject(), s.r.writer.WriteHead(c.sid, c.ctx, repeat, first.Revision))
	s.at(80)
	again := s.commit(c, first.Value.Change.ID, listenerwire.CatchupChangeRetirement)
	s.landed(c.contextSubject(), again.Revision)
	s.expiryLags = true
	s.keeps(81.5)
	s.expiryLags = false
	s.keeps(151.9)
	s.goes(c, 152.1)
	s.counted(0)
}

// A store fault removes the retirement's record six minutes after it lands, while an earlier record
// of the source is held, and the source stores its next record at hour 2. Each pass is one replica's,
// which counts the fault once for the retirement, whichever of its reads shows it: a pass that finds
// the earlier record beside the later one, one that finds the head subject empty under a head written
// less than 72 hours before, and one after the earlier record has left too all keep the head. While
// expiry lags and the earlier record is held, the head stays until 72 hours after the later one. In
// the last run the earlier record is of the bucket's stream before a restore and names a revision
// above the commit's.
func TestTheRetirementDecisionDatesARetiredHead43i(t *testing.T) {
	faulted := func(t *testing.T) (*retirementRig, *contextClient) {
		s := newRetirementRig(t, -2, 1)
		c := s.register(0)
		s.at(-1)
		s.sync()
		s.at(0)
		retired := s.retireLanded(c)
		s.at(0.1)
		s.storeFault(c, retired.Value.Change.ID)
		s.at(2)
		s.sync()
		s.keeps(3)
		s.counted(1)
		return s, c
	}
	t.Run("the earlier record leaves by age", func(t *testing.T) {
		s, c := faulted(t)
		s.at(70.8)
		s.holdsNoRecord(c)
		s.keeps(70.9)
		s.counted(1)
		s.keeps(71.5)
		s.counted(1)
	})
	t.Run("the earlier record is held", func(t *testing.T) {
		s, c := faulted(t)
		s.expiryLags = true
		s.keeps(73.9)
		s.goes(c, 74.1)
		s.counted(1)
	})
	t.Run("an earlier record of the stream before", func(t *testing.T) {
		s := newRetirementRig(t, -5, 1)
		c := s.register(0)
		snapshot := snapshotBucket(t, s.r)
		s.at(-4.5)
		s.sync()
		s.at(-3)
		earlier := s.sync()
		s.at(-2)
		s.restoreBucket(snapshot, syncCompleted)
		s.at(0)
		retired := s.retireLanded(c)
		if retired.Revision >= earlier {
			t.Fatalf("the retirement took revision %d, want one below %d, of the stream before", retired.Revision, earlier)
		}
		s.at(0.1)
		s.storeFault(c, retired.Value.Change.ID)
		s.at(2)
		s.sync()
		s.keeps(3)
		s.counted(1)
		s.at(68)
		s.holdsNoRecord(c)
		s.expiryLags = true
		s.keeps(73.9)
		s.goes(c, 74.1)
		s.counted(1)
	})
}

// A retired head replaced after the pass read its key and before the source, which was stopped, has
// passed its revision. The source then skips the retirement, stores the sync put after it and the
// change that replaced it, so the pass finds the retirement's revision passed with no record of it,
// and an earlier and a later record of the source held. It decides nothing and counts no fault while
// the later change's record is held, the first of its subject since the registration's has left, and
// where a store fault removes that record too, beside the registration's record or with the head
// subject left empty under the young head.
func TestTheRetirementDecisionDatesARetiredHead43j(t *testing.T) {
	for _, run := range []struct {
		registered float64
		removed    bool
	}{{-100, false}, {-2, true}, {-100, true}} {
		t.Run(fmt.Sprintf("registered at hour %v, the later change's record removed %t", run.registered, run.removed), func(t *testing.T) {
			s := newRetirementRig(t, run.registered, 1)
			c := s.register(0)
			s.at(-1)
			s.sync()
			pauseHeadSource(t, s.r, 1)
			s.at(0)
			retired := s.retire(c)
			syncNow(t, s.r)
			s.at(3)
			ctx := testnats.Context(t)
			p, err := passCollector(s.replicas[0]).ScanContext(ctx, c.sid, c.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := p.Prove(ctx); err != nil {
				t.Fatal(err)
			}
			later := newChangeID()
			replaced := s.commit(c, later, listenerwire.CatchupChangeRegistration)
			resumeAfterHeadReplacement(t, s.r, 1, replaced.Revision)
			s.landed(c.contextSubject(), replaced.Revision)
			s.skipped(c, retired.Revision)
			if run.removed {
				s.storeFault(c, later)
			}
			before := s.bucketLast()
			for _, step := range []func(context.Context) error{p.Fallback, p.Collect, p.DeleteHeads} {
				_ = step(ctx)
			}
			s.counted(0)
			s.decidedNothing("the pass whose head was replaced under it", before)
		})
	}
}

// The forms of the bucket's records that storage's restore writes: a chain union under a record that
// names the stream it replaced, with the sync completed and failed, a record that cuts the chain
// over the snapshot's records, and a chain trimmed by epoch, which keeps the newest record older than
// 74 hours and every record above it. Each decodes, the chain walk reads it, and the pass decides as
// (43b), (43l) and (43b6) say of that form.
func TestTheRetirementDecisionDatesARetiredHead43k(t *testing.T) {
	for _, run := range []struct {
		name string
		form func(through uint64) restoreForm
	}{
		{"a chain union, the sync completed", func(uint64) restoreForm { return syncCompleted }},
		{"a chain union, the sync failed", landedThrough},
	} {
		t.Run(run.name, func(t *testing.T) {
			s := newRetirementRig(t, -31, 1)
			first := s.r.writer.ContextRecordsIdentity()
			c := s.register(0)
			s.at(-30)
			s.restoreBucket(snapshotBucket(t, s.r), syncCompleted)
			s.at(0)
			s.retireLanded(c)
			s.at(70)
			through := s.sync()
			snapshot := snapshotBucket(t, s.r)
			s.at(71)
			s.restoreBucket(snapshot, run.form(through))
			s.walksThrough(first, 3, 2)
			s.keeps(71.5)
			s.goes(c, 72.5)
			s.counted(0)
		})
	}
	t.Run("a cut over the snapshot's records", func(t *testing.T) {
		s := newRetirementRig(t, -31, 1)
		first := s.r.writer.ContextRecordsIdentity()
		c := s.register(0)
		s.at(-30)
		s.restoreBucket(snapshotBucket(t, s.r), syncCompleted)
		s.at(0)
		s.retireLanded(c)
		s.at(5)
		s.restoreBucket(snapshotBucket(t, s.r), cutsTheChain)
		s.walksThrough(first, 3, 2)
		s.keeps(6, 73, 76.9)
		s.goes(c, 77.1)
		s.counted(0)
	})
	t.Run("a chain trimmed by epoch", func(t *testing.T) {
		s := newRetirementRig(t, -91, 1)
		c := s.register(0)
		s.at(-90)
		dropped := s.restoreBucket(snapshotBucket(t, s.r), syncCompleted)
		s.at(-2)
		s.restoreBucket(snapshotBucket(t, s.r), syncCompleted)
		s.at(0)
		s.retireLanded(c)
		s.at(9)
		s.sync()
		s.at(74)
		s.restoreBucket(snapshotBucket(t, s.r), syncCompleted)
		s.writeOnlyBucketRecords(s.bucketRecords()[1:]...)
		s.walksThrough(dropped.StreamID, 4, 3)
		s.at(75)
		s.sync()
		s.goes(c, 80)
		s.counted(0)
	})
}

// A visible record of the bucket whose epoch is above every visible cut and that lacks a field
// storage's restore writes: one that names the stream it replaced alone, one with a started_at that
// names neither that stream nor a cut, and the first of them above an older cut. The pass decides
// nothing, over a head that a build which passed over the missing field would collect, while the
// chain walk still reads the record. Where such a record lies between two cuts, the pass decides,
// dated from the newer; and where a restore from an older archive keeps it below that restore's own
// cut, dated from that cut.
func TestTheRetirementDecisionDatesARetiredHead43kOldForm(t *testing.T) {
	retiredUnder := func(t *testing.T) (*retirementRig, *contextClient, string) {
		s := newRetirementRig(t, -1, 1)
		c := s.register(0)
		s.at(0)
		s.retireLanded(c)
		s.at(5)
		s.sync()
		s.detachSource()
		s.attachSource(4, s.bucketLast()+1)
		return s, c, s.r.writer.ContextRecordsIdentity()
	}
	startedAt := func(s *retirementRig, hour float64) restoreForm {
		return func(record *listenerwire.CatchupBucketRecoveryRecord) {
			record.StartedAt = s.zero.Add(caseHours(hour)).UTC()
		}
	}
	noStart := func(record *listenerwire.CatchupBucketRecoveryRecord) { record.StartedAt = time.Time{} }
	t.Run("above every cut and between two", func(t *testing.T) {
		s, c, first := retiredUnder(t)
		boundary := s.bucketLast()
		oldForm := s.restoreRecord(first, first, boundary, 4, syncCompleted, noStart)
		separate := s.restoreRecord(first, "", boundary, 4, syncCompleted, startedAt(s, 0.5))
		cut := s.restoreRecord(first, "", boundary, 2, cutsTheChain, startedAt(s, 0.5))
		s.writeOnlyBucketRecords(oldForm)
		s.walksThrough(first, 4)
		s.keeps(73)
		s.writeOnlyBucketRecords(separate)
		s.walksThrough(first, 4)
		s.keeps(73.2)
		s.writeOnlyBucketRecords(cut, s.restoreRecord(cut.StreamID, cut.StreamID, boundary, 4, syncCompleted, noStart))
		s.walksThrough(first, 4, 2)
		s.keeps(73.4)
		between := s.restoreRecord(cut.StreamID, cut.StreamID, boundary, 3, syncCompleted, noStart)
		s.writeOnlyBucketRecords(cut, between, s.restoreRecord(between.StreamID, "", boundary, 4, cutsTheChain, startedAt(s, 2)))
		s.walksThrough(first, 4, 3, 2)
		s.keeps(73.9)
		s.goes(c, 74.1)
		s.counted(0)
	})
	t.Run("below the cut of a restore from an older archive", func(t *testing.T) {
		s, c, first := retiredUnder(t)
		boundary := s.bucketLast()
		archived := s.restoreRecord(first, first, boundary, 3, syncCompleted, noStart)
		s.writeOnlyBucketRecords(archived, s.restoreRecord(archived.StreamID, "", boundary, 4, cutsTheChain, startedAt(s, 2)))
		s.walksThrough(first, 4, 3)
		s.keeps(73.9)
		s.goes(c, 74.1)
		s.counted(0)
	})
}

// A restore of the bucket whose replaced stream does not answer, over a chain with two old restores
// and a retirement whose record did not land: the record cuts the chain, so nothing shows which
// restore ended the commit's stream, and the head is dated from that restore's started_at. In the
// second run the record holds the chain union with a started_at and names neither the stream it
// replaced nor a cut, as separate reads of the identity and the chain would leave it: the pass
// decides nothing, before and after those 72 hours.
func TestTheRetirementDecisionDatesARetiredHead43l(t *testing.T) {
	for _, cut := range []bool{true, false} {
		t.Run(fmt.Sprintf("the record cuts the chain %t", cut), func(t *testing.T) {
			s := newRetirementRig(t, -61, 1)
			c := s.register(0)
			s.at(-60)
			s.restoreBucket(snapshotBucket(t, s.r), syncCompleted)
			s.at(-40)
			s.restoreBucket(snapshotBucket(t, s.r), syncCompleted)
			s.at(-1)
			pauseHeadSource(t, s.r, 3)
			s.at(0)
			s.retire(c)
			snapshot := snapshotBucket(t, s.r)
			s.at(5)
			if cut {
				s.restoreBucket(snapshot, cutsTheChain)
				s.keeps(6, 73, 76.9)
				s.goes(c, 77.1)
			} else {
				s.restoreBucket(snapshot, func(record *listenerwire.CatchupBucketRecoveryRecord) { record.ReplacedStreamID = "" })
				s.keeps(6, 77.1)
			}
			s.counted(0)
		})
	}
}

// A snapshot S0 holds a retirement that a registration replaces before the source passes it, and
// that registration lands; a restore from S1, which holds the registration, completes its sync, and
// a second restore, from S0, fails its sync over a stream that answers (rolledBackRetirement). The
// registration's record shows that the restore rolled the head back, so the named exception dates it
// from the first restore's started_at, at hour 4, and never the completed sync's proof that the
// source passed the retirement's revision. No pass counts a fault over the record it reads. Expiry
// lags past the registration's 72 hours, so that record is held through the last pass.
func TestTheRetirementDecisionDatesARetiredHead43m(t *testing.T) {
	s, c, _, _ := rolledBackRetirement(t)
	s.keeps(20, 72.4)
	s.expiryLags = true
	s.keeps(75.9)
	s.counted(0)
	s.goes(c, 76.1)
	s.counted(0)
}

// Three restores of the bucket a day apart whose replaced streams do not answer: each cuts the
// chain, and the head is dated from the newest's started_at, not from the first's or the second's.
func TestTheRetirementDecisionDatesARetiredHead43n(t *testing.T) {
	s := newRetirementRig(t, -1, 1)
	c := s.register(0)
	s.at(0)
	s.retireLanded(c)
	for _, hour := range []float64{1, 25, 49} {
		s.at(hour)
		s.restoreBucket(snapshotBucket(t, s.r), cutsTheChain)
	}
	if records := s.bucketRecords(); len(records) != 3 {
		t.Fatalf("the bucket holds the records %+v, want the three cuts", records)
	}
	s.keeps(50, 73.5, 97.5, 120.9)
	s.goes(c, 121.1)
	s.counted(0)
}

// A record of an epoch that a restore of ENVOY_NOTIFICATIONS began between two restores of the
// bucket, whose generation the visible records do not give: in the first run a later restore of the
// bucket trimmed the first one away, while expiry lags and still holds the record, and in the second
// a cut's epoch is above the record's and may hide a restore between them. The record has no
// position, so it is no earlier record of the source that would date the head from the next one: the
// head waits past 72 hours from that one while expiry lags, no pass counts a fault, and it goes once
// the record has left.
func TestTheRetirementDecisionDatesARetiredHead43o(t *testing.T) {
	t.Run("the first restore trimmed", func(t *testing.T) {
		s := newRetirementRig(t, -92, 1)
		c := s.register(0)
		s.at(-90)
		s.restoreBucket(snapshotBucket(t, s.r), syncCompleted)
		s.at(-85)
		s.restoreNotifications(notificationsArchive(t, s.r), s.bucketLast()+1)
		s.at(-82)
		s.sync()
		s.at(-81)
		s.sync()
		s.at(-76.5)
		s.restoreBucket(snapshotBucket(t, s.r), syncCompleted)
		s.at(-9.5)
		s.expiryLags = true
		s.at(-2)
		s.restoreBucket(snapshotBucket(t, s.r), syncCompleted)
		s.writeOnlyBucketRecords(s.bucketRecords()[1:]...)
		s.unplacedRecordHolds(c, 3)
	})
	t.Run("a cut above the record's epoch", func(t *testing.T) {
		s := newRetirementRig(t, -92, 1)
		c := s.register(0)
		s.at(-80)
		s.restoreBucket(snapshotBucket(t, s.r), syncCompleted)
		s.at(-75)
		s.restoreNotifications(notificationsArchive(t, s.r), s.bucketLast()+1)
		s.at(-74.5)
		s.sync()
		s.at(-71)
		s.sync()
		s.at(-60)
		snapshot := snapshotBucket(t, s.r)
		s.at(-50)
		s.restoreBucket(snapshotBucket(t, s.r), syncCompleted)
		s.at(-2)
		s.restoreBucket(snapshot, cutsTheChain)
		s.unplacedRecordHolds(c, 3)
	})
}

// unplacedRecordHolds retires c at hour 0 and takes the retirement's record out of
// ENVOY_NOTIFICATIONS once a later one is held, and fails the test unless the first record then held
// is of epoch, the head stays 72 hours past the later one while expiry lags, no pass counts a fault
// and the head goes once expiry has caught up.
func (s *retirementRig) unplacedRecordHolds(c *contextClient, epoch uint64) {
	s.t.Helper()
	s.at(0)
	retired := s.retireLanded(c)
	s.at(0.2)
	s.sync()
	s.storeFault(c, retired.Value.Change.ID)
	first, err := s.operator().NextBySubject(testnats.Context(s.t), bus.Stream, native.ContextPrefix+">", 1)
	if err != nil {
		s.t.Fatal(err)
	}
	origin, ok := contextstate.ReadSourceOrigin(headerValueOf(first.Header, "Nats-Stream-Source"), catchuptest.ContextRecordsStream, "")
	if !ok || origin.ConsumerHash != contextstate.SourceHash(catchuptest.HeadSourceConsumer(epoch)) {
		s.t.Fatalf("the first record held, at %d, came from %+v, want epoch %d's source", first.Sequence, origin, epoch)
	}
	s.expiryLags = true
	s.keeps(0.7, 72.5)
	s.counted(0)
	s.expiryLags = false
	s.goes(c, 72.6)
	s.counted(0)
}

// A restore of ENVOY_NOTIFICATIONS that lands between the decision's first reads and its reads
// again: the pass decides nothing, over a head that those first reads find due and over one whose
// own record a store fault removed, and counts no fault.
func TestTheRetirementDecisionDatesARetiredHead43p(t *testing.T) {
	for _, faulted := range []bool{false, true} {
		t.Run(fmt.Sprintf("a store fault %t", faulted), func(t *testing.T) {
			crossedDecision(t, faulted, func(s *retirementRig, _ *contextClient) {
				s.r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{
					RecoveryID: "test-written-notifications-restore", PreviousStreamID: s.r.writer.NotificationsIdentity(),
					StreamID: "notifications-restored-under-a-decision", RestoredThrough: s.r.streamInfo(bus.Stream).State.LastSeq,
				})
			})
		})
	}
}

// holdsNoRecord fails t while ENVOY_NOTIFICATIONS holds a record of c's head subject.
func (s *retirementRig) holdsNoRecord(c *contextClient) {
	s.t.Helper()
	if held := s.r.writer.Records(c.sid, c.ctx); len(held) != 0 {
		s.t.Fatalf("%s holds %d records of %s, want none", bus.Stream, len(held), c.ctx)
	}
}

// skipped fails t unless the source stored no record of c's head at revision.
func (s *retirementRig) skipped(c *contextClient, revision uint64) {
	s.t.Helper()
	if records := s.r.writer.Records(c.sid, c.ctx); slices.ContainsFunc(records, func(r catchuptest.HeadRecord) bool { return r.Revision == revision }) {
		s.t.Fatalf("the source stored the head of %s at %d, which was replaced before the source passed it", c.ctx, revision)
	}
}

func resumeAfterHeadReplacement(t *testing.T, r *rig, epoch, revision uint64) {
	t.Helper()
	r.cluster.AwaitStreamStored(t, testnats.CatchupStoreAccount, catchuptest.ContextRecordsStream, len(r.cluster.Servers), revision)
	admin, err := r.operator.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	r.cluster.AwaitStreamRestored(t, admin, testnats.CatchupStoreAccount, catchuptest.ContextRecordsStream)
	resumeHeadSource(t, r, epoch)
}

// walksThrough fails t unless the bucket's visible records decode and the chain walk from its
// identity back to the identity from reads the records of epochs, newest first.
func (s *retirementRig) walksThrough(from string, epochs ...uint64) {
	s.t.Helper()
	status, err := s.operator().StreamStatus(testnats.Context(s.t), catchuptest.ContextRecordsStream, "")
	if err != nil {
		s.t.Fatal(err)
	}
	chain, err := listenerwire.DecodeRecoveryChain(catchuptest.ContextRecordsStream, status.ID, status.Metadata)
	if err != nil {
		s.t.Fatal(err)
	}
	path, ok := chain.Path(from)
	walked := make([]uint64, len(path))
	for n, link := range path {
		walked[n] = link.Epoch
	}
	if !ok || !slices.Equal(walked, epochs) {
		s.t.Fatalf("the walk from %s back to %s reads the epochs %v (%t), want %v", status.ID, from, walked, ok, epochs)
	}
}

// writeOnlyBucketRecords makes records the bucket's only recovery records, the last of which gives it
// its identity.
func (s *retirementRig) writeOnlyBucketRecords(records ...listenerwire.CatchupBucketRecoveryRecord) {
	s.t.Helper()
	config := s.r.streamInfo(catchuptest.ContextRecordsStream).Config
	for _, record := range s.bucketRecords() {
		delete(config.Metadata, listenerwire.CatchupRecoveryMetadataPrefix+record.StreamID)
	}
	if _, err := s.r.js.UpdateStream(testnats.Context(s.t), config); err != nil {
		s.t.Fatal(err)
	}
	writeBucketRecords(s.t, s.r, records...)
}
