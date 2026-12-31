package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

func createWaitingItems(t *testing.T, js natsgo.JetStreamContext) {
	t.Helper()
	for _, declared := range topology.Declared() {
		if declared.Name() != "KV_"+bus.WaitingItemsBucket {
			continue
		}
		config := declared.Config()
		config.Replicas, config.Storage, config.MaxBytes = 1, natsgo.MemoryStorage, 1<<20
		if _, err := js.AddStream(&config); err != nil {
			t.Fatalf("make the store of the waiting items: %v", err)
		}
		return
	}
	t.Fatalf("the hub declares no %s", bus.WaitingItemsBucket)
}

type itemJudge func(contracts.Envelope) (bus.DispatchSessionAccessAnswer, error)

func allowsItem(contracts.Envelope) (bus.DispatchSessionAccessAnswer, error) {
	return bus.DispatchSessionAccessAnswer{Allowed: true}, nil
}

func refusesItem(contracts.Envelope) (bus.DispatchSessionAccessAnswer, error) {
	return bus.DispatchSessionAccessAnswer{}, nil
}

type waitingRig struct {
	*privateRig
	answer *privacyAnswer
	ahead  atomic.Int64
	judges atomic.Pointer[itemJudge]
	judged atomic.Int64
}

func (rig *waitingRig) now() time.Time { return time.Now().Add(time.Duration(rig.ahead.Load())) }

func newWaitingRig(t *testing.T, stored bool) *waitingRig {
	t.Helper()
	start := time.Now()
	rig := &waitingRig{privateRig: newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond, now: func() time.Time { return start }})}
	client := rig.harness.client
	storePrivacyAnswer(t, client, bus.PrivacyAnswerRestricted)
	rig.answer = newPrivacyAnswer(client, logging.New("test"))
	rig.answer.clock = rig.harness.sessionClock
	rig.answer.refresh(t.Context())
	attachPrivacyAnswer(rig.privateRig, rig.answer)
	access := bus.NewDispatchSessionAccess(client)
	rig.deps.receivingReports = newReceivingReports(client, access, rig.harness.config.logger)
	rig.deps.delivery.sessionAccess, rig.relays.cfg.sessionAccess = access, access
	waiting := newWaitingItems(rig.met, rig.harness.config.logger)
	waiting.keepIn(bus.NewWaitingItems(client))
	rig.deps.delivery.waiting, rig.relays.cfg.waiting = waiting, waiting
	rig.deps.delivery.now, rig.relays.cfg.now = rig.now, rig.now
	rig.judge(allowsItem)
	if stored {
		createWaitingItems(t, client.JS())
	}
	return rig
}

func (rig *waitingRig) judge(judges itemJudge) { rig.judges.Store(&judges) }

func (rig *waitingRig) serveDispatch(t *testing.T) {
	t.Helper()
	service := setupPublishTestClientOn(t, rig.url)
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), service, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		if request.Item == nil {
			return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
		}
		rig.judged.Add(1)
		return (*rig.judges.Load())(*request.Item)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	if err := service.Connection().Flush(); err != nil {
		t.Fatal(err)
	}
}

func (rig *waitingRig) register(t *testing.T, sessionID string, topics ...string) (token string, receiver *sessionStandIn) {
	t.Helper()
	receiver = startSessionStandIn(t, rig.url, sessionID, answerDone)
	token = listenerCredentialToken(t, rig.privateRig, sessionID, sessionID+"@example.com", "INFRA")
	requireStatus(t, rig.subscribe(t, token, sessionID, append(topics, infraEvent)...), http.StatusOK, "the registration of "+sessionID)
	return token, receiver
}

func (rig *waitingRig) registerChecked(t *testing.T, sessionID string, checked time.Time) {
	t.Helper()
	token := fmt.Sprintf("%s-checked-%d", sessionID, checked.UnixMilli())
	answer := sessionAnswer(sessionID, sessionID+"@example.com", rig.caller.JKT())
	answer.Projects, answer.ProjectsCheckedAt = []string{"INFRA"}, checked.UnixMilli()
	rig.broker.Says(token, answer)
	requireStatus(t, rig.subscribe(t, token, sessionID, infraEvent), http.StatusOK, "the next registration of "+sessionID)
}

func (rig *waitingRig) loseProjectCheck(t *testing.T, sessionID, private string) {
	t.Helper()
	rig.makePrivate(t, private)
	rig.registerChecked(t, sessionID, rig.private.now().Add(-mailProjectCheckLifetime))
}

func (rig *waitingRig) held(t *testing.T) []bus.WaitingItem {
	t.Helper()
	items := bus.NewWaitingItems(rig.harness.client)
	var held []bus.WaitingItem
	for from := uint64(0); ; {
		item, err := items.Next(testwait.Context(t), from)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return held
		}
		if err != nil {
			t.Fatalf("read the waiting items: %v", err)
		}
		held, from = append(held, item), item.Revision+1
	}
}

func (rig *waitingRig) requireHeld(t *testing.T, want int, when string) {
	t.Helper()
	if held := rig.held(t); len(held) != want {
		t.Fatalf("%s the store holds %d waiting items, want %d", when, len(held), want)
	}
}

func (rig *waitingRig) awaitHeld(t *testing.T, want int) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("the store to hold %d waiting items", want), func() bool { return len(rig.held(t)) == want })
}

func (rig *waitingRig) runOut(t *testing.T, seq uint64) {
	t.Helper()
	if err := rig.harness.client.JS().DeleteMsg(bus.Stream, seq); err != nil {
		t.Fatalf("take message %d out of the stream: %v", seq, err)
	}
}

func (rig *waitingRig) startedListener(t *testing.T) *waitingHandOut {
	t.Helper()
	cfg := *rig.deps.delivery
	cfg.waiting = newWaitingItems(metrics.New(), cfg.logger)
	cfg.waiting.keepIn(bus.NewWaitingItems(setupPublishTestClientOn(t, rig.url)))
	return &waitingHandOut{cfg: cfg, relays: rig.relays}
}

func (rig *waitingRig) handOut(t *testing.T) {
	t.Helper()
	rig.startedListener(t).pass(testwait.Context(t))
}

func (rig *waitingRig) publish(t *testing.T, item contracts.Envelope, subject string) uint64 {
	t.Helper()
	ack, err := rig.harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatalf("store %s on %s: %v", item.EventID, subject, err)
	}
	return ack.Sequence
}

