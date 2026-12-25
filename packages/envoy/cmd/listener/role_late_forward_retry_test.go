package main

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

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type lateRetryOn int

const (
	retryOnTheSameListener lateRetryOn = iota
	retryOnTheListenerStartedAgain
	retryOnAnotherListener
)

func TestARetryOfAWithdrawnLateForwardReachesTheRolesHolderOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		noHolder bool
		back     bool
		retryOn  lateRetryOn
		later    time.Duration
	}{
		{name: "(1) the role moved from A to B"},
		{name: "(2) the role moved from A to B and back to A", back: true},
		{name: "(3) no session held the role at the withdrawal, and A holds it again", noHolder: true, back: true},
		{name: "(4) as (2), the retry on the withdrawing listener started again", back: true, retryOn: retryOnTheListenerStartedAgain},
		{name: "(5) as (2), the retry on another listener", back: true, retryOn: retryOnAnotherListener},
		{name: "(6) as (2), the retry more than an hour after the withdrawal", back: true, later: roleKeepWindow + time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, listenerURL := newLateForwardRig(t)
			const a, b, role = "ses_lateretry_a", "ses_lateretry_b", "lateretry"
			const message = "a publish whose late forward was withdrawn"
			holderB := b
			if row.noHolder {
				holderB = ""
			}
			withdrawn := withdrawLateForwardTo(t, rig, a, holderB, role, message)
			toB := withdrawn.toB
			holder, toHolder, shown := b, toB, withdrawn.heard
			if row.back {
				holder, toHolder = a, comeBack(t, rig, a, role, message, withdrawn.seq, true)
			}
			if row.noHolder {
				shown = heardOnce(t, toHolder, a+", from the kept copy past the withdrawn frame", message, withdrawn.eventID)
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
			if answer.EventID != withdrawn.eventID {
				t.Fatalf("the retry's 200 names event %s, want the withdrawn frame's, %s", answer.EventID, withdrawn.eventID)
			}
			if holder == b || row.noHolder {
				heardUnderItsEventID(t, toHolder, holder+", after the retry", message, shown)
			} else {
				shown = heardOnce(t, toHolder, holder, message, answer.EventID)
			}
			if toB != nil && holder != b {
				if extra := framesOf(crashDrain(toB, time.Second), message); len(extra) != 0 {
					t.Fatalf("%s, which no longer holds the role, received the message %d times more", b, len(extra))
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
			heardUnderItsEventID(t, toHolder, a+", after the second retry", message, shown)
		})
	}
}

func TestAForwardPastAWithdrawnFrameKeepsTheFramesEventID(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, b, role = "ses_lateretry_unread_a", "ses_lateretry_unread_b", "lateretry-unread"
	const message = "a withdrawn forward its holder still holds unread"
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

func TestALateSendSettlesFromItsTakenIDAndRetryUsesItsCurrentHolder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		holding       takenHolding
		unreadable    bool
		retryOriginal bool
	}{
		{name: "unread withdrawal recovers at the original holder", holding: takenHeldByWithdrawal, unreadable: true, retryOriginal: true},
		{name: "unread withdrawal retries at a different holder", holding: takenHeldByWithdrawal, unreadable: true},
		{name: "unread full copy retries at a different holder", holding: takenHeldByCopy, unreadable: true},
		{name: "unread ended mark retries at a different holder", holding: takenHeldByEnd, unreadable: true},
		{name: "known full copy stands before a different-holder retry", holding: takenHeldByCopy},
		{name: "known ended mark stands before a different-holder retry", holding: takenHeldByEnd},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig, _ := newLateForwardRig(t)
			const a, b, role = "ses_lateretry_arbitration_a", "ses_lateretry_arbitration_b", "lateretry-arbitration"
			const message = "a late send whose taken id another writer already holds"
			rig.gone(a)
			rig.gone(b)
			rig.claim(rig.away, a, role)
			body := keyedRoleMessage(t, role, crashSender, message)
			var taken endingCopy
			var arbitration bus.StoredAck
			var reads atomic.Int32
			faults := takeoverFaultSet{
				skipClaimHandover: func(r string) bool { return r == role },
				beforeWithdraw: func(r string, seq uint64) {
					if r != role {
						return
					}
					frame := firstFrameOf(t, rig, a, message)
					if frame.seq != seq {
						t.Fatalf("the route withdraws frame %d, want its stored forward %d", seq, frame.seq)
					}
					taken = takenCopyEnding(role, frame.item, seq, frame.at, bus.Keep{Origin: contracts.LegacyAgentSubject(a)})
					item := taken.item
					if row.holding != takenHeldByCopy {
						item = takenFrameMark(item, row.holding)
					}
					var err error
					arbitration, err = rig.harness.client.PublishStoredAckKeptFor(rig.ctx, bus.KeptRoleSubject(role), item, taken.id.msgID, taken.id.keep)
					if err != nil || arbitration.Duplicate {
						t.Fatalf("store the first arbitration record: %+v, %v; want a fresh store", arbitration, err)
					}
				},
				lateMarkRead: func(r string, seq uint64) error {
					if r != role {
						return nil
					}
					reads.Add(1)
					if seq != arbitration.Sequence {
						return fmt.Errorf("read arbitration sequence %d, want %d", seq, arbitration.Sequence)
					}
					if row.unreadable {
						return fmt.Errorf("the stream did not answer the arbitration read")
					}
					return nil
				},
			}
			setTakeoverFaults(t, rig.cfg(), faults)
			held, release := rig.holdForward(message)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
			testwait.Receive(t, "the original holder's forward waiting past its fence", held)
			rig.claim(rig.away, b, role)
			rig.clock.advance(56 * time.Minute)
			release()
			first := testwait.Receive(t, "the late send's settlement of its duplicate arbitration record", answered)
			frame := firstFrameOf(t, rig, a, message)
			wantReads := int32(1)
			if row.unreadable {
				wantReads = 2
				var refusal listenerwire.APIError
				if err := json.Unmarshal(first.Body.Bytes(), &refusal); err != nil ||
					first.Code != http.StatusServiceUnavailable || refusal.Code != listenerwire.CodeMaybeStored ||
					first.Header().Get("Retry-After") != "1" {
					t.Fatalf("the late send answered %d %s (Retry-After %q), want 503 maybe_stored with Retry-After: 1",
						first.Code, first.Body.String(), first.Header().Get("Retry-After"))
				}
			} else if answer := requireAnswered(t, "the late send whose taken id is readable", first, a); answer.EventID != frame.item.EventID {
				t.Fatalf("the late send names event %s, want its stored frame's %s", answer.EventID, frame.item.EventID)
			}
			if got := reads.Load(); got != wantReads {
				t.Fatalf("the late send read its duplicate arbitration record %d times, want %d", got, wantReads)
			}
			if original, current := len(rig.stored(contracts.LegacyAgentSubject(a))), len(rig.stored(contracts.LegacyAgentSubject(b))); original != 1 || current != 0 {
				t.Fatalf("the late settlement left %d forwards to A and %d to B, want the original alone and no fresh forward", original, current)
			}
			kept := rig.stored(bus.KeptRoleSubject(role))
			if len(kept) != 1 || kept[0].seq != arbitration.Sequence || kept[0].item.EventID != frame.item.EventID {
				t.Fatalf("the late settlement left arbitration records %+v, want the original at %d for %s", kept, arbitration.Sequence, frame.item.EventID)
			}
			setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{skipClaimHandover: faults.skipClaimHandover})
			if holding := takenIDHolding(t, rig, role, taken.id.msgID); holding != row.holding {
				t.Fatalf("the retained arbitration record holds %d, want %d", holding, row.holding)
			}

			holder := b
			if row.retryOriginal {
				holder = a
				rig.claim(rig.away, a, role)
			}
			retry := requireAnswered(t, "the caller's same-key retry after reads recover",
				rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body), holder)
			subject := contracts.LegacyAgentSubject(holder)
			reached := rig.stored(subject)
			if row.retryOriginal {
				if retry.EventID != frame.item.EventID || !retry.Duplicate || len(reached) != 2 || pastForwards(t, rig, subject) != 1 {
					t.Fatalf("the original-holder retry answered %+v and left %+v, want the original event and one forward past its withdrawal", retry, reached)
				}
				for _, stored := range reached {
					if stored.item.EventID != frame.item.EventID {
						t.Fatalf("the recovered forward names %s, want the retained frame's %s", stored.item.EventID, frame.item.EventID)
					}
				}
				if got := rig.stored(contracts.LegacyAgentSubject(b)); len(got) != 0 {
					t.Fatalf("B holds %+v after the role returned to A, want nothing", got)
				}
			} else {
				if retry.EventID == "" || retry.EventID == frame.item.EventID || retry.Duplicate ||
					len(reached) != 1 || reached[0].item.EventID != retry.EventID || pastForwards(t, rig, subject) != 0 {
					t.Fatalf("the different-holder retry answered %+v and left %+v, want a fresh event on B's own forwarding key", retry, reached)
				}
				again := requireAnswered(t, "a second same-key retry to B",
					rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body), b)
				if again.EventID != retry.EventID || !again.Duplicate || len(rig.stored(subject)) != 1 {
					t.Fatalf("the second retry answered %+v, want B's stored event %s without another forward", again, retry.EventID)
				}
			}
			if got := rig.stored(bus.KeptRoleSubject(role)); len(got) != 1 || got[0].seq != arbitration.Sequence {
				t.Fatalf("the caller retry changed the arbitration record to %+v, want the original at %d", got, arbitration.Sequence)
			}
			if letters := envoyLetters(rig, crashSender); len(letters) != 0 {
				t.Fatalf("the route sent %+v, want no new dead letter", letters)
			}
		})
	}
}

