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

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolenotice"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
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
		handed   bool
	}{
		{name: "(1) the role moved from A to B"},
		{name: "(2) the role moved from A to B and back to A", back: true},
		{name: "(3) no session held the role at the withdrawal, and A holds it again", noHolder: true, back: true},
		{name: "(4) as (2), the retry on the withdrawing listener started again", back: true, retryOn: retryOnTheListenerStartedAgain},
		{name: "(5) as (2), the retry on another listener", back: true, retryOn: retryOnAnotherListener},
		{name: "(6) as (2), the retry more than an hour after the withdrawal", back: true, later: roleKeepWindow + time.Minute},
		{name: "(7) as (1), a post of Dispatch that the role service hands over", handed: true},
		{name: "(8) as (2), a post of Dispatch that the role service hands over", back: true, handed: true},
		{name: "(9) as (3), a post of Dispatch that the role service hands over", noHolder: true, back: true, handed: true},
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
			body, sentTo := keyedRoleMessage(t, role, crashSender, message), func(_ *listenerDeps, routes *http.ServeMux) *http.ServeMux { return routes }
			if row.handed {
				post := passPost(role)
				post.PayloadSummary = message
				body, sentTo = string(encodedPass(t, passOf(t, passDispatch(), post))), rig.handOvers
			}
			withdrawn := withdrawLateForwardOf(t, rig, sentTo(rig.deps, rig.mux), body, a, holderB, role, message)
			toB := withdrawn.toB
			holder, toHolder := b, toB
			if row.back && !row.noHolder {
				awaitAcked(t, rig.consumers, b, withdrawn.heard.seq)
			}
			if row.back {
				holder, toHolder = a, comeBack(t, rig, a, role, message, withdrawn.seq, true)
			}
			if row.noHolder {
				heardOnce(t, toHolder, a+", from the kept copy past the withdrawn frame", message, withdrawn.eventID)
			}
			answering, routes := rig.cfg(), sentTo(rig.deps, rig.mux)
			switch row.retryOn {
			case retryOnTheListenerStartedAgain:
				deps, mux := rig.listenerOn(listenerURL, lateForwardMachine)
				answering, routes = *deps.delivery, sentTo(deps, mux)
			case retryOnAnotherListener:
				deps, mux := rig.listenerOn(listenerURL, "another-machine")
				answering, routes = *deps.delivery, sentTo(deps, mux)
			}
			rig.clock.advance(row.later)
			onHolder := contracts.LegacyAgentSubject(holder)
			want := copiesOf(rig.stored(onHolder), withdrawn.eventID)
			if holder != b && !row.noHolder {
				want++
			}

			answer := requireAnswered(t, "the retry", rig.send(routes, http.MethodPost, "/v1/messages/publish", withdrawn.body), holder)
			if answer.EventID != withdrawn.eventID {
				t.Fatalf("the retry's 200 names event %s, want the withdrawn frame's, %s", answer.EventID, withdrawn.eventID)
			}
			rig.idle(answering, role)
			if got := copiesOf(rig.stored(onHolder), withdrawn.eventID); got != want {
				t.Fatalf("%s holds %d forwards of the message after the retry, want %d", onHolder, got, want)
			}
			if holder == b || row.noHolder {
				heardNothingMore(t, toHolder, holder+", after the retry", message)
			} else {
				heardOnce(t, toHolder, holder, message, answer.EventID)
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
				rig.send(sentTo(third, thirdRoutes), http.MethodPost, "/v1/messages/publish", withdrawn.body), a)
			if again.EventID != answer.EventID {
				t.Fatalf("the second retry's 200 names event %s, the first's %s", again.EventID, answer.EventID)
			}
			if got := pastForwards(t, rig, agent); got != past {
				t.Fatalf("%s's subject holds %d forwards past a withdrawn frame after the second retry, %d before it: the id past the withdrawn frame differs between listeners", a, got, past)
			}
			rig.idle(*third.delivery, role)
			if got := copiesOf(rig.stored(onHolder), withdrawn.eventID); got != want {
				t.Fatalf("%s holds %d forwards of the message after the second retry, want %d", onHolder, got, want)
			}
			heardNothingMore(t, toHolder, a+", after the second retry", message)
		})
	}
}