func (rig *waitingRig) publishHeld(t *testing.T, item contracts.Envelope, subject string) uint64 {
	t.Helper()
	seq := rig.publish(t, item, subject)
	rig.awaitHeld(t, 1)
	return seq
}

func (rig *waitingRig) hold(t *testing.T, key string) contracts.Envelope {
	t.Helper()
	own := contracts.LegacyAgentSubject(privIntruder)
	item := judgedItem(own, key)
	waits := waitingItem{receiver: waitsForSession + privIntruder, subject: own, msgID: key, seq: 1, at: time.Now(), data: marshalListenerEnvelope(t, item)}
	if err := bus.NewWaitingItems(rig.harness.client).Hold(testwait.Context(t), waits.key(), waits.heldHeader(), waits.data); err != nil {
		t.Fatalf("put %s into the store of the waiting items: %v", key, err)
	}
	return item
}

type waitingCause struct {
	name       string
	begin, end func(t *testing.T, rig *waitingRig)
}

func unreadAnswer() waitingCause {
	return waitingCause{
		name: "this listener cannot read the answer",
		begin: func(t *testing.T, rig *waitingRig) {
			rig.serveDispatch(t)
			losePrivacyAnswer(t, rig.answer)
		},
		end: func(t *testing.T, rig *waitingRig) {
			rig.answer.read = bus.ReadPrivacyAnswer
			rig.answer.refresh(t.Context())
			if got := rig.answer.current(); got != bus.PrivacyAnswerRestricted {
				t.Fatalf("the listener reads the answer as %q again, want %q", got, bus.PrivacyAnswerRestricted)
			}
		},
	}
}

func stoppedDispatch() waitingCause {
	return waitingCause{
		name:  "Dispatch is stopped",
		begin: func(*testing.T, *waitingRig) {},
		end:   func(t *testing.T, rig *waitingRig) { rig.serveDispatch(t) },
	}
}

func undecidedItem() waitingCause {
	return waitingCause{
		name: "Dispatch cannot judge the item yet",
		begin: func(t *testing.T, rig *waitingRig) {
			rig.judge(func(contracts.Envelope) (bus.DispatchSessionAccessAnswer, error) {
				return bus.DispatchSessionAccessAnswer{}, bus.ErrItemUndecided
			})
			rig.serveDispatch(t)
		},
		end: func(_ *testing.T, rig *waitingRig) { rig.judge(allowsItem) },
	}
}

func staleProjectCheck() waitingCause {
	return waitingCause{
		name: "the session's project check no longer counts",
		begin: func(t *testing.T, rig *waitingRig) {
			rig.serveDispatch(t)
			rig.loseProjectCheck(t, privIntruder, "INFRA")
		},
		end: func(t *testing.T, rig *waitingRig) { rig.registerChecked(t, privIntruder, rig.private.now()) },
	}
}

func judgedItem(topic, key string) contracts.Envelope {
	item := listenerTestEnvelope(topic, key)
	item.Source = "dispatch"
	return item
}

const pastTwiceTheAge = 150 * time.Hour

func TestWhatRanOutWhileTheAnswerWasUnknownArrives(t *testing.T) {
	t.Parallel()
	for _, cause := range []waitingCause{unreadAnswer(), stoppedDispatch(), undecidedItem(), staleProjectCheck()} {
		for name, subject := range map[string]string{
			"an item on a session's own subject": contracts.LegacyAgentSubject(privIntruder),
			"an event of a topic it follows":     infraEvent,
		} {
			t.Run(cause.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				rig := newWaitingRig(t, true)
				_, receiver := rig.register(t, privIntruder)
				cause.begin(t, rig)
				rig.ahead.Store(int64(waitingSessionAge))
				item := judgedItem(subject, "ran-out-session")
				rig.runOut(t, rig.publishHeld(t, item, subject))
				rig.ahead.Store(int64(pastTwiceTheAge))
				rig.handOut(t)
				rig.requireHeld(t, 1, "while the answer is still missing")

				cause.end(t, rig)
				rig.handOut(t)
				if frame := receiveFrames(t, receiver, 1)[0]; frame.item.EventID != item.EventID {
					t.Fatalf("the session received %s, want the item that waited, %s", frame.item.EventID, item.EventID)
				}
				rig.requireHeld(t, 0, "after the item went back")
				marker, _ := rig.storeEvent(t, infraEvent)
				receiver.noneBefore(t, marker)
			})
		}
		for _, kind := range []struct {
			name    string
			keep    bus.Keep
			attempt int
		}{
			{name: "a comment kept for a role for an hour", attempt: 1},
			{name: "the third window of an event for a role", keep: bus.KeepFor(time.Hour, "ran-out-role"), attempt: 3},
		} {
			t.Run(cause.name+"/"+kind.name, func(t *testing.T) {
				t.Parallel()
				const role = "waiting-reviewer"
				rig := newWaitingRig(t, true)
				token, receiver := rig.register(t, privIntruder)
				requireStatus(t, rig.claimAs(t, token, privIntruder, role), http.StatusOK, "the claim of the role")
				awaitKeptHandoversIdle(t, rig.deps.delivery, role)
				cause.begin(t, rig)
				awaitKeptHandoversIdle(t, rig.deps.delivery, role)
				cfg, ctx := *rig.deps.delivery, testwait.Context(t)
				lane := keptLane{role: role, keepFor: kind.keep.For}
				item := judgedItem(contracts.RoleTopicPrefix+role, "ran-out-role")
				ack, err := cfg.keepPublish(ctx, lane.subject(), item, bus.KeptAttemptMsgID(item.DedupeKey, role, kind.attempt), kind.keep)
				if err != nil {
					t.Fatal(err)
				}
				if err := drainKeptRole(ctx, cfg, role, cfg.now); err != nil {
					t.Fatal(err)
				}
				rig.requireHeld(t, 0, "at the start of the window")
				rig.ahead.Store(int64(roleKeepWindow - waitingRoleMargin + time.Minute))
				if err := drainKeptRole(ctx, cfg, role, cfg.now); err != nil {
					t.Fatal(err)
				}
				rig.requireHeld(t, 1, "at the end of the window")
				cursor, err := rig.harness.client.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
				if err != nil || cursor.Cursor.Kept != ack.Sequence || cursor.Cursor.Claiming != 0 || len(cursor.Cursor.Passed) != 0 {
					t.Fatalf("the lane's cursor is %+v (%v) after its one copy moved, want it past %d with no claim and no passed copy", cursor.Cursor, err, ack.Sequence)
				}
				rig.runOut(t, ack.Sequence)
				rig.ahead.Store(int64(pastTwiceTheAge))
				rig.handOut(t)
				rig.requireHeld(t, 1, "while the answer is still missing")

				cause.end(t, rig)
				rig.handOut(t)
				if frame := receiveFrames(t, receiver, 1)[0]; frame.item.EventID != item.EventID {
					t.Fatalf("the holder received %s, want the copy that waited, %s", frame.item.EventID, item.EventID)
				}
				rig.requireHeld(t, 0, "after the copy went back")
				returned, err := rig.harness.client.NextStoredMessage(ctx, lane.subject(), ack.Sequence+1)
				if err != nil {
					t.Fatalf("read the copy that went back to the lane: %v", err)
				}
				if got := bus.KeptCopyAttempt(returned.MsgID, item.DedupeKey, role); got != kind.attempt {
					t.Fatalf("the copy went back as attempt %d, want %d still", got, kind.attempt)
				}
				if notices := storedForwards(t, rig.harness.client, bus.KeptExpiredSubject(role)); notices != 0 {
					t.Fatalf("Dispatch was told %d times that the copy ended, want never", notices)
				}
			})
		}
	}
}

