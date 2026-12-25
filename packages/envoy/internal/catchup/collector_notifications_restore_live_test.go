//go:build natslive

package catchup_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// A restore of ENVOY_NOTIFICATIONS that lands while the fourth step's first read is held, over a due
// creation head that carries collect: the step reads the stream's identity again beside the
// bucket's, finds another than the pass read before, and decides nothing for the context, so the
// pass writes and deletes nothing. The next pass reads one identity throughout and deletes the head.
func TestTheFourthStepDecidesNothingAfterANotificationsRestore(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	cid := contextIDOf(t, rigSession, 0)
	revision := collectedCreation(t, r, cid)
	r.writer.Landed(rigSession, cid, revision)
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAges{})
	ctx := testnats.Context(t)
	p, err := collector.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []func(context.Context) error{p.Prove, p.Fallback} {
		if err := step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	held := a.pinned.Withhold("$JS.API.STREAM.INFO."+catchuptest.ContextRecordsStream, "")
	defer held.Release()
	collected := make(chan error, 1)
	go func() { collected <- p.Collect(ctx) }()
	testwait.Receive(t, "the fourth step's first read", held.Held())
	r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{
		RecoveryID: "fourth-step-restore", PreviousStreamID: r.writer.NotificationsIdentity(),
		StreamID: "notifications-restored-in-the-fourth-step", RestoredThrough: r.streamInfo(bus.Stream).State.LastSeq,
	})
	held.Release()
	if err := testwait.Receive(t, "the fourth step's end", collected); err == nil {
		t.Error("the fourth step left no context, though ENVOY_NOTIFICATIONS was restored under it")
	}
	if err := p.DeleteHeads(ctx); err != nil {
		t.Fatal(err)
	}
	if h, last := r.writer.Head(rigSession, cid), r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; h.Revision != revision || last != before {
		t.Fatalf("the pass whose fourth step a restore of ENVOY_NOTIFICATIONS crossed left the head %+v and the bucket at %d; want the creation record at %d and the bucket at %d", h, last, revision, before)
	}
	collectionPass(t, collector)
	headMarked(t, r, cid)
}
