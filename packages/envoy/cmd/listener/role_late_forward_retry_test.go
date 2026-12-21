package main

// A late forward the publish route withdrew (withdrawLateForward) is never answered 200, and the
// sender's retry under the same key reaches the role's current holder: after the role came back
// to the withdrawn forward's holder, after a listener restart, on another listener, and more than
// an hour after the withdrawal, for as long as the stream keeps the withdrawal mark's id. The rows
// run on a listener whose NATS user holds natsgrant.Listener's grant exactly, as a hub renders it
// (lateForwardHub), so what the route reads to find a withdrawal needs no grant beyond it.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// lateRetryOn says which listener a row's retry goes to.
type lateRetryOn int

const (
	// retryOnTheSameListener: the listener that withdrew the forward.
	retryOnTheSameListener lateRetryOn = iota
	// retryOnTheListenerStartedAgain: that listener started again, which remembers nothing.
	retryOnTheListenerStartedAgain
	// retryOnAnotherListener: another listener of the deployment.
	retryOnAnotherListener
)

// A holds the role; the publish route's forward to A is stored past its fence while the role has
// moved, and withdrawn (withdrawLateForwardTo). Each row then retries the publish under the same
// key, and the message reaches the role's current holder exactly once, answered 200 naming that
// holder and the copy it receives; no row answers 200 with no delivery.
//
//   - (1) The role moved from A to B: the retry resolves B and forwards under B's own subject.
//   - (2) The role moved from A to B and back to A. A's relay acknowledged the withdrawn frame
//     while B held the role (comeBack), so no session will read it. The retry resolves A, and the
//     stream answers its forward a duplicate of that frame, which the stream stored late. The
//     route publishes the frame's takeover copy to the kept lane, which meets the frame's mark,
//     and forwards the frame again under an id past it, so A receives it.
//   - (3) No session held the role when the forward was withdrawn, and A holds it again at the
//     retry.
//   - (4) Row (2)'s case, the retry on the listener that withdrew the forward, started again: the
//     route reads the stream, which kept the mark, and nothing it remembered.
//   - (5) Row (2)'s case, the retry on another listener.
//   - (6) Row (2)'s case, the retry more than an hour after the withdrawal by the route's clock,
//     past the mark's hour on the kept lane, while the stream still holds the mark.
//
// In rows (2) to (6) a second retry, on a listener started for it, is answered 200 for the same
// frame and stores nothing more under an id past the withdrawn frame, an id every listener derives
// alike. The forward past the frame carries the frame's issued_at, so where the stream stored it
// late for that issued_at (frameStoredLate: here, where the rig's own listener stored it with the
// row's clock ahead), the second retry meets it as a duplicate of a late frame and stores its
// takeover copy, which stands: the lane's handover hands A the message once more at most, under
// the same event id, which A's host shows once.
func TestARetryOfAWithdrawnLateForwardReachesTheRolesHolderOnce(t *testing.T) {
	t.Parallel()
	t.Run("a prompt no-record withdrawal reaches the returning holder through the publish route", promptWithdrawalRetryReachesTheReturningHolder)
	for _, row := range []struct {
		name string
		// noHolder withdraws the forward while no session holds the role, where every other row's
		// role is with B.
		noHolder bool
		// back has A come back and take the role before the retry (comeBack).
		back    bool
		retryOn lateRetryOn
		// later moves the route's clock this far past the withdrawal before the retry.
		later time.Duration
	}{
		{name: "(1) the role moved from A to B"},
		{name: "(2) the role moved from A to B and back to A", back: true},
		{name: "(3) no session held the role at the withdrawal, and A holds it again", noHolder: true, back: true},
		{name: "(4) as (2), the retry on the withdrawing listener started again", back: true, retryOn: retryOnTheListenerStartedAgain},
		{name: "(5) as (2), the retry on another listener", back: true, retryOn: retryOnAnotherListener},
		{name: "(6) as (2), the retry more than an hour after the withdrawal", back: true, later: roleKeepWindow + time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig, listenerURL := newLateForwardRig(t)
			const a, b, role = "ses_lateretry_a", "ses_lateretry_b", "lateretry"
			const message = "a publish whose late forward was withdrawn"
			var toB *sessionStandIn
			holderB := ""
			if !row.noHolder {
				toB = rig.relayed(b, answerDone)
				holderB = b
			}
			withdrawn := withdrawLateForwardTo(t, rig, a, holderB, role, message)
			holder, toHolder := b, toB
			if row.back {
				holder, toHolder = a, comeBack(t, rig, a, role, message, withdrawn.seq, true)
			}
			routes := rig.mux
			switch row.retryOn {
			case retryOnTheListenerStartedAgain:
				routes = rig.routesOf(listenerURL, lateForwardMachine)
			case retryOnAnotherListener:
				routes = rig.routesOf(listenerURL, "another-machine")
			}
			rig.clock.advance(row.later)

			answer := requireAnswered(t, "the retry", rig.send(routes, http.MethodPost, "/v1/messages/publish", withdrawn.body), holder)
			heardOnce(t, toHolder, holder, message, answer.EventID)
			if toB != nil && holder != b {
				if extra := framesOf(crashDrain(toB, time.Second), message); len(extra) != 0 {
					t.Fatalf("%s, which no longer holds the role, received the message %d times", b, len(extra))
				}
			}
			if !row.back {
				return
			}
			agent := contracts.LegacyAgentSubject(a)
			past := pastForwards(t, rig, agent)
			if past != 1 {
				t.Fatalf("%s's subject holds %d forwards past a withdrawn frame after the retry, want 1", a, past)
			}
			third, thirdRoutes := rig.listenerOn(listenerURL, "a-third-machine")
			again := requireAnswered(t, "a second retry on a listener started for it",
				rig.send(thirdRoutes, http.MethodPost, "/v1/messages/publish", withdrawn.body), a)
			if again.EventID != answer.EventID {
				t.Fatalf("the second retry's 200 names event %s, the first's %s", again.EventID, answer.EventID)
			}
			if got := pastForwards(t, rig, agent); got != past {
				t.Fatalf("%s's subject holds %d forwards past a withdrawn frame after the second retry, %d before it: the id past the withdrawn frame differs between listeners", a, got, past)
			}
			rig.idle(*third.delivery, role)
			extra := framesOf(crashDrain(toHolder, 2*time.Second), message)
			t.Logf("after the second retry %s received the message %d more times", a, len(extra))
			if len(extra) > 1 || (len(extra) == 1 && extra[0].item.EventID != answer.EventID) {
				t.Fatalf("%s received the message under %v after the second retry, want at most once more, under %s", a, frameEvents(extra), answer.EventID)
			}
		})
	}
}

