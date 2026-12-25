//go:build natslive

package catchup_test

import (
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

// ownRetirementRecord is the message of ENVOY_NOTIFICATIONS that holds the record of change, the
// retirement of c.
func ownRetirementRecord(t *testing.T, r *rig, c *contextClient, change string) bus.SubjectMessage {
	t.Helper()
	for _, record := range r.writer.Records(c.sid, c.ctx) {
		if record.Value != nil && record.Value.Change.ID == change {
			msg, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), bus.Stream, record.Seq)
			if err != nil {
				t.Fatal(err)
			}
			return msg
		}
	}
	t.Fatalf("the retirement %s of %s has no sourced record", change, c.ctx)
	return bus.SubjectMessage{}
}

// After a restore of the bucket with restored_through 100, records of the earlier bucket at
// revisions 101 to 110 stay in ENVOY_NOTIFICATIONS, and a retirement at revision 105 after the
// restore must not be dated by them: the records of an epoch the restore ended name changes of the
// bucket it replaced, and those of the current epoch repeat, or follow, a retirement whose origin is
// that bucket, which the restore dates. Each names the revision its write expected, the record's
// before it. A record other than those old ones aged out, so the stream's first sequence is above 1.
func TestEarlierEpochRevisionsDoNotDateARetirementAtAReusedRevision(t *testing.T) {
	for _, oldOrigin := range []bool{false, true} {
		t.Run(fmt.Sprintf("old_retirement_origin_%t", oldOrigin), func(t *testing.T) {
			r := newRig(t, rigConfig{})
			a := r.start("a", 0, replicaConfig{})
			c, retired := collectableRetirement(t, r)
			sample := ownRetirementRecord(t, r, c, retired.Value.Change.ID)
			template := *retired.Value
			template.Change.ID = newChangeID()
			template.Change.Identity.Origin = r.writer.ContextRecordsIdentity()
			template.Collect = &listenerwire.CatchupHeadCollect{Keys: 1}
			var bodies [10][]byte
			for i := range bodies {
				template.ExpectedRevision = uint64(100 + i)
				bodies[i] = encode(t, template)
			}
			writeBucketRecovery(t, r, r.writer.ContextRecordsIdentity(), 100, 2)
			catchuptest.AttachHeadSource(t, r.cluster, 2, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq+1)
			pauseHeadSource(t, r, 2)
			stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			if err := stream.Purge(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			first := r.writer.Notification(betaTopic, []byte("aged out independently of the old head records"))
			if got := r.streamInfo(bus.Stream).State.FirstSeq; got != first || got <= 1 {
				t.Fatalf("the unrelated notification left first sequence %d, want its stored sequence %d above 1", got, first)
			}
			origin := r.writer.ContextRecordsIdentity()
			consumer := "envoy_context_heads_1"
			if oldOrigin {
				origin, consumer = template.Change.Identity.Origin, "envoy_context_heads_2"
			}
			var read atomic.Int64
			answerPinnedReads(t, a, func(request bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				if request.Stream != bus.Stream || request.Subject != c.contextSubject() || request.Seq == 0 {
					return leader()
				}
				n := read.Add(1)
				if n > int64(len(bodies)) {
					return bus.SubjectMessage{}, noMessage
				}
				msg := sample
				msg.Sequence, msg.Data = request.Seq, bodies[n-1]
				msg.Header = map[string][]string{"Nats-Stream-Source": {fmt.Sprintf("%s:C=%s %d", catchuptest.ContextRecordsStream, contextstate.SourceHash(consumer), 100+n)}}
				return msg, nil
			})
			before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			passed, err := catchup.RetirementDueAtForTest(testnats.Context(t), a.service, c.sid, c.ctx, 105, origin)
			if passed {
				t.Fatalf("old-epoch revisions 101..110 dated the new retirement at 105: %v", err)
			}
			if read.Load() < 5 {
				t.Fatalf("the search examined only %d old-epoch records", read.Load())
			}
			if got := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; got != before {
				t.Fatalf("the retirement dating wrote at %d after %d", got, before)
			}
		})
	}
}

// A restore of ENVOY_NOTIFICATIONS between the read that the dating takes its first sequence from
// and the read of the retirement's records ends the dating with an error: the first sequence of the
// stream before the restore dates nothing in the stream after it.
func TestANotificationsRestoreBetweenRetirementDatingReadsInvalidatesTheFirstSequence(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c, retired := collectableRetirement(t, r)
	own := ownRetirementRecord(t, r, c, retired.Value.Change.ID)
	stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Purge(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	first := r.writer.Notification(betaTopic, []byte("first sequence above one"))
	if got := r.streamInfo(bus.Stream).State.FirstSeq; got != first || got <= 1 {
		t.Fatalf("the unrelated notification left first sequence %d, want its stored sequence %d above 1", got, first)
	}
	value := *retired.Value
	value.Change.ID = newChangeID()
	value.Collect = &listenerwire.CatchupHeadCollect{Keys: 1}
	body := encode(t, value)
	var restored atomic.Bool
	answerPinnedReads(t, a, func(request bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if request.Stream == bus.Stream && request.Subject == c.contextSubject() && request.Seq != 0 && restored.CompareAndSwap(false, true) {
			r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{
				RecoveryID: "retirement-dating-restore", PreviousStreamID: r.writer.NotificationsIdentity(),
				StreamID: "retirement-dating-after-restore", RestoredThrough: r.streamInfo(bus.Stream).State.LastSeq,
			})
			msg := own
			msg.Sequence, msg.Data = request.Seq, body
			return msg, nil
		}
		return leader()
	})
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	passed, err := catchup.RetirementDueAtForTest(testnats.Context(t), a.service, c.sid, c.ctx, retired.Revision, retired.Value.Change.Identity.Origin)
	if !restored.Load() || passed || err == nil {
		t.Fatalf("the dating across the notifications restore returned %t, %v; restore reached %t", passed, err, restored.Load())
	}
	if got := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; got != before {
		t.Fatalf("the retirement dating wrote at %d after %d", got, before)
	}
}
