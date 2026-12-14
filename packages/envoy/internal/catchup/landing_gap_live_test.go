//go:build natslive

package catchup_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A confirmation that keeps the restore's loss mark is a new write above restored_through, and its
// own record has not landed while the new epoch's source is paused. The earlier epoch's newest
// record names a higher revision, because that epoch reached further than the restore kept, so a
// landing rule that takes such a record for every lost head counts the confirmation as landed. The
// confirmation's landing must wait for its own record instead.
func TestAConfirmationKeepingTheLossMarkIsNotLandedByEarlierEpochHistory(t *testing.T) {
	r, c, _ := restoredHeadHistory(t, true)
	a := r.start("restored", 2, recoveryReplicaConfig())
	confirmed, err := catchup.ConfirmHeadForTest(testnats.Context(t), a.service, c.sid, c.ctx)
	if err != nil || confirmed.Lost == "" || confirmed.Registration.Seq == nil {
		t.Fatalf("the restored registration was not confirmed with its loss mark: %+v, %v", confirmed, err)
	}
	head := r.writer.Head(c.sid, c.ctx)
	newest := r.writer.Records(c.sid, c.ctx)
	if last := newest[len(newest)-1]; last.Revision <= head.Revision {
		t.Fatalf("the earlier epoch's newest record names revision %d, not above the confirmation's %d, so the schedule is not set up", last.Revision, head.Revision)
	}
	seq, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx)
	if err == nil {
		t.Fatalf("the confirmation at revision %d counted as landed (seq %d, stale %v) while its own record has not landed: the new epoch's source is paused and only the earlier epoch's record of revision %d stands",
			head.Revision, seq, stale, newest[len(newest)-1].Revision)
	}
}