// A takes the role back before its relay reads the withdrawn frame, so its own consumer still
// holds that frame when the retry comes. The retry forwards the frame again past it, with the
// frame's own event id (pastWithdrawn), and once A's relay runs, A is sent every frame of the
// message under that one event id, the one the retry's 200 names, which A's host shows once.
func TestAForwardPastAWithdrawnFrameKeepsTheFramesEventID(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, b, role = "ses_lateretry_unread_a", "ses_lateretry_unread_b", "lateretry-unread"
	const message = "a withdrawn forward its holder still holds unread"
	rig.relayed(b, answerDone)
	withdrawn := withdrawLateForwardTo(t, rig, a, b, role, message)
	rig.claim(rig.away, a, role)

	answer := requireAnswered(t, "the retry", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", withdrawn.body), a)
	if answer.EventID != withdrawn.eventID {
		t.Fatalf("the retry's 200 names event %s, want the withdrawn forward's, %s", answer.EventID, withdrawn.eventID)
	}
	back := startSessionStandIn(t, rig.url, a, answerDone)
	rig.register(rig.mux, a, "epoch-2")
	got := framesOf(crashAwaitEvents(t, back, []string{withdrawn.eventID}, nil, a+", from its own consumer"), message)
	got = append(got, framesOf(crashDrain(back, 3*time.Second), message)...)
	t.Logf("%s was sent the message %d times", a, len(got))
	for _, frame := range got {
		if frame.item.EventID != withdrawn.eventID {
			t.Fatalf("%s was sent the message under event %s, want only %s, which its host shows once", a, frame.item.EventID, withdrawn.eventID)
		}
	}
}

// A late forward a takeover copied before its withdrawal mark landed stands: the copy reached B,
// which held the role, and the send was answered 200 (withdrawLateForward). A then comes back and
// takes the role back, and the sender's retry, on another listener, meets that frame as a
// duplicate of a late frame: the frame's takeover copy it publishes meets the copy already on the
// kept lane, not a mark, so it is answered 200 for the frame the stream holds and forwards nothing
// past it, and neither A nor B is handed the message again.
func TestARetryOfALateForwardATakeoverCopiedFirstForwardsNothingMore(t *testing.T) {
	t.Parallel()
	rig, listenerURL := newLateForwardRig(t)
	const a, b, role = "ses_lateretry_copied_a", "ses_lateretry_copied_b", "lateretry-copied"
	const message = "a late forward a takeover copied first"
	toB := rig.relayed(b, answerDone)
	rig.gone(a)
	rig.claim(rig.away, a, role)
	body := keyedRoleMessage(t, role, crashSender, message)
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{beforeWithdraw: func(r string, _ uint64) {
		if r == role {
			rig.sweep(rig.cfg(), role)
		}
	}})
	held, release := rig.holdForward(message)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
	testwait.Receive(t, "the publish's forward to "+a+" passing its fence and waiting", held)
	rig.claim(rig.mux, b, role)
	rig.idle(rig.cfg(), role)
	rig.clock.advance(56 * time.Minute)
	release()
	first := requireAnswered(t, "the held publish, whose forward a takeover copied first",
		testwait.Receive(t, "the held publish's answer once its forward was released", answered), a)
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{})
	heardOnce(t, toB, b+", from the takeover's copy", message, first.EventID)
	agent := contracts.LegacyAgentSubject(a)
	back := comeBack(t, rig, a, role, message, rig.awaitStored(agent, first.EventID, "the late forward on "+a+"'s own subject").seq, true)

	retry := requireAnswered(t, "the retry", rig.send(rig.routesOf(listenerURL, "another-machine"), http.MethodPost, "/v1/messages/publish", body), a)
	if retry.EventID != first.EventID {
		t.Fatalf("the retry's 200 names event %s, the copied forward's is %s", retry.EventID, first.EventID)
	}
	if got := copiesOf(rig.stored(agent), first.EventID); got != 1 {
		t.Fatalf("%s's subject holds %d forwards of %s after the retry, want the one the takeover copied", a, got, first.EventID)
	}
	if got := framesOf(crashDrain(back, 2*time.Second), message); len(got) != 0 {
		t.Fatalf("%s received the message %d times, want none: B had it from the copy", a, len(got))
	}
	if got := framesOf(crashDrain(toB, time.Second), message); len(got) != 0 {
		t.Fatalf("%s received the message %d more times after the retry", b, len(got))
	}
}