func TestAnUndecidedCopyHoldsBackNoOtherOfItsRole(t *testing.T) {
	t.Parallel()
	const role, undecided = "waiting-undecided", "undecided-first"
	rig := newWaitingRig(t, true)
	token, receiver := rig.register(t, privIntruder)
	requireStatus(t, rig.claimAs(t, token, privIntruder, role), http.StatusOK, "the claim of the role")
	awaitKeptHandoversIdle(t, rig.deps.delivery, role)
	var decided atomic.Bool
	rig.judge(func(item contracts.Envelope) (bus.DispatchSessionAccessAnswer, error) {
		if item.DedupeKey == undecided && !decided.Load() {
			return bus.DispatchSessionAccessAnswer{}, bus.ErrItemUndecided
		}
		return allowsItem(item)
	})
	rig.serveDispatch(t)
	cfg, ctx := *rig.deps.delivery, testwait.Context(t)
	first, next := judgedItem(contracts.RoleTopicPrefix+role, undecided), judgedItem(contracts.RoleTopicPrefix+role, "undecided-next")
	kept, err := keepRoleMessage(cfg, role, first, bus.Keep{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := keepRoleMessage(cfg, role, next, bus.Keep{}); err != nil {
		t.Fatal(err)
	}
	walk := func() bus.KeptRoleCursor {
		t.Helper()
		if err := drainKeptRole(ctx, cfg, role, cfg.now); err != nil {
			t.Fatal(err)
		}
		stored, err := rig.harness.client.ReadKeptRoleCursor(ctx, role)
		if err != nil {
			t.Fatal(err)
		}
		return stored.Cursor
	}
	if passed := walk().Passed; !slices.Equal(passed, passedCopies(kept)) {
		t.Fatalf("the lane lists %+v as passed, want the undecided copy at %d alone", passed, kept.sequence)
	}
	if frame := receiveFrames(t, receiver, 1)[0]; frame.item.EventID != next.EventID {
		t.Fatalf("the holder received %s, want the copy behind the undecided one, %s", frame.item.EventID, next.EventID)
	}
	rig.requireHeld(t, 0, "long before the undecided copy's limit")

	rig.ahead.Store(int64(roleKeepWindow - waitingRoleMargin + time.Minute))
	if cursor := walk(); len(cursor.Passed) != 0 || !cursor.Settled(kept.sequence) {
		t.Fatalf("the lane's cursor is %+v near the undecided copy's limit, want the copy at %d off its list", cursor, kept.sequence)
	}
	rig.requireHeld(t, 1, "near the undecided copy's limit")
	decided.Store(true)
	rig.handOut(t)
	if frame := receiveFrames(t, receiver, 1)[0]; frame.item.EventID != first.EventID {
		t.Fatalf("the holder received %s, want the copy that waited, %s", frame.item.EventID, first.EventID)
	}
}

func TestACopyThatWaitsForItsProjectLeavesTheNextCopyToDispatch(t *testing.T) {
	t.Parallel()
	const role, refused = "waiting-project", "project-refused"
	for name, begin := range map[string]func(t *testing.T, rig *waitingRig){
		"the list of private projects cannot be read": func(_ *testing.T, rig *waitingRig) { rig.private.view.Store(nil) },
		"the holder's project check no longer counts": func(t *testing.T, rig *waitingRig) { rig.loseProjectCheck(t, privIntruder, "PRIV") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitingRig(t, true)
			token, _ := rig.register(t, privIntruder)
			requireStatus(t, rig.claimAs(t, token, privIntruder, role), http.StatusOK, "the claim of the role")
			rig.judge(func(item contracts.Envelope) (bus.DispatchSessionAccessAnswer, error) {
				if item.DedupeKey == refused {
					return refusesItem(item)
				}
				return allowsItem(item)
			})
			rig.serveDispatch(t)
			begin(t, rig)
			awaitKeptHandoversIdle(t, rig.deps.delivery, role)
			cfg, ctx := *rig.deps.delivery, testwait.Context(t)
			allowed := judgedItem(contracts.RoleTopicPrefix+role, "project-allowed")
			if _, err := keepRoleMessage(cfg, role, allowed, bus.Keep{Origin: "notifications.dispatch.issue.PRIV.PRIV-1.comment"}); err != nil {
				t.Fatal(err)
			}
			if _, err := keepRoleMessage(cfg, role, judgedItem(contracts.RoleTopicPrefix+role, refused), bus.Keep{}); err != nil {
				t.Fatal(err)
			}
			rig.ahead.Store(int64(roleKeepWindow + time.Minute))
			if err := drainKeptRole(ctx, cfg, role, cfg.now); err != nil {
				t.Fatal(err)
			}
			if held := rig.held(t); len(held) != 1 || !strings.Contains(string(held[0].Data), allowed.EventID) {
				t.Fatalf("the store holds %d items, want the copy that only its project holds back, %s", len(held), allowed.EventID)
			}
			if notices := storedForwards(t, rig.harness.client, bus.KeptExpiredSubject(role)); notices != 1 {
				t.Fatalf("Dispatch was told %d times that a copy ended, want once, for the copy that it refused", notices)
			}
		})
	}
}

func TestAVacantRolesCopyWaitsOnlyWhileItsClaimsAreRefused(t *testing.T) {
	t.Parallel()
	const sender = "ses_waiting_sender"
	for _, row := range []struct {
		name, role   string
		known, waits bool
	}{
		{name: "a project's role while the answer is missing", role: privRole, waits: true},
		{name: "a role of no project while the answer is missing", role: "waiting-nobody"},
		{name: "a project's role while the answer is known", role: privRole, known: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitingRig(t, true)
			cause := unreadAnswer()
			if !row.known {
				cause.begin(t, rig)
			}
			cfg, ctx := *rig.deps.delivery, testwait.Context(t)
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+row.role, "agent-to-a-role")
			item.SourceSession = sender
			if _, err := keepRoleMessage(cfg, row.role, item, bus.Keep{}); err != nil {
				t.Fatal(err)
			}
			rig.ahead.Store(int64(roleKeepWindow + time.Minute))
			if err := drainKeptRole(ctx, cfg, row.role, cfg.now); err != nil {
				t.Fatal(err)
			}
			held, letters := 0, uint64(1)
			if row.waits {
				held, letters = 1, 0
			}
			rig.requireHeld(t, held, "after the window")
			if got := storedForwards(t, rig.harness.client, contracts.LegacyAgentSubject(sender)); got != letters {
				t.Fatalf("the sender was told %d times that its message ended, want %d", got, letters)
			}
			if !row.waits {
				return
			}
			cause.end(t, rig)
			rig.handOut(t)
			rig.requireHeld(t, 0, "once a claim can be judged")
			receiver := startSessionStandIn(t, rig.url, privOwner, answerDone)
			token := listenerCredentialToken(t, rig.privateRig, privOwner, "owner@example.com", "PRIV")
			requireStatus(t, rig.subscribe(t, token, privOwner), http.StatusOK, "the registration of the project's session")
			requireStatus(t, rig.claimAs(t, token, privOwner, row.role), http.StatusOK, "the claim of the role")
			if frame := receiveFrames(t, receiver, 1)[0]; frame.item.EventID != item.EventID {
				t.Fatalf("the role's first holder received %s, want the message that waited, %s", frame.item.EventID, item.EventID)
			}
		})
	}
}

