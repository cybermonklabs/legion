//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// commitHoldOther is a session beside rigSession, whose registration a hold of rigSession's commit
// leaves alone.
const commitHoldOther = "ses_commit_hold_other"

// heldAtCommit starts a replica that holds the first registration commit of rigSession
// (catchuptest.HoldRegistrationCommit), sends an acknowledged registration of first through it, and
// returns once the replica holds that registration's commit, with the hold, the replica and the
// channel the registration's answer comes on.
func heldAtCommit(t *testing.T, r *rig, first *contextClient) (*catchuptest.CommitHold, *catchup.Service, listenerwire.CatchupRegisterRequest, <-chan asked[registrationReply]) {
	t.Helper()
	var hold *catchuptest.CommitHold
	service := catchuptest.StartWith(t, r.cluster, func(cfg *catchup.Config) { hold = catchuptest.HoldRegistrationCommit(cfg, rigSession) })
	request := acknowledged(t, first, alphaTopic)
	answer := askContextAsync[listenerwire.CatchupRegisterResult](first, listenerwire.CatchupVerbRegister, encode(t, request))
	if err := hold.Reached(testwait.Context(t)); err != nil {
		t.Fatalf("the replica never held the registration of %s at its commit: %v", first.ctx, err)
	}
	return hold, service, request, answer
}

// A registration held at its commit holds no other commit: while the first registration of a
// context of a session is held, a registration of another context of that session commits, and so
// does a registration of another session, and the held one is not answered and its head holds no
// registration. Once released, the held registration is answered for its own change.
func TestARegistrationHeldAtItsCommitLetsTheNextCommitsGoOn(t *testing.T) {
	r := newRig(t, rigConfig{sessions: []string{commitHoldOther}})
	first := r.contextOf(0, rigSession, 0)
	hold, _, request, answer := heldAtCommit(t, r, first)

	r.contextOf(1, rigSession, 1).registered(alphaTopic)
	r.contextOf(0, commitHoldOther, 0).registered(alphaTopic)
	select {
	case got := <-answer:
		raw, _ := json.Marshal(got.answer)
		t.Fatalf("the held registration of %s was answered %s (error %v) before its release", first.ctx, raw, got.err)
	default:
	}
	if h := r.writer.Head(first.sid, first.ctx); h.Value != nil {
		t.Errorf("the head of the held registration of %s holds %+v before its release, want its creation record alone", first.ctx, *h.Value)
	}

	hold.Release()
	got := testwait.Receive(t, "the released registration's answer", answer)
	raw, _ := json.Marshal(got.answer)
	if got.err != nil || got.answer.Change != request.Change {
		t.Fatalf("the released registration of change %s was answered %s (error %v), want an answer for its change", request.Change, raw, got.err)
	}
	t.Logf("the released registration was answered %s", raw)
}

// A stop of the replica ends the registration commit it holds unsent: the stop returns within the
// replica's drain limit, and the context's head holds no registration and the session's slot record
// lists no entry of it.
func TestAStopEndsARegistrationHeldAtItsCommitUnsent(t *testing.T) {
	r := newRig(t, rigConfig{})
	first := r.contextOf(0, rigSession, 0)
	_, service, _, _ := heldAtCommit(t, r, first)

	settings, err := catchup.ReadSettings(catchuptest.Environ(t, r.cluster))
	if err != nil {
		t.Fatalf("the replica's settings: %v", err)
	}
	ctx, cancel := context.WithTimeout(testnats.Context(t), settings.DrainLimit)
	defer cancel()
	if err := service.Stop(ctx); err != nil {
		t.Fatalf("the stop of the replica that holds the registration of %s at its commit: %v", first.ctx, err)
	}
	if h := r.writer.Head(first.sid, first.ctx); h.Value != nil {
		t.Errorf("the head of %s holds %+v after the stop, want its creation record alone", first.ctx, *h.Value)
	}
	slots, revision := slotRecord(t, r, rigSession)
	for _, slot := range slots.Slots {
		if slot.Context == first.ctx {
			t.Errorf("the slot record at %d lists %s after the stop, whose registration's commit was held", revision, first.ctx)
		}
	}
}