func TestARetryForwardsPastEachWithdrawnFrameOfItsChain(t *testing.T) {
	t.Parallel()
	rig, listenerURL := newLateForwardRig(t)
	const a, b, role = "ses_lateretry_chain_a", "ses_lateretry_chain_b", "lateretry-chain"
	const message = "a message whose forward past its withdrawn frame is withdrawn too"
	withdrawn := withdrawLateForwardTo(t, rig, a, b, role, message)
	back := comeBack(t, rig, a, role, message, withdrawn.seq, true)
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

func TestAKeyReusedForAnotherRoleMeetsTheFirstRolesWithdrawnFrame(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, b, role, other = "ses_lateretry_reuse_a", "ses_lateretry_reuse_b", "lateretry-reuse", "lateretry-reuse-other"
	const message = "a key a sender reused for another role"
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
	if answer.EventID != withdrawn.eventID {
		t.Fatalf("the retry's 200 names event %s, want the withdrawn frame's, %s", answer.EventID, withdrawn.eventID)
	}
	heardUnderItsEventID(t, withdrawn.toB, b+", after the retry", message, withdrawn.heard)
}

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
		what      string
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
	withdrawn := withdrawLateForwardTo(t, rig, lateA, lateB, lateRole, lateMessage)
	back := comeBack(t, rig, lateA, lateRole, lateMessage, withdrawn.seq, true)
	rig.idle(rig.cfg(), lateRole)

	late := watchSendCost(t, rig, lateRole, lateA)
	started := time.Now()
	answer := requireAnswered(t, "the retry of the withdrawn forward", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", withdrawn.body), lateA)
	took := time.Since(started)
	frameReads, laneReads, lanePublishes := late.counts(t, rig)
	t.Logf("a duplicate of a frame stored late made %d reads of the holder's subject, %d reads of the kept lane and %d publishes on it, answered in %s",
		frameReads, laneReads, lanePublishes, took)
	if frameReads != 1 || laneReads > 1 || lanePublishes != 1 {
		t.Fatalf("the duplicate of a frame stored late made %d reads of the holder's subject, %d reads of the kept lane and %d publishes on it, want 1, at most 1 and 1", frameReads, laneReads, lanePublishes)
	}
	heardOnce(t, back, lateA, lateMessage, answer.EventID)
}

func TestALateSendDoesNotWithdrawAFrameAnotherRequestStoredInTime(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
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
	if _, err := walkKeptRole(ctx, cfg, lane, a, liveRoleActEntry, head, rig.clock.Now, reportsInline); err != nil {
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

func paddedMessage(text string) string {
	return text + strings.Repeat("m", 160-len(text))
}

// TestAKeptKeyConflictIsReadFromTheMarkOfAFrameTooLargeToCopy holds a key reused for a second role
// that meets the first role's withdrawn frame, whose takeover copy no longer fits: the mark says that
// the frame was withdrawn, so the kept copy ends as a key conflict, and the drain goes on.
func TestAKeptKeyConflictIsReadFromTheMarkOfAFrameTooLargeToCopy(t *testing.T) {
	t.Parallel()
	rig, listenerURL := newLateForwardRig(t)
	const a, first, second = "ses_lateretry_kept_limit", "lateretry-limit-first", "lateretry-limit-second"
	message := paddedMessage("a withdrawn forward on the first role, whose takeover copy a lowered limit refuses")
	withdrawn := withdrawLateForwardTo(t, rig, a, "", first, message)
	comeBack(t, rig, a, first, message, withdrawn.seq, false)

	var fields map[string]any
	if err := json.Unmarshal([]byte(withdrawn.body), &fields); err != nil {
		t.Fatal(err)
	}
	fields["topic"] = contracts.RoleTopicPrefix + second
	fields["message"] = "a small copy under the same key"
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	kept := rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", string(body))
	var current listenerwire.PublishResponse
	if err := json.Unmarshal(kept.Body.Bytes(), &current); err != nil || kept.Code != http.StatusAccepted || !current.Kept {
		t.Fatalf("send with no holder: got %d %s, want 202 kept", kept.Code, kept.Body.String())
	}
	next := rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", keyedRoleMessage(t, second, crashSender, "the next kept message"))
	var queued listenerwire.PublishResponse
	if err := json.Unmarshal(next.Body.Bytes(), &queued); err != nil || next.Code != http.StatusAccepted || !queued.Kept {
		t.Fatalf("send behind the current copy: got %d %s, want 202 kept", next.Code, next.Body.String())
	}
	rig.idle(rig.cfg(), second)
	cfg := rig.cfg()
	setTakeoverFaults(t, cfg, takeoverFaultSet{skipClaimHandover: func(role string) bool { return role == second }})
	rig.claim(rig.mux, a, second)
	frame, err := rig.harness.client.JS().GetMsg(bus.Stream, withdrawn.seq)
	if err != nil {
		t.Fatalf("read the withdrawn frame at %d: %v", withdrawn.seq, err)
	}
	limit := len(frame.Data)
	capped := setupPublishTestClientOn(t, listenerURL, bus.WithMaxPayloadCap(int64(limit)))
	cfg.keepPublish = capped.PublishStoredAckKeptFor
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	lane := keptLane{role: second}
	head, err := readKeptLaneHead(ctx, cfg.client, lane)
	if err != nil || !head.left {
		t.Fatalf("read the second role's kept copy: head=%+v err=%v", head, err)
	}
	result, err := walkKeptRole(ctx, cfg, lane, a, liveRoleActEntry, head, rig.clock.Now, reportsInline)
	if err != nil || result.end != roleKeepLaneDrained {
		t.Fatalf("the drain past a frame whose takeover copy is past the limit of %d bytes = %+v, %v; want its lane drained", limit, result, err)
	}
	held := rig.stored(contracts.LegacyAgentSubject(a))
	if n := copiesOf(held, current.EventID); n != 0 {
		t.Fatalf("the holder's subject has %d copies of the current copy, want none: its key names the first role's withdrawn frame", n)
	}
	if n := pastForwards(t, rig, contracts.LegacyAgentSubject(a)); n != 0 {
		t.Fatalf("the holder's subject holds %d forwards past the first role's frame, want none", n)
	}
	if n := copiesOf(held, queued.EventID); n != 1 {
		t.Fatalf("the holder's subject has %d copies of the next message, want one", n)
	}
	var letters []contracts.Envelope
	for _, stored := range rig.stored(contracts.LegacyAgentSubject(crashSender)) {
		if stored.item.Source == "envoy" && strings.HasPrefix(stored.item.DedupeKey, deadLetterKeyPrefix) {
			letters = append(letters, stored.item)
		}
	}
	if len(letters) != 1 || letters[0].SourceEventID != current.EventID {
		t.Fatalf("the sender's subject holds the letters %+v, want one for the conflicting copy %s", letters, current.EventID)
	}
}

// TestARetryWhoseForwardPastALateFrameDoesNotStoreIsMaybeStored holds the answer of a retry whose late
// frame is too large to copy and whose own forward past it is refused for its size, or is not stored
// before the send's window ends: the holder may have the frame, so the answer is 503 maybe_stored, and
// not the 413 or the 504 of a message that no holder has.
func TestARetryWhoseForwardPastALateFrameDoesNotStoreIsMaybeStored(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, says string
		failure    func(limit int64) error
	}{
		{name: "refused for its size", says: "the forward past it was refused", failure: func(limit int64) error {
			return &bus.MessageTooLargeError{Size: limit + 1, MaxPayload: limit}
		}},
		{name: "not stored in the window", says: "no forward past it was stored within", failure: func(int64) error { return natsgo.ErrNoResponders }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, listenerURL := newLateForwardRig(t)
			const a, b, role = "ses_lateretry_refused_a", "ses_lateretry_refused_b", "lateretry-refused"
			message := paddedMessage("a late frame whose takeover copy is too large, and no forward past it stores")
			withdrawn := withdrawLateForwardTo(t, rig, a, b, role, message)
			comeBack(t, rig, a, role, message, withdrawn.seq, true)
			limit := capKeepsAt(t, rig, listenerURL, withdrawn.seq)
			forward := rig.harness.config.forwardRole
			rig.harness.config.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
				if strings.Contains(msgID, withdrawnFrameMark) {
					return nil, row.failure(limit)
				}
				return forward(ctx, subject, item, msgID, timeout, keep)
			}
			rig.deps.clock = clock.Real()
			recorder := rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", withdrawn.body)
			var refusal listenerwire.APIError
			if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil || recorder.Code != http.StatusServiceUnavailable || refusal.Code != listenerwire.CodeMaybeStored || recorder.Header().Get("Retry-After") != "1" || !strings.Contains(refusal.Error, row.says) {
				t.Fatalf("the retry answered %d %s (Retry-After %q), want 503 %s with Retry-After: 1, saying %q", recorder.Code, recorder.Body.String(), recorder.Header().Get("Retry-After"), listenerwire.CodeMaybeStored, row.says)
			}
		})
	}
}