func TestACopyThatWaitedGoesToTheRolesPresentHolder(t *testing.T) {
	t.Parallel()
	const role = "waiting-moved"
	cause := undecidedItem()
	rig := newWaitingRig(t, true)
	before, former := rig.register(t, privIntruder)
	after, present := rig.register(t, privOwner)
	requireStatus(t, rig.claimAs(t, before, privIntruder, role), http.StatusOK, "the first claim of the role")
	awaitKeptHandoversIdle(t, rig.deps.delivery, role)
	cause.begin(t, rig)
	cfg, ctx := *rig.deps.delivery, testwait.Context(t)
	item := judgedItem(contracts.RoleTopicPrefix+role, "moved-role")
	if _, err := keepRoleMessage(cfg, role, item, bus.Keep{}); err != nil {
		t.Fatal(err)
	}
	rig.ahead.Store(int64(roleKeepWindow))
	if err := drainKeptRole(ctx, cfg, role, cfg.now); err != nil {
		t.Fatal(err)
	}
	rig.requireHeld(t, 1, "at the end of the window")
	requireStatus(t, rig.claimAs(t, after, privOwner, role), http.StatusOK, "the claim that moves the role")
	awaitKeptHandoversIdle(t, rig.deps.delivery, role)
	cause.end(t, rig)
	rig.handOut(t)
	if frame := receiveFrames(t, present, 1)[0]; frame.item.EventID != item.EventID {
		t.Fatalf("the role's present holder received %s, want %s", frame.item.EventID, item.EventID)
	}
	marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(privIntruder))
	former.noneBefore(t, marker)
}

func TestAnItemThatIsJudgedNeverWaitsPastItsAge(t *testing.T) {
	t.Parallel()
	fails := func(contracts.Envelope) (bus.DispatchSessionAccessAnswer, error) {
		return bus.DispatchSessionAccessAnswer{}, errors.New("the item cannot be read")
	}
	for name, judges := range map[string]itemJudge{"refused": refusesItem, "answered with an error": fails} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const role = "waiting-judged"
			rig := newWaitingRig(t, true)
			token, receiver := rig.register(t, privIntruder)
			requireStatus(t, rig.claimAs(t, token, privIntruder, role), http.StatusOK, "the claim of the role")
			awaitKeptHandoversIdle(t, rig.deps.delivery, role)
			const ending = "judged-ending"
			rig.judge(func(item contracts.Envelope) (bus.DispatchSessionAccessAnswer, error) {
				if item.DedupeKey == ending {
					return judges(item)
				}
				return allowsItem(item)
			})
			rig.serveDispatch(t)
			rig.ahead.Store(int64(waitingSessionAge))
			own := contracts.LegacyAgentSubject(privIntruder)
			rig.publish(t, judgedItem(own, ending), own)
			next := judgedItem(own, "judged-next")
			rig.publish(t, next, own)
			receiver.noneBefore(t, next)
			testwait.Eventually(t, "the item to be judged again and again", func() bool { return rig.judged.Load() > 6 })
			rig.requireHeld(t, 0, "after an answer about the session's item")

			cfg, ctx := *rig.deps.delivery, testwait.Context(t)
			rig.ahead.Store(0)
			if _, err := keepRoleMessage(cfg, role, judgedItem(contracts.RoleTopicPrefix+role, ending), bus.Keep{}); err != nil {
				t.Fatal(err)
			}
			later := judgedItem(contracts.RoleTopicPrefix+role, "judged-later")
			rig.ahead.Store(int64(roleKeepWindow + time.Minute))
			cfg.keepPublish = keepSince(cfg.keepPublish, rig.now)
			if _, err := keepRoleMessage(cfg, role, later, bus.Keep{}); err != nil {
				t.Fatal(err)
			}
			if err := drainKeptRole(ctx, cfg, role, cfg.now); err != nil {
				t.Fatal(err)
			}
			receiver.noneBefore(t, later)
			rig.requireHeld(t, 0, "after an answer about the role's copy")
			if notices := storedForwards(t, rig.harness.client, bus.KeptExpiredSubject(role)); notices != 1 {
				t.Fatalf("Dispatch was told %d times that the judged copy ended, want once", notices)
			}
		})
	}
}

