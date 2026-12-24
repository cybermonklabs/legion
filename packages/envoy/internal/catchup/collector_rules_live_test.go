//go:build natslive

package catchup_test

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func init() {
	declareCollectorScale("TestAPassThatChoosesNoKeyKeepsTheCollectionRecordItFinds", 150)
	// m = 70, n = ceil(5 * 70 / 4) = 88; worst = 12,556 ms.
	// m is the first four steps over both heads: 18 requests in the scan, 16 in the second step, 25
	// in the fallback with its proofs again and 11 in the fourth step.
	// One hour at 13,250 ms exceeds 1.05 * worst = 13,183.8 ms.
	scaledCases["TestTheFifthStepWaitsForTheHighestRecordWrittenOrKept"] = scaledCase{hour: 13250 * time.Millisecond, landingWait: 250 * time.Millisecond, requestTimeout: 137 * time.Millisecond, requests: 88, shortest: time.Hour, faults: true, span: 75}
	declareCollectorScale("TestARetiredHeadGoesOnlyOnceItsRetirementIsDated", 148)
	declareCollectorScale("TestADueHeadWhoseOtherKeysAreYoungIsRecordedOnce", 148)
}

func collectedCreation(t *testing.T, r *rig, cid string) uint64 {
	t.Helper()
	return r.writer.WriteHead(rigSession, cid, listenerwire.CatchupContextCreation{Create: true, Collect: &listenerwire.CatchupHeadCollect{Keys: 1}}, 0)
}