func capKeepsAt(t *testing.T, rig *crashRig, listenerURL string, seq uint64) int64 {
	t.Helper()
	frame, err := rig.harness.client.JS().GetMsg(bus.Stream, seq)
	if err != nil {
		t.Fatalf("read the late frame at %d: %v", seq, err)
	}
	limit := int64(len(frame.Data))
	rig.harness.config.keepPublish = setupPublishTestClientOn(t, listenerURL, bus.WithMaxPayloadCap(limit)).PublishStoredAckKeptFor
	return limit
}

func plantLateFrame(t *testing.T, rig *crashRig, listenerURL, a, role, body string) (storedEnvelope, endingCopy) {
	t.Helper()
	event := plantForwardOnRowClock(t, rig, a, role, body)
	subject := contracts.LegacyAgentSubject(a)
	frame := rig.awaitStored(subject, event, "the planted frame")
	rig.storeOffsets.Store(frame.seq, 2*time.Hour)
	capKeepsAt(t, rig, listenerURL, frame.seq)
	return frame, takenCopyEnding(role, frame.item, frame.seq, frame.at, bus.Keep{Origin: subject})
}

func takenIDHolding(t *testing.T, rig *crashRig, role, msgID string) takenHolding {
	t.Helper()
	var held uint64
	countStoredMatching(t, rig, bus.KeptRoleSubject(role), func(stored bus.StoredMessage) bool {
		if stored.MsgID == msgID {
			held = stored.Sequence
		}
		return false
	})
	if held == 0 {
		t.Fatalf("nothing on %s's kept lane holds the taken id %s", role, msgID)
	}
	holding, err := takenHoldingAt(testwait.Context(t), rig.cfg(), role, held)
	if err != nil {
		t.Fatalf("read what holds the taken id %s: %v", msgID, err)
	}
	return holding
}