func keepSince(publish keptRolePublish, now func() time.Time) keptRolePublish {
	return func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
		keep.Since = now()
		return publish(ctx, subject, item, msgID, keep)
	}
}

func TestAnItemThatWaitedAndIsRefusedReachesNobody(t *testing.T) {
	t.Parallel()
	const record = "private.INFRA.notifications.dispatch.record.INFRA.INFRA-1.plan.recorded"
	for _, row := range []struct {
		name, subject string
		item          contracts.Envelope
		counted       int64
	}{
		{"an event of a followed topic", infraEvent, judgedItem(infraEvent, "waited-refused"), 1},
		{"a private record of a followed topic", record, recordItem(t, record, "INFRA", "INFRA-1", "plan.recorded", "waited-refused"), 1},
		{"an item on the session's own subject", contracts.LegacyAgentSubject(privIntruder), judgedItem(contracts.LegacyAgentSubject(privIntruder), "waited-refused"), -1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cause := stoppedDispatch()
			rig := newWaitingRig(t, true)
			bustest.CarryPrivateRecords(t, rig.harness.client.JS())
			_, receiver := rig.register(t, privIntruder, "notifications.dispatch.record.>")
			cause.begin(t, rig)
			rig.ahead.Store(int64(waitingSessionAge))
			rig.runOut(t, rig.publishHeld(t, row.item, row.subject))
			rig.judge(refusesItem)
			cause.end(t, rig)
			before := rig.judged.Load()
			rig.handOut(t)
			testwait.Eventually(t, "the hand-out and then the relay to judge the item", func() bool { return rig.judged.Load() > before+1 })
			marker, _ := rig.storeEvent(t, infraEvent)
			receiver.noneBefore(t, marker)
			rig.requireHeld(t, 0, "after the refusal")
			testwait.Eventually(t, "the frames that the refusal ended to be counted", func() bool { return rig.withheld(t, withheldRecipientRefused) == row.counted })
		})
	}
}

func TestAListenerThatCannotStoreWhatWaitsEndsNoneOfIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		last  string
		keeps func(rig *waitingRig) *waitingItems
	}{
		{"the hub has no store", bus.PrivacyAnswerRestricted, func(rig *waitingRig) *waitingItems { return rig.deps.delivery.waiting }},
		{"the listener keeps nothing", bus.PrivacyAnswerRestricted, func(rig *waitingRig) *waitingItems { return newWaitingItems(metrics.New(), rig.harness.config.logger) }},
		{"the hub has no store, and an older listener can run", bus.PrivacyAnswerOpen, func(rig *waitingRig) *waitingItems { return rig.deps.delivery.waiting }},
		{"the listener keeps nothing, and an older listener can run", bus.PrivacyAnswerOpen, func(rig *waitingRig) *waitingItems { return newWaitingItems(metrics.New(), rig.harness.config.logger) }},
		{"the listener's grant refuses the store", bus.PrivacyAnswerRestricted, func(rig *waitingRig) *waitingItems {
			waiting := newWaitingItems(metrics.New(), rig.harness.config.logger)
			waiting.keep = func(context.Context, waitingItem) error { return bus.ErrPublishDenied }
			return waiting
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const role = "waiting-unstored"
			rig := newWaitingRig(t, false)
			token, receiver := rig.register(t, privIntruder)
			requireStatus(t, rig.claimAs(t, token, privIntruder, role), http.StatusOK, "the claim of the role")
			awaitKeptHandoversIdle(t, rig.deps.delivery, role)
			storePrivacyAnswer(t, rig.harness.client, row.last)
			rig.answer.refresh(t.Context())
			cause := unreadAnswer()
			cause.begin(t, rig)
			cfg, ctx := *rig.deps.delivery, testwait.Context(t)
			cfg.waiting, cfg.roleKeepDrains = row.keeps(rig), newRoleKeepGuards()
			item := judgedItem(contracts.RoleTopicPrefix+role, "unstored-role")
			kept, err := keepRoleMessage(cfg, role, item, bus.Keep{})
			if err != nil {
				t.Fatal(err)
			}
			rig.ahead.Store(int64(2 * roleKeepWindow))
			sweep := func(cfg listenerDeliveryHandlerConfig) {
				sweepOnce(ctx, cfg)
				awaitKeptHandoversIdle(t, &cfg, role)
			}
			sweep(cfg)
			cursor, err := rig.harness.client.ReadKeptRoleCursor(ctx, role)
			if err != nil || cursor.Cursor.Settled(kept.sequence) || cursor.Cursor.Claiming != 0 {
				t.Fatalf("the lane's cursor is %+v (%v), want the copy at %d not settled and no claim", cursor.Cursor, err, kept.sequence)
			}
			if listed := cursor.Cursor.PassedAt(kept.sequence) >= 0; listed != (row.last == bus.PrivacyAnswerRestricted) {
				t.Fatalf("the lane's cursor is %+v, listed=%t, want the copy listed only while no older listener can run", cursor.Cursor, listed)
			}
			cfg.waiting.resumes.Store(0)
			cfg.roleKeepDrains = newRoleKeepGuards()
			sweep(cfg)
			if again, err := rig.harness.client.ReadKeptRoleCursor(ctx, role); err != nil || !again.Cursor.Equal(cursor.Cursor) {
				t.Fatalf("the next walk that cannot store the copy leaves the lane's cursor %+v (%v), want it as it was, %+v", again.Cursor, err, cursor.Cursor)
			}
			if notices := storedForwards(t, rig.harness.client, bus.KeptExpiredSubject(role)); notices != 0 {
				t.Fatalf("Dispatch was told %d times that the copy ended, want never", notices)
			}

			createWaitingItems(t, rig.harness.client.JS())
			rig.deps.delivery.waiting.resumes.Store(0)
			sweep(*rig.deps.delivery)
			rig.requireHeld(t, 1, "once a listener that can store it walks the lane")
			storePrivacyAnswer(t, rig.harness.client, bus.PrivacyAnswerRestricted)
			cause.end(t, rig)
			rig.handOut(t)
			if frame := receiveFrames(t, receiver, 1)[0]; frame.item.EventID != item.EventID {
				t.Fatalf("the holder received %s, want %s", frame.item.EventID, item.EventID)
			}
		})
	}
}

