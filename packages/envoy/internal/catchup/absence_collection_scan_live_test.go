//go:build natslive

package catchup_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func missStoreReads(t *testing.T, a *replica, miss func(bus.StreamRead) bool) *atomic.Int64 {
	t.Helper()
	missed := &atomic.Int64{}
	t.Cleanup(catchup.AnswerStoreReadsForTest(a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if miss(read) {
			missed.Add(1)
			return bus.SubjectMessage{}, noMessage
		}
		return leader()
	}))
	return missed
}

func collectableRetirement(t *testing.T, r *rig) (*contextClient, catchuptest.StoredHead) {
	t.Helper()
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	c.retired()
	return c, landedHead(t, r, c)
}

func leftWhole(t *testing.T, r *rig, c *contextClient, h catchuptest.StoredHead, what string) {
	t.Helper()
	if got := r.writer.Head(c.sid, c.ctx); got.Revision != h.Revision || got.Marker {
		t.Fatalf("%s changed the head from %d to %+v", what, h.Revision, got)
	}
	headKeysPresent(t, r, c.sid, c.ctx)
}

func collectedRetirement(t *testing.T, r *rig, c *contextClient, ttl string) {
	t.Helper()
	authority, err := native.ContextAuthorityKey(c.sid, c.ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	collectionDeleted(t, r, authority, ttl)
	collectionDeleted(t, r, collectionTopic(t, c.ctx, alphaTopic), ttl)
	if h := r.writer.Head(c.sid, c.ctx); !h.Marker && (h.Value == nil || h.Value.Collect == nil) {
		t.Fatalf("the collected retirement holds %+v, want its collection record or a marker", h)
	}
}

func TestACollectionScanWhoseReadAnswersNoMessageEndsThereAndCollectsWhatItMet(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c, h := collectableRetirement(t, r)
	collectionPass(t, passCollector(a))
	past := r.contextOf(1, rigSession, 1)
	past.registered(betaTopic)
	past.retired()
	pastHead := landedHead(t, r, past)
	clock.advance(73 * time.Hour)
	filter := "$KV." + native.ContextRecordsBucket + ".>"
	missed := missStoreReads(t, a, func(read bus.StreamRead) bool {
		return read.Stream == catchuptest.ContextRecordsStream && read.Subject == filter && read.Seq > h.Revision
	})
	listings, err := r.operator.SubscribeSync("$JS.API.STREAM.INFO." + catchuptest.ContextRecordsStream)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listings.Unsubscribe() })
	if err := r.operator.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	_, persisting := keyMisses(t, a.service)
	collectionPass(t, passCollector(a))
	if _, now := keyMisses(t, a.service); missed.Load() != 2 || now-persisting != 1 {
		t.Fatalf("the bucket scan missed %d times and counted %d persisting misses, want one end after two reads, counted once", missed.Load(), now-persisting)
	}
	collectedRetirement(t, r, c, "72h")
	leftWhole(t, r, past, pastHead, "the pass whose scan ended before the context")
	if err := r.operator.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	for {
		msg, err := listings.NextMsg(10 * time.Millisecond)
		if err != nil {
			break
		}
		if strings.Contains(string(msg.Data), `"subjects_filter":"`+filter+`"`) {
			t.Fatalf("the scan took a listing of %s after its miss", filter)
		}
	}
}

func TestACollectionScanWhoseHeadsReadAnswersNoMessageEndsThereAndCollectsWhatItMet(t *testing.T) {
	const refreshAge, deleteAge = time.Second, 2 * time.Second
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c, _ := collectableRetirement(t, r)
	untilWallClock(t, time.Now().Add(deleteAge))
	young := r.contextOf(1, rigSession, 1)
	young.registered(betaTopic)
	youngHead := landedHead(t, r, young)
	filter := "$KV." + native.ContextRecordsBucket + "." + native.ContextHeadKeyToken + ".*.*"
	missed := missStoreReads(t, a, func(read bus.StreamRead) bool {
		return read.Stream == catchuptest.ContextRecordsStream && read.Subject == filter && read.Seq != 0
	})
	_, persisting := keyMisses(t, a.service)
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{Refresh: refreshAge, Delete: deleteAge}))
	if _, now := keyMisses(t, a.service); missed.Load() != 2 || now-persisting != 1 {
		t.Fatalf("the heads scan missed %d times and counted %d persisting misses, want one end after two reads, counted once", missed.Load(), now-persisting)
	}
	collectedRetirement(t, r, c, "72h")
	if h := r.writer.Head(young.sid, young.ctx); h.Marker || h.Revision != youngHead.Revision {
		t.Fatalf("the young context's head changed: %+v, want %d", h, youngHead.Revision)
	}
	headKeysPresent(t, r, young.sid, young.ctx)
}