func TestARetryWhileTheRoleMovesOnSendsTheNewHolderNothing(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, b, c, role = "ses_lateretry_on_a", "ses_lateretry_on_b", "ses_lateretry_on_c", "lateretry-on"
	const message = "a message its former holder had past a withdrawn frame"
	withdrawn := withdrawLateForwardTo(t, rig, a, b, role, message)
	awaitAcked(t, rig.consumers, b, withdrawn.heard.seq)
	rig.relayed(c, answerDone)
	move := sync.OnceFunc(func() { rig.claim(rig.mux, c, role) })
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{lateCopyPublish: func(r string, _ uint64) error {
		if r == role {
			move()
		}
		return nil
	}})

	requireAnswered(t, "the retry", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", withdrawn.body), b)
	move()
	rig.idle(rig.cfg(), role)
	if holder := rig.holder(role); holder != c {
		t.Fatalf("%s holds %s after the retry, want %s", holder, role, c)
	}
	if got := copiesOf(rig.stored(contracts.LegacyAgentSubject(c)), withdrawn.eventID); got != 0 {
		t.Fatalf("%s's subject holds %d forwards of a message %s had before the role moved on, want none", c, got, b)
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
	go func() { answered <- rig.serve(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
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
	rig.storeOffsets.Store(got[0].seq, rig.clock.Now().Add(56*time.Minute).Sub(time.Now()))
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

func TestAKeyConflictAfterAForwardThatMayBeStoredSaysMaybeStored(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, b, c, role, other = "ses_lateretry_maybe_a", "ses_lateretry_maybe_b", "ses_lateretry_maybe_c", "lateretry-maybe", "lateretry-maybe-other"
	const message = "a key a sender reused for a role that moves"
	withdrawn := withdrawLateForwardTo(t, rig, a, b, role, message)
	comeBack(t, rig, a, role, message, withdrawn.seq, false)
	rig.relayed(c, answerDone)
	rig.claim(rig.mux, c, other)
	var fields map[string]any
	if err := json.Unmarshal([]byte(withdrawn.body), &fields); err != nil {
		t.Fatal(err)
	}
	fields["topic"] = contracts.RoleTopicPrefix + other
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	var lost atomic.Bool
	rig.afterStoreOf(func(_ contracts.Envelope, ack bus.StoredAck) (bus.StoredAck, error) {
		if !lost.CompareAndSwap(false, true) {
			return ack, nil
		}
		if _, _, err := rig.harness.registry.SetRole(a, lateForwardMachine, other, false); err != nil {
			t.Errorf("give role %s to %s: %v", other, a, err)
		}
		return bus.StoredAck{}, fmt.Errorf("%w: nats: connection closed", bus.ErrUnacknowledged)
	})
	answer := rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", string(body))
	var refusal listenerwire.APIError
	if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil || answer.Code != http.StatusServiceUnavailable || refusal.Code != listenerwire.CodeMaybeStored {
		t.Fatalf("the send answered %d %s, want 503 %s: its forward to %s is stored", answer.Code, answer.Body, listenerwire.CodeMaybeStored, c)
	}
	if answer := rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", string(body)); answer.Code != http.StatusConflict {
		t.Fatalf("control: the same send to %s with no earlier forward answered %d %s, want 409: its key is another role's", a, answer.Code, answer.Body)
	}
}

func TestARetryThatFindsItsLostForwardWithdrawnRefusesAsOneThatStoredNothing(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, b, role = "ses_lateretry_settled_a", "ses_lateretry_settled_b", "lateretry-settled"
	const message = "a retry whose first answer is lost and whose role is then released"
	withdrawn := withdrawLateForwardTo(t, rig, a, b, role, message)
	comeBack(t, rig, a, role, message, withdrawn.seq, true)
	var fields map[string]any
	if err := json.Unmarshal([]byte(withdrawn.body), &fields); err != nil {
		t.Fatal(err)
	}
	fields["keep"] = false
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	var stores atomic.Int64
	rig.afterStoreOf(func(_ contracts.Envelope, ack bus.StoredAck) (bus.StoredAck, error) {
		if stores.Add(1) == 1 {
			return bus.StoredAck{}, fmt.Errorf("%w: nats: connection closed", bus.ErrUnacknowledged)
		}
		if _, err := rig.harness.registry.Remove(testwait.Context(t), a, []string{contracts.RoleTopicPrefix + role}, store.RoleReleaseAuthority{Force: true}, nil); err != nil {
			t.Errorf("release role %s: %v", role, err)
		}
		return ack, nil
	})
	answer := rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", string(body))
	if stores.Load() != 2 || answer.Code != http.StatusNotFound {
		t.Fatalf("after %d forwards the retry answered %d %s, want 404 after 2: the forward whose answer was lost is the withdrawn one, and no session holds the role", stores.Load(), answer.Code, answer.Body)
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
	rig.idle(rig.cfg(), role)
	if n := copiesOf(rig.stored(contracts.LegacyAgentSubject(b)), withdrawn.eventID); n != 1 {
		t.Fatalf("%s's subject holds %d forwards of the message after the retry, want 1", b, n)
	}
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
		if err := rig.harness.client.PublishStoredAs(ctx, lane, item, bus.KeptMsgID(bus.MsgIDKey(item).String(), role)); err != nil {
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
		cost := watchSendCost(t, rig, role)
		started := time.Now()
		retry := requireAnswered(t, phase.what, rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body), a)
		took := time.Since(started)
		frameReads, laneReads, lanePublishes := cost.counts(t, rig)
		if retry.EventID != first.EventID {
			t.Fatalf("%s names event %s, the first publish's is %s", phase.what, retry.EventID, first.EventID)
		}
		t.Logf("%s, with %d kept copies on the lane, made %d reads of the frame, %d reads of the kept lane and %d publishes on it, answered in %s",
			phase.what, copies, frameReads, laneReads, lanePublishes, took)
		if frameReads != 1 || laneReads != phase.laneReads || lanePublishes != 0 {
			t.Fatalf("%s made %d reads of the frame, %d reads of the kept lane and %d publishes on it, want 1, %d and 0",
				phase.what, frameReads, laneReads, lanePublishes, phase.laneReads)
		}
	}

	const lateA, lateB, lateRole = "ses_lateretry_cost_late_a", "ses_lateretry_cost_late_b", "lateretry-cost-late"
	const lateMessage = "a message whose retry meets its withdrawn frame as a duplicate"
	withdrawn := withdrawLateForwardTo(t, rig, lateA, lateB, lateRole, lateMessage)
	back := comeBack(t, rig, lateA, lateRole, lateMessage, withdrawn.seq, true)
	rig.idle(rig.cfg(), lateRole)

	late := watchSendCost(t, rig, lateRole)
	started := time.Now()
	answer := requireAnswered(t, "the retry of the withdrawn forward", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", withdrawn.body), lateA)
	took := time.Since(started)
	frameReads, laneReads, lanePublishes := late.counts(t, rig)
	t.Logf("a duplicate of a frame stored late made %d reads of the frame, %d reads of the kept lane and %d publishes on it, answered in %s",
		frameReads, laneReads, lanePublishes, took)
	if frameReads != 1 || laneReads > 1 || lanePublishes != 1 {
		t.Fatalf("the duplicate of a frame stored late made %d reads of the frame, %d reads of the kept lane and %d publishes on it, want 1, at most 1 and 1", frameReads, laneReads, lanePublishes)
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
			go func() { answered <- rig.serve(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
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
	ack, err := rig.harness.client.PublishStoredAck(ctx, subject, item, bus.KeyedMsgID(item, subject))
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

func (rig *crashRig) holdTwoForwards(message string) (arrived <-chan int, open func(int)) {
	waiting := make(chan int, 2)
	gates := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
	var opened [2]sync.Once
	open = func(i int) { opened[i].Do(func() { close(gates[i]) }) }
	rig.t.Cleanup(func() { open(0); open(1) })
	var forwards atomic.Int32
	hold := func(item contracts.Envelope) {
		if item.PayloadSummary != message {
			return
		}
		if i := int(forwards.Add(1)) - 1; i < len(gates) {
			waiting <- i
			<-gates[i]
		}
	}
	rig.hold.Store(&hold)
	return waiting, open
}

func TestALateForwardPastAWithdrawnFrameIsWithdrawnInItsTurn(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, b, c, role = "ses_lateretry_turn_a", "ses_lateretry_turn_b", "ses_lateretry_turn_c", "lateretry-turn"
	const message = "a message whose forward past its withdrawn frame is stored late too"
	toC := rig.relayed(c, answerDone)
	rig.gone(a)
	rig.gone(b)
	rig.claim(rig.away, a, role)
	body := keyedRoleMessage(t, role, crashSender, message)

	arrived, open := rig.holdTwoForwards(message)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.serve(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
	testwait.Receive(t, "the forward to "+a+" waiting", arrived)
	rig.claim(rig.away, b, role)
	rig.idle(rig.cfg(), role)
	rig.clock.advance(56 * time.Minute)
	open(0)
	testwait.Receive(t, "the forward to "+b+" past the withdrawn one waiting", arrived)
	rig.claim(rig.mux, c, role)
	rig.idle(rig.cfg(), role)
	rig.clock.advance(56 * time.Minute)
	open(1)

	first := testwait.Receive(t, "the answer of a send whose two forwards were stored late", answered)
	var refusal listenerwire.APIError
	if err := json.Unmarshal(first.Body.Bytes(), &refusal); err != nil || first.Code != http.StatusServiceUnavailable || refusal.Code != listenerwire.CodeMaybeStored {
		t.Fatalf("the send answered %d %s, want 503 %s", first.Code, first.Body.String(), listenerwire.CodeMaybeStored)
	}
	if marks := withdrawalMarks(t, rig, role, ""); marks != 2 {
		t.Fatalf("the kept lane holds %d withdrawal marks, want one for each late forward", marks)
	}
	retry := requireAnswered(t, "the retry", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body), c)
	heardOnce(t, toC, c+", from the retry", message, retry.EventID)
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

	arrived, open := rig.holdTwoForwards(message)
	firstAnswered, secondAnswered := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
	go func() { firstAnswered <- rig.serve(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
	testwait.Receive(t, "the first send's forward to "+a+" waiting", arrived)
	go func() { secondAnswered <- rig.serve(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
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
	heardOnce(t, toB, b+", past the first send's withdrawal", message, frame.item.EventID)
	open(1)
	answer := requireAnswered(t, "the second send, which met the withdrawn frame as a duplicate",
		testwait.Receive(t, "the second send's answer", secondAnswered), b)
	if answer.EventID != frame.item.EventID {
		t.Fatalf("the second send's 200 names event %s, want the frame's, %s", answer.EventID, frame.item.EventID)
	}
	rig.idle(rig.cfg(), role)
	if n := copiesOf(rig.stored(contracts.LegacyAgentSubject(b)), frame.item.EventID); n != 1 {
		t.Fatalf("%s's subject holds %d forwards of the message after the second send, want 1", b, n)
	}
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
	go func() { answered <- rig.serve(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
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
	if _, _, _, answered := send.standing(t.Context(), frame.seq); !answered {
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

// TestAMentionMetByALateForwardIsNotWithdrawn has a role's forward sent twice and answered with the
// mention its holder has under the same key. No role sent the mention, so the forward writes no mark
// for it, though the role has a new holder.
func TestAMentionMetByALateForwardIsNotWithdrawn(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, b, role = "ses_lateretry_mention_a", "ses_lateretry_mention_b", "lateretry-mention"
	rig.relayed(b, answerDone)
	rig.claim(rig.mux, b, role)
	agent, resolvedAt := contracts.LegacyAgentSubject(a), time.Now().Add(-2*lateFrameAge)
	mention := listenerTestEnvelope(agent, contracts.AgentSendDedupeKey(a, "comment:steer"))
	mention.IssuedAt = resolvedAt.UnixMilli()
	msgID := bus.StoredMsgID(mention)
	if err := rig.harness.client.PublishStoredAs(testwait.Context(t), agent, mention, msgID); err != nil {
		t.Fatal(err)
	}
	stored := rig.stored(agent)
	if len(stored) != 1 {
		t.Fatalf("%s holds %d messages, want the mention alone", agent, len(stored))
	}
	forward := mention
	forward.Topic = contracts.RoleTopicPrefix + role
	recorder := httptest.NewRecorder()
	send := &roleSend{w: recorder, record: &requestRecord{logger: rig.cfg().logger, line: "listener publish", laneKey: "topic", item: &forward},
		d: rig.deps, ctx: t.Context(), item: forward, role: role, arrived: time.Now()}
	send.hold(roles.Resolution{State: roles.Live, Holder: a})
	answered, past := send.answeredLateForward(t.Context(), resolvedAt, forward, msgID, bus.Keep{},
		bus.StoredAck{Sequence: stored[0].seq, Duplicate: true, Resent: true})
	if answered || past != nil {
		t.Errorf("the forward was answered (%t, %d %s) or goes past a withdrawal (%+v), want neither: the mention stands", answered, recorder.Code, recorder.Body, past)
	}
	if kept := rig.kept(role); len(kept) != 0 {
		t.Errorf("role %s's kept lane holds %v, want nothing", role, kept)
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
				go func() { answered <- rig.serve(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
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
	copied.DedupeKey = takenFrameDedupeKey(item.DedupeKey, item.Source, frameSeq)
	for _, tc := range []struct {
		name  string
		item  contracts.Envelope
		msgID string
	}{
		{"a copy the publish route kept", item, bus.KeptMsgID(bus.MsgIDKey(item).String(), role)},
		{"a takeover's copy of a frame the publish route forwarded", copied, bus.TakenFrameMsgID(item.DedupeKey, role, frameSeq)},
	} {
		at := stored
		at.MsgID = tc.msgID
		letter, _ := keptRoleDeadLetter(role, at, tc.item, dropped, rolenotice.Drop{Reason: rolenotice.Expired})
		for _, want := range []string{"The key of the message is " + idempotencyKey + ".", "send it as a new message with a new key"} {
			if !strings.Contains(letter.Payload, want) {
				t.Fatalf("%s: the dead letter does not say %q:\n%s", tc.name, want, letter.Payload)
			}
		}
	}
}
