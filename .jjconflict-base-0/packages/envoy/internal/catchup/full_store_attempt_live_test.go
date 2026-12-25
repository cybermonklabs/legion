//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestACollectionRecordAtAFullStoreEndsWithinItsAttempt(t *testing.T) {
	r := newRig(t, rigConfig{store: limitedContextRecords})
	clock := &collectionClock{}
	var armed atomic.Bool
	var tries atomic.Int64
	var subject string
	a := r.start("a", 0, replicaConfig{now: clock.now, configure: heldTimes.configure, hooks: catchup.Hooks{BucketSending: func(_ context.Context, sent string, _ bool) error {
		if armed.Load() && sent == subject {
			tries.Add(1)
		}
		return nil
	}}})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	c.retired()
	clock.advance(73 * time.Hour)
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAges{})
	p := collectionAttempt(t, collector, c.ctx)
	subject = catchuptest.HeadKey(t, c.sid, c.ctx)
	before := r.writer.Head(c.sid, c.ctx)
	free := fillContextRecords(t, r)
	armed.Store(true)
	start := time.Now()
	err := p.Collect(testnats.Context(t))
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) < heldTimes.attempt {
		t.Fatalf("full-store collection ended after %s with %v, want attempt timeout at %s", time.Since(start), err, heldTimes.attempt)
	}
	if tries.Load() < 2 {
		t.Fatalf("collection tried %d times, want full-store retries", tries.Load())
	}
	if h := r.writer.Head(c.sid, c.ctx); h.Revision != before.Revision {
		t.Fatalf("timed-out collection changed head: %+v", h)
	}
	free()
	collectionPass(t, collector)
	key, _ := native.ContextHeadKey(c.sid, c.ctx)
	collectionDeleted(t, r, key, "72h")
}

func TestAFullStoreRetryKeepsItsPinnedConnectionAttempt(t *testing.T) {
	r := newRig(t, rigConfig{store: limitedContextRecords})
	var armed atomic.Bool
	var tries atomic.Int64
	var subject string
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BucketWriting: func(_ context.Context, sent string) {
		if armed.Load() && sent == subject {
			tries.Add(1)
		}
	}}})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	subject = catchuptest.HeadKey(t, c.sid, c.ctx)
	before := r.writer.Head(c.sid, c.ctx).Revision
	free := fillContextRecords(t, r)
	armed.Store(true)
	done := collectionAsync(c, listenerwire.CatchupVerbRetire, encode(t, listenerwire.CatchupRetireRequest{RequestID: newRequestID(), Change: newChangeID()}))
	testwait.Until(t, "the pinned retirement's full-store retry", func() (int64, bool) {
		n := tries.Load()
		return n, n >= 2
	})
	a.pinned.Cut()
	free()
	answer := testwait.Receive(t, "the disconnected pinned attempt's answer", done)
	if answer.err != nil {
		t.Fatal(answer.err)
	}
	refusal, err := native.DecodeContextRefusal(answer.body)
	if err != nil || refusal.Refused != native.ContextRefusalUnavailable {
		t.Fatalf("ended pinned attempt answered %s (%v)", answer.body, err)
	}
	if h := r.writer.Head(c.sid, c.ctx); h.Revision != before {
		t.Fatalf("ended pinned attempt wrote on a replacement connection: %+v", h)
	}
}
