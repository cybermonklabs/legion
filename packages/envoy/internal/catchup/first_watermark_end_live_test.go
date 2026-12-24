//go:build natslive

package catchup_test

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

// storeCreation stores a creation record in c's head key, as a registration's attempt does before
// its commit, and returns the key's revision and the record's sequence on c's head subject.
func storeCreation(r *rig, c *contextClient, revision uint64) (uint64, uint64) {
	r.t.Helper()
	revision = r.writer.WriteHead(c.sid, c.ctx, listenerwire.CatchupContextCreation{Create: true}, revision)
	return revision, r.writer.Landed(c.sid, c.ctx, revision)
}

// pastOtherSubjects stores two notifications on a subject no head subject is and returns the
// sequence of the second, so a scan of a head subject below it passes positions no record of that
// subject holds.
func pastOtherSubjects(r *rig) uint64 {
	r.t.Helper()
	r.writer.Notification("notifications.github.acme.watermark.other", []byte("other subject"))
	return r.writer.Notification("notifications.github.acme.watermark.other", []byte("other subject again"))
}

// A creation-only context of the session, whose head subject ends at its creation while other
// subjects' traffic carries the stream past it, is no earlier context: a registration of another
// context of the session is admitted with its own captured pair as its first watermark, and its
// retry answers the same.
func TestACreationOnlySiblingDoesNotLowerARegistrationFirstWatermark(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	e, n := r.contextOf(1, rigSession, 0), r.contextOf(1, rigSession, 1)
	revision, creation := storeCreation(r, e, 0)
	other := pastOtherSubjects(r)
	if floor := r.streamInfo(bus.Stream).State.FirstSeq; other <= creation+1 || floor != 1 {
		t.Fatalf("E's creation is at %d and the other subject at %d with the stream from %d; want traffic past E's creation+1 and the stream from 1", creation, other, floor)
	}
	copied := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: n.sid, ContextID: n.ctx})
	answer, request := n.admit(n.registerRequest(alphaTopic))
	first := admitted(t, "N's registration beside a creation-only context", answer)
	if first.Commit.RegistrationSeq <= other {
		t.Fatalf("N registered at %d, want past the other subject's traffic at %d", first.Commit.RegistrationSeq, other)
	}
	if first.Commit.Watermark.Seq < copied || first.AccountedSeq != first.Commit.Watermark.Seq || first.AccountedAt.IsZero() || !first.AccountedAt.Equal(first.Commit.Watermark.At) {
		t.Fatalf("N's first watermark is %d at %s beside its captured pair %+v; want that pair, at or past the copy at %d", first.AccountedSeq, first.AccountedAt, first.Commit.Watermark, copied)
	}
	if h := r.writer.Head(e.sid, e.ctx); h.Revision != revision || h.Creation == nil || h.Value != nil {
		t.Fatalf("E's head became %+v during N's registration, want its creation at %d", h, revision)
	}
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: n.sid, ContextID: n.ctx})
	pastOtherSubjects(r)
	head := r.writer.Head(n.sid, n.ctx)
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	retry := admitted(t, "N's retry beside a creation-only context", n.registerWith(retryOf(request)))
	if !sameCommit(retry.Commit, first.Commit) || retry.MailboxStreamID != first.MailboxStreamID || retry.AccountedSeq != first.AccountedSeq || !retry.AccountedAt.Equal(first.AccountedAt) {
		t.Fatalf("N's retry answered %+v under %s with %d at %s, want its saved %+v under %s with %d at %s",
			retry.Commit, retry.MailboxStreamID, retry.AccountedSeq, retry.AccountedAt, first.Commit, first.MailboxStreamID, first.AccountedSeq, first.AccountedAt)
	}
	committedNothing(t, r, n, "N's retry beside a creation-only context", head.Revision, before)
}

// A miss of a head subject below the bound, with the stream starting below it, ends the scan only
// on a positive read of the subject's end: a subject with no message, a forward miss over a record
// the newest read finds inside the range, and a newest read that answers no message each leave the
// scan unproven.
func TestAFirstWatermarkMissWithoutPositiveSubjectEndIsUnproven(t *testing.T) {
	for _, mode := range []string{"empty_subject", "hidden_head_in_range", "newest_miss"} {
		t.Run(mode, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			a := r.start("a", 0, replicaConfig{})
			c := r.contextOf(1, rigSession, 0)
			switch mode {
			case "hidden_head_in_range":
				c.registered(alphaTopic)
			case "newest_miss":
				storeCreation(r, c, 0)
			}
			bound := pastOtherSubjects(r)
			subject := c.contextSubject()
			missed, _ := missPinnedReads(t, a, func(read bus.StreamRead) bool {
				if read.Stream != bus.Stream || read.Subject != subject {
					return false
				}
				return mode == "hidden_head_in_range" && read.Seq != 0 || mode == "newest_miss" && read.Seq == 0
			})
			earlier, err := catchup.HeadBeforeForTest(testnats.Context(t), a.service, c.sid, c.ctx, bound)
			if !catchup.ReadMissPersistingForTest(err) {
				t.Fatalf("headBefore with %s answered earlier %v, error %v; want a persisting miss", mode, earlier, err)
			}
			if mode != "empty_subject" && missed.Load() == 0 {
				t.Fatal("headBefore did not reach the missed read")
			}
		})
	}
}