func envoyLetters(rig *crashRig, sender string) []contracts.Envelope {
	var letters []contracts.Envelope
	for _, stored := range rig.stored(contracts.LegacyAgentSubject(sender)) {
		if stored.item.Source == "envoy" && strings.HasPrefix(stored.item.DedupeKey, deadLetterKeyPrefix) {
			letters = append(letters, stored.item)
		}
	}
	return letters
}

// TestWhatATakenIDHoldsDecidesWhatARetryForwardsPastAFrame holds the publish route's retry of a late
// frame too large to copy. Where nothing holds the taken id the retry stores a withdrawal mark and
// forwards itself past the frame. Where the full copy of an earlier listener holds it, that copy
// reaches the holder, and where an ended mark does, the sender has a dead letter: the retry is
// answered as the first send was, and forwards nothing.
func TestWhatATakenIDHoldsDecidesWhatARetryForwardsPastAFrame(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		held          func(taken contracts.Envelope) contracts.Envelope
		holding       takenHolding
		past, reached int
	}{
		{name: "nothing", holding: takenHeldByWithdrawal, past: 1, reached: 2},
		{name: "a full copy of an earlier listener", held: func(taken contracts.Envelope) contracts.Envelope { return taken }, holding: takenHeldByCopy, reached: 2},
		{name: "an ended mark", held: func(taken contracts.Envelope) contracts.Envelope { return takenFrameMark(taken, takenHeldByEnd) }, holding: takenHeldByEnd, reached: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, listenerURL := newLateForwardRig(t)
			const a, role = "ses_lateretry_held_a", "lateretry-held"
			rig.relayed(a, answerDone)
			rig.claim(rig.mux, a, role)
			body := keyedRoleMessage(t, role, crashSender, paddedMessage("a late frame whose taken id something holds"))
			frame, late := plantLateFrame(t, rig, listenerURL, a, role, body)
			if row.held != nil {
				if _, err := rig.harness.client.PublishStoredAckKeptFor(rig.ctx, bus.KeptRoleSubject(role), row.held(late.item), late.id.msgID, late.id.keep); err != nil {
					t.Fatalf("store %s: %v", row.name, err)
				}
			}
			answer := requireAnswered(t, "the retry", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body), a)
			if row.past == 0 && answer.EventID != frame.item.EventID {
				t.Fatalf("the retry's 200 names event %s, want the frame's, %s", answer.EventID, frame.item.EventID)
			}
			rig.idle(rig.cfg(), role)
			subject := contracts.LegacyAgentSubject(a)
			if past, reached := pastForwards(t, rig, subject), len(rig.stored(subject)); past != row.past || reached != row.reached {
				t.Fatalf("%s's subject holds %d forwards past the frame among %d messages, want %d among %d", a, past, reached, row.past, row.reached)
			}
			if holding := takenIDHolding(t, rig, role, late.id.msgID); holding != row.holding {
				t.Fatalf("the taken id holds %d after the retry, want %d", holding, row.holding)
			}
			if letters := envoyLetters(rig, crashSender); len(letters) != 0 {
				t.Fatalf("the sender's subject holds %+v, want no letter from a retry", letters)
			}
		})
	}
}

