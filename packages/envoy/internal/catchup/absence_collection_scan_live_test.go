//go:build natslive

package catchup_test

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// missStoreReads answers each stream message get on replica a's storage connection that miss
// chooses with "no message", as a load error or a leader that lost its quorum answers, until the
// test ends; it counts those it answered.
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

// collectableRetirement registers the context of index 0 of rigSession following alphaTopic and
// retires it, and answers the context and its landed retirement.
func collectableRetirement(t *testing.T, r *rig) (*contextClient, catchuptest.StoredHead) {
	t.Helper()
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	c.retired()
	return c, landedHead(t, r, c)
}

// leftWhole fails t unless what left c's context as h holds it: the head key at h's revision, and its
// authority part and topic text holding their values.
func leftWhole(t *testing.T, r *rig, c *contextClient, h catchuptest.StoredHead, what string) {
	t.Helper()
	if got := r.writer.Head(c.sid, c.ctx); got.Revision != h.Revision || got.Marker {
		t.Fatalf("%s wrote the head key of %s: %+v, want the retirement at %d", what, c.ctx, got, h.Revision)
	}
	authority, err := native.ContextAuthorityKey(c.sid, c.ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	collectionPresent(t, r, authority)
	collectionPresent(t, r, collectionTopic(t, c.ctx, alphaTopic))
}

// The scan of a collection pass reads the whole bucket forward. A read that answers "no message"
// below the bucket's last sequence proves no key absent past it: the pass ends there and writes
// nothing, though the retired context it met before the miss is due.
func TestACollectionScanWhoseReadAnswersNoMessageBelowTheBucketsLastWritesNothing(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c, h := collectableRetirement(t, r)
	clock.advance(73 * time.Hour)
	bucket := "$KV." + native.ContextRecordsBucket + ".>"
	missed := missStoreReads(t, a, func(read bus.StreamRead) bool {
		return read.Stream == catchuptest.ContextRecordsStream && read.Subject == bucket && read.Seq > h.Revision
	})
	err := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}).Pass(testnats.Context(t))
	if missed.Load() == 0 {
		t.Fatalf("the pass, which answered %v, read nothing of the bucket past the retirement at %d", err, h.Revision)
	}
	leftWhole(t, r, c, h, "the pass whose scan read no message below the bucket's last sequence")
	if err == nil {
		t.Fatal("the pass whose scan read no message below the bucket's last sequence answered no error")
	}
}

// Past the keys older than the refresh age, the scan reads the bucket's heads forward. A read of the
// heads that answers "no message" below a head the bucket holds proves no head absent: the pass
// ends there and writes nothing, though the retired context it met before is due.
func TestACollectionScanWhoseHeadsReadAnswersNoMessageWritesNothing(t *testing.T) {
	const refreshAge, deleteAge = time.Second, 4 * time.Second
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c, h := collectableRetirement(t, r)
	untilWallClock(t, time.Now().Add(deleteAge))
	young := time.Now()
	r.contextOf(1, rigSession, 1).registered(betaTopic)
	// The pass's clock stands at the moment before the second registration, so its keys are younger
	// than the refresh age and the first context's are older than the deletion age.
	clock.offset.Store(int64(young.Sub(time.Now())))
	heads := "$KV." + native.ContextRecordsBucket + "." + native.ContextHeadKeyToken + ".*.*"
	missed := missStoreReads(t, a, func(read bus.StreamRead) bool {
		return read.Stream == catchuptest.ContextRecordsStream && read.Subject == heads && read.Seq != 0
	})
	err := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{Refresh: refreshAge, Delete: deleteAge}).Pass(testnats.Context(t))
	if missed.Load() == 0 {
		t.Fatalf("the pass, which answered %v, read none of the bucket's heads", err)
	}
	leftWhole(t, r, c, h, "the pass whose scan of the heads read no message")
	if err == nil {
		t.Fatal("the pass whose scan of the heads read no message answered no error")
	}
}

// A pass reads each context it met forward by the filter of the context's keys. A read that answers
// "no message" while the context holds a key proves no key absent: the pass leaves the context and
// writes nothing to it, rather than taking it as holding no key and writing its collection record.
func TestACollectionReadOfAContextsKeysThatAnswersNoMessageWritesNothing(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c, h := collectableRetirement(t, r)
	clock.advance(73 * time.Hour)
	ckey, err := native.ContextCkey(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	keys := "$KV." + native.ContextRecordsBucket + "." + ckey + ".>"
	missed := missStoreReads(t, a, func(read bus.StreamRead) bool {
		return read.Stream == catchuptest.ContextRecordsStream && read.Subject == keys && read.Seq != 0
	})
	err = catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}).Pass(testnats.Context(t))
	if missed.Load() == 0 {
		t.Fatalf("the pass, which answered %v, read none of the context's keys", err)
	}
	leftWhole(t, r, c, h, "the pass whose read of the context's keys read no message")
}
