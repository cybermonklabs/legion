//go:build natslive

package catchup_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

// A retirement copied below its registration's old sequence after a restore remains the answer
// to a second retirement while that first retirement's own record is retained.
func TestASecondRetirementFindsItsRetainedCopyBelowTheOldRegistrationSequence(t *testing.T) {
	r := newRig(t, rigConfig{})
	fillResolutionThrough(t, r, 30)
	config := r.streamInfo(bus.Stream).Config
	without := config
	without.Sources = nil
	if _, err := r.js.UpdateStream(testnats.Context(t), without); err != nil {
		t.Fatal(err)
	}
	archive, err := testnats.SnapshotStream(testnats.Context(t), r.operator, bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	fillResolutionThrough(t, r, 99)
	a := r.start("writer", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	registered := c.registered(alphaTopic)
	result, refusal := c.retireAs(newChangeID())
	stored(t, "the first retirement", result, refusal)
	h := r.writer.Head(c.sid, c.ctx)
	previous := r.writer.NotificationsIdentity()
	stopReplica(t, a)
	restoreStreamFrom(t, r, bus.Stream, archive)
	r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{RecoveryID: "retirement-lower-copy", PreviousStreamID: previous, StreamID: "notifications-retirement-lower-copy", RestoredThrough: 30})
	admin, err := r.operator.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	retirements := topology.CatchupRetirementsFixedSettings().Config
	if _, err := admin.AddConsumer(bus.Stream, &retirements); err != nil {
		t.Fatal(err)
	}
	catchuptest.AttachHeadSource(t, r.cluster, nextHeadEpoch(t, config.Sources), h.Revision)
	copied := testwait.Until(t, "the restored source to copy the retirement below its registration's old sequence", func() (uint64, bool) {
		for _, record := range r.writer.Records(c.sid, c.ctx) {
			if record.Revision == h.Revision {
				return record.Seq, true
			}
		}
		return 0, false
	})
	if copied >= registered.Commit.RegistrationSeq {
		t.Fatalf("the retirement copied at %d, want below the old registration at %d", copied, registered.Commit.RegistrationSeq)
	}
	r.start("reader", 2, replicaConfig{})
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	result, refusal = c.retireAs(newChangeID())
	if got := stored(t, "the second retirement after the restore", result, refusal); got != copied {
		t.Errorf("the second retirement answered %d, want its retained own record at %d below the old birth %d", got, copied, registered.Commit.RegistrationSeq)
	}
	committedNothing(t, r, c, "the second retirement", h.Revision, before)
}