// A forward past a withdrawn frame can itself be withdrawn: here B takes the role after A received
// the first retry's forward, and that forward's withdrawal mark is stored as the send that stored
// it would store one had the stream stored it late (withdrawLateForward). A takes the role back,
// and a retry on another listener meets the first frame, goes past it, meets the second, and goes
// past that too, under the next id of the chain (withdrawnForwardMsgID): A is handed one forward
// more, under the frame's event id. A retry on yet another listener goes along the same chain to
// that forward and stores nothing more.
func TestARetryForwardsPastEachWithdrawnFrameOfItsChain(t *testing.T) {
	t.Parallel()
	rig, listenerURL := newLateForwardRig(t)
	const a, b, role = "ses_lateretry_chain_a", "ses_lateretry_chain_b", "lateretry-chain"
	const message = "a message whose forward past its withdrawn frame is withdrawn too"
	rig.relayed(b, answerDone)
	withdrawn := withdrawLateForwardTo(t, rig, a, b, role, message)
	back := comeBack(t, rig, a, role, message, withdrawn.seq, true)
	// The handover A's claim started sets back the takeover record of B's first claim while A
	// holds the role. Left to run once B claims again, it finds B holding the role, and the record
	// goes on from where it stopped: it copies the retry's forward, which A has read, to the kept
	// lane ahead of the forward's withdrawal mark.
	rig.idle(rig.cfg(), role)
	first := requireAnswered(t, "the first retry", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", withdrawn.body), a)
	got := framesOf(crashAwaitEvents(t, back, []string{first.EventID}, nil, a+", from the first retry"), message)
	if len(got) != 1 {
		t.Fatalf("%s received the first retry's forward %d times, want once", a, len(got))
	}
	awaitAcked(t, rig.consumers, a, got[0].seq)

	rig.claim(rig.mux, b, role)
	rig.idle(rig.cfg(), role)
	agent := contracts.LegacyAgentSubject(a)
	var past contracts.Envelope
	for _, held := range rig.stored(agent) {
		if held.seq == got[0].seq {
			past = held.item
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if withdrawn, err := withdrawLateForward(ctx, rig.cfg(), role, a, past, got[0].seq, bus.Keep{}); err != nil || !withdrawn {
		t.Fatalf("the forward past the first withdrawn frame was withdrawn %v (%v), want its mark stored", withdrawn, err)
	}
	rig.claim(rig.mux, a, role)

	second := requireAnswered(t, "a retry on another listener", rig.send(rig.routesOf(listenerURL, "another-machine"), http.MethodPost, "/v1/messages/publish", withdrawn.body), a)
	heardOnce(t, back, a+", past the second withdrawn frame", message, withdrawn.eventID)
	if second.EventID != withdrawn.eventID {
		t.Fatalf("the retry's 200 names event %s, want the frame's, %s", second.EventID, withdrawn.eventID)
	}
	if n := copiesOf(rig.stored(agent), withdrawn.eventID); n != 3 {
		t.Fatalf("%s's subject holds %d forwards of %s, want 3: the withdrawn one, the one past it, and the one past that", a, n, withdrawn.eventID)
	}
	requireAnswered(t, "a retry on yet another listener", rig.send(rig.routesOf(listenerURL, "a-third-machine"), http.MethodPost, "/v1/messages/publish", withdrawn.body), a)
	if n := copiesOf(rig.stored(agent), withdrawn.eventID); n != 3 {
		t.Fatalf("%s's subject holds %d forwards of %s after the last retry, want still 3", a, n, withdrawn.eventID)
	}
}

// Reusing a publish key for another role can meet a withdrawn forward on the shared
// holder's subject. That request must not confirm delivery or send past the mark.
func TestAKeyReusedForAnotherRoleMeetsTheFirstRolesWithdrawnFrame(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, b, role, other = "ses_lateretry_reuse_a", "ses_lateretry_reuse_b", "lateretry-reuse", "lateretry-reuse-other"
	const message = "a key a sender reused for another role"
	toB := rig.relayed(b, answerDone)
	withdrawn := withdrawLateForwardTo(t, rig, a, b, role, message)
	comeBack(t, rig, a, role, message, withdrawn.seq, false)
	rig.claim(rig.mux, a, other)
	var fields map[string]any
	if err := json.Unmarshal([]byte(withdrawn.body), &fields); err != nil {
		t.Fatal(err)
	}
	fields["topic"] = contracts.RoleTopicPrefix + other
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}

	recorder := rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", string(body))
	var refusal listenerwire.APIError
	if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil ||
		recorder.Code != http.StatusConflict || refusal.Code == listenerwire.CodeMaybeStored ||
		recorder.Header().Get("Retry-After") != "" {
		t.Fatalf("publish to the second role: got %d %s (Retry-After %q), want 409 without a retry instruction",
			recorder.Code, recorder.Body.String(), recorder.Header().Get("Retry-After"))
	}
	if lines := linesIn(rig.harness.logs.String(), "listener publish", map[string]any{"outcome": "forward_key_conflict"}); len(lines) != 1 {
		t.Fatalf("the listener logged %d key conflicts, want 1", len(lines))
	}
	if got := pastForwards(t, rig, contracts.LegacyAgentSubject(a)); got != 0 {
		t.Fatalf("the second role's holder got %d forwards past the first role's mark, want none", got)
	}
	answer := requireAnswered(t, "retry to the original role",
		rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", withdrawn.body), b)
	heardOnce(t, toB, b, message, answer.EventID)
}

// What a duplicate costs. A duplicate of a frame the stream stored promptly - a retry of a publish
// answered 200 - reads that frame back once and nothing of the kept lane, at any age, however many
// copies the lane holds: here 60, an hour of copies at one a minute, at once, 59 minutes later and
// 61 minutes after the frame. A duplicate of a frame the stream stored late - a retry that meets a
// withdrawn frame (withdrawLateForwardTo) - publishes the frame's takeover copy to the kept lane
// once and reads at most one message there, the one the copy's duplicate verdict names. The row
// counts each on the wire and logs the counts with their time. The holder's session relay reads
// each frame's withdrawal before it sends it to a holder its claim names
// (sessionRelays.takeOverFrame), which is no read of the publish route's: the row counts once the
// relay has delivered the first publish's frame, and holds the late holder's relay before it reads
// anything of the frame (beforeRelayRead) until it has counted. Released, that relay reads the
// kept lane exactly once more: the forward past the withdrawn frame carries the frame's issued_at,
// so it reads as late, and the relay reads its withdrawal mark (relayFrameWithdrawn) before it
// sends it. The hold comes before the relay reads the frame's store time too: the rig records
// that store time's offset (recordStore) once the forward's wait returns, which can be after the
// relay received the frame, and the release comes after the retry's answer, so after that record.
func TestWhatADuplicateReadsOfTheKeptLane(t *testing.T) {
	t.Parallel()
	const copies = 60
	rig, _ := newLateForwardRig(t)
	const a, role = "ses_lateretry_cost_a", "lateretry-cost"
	const message = "a message whose retry meets its forward as a duplicate"
	rig.relayed(a, answerDone)
	rig.claim(rig.mux, a, role)
	body := keyedRoleMessage(t, role, crashSender, message)
	first := requireAnswered(t, "the first publish", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body), a)
	lane := bus.KeptRoleSubject(role)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for i := range copies {
		item := newEnvelope("agent", contracts.RoleTopicPrefix+role, "a kept copy "+strconv.Itoa(i))
		if err := rig.harness.client.PublishStoredAs(ctx, lane, item, bus.KeptMsgID(item.DedupeKey, role)); err != nil {
			t.Fatalf("store kept copy %d: %v", i, err)
		}
	}
	rig.idle(rig.cfg(), role)

	for _, phase := range []struct {
		what string
		// later moves the listener's clock this far before the retry.
		later     time.Duration
		laneReads int64
	}{
		{what: "a duplicate of a frame stored promptly, at once"},
		{what: "a duplicate of a frame stored promptly, 59 minutes later", later: 59 * time.Minute},
		{what: "a duplicate of a frame stored promptly, 61 minutes after it", later: 2 * time.Minute},
	} {
		rig.clock.advance(phase.later)
		cost := watchSendCost(t, rig, role, a)
		started := time.Now()
		retry := requireAnswered(t, phase.what, rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body), a)
		took := time.Since(started)
		frameReads, laneReads, lanePublishes := cost.counts(t, rig)
		if retry.EventID != first.EventID {
			t.Fatalf("%s names event %s, the first publish's is %s", phase.what, retry.EventID, first.EventID)
		}
		t.Logf("%s, with %d kept copies on the lane, made %d reads of the holder's subject, %d reads of the kept lane and %d publishes on it, answered in %s",
			phase.what, copies, frameReads, laneReads, lanePublishes, took)
		if frameReads != 1 || laneReads != phase.laneReads || lanePublishes != 0 {
			t.Fatalf("%s made %d reads of the holder's subject, %d reads of the kept lane and %d publishes on it, want 1, %d and 0",
				phase.what, frameReads, laneReads, lanePublishes, phase.laneReads)
		}
	}

	const lateA, lateB, lateRole = "ses_lateretry_cost_late_a", "ses_lateretry_cost_late_b", "lateretry-cost-late"
	const lateMessage = "a message whose retry meets its withdrawn frame as a duplicate"
	rig.relayed(lateB, answerDone)
	withdrawn := withdrawLateForwardTo(t, rig, lateA, lateB, lateRole, lateMessage)
	back := comeBack(t, rig, lateA, lateRole, lateMessage, withdrawn.seq, true)
	rig.idle(rig.cfg(), lateRole)
	relayMet, relayRelease := make(chan struct{}), make(chan struct{})
	meet := sync.OnceFunc(func() { close(relayMet) })
	releaseRelay := sync.OnceFunc(func() { close(relayRelease) })
	t.Cleanup(releaseRelay)
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{beforeRelayRead: func(sessionID string, frameSeq uint64) {
		if sessionID != lateA || frameSeq <= withdrawn.seq {
			return
		}
		meet()
		<-relayRelease
	}})

	late := watchSendCost(t, rig, lateRole, lateA)
	started := time.Now()
	answer := requireAnswered(t, "the retry of the withdrawn forward", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", withdrawn.body), lateA)
	took := time.Since(started)
	testwait.Receive(t, "the late holder's relay to meet the forward past the withdrawn frame", relayMet)
	frameReads, laneReads, lanePublishes := late.counts(t, rig)
	t.Logf("a duplicate of a frame stored late made %d reads of the holder's subject, %d reads of the kept lane and %d publishes on it, answered in %s",
		frameReads, laneReads, lanePublishes, took)
	if frameReads != 1 || laneReads > 1 || lanePublishes != 1 {
		t.Fatalf("the duplicate of a frame stored late made %d reads of the holder's subject, %d reads of the kept lane and %d publishes on it, want 1, at most 1 and 1", frameReads, laneReads, lanePublishes)
	}
	releaseRelay()
	heardOnce(t, back, lateA, lateMessage, answer.EventID)
	relayedFrameReads, relayedLaneReads, relayedLanePublishes := late.counts(t, rig)
	t.Logf("with the late holder's relay done, the duplicate and the relay made %d reads of the holder's subject, %d reads of the kept lane and %d publishes on it",
		relayedFrameReads, relayedLaneReads, relayedLanePublishes)
	if relayedFrameReads != frameReads || relayedLaneReads != laneReads+1 || relayedLanePublishes != lanePublishes {
		t.Fatalf("the late holder's relay made %d reads of the holder's subject, %d reads of the kept lane and %d publishes on it, want 0, 1 and 0: its one read of the forward's withdrawal mark",
			relayedFrameReads-frameReads, relayedLaneReads-laneReads, relayedLanePublishes-lanePublishes)
	}
}

// A late send that meets, as a duplicate, a frame another request stored in time withdraws
// nothing. The first publish's forward to A waits past its fence (holdForward) while another
// request stores a frame under the same forward id; then A hands the role back, so no session
// holds it and no takeover record copies the frame. Released, the first publish's forward meets
// that frame as a duplicate, late for its own resolution, and stores no mark: the first publish is
// answered 200 for the frame that stands. A comes back, its relay copies the frame to the kept
// lane, since no session holds the role, and B, the role's next holder, receives the message
// exactly once.
//
//   - The sender's retry, on another listener, resolves A, stores the frame and is answered 200.
//     The rig reads that listener's store on the stream's own time, which is in time for the first
//     publish's resolution.
//   - The frame is stored on the row's clock, and so late for the first publish's resolution, and
//     issued on that clock just before: the stream stored it promptly after it was issued
//     (frameStoredLate), which alone keeps the late send from withdrawing it.
func TestALateSendDoesNotWithdrawAFrameAnotherRequestStoredInTime(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// planted stores the frame itself, as the forward of a request the row makes up, where
		// every other row's retry stores it through another listener.
		planted bool
	}{
		{name: "the retry on another listener stores the frame"},
		{name: "a frame issued and stored on the row's clock", planted: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig, listenerURL := newLateForwardRig(t)
			const a, b, role = "ses_lateretry_intime_a", "ses_lateretry_intime_b", "lateretry-intime"
			const message = "a frame another request stored in time"
			rig.gone(a)
			if recorder := rig.claimThrough(rig.away, a, role, lateForwardProcess); recorder.Code != http.StatusOK {
				t.Fatalf("%s claims %s: status %d %s; want 200", a, role, recorder.Code, recorder.Body.String())
			}
			body := keyedRoleMessage(t, role, crashSender, message)
			// The retry's listener is opened first, so the first publish waits for as little as
			// the row needs, inside its own window.
			another := rig.routesOf(listenerURL, "another-machine")
			held, release := rig.holdForward(message)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
			testwait.Receive(t, "the first publish's forward to "+a+" passing its fence and waiting", held)
			rig.clock.advance(56 * time.Minute)
			var frameEvent string
			if row.planted {
				frameEvent = plantForwardOnRowClock(t, rig, a, role, body)
			} else {
				frameEvent = requireAnswered(t, "the retry on another listener", rig.send(another, http.MethodPost, "/v1/messages/publish", body), a).EventID
			}
			releaseRoleThrough(t, rig.away, rig.harness.registry, a, role, lateForwardProcess)
			rig.idle(rig.cfg(), role)
			release()
			first := testwait.Receive(t, "the first publish's answer once its forward was released", answered)
			t.Logf("the first publish answered %d %s", first.Code, first.Body.String())
			if marks := withdrawalMarks(t, rig, role, ""); marks != 0 {
				t.Fatalf("the kept lane holds %d withdrawal marks, want none: the late send withdrew a frame another request stored in time", marks)
			}
			if answer := requireAnswered(t, "the first publish, whose forward met the other request's frame", first, a); answer.EventID != frameEvent {
				t.Fatalf("the first publish's 200 names event %s, want the other request's frame's, %s", answer.EventID, frameEvent)
			}

			toB := rig.relayed(b, answerDone)
			frame := rig.awaitStored(contracts.LegacyAgentSubject(a), frameEvent, "the other request's frame on "+a+"'s own subject")
			comeBack(t, rig, a, role, message, frame.seq, false)
			rig.claim(rig.mux, b, role)
			heardOnce(t, toB, b, message, frameEvent)
		})
	}
}