func TestAFrameStaysWithItsConsumerUntilItIsStored(t *testing.T) {
	t.Parallel()
	cause := unreadAnswer()
	rig := newWaitingRig(t, false)
	_, receiver := rig.register(t, privIntruder)
	cause.begin(t, rig)
	rig.ahead.Store(int64(waitingSessionAge))
	own := contracts.LegacyAgentSubject(privIntruder)
	item := judgedItem(own, "stays-unstored")
	rig.publish(t, item, own)
	testwait.Eventually(t, "a try to store the frame to fail", func() bool {
		recorder := httptest.NewRecorder()
		rig.met.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		return counterValue(t, recorder.Body.String(), `envoy_waiting_items_moves_total{receiver="session",result="keep_failed"}`) > 0
	})
	createWaitingItems(t, rig.harness.client.JS())
	rig.relays.cfg.waiting.resumes.Store(0)
	rig.awaitHeld(t, 1)
	cause.end(t, rig)
	rig.handOut(t)
	if frame := receiveFrames(t, receiver, 1)[0]; frame.item.EventID != item.EventID {
		t.Fatalf("the session received %s, want %s", frame.item.EventID, item.EventID)
	}
}

func TestAFrameLeavesItsConsumerOnlyWhereItsOwnItemIsStored(t *testing.T) {
	t.Parallel()
	rig := newWaitingRig(t, true)
	ctx, items := testwait.Context(t), bus.NewWaitingItems(rig.harness.client)
	streamID, err := rig.harness.client.StreamID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	own := contracts.LegacyAgentSubject(privIntruder)
	for i, row := range []struct {
		name   string
		change func(header natsgo.Header, data []byte) []byte
		acks   int32
	}{
		{"the same item", func(_ natsgo.Header, data []byte) []byte { return data }, 1},
		{"another text", func(_ natsgo.Header, data []byte) []byte { return append(data, ' ') }, 0},
		{"another header", func(header natsgo.Header, data []byte) []byte {
			header.Set("Envoy-Test", "another")
			return data
		}, 0},
	} {
		acker := &countingAcker{}
		frame := bus.SessionMessage{SessionAcker: acker, Subject: own, Data: marshalListenerEnvelope(t, judgedItem(own, "stored-before")),
			StreamSeq: uint64(i + 1), StoredAt: rig.now().Add(-waitingSessionAge)}
		stored := sessionWaitingItem(privIntruder, streamID, frame)
		header := stored.heldHeader()
		if err := items.Hold(ctx, stored.key(), header, row.change(header, slices.Clone(frame.Data))); err != nil {
			t.Fatalf("%s: put the item into the store: %v", row.name, err)
		}
		logs := &cmdtest.LockedBuffer{}
		rig.relays.cfg.waiting = newWaitingItems(metrics.New(), logging.NewWithWriter("test", logs))
		rig.relays.cfg.waiting.keepIn(items)
		if kept := rig.relays.keepFrame(ctx, privIntruder, streamID, frame); kept != (row.acks == 1) || acker.acks.Load() != row.acks {
			t.Errorf("%s under the frame's key: the frame left %v with %d acknowledgements, want %d", row.name, kept, acker.acks.Load(), row.acks)
		}
		failed := linesIn(logs.String(), "listener could not keep an item that waits for a missing answer; the item stays where it is and is tried again",
			map[string]any{"stream_seq": float64(frame.StreamSeq)})
		if len(failed) != int(1-row.acks) {
			t.Errorf("%s under the frame's key: the listener logged %d failures, want %d:\n%s", row.name, len(failed), 1-row.acks, logs)
		}
		for _, line := range failed {
			if reason, _ := line["error"].(string); !strings.Contains(reason, "holds another item under its key") {
				t.Errorf("%s under the frame's key: the listener logged the reason %q, want that the store holds another item", row.name, reason)
			}
		}
	}
}

func TestListenersThatHandOutAtOnceDeliverOnce(t *testing.T) {
	t.Parallel()
	cause := unreadAnswer()
	rig := newWaitingRig(t, true)
	_, receiver := rig.register(t, privIntruder)
	cause.begin(t, rig)
	rig.ahead.Store(int64(waitingSessionAge))
	own := contracts.LegacyAgentSubject(privIntruder)
	const items = 5
	want := map[string]bool{}
	for index := range items {
		item := judgedItem(own, fmt.Sprintf("handed-out-at-once-%d", index))
		want[item.EventID] = true
		rig.publish(t, item, own)
	}
	rig.awaitHeld(t, items)
	cause.end(t, rig)
	var passes sync.WaitGroup
	for range 3 {
		handOut := rig.startedListener(t)
		passes.Go(func() { handOut.pass(testwait.Context(t)) })
	}
	passes.Wait()
	for _, frame := range receiveFrames(t, receiver, items) {
		if !want[frame.item.EventID] {
			t.Fatalf("the session received %s twice, or it is none of the items", frame.item.EventID)
		}
		delete(want, frame.item.EventID)
	}
	marker, _ := rig.storeEvent(t, infraEvent)
	receiver.noneBefore(t, marker)
	rig.requireHeld(t, 0, "after every pass")
}

func TestItemsThatCannotGoOutHoldUpNoOther(t *testing.T) {
	t.Parallel()
	rig := newWaitingRig(t, true)
	_, receiver := rig.register(t, privIntruder)
	rig.serveDispatch(t)
	items := bus.NewWaitingItems(rig.harness.client)
	for index := range waitingHandOutMisses {
		if err := items.Hold(testwait.Context(t), fmt.Sprintf("a-key-of-no-item-%d", index), natsgo.Header{waitsForHeader: {waitsForSession + privIntruder}}, []byte("{}")); err != nil {
			t.Fatal(err)
		}
	}
	item := rig.hold(t, "behind-the-others")
	handOut := rig.startedListener(t)
	handOut.pass(testwait.Context(t))
	rig.requireHeld(t, waitingHandOutMisses+1, "after a pass that met only items it cannot hand out")
	handOut.pass(testwait.Context(t))
	if frame := receiveFrames(t, receiver, 1)[0]; frame.item.EventID != item.EventID {
		t.Fatalf("the session received %s, want %s", frame.item.EventID, item.EventID)
	}
}

