//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type slotCollectionWrite struct {
	revision  uint64
	operation string
}

type slotCollectionWrites struct {
	mu      sync.Mutex
	writes  map[string][]slotCollectionWrite
	refused map[string]int
}

func (s *slotCollectionWrites) answer(write bus.StoredWrite, stream func() (bus.StoredAck, error)) (bus.StoredAck, error) {
	ack, err := stream()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.writes == nil {
		s.writes = map[string][]slotCollectionWrite{}
		s.refused = map[string]int{}
	}
	if errors.Is(err, bus.ErrBucketFull) {
		s.refused[write.Subject]++
	}
	if err == nil {
		s.writes[write.Subject] = append(s.writes[write.Subject], slotCollectionWrite{revision: ack.Sequence, operation: headerValueOf(write.Header, "KV-Operation")})
	}
	return ack, err
}

func (s *slotCollectionWrites) after(subject string, revision uint64) []slotCollectionWrite {
	s.mu.Lock()
	defer s.mu.Unlock()
	var writes []slotCollectionWrite
	for _, write := range s.writes[subject] {
		if write.revision > revision {
			writes = append(writes, write)
		}
	}
	return writes
}

func (s *slotCollectionWrites) refusals(subject string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refused[subject]
}

// collectedPass is a pass of collector run through its fourth step, with the head of each of
// contexts landed after it.
func collectedPass(t *testing.T, r *rig, collector *catchup.CollectorForTest, contexts ...*contextClient) *catchup.CollectionPassForTest {
	t.Helper()
	p, err := collector.Scan(testnats.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []func(context.Context) error{p.Prove, p.Fallback, p.Collect} {
		if err := step(testnats.Context(t)); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range contexts {
		h := r.writer.Head(c.sid, c.ctx)
		if h.Value == nil || h.Value.Collect == nil {
			t.Fatalf("the fourth step left %s without its collection record: %+v", c.ctx, h)
		}
		r.writer.Landed(c.sid, c.ctx, h.Revision)
	}
	return p
}

// deleteHeadsWithin runs p's fifth step and fails t unless it returns within fullBucketLandingWait,
// since a refused write at a full bucket must leave its context to a later pass.
func deleteHeadsWithin(t *testing.T, p *catchup.CollectionPassForTest) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- p.DeleteHeads(testnats.Context(t)) }()
	select {
	case err := <-done:
		if !errors.Is(err, bus.ErrBucketFull) {
			t.Errorf("the fifth step at the full bucket answered %v, want ErrBucketFull", err)
		}
	case <-time.After(fullBucketLandingWait):
		t.Fatalf("the fifth step was still running at the full bucket after %s", fullBucketLandingWait)
	}
}

// requireRemovalHeadAndDelete fails t unless subject, c's slot key, took above after exactly one
// entry removal and then one delete marker, and c's head took its marker between them.
func requireRemovalHeadAndDelete(t *testing.T, r *rig, c *contextClient, sent *slotCollectionWrites, subject string, after uint64) {
	t.Helper()
	msgs := sent.after(subject, after)
	if len(msgs) != 2 || msgs[0].operation != "" || msgs[1].operation != "DEL" {
		t.Fatalf("the slot key %s took %d writes after %d, want one entry removal and then one delete: %+v", subject, len(msgs), after, msgs)
	}
	head := r.writer.Head(c.sid, c.ctx)
	if !head.Marker || head.Revision <= msgs[0].revision || head.Revision >= msgs[1].revision {
		t.Fatalf("the head of %s at %+v is not marked between the entry removal at %d and the record delete at %d", c.ctx, head, msgs[0].revision, msgs[1].revision)
	}
}