// plantForwardOnRowClock stores on a's own subject the forward a request of body's message and
// key would store, issued now on the row's clock, under the forward id of that key, and has the
// rig read the stream's time of it on the row's clock too (crashRig.storedAt), as the rig does for
// a forward of its own listener. It returns the forward's event id.
func plantForwardOnRowClock(t *testing.T, rig *crashRig, a, role, body string) string {
	t.Helper()
	var fields struct {
		Message        string `json:"message"`
		IdempotencyKey string `json:"idempotency_key"`
	}
	if err := json.Unmarshal([]byte(body), &fields); err != nil {
		t.Fatal(err)
	}
	item := newEnvelope("agent", contracts.RoleTopicPrefix+role, fields.Message)
	item.SourceSession = crashSender
	item.DedupeKey = roleForwardDedupePrefix + bus.PublishDedupePrefix + fields.IdempotencyKey
	item.IssuedAt = rig.clock.Now().UnixMilli()
	subject := contracts.LegacyAgentSubject(a)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ack, err := rig.harness.client.PublishStoredAck(ctx, subject, item, bus.ForwardMsgID(item.DedupeKey, subject))
	if err != nil || ack.Duplicate {
		t.Fatalf("store the forward of another request on %s: %+v, %v; want it stored", subject, ack, err)
	}
	rig.storeOffsets.Store(ack.Sequence, rig.clock.Now().Sub(time.Now()))
	return item.EventID
}

