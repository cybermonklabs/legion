//go:build natslive

package catchup_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestAnEvidenceMissCannotEndWhileTheFilteredIndexListsItsSubject(t *testing.T) {
	r := newRig(t, rigConfig{})
	c := r.contextOf(1, rigSession, 0)
	_, _, cut := unconfirmedRegistration(t, r, c)
	a := r.start("a", 0, replicaConfig{})
	subject := c.contextSubject()
	_, restore := missPinnedReads(t, a, func(read bus.StreamRead) bool {
		return read.Stream == bus.Stream && read.Subject == subject
	})
	h := r.writer.Head(c.sid, c.ctx)
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	tailUnavailable(t, "the missed subject that the filtered index still lists", c.tailCheck())
	committedNothing(t, r, c, "the missed subject still listed", h.Revision, before)
	restore()
	answer := c.tailCheck()
	if answer.Result == nil || answer.Result.Registration.Seq != cut {
		t.Fatalf("the readable subject answered %+v, want its original record at %d", answer, cut)
	}
}

func TestAnEvidenceStatusBelowItsLandingAnchorIsUnavailable(t *testing.T) {
	anchorStatusRefused(t, "below", func(status bus.StreamStatus) bus.StreamStatus {
		status.LastSequence = 0
		return status
	})
}

func TestAnEvidenceStatusUnderAnotherIdentityOrSourceEpochIsUnavailable(t *testing.T) {
	for _, row := range []string{"identity", "source epoch"} {
		t.Run(row, func(t *testing.T) {
			anchorStatusRefused(t, row, func(status bus.StreamStatus) bus.StreamStatus {
				if row == "identity" {
					status.ID = "another-notifications-identity"
				} else {
					status.Sources = append([]bus.StreamSource(nil), status.Sources...)
					for i := range status.Sources {
						status.Sources[i].Consumer = catchuptest.HeadSourceConsumer(2)
					}
				}
				return status
			})
		})
	}
}

func anchorStatusRefused(t *testing.T, what string, stale func(bus.StreamStatus) bus.StreamStatus) {
	t.Helper()
	r := newRig(t, rigConfig{})
	c := r.contextOf(1, rigSession, 0)
	_, revision, cut := unconfirmedRegistration(t, r, c)
	expireUnconfirmed(t, r, cut)
	landSync(t, r)
	var armed atomic.Bool
	var answered atomic.Int64
	armed.Store(true)
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{EvidenceStatus: func(_ context.Context, _ string, status bus.StreamStatus) (bus.StreamStatus, error) {
		if armed.Load() {
			answered.Add(1)
			return stale(status), nil
		}
		return status, nil
	}}})
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	tailUnavailable(t, "the evidence status "+what+" its landing anchor", c.tailCheck())
	if answered.Load() == 0 {
		t.Fatal("the miss was accepted without checking the filtered index against its landing anchor")
	}
	committedNothing(t, r, c, "the stale filtered index", revision, before)
	armed.Store(false)
	answer := c.tailCheck()
	if answer.Result == nil {
		t.Fatalf("the current filtered index did not confirm the expiry fallback: %+v", answer)
	}
	h := r.writer.Head(c.sid, c.ctx)
	if h.Value == nil || h.Value.Registration.ContextRetirementPair == nil || h.Value.Registration.Witness != nil {
		t.Fatalf("the expiry fallback left %+v, want a confirmed registration with no witness", h)
	}
	if _, _, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx); err != nil {
		t.Fatal(err)
	}
}
