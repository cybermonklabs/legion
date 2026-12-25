//go:build natslive

package catchup_test

import (
	"context"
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
// on a positive read of the subject's end: a forward miss over a record the newest read finds inside
// the range, and a newest read that answers no message while the leader's index lists the subject,
// each leave the scan unproven.
func TestAFirstWatermarkMissWithoutPositiveSubjectEndIsUnproven(t *testing.T) {
	for _, mode := range []string{"hidden_head_in_range", "newest_miss"} {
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
			if missed.Load() == 0 {
				t.Fatal("headBefore did not reach the missed read")
			}
		})
	}
}

// A head subject that reads as holding no message ends the scan by one answer of the leader's index of
// that subject, read after the miss: it lists nothing, at a last sequence at or above the bound, under
// the scan's identity, by the answer's own time 72 hours or more after the head key's last write, and
// the stream no longer holds the record of the registration that the head names. Each other answer
// leaves the scan unproven: the subject listed; a last sequence below the bound, as a leader that lost
// its quorum gives; another identity; an index that lists nothing while the stream still holds a
// record of the head, one that its confirmed registration names or one that an unconfirmed head of an
// hour ago has left; and a time less than 72 hours after the write, where the replica's clock is ahead.
func TestAFirstWatermarkMissOverAnEmptySubjectEndsOnlyByAnIndexThatProvesIt(t *testing.T) {
	const creation, confirmed, unconfirmed = "a creation", "a confirmed registration", "an unconfirmed registration"
	for _, row := range []struct {
		name, head string
		age        time.Duration
		// agedOut is whether each record of the head left by age, with every record before it, where the
		// stream else lost them alone.
		agedOut          bool
		answers          func(status *bus.StreamStatus, subject string, bound uint64)
		ends, persisting bool
	}{
		{name: "proved past the bound", head: creation, age: 73 * time.Hour, agedOut: true, ends: true},
		{name: "proved at the bound", head: creation, age: 73 * time.Hour, agedOut: true, ends: true, answers: func(status *bus.StreamStatus, _ string, bound uint64) { status.LastSequence = bound - 1 }},
		{name: "proved over a registration whose record left", head: confirmed, age: 73 * time.Hour, agedOut: true, ends: true},
		{name: "listed", head: creation, age: 73 * time.Hour, agedOut: true, persisting: true, answers: func(status *bus.StreamStatus, subject string, _ uint64) {
			status.Subjects = map[string]uint64{subject: 1}
		}},
		{name: "last sequence below the bound", head: creation, age: 73 * time.Hour, agedOut: true, persisting: true, answers: func(status *bus.StreamStatus, _ string, bound uint64) { status.LastSequence = bound - 2 }},
		{name: "identity changed", head: creation, age: 73 * time.Hour, agedOut: true, answers: func(status *bus.StreamStatus, _ string, _ uint64) { status.ID = "notifications-after-the-miss" }},
		{name: "contradicted by the registration's record", head: confirmed, age: 73 * time.Hour, persisting: true},
		{name: "contradicted by a head written an hour ago", head: unconfirmed, age: time.Hour, persisting: true},
		{name: "72 hours old by the replica's clock alone", head: creation, age: 73 * time.Hour, agedOut: true, persisting: true, answers: func(status *bus.StreamStatus, _ string, _ uint64) {
			status.ServerTime = status.ServerTime.Add(-2 * time.Hour)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			var bound, indexed atomic.Uint64
			a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{EvidenceStatus: func(_ context.Context, subject string, status bus.StreamStatus) (bus.StreamStatus, error) {
				indexed.Add(1)
				if at := bound.Load(); at != 0 && row.answers != nil {
					row.answers(&status, subject, at)
				}
				return status, nil
			}}})
			before := r.writer.Notification("notifications.github.acme.watermark.other", []byte("before the head"))
			c := r.contextOf(1, rigSession, 0)
			switch row.head {
			case creation:
				storeCreation(r, c, 0)
			case confirmed:
				confirmedRegistration(t, a, c)
			case unconfirmed:
				unconfirmedRegistration(t, r, c)
			}
			records := r.writer.Records(c.sid, c.ctx)
			last := pastOtherSubjects(r)
			if row.agedOut {
				ageOutThrough(t, r, records[len(records)-1].Seq)
			} else {
				loseRecords(t, r, c)
				if first := r.streamInfo(bus.Stream).State.FirstSeq; first > before {
					t.Fatalf("%s begins at %d, want the notification at %d still held", bus.Stream, first, before)
				}
			}
			clock.advance(row.age)
			indexed.Store(0)
			bound.Store(last)
			earlier, err := catchup.HeadBeforeForTest(testnats.Context(t), a.service, c.sid, c.ctx, last)
			if indexed.Load() == 0 {
				t.Error("headBefore did not read the subject's index")
			}
			if row.ends {
				if err != nil || earlier {
					t.Fatalf("headBefore answered earlier %v, error %v; want no earlier head", earlier, err)
				}
				return
			}
			if err == nil || catchup.ReadMissPersistingForTest(err) != row.persisting {
				t.Fatalf("headBefore answered earlier %v, error %v; want it unproven, by a persisting miss %t", earlier, err, row.persisting)
			}
		})
	}
}