type waitingPod struct {
	*receiverRig
	sweeps *clocktest.Fake
}

func (rig *waitingRig) startPod(t *testing.T, instance string) *waitingPod {
	t.Helper()
	deps, cfg := *rig.deps, *rig.deps.delivery
	pod := &waitingPod{sweeps: clocktest.New(time.Now())}
	cfg.clock = pod.sweeps
	cfg.waiting = newWaitingItems(metrics.New(), cfg.logger)
	cfg.waiting.keepIn(bus.NewWaitingItems(setupPublishTestClientOn(t, rig.url)))
	deps.delivery = &cfg
	loops := &holderLoops{deps: &deps, relays: rig.relays, logger: cfg.logger, sessionLive: time.Hour, sessionReapInterval: time.Hour,
		roleClaimReapInterval: time.Hour, sessionConsumerSweepInterval: time.Hour}
	pod.receiverRig = newReceiverRig(t, rig.url, "waiting-lease-machine", instance, func(_ context.Context, msg *natsgo.Msg) { _ = msg.Ack() }, testReceiveTiming(), testLeaseTiming())
	pod.lease.now = clocktest.New(time.Now()).Now
	pod.lease.Start(context.Background(), nil)
	pod.receiver.Start(loops.start)
	return pod
}

func TestOnlyTheLeasesHolderHandsWaitingItemsOut(t *testing.T) {
	t.Parallel()
	rig := newWaitingRig(t, true)
	_, receiver := rig.register(t, privIntruder)
	rig.serveDispatch(t)
	first := rig.hold(t, "in-the-first-term")
	holder := rig.startPod(t, "pod-holder")
	holder.sweeps.AwaitArmed(t, "the holder's sweeps", 2)
	standby := rig.startPod(t, "pod-standby")
	standby.awaitLeaseReads(t, "the standby to read whose the lease is")
	standby.sweeps.Advance(waitingHandOutInterval)
	if armed := standby.sweeps.Armed(); len(armed) != 0 {
		t.Fatalf("a standby has a sweep due at %v, want none", armed)
	}
	rig.requireHeld(t, 1, "after the standby's interval")

	holder.sweeps.Advance(waitingHandOutInterval)
	if frame := receiveFrames(t, receiver, 1)[0]; frame.item.EventID != first.EventID {
		t.Fatalf("the session received %s, want the item that the holder hands out, %s", frame.item.EventID, first.EventID)
	}
	rig.awaitHeld(t, 0)
	holder.sweeps.AwaitArmed(t, "the holder's sweeps after its pass", 2)
	second := rig.hold(t, "in-the-next-term")
	if err := holder.lease.Release(testwait.Context(t)); err != nil {
		t.Fatalf("release the holder's lease: %v", err)
	}
	testwait.Eventually(t, "the former holder's sweeps to end with its term", func() bool { return len(holder.sweeps.Armed()) == 0 })
	standby.sweeps.AwaitArmed(t, "the next holder's sweeps", 2)
	rig.requireHeld(t, 1, "before the next holder's interval")
	standby.sweeps.Advance(waitingHandOutInterval)
	if frame := receiveFrames(t, receiver, 1)[0]; frame.item.EventID != second.EventID {
		t.Fatalf("the session received %s, want the item that the next holder hands out, %s", frame.item.EventID, second.EventID)
	}
}

func TestATermThatEndsDuringTheQuestionHandsNothingOut(t *testing.T) {
	t.Parallel()
	rig := newWaitingRig(t, true)
	_, receiver := rig.register(t, privIntruder)
	term, endTerm := context.WithCancel(testwait.Context(t))
	defer endTerm()
	rig.judge(func(item contracts.Envelope) (bus.DispatchSessionAccessAnswer, error) {
		endTerm()
		return allowsItem(item)
	})
	rig.serveDispatch(t)
	item := rig.hold(t, "asked-as-the-term-ends")
	logs := &cmdtest.LockedBuffer{}
	handOut := rig.startedListener(t)
	handOut.cfg.logger = logging.NewWithWriter("test", logs)
	handOut.pass(term)
	rig.requireHeld(t, 1, "after the term ended")
	if logged := logs.String(); logged != "" {
		t.Fatalf("the ended term's hand-out logged a failure, want none:\n%s", logged)
	}

	rig.judge(allowsItem)
	handOut.pass(testwait.Context(t))
	if frame := receiveFrames(t, receiver, 1)[0]; frame.item.EventID != item.EventID {
		t.Fatalf("the session received %s in the next term, want %s", frame.item.EventID, item.EventID)
	}
}