// TestAKeyReusedOnAnotherRoleLeavesTheLetterToTheFramesOwnReader holds a retry whose key names another
// role's late frame, too large to copy, with nothing under its taken id: the retry stores an ended
// mark, forwards nothing and sends no letter, and the takeover pass of the frame's own role, which
// meets that mark, sends the frame's one letter.
func TestAKeyReusedOnAnotherRoleLeavesTheLetterToTheFramesOwnReader(t *testing.T) {
	t.Parallel()
	rig, listenerURL := newLateForwardRig(t)
	const a, b, first, second = "ses_lateretry_reused_a", "ses_lateretry_reused_b", "lateretry-reused-first", "lateretry-reused-second"
	rig.relayed(b, answerDone)
	rig.gone(a)
	rig.claim(rig.away, a, first)
	rig.claim(rig.away, a, second)
	body := keyedRoleMessage(t, first, crashSender, paddedMessage("a late frame of the first role"))
	frame, late := plantLateFrame(t, rig, listenerURL, a, first, body)
	answer := requireAnswered(t, "the send to the second role", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish",
		strings.Replace(body, contracts.RoleTopicPrefix+first, contracts.RoleTopicPrefix+second, 1)), "")
	if answer.EventID != frame.item.EventID {
		t.Fatalf("the second role's 200 names event %s, want that of the frame its key names, %s", answer.EventID, frame.item.EventID)
	}
	if holding := takenIDHolding(t, rig, first, late.id.msgID); holding != takenHeldByEnd {
		t.Fatalf("the frame's taken id holds %d, want an ended mark", holding)
	}
	if past, letters := pastForwards(t, rig, contracts.LegacyAgentSubject(a)), envoyLetters(rig, crashSender); past != 0 || len(letters) != 0 {
		t.Fatalf("the send to the second role left %d forwards past the frame and the letters %+v, want none", past, letters)
	}
	rig.claim(rig.mux, b, first)
	rig.idle(rig.cfg(), first)
	if letters := envoyLetters(rig, crashSender); len(letters) != 1 || letters[0].SourceEventID != frame.item.EventID {
		t.Fatalf("the sender's subject holds %+v after the first role's pass, want one letter for the frame %s", letters, frame.item.EventID)
	}
}