func TestACollectionReadOfAContextsKeysThatAnswersNoMessageDeletesNoKeyAndKeepsTheHead(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c, _ := collectableRetirement(t, r)
	clock.advance(73 * time.Hour)
	ckey, err := native.ContextCkey(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	filter := "$KV." + native.ContextRecordsBucket + "." + ckey + ".>"
	var missed atomic.Int64
	restore := catchup.AnswerStoreReadsForTest(a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == catchuptest.ContextRecordsStream && read.Subject == filter && read.Seq != 0 {
			missed.Add(1)
			return bus.SubjectMessage{}, noMessage
		}
		return leader()
	})
	t.Cleanup(restore)
	collectionPass(t, passCollector(a))
	if missed.Load() == 0 {
		t.Fatal("the context's key scan did not meet the miss")
	}
	headKeysPresent(t, r, c.sid, c.ctx)
	if h := r.writer.Head(c.sid, c.ctx); h.Marker {
		t.Fatalf("a missed key scan deleted the head: %+v", h)
	}
	restore()
	collectionPass(t, passCollector(a))
	collectedRetirement(t, r, c, "72h")
	headMarked(t, r, c.ctx)
}

func TestNoReadEndsOnAListingAlone(t *testing.T) {
	const headBeforeSession = "ses_listing_head_before"
	shared := newRig(t, rigConfig{sessions: []string{headBeforeSession}})
	t.Run("enumeration", func(t *testing.T) {
		r := shared.on(t)
		var armed atomic.Bool
		var listings atomic.Int64
		a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{
			HeadsListing: func(_ context.Context, _ string, list func() (bus.StreamStatus, error)) (bus.StreamStatus, error) {
				status, err := list()
				if armed.Load() {
					listings.Add(1)
					status.Subjects = nil
					status.LastSequence = 0
				}
				return status, err
			},
		}})
		c := r.contextOf(1, rigSession, 0)
		c.registered(alphaTopic)
		anchor := r.writer.Head(c.sid, c.ctx).Revision
		armed.Store(true)
		if err := catchup.SessionContextsForTest(testnats.Context(t), a.service, c.sid, anchor); err == nil {
			t.Fatal("the empty listing below the anchor ended the enumeration")
		}
		if listings.Load() != 2 {
			t.Errorf("the enumeration read %d listings, want two below its anchor", listings.Load())
		}
	})
	t.Run("head_before", func(t *testing.T) {
		r := shared.on(t)
		a := r.start("a", 0, replicaConfig{})
		c := r.contextOf(1, headBeforeSession, 0)
		c.registered(alphaTopic)
		seq := r.writer.Notification("notifications.github.acme.collection.bound", []byte("bound"))
		missed, _ := missPinnedReads(t, a, func(read bus.StreamRead) bool {
			return read.Stream == bus.Stream && read.Subject == c.contextSubject()
		})
		if _, err := catchup.HeadBeforeForTest(testnats.Context(t), a.service, c.sid, c.ctx, seq); err == nil {
			t.Fatal("headBefore accepted a miss below the stream's first-sequence bound")
		}
		if missed.Load() == 0 {
			t.Fatal("headBefore made no history read")
		}
	})
	t.Run("bucket_scan", TestACollectionScanWhoseReadAnswersNoMessageEndsThereAndCollectsWhatItMet)
	t.Run("heads_scan", TestACollectionScanWhoseHeadsReadAnswersNoMessageEndsThereAndCollectsWhatItMet)
	t.Run("collection_keys", TestACollectionReadOfAContextsKeysThatAnswersNoMessageDeletesNoKeyAndKeepsTheHead)
}