func TestTheSlotWritesOfCollectionAtAFullBucketStoreNothingAndLandOnceRoomFrees(t *testing.T) {
	const otherSession = "ses_collector_slot_full"
	t.Run("head_fence", func(t *testing.T) {
		r := newRig(t, rigConfig{sessions: []string{otherSession}, store: limitedContextRecords})
		clock := &collectionClock{}
		a := r.start("a", 0, replicaConfig{now: clock.now, env: []string{catchup.LandingWaitSetting + "=" + fullBucketLandingWait.String()}})
		c, _ := collectableRetirement(t, r)
		o := r.contextOf(1, otherSession, 0)
		o.registered(betaTopic)
		o.retired()
		clock.advance(73 * time.Hour)
		collector := passCollector(a)
		sent := &slotCollectionWrites{}
		t.Cleanup(catchup.PinnedClientForTest(a.service).AnswerStoresForTest(sent.answer))
		slotKeys := map[string]*contextClient{slotSubject(t, c.sid): c, slotSubject(t, o.sid): o}
		var mu sync.Mutex
		attempts := map[string]int{}
		catchup.SetCollectorSlotWritingForTest(collector, func(_ context.Context, key string) {
			mu.Lock()
			defer mu.Unlock()
			attempts[key]++
		})
		heads := map[string]*contextClient{}
		for _, k := range []*contextClient{c, o} {
			head, _ := native.ContextHeadKeySubject(k.sid, k.ctx)
			heads[head] = k
		}
		catchup.SetCollectorDeletesForTest(collector, func(_ context.Context, subject string) {
			k, ok := heads[subject]
			if !ok {
				return
			}
			slots, _ := slotRecord(t, r, k.sid)
			if slices.ContainsFunc(slots.Slots, func(slot listenerwire.CatchupSlot) bool { return slot.Context == k.ctx }) {
				t.Errorf("the head delete of %s was sent while its slot entry stood", k.ctx)
			}
		})
		p := collectedPass(t, r, collector, c, o)
		recorded := map[string]uint64{c.ctx: r.writer.Head(c.sid, c.ctx).Revision, o.ctx: r.writer.Head(o.sid, o.ctx).Revision}
		slotRevisions := map[string]uint64{}
		for subject, k := range slotKeys {
			_, slotRevisions[subject] = slotRecord(t, r, k.sid)
		}
		free := fillContextRecords(t, r)
		last := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
		deleteHeadsWithin(t, p)
		if got := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; got != last {
			t.Errorf("the full bucket's last sequence moved from %d to %d", last, got)
		}
		for subject, k := range slotKeys {
			mu.Lock()
			n := attempts[subject]
			mu.Unlock()
			if n != 0 {
				t.Errorf("the pass attempted %d entry removals of %s after the full bucket refused its head fence, want none", n, k.ctx)
			}
			if sent.refusals(fenceSubject(t, k.sid)) == 0 {
				t.Errorf("the fence before removal of %s never answered ErrBucketFull", k.ctx)
			}
			if _, revision := slotRecord(t, r, k.sid); revision != slotRevisions[subject] {
				t.Errorf("the refused entry removal moved the slot record of %s from %d to %d", k.sid, slotRevisions[subject], revision)
			}
			if h := r.writer.Head(k.sid, k.ctx); h.Marker || h.Revision != recorded[k.ctx] {
				t.Errorf("the refused entry removal let the head of %s move from %d to %+v", k.ctx, recorded[k.ctx], h)
			}
		}
		free()
		collectionPass(t, collector)
		for subject, k := range slotKeys {
			requireRemovalHeadAndDelete(t, r, k, sent, subject, last)
		}
	})
	t.Run("entry_removal", func(t *testing.T) {
		r := newRig(t, rigConfig{store: limitedContextRecords})
		clock := &collectionClock{}
		a := r.start("a", 0, replicaConfig{now: clock.now, env: []string{catchup.LandingWaitSetting + "=" + fullBucketLandingWait.String()}})
		c, _ := collectableRetirement(t, r)
		clock.advance(73 * time.Hour)
		collector := passCollector(a)
		sent := &slotCollectionWrites{}
		t.Cleanup(catchup.PinnedClientForTest(a.service).AnswerStoresForTest(sent.answer))
		subject := slotSubject(t, c.sid)
		var free func()
		var last uint64
		catchup.SetCollectorSlotWritingForTest(collector, func(_ context.Context, key string) {
			if key == subject && free == nil {
				requireFenceOver(t, r, c, r.writer.Head(c.sid, c.ctx).Revision)
				free = fillContextRecords(t, r)
				last = r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			}
		})
		p := collectedPass(t, r, collector, c)
		recorded := r.writer.Head(c.sid, c.ctx).Revision
		_, slotted := slotRecord(t, r, c.sid)
		deleteHeadsWithin(t, p)
		if free == nil || sent.refusals(subject) != 1 {
			t.Fatalf("the slot entry took %d full-bucket refusals after its head fence, want one", sent.refusals(subject))
		}
		if got := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; got != last {
			t.Errorf("the full bucket's last sequence moved from %d to %d", last, got)
		}
		if _, revision := slotRecord(t, r, c.sid); revision != slotted {
			t.Errorf("the refused entry removal moved the slot record from %d to %d", slotted, revision)
		}
		if head := r.writer.Head(c.sid, c.ctx); head.Marker || head.Revision != recorded {
			t.Errorf("the refused entry removal changed the head at %d: %+v", recorded, head)
		}
		free()
		collectionPass(t, collector)
		requireRemovalHeadAndDelete(t, r, c, sent, subject, last)
	})
	t.Run("record_delete", func(t *testing.T) {
		r := newRig(t, rigConfig{store: limitedContextRecords})
		clock := &collectionClock{}
		a := r.start("a", 0, replicaConfig{now: clock.now, env: []string{catchup.LandingWaitSetting + "=" + fullBucketLandingWait.String()}})
		c, _ := collectableRetirement(t, r)
		clock.advance(73 * time.Hour)
		collector := passCollector(a)
		sent := &slotCollectionWrites{}
		t.Cleanup(catchup.PinnedClientForTest(a.service).AnswerStoresForTest(sent.answer))
		subject := slotSubject(t, c.sid)
		var free func()
		var last, removed uint64
		catchup.SetCollectorDeletesForTest(collector, func(_ context.Context, key string) {
			if key != subject || free != nil {
				return
			}
			_, removed = slotRecord(t, r, c.sid)
			free = fillContextRecords(t, r)
			last = r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
		})
		before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
		p := collectedPass(t, r, collector, c)
		deleteHeadsWithin(t, p)
		if free == nil {
			t.Fatal("the pass sent no delete of the slot record")
		}
		if got := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; got != last {
			t.Errorf("the full bucket's last sequence moved from %d to %d", last, got)
		}
		if _, revision := slotRecord(t, r, c.sid); revision != removed {
			t.Errorf("the refused record delete moved the slot record from %d to %d", removed, revision)
		}
		if sent.refusals(subject) == 0 {
			t.Error("the slot record delete never answered ErrBucketFull")
		}
		free()
		collectionPass(t, collector)
		requireRemovalHeadAndDelete(t, r, c, sent, subject, before)
	})
}