// TestARetryThatWithdrawsAFrameFirstSharesItsForwardWithTheRoute holds a retry that meets a late frame
// before the publish route that stored it withdraws it, on a role that leaves the frame's holder and
// comes back: the retry's withdrawal mark is the first, the route's meets it and answers withdrawn, and
// both sends forward past the frame under one message id, so the holder gets the message once more and
// the sender no letter.
func TestARetryThatWithdrawsAFrameFirstSharesItsForwardWithTheRoute(t *testing.T) {
	t.Parallel()
	rig, listenerURL := newLateForwardRig(t)
	const a, b, role = "ses_lateretry_raced_a", "ses_lateretry_raced_b", "lateretry-raced"
	message := paddedMessage("a late forward that a retry withdraws before the send that stored it")
	rig.gone(b)
	rig.gone(a)
	rig.claim(rig.away, a, role)
	body := keyedRoleMessage(t, role, crashSender, message)
	withdrawing, withdraw := make(chan uint64, 1), make(chan struct{})
	marking, mark := make(chan struct{}, 1), make(chan struct{})
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{
		skipClaimHandover: func(r string) bool { return r == role },
		beforeWithdraw: func(_ string, seq uint64) {
			withdrawing <- seq
			<-withdraw
		},
		withdrawPublish: func(string) error {
			marking <- struct{}{}
			<-mark
			return nil
		},
	})
	letGo := sync.OnceFunc(func() { close(withdraw); close(mark) })
	t.Cleanup(letGo)
	held, release := rig.holdForward(message)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
	testwait.Receive(t, "the send's forward to "+a+" passing its fence and waiting", held)
	rig.claim(rig.away, b, role)
	rig.clock.advance(56 * time.Minute)
	release()
	seq := testwait.Receive(t, "the send's withdrawal of its late forward", withdrawing)
	rig.clock.advance(-56 * time.Minute)
	capKeepsAt(t, rig, listenerURL, seq)

	rig.claim(rig.away, a, role)
	retry := requireAnswered(t, "the retry", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body), a)
	rig.claim(rig.away, b, role)
	withdraw <- struct{}{}
	testwait.Receive(t, "the send's withdrawal mark, past its read of the claim", marking)
	rig.claim(rig.away, a, role)
	mark <- struct{}{}
	requireAnswered(t, "the send that stored the late forward", testwait.Receive(t, "the send's answer", answered), a)

	if lines := linesIn(rig.harness.logs.String(), "listener role send's forward was stored past its fence", map[string]any{"withdrawn": true}); len(lines) != 1 {
		t.Fatalf("the route logged %d withdrawn forwards, want the retry's mark read as its withdrawal", len(lines))
	}
	subject := contracts.LegacyAgentSubject(a)
	if past, reached := pastForwards(t, rig, subject), len(rig.stored(subject)); past != 1 || reached != 2 {
		t.Fatalf("%s's subject holds %d forwards past the frame among %d messages, want one, event %s, beside the frame", a, past, reached, retry.EventID)
	}
	if others := rig.stored(contracts.LegacyAgentSubject(b)); len(others) != 0 {
		t.Fatalf("%s's subject holds %+v, want nothing: the role came back", b, others)
	}
	if letters := envoyLetters(rig, crashSender); len(letters) != 0 {
		t.Fatalf("the sender's subject holds %+v, want no letter", letters)
	}
}