// A retry kept for the role's next holder is drained into its withdrawn frame: the late forward
// to A was withdrawn while no session held the role, and the sender's retry, which finds no live
// holder, is kept on the kept lane and answered 202. A comes back - its relay copies the withdrawn
// frame, which meets the mark - and takes the role, and the kept lane's drain forwards the kept
// retry under the forward id of its key, which the stream holds the withdrawn frame under. The
// drain reads that frame back, finds its mark through the frame's takeover copy, and forwards the
// frame past it (forwardPastLateFrame), so A receives the message once, under the frame's event
// id.
func TestAKeptRetryDrainedIntoAWithdrawnFrameReachesTheHolder(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, role = "ses_lateretry_kept_a", "lateretry-kept"
	const message = "a kept retry whose forward id a withdrawn frame holds"
	withdrawn := withdrawLateForwardTo(t, rig, a, "", role, message)
	kept := rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", withdrawn.body)
	var answer listenerwire.PublishResponse
	if err := json.Unmarshal(kept.Body.Bytes(), &answer); err != nil || kept.Code != http.StatusAccepted || !answer.Kept {
		t.Fatalf("the retry, with no live holder, answered %d %s, want 202 kept", kept.Code, kept.Body.String())
	}
	rig.idle(rig.cfg(), role)

	back := comeBack(t, rig, a, role, message, withdrawn.seq, true)
	heardOnce(t, back, a, message, withdrawn.eventID)
	if n := pastForwards(t, rig, contracts.LegacyAgentSubject(a)); n != 1 {
		t.Fatalf("%s's subject holds %d forwards past the withdrawn frame, want the drain's one", a, n)
	}
}

