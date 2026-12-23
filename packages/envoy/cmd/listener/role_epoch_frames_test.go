// The holder epoch on the role frames: each role message a
// listener stores for a role's holder on the holder's own agent subject carries holder_epoch, the
// epoch of the claim the forward that stored it read, and the session relay hands the holder the
// bytes the stream holds, with the holder's own agent subject as Envoy-Subject. A copy a listener
// writes onto a role's kept lane carries no holder_epoch key: it is no forward, and the walk that
// forwards it writes the epoch of the claim that walk reads. The 55-minute fence, the claim each
// forward reads and each dedupe key are as at main, and no row asserts anything of them.
//
// Each row is a listener of its own over a stream of its own (crashRig), and sets up its path with
// the setup of the existing test that reaches it, which its comment names.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// rereadSessionCopyKV is a copy of the session bucket that answers key absent to a direct get, as a
// copy behind key's registration does (absentSessionCopyKV), after running before: a row lands a
// write at the moment a route reads key's record.
type rereadSessionCopyKV struct {
	nats.KeyValue
	key    string
	before func()
}

func (kv rereadSessionCopyKV) Get(key string) (nats.KeyValueEntry, error) {
	if key == kv.key {
		kv.before()
		return nil, nats.ErrKeyNotFound
	}
	return kv.KeyValue.Get(key)
}

// epochFramePrincipal is the principal the rows' listeners take as Dispatch's own
// (useDispatchPrincipal), whose sends alone may carry a role mark.
const epochFramePrincipal = "system:serviceaccount:dispatch:example-dispatch"

// frameHolderEpoch is the holder_epoch key of data, a message's bytes as the stream holds them or
// as the relay sent them: its value, and whether data carries the key at all. A value that is no
// positive integer fails the row: an epoch is a clock reading, never 0, and no epoch is the key
// left out.
func frameHolderEpoch(t *testing.T, what string, data []byte) (uint64, bool) {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatalf("decode %s %s: %v", what, data, err)
	}
	raw, carried := fields["holder_epoch"]
	if !carried {
		return 0, false
	}
	var epoch uint64
	if err := json.Unmarshal(raw, &epoch); err != nil || epoch == 0 {
		t.Fatalf("%s carries holder_epoch %s, which is no positive integer (%v): %s", what, raw, err, data)
	}
	return epoch, true
}

// requireFrameEpoch fails the row unless data, what's bytes, carries holder_epoch want.
func requireFrameEpoch(t *testing.T, what string, data []byte, want uint64) {
	t.Helper()
	if got, carried := frameHolderEpoch(t, what, data); !carried || got != want {
		t.Fatalf("%s carries holder_epoch %d (carried %t), want %d, the epoch of the claim its forward read: %s", what, got, carried, want, data)
	}
}

// requireClaimEpoch fails the row as UNKNOWN unless claim, the claim a row's forward reads as the
// role bucket stream's leader holds it, names holder and carries an epoch: a claim that carries
// none gives a forward no epoch to write, and the row would test nothing.
func requireClaimEpoch(t *testing.T, claim store.RoleClaim, holder string) {
	t.Helper()
	if claim.HolderSessionID != holder || claim.HolderEpoch() == 0 {
		t.Fatalf("UNKNOWN: the claim the forward to %s reads is %+v, which names another session or carries no epoch, so the row tests nothing", holder, claim)
	}
}