func TestARetryMeetingAFrameWhoseTakeoverCopyIsTooLargeIsForwardedPastItRatherThanAnsweredMaybeStored(t *testing.T) {
	t.Parallel()
	rig, listenerURL := newLateForwardRig(t)
	var capped atomic.Pointer[bus.Client]
	keep := rig.harness.config.keepPublish
	rig.harness.config.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, kept bus.Keep) (bus.StoredAck, error) {
		if client := capped.Load(); client != nil {
			return client.PublishStoredAckKeptFor(ctx, subject, item, msgID, kept)
		}
		return keep(ctx, subject, item, msgID, kept)
	}
	const a, b, role = "ses_lateretry_limit_route_a", "ses_lateretry_limit_route_b", "lateretry-limit-route"
	message := paddedMessage("a withdrawn forward whose takeover copy a lowered limit refuses, met by a retry")
	withdrawn := withdrawLateForwardTo(t, rig, a, b, role, message)
	back := comeBack(t, rig, a, role, message, withdrawn.seq, true)
	frame, err := rig.harness.client.JS().GetMsg(bus.Stream, withdrawn.seq)
	if err != nil {
		t.Fatalf("read the withdrawn frame at %d: %v", withdrawn.seq, err)
	}
	capped.Store(setupPublishTestClientOn(t, listenerURL, bus.WithMaxPayloadCap(int64(len(frame.Data)))))

	var first listenerwire.PublishResponse
	for retry := 1; retry <= 2; retry++ {
		answer := requireAnswered(t, fmt.Sprintf("retry %d, whose forward meets the frame its takeover copy cannot store", retry),
			rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", withdrawn.body), a)
		if retry == 1 {
			first = answer
		}
	}
	crashAwaitEvents(t, back, []string{first.EventID}, nil, a+", from the retry forwarded past the frame")
	if n := pastForwards(t, rig, contracts.LegacyAgentSubject(a)); n == 0 {
		t.Fatalf("%s's subject holds no forward past the frame, want the retry's", a)
	}
	for _, stored := range rig.stored(contracts.LegacyAgentSubject(crashSender)) {
		if stored.item.Source == "envoy" && strings.HasPrefix(stored.item.DedupeKey, deadLetterKeyPrefix) {
			t.Fatalf("the sender's subject holds Envoy's letter %+v, want none: the retry forwarded the message past the frame", stored.item)
		}
	}
}