// confirmedRegistration registers c, has the confirmation that names the registration's sequence
// written and landed, and returns the registration's answer and its request.
func confirmedRegistration(t *testing.T, a *replica, c *contextClient) (listenerwire.CatchupRegisterResult, listenerwire.CatchupRegisterRequest) {
	t.Helper()
	reply, request := c.admit(c.registerRequest(alphaTopic))
	answer := admitted(t, "the registration of "+c.ctx, reply)
	if h := c.r.writer.Head(c.sid, c.ctx); h.Value.Registration.ContextRetirementPair == nil {
		if _, err := catchup.ConfirmHeadForTest(testnats.Context(t), a.service, c.sid, c.ctx); err != nil {
			t.Fatal(err)
		}
	}
	if h := landedHead(t, c.r, c); h.Value.Registration.ContextRetirementPair == nil {
		t.Fatalf("the head of %s names no sequence of its registration: %+v", c.ctx, h.Value)
	}
	return answer, request
}

// ageOutThrough takes the message of ENVOY_NOTIFICATIONS at seq and every one before it out of the
// stream, the state that their age leaves.
func ageOutThrough(t *testing.T, r *rig, seq uint64) {
	t.Helper()
	stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Purge(testnats.Context(t), jetstream.WithPurgeSequence(seq+1)); err != nil {
		t.Fatal(err)
	}
}

// loseRecords takes every record of c's head subject out of ENVOY_NOTIFICATIONS and leaves the
// messages before them, which no age-out does.
func loseRecords(t *testing.T, r *rig, c *contextClient) {
	t.Helper()
	stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Purge(testnats.Context(t), jetstream.WithPurgeSubject(c.contextSubject())); err != nil {
		t.Fatal(err)
	}
}

// An abandoned registration's creation head, whose one record has left ENVOY_NOTIFICATIONS by age and
// which no pass has deleted yet: a tail check and a registration of another context of the session,
// which both compute a first watermark over it, are answered with that context's own captured pair.
func TestACreationHeadWhoseRecordHasLeftRefusesNoFirstWatermarkOfItsSession(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	e, n := r.contextOf(1, rigSession, 0), r.contextOf(1, rigSession, 1)
	revision, creation := storeCreation(r, e, 0)
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: n.sid, ContextID: n.ctx})
	first, request := confirmedRegistration(t, a, n)
	clock.advance(73 * time.Hour)
	ageOutThrough(t, r, creation)
	if h := r.writer.Head(e.sid, e.ctx); h.Revision != revision || h.Creation == nil {
		t.Fatalf("E's head is %+v once its record has left, want its creation at %d", h, revision)
	}
	t.Run("tail_check", func(t *testing.T) { sameWatermark(t, n, first) })
	t.Run("registration", func(t *testing.T) {
		retry := admitted(t, "N's retry beside a creation head whose record has left", n.registerWith(retryOf(request)))
		if !sameCommit(retry.Commit, first.Commit) || retry.AccountedSeq != first.AccountedSeq || !retry.AccountedAt.Equal(first.AccountedAt) {
			t.Errorf("N's retry answered %+v with %d at %s, want %+v with %d at %s", retry.Commit, retry.AccountedSeq, retry.AccountedAt, first.Commit, first.AccountedSeq, first.AccountedAt)
		}
	})
}