func TestAKeptKeyConflictDoesNotBlockTheNextCopy(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, first, second = "ses_lateretry_kept_shared", "lateretry-kept-first", "lateretry-kept-second"
	const message = "a withdrawn forward on the first role"
	withdrawn := withdrawLateForwardTo(t, rig, a, "", first, message)
	comeBack(t, rig, a, first, message, withdrawn.seq, false)

	var fields map[string]any
	if err := json.Unmarshal([]byte(withdrawn.body), &fields); err != nil {
		t.Fatal(err)
	}
	fields["topic"] = contracts.RoleTopicPrefix + second
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	kept := rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", string(body))
	var conflicted listenerwire.PublishResponse
	if err := json.Unmarshal(kept.Body.Bytes(), &conflicted); err != nil || kept.Code != http.StatusAccepted || !conflicted.Kept {
		t.Fatalf("send with no holder: got %d %s, want 202 kept", kept.Code, kept.Body.String())
	}
	next := rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", keyedRoleMessage(t, second, crashSender, "the next kept message"))
	var queued listenerwire.PublishResponse
	if err := json.Unmarshal(next.Body.Bytes(), &queued); err != nil || next.Code != http.StatusAccepted || !queued.Kept {
		t.Fatalf("send behind conflicting copy: got %d %s, want 202 kept", next.Code, next.Body.String())
	}
	rig.idle(rig.cfg(), second)
	cfg := rig.cfg()
	setTakeoverFaults(t, cfg, takeoverFaultSet{skipClaimHandover: func(role string) bool { return role == second }})
	rig.claim(rig.mux, a, second)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	lane := keptLane{role: second}
	head, err := readKeptLaneHead(ctx, cfg.client, lane)
	if err != nil || !head.left {
		t.Fatalf("read the second role's kept copy: head=%+v err=%v", head, err)
	}
	if _, err := walkKeptRole(ctx, cfg, lane, a, liveRoleActEntry, head, rig.clock.Now); err != nil {
		t.Fatalf("a permanent key conflict stopped the drain: %v", err)
	}
	if n := pastForwards(t, rig, contracts.LegacyAgentSubject(a)); n != 0 {
		t.Fatalf("the second role's drain forwarded %d copies past the first role's withdrawal, want none", n)
	}
	if n := copiesOf(rig.stored(contracts.LegacyAgentSubject(a)), queued.EventID); n != 1 {
		t.Fatalf("the holder's subject has %d copies of the next message, want one", n)
	}
	letters := 0
	for _, stored := range rig.stored(contracts.LegacyAgentSubject(crashSender)) {
		if stored.item.Source == "envoy" && stored.item.SourceEventID == conflicted.EventID {
			letters++
		}
	}
	if letters != 1 {
		t.Fatalf("the sender's subject has %d dead letters for the conflicting copy, want one", letters)
	}
}

// Two late sends of one message meet one frame: the first stores it past its fence, withdraws it
// and is answered 504; the second, held as long, meets it as a duplicate, late for its own
// resolution too. A send withdraws only a frame it stored (answeredLateForward), so the second
// stores no mark: it settles the frame through its takeover copy, which meets the first's mark,
// forwards the frame past it to B, which holds the role now, and is answered 200 for that forward,
// naming B and the frame's event id. B receives the message once, and the kept lane holds the one
// mark.
func TestASecondLateSendOfOneFrameForwardsPastItsWithdrawal(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, b, role = "ses_lateretry_twice_a", "ses_lateretry_twice_b", "lateretry-twice"
	const message = "a frame two late sends meet"
	toB := rig.relayed(b, answerDone)
	rig.gone(a)
	rig.claim(rig.away, a, role)
	body := keyedRoleMessage(t, role, crashSender, message)

	// The first two forwards of the message each wait at a gate of their own, in the order they
	// arrive; every later one passes.
	arrived := make(chan int, 2)
	gates := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
	var opened [2]sync.Once
	open := func(i int) { opened[i].Do(func() { close(gates[i]) }) }
	t.Cleanup(func() { open(0); open(1) })
	var forwards atomic.Int32
	hold := func(item contracts.Envelope) {
		if item.PayloadSummary != message {
			return
		}
		if i := int(forwards.Add(1)) - 1; i < len(gates) {
			arrived <- i
			<-gates[i]
		}
	}
	rig.hold.Store(&hold)

	firstAnswered, secondAnswered := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
	go func() { firstAnswered <- rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
	testwait.Receive(t, "the first send's forward to "+a+" waiting", arrived)
	go func() { secondAnswered <- rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
	testwait.Receive(t, "the second send's forward to "+a+" waiting", arrived)
	rig.claim(rig.mux, b, role)
	rig.idle(rig.cfg(), role)
	rig.clock.advance(56 * time.Minute)
	open(0)
	first := testwait.Receive(t, "the first send's answer", firstAnswered)
	open(1)
	second := testwait.Receive(t, "the second send's answer", secondAnswered)
	t.Logf("the first send answered %d %s; the second %d %s", first.Code, first.Body.String(), second.Code, second.Body.String())
	var failure listenerwire.RoleSendFailure
	if err := json.Unmarshal(first.Body.Bytes(), &failure); err != nil || first.Code != http.StatusGatewayTimeout ||
		failure.Reason != string(sendDeliveryFailed) || !strings.Contains(failure.Error, roles.ErrForwardStoredTooLate.Error()) {
		t.Fatalf("the first send, which stored the frame, answered %d %s, want 504 delivery_failed naming %q: the row withdraws nothing",
			first.Code, first.Body.String(), roles.ErrForwardStoredTooLate)
	}
	frame := firstFrameOf(t, rig, a, message)
	answer := requireAnswered(t, "the second send, which met the withdrawn frame as a duplicate", second, b)
	if answer.EventID != frame.item.EventID {
		t.Fatalf("the second send's 200 names event %s, want the frame's, %s", answer.EventID, frame.item.EventID)
	}
	heardOnce(t, toB, b, message, frame.item.EventID)
	if marks := withdrawalMarks(t, rig, role, ""); marks != 1 {
		t.Fatalf("the kept lane holds %d withdrawal marks, want the first send's one alone", marks)
	}
}

// A frame the kept lane's drain forwarded is never late, whatever its issued_at says
// (frameStoredLate): a copy kept 55 minutes is forwarded to A when A takes the role, and the
// stream stores that forward while its acknowledgement is lost, so the walk leaves the copy to the
// next one. The sweep's walk forwards the copy again, the stream answers it a duplicate of the
// drain's own frame, and the walk confirms the copy with nothing more: no takeover copy is stored
// on the kept lane, and A receives the message once. Judged by its issued_at, the frame would be
// late, its takeover copy would stand on the lane, and A would be handed the message again.
func TestADrainDuplicateOfItsOwnForwardOfALongKeptCopyStoresNothingMore(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, role = "ses_lateretry_drained_a", "lateretry-drained"
	const message = "a copy kept 55 minutes whose forward's acknowledgement is lost"
	kept := rig.publish(role, message)
	if kept.status != http.StatusAccepted || !kept.Kept {
		t.Fatalf("the publish to a role nobody holds answered %d %s, want 202 kept", kept.status, kept.raw)
	}
	rig.clock.advance(55 * time.Minute)
	var lost atomic.Bool
	rig.afterStoreOf(func(item contracts.Envelope, ack bus.StoredAck) (bus.StoredAck, error) {
		if item.EventID == kept.EventID && item.KeptAt != nil && !ack.Duplicate && lost.CompareAndSwap(false, true) {
			return bus.StoredAck{}, fmt.Errorf("%w: the row lost the acknowledgement of a forward the stream stored", bus.ErrUnacknowledged)
		}
		return ack, nil
	})
	toA := rig.relayed(a, answerDone)
	rig.claim(rig.mux, a, role)
	rig.idle(rig.cfg(), role)
	if !lost.Load() {
		t.Fatal("the drain never forwarded the kept copy: the row loses no acknowledgement")
	}
	rig.sweep(rig.cfg(), role)
	heardOnce(t, toA, a, message, kept.EventID)
	if events := rig.kept(role); len(events) != 1 {
		t.Fatalf("role %s's kept lane holds %v after the drain met its own forward as a duplicate, want the one kept copy", role, events)
	}
}

// A forward the stream stored in time is not withdrawn when its acknowledgement reaches the
// listener late: the publish's forward to A is stored, its acknowledgement is held while B takes
// the role (with no handover of its own) and the listener's clock moves 56 minutes, and released,
// it is late by the listener's clock alone. Read back, the frame is in time by the stream's own
// clock, so the publish is answered 200 naming A, no mark is stored, and the sweep's takeover pass
// copies the frame to B, which receives the message once. Withdrawn, the mark would land before
// any copy and B would never receive the message.
func TestAForwardTheStreamStoredInTimeAndAcknowledgedLateIsNotWithdrawn(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, b, role = "ses_lateretry_lateack_a", "ses_lateretry_lateack_b", "lateretry-lateack"
	const message = "a forward stored in time whose acknowledgement comes late"
	toB := rig.relayed(b, answerDone)
	rig.gone(a)
	rig.claim(rig.away, a, role)
	body := keyedRoleMessage(t, role, crashSender, message)
	stored, gate := make(chan struct{}), make(chan struct{})
	var heldOnce, releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gate) }) }
	t.Cleanup(release)
	rig.afterStoreOf(func(item contracts.Envelope, ack bus.StoredAck) (bus.StoredAck, error) {
		if item.PayloadSummary == message {
			heldOnce.Do(func() { close(stored) })
			<-gate
		}
		return ack, nil
	})
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{skipClaimHandover: func(r string) bool { return r == role }})
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
	testwait.Receive(t, "the publish's forward to "+a+" stored and its acknowledgement held", stored)
	rig.claim(rig.mux, b, role)
	rig.clock.advance(56 * time.Minute)
	release()
	first := requireAnswered(t, "the publish whose forward the stream stored in time",
		testwait.Receive(t, "the publish's answer once its acknowledgement was released", answered), a)
	if marks := withdrawalMarks(t, rig, role, ""); marks != 0 {
		t.Fatalf("the kept lane holds %d withdrawal marks, want none: the frame was stored in time", marks)
	}
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{})
	rig.sweep(rig.cfg(), role)
	heardOnce(t, toB, b, message, first.EventID)
}

