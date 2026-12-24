//go:build natslive

package catchup_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The third run of (26k), a test of its own because (26k)'s first two runs already take most of
// the label's 2400 seconds: two due retired heads hold the pass's collection records at adjacent
// revisions and no other key. After the fifth step's wait the test holds the step's first pinned
// request, and a restore whose recovery record has sync_completed false ends one revision below
// the lower record and writes each head's loss mark at its own record's revision. Neither head is
// deleted, both keep their loss marks, and the attempt that starts on the next pinned connection
// reads the bucket's new identity and leaves its context.
func TestACollectionStepAcrossAWriterHoldEndsWithItsPinnedConnectionAfterTheFifthStepsWait(t *testing.T) {
	runScaledCase(t, func(t *testing.T, scale time.Duration) {
		r, s := newScaledCollectionRig(t, scale)
		a := s.start("a", 0, replicaConfig{})
		contexts := []*contextClient{r.contextOf(1, rigSession, 0), r.contextOf(1, rigSession, 1)}
		var retiredAt time.Time
		for _, c := range contexts {
			c.registered()
			c.retired()
			authority, err := native.ContextAuthorityKey(c.sid, c.ctx, 0)
			if err != nil {
				t.Fatal(err)
			}
			loseKey(t, r, authority)
			retiredAt = latest(retiredAt, recordStoredAt(t, r, c))
		}
		s.at(retiredAt, 73)
		before := collectorWaits(t, a)
		s.clock.hold()
		defer s.clock.release()
		var p *catchup.CollectionPassForTest
		if err := s.measured(func(ctx context.Context) error {
			var err error
			if p, err = s.collector(a).Scan(ctx); err != nil {
				return err
			}
			for _, step := range []func(context.Context) error{p.Prove, p.Fallback} {
				if err := step(ctx); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		archive, err := testnats.SnapshotStream(testnats.Context(t), r.operator, catchuptest.ContextRecordsStream)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.measured(p.Collect); err != nil {
			t.Fatal(err)
		}
		heads := []catchuptest.StoredHead{landedHead(t, r, contexts[0]), landedHead(t, r, contexts[1])}
		if heads[1].Revision < heads[0].Revision {
			heads[0], heads[1] = heads[1], heads[0]
			contexts[0], contexts[1] = contexts[1], contexts[0]
		}
		if heads[1].Revision != heads[0].Revision+1 || heads[0].Value == nil || heads[0].Value.Collect == nil || heads[1].Value == nil || heads[1].Value.Collect == nil {
			t.Fatalf("the two collection records are not adjacent: %+v, %+v", heads[0], heads[1])
		}
		var waitReads atomic.Int64
		var armed atomic.Bool
		var hold atomic.Pointer[testnats.Withheld]
		held := &heldRequest{subject: "$JS.API.STREAM.INFO." + catchuptest.ContextRecordsStream}
		restore := catchup.AnswerStoreReadsForTest(a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
			msg, err := leader()
			if read.Stream == bus.Stream && read.Subject == native.ContextPrefix+">" && read.Seq == 0 {
				waitReads.Add(1)
				if armed.CompareAndSwap(false, true) {
					w := a.pinned.Withhold("$JS.API.STREAM.INFO."+catchuptest.ContextRecordsStream, "")
					held.at(w)
					hold.Store(w)
				}
			}
			return msg, err
		})
		t.Cleanup(restore)
		done := make(chan error, 1)
		go func() {
			done <- s.measured(func(ctx context.Context) error { return p.DeleteHeads(held.step(ctx)) })
		}()
		withheld := testwait.Until(t, "the fifth step's first pinned request after its source read", func() (*testnats.Withheld, bool) {
			h := hold.Load()
			return h, h != nil
		})
		t.Cleanup(withheld.Release)
		testwait.Receive(t, "the fifth step's request at its pinned proxy", withheld.Held())
		pinnedStart := len(a.pinnedSubjects(t))
		reuseRevisionsWith(t, r, archive, heads[0].Revision, func(previous string, boundary, epoch uint64) {
			writeBucketRecoveryRecord(t, r, previous, boundary, epoch, false)
		})
		for i, c := range contexts {
			current := r.writer.Head(c.sid, c.ctx)
			if current.Value == nil {
				t.Fatalf("the restored context has no head: %+v", current)
			}
			lost := *current.Value
			lost.Lost = listenerwire.CatchupLostKept
			if revision := r.writer.WriteHead(c.sid, c.ctx, lost, current.Revision); revision != heads[i].Revision {
				t.Fatalf("loss mark %d reused %d, want %d", i, revision, heads[i].Revision)
			}
		}
		held.release()
		_ = testwait.Receive(t, "the fifth step across the restore", done)
		for i, c := range contexts {
			keptLossMark(t, r, c, heads[i].Revision, "the fifth step across the restore")
			if h := r.writer.Head(c.sid, c.ctx); h.Marker {
				t.Errorf("the fifth step deleted the head of %s over its loss mark", c.ctx)
			}
		}
		for _, c := range contexts {
			if n := countOf(a.pinnedSubjects(t)[pinnedStart:], catchuptest.HeadKey(t, c.sid, c.ctx)); n != 0 {
				t.Errorf("an attempt after the restore published %d writes on the head of %s, want it to leave the context", n, c.ctx)
			}
		}
		waitedAtMostTwice(t, a, "the pass across the restore after the fifth step's wait", before)
	})
}
