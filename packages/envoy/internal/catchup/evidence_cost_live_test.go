//go:build natslive

package catchup_test

import (
	"context"
	"reflect"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// A context with a confirmed registration and 1,000 retained follow records classifies a further
// follow with no read of its head subject's records (case 35): rows 1 and 2 decide from the
// descriptor and the recovery records, so the cost of a change does not grow with the records the
// head subject retains while the confirmed pair stays included.
func TestAConfirmedRegistrationClassifiesAFollowWithoutReadingItsRecords(t *testing.T) {
	r := newRig(t, rigConfig{})
	server := r.start("server", 0, replicaConfig{})
	c := r.contextOf(0, rigSession, 0)
	c.registered()
	h := r.writer.Head(c.sid, c.ctx)
	if h.Value == nil || h.Value.Registration.Witness == nil {
		t.Fatalf("the head after the registration is %+v, want a confirmed registration", h)
	}
	follow := *h.Value
	follow.StatusBefore = listenerwire.CatchupStatusRegistered
	revision := h.Revision
	landed := r.writer.Landed(c.sid, c.ctx, revision)
	reader := &bus.Client{Conn: r.operator}
	for range 1000 {
		follow.Change = listenerwire.CatchupHeadChange{ID: newChangeID(), Identity: listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}, Kind: listenerwire.CatchupChangeFollow, Topics: []listenerwire.CatchupHeadTouch{}}
		revision = r.writer.WriteHead(c.sid, c.ctx, follow, revision)
		landed = testwait.Until(t, "the follow's head record to land before its next replacement", func() (uint64, bool) {
			msg, err := reader.NextBySubject(testnats.Context(t), bus.Stream, c.contextSubject(), landed+1)
			if err != nil {
				return 0, false
			}
			origin, sourced := contextstate.ReadSourceOrigin(headerValueOf(msg.Header, "Nats-Stream-Source"), catchuptest.ContextRecordsStream, "")
			return msg.Sequence, sourced && origin.Revision == revision
		})
	}
	retained := len(c.records())
	if retained < 1000 {
		t.Fatalf("the head subject retains %d records, want at least 1,000", retained)
	}
	if err := server.service.Stop(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	subject := c.contextSubject()
	var reads atomic.Int64
	r.start("classifier", 2, replicaConfig{hooks: catchup.Hooks{EvidenceRecordReads: func(_ context.Context, read string, _ uint64) {
		if read == subject {
			reads.Add(1)
		}
	}}})
	c.followed(alphaTopic)
	if n := reads.Load(); n != 0 {
		t.Fatalf("the classification of the further follow read the head subject's records %d times, of which it retains %d; want no read", n, retained)
	}
	t.Logf("classified a follow over %d retained head-subject records with no read of them", retained)
}

// Row 3's scan passes a record of an earlier epoch (case 36). In the first run a restore of the
// bucket to a new epoch reuses revisions: the head subject holds the earlier epoch's registration and
// follows, at revisions above the current epoch's registration of the same context, and then that
// registration's own record. The resolver passes the earlier epoch's records and resolves the own
// record's pair; once the current epoch's creation record and own record are gone, under a later
// follow, the fifth row's fourth way compares only current-epoch records, so the earlier epoch's
// record at the stream's first sequence, above the registration's own revision, decides nothing:
// the source's first current record is another context's creation record, written between them,
// and the answer is unavailable. The creation record goes with the own record, as records leave the
// stream oldest first, so the later follow's back-pointer, naming the own record's revision, meets
// the earlier epoch's record before it, of another source epoch.
// In the second run a registration is confirmed in one history of ENVOY_NOTIFICATIONS, and a
// restore from an archive of an earlier history leaves that pair unreached while the registration's
// own record is retained: the resolver scans and resolves the own record's pair.
func TestARow3ScanPassesAnEarlierEpochsRecord(t *testing.T) {
	t.Run("a restore of the bucket to a new epoch", func(t *testing.T) {
		r := newRig(t, rigConfig{})
		c := r.contextOf(1, rigSession, 0)
		bucket := r.streamInfo(catchuptest.ContextRecordsStream).Config
		bucket.Metadata = map[string]string{bus.StreamIDMetadataKey: "evidence-cost-bucket"}
		if _, err := r.js.UpdateStream(testnats.Context(t), bucket); err != nil {
			t.Fatal(err)
		}
		boundary := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
		snapshot, err := testnats.SnapshotStream(testnats.Context(t), r.operator, catchuptest.ContextRecordsStream)
		if err != nil {
			t.Fatal(err)
		}
		_, earlier, _ := unconfirmedRegistration(t, r, c)
		registration := *r.writer.Head(c.sid, c.ctx).Value
		follow := registration
		follow.Registration.Identity.Revision = new(earlier)
		follow.Change = listenerwire.CatchupHeadChange{ID: newChangeID(), Identity: listenerwire.CatchupHeadIdentity{Origin: registration.Change.Identity.Origin}, Kind: listenerwire.CatchupChangeFollow, Topics: []listenerwire.CatchupHeadTouch{}}
		for range 5 {
			earlier = r.writer.WriteHead(c.sid, c.ctx, follow, earlier)
			r.writer.Landed(c.sid, c.ctx, earlier)
		}
		notifications := r.streamInfo(bus.Stream).Config
		notifications.Sources = nil
		if _, err := r.js.UpdateStream(testnats.Context(t), notifications); err != nil {
			t.Fatal(err)
		}
		if err := r.js.DeleteStream(testnats.Context(t), catchuptest.ContextRecordsStream); err != nil {
			t.Fatal(err)
		}
		r.cluster.AwaitMetaApplied(t)
		if err := testnats.RestoreStream(testnats.Context(t), r.operator, catchuptest.ContextRecordsStream, snapshot); err != nil {
			t.Fatal(err)
		}
		r.cluster.AwaitStreamApplied(t, testnats.CatchupStoreAccount, catchuptest.ContextRecordsStream)
		writeBucketRecovery(t, r, "evidence-cost-bucket", boundary, 2)
		catchuptest.AttachHeadSource(t, r.cluster, 2, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq+1)
		floor := r.streamInfo(bus.Stream).State.LastSeq
		creation := r.writer.WriteHead(c.sid, c.ctx, listenerwire.CatchupContextCreation{Create: true}, 0)
		// The bucket keeps one message for each key, so the creation record is sourced only if it
		// lands before the registration replaces it.
		creationSeq := landedAbove(t, r, c, creation, floor)
		other := r.contextOf(1, rigSession, 1)
		landedAbove(t, r, other, r.writer.WriteHead(other.sid, other.ctx, listenerwire.CatchupContextCreation{Create: true}, 0), floor)
		current := listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}
		registration.Registration.Identity, registration.Change.Identity = current, current
		own := r.writer.WriteHead(c.sid, c.ctx, registration, creation)
		if own >= earlier {
			t.Fatalf("the current epoch's registration is at revision %d, want below the earlier epoch's %d", own, earlier)
		}
		ownSeq := landedAbove(t, r, c, own, floor)
		a := r.start("resolver", 2, recoveryReplicaConfig())
		resolvesTo(t, a, c, "the own record behind the earlier epoch's", resolutionWant(3, listenerwire.CatchupResolutionPair, ownSeq, r.writer.RegistrationStream()))

		stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
		if err != nil {
			t.Fatal(err)
		}
		for _, seq := range []uint64{creationSeq, ownSeq} {
			if err := stream.DeleteMsg(testnats.Context(t), seq); err != nil {
				t.Fatal(err)
			}
		}
		later := registration
		later.Registration.Identity.Revision = new(own)
		later.Change = listenerwire.CatchupHeadChange{ID: newChangeID(), Identity: current, Kind: listenerwire.CatchupChangeFollow, Topics: []listenerwire.CatchupHeadTouch{}}
		landedAbove(t, r, c, r.writer.WriteHead(c.sid, c.ctx, later, own), floor)
		var first uint64
		for _, record := range r.writer.Records(c.sid, c.ctx) {
			if record.Seq <= floor && record.Revision > own {
				first = record.Seq
				break
			}
		}
		if first == 0 {
			t.Fatalf("the head subject holds no earlier epoch's record above revision %d", own)
		}
		if err := stream.Purge(testnats.Context(t), jetstream.WithPurgeSequence(first)); err != nil {
			t.Fatal(err)
		}
		if got := r.streamInfo(bus.Stream).State.FirstSeq; got != first {
			t.Fatalf("the stream's first sequence is %d after the purge, want the earlier epoch's record at %d", got, first)
		}
		resolvesTo(t, a, c, "the own record gone behind the earlier epoch's", resolutionWant(6, listenerwire.CatchupResolutionUnavailable, 0, ""))
	})
	t.Run("a confirmation an archive of an earlier history leaves unreached", func(t *testing.T) {
		r := newRig(t, rigConfig{})
		c := r.contextOf(1, rigSession, 0)
		_, revision, seq := unconfirmedRegistration(t, r, c)
		original := r.writer.NotificationsIdentity()
		notifications := r.streamInfo(bus.Stream).Config
		without := notifications
		without.Sources = nil
		if _, err := r.js.UpdateStream(testnats.Context(t), without); err != nil {
			t.Fatal(err)
		}
		archive, err := testnats.SnapshotStream(testnats.Context(t), r.operator, bus.Stream)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.js.UpdateStream(testnats.Context(t), notifications); err != nil {
			t.Fatal(err)
		}
		archived := r.streamInfo(bus.Stream).State.LastSeq
		r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{RecoveryID: "evidence-cost-confirmed-history", PreviousStreamID: original, StreamID: "evidence-cost-confirmed", RestoredThrough: archived})
		v := *r.writer.Head(c.sid, c.ctx).Value
		v.Registration.Identity.Revision, v.Change.Identity.Revision = new(revision), new(revision)
		confirmedPair := native.ContextRetirementPair{Seq: seq, Stream: r.writer.RegistrationStream()}
		v.Registration.ContextRetirementPair = &confirmedPair
		v.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: v.Registration.Identity, ContextRetirementPair: confirmedPair}
		confirmed := r.writer.WriteHead(c.sid, c.ctx, v, revision)
		r.writer.Landed(c.sid, c.ctx, confirmed)
		restoreStreamFrom(t, r, bus.Stream, archive)
		admin, err := r.operator.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		retirements := topology.CatchupRetirementsFixedSettings().Config
		if _, err := admin.AddConsumer(bus.Stream, &retirements, natsgo.Context(testnats.Context(t))); err != nil {
			t.Fatalf("make the restored stream's durable %s: %v", retirements.Durable, err)
		}
		r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{RecoveryID: "evidence-cost-archive", PreviousStreamID: original, StreamID: "evidence-cost-archive-restored", RestoredThrough: archived})
		catchuptest.AttachHeadSource(t, r.cluster, 2, confirmed)
		r.writer.Landed(c.sid, c.ctx, confirmed)
		a := r.start("resolver", 2, recoveryReplicaConfig())
		resolvesTo(t, a, c, "the own record under a confirmation of an unreached history", resolutionWant(3, listenerwire.CatchupResolutionPair, seq, resolutionStream(t, original)))
	})
}

// landedAbove waits until the record of revision of c's head key has landed above sequence floor,
// past the earlier epoch's records that reuse its revision, and returns its sequence.
func landedAbove(t *testing.T, r *rig, c *contextClient, revision, floor uint64) uint64 {
	t.Helper()
	return testwait.Until(t, "the current epoch's head record of revision to land", func() (uint64, bool) {
		for _, record := range r.writer.Records(c.sid, c.ctx) {
			if record.Seq > floor && record.Revision == revision {
				return record.Seq, true
			}
		}
		return 0, false
	})
}

// resolvesTo fails t unless replica a resolves c's registration in force to want.
func resolvesTo(t *testing.T, a *replica, c *contextClient, what string, want contextstate.Resolution) {
	t.Helper()
	got, err := catchup.ResolveForTest(testnats.Context(t), a.service, c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.CatchupResolutionResult, want.CatchupResolutionResult) {
		t.Fatalf("%s resolved to %+v (%s), want %+v", what, got.CatchupResolutionResult, got.Cause, want.CatchupResolutionResult)
	}
}