func TestASecondLateSendOfOneFrameForwardsPastItsWithdrawal(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, b, role = "ses_lateretry_twice_a", "ses_lateretry_twice_b", "lateretry-twice"
	const message = "a frame two late sends meet"
	toB := rig.relayed(b, answerDone)
	rig.gone(a)
	rig.claim(rig.away, a, role)
	body := keyedRoleMessage(t, role, crashSender, message)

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
	first := requireAnswered(t, "the first send, which stored the frame and withdrew it",
		testwait.Receive(t, "the first send's answer", firstAnswered), b)
	frame := firstFrameOf(t, rig, a, message)
	if first.EventID != frame.item.EventID {
		t.Fatalf("the first send's 200 names event %s, want the frame's, %s", first.EventID, frame.item.EventID)
	}
	if marks := withdrawalMarks(t, rig, role, ""); marks != 1 {
		t.Fatalf("the kept lane holds %d withdrawal marks after the first send, want its one: the row withdraws nothing", marks)
	}
	shown := heardOnce(t, toB, b+", past the first send's withdrawal", message, frame.item.EventID)
	open(1)
	answer := requireAnswered(t, "the second send, which met the withdrawn frame as a duplicate",
		testwait.Receive(t, "the second send's answer", secondAnswered), b)
	if answer.EventID != frame.item.EventID {
		t.Fatalf("the second send's 200 names event %s, want the frame's, %s", answer.EventID, frame.item.EventID)
	}
	heardUnderItsEventID(t, toB, b+", after the second send", message, shown)
	if marks := withdrawalMarks(t, rig, role, ""); marks != 1 {
		t.Fatalf("the kept lane holds %d withdrawal marks, want the first send's one alone", marks)
	}
}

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

func TestAnEdgeListenerMeetingALateFrameAnswersItUnsettled(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, b, role = "ses_lateretry_edge_a", "ses_lateretry_edge_b", "lateretry-edge"
	const message = "a late frame an edge listener meets"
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
	if _, _, standing := send.standing(t.Context(), frame.seq); standing != frameAnswered {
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

func TestARetryAfterTheHourLeavesACopyAnotherSessionReceivedStanding(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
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