// requireForwardedWithEpoch is a row's read of the frames of eventID the session relay handed
// holder's stand-in, among frames, and returns the last of them. It fails the row unless one came,
// and unless each carries Envoy-Subject holder's own agent subject, is the bytes the stream holds
// at its stream sequence on that subject (the relay passes the stored bytes), and carries
// holder_epoch want's epoch, both in those bytes and as the envelope decodes it
// (listenerwire.Envelope.HolderEpoch). want is the claim the forward read: holder's, as the role
// bucket stream's leader held it then (store.Registry.RoleClaimFromLeader).
func requireForwardedWithEpoch(t *testing.T, rig *crashRig, frames []relayedFrame, holder, eventID string, want store.RoleClaim) relayedFrame {
	t.Helper()
	requireClaimEpoch(t, want, holder)
	subject := contracts.LegacyAgentSubject(holder)
	var forwarded []relayedFrame
	for _, frame := range frames {
		if frame.item.EventID == eventID {
			forwarded = append(forwarded, frame)
		}
	}
	if len(forwarded) == 0 {
		t.Fatalf("the relay handed %s no frame of %s; it handed %v", holder, eventID, frameEvents(frames))
	}
	for _, frame := range forwarded {
		what := fmt.Sprintf("the frame of %s the relay handed %s from stream sequence %d", eventID, holder, frame.seq)
		if got := frame.msg.Header.Values(bus.RelayHeaderSubject); !slices.Equal(got, []string{subject}) {
			t.Fatalf("%s carries %s %q, want the holder's own agent subject %s", what, bus.RelayHeaderSubject, got, subject)
		}
		stored, err := readStoredAt(testwait.Context(t), rig.harness.client, subject, frame.seq)
		if err != nil {
			t.Fatalf("read the message %s was relayed from: %v", what, err)
		}
		if stored.Subject != subject || !bytes.Equal(frame.msg.Data, stored.Data) {
			t.Fatalf("%s is %s, want the bytes the stream holds at that sequence on %s, %s (stored on %s)", what, frame.msg.Data, subject, stored.Data, stored.Subject)
		}
		requireFrameEpoch(t, fmt.Sprintf("the message the stream holds at %d on %s", stored.Sequence, subject), stored.Data, want.HolderEpoch())
		if frame.item.HolderEpoch == nil || *frame.item.HolderEpoch != int64(want.HolderEpoch()) {
			t.Fatalf("%s decodes as an envelope whose HolderEpoch is %v, want %d", what, frame.item.HolderEpoch, want.HolderEpoch())
		}
	}
	return forwarded[len(forwarded)-1]
}

// requireStoredWithEpoch fails the row unless holder's own agent subject holds a message of
// eventID and each it holds carries holder_epoch want's epoch: the forward to a holder no relay
// reads, which a row's takeover then copies.
func requireStoredWithEpoch(t *testing.T, rig *crashRig, holder, eventID string, want store.RoleClaim) {
	t.Helper()
	requireClaimEpoch(t, want, holder)
	subject := contracts.LegacyAgentSubject(holder)
	held, err := readStored(testwait.Context(t), rig.harness.client, subject)
	if err != nil {
		t.Fatalf("read what the stream holds on %s: %v", subject, err)
	}
	found := 0
	for _, stored := range held {
		var item contracts.Envelope
		if json.Unmarshal(stored.Data, &item) != nil || item.EventID != eventID {
			continue
		}
		found++
		requireFrameEpoch(t, fmt.Sprintf("the forward of %s the stream holds at %d on %s", eventID, stored.Sequence, subject), stored.Data, want.HolderEpoch())
	}
	if found == 0 {
		t.Fatalf("the stream holds no message of %s on %s", eventID, subject)
	}
}

// requireKeptCopiesCarryNoEpoch fails the row unless role's kept lane holds at least least
// messages and none of them carries a holder_epoch key. A row that copies a frame which carried
// an epoch onto the lane names that copy among least, so a lane with nothing on it does not pass
// for one whose copies dropped the key.
func requireKeptCopiesCarryNoEpoch(t *testing.T, rig *crashRig, role string, least int) {
	t.Helper()
	subject := bus.KeptRoleSubject(role)
	held, err := readStored(testwait.Context(t), rig.harness.client, subject)
	if err != nil {
		t.Fatalf("read what the stream holds on %s: %v", subject, err)
	}
	if len(held) < least {
		t.Fatalf("UNKNOWN: role %s's kept lane holds %d messages, want at least %d, so the row reads no copy it made there", role, len(held), least)
	}
	for _, kept := range held {
		what := fmt.Sprintf("the copy the stream holds at %d on %s", kept.Sequence, subject)
		if got, carried := frameHolderEpoch(t, what, kept.Data); carried {
			t.Fatalf("%s carries holder_epoch %d, want no holder_epoch key: a copy on the kept lane is no forward, and the walk that forwards it writes the epoch of the claim it reads: %s", what, got, kept.Data)
		}
	}
}

// requireAnsweredFor fails the row unless answer is the publish route's 200 for a forward to
// holder, nothing kept.
func requireAnsweredFor(t *testing.T, what string, answer crashPublished, holder string) {
	t.Helper()
	if answer.status != http.StatusOK || answer.Holder != holder || answer.Kept {
		t.Fatalf("%s answered %d %s, want 200 forwarded to %s", what, answer.status, answer.raw, holder)
	}
}

