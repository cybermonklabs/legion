//go:build natslive

package catchup_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestTheFirstAcknowledgedRegistrationProvesHistoryBeforeCreating(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	first := c.registerRequest(alphaTopic)
	challenge := challenged(t, "the initial registration", c.registerWith(first))
	if got := syncPut(t, r); got != 0 {
		t.Fatalf("the read-only initial challenge wrote a sync at %d", got)
	}
	request := acknowledging(first, challenge.Challenge)
	admitted(t, "the acknowledged initial registration", c.registerWith(request))
	if got := syncPut(t, r); got == 0 {
		t.Fatal("the first acknowledged registration created its head without a source-progress barrier")
	}
}

func TestAnAcknowledgedCreationWithIncompleteHistoricalEvidenceWritesNothing(t *testing.T) {
	for _, mode := range []string{"listed subject", "below anchor", "another identity", "another epoch", "lost connection"} {
		t.Run(mode, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			var armed atomic.Bool
			a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{EvidenceStatus: func(_ context.Context, subject string, status bus.StreamStatus) (bus.StreamStatus, error) {
				if !armed.Load() {
					return status, nil
				}
				switch mode {
				case "listed subject":
					status.Subjects = map[string]uint64{subject: 1}
				case "below anchor":
					status.LastSequence = 0
				case "another identity":
					status.ID = "another-notifications-identity"
				case "another epoch":
					status.Sources = append([]bus.StreamSource(nil), status.Sources...)
					for i := range status.Sources {
						status.Sources[i].Consumer = catchuptest.HeadSourceConsumer(2)
					}
				}
				return status, nil
			}}})
			c := r.contextOf(1, rigSession, 0)
			first := c.registerRequest(alphaTopic)
			binding := challenged(t, "the initial registration", c.registerWith(first)).Challenge
			request := acknowledging(first, binding)
			before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			armed.Store(true)
			if mode == "lost connection" {
				restore := answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
					if read.Stream == bus.Stream && read.Subject == native.ContextSyncSubject && armed.CompareAndSwap(true, false) {
						catchup.PinnedClientForTest(a.service).Close()
						return bus.SubjectMessage{}, bus.ErrConnectionEnded
					}
					return leader()
				})
				defer restore()
			}
			answer := c.registerWith(request)
			if answer.Refusal == nil || answer.Refusal.Refused != "unavailable" {
				t.Fatalf("the acknowledged creation with %s answered %+v, want unavailable", mode, answer)
			}
			committedNothing(t, r, c, "the incomplete acknowledged creation", 0, before)
		})
	}
}

func TestAnAcknowledgedRegistrationWithARetainedOwnIDStillGetsItsRecoveryChallenge(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	answer, original := c.admit(c.registerRequest(alphaTopic))
	admitted(t, "the original registration", answer)
	c.retired()
	request := c.registerRequest(alphaTopic)
	binding := challenged(t, "the retired context", c.registerWith(request)).Challenge
	request = acknowledging(request, binding)
	request.Change = original.Change
	h := r.writer.Head(c.sid, c.ctx)
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	got := c.registerWith(request)
	if got.Challenge == nil || got.Challenge.Challenge.Reason != "retired" {
		t.Fatalf("the retained own registration id with a matching acknowledgement answered %+v, want its recovery challenge", got)
	}
	committedNothing(t, r, c, "the retained old registration id", h.Revision, before)
}

// An acknowledged registration writes its creation record conditional on the revision its
// acknowledgement binds (R7: "step 2 writes the creation record conditional on the binding's
// `revision`"). A head key holds a delete marker, whose revision the challenge binds; the marker
// goes, as at the end of its time to live, once the acknowledged registration has checked that
// binding and before the guard of its creation record reads the key. The registration writes
// nothing on the head key and answers a new challenge, which binds the key as it now is, at
// revision 0, and the registration that acknowledges that one commits.
func TestAnAcknowledgedCreationWhoseMarkerGoesBeforeItsGuardIsChallengedAgain(t *testing.T) {
	r := newRig(t, rigConfig{})
	head := catchuptest.HeadKey(t, rigSession, contextIDOf(t, rigSession, 0))
	var armed atomic.Bool
	gone := make(chan error, 1)
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{GuardWriting: func(ctx context.Context, kind, subject string) {
		if kind != "creation" || subject != head || !armed.CompareAndSwap(true, false) {
			return
		}
		stream, err := r.js.Stream(ctx, catchuptest.ContextRecordsStream)
		if err == nil {
			err = stream.Purge(ctx, jetstream.WithPurgeSubject(head))
		}
		gone <- err
	}}})
	c := r.contextOf(1, rigSession, 0)
	marker := bus.SubjectWrite{Subject: head, Header: map[string][]string{"KV-Operation": {"DEL"}, "Nats-TTL": {"72h"}}}
	revision, err := (&bus.Client{Conn: r.operator}).PublishIfLastSubjectSequence(testnats.Context(t), catchuptest.ContextRecordsStream, marker, "", 0)
	if err != nil {
		t.Fatalf("store a delete marker on %s: %v", head, err)
	}
	first := c.registerRequest(alphaTopic)
	binding := challenged(t, "the registration over the delete marker", c.registerWith(first)).Challenge
	if binding.Revision != revision {
		t.Fatalf("the challenge over the delete marker at %d binds revision %d", revision, binding.Revision)
	}
	request := acknowledging(first, binding)
	armed.Store(true)
	answer := c.registerWith(request)
	if err := testwait.Receive(t, "the delete marker's end before the creation record's guard", gone); err != nil {
		t.Fatalf("purge the delete marker at %d: %v", revision, err)
	}
	again := challenged(t, "the acknowledged registration whose marker went before its creation record", answer).Challenge
	if again.Revision != 0 || again.Reason != native.ContextChallengeUnknown {
		t.Errorf("the acknowledged registration whose marker went was challenged %+v, want the unknown challenge at revision 0", again)
	}
	if n := a.count(t, head); n != 0 {
		t.Errorf("the registration whose marker went wrote the head key %d times, want none", n)
	}
	admitted(t, "the registration acknowledging the key with no marker", c.registerWith(acknowledging(request, again)))
}
