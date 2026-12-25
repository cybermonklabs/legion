//go:build natslive

package catchup_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestCollectionSettlesACreationRecordAtAFullBucket(t *testing.T) {
	r := newRig(t, rigConfig{store: limitedContextRecords})
	clock := &collectionClock{}
	sent := &tries{}
	a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{BucketWriting: sent.writing}})
	c := r.contextOf(1, rigSession, 0)
	revision := r.writer.WriteHead(c.sid, c.ctx, listenerwire.CatchupContextCreation{Create: true}, 0)
	r.writer.Landed(c.sid, c.ctx, revision)
	clock.advance(73 * time.Hour)
	p := collectionAttempt(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}), c.ctx)
	sent.watch(catchuptest.HeadKey(t, c.sid, c.ctx))
	free := fillContextRecords(t, r)
	sent.armed.Store(true)
	done := make(chan error, 1)
	go func() { done <- p.Collect(testnats.Context(t)) }()
	sent.atLeast(t, "the creation head's collection record to be sent again", 2)
	free()
	if err := testwait.Receive(t, "the creation head's collection attempt", done); err != nil {
		t.Fatal(err)
	}
	h := r.writer.Head(c.sid, c.ctx)
	if h.Creation == nil || h.Creation.Collect == nil {
		t.Fatalf("the creation head has no collection record: %+v", h)
	}
	r.writer.Landed(c.sid, c.ctx, h.Revision)
	if err := p.DeleteHeads(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	key, _ := native.ContextHeadKey(c.sid, c.ctx)
	collectionDeleted(t, r, key, "72h")
}