// I-F, the role frames on a holder's own agent subject. Each row reads the stored bytes of its
// forward on the holder's own agent subject and the frame the relay delivers from them: both carry
// holder_epoch, the epoch of the claim the forward read, read from the role bucket stream's leader
// at that moment, and Envoy-Subject is the holder's own agent subject. Each row reads every copy on
// the role's kept lane too, and none carries holder_epoch.
func TestEveryRoleMessageToAHolderCarriesTheEpochOfItsClaim(t *testing.T) {
	t.Parallel()

	// The setup of TestATakeoverCopyThatStopsOrRunsAgainLosesNothing row 1b
	// (crashRecordWhoseClaimNeverLanded): a relayed holder claims the role and is sent role
	// messages through the publish route.
	t.Run("I-F1 the publish route's role send carries its holder's epoch", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		const holder, role = "ses_epoch_frame_send", "epoch-frame-send"
		standIn := rig.relayed(holder, answerDone)
		rig.claim(rig.mux, holder, role)
		want := epochLeaderClaim(t, rig.harness.registry, role)

		answer := rig.publish(role, "a role send to its live holder")

		requireAnsweredFor(t, "the role send", answer, holder)
		frames := crashAwaitEvents(t, standIn, []string{answer.EventID}, nil, holder+", from its own subject")
		requireForwardedWithEpoch(t, rig, frames, holder, answer.EventID, want)
		requireKeptCopiesCarryNoEpoch(t, rig, role, 0)
	})

	// The setup of row 6 (crashRoleTakenBack): a relayed holder claims the role and is sent a
	// message on the role lane.
	t.Run("I-F2 the role lane's forward carries its holder's epoch", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		const holder, role = "ses_epoch_frame_lane", "epoch-frame-lane"
		standIn := rig.relayed(holder, answerDone)
		rig.claim(rig.mux, holder, role)
		want := epochLeaderClaim(t, rig.harness.registry, role)

		item := rig.onLane(role, "a message on the role lane")

		frames := crashAwaitEvents(t, standIn, []string{item.EventID}, nil, holder+", from the role lane's forward")
		requireForwardedWithEpoch(t, rig, frames, holder, item.EventID, want)
		requireKeptCopiesCarryNoEpoch(t, rig, role, 0)
	})

	// The setup of row 10b (crashForwardPastTheFence): a role-lane forward to A waits in A's queue
	// behind another while the listener's clock moves past the fence and B takes the role, so when
	// its publish starts it resolves the holder again (refreshStaleRoleForward) and goes to B. It
	// carries the epoch of B's claim, which that second resolution read, and not A's, which the
	// first read; the forward ahead of it, stored for A, carries A's.
	t.Run("I-F3 a role-lane forward resolved again past the fence carries the new holder's epoch", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		const a, b, role = "ses_epoch_frame_fence_a", "ses_epoch_frame_fence_b", "epoch-frame-fence"
		rig.gone(a)
		rig.claim(rig.away, a, role)
		former := epochLeaderClaim(t, rig.harness.registry, role)
		next := rig.relayed(b, answerDone)
		const blocking = "holds the previous holder's queue"
		held, release := rig.holdForward(blocking)
		blocker := rig.onLane(role, blocking)
		testwait.Receive(t, "the first forward to "+a+" starting", held)
		target := rig.onLane(role, "waits in the previous holder's queue past the fence")
		waitFor(t, "the second forward queued behind the first", func() bool {
			return rig.cfg().roleForwards.outstanding() == 2
		})
		rig.clock.advance(roleKeepWindow - roleWakeInterval + time.Minute)
		rig.claim(rig.mux, b, role)
		want := epochLeaderClaim(t, rig.harness.registry, role)
		requireClaimEpoch(t, former, a)
		if want.HolderEpoch() <= former.HolderEpoch() {
			t.Fatalf("UNKNOWN: %s's claim carries epoch %d, not above %s's %d, so the row cannot tell the two resolutions apart", b, want.HolderEpoch(), a, former.HolderEpoch())
		}

		release()

		frames := crashAwaitEvents(t, next, []string{target.EventID}, nil, b+", from the forward resolved again")
		requireForwardedWithEpoch(t, rig, frames, b, target.EventID, want)
		waitFor(t, "the forward ahead of it stored on "+a+"'s own subject", func() bool {
			return copiesOf(rig.stored(contracts.LegacyAgentSubject(a)), blocker.EventID) > 0
		})
		requireStoredWithEpoch(t, rig, a, blocker.EventID, former)
		requireKeptCopiesCarryNoEpoch(t, rig, role, 0)
	})

	// The setup of row 5 (crashKeptCopyForwardedAndNotRead) and row 13
	// (crashRecordAheadOfAKeptCopy): a message kept while no session holds the role is forwarded
	// by the kept lane's walk (walkKeptRole) to the session that then claims it. The kept copy
	// carries no epoch, and the walk's forward the epoch of the claim the walk read.
	t.Run("I-F4 the kept lane's walk forwards a kept copy with its holder's epoch", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		const holder, role = "ses_epoch_frame_walk", "epoch-frame-walk"
		kept := rig.publish(role, "kept while no session holds the role")
		if kept.status != http.StatusAccepted || !kept.Kept {
			t.Fatalf("publish to the unclaimed role %s: status %d %s; want 202 kept", role, kept.status, kept.raw)
		}
		waitForKeptRoleMessage(t, rig.harness.client, role, kept.EventID)
		standIn := rig.relayed(holder, answerDone)
		rig.claim(rig.mux, holder, role)
		want := epochLeaderClaim(t, rig.harness.registry, role)

		frames := crashAwaitEvents(t, standIn, []string{kept.EventID}, crashKeptCopy, holder+", from the kept lane's walk")

		requireForwardedWithEpoch(t, rig, frames, holder, kept.EventID, want)
		requireKeptCopiesCarryNoEpoch(t, rig, role, 1)
	})

	// The setup of row 1's start and of twoSessionStart (role_takeover_two_sessions_test.go): A
	// holds the role through a listener that is gone, so no relay reads its subject, and is sent a
	// role message, stored with A's epoch; B takes the role, the claim's takeover pass copies the
	// frame to the kept lane (keepTakenRoleFrame), and the walk forwards the copy to B. The copy
	// carries no epoch, and the walk's forward B's.
	t.Run("I-F5 a takeover's copy carries no epoch and its forward by the walk carries the new holder's", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		const a, b, role = "ses_epoch_frame_pass_a", "ses_epoch_frame_pass_b", "epoch-frame-pass"
		rig.gone(a)
		rig.claim(rig.away, a, role)
		former := epochLeaderClaim(t, rig.harness.registry, role)
		sent := rig.sendTo(a, role, 1, "for "+a+", which does not read it")
		requireStoredWithEpoch(t, rig, a, sent[0], former)
		next := rig.relayed(b, answerDone)

		rig.claim(rig.mux, b, role)
		want := epochLeaderClaim(t, rig.harness.registry, role)

		frames := crashAwaitEvents(t, next, sent, crashKeptCopy, b+", handed the takeover's copy of what "+a+" did not read")
		requireForwardedWithEpoch(t, rig, frames, b, sent[0], want)
		requireKeptCopiesCarryNoEpoch(t, rig, role, 1)
	})

	// The setup of twoSessionStart with row 15's control (crashRelayOfTheReleaseBefore): A holds
	// the role through a listener that is gone and is sent a role message, stored with A's epoch;
	// B takes the role with its claim's pass stopped (skipClaimHandover, as row 1 stops it), so no
	// pass copies the frame; A comes back while B holds the role, and A's relay copies the frame to
	// the kept lane (takeOverFrame, keepTakenRoleFrame) and starts the lane's handover, whose walk
	// forwards the copy to B.
	t.Run("I-F6 a relay's copy carries no epoch and its forward by the walk carries the holder's", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		const a, b, role = "ses_epoch_frame_relay_a", "ses_epoch_frame_relay_b", "epoch-frame-relay"
		rig.gone(a)
		rig.claim(rig.away, a, role)
		former := epochLeaderClaim(t, rig.harness.registry, role)
		sent := rig.sendTo(a, role, 1, "for "+a+", which reads it once B holds the role")
		requireStoredWithEpoch(t, rig, a, sent[0], former)
		next := rig.relayed(b, answerDone)
		setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{skipClaimHandover: func(r string) bool { return r == role }})
		rig.claim(rig.mux, b, role)
		want := epochLeaderClaim(t, rig.harness.registry, role)
		if kept := rig.kept(role); len(kept) != 0 {
			t.Fatalf("UNKNOWN: role %s's kept lane holds %v after a claim whose pass was stopped, so a copy there need not be the relay's", role, kept)
		}

		startSessionStandIn(t, rig.url, a, answerDone)
		rig.register(rig.mux, a, "epoch-2")

		awaitAcked(t, rig.consumers, a, rig.seqOn(contracts.LegacyAgentSubject(a), sent[0]))
		frames := crashAwaitEvents(t, next, sent, crashKeptCopy, b+", handed the relay's copy of what "+a+" did not read")
		requireForwardedWithEpoch(t, rig, frames, b, sent[0], want)
		requireKeptCopiesCarryNoEpoch(t, rig, role, 1)
	})

	// The setup of TestAMarkedSendToAFinishedRoleThatAnotherSessionHoldsLiveIsKeptForThatHolder
	// (role_live_holder_handoff_test.go) and the control of
	// TestAMarkedSendReachesTheSessionThatTookTheRoleFromAStoppedAgentWhileTheClaimsCopyIsBehind
	// (role_handoff_copy_behind_test.go): Dispatch's send marked with a role that another session
	// holds live is kept on the role's kept lane (handOffOrKeepRoleSend, keepRoleSend), and the
	// lane's walk forwards it to that holder.
	t.Run("I-F7 a marked send kept for the role's holder carries no epoch and its forward by the walk carries the holder's", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		useDispatchPrincipal(rig.deps, epochFramePrincipal)
		const target, holder, role = "ses_epoch_frame_marked_target", "ses_epoch_frame_marked_holder", "epoch-frame-marked"
		standIn := rig.relayed(holder, answerDone)
		rig.claim(rig.mux, holder, role)
		want := epochLeaderClaim(t, rig.harness.registry, role)

		kept := sendMarkedByDispatch(t, rig.mux, epochFramePrincipal, target, role, "a send marked with a role another session holds live")

		if kept.status != http.StatusAccepted || !kept.Kept {
			t.Fatalf("a send marked with %s to %s while %s holds the role live: status %d, body %s; want 202 kept for the holder", role, target, holder, kept.status, kept.raw)
		}
		frames := crashAwaitEvents(t, standIn, []string{kept.EventID}, crashKeptCopy, holder+", from the kept lane's walk")
		requireForwardedWithEpoch(t, rig, frames, holder, kept.EventID, want)
		requireKeptCopiesCarryNoEpoch(t, rig, role, 1)
	})

	// The setup of TestAKeptRetryDrainedIntoAWithdrawnFrameReachesTheHolder
	// (role_late_forward_retry_test.go): A's late forward is withdrawn while no session holds the
	// role, the sender's retry is kept, A comes back and takes the role, and the kept lane's walk
	// meets the withdrawn frame under the retry's forward id and stores the frame again past it
	// (forwardPastLateFrame). The frame read back carries the epoch of A's earlier claim; the one
	// stored again carries the epoch of the claim the walk read. The withdrawal mark and the kept
	// retry on the kept lane carry none.
	t.Run("I-F8 a withdrawn late forward stored again by the walk carries the epoch the walk read", func(t *testing.T) {
		t.Parallel()
		rig, _ := newLateForwardRig(t)
		const a, role = "ses_epoch_frame_past_a", "epoch-frame-past"
		const message = "a kept retry whose forward id a withdrawn frame holds"
		withdrawn := withdrawLateForwardTo(t, rig, a, "", role, message)
		kept := rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", withdrawn.body)
		var answer listenerwire.PublishResponse
		if err := json.Unmarshal(kept.Body.Bytes(), &answer); err != nil || kept.Code != http.StatusAccepted || !answer.Kept {
			t.Fatalf("the retry, with no live holder, answered %d %s, want 202 kept", kept.Code, kept.Body.String())
		}
		rig.idle(rig.cfg(), role)

		back := comeBack(t, rig, a, role, message, withdrawn.seq, true)
		want := epochLeaderClaim(t, rig.harness.registry, role)

		frames := crashAwaitEvents(t, back, []string{withdrawn.eventID}, nil, a+", from the walk's forward past its withdrawn frame")
		frame := requireForwardedWithEpoch(t, rig, frames, a, withdrawn.eventID, want)
		subject := contracts.LegacyAgentSubject(a)
		past, err := readStoredAt(testwait.Context(t), rig.harness.client, subject, frame.seq)
		if err != nil {
			t.Fatalf("read the frame %s was handed: %v", a, err)
		}
		if frame.seq == withdrawn.seq || !strings.Contains(past.MsgID, withdrawnFrameMark) {
			t.Fatalf("%s was handed the message at %d under message id %q, want the walk's forward past the withdrawn frame at %d", a, frame.seq, past.MsgID, withdrawn.seq)
		}
		first, err := readStoredAt(testwait.Context(t), rig.harness.client, subject, withdrawn.seq)
		if err != nil {
			t.Fatalf("read the withdrawn frame: %v", err)
		}
		if earlier, carried := frameHolderEpoch(t, "the withdrawn frame", first.Data); !carried || earlier == want.HolderEpoch() {
			t.Fatalf("the withdrawn frame carries holder_epoch %d (carried %t), want the epoch of %s's earlier claim, not %d, the epoch of the claim the walk read", earlier, carried, a, want.HolderEpoch())
		}
		requireKeptCopiesCarryNoEpoch(t, rig, role, 2)
	})

	// The setup of I-A13 (TestEveryRoleAnswerThatNamesAHolderCarriesItsEpoch) and of
	// TestAMarkedSendToAFinishedRoleThatAnotherSessionHoldsLiveIsKeptForThatHolder, aimed at the
	// holder itself: Dispatch's send marked with a role whose claim names its target goes on to
	// the target as a send (answerRoleSend), stored on the target's own subject.
	t.Run("I-F9 a marked send whose claim names its target carries the target's epoch", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		useDispatchPrincipal(rig.deps, epochFramePrincipal)
		const holder, role = "ses_epoch_frame_marked_own", "epoch-frame-marked-own"
		standIn := rig.relayed(holder, answerDone)
		rig.claim(rig.mux, holder, role)
		want := epochLeaderClaim(t, rig.harness.registry, role)

		sent := sendMarkedByDispatch(t, rig.mux, epochFramePrincipal, holder, role, "a send marked with the role its target holds")

		if sent.status != http.StatusOK || sent.Recipient != holder || sent.Kept {
			t.Fatalf("a send marked with %s to its holder %s: status %d, body %s; want 200 stored for %s", role, holder, sent.status, sent.raw, holder)
		}
		frames := crashAwaitEvents(t, standIn, []string{sent.EventID}, nil, holder+", from its own subject")
		requireForwardedWithEpoch(t, rig, frames, holder, sent.EventID, want)
		requireKeptCopiesCarryNoEpoch(t, rig, role, 0)
	})

	// The setup of TestAClaimWithoutSoftFromASecondProcessOfOneSessionIdTakesTheRole
	// (role_claim_process_test.go) over the crash rig's relay: a second process of the holder's own
	// session claims the role between two role sends. A new process is a change of holder, so its
	// claim's epoch is raised, and the second frame carries it, above the first frame's.
	t.Run("I-F10 a new process of the same session claiming between two forwards raises the second frame's epoch", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		const holder, role = "ses_epoch_frame_process", "epoch-frame-process"
		standIn := rig.relayed(holder, answerDone)
		if recorder := rig.claimThrough(rig.mux, holder, role, holdingProcess); recorder.Code != http.StatusOK {
			t.Fatalf("%s's process %s claims %s: status %d %s; want 200", holder, holdingProcess, role, recorder.Code, recorder.Body.String())
		}
		before := epochLeaderClaim(t, rig.harness.registry, role)
		first := rig.publish(role, "before the second process claims")
		requireAnsweredFor(t, "the role send before the second process's claim", first, holder)
		frames := crashAwaitEvents(t, standIn, []string{first.EventID}, nil, holder+"'s first process")
		firstFrame := requireForwardedWithEpoch(t, rig, frames, holder, first.EventID, before)
		awaitAcked(t, rig.consumers, holder, firstFrame.seq)

		if recorder := rig.claimThrough(rig.mux, holder, role, secondProcess); recorder.Code != http.StatusOK {
			t.Fatalf("%s's process %s claims %s: status %d %s; want 200", holder, secondProcess, role, recorder.Code, recorder.Body.String())
		}
		after := epochLeaderClaim(t, rig.harness.registry, role)
		if after.HolderSessionID != holder || after.ClientInstanceID != secondProcess {
			t.Fatalf("UNKNOWN: the leader holds %+v after the second process's claim, not %s's claim under %s", after, holder, secondProcess)
		}
		if after.HolderEpoch() <= before.HolderEpoch() {
			t.Fatalf("the second process's claim carries epoch %d, want one above the first process's %d: a new process of the same session is a change of holder", after.HolderEpoch(), before.HolderEpoch())
		}
		second := rig.publish(role, "after the second process claimed")

		requireAnsweredFor(t, "the role send after the second process's claim", second, holder)
		frames = crashAwaitEvents(t, standIn, []string{second.EventID}, nil, holder+"'s second process")
		requireForwardedWithEpoch(t, rig, frames, holder, second.EventID, after)
		requireKeptCopiesCarryNoEpoch(t, rig, role, 0)
	})

	// The setup of TestARetryWhoseHolderMovesBeforeItsForwardPastAWithdrawnFrameReachesTheNewHolder
	// (role_late_forward_unread_test.go): the frame is withdrawn while C holds the role and C receives
	// it past the withdrawal, carrying the epoch of C's claim, which that pass read, and not the epoch
	// of A's, which the withdrawn frame carries. A comes back and takes the role, the retry meets A's
	// withdrawn frame, and while its read of the frame's mark waits (lateMarkRead) B, which never had
	// the message, takes the role. The next pass resolves B and forwards the frame to B
	// (pastWithdrawn.forward) with the frame's first event id, carrying the epoch of B's claim, which
	// that pass read, and not the epoch the withdrawn frame carries.
	t.Run("I-F11 a retry's forward past a withdrawn frame to a new holder carries the new holder's epoch", func(t *testing.T) {
		t.Parallel()
		rig, _ := newLateForwardRig(t)
		const a, b, c, role = "ses_epoch_frame_moved_a", "ses_epoch_frame_moved_b", "ses_epoch_frame_moved_c", "epoch-frame-moved"
		const message = "a withdrawn forward whose role moves under its retry"
		withdrawn := withdrawLateForwardTo(t, rig, a, c, role, message)
		atC := epochLeaderClaim(t, rig.harness.registry, role)
		requireForwardedWithEpoch(t, rig, []relayedFrame{withdrawn.heard}, c, withdrawn.eventID, atC)
		comeBack(t, rig, a, role, message, withdrawn.seq, true)
		toB := rig.relayed(b, answerDone)

		reading, resume := make(chan struct{}), make(chan struct{})
		var read, resumed sync.Once
		resumeRead := func() { resumed.Do(func() { close(resume) }) }
		t.Cleanup(resumeRead)
		setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{lateMarkRead: func(r string, _ uint64) error {
			if r == role {
				read.Do(func() {
					close(reading)
					<-resume
				})
			}
			return nil
		}})
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", withdrawn.body) }()
		testwait.Receive(t, "the retry's read of the withdrawn frame's mark", reading)
		rig.claim(rig.mux, b, role)
		want := epochLeaderClaim(t, rig.harness.registry, role)
		rig.idle(rig.cfg(), role)
		resumeRead()

		answer := requireAnswered(t, "the retry", testwait.Receive(t, "the retry's answer", answered), b)
		if answer.EventID != withdrawn.eventID {
			t.Fatalf("the retry's 200 names event %s, want the withdrawn frame's, %s", answer.EventID, withdrawn.eventID)
		}
		frames := crashAwaitEvents(t, toB, []string{withdrawn.eventID}, nil, b+", from the retry's forward past the withdrawn frame")
		requireForwardedWithEpoch(t, rig, frames, b, withdrawn.eventID, want)
		first, err := readStoredAt(testwait.Context(t), rig.harness.client, contracts.LegacyAgentSubject(a), withdrawn.seq)
		if err != nil {
			t.Fatalf("read the withdrawn frame: %v", err)
		}
		if earlier, carried := frameHolderEpoch(t, "the withdrawn frame", first.Data); !carried || earlier == want.HolderEpoch() {
			t.Fatalf("the withdrawn frame carries holder_epoch %d (carried %t), want the epoch of %s's claim, not %d, the epoch of the claim the retry's last pass read", earlier, carried, a, want.HolderEpoch())
		}
		requireKeptCopiesCarryNoEpoch(t, rig, role, 1)
	})

	// The setup of the in-process retry of TestARolePublishRepeatedUnderOneIdempotencyKeyAnswersTheStoredCopy
	// (role_repeat_answer_test.go, whose seam fails the first forward as one that stored nothing)
	// with the crash rig's holders, as row 10b moves the role: the first pass's forward to A stores
	// nothing (bus.ErrForwardNotStored), B takes the role before the send's next pass, and that pass
	// forwards the send's own envelope to B, with no withdrawn frame met, carrying B's epoch and
	// not A's, which the first pass read.
	t.Run("I-F12 a retry with no withdrawn frame forwards the send's own envelope with the new holder's epoch", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		const a, b, role = "ses_epoch_frame_retry_a", "ses_epoch_frame_retry_b", "epoch-frame-retry"
		const message = "a role send whose first forward stores nothing"
		agentA := contracts.LegacyAgentSubject(a)
		// The routes read their delivery configuration at each request, so the copy set here, before
		// any route ran, is the one every route below forwards through; every forward but the first
		// to A of the row's message goes through the rig's own.
		failing, resume := make(chan struct{}), make(chan struct{})
		var failOnce, resumed sync.Once
		resumeForward := func() { resumed.Do(func() { close(resume) }) }
		t.Cleanup(resumeForward)
		delivery := *rig.deps.delivery
		forward := delivery.forwardRole
		delivery.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
			fails := false
			if subject == agentA && item.PayloadSummary == message {
				failOnce.Do(func() { fails = true })
			}
			if !fails {
				return forward(ctx, subject, item, msgID, timeout, keep)
			}
			close(failing)
			<-resume
			return nil, fmt.Errorf("%w: the row's first forward to %s stored nothing", bus.ErrForwardNotStored, subject)
		}
		rig.deps.delivery = &delivery
		rig.gone(a)
		rig.claim(rig.away, a, role)
		former := epochLeaderClaim(t, rig.harness.registry, role)
		toB := rig.relayed(b, answerDone)
		body := keyedRoleMessage(t, role, crashSender, message)
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
		testwait.Receive(t, "the send's first forward, to "+a, failing)
		rig.claim(rig.mux, b, role)
		want := epochLeaderClaim(t, rig.harness.registry, role)
		requireClaimEpoch(t, former, a)
		if want.HolderEpoch() <= former.HolderEpoch() {
			t.Fatalf("UNKNOWN: %s's claim carries epoch %d, not above %s's %d, so the row cannot tell the two passes' resolutions apart", b, want.HolderEpoch(), a, former.HolderEpoch())
		}

		resumeForward()

		answer := requireAnswered(t, "the send", testwait.Receive(t, "the send's answer", answered), b)
		frames := crashAwaitEvents(t, toB, []string{answer.EventID}, nil, b+", from the send's next pass")
		requireForwardedWithEpoch(t, rig, frames, b, answer.EventID, want)
		if n := copiesOf(rig.stored(agentA), answer.EventID); n != 0 {
			t.Fatalf("%s's own subject holds %d messages of %s, want none: the first pass's forward stored nothing", a, n, answer.EventID)
		}
		requireKeptCopiesCarryNoEpoch(t, rig, role, 0)
	})

	// The setup of TestAMarkedSendWithKeepForReachesItsLiveTargetWhileTheSessionsCopyIsBehind
	// (role_handoff_session_copy_behind_test.go): Dispatch's send marked with a role and a keep time
	// to the role's holder, whose record the listener's copy of the session bucket answers absent.
	// The route reads the claim, then the target's record, and on that miss reads the claim and the
	// record again from the leaders (resolveMarkedKeepSend). Another process of the target's session
	// claims the role while the route reads the record, so the leaders' read finds a raised epoch,
	// and the send carries that epoch, not the one the route's first read found.
	t.Run("I-F13 a marked send whose holder's claim changes before the leaders' read carries the epoch that read found", func(t *testing.T) {
		t.Parallel()
		const stopped, target = "ses_epoch_frame_reread_stopped", "ses_epoch_frame_reread_target"
		taken := takeRoleThroughAnotherListener(t, stopped, target, false)
		first := epochLeaderClaim(t, taken.observer.registry, taken.role)
		requireClaimEpoch(t, first, target)
		type claimed struct {
			claim store.RoleClaim
			err   error
		}
		landed := make(chan claimed, 1)
		var once sync.Once
		swapSessionBucket(t, taken.observer.consumers, taken.observer.sessions, func(kv nats.KeyValue) nats.KeyValue {
			return rereadSessionCopyKV{KeyValue: kv, key: target, before: func() {
				once.Do(func() {
					_, claim, err := taken.observer.registry.SetRoleWithPrevious(testwait.Context(t), store.RoleClaimRequest{
						SessionID: target, MachineID: "test-machine", ClientInstanceID: secondProcess, Role: taken.role,
					})
					landed <- claimed{claim, err}
				})
			}}
		})
		post := keepFrameRoutes(t, taken.observer)

		response := post("send", map[string]any{
			"role": taken.role, "target_session": target, "source": "dispatch",
			"message": "a marked send read again from the leaders", "keep_for": "3h",
		})

		second := testwait.Receive(t, "the claim by another process of "+target+" during the route's read of its record", landed)
		if second.err != nil || second.claim.HolderSessionID != target || second.claim.HolderEpoch() <= first.HolderEpoch() {
			t.Fatalf("UNKNOWN: the claim by %s's process %s landed %+v, %v; want %s's claim above epoch %d, so the row cannot tell the two reads apart",
				target, secondProcess, second.claim, second.err, target, first.HolderEpoch())
		}
		var answer listenerwire.SendResponse
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != http.StatusOK || answer.Recipient != target {
			t.Fatalf("marked send to %s: status %d, body %s (%v); want 200 naming the live recipient", target, response.Code, response.Body.String(), err)
		}
		heard := testwait.Receive(t, target+" to receive the marked send "+answer.EventID, taken.heardNext)
		var got uint64
		if heard.HolderEpoch != nil {
			got = uint64(*heard.HolderEpoch)
		}
		if heard.EventID != answer.EventID || got != second.claim.HolderEpoch() {
			t.Fatalf("%s received %s with holder_epoch %d (0 for none), want %s carrying %d, the epoch of the claim the leaders' read found (the route's first read found %d)",
				target, heard.EventID, got, answer.EventID, second.claim.HolderEpoch(), first.HolderEpoch())
		}
	})
}
