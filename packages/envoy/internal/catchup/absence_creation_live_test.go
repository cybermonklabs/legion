//go:build natslive

package catchup_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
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