// An edge listener stores nothing on a kept lane, so it cannot ask the stream whether a late frame
// it meets as a duplicate was withdrawn: the frame of a withdrawn late forward, met by an edge
// listener's send, is answered 503 with code maybe_stored and Retry-After 1 under
// lateFrameUnsettledPrefix, recorded forward_unsettled, and the kept lane holds nothing more.
func TestAnEdgeListenerMeetingALateFrameAnswersItUnsettled(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, b, role = "ses_lateretry_edge_a", "ses_lateretry_edge_b", "lateretry-edge"
	const message = "a late frame an edge listener meets"
	rig.relayed(b, answerDone)
	withdrawLateForwardTo(t, rig, a, b, role, message)
	frame := firstFrameOf(t, rig, a, message)
	before := rig.kept(role)

	edge := rig.cfg()
	edge.edge = &edgeGrant{}
	withdrawn, err := withdrawLateForward(t.Context(), edge, role, a, frame.item, frame.seq, bus.Keep{})
	if withdrawn || err == nil {
		t.Fatalf("edge withdrawal returned (%t, %v), want a refusal", withdrawn, err)
	}
	deps := &listenerDeps{client: rig.deps.client, registry: rig.deps.registry, sessions: rig.deps.sessions,
		consumers: rig.deps.consumers, delivery: &edge, confirmed: newConfirmedRecord(t)}
	item := frame.item
	item.DedupeKey = strings.TrimPrefix(item.DedupeKey, roleForwardDedupePrefix)
	recorder := httptest.NewRecorder()
	send := &roleSend{w: recorder, record: &requestRecord{logger: edge.logger, line: "listener publish", laneKey: "topic", item: &item},
		d: deps, ctx: t.Context(), item: item, role: role, arrived: time.Now()}
	send.hold(roles.Resolution{State: roles.Live, Holder: a})
	if _, _, answered := send.standing(t.Context(), frame.seq); !answered {
		t.Fatalf("the edge listener's send settled the late frame %d itself and answered nothing, want the 503 of a frame it cannot settle", frame.seq)
	}
	var refusal listenerwire.APIError
	if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil || recorder.Code != http.StatusServiceUnavailable ||
		refusal.Code != listenerwire.CodeMaybeStored || recorder.Header().Get("Retry-After") != "1" ||
		!strings.HasPrefix(refusal.Error, lateFrameUnsettledPrefix+": ") {
		t.Fatalf("the edge listener answered %d %s (Retry-After %q), want 503 code %s under %q with Retry-After 1",
			recorder.Code, recorder.Body.String(), recorder.Header().Get("Retry-After"), listenerwire.CodeMaybeStored, lateFrameUnsettledPrefix)
	}
	if lines := linesIn(rig.harness.logs.String(), "listener publish", map[string]any{"outcome": string(outcomeLateFrameUnsettled)}); len(lines) != 1 {
		t.Fatalf("the listener wrote %d request lines recorded %s, want 1", len(lines), outcomeLateFrameUnsettled)
	}
	if after := rig.kept(role); len(after) != len(before) {
		t.Fatalf("role %s's kept lane holds %v after the edge listener's send, %v before it: the edge stored on the lane", role, after, before)
	}
}