func TestAnEdgesItemIsStoredFromTheStreamAndForItsOwnSessionAlone(t *testing.T) {
	t.Parallel()
	const edgeMachine, edgeSession, elsewhere = "edge-machine", "ses_waiting_edge", "ses_waiting_elsewhere"
	rig := newWaitingRig(t, true)
	put := func(sessionID, machine string) {
		if err := rig.deps.sessions.Put(sessionID, session.SessionEntry{MachineID: machine, SelfSubscribed: true, Title: sessionID, Projects: []string{"INFRA"}}); err != nil {
			t.Fatal(err)
		}
	}
	put(edgeSession, edgeMachine)
	put(elsewhere, "test-machine")
	own, foreign := contracts.LegacyAgentSubject(edgeSession), contracts.LegacyAgentSubject(elsewhere)
	item := judgedItem(own, "edge-own")
	stored, others := rig.publish(t, item, own), rig.publish(t, judgedItem(foreign, "edge-foreign"), foreign)
	agents := rig.publish(t, listenerTestEnvelope(own, "edge-agents"), own)
	streamID, err := rig.harness.client.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	machine, cfg := bus.ListenerSpelling(edgeMachine), *rig.deps.delivery
	keep := func(machine string, request bus.EdgeWaitingRequest) error {
		return cfg.keepForEdge(testwait.Context(t), machine, request)
	}
	valid := bus.EdgeWaitingRequest{Session: edgeSession, StreamID: streamID, Sequence: stored}
	if err := keep(machine, valid); err == nil {
		t.Fatal("an item that is not about to run out was stored")
	}
	rig.ahead.Store(int64(waitingSessionAge))
	for name, refused := range map[string]struct {
		machine string
		request bus.EdgeWaitingRequest
	}{
		"another machine's session":        {bus.ListenerSpelling("another-edge"), valid},
		"a session of a cluster listener":  {machine, bus.EdgeWaitingRequest{Session: elsewhere, StreamID: streamID, Sequence: others}},
		"another session's item":           {machine, bus.EdgeWaitingRequest{Session: edgeSession, StreamID: streamID, Sequence: others}},
		"a session that nobody registered": {machine, bus.EdgeWaitingRequest{Session: "ses_waiting_unknown", StreamID: streamID, Sequence: stored}},
		"another stream":                   {machine, bus.EdgeWaitingRequest{Session: edgeSession, StreamID: "another", Sequence: stored}},
		"a sequence that holds nothing":    {machine, bus.EdgeWaitingRequest{Session: edgeSession, StreamID: streamID, Sequence: agents + 1000}},
		"an item that Dispatch never sees": {machine, bus.EdgeWaitingRequest{Session: edgeSession, StreamID: streamID, Sequence: agents}},
	} {
		if err := keep(refused.machine, refused.request); err == nil {
			t.Errorf("%s: the item was stored", name)
		}
	}
	rig.requireHeld(t, 0, "after every refused request")
	for range 2 {
		if err := keep(machine, valid); err != nil {
			t.Fatalf("the edge's own item was not stored: %v", err)
		}
	}
	held := rig.held(t)
	if len(held) != 1 || string(held[0].Data) != string(marshalListenerEnvelope(t, item)) {
		t.Fatalf("the store holds %d items, want the edge's one with the text that the stream has", len(held))
	}
	if strings.Contains(held[0].Key, edgeSession) || strings.Contains(held[0].Key, item.EventID) {
		t.Fatalf("the key %s names what it holds", held[0].Key)
	}

	const record = "private.INFRA.notifications.dispatch.record.INFRA.INFRA-1.plan.recorded"
	bustest.CarryPrivateRecords(t, rig.harness.client.JS())
	request := bus.EdgeWaitingRequest{Session: edgeSession, StreamID: streamID,
		Sequence: rig.publish(t, recordItem(t, record, "INFRA", "INFRA-1", "plan.recorded", "edge-record"), record)}
	follow := func(topic string) {
		t.Helper()
		if _, err := rig.deps.registry.Upsert(store.Interest{SessionID: edgeSession, MachineID: edgeMachine}, []string{topic}); err != nil {
			t.Fatalf("let the edge's session follow %s: %v", topic, err)
		}
	}
	follow("notifications.dispatch.record.PRIV.>")
	if err := keep(machine, request); err == nil {
		t.Fatal("a private record that the edge's session does not follow was stored")
	}
	follow("notifications.dispatch.record.>")
	if err := keep(machine, request); err != nil {
		t.Fatalf("a private record that the edge's session follows was not stored: %v", err)
	}
	rig.requireHeld(t, 2, "after the private record that the edge's session follows")
}

func TestAnItemOfASessionThatEndedStopsWaiting(t *testing.T) {
	t.Parallel()
	cause := staleProjectCheck()
	rig := newWaitingRig(t, true)
	rig.register(t, privIntruder)
	cause.begin(t, rig)
	rig.hold(t, "of-an-ended-session")
	rig.handOut(t)
	rig.requireHeld(t, 1, "while the session is registered")
	if err := rig.deps.sessions.Delete(testwait.Context(t), privIntruder); err != nil {
		t.Fatalf("end the session: %v", err)
	}
	rig.handOut(t)
	rig.requireHeld(t, 0, "after the session ended")
}

func TestAHostsListenerSaysOnceThatItemsEnd(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	fake := clocktest.New(time.Now())
	answer := listenerPrivacyAnswer(t, client, bus.PrivacyAnswerOpen)
	logs := &cmdtest.LockedBuffer{}
	done := warnThatItemsEnd(t.Context(), fake, answer, logging.NewWithWriter("test", logs))
	fake.AwaitArmed(t, "the warning's first look", 1)
	fake.Advance(privacyAnswerRefresh)
	fake.AwaitArmed(t, "the warning's second look", 1)
	if logged := logs.String(); logged != "" {
		t.Fatalf("the listener warned while everything is public:\n%s", logged)
	}
	storePrivacyAnswer(t, client, bus.PrivacyAnswerRestricted)
	answer.refresh(t.Context())
	fake.Advance(privacyAnswerRefresh)
	testwait.Receive(t, "the warning's loop to end", done)
	if named := strings.Count(logs.String(), bus.ListenerRoleEnvVar); named != 1 {
		t.Fatalf("the listener named the setting that makes items end %d times, want once:\n%s", named, logs.String())
	}
}

func TestOnlyAMissingAnswerHasItsCode(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		err       error
		code      string
		undecided bool
	}{
		{"the listener cannot read the answer", errPrivacyAnswerUnknown, listenerwire.CodeAuthorizationAnswerMissing, false},
		{"Dispatch does not answer", fmt.Errorf("judge: %w: no responders", bus.ErrAuthorizationAnswerMissing), listenerwire.CodeAuthorizationAnswerMissing, false},
		{"Dispatch cannot judge the item yet", fmt.Errorf("%w: %w", errHandoffUnjudged, bus.ErrItemUndecided), listenerwire.CodeAuthorizationAnswerMissing, true},
		{"Dispatch answers an error", errors.New("session access unavailable"), "", false},
		{"the message may be stored", errors.Join(bus.ErrUnacknowledged, errPrivacyAnswerUnknown), listenerwire.CodeMaybeStored, false},
	} {
		recorder := httptest.NewRecorder()
		writeBusUnavailable(recorder, row.err)
		var refusal listenerwire.APIError
		if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
			t.Fatalf("%s: decode %s: %v", row.name, recorder.Body.String(), err)
		}
		if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" || refusal.Code != row.code || refusal.Undecided != row.undecided {
			t.Errorf("%s: answered %d %s (Retry-After %q), want a 503 with the code %q and undecided %v", row.name, recorder.Code, recorder.Body.String(), recorder.Header().Get("Retry-After"), row.code, row.undecided)
		}
	}
}