func TestALaterRetiredContextWhoseRecordsHaveLeftRefusesNoOlderFirstWatermark(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	older, later := r.contextOf(1, rigSession, 0), r.contextOf(1, rigSession, 1)
	first, _ := confirmedRegistration(t, a, older)
	confirmedRegistration(t, a, later)
	later.retired()
	retired := landedHead(t, r, later)
	syncNow(t, r)
	awaitSourcedSync(t, r)
	clock.advance(73 * time.Hour)
	ageOutThrough(t, r, r.writer.Landed(later.sid, later.ctx, retired.Revision))
	if held := r.writer.Records(later.sid, later.ctx); len(held) != 0 {
		t.Fatalf("the age-out left %d records of the retired context", len(held))
	}
	result := registeredTail(t, "the older heartbeat beside an ambiguous retired sibling", older.tailCheck()).Registration
	if result.AccountedSeq != 0 || !result.AccountedAt.IsZero() {
		t.Errorf("the ambiguous retired sibling contributed %d at %s, want zero with no time", result.AccountedSeq, result.AccountedAt)
	}
	if result.Change != first.Commit.Change || result.Seq != first.Commit.RegistrationSeq || result.Stream != first.Commit.RegistrationStream ||
		result.Watermark.MailboxStreamID != first.MailboxStreamID || result.Watermark.Seq != first.Commit.Watermark.Seq || !result.Watermark.At.Equal(first.Commit.Watermark.At) {
		t.Errorf("the older heartbeat changed its registration capture: %+v, want %+v", result, first)
	}
}

// sameWatermark fails t unless c's tail check answers the first watermark that its registration was
// answered with.
func sameWatermark(t *testing.T, c *contextClient, first listenerwire.CatchupRegisterResult) {
	t.Helper()
	tail := registeredTail(t, "the tail check of "+c.ctx, c.tailCheck()).Registration
	if tail.AccountedSeq != first.AccountedSeq || !tail.AccountedAt.Equal(first.AccountedAt) {
		t.Errorf("the tail check's first watermark is %d at %s, want the registration's %d at %s", tail.AccountedSeq, tail.AccountedAt, first.AccountedSeq, first.AccountedAt)
	}
}

// A forward miss after a creation-only context's creation, which an older state of the stream
// answers beside the creation as the subject's newest message, ends the scan when a newest read and
// a second forward read both find the subject's next record at or past the bound.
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
			older, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), bus.Stream, creation)
			if err != nil {
				t.Fatal(err)
			}
			var missed, ended atomic.Bool
			restore := answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				switch {
				case read.Stream != bus.Stream || read.Subject != c.contextSubject():
				case read.Seq == creation+1 && missed.CompareAndSwap(false, true):
					return bus.SubjectMessage{}, noMessage
				case read.Seq == 0 && missed.Load() && ended.CompareAndSwap(false, true):
					return older, nil
				}
				return leader()
			})
			earlier, err := catchup.HeadBeforeForTest(testnats.Context(t), a.service, c.sid, c.ctx, bound)
			restore()
			if err != nil || earlier {
				t.Fatalf("headBefore whose next record is %s answered earlier %v, error %v; want no earlier head", mode, earlier, err)
			}
			if !missed.Load() || !ended.Load() {
				t.Fatal("headBefore did not reach the older state's end of the subject")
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