// stepsThroughCollect runs the first four steps of a pass of replica a's collection, its clock held
// by the caller, and answers the pass.
func stepsThroughCollect(t *testing.T, s *scaledCollection, collector *catchup.CollectorForTest) *catchup.CollectionPassForTest {
	t.Helper()
	var p *catchup.CollectionPassForTest
	if err := s.measured(func(ctx context.Context) error {
		var err error
		if p, err = collector.Scan(ctx); err != nil {
			return err
		}
		for _, step := range []func(context.Context) error{p.Prove, p.Fallback, p.Collect} {
			if err := step(ctx); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return p
}

// A head is due by its kind's rule, a creation head by its own revision's age and a retired head by
// its retirement's dating, and the fourth step reads each kind's collection record on its own
// (hasRecord), so the rule runs on a head of each kind.
func TestAPassThatChoosesNoKeyKeepsTheCollectionRecordItFinds(t *testing.T) {
	runScaledCase(t, func(t *testing.T, scale time.Duration) {
		for _, creation := range []bool{true, false} {
			t.Run(fmt.Sprintf("creation_%t", creation), func(t *testing.T) {
				r, s := newScaledCollectionRig(t, scale)
				a := s.start("a", 0, replicaConfig{})
				b := s.start("b", 2, replicaConfig{})
				var cid string
				var from time.Time
				if creation {
					cid, _ = abandonedCreation(t, r, 0)
					r.writer.Landed(rigSession, cid, r.writer.Head(rigSession, cid).Revision)
					key, _ := native.ContextHeadKey(rigSession, cid)
					from = collectionPresent(t, r, key).Time
				} else {
					c, _ := collectableRetirement(t, r)
					cid, from = c.ctx, recordStoredAt(t, r, c)
				}
				s.at(from, 73)
				s.clock.hold()
				defer s.clock.release()
				first := s.attempt(a, cid)
				if err := s.measured(first.Collect); err != nil {
					t.Fatal(err)
				}
				recorded := r.writer.Head(rigSession, cid)
				collect := recorded.Value != nil && recorded.Value.Collect != nil
				if creation {
					collect = recorded.Creation != nil && recorded.Creation.Collect != nil
				}
				if !collect {
					t.Fatalf("the first pass wrote no collection record: %+v", recorded)
				}
				r.writer.Landed(rigSession, cid, recorded.Revision)
				subject := catchuptest.HeadKey(t, rigSession, cid)
				start := len(b.pinnedSubjects(t))
				p := s.attempt(b, cid)
				if err := s.measured(p.Collect); err != nil {
					t.Fatal(err)
				}
				if h := r.writer.Head(rigSession, cid); h.Revision != recorded.Revision {
					t.Fatalf("a pass choosing no key replaced another pass's record %d: %+v", recorded.Revision, h)
				}
				if n := countOf(b.pinnedSubjects(t)[start:], subject); n != 0 {
					t.Fatalf("a pass choosing no key wrote %d times on the head subject %s", n, subject)
				}
				if err := s.measured(p.DeleteHeads); err != nil {
					t.Fatal(err)
				}
				headKey, err := native.ContextHeadKey(rigSession, cid)
				if err != nil {
					t.Fatal(err)
				}
				msg := s.deleted(headKey)
				if got := headerValueOf(msg.Header, "Nats-Expected-Last-Subject-Sequence"); got != strconv.FormatUint(recorded.Revision, 10) {
					t.Errorf("the head delete expected %q, want the kept record's %d", got, recorded.Revision)
				}
			})
		}
	})
}

func TestTheFifthStepWaitsForTheHighestRecordWrittenOrKept(t *testing.T) {
	runScaledCase(t, func(t *testing.T, scale time.Duration) {
		r, s := newScaledCollectionRig(t, scale)
		a := s.start("a", 0, replicaConfig{})
		first, second := r.contextOf(1, rigSession, 0), r.contextOf(1, rigSession, 1)
		r.writer.Landed(first.sid, first.ctx, r.writer.WriteHead(first.sid, first.ctx, listenerwire.CatchupContextCreation{Create: true}, 0))
		firstHead := catchuptest.HeadKey(t, first.sid, first.ctx)
		key, _ := headlessText(t, r, first, alphaTopic, contextHeadHeader, firstHead)
		secondRevision := collectedCreation(t, r, second.ctx)
		r.writer.Landed(second.sid, second.ctx, secondRevision)
		secondHead := catchuptest.HeadKey(t, second.sid, second.ctx)
		s.at(collectionPresent(t, r, key).Time, 73)
		collector := s.collector(a)
		var older bus.SubjectMessage
		var high uint64
		catchup.SetCollectorDeletesForTest(collector, func(_ context.Context, subject string) {
			if subject != "$KV."+native.ContextRecordsBucket+"."+key {
				return
			}
			r.writer.Landed(first.sid, first.ctx, r.writer.Head(first.sid, first.ctx).Revision)
			var err error
			older, err = (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), bus.Stream, native.ContextPrefix+">")
			if err != nil {
				t.Error(err)
			}
			high = r.writer.WriteHead(second.sid, second.ctx, listenerwire.CatchupContextCreation{Create: true, Collect: &listenerwire.CatchupHeadCollect{Keys: 1}}, secondRevision)
			r.writer.Landed(second.sid, second.ctx, high)
		})
		s.clock.hold()
		defer s.clock.release()
		start := len(a.pinnedSubjects(t))
		p := stepsThroughCollect(t, s, collector)
		written := r.writer.Head(first.sid, first.ctx).Revision
		if high <= written || r.writer.Head(second.sid, second.ctx).Revision != high {
			t.Fatalf("the fourth step wrote %d and kept %d, want a higher kept record", written, high)
		}
		if n := countOf(a.pinnedSubjects(t)[start:], firstHead); n != 1 {
			t.Errorf("the fourth step wrote the head subject %s %d times, want its one collection record", firstHead, n)
		}
		if n := countOf(a.pinnedSubjects(t)[start:], secondHead); n != 0 {
			t.Errorf("the fourth step wrote %d times over the kept record of %s", n, secondHead)
		}
		before := collectorWaits(t, a)
		restore := catchup.AnswerStoreReadsForTest(a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
			if read.Stream == bus.Stream && read.Subject == native.ContextPrefix+">" && read.Seq == 0 {
				return older, nil
			}
			return leader()
		})
		t.Cleanup(restore)
		if err := s.measured(p.DeleteHeads); err == nil {
			t.Error("the fifth step passed while source progress was below the highest kept record")
		}
		if h := r.writer.Head(second.sid, second.ctx); h.Marker {
			t.Error("the higher kept head was deleted before its record landed")
		}
		if waits := collectorWaits(t, a) - before; waits != 1 {
			t.Errorf("the fifth step waited %d times for the highest kept record, want once", waits)
		}
		restore()
		if err := s.measured(p.DeleteHeads); err != nil {
			t.Fatal(err)
		}
		s.headMarked(first.ctx)
		s.headMarked(second.ctx)
	})
}

func TestARetiredHeadGoesOnlyOnceItsRetirementIsDated(t *testing.T) {
	runScaledCase(t, func(t *testing.T, scale time.Duration) {
		for _, creation := range []bool{false, true} {
			t.Run(fmt.Sprintf("creation_%t", creation), func(t *testing.T) {
				r, s := newScaledCollectionRig(t, scale)
				a := s.start("a", 0, replicaConfig{})
				cid := contextIDOf(t, rigSession, 0)
				headKey, err := native.ContextHeadKey(rigSession, cid)
				if err != nil {
					t.Fatal(err)
				}
				var from time.Time
				if creation {
					r.writer.Landed(rigSession, cid, r.writer.WriteHead(rigSession, cid, listenerwire.CatchupContextCreation{Create: true}, 0))
					from = collectionPresent(t, r, headKey).Time
				} else {
					c, _ := collectableRetirement(t, r)
					authority, _ := native.ContextAuthorityKey(c.sid, c.ctx, 0)
					loseKey(t, r, authority)
					loseKey(t, r, collectionTopic(t, c.ctx, alphaTopic))
					follower, _ := indexKeysOf(t, c, alphaTopic, false)
					loseKey(t, r, follower)
					from = recordStoredAt(t, r, c)
				}
				subject := catchuptest.HeadKey(t, rigSession, cid)
				s.at(from, 71)
				start := len(a.pinnedSubjects(t))
				s.pass(a)
				if h := r.writer.Head(rigSession, cid); h.Marker {
					t.Fatalf("the 71-hour-old head went early: %+v", h)
				}
				if n := countOf(a.pinnedSubjects(t)[start:], subject); n != 0 {
					t.Errorf("the pass over the 71-hour-old head wrote %d times on %s", n, subject)
				}
				if !creation {
					slots, _ := slotRecord(t, r, rigSession)
					if !slices.ContainsFunc(slots.Slots, func(slot listenerwire.CatchupSlot) bool { return slot.Context == cid }) {
						t.Errorf("the context whose retirement is 71 hours old left the slot record: %+v", slots)
					}
				}
				s.at(from, 73)
				s.pass(a)
				s.headMarked(cid)
			})
		}
	})
}

func TestADueHeadWhoseOtherKeysAreYoungIsRecordedOnce(t *testing.T) {
	runScaledCase(t, func(t *testing.T, scale time.Duration) {
		r, s := newScaledCollectionRig(t, scale)
		a := s.start("a", 0, replicaConfig{})
		c := r.contextOf(1, rigSession, 0)
		r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, listenerwire.CatchupContextCreation{Create: true}, 0))
		headKey, err := native.ContextHeadKey(c.sid, c.ctx)
		if err != nil {
			t.Fatal(err)
		}
		subject := catchuptest.HeadKey(t, c.sid, c.ctx)
		s.at(collectionPresent(t, r, headKey).Time, 73)
		key, _ := headlessText(t, r, c, alphaTopic, contextHeadHeader, subject)
		stored := collectionPresent(t, r, key)
		start := len(a.pinnedSubjects(t))
		s.pass(a)
		first := r.writer.Head(c.sid, c.ctx)
		if first.Creation == nil || first.Creation.Collect == nil || first.Creation.Collect.Keys == 0 {
			t.Fatalf("the due head holding a young key has no nonempty collection record: %+v", first)
		}
		if n := countOf(a.pinnedSubjects(t)[start:], subject); n != 1 {
			t.Errorf("the first pass wrote the due head %d times, want its one collection record", n)
		}
		start = len(a.pinnedSubjects(t))
		s.pass(a)
		if got := r.writer.Head(c.sid, c.ctx); got.Revision != first.Revision {
			t.Errorf("the second pass replaced %d with %+v", first.Revision, got)
		}
		if n := countOf(a.pinnedSubjects(t)[start:], subject); n != 0 {
			t.Errorf("the second pass wrote %d times over the collection record", n)
		}
		s.at(stored.Time, 71)
		s.pass(a)
		if got := collectionPresent(t, r, key); got.Sequence != stored.Sequence {
			t.Errorf("the young key changed from %d to %d", stored.Sequence, got.Sequence)
		}
		if h := r.writer.Head(c.sid, c.ctx); h.Marker {
			t.Fatalf("the head went while its key was 71 hours old: %+v", h)
		}
		s.at(stored.Time, 73)
		s.pass(a)
		s.deleted(key)
		s.headMarked(c.ctx)
	})
}