// A copy that a session received stands for good, whatever its age: nothing on the kept lane tells
// a copy the walk handed to a holder from one whose hour ended with no holder, so a frame whose
// copy reached another session is never handed out again. H holds the role, and the publish's
// frame F is stored for H, in time or late, and stands, since H still holds the role. X takes the
// role before H reads F: the claim's takeover pass copies F to the kept lane, and the drain hands
// the copy to X, which receives the message once. H comes back, its relay meets F while X holds the
// role and copies it again, which the stream answers a duplicate of that copy, and H takes the role
// back. More than an hour after the copy was stored, the sender's retry resolves H and meets F as a
// duplicate: it is answered 200 for F, nothing is forwarded past F, H receives nothing, and X
// receives nothing more.
func TestARetryAfterTheHourLeavesACopyAnotherSessionReceivedStanding(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// late stores F past its fence, while H still holds the role.
		late bool
	}{
		{name: "a frame stored in time"},
		{name: "a frame stored late", late: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig, _ := newLateForwardRig(t)
			const h, x, role = "ses_lateretry_delivered_h", "ses_lateretry_delivered_x", "lateretry-delivered"
			const message = "a frame whose copy another session received"
			toX := rig.relayed(x, answerDone)
			rig.gone(h)
			rig.claim(rig.away, h, role)
			body := keyedRoleMessage(t, role, crashSender, message)
			var first listenerwire.PublishResponse
			if row.late {
				held, release := rig.holdForward(message)
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() { answered <- rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
				testwait.Receive(t, "the publish's forward to "+h+" passing its fence and waiting", held)
				rig.clock.advance(56 * time.Minute)
				release()
				first = requireAnswered(t, "the publish whose late forward's holder still holds the role",
					testwait.Receive(t, "the publish's answer once its forward was released", answered), h)
			} else {
				first = requireAnswered(t, "the publish", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body), h)
			}
			if marks := withdrawalMarks(t, rig, role, ""); marks != 0 {
				t.Fatalf("the kept lane holds %d withdrawal marks, want none: %s held the role", marks, h)
			}
			frame := rig.awaitStored(contracts.LegacyAgentSubject(h), first.EventID, "the frame on "+h+"'s own subject")

			rig.claim(rig.mux, x, role)
			rig.idle(rig.cfg(), role)
			heardOnce(t, toX, x, message, first.EventID)
			back := comeBack(t, rig, h, role, message, frame.seq, true)
			rig.idle(rig.cfg(), role)
			rig.clock.advance(roleKeepWindow + time.Minute)

			retry := requireAnswered(t, "the retry more than an hour after the copy", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body), h)
			if retry.EventID != first.EventID {
				t.Fatalf("the retry's 200 names event %s, want the frame's, %s", retry.EventID, first.EventID)
			}
			rig.idle(rig.cfg(), role)
			if got := framesOf(crashDrain(back, 3*time.Second), message); len(got) != 0 {
				t.Fatalf("%s received the message %d times after the retry, want none: %s received it from the copy", h, len(got), x)
			}
			if got := framesOf(crashDrain(toX, time.Second), message); len(got) != 0 {
				t.Fatalf("%s received the message %d more times after the retry", x, len(got))
			}
			if n := pastForwards(t, rig, contracts.LegacyAgentSubject(h)); n != 0 {
				t.Fatalf("%s's subject holds %d forwards past the frame, want none", h, n)
			}
		})
	}
}

// A dead letter names the key the sender gave the dropped message, its idempotency_key without the
// publish route's prefix, and tells the sender to send the message again as a new message with a
// new key: a retry under the same key is the same request, which Envoy answers as it answered the
// first send. A takeover's copy carries a dedupe key of its own, and its letter names the key of
// the message it copied, which the copy's message id keeps.
func TestADeadLetterNamesTheMessagesKeyAndAsksForANewOne(t *testing.T) {
	t.Parallel()
	const role, sender, idempotencyKey = "lateretry-letter", "ses_lateretry_letter_sender", "a-key-the-sender-gave"
	stored := bus.StoredMessage{Sequence: 7, Time: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)}
	dropped := stored.Time.Add(time.Hour + time.Minute)
	item := contracts.MessageEnvelope(contracts.Message{Source: "agent", SourceSession: sender, Text: "a dropped message"},
		contracts.RoleTopicPrefix+role, bus.PublishDedupePrefix+idempotencyKey)
	const frameSeq = 3
	copied := item
	copied.DedupeKey = takenFrameDedupeKey(item.DedupeKey, frameSeq)
	for _, tc := range []struct {
		name  string
		item  contracts.Envelope
		msgID string
	}{
		{"a copy the publish route kept", item, bus.KeptMsgID(item.DedupeKey, role)},
		{"a takeover's copy of a frame the publish route forwarded", copied, takenFrameMsgID(item.DedupeKey, role, frameSeq)},
	} {
		at := stored
		at.MsgID = tc.msgID
		letter, _ := keptRoleDeadLetter(role, at, tc.item, dropped, keptRoleDrop{reason: deadLetterExpired})
		for _, want := range []string{"The key of the message is " + idempotencyKey + ".", "send it as a new message with a new key"} {
			if !strings.Contains(letter.Payload, want) {
				t.Fatalf("%s: the dead letter does not say %q:\n%s", tc.name, want, letter.Payload)
			}
		}
	}
}
