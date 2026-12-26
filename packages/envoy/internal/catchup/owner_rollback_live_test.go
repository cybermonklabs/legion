//go:build natslive

package catchup_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/listenerwire"
)

// A queued owner request whose named revision a later bucket restore discarded is acknowledged
// without a commit when the restored head is below it, so the next queued request is served.
func TestAnOwnerRetirementDiscardedByARestoreDoesNotHoldTheQueue(t *testing.T) {
	ownerRequestAcrossRollback(t, true)
}

// A restore below a queued request's revision does not void it when the loss mark reuses the
// named revision: the request retires that registration and preserves its loss mark.
func TestAnOwnerRetirementAtItsNamedRevisionStillCommitsAfterARestore(t *testing.T) {
	ownerRequestAcrossRollback(t, false)
}

func ownerRequestAcrossRollback(t *testing.T, below bool) {
	t.Helper()
	r := newRig(t, rigConfig{})
	a := r.start("writer", 0, replicaConfig{})
	c, next := r.contextOf(1, rigSession, 0), r.contextOf(1, rigSession, 1)
	c.registered(alphaTopic)
	next.registered(alphaTopic)
	snapshot := snapshotBucket(t, r)
	if below {
		for range 3 {
			c.followed(betaTopic)
			c.unfollowed(betaTopic)
		}
	} else {
		h := r.writer.Head(c.sid, c.ctx)
		v := *h.Value
		v.Change = listenerwire.CatchupHeadChange{ID: newChangeID(), Identity: listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}, Kind: listenerwire.CatchupChangeFollow, Topics: []listenerwire.CatchupHeadTouch{}}
		r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, v, h.Revision))
	}
	request := listenerwire.CatchupOwnerRetirementRequest{SessionID: c.sid, ContextID: c.ctx, Term: 7, Revision: r.writer.Head(c.sid, c.ctx).Revision}
	stopReplica(t, a)
	acks := recordOwnerAcks(t, r)
	queued := r.writer.OwnerRetirementRequest(0, encode(t, request))
	restoreBucketFrom(t, r, c, snapshot, next)
	head := r.writer.Head(c.sid, c.ctx)
	if below && head.Revision >= request.Revision || !below && head.Revision != request.Revision {
		t.Fatalf("the restored head reads %d against queued revision %d; want below=%t", head.Revision, request.Revision, below)
	}
	following := listenerwire.CatchupOwnerRetirementRequest{SessionID: next.sid, ContextID: next.ctx, Term: 8, Revision: r.writer.Head(next.sid, next.ctx).Revision}
	last := r.writer.OwnerRetirementRequest(0, encode(t, following))
	r.start("reader", 2, replicaConfig{})
	acks.answered(t, "the owner request delivered after the restore", queued, 0)
	acks.answered(t, "the next request in the queue", last, 0)
	if below {
		if got := r.writer.Head(c.sid, c.ctx); got.Revision != head.Revision {
			t.Errorf("the void request changed the restored head from %d to %d", head.Revision, got.Revision)
		}
		if records := ownerRetirements(r, c); len(records) != 0 {
			t.Errorf("the void request committed retirement records %+v", records)
		}
	} else if got := retiredBy(t, r, c, request); got.Value.Lost != listenerwire.CatchupLostKept {
		t.Errorf("the retirement after the restore lost its loss mark: %+v", got)
	}
	retiredBy(t, r, next, following)
	if r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq <= head.Revision {
		t.Fatal("the following request committed nothing")
	}
}
