//go:build natslive

package catchup_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestARegistrationFencesAnInterposedFollowAtAdoptionAndOrdinaryStart(t *testing.T) {
	for _, adoption := range []bool{false, true} {
		name := "ordinary start"
		if adoption {
			name = "adoption"
		}
		t.Run(name, func(t *testing.T) {
			requestForms(t, func(t *testing.T, manifest bool) {
				var r *rig
				var c *contextClient
				var topics []string
				if adoption {
					s := activateDistinctSet(t)
					r, c, topics = s.g.r, s.c, transferFollowed
				} else {
					r = newRig(t, rigConfig{})
					r.start("a", 0, replicaConfig{})
					c = r.contextOf(1, rigSession, 0)
					c.registered(alphaTopic)
					topics = []string{alphaTopic}
				}
				observed := registeredTail(t, "the flagged snapshot", requestTail(t, c, listenerwire.CatchupTailRequest{RequestID: newRequestID(), RegistrationSet: new(true)}))
				c.followed(betaTopic)
				request := c.registerRequest(topics...)
				request.ExpectsChange = new(observed.Registration.NewestChange)
				body := registrationBody(t, c, request, manifest)
				before := r.writer.Head(c.sid, c.ctx).Revision
				bucket := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
				registrationMoved(t, "the registration after another instance's follow", request.Change, askContext[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, body))
				committedNothing(t, r, c, "the refused snapshot", before, bucket)
				if !following(t, c, betaTopic) {
					t.Fatal("the refused snapshot dropped the interposed follow")
				}
				next := registeredTail(t, "the refreshed snapshot", requestTail(t, c, listenerwire.CatchupTailRequest{RequestID: newRequestID(), RegistrationSet: new(true)}))
				h := r.writer.Head(c.sid, c.ctx)
				if next.Registration.NewestChange != h.Value.Change.ID || next.Registration.Change != h.Value.Registration.ID {
					t.Errorf("the refreshed snapshot answered %+v, want newest %s and registration %s", next.Registration, h.Value.Change.ID, h.Value.Registration.ID)
				}
				if adoption && !slices.Equal(next.Registration.Follows, slices.Sorted(slices.Values(h.Value.Follows))) {
					t.Errorf("the adoption snapshot follows %v, want current head follows %v", next.Registration.Follows, h.Value.Follows)
				}
			})
		})
	}
}

func TestTwoAcknowledgedRegistrationsCannotReplaceTheFirstActivation(t *testing.T) {
	r := newRig(t, rigConfig{})
	a, histories, logs := startGate(r)
	g := &gate{t: t, r: r, a: a, histories: histories, logs: logs, sid: rigSession, keyState: native.TransferOpen}
	transferID := id.New()
	histories.Set(rigSession, moved(t, transferID))
	key := g.put(g.key(native.TransferOpen, transferID, ""))
	first := r.contextOf(1, rigSession, 0)
	second := r.contextOf(2, rigSession, 0)
	request := first.registerRequest(betaTopic)
	challenge := challenged(t, "the shared initial challenge", first.registerWith(request))
	one := acknowledging(request, challenge.Challenge)
	activated := g.activation(first, first.registerWith(one), key)
	two := second.registerRequest(betaTopic)
	two.Acknowledges = &challenge.Challenge
	before := r.writer.Head(second.sid, second.ctx).Revision
	bucket := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	answer := second.registerWith(two)
	if answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalRegistrationMoved {
		t.Fatalf("the second acknowledgement answered %+v, want registration_moved", answer)
	}
	committedNothing(t, r, second, "the second acknowledgement", before, bucket)
	if h := r.writer.Head(second.sid, second.ctx); h.Value.Registration.ID != activated.Commit.Change || !slices.Equal(h.Value.Registration.Accepted, activated.Accepted) {
		t.Errorf("the second acknowledgement replaced the activation with %+v", h.Value)
	}
	before, bucket = r.writer.Head(first.sid, first.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	retry := admitted(t, "the first acknowledgement sent again", first.registerWith(retryOf(one)))
	if !sameCommit(retry.Commit, activated.Commit) {
		t.Errorf("the first acknowledgement sent again answered %+v, want its activation's %+v", retry.Commit, activated.Commit)
	}
	committedNothing(t, r, first, "the first acknowledgement sent again", before, bucket)
}