// A forward miss after a creation-only context's creation ends the scan when a newest read and a
// second forward read both find the subject's next record at or past the bound.
func TestAFirstWatermarkMissEndsAtANextRecordPastItsBound(t *testing.T) {
	for _, mode := range []string{"at_bound", "past_bound"} {
		t.Run(mode, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			a := r.start("a", 0, replicaConfig{})
			c := r.contextOf(1, rigSession, 0)
			revision, creation := storeCreation(r, c, 0)
			bound := pastOtherSubjects(r)
			if _, next := storeCreation(r, c, revision); mode == "at_bound" {
				bound = next
			}
			var missed atomic.Bool
			restore := answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				if read.Stream == bus.Stream && read.Subject == c.contextSubject() && read.Seq == creation+1 && missed.CompareAndSwap(false, true) {
					return bus.SubjectMessage{}, noMessage
				}
				return leader()
			})
			earlier, err := catchup.HeadBeforeForTest(testnats.Context(t), a.service, c.sid, c.ctx, bound)
			restore()
			if err != nil || earlier {
				t.Fatalf("headBefore whose next record is %s answered earlier %v, error %v; want no earlier head", mode, earlier, err)
			}
			if !missed.Load() {
				t.Fatal("headBefore did not reach the missed forward read")
			}
		})
	}
}

// A miss whose stream changed identity after the scan began proves nothing, neither by the
// subject's end nor by the stream's first sequence; under the stable identity the same scan ends.
func TestAFirstWatermarkMissUnderAChangedIdentityIsUnproven(t *testing.T) {
	for _, mode := range []string{"subject_end", "retention_floor"} {
		t.Run(mode, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			a := r.start("a", 0, replicaConfig{})
			c := r.contextOf(1, rigSession, 0)
			_, creation := storeCreation(r, c, 0)
			bound := pastOtherSubjects(r)
			ctx := testnats.Context(t)
			stream, err := r.js.Stream(ctx, bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			const identity = "notifications-after-watermark-scan"
			config := r.streamInfo(bus.Stream).Config
			if config.Metadata == nil {
				config.Metadata = map[string]string{}
			}
			config.Metadata[bus.StreamIDMetadataKey] = identity
			operator := &bus.Client{Conn: r.operator}
			var changed atomic.Bool
			var failed atomic.Pointer[error]
			fail := func(err error) (bus.SubjectMessage, error) {
				failed.Store(&err)
				return bus.SubjectMessage{}, err
			}
			restore := answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				if read.Stream != bus.Stream || read.Subject != c.contextSubject() || read.Seq != creation+1 || !changed.CompareAndSwap(false, true) {
					return leader()
				}
				if _, err := r.js.UpdateStream(ctx, config); err != nil {
					return fail(err)
				}
				if mode == "retention_floor" {
					if err := stream.Purge(ctx, jetstream.WithPurgeSequence(bound)); err != nil {
						return fail(err)
					}
				}
				for {
					status, err := operator.StreamStatus(ctx, bus.Stream, "")
					if err != nil {
						return fail(err)
					}
					if status.ID == identity && (mode != "retention_floor" || status.FirstSequence >= bound) {
						return bus.SubjectMessage{}, noMessage
					}
					select {
					case <-ctx.Done():
						return fail(ctx.Err())
					case <-time.After(10 * time.Millisecond):
					}
				}
			})
			earlier, err := catchup.HeadBeforeForTest(ctx, a.service, c.sid, c.ctx, bound)
			restore()
			if cause := failed.Load(); cause != nil {
				t.Fatalf("change the stream under the scan: %v", *cause)
			}
			if !changed.Load() {
				t.Fatal("headBefore did not reach the identity change")
			}
			if err == nil || catchup.ReadMissPersistingForTest(err) {
				t.Fatalf("headBefore whose %s read came under a changed identity answered earlier %v, error %v; want a refusal for the changed identity", mode, earlier, err)
			}
			if earlier, err := catchup.HeadBeforeForTest(ctx, a.service, c.sid, c.ctx, bound); err != nil || earlier {
				t.Fatalf("headBefore under the stable identity answered earlier %v, error %v; want no earlier head", earlier, err)
			}
		})
	}
}
