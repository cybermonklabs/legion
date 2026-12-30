package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

// createWaitingItems makes the store of the waiting items as the hub declares it, on one server.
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

// waitingRig is a private rig whose listener reads that something is restricted, on a clock that stands still, and judges the
// age of items by a clock that ahead moves on.
type waitingRig struct {
	*privateRig
	answer *privacyAnswer
	ahead  atomic.Int64
	judges atomic.Pointer[func(contracts.Envelope) (bus.DispatchSessionAccessAnswer, error)]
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
	rig.deps.sessionAccess, rig.deps.delivery.sessionAccess, rig.relays.cfg.sessionAccess = access, access, access
	waiting := newWaitingItems(rig.met, rig.harness.config.logger)
	waiting.keepIn(bus.NewWaitingItems(client))
	rig.deps.delivery.waiting, rig.relays.cfg.waiting = waiting, waiting
	rig.deps.delivery.now, rig.relays.cfg.now = rig.now, rig.now
	rig.judge(func(contracts.Envelope) (bus.DispatchSessionAccessAnswer, error) {
		return bus.DispatchSessionAccessAnswer{Allowed: true}, nil
	})
	if stored {
		createWaitingItems(t, client.JS())
	}
	return rig
}

func (rig *waitingRig) judge(judges func(contracts.Envelope) (bus.DispatchSessionAccessAnswer, error)) {
	rig.judges.Store(&judges)
}

// serveDispatch starts the Dispatch that answers this rig's listener.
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

func (rig *waitingRig) register(t *testing.T, sessionID string) (token string, receiver *sessionStandIn) {
	t.Helper()
	receiver = startSessionStandIn(t, rig.url, sessionID, answerDone)
	token = listenerCredentialToken(t, rig.privateRig, sessionID, sessionID+"@example.com", "INFRA")
	requireStatus(t, rig.subscribe(t, token, sessionID, infraEvent), http.StatusOK, "the registration of "+sessionID)
	return token, receiver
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

// runOut takes the original away, as the stream does at its age limit.
func (rig *waitingRig) runOut(t *testing.T, seq uint64) {
	t.Helper()
	if err := rig.harness.client.JS().DeleteMsg(bus.Stream, seq); err != nil {
		t.Fatalf("take message %d out of the stream: %v", seq, err)
	}
}

// startedListener hands the items out as a listener that has just started does: it has another connection, and nothing in it
// comes from the listener that stored them.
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

// waitingCause is a reason for which an answer is missing: how it begins once the receiver has registered, and how it ends.
// ofOneItem is whether other items can be judged meanwhile, so that a role's copy leaves its lane at once.
type waitingCause struct {
	name       string
	begin, end func(t *testing.T, rig *waitingRig)
	ofOneItem  bool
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
		name:      "Dispatch cannot judge the item yet",
		ofOneItem: true,
		begin: func(t *testing.T, rig *waitingRig) {
			rig.judge(func(contracts.Envelope) (bus.DispatchSessionAccessAnswer, error) {
				return bus.DispatchSessionAccessAnswer{}, bus.ErrItemUndecided
			})
			rig.serveDispatch(t)
		},
		end: func(_ *testing.T, rig *waitingRig) {
			rig.judge(func(contracts.Envelope) (bus.DispatchSessionAccessAnswer, error) {
				return bus.DispatchSessionAccessAnswer{Allowed: true}, nil
			})
		},
	}
}

func dispatchItem(topic, key string) contracts.Envelope {
	item := listenerTestEnvelope(topic, key)
	item.Source = "dispatch"
	return item
}

const pastTwiceTheAge = 150 * time.Hour

// Controls: keep nothing (keepFrame and keptCopyWaits answer false), acknowledge before the store answers, hand out only from
// the listener that stored the item, or give the item back under its old id. In each the item does not arrive.
func TestWhatRanOutWhileTheAnswerWasUnknownArrives(t *testing.T) {
	t.Parallel()
	for _, cause := range []waitingCause{unreadAnswer(), stoppedDispatch(), undecidedItem()} {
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
				item := dispatchItem(subject, "ran-out-session")
				seq := rig.publish(t, item, subject)
				rig.awaitHeld(t, 1)
				rig.runOut(t, seq)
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
				cfg, ctx := *rig.deps.delivery, testwait.Context(t)
				lane := keptLane{role: role, keepFor: kind.keep.For}
				item := dispatchItem(contracts.RoleTopicPrefix+role, "ran-out-role")
				ack, err := cfg.keepPublish(ctx, lane.subject(), item, bus.KeptAttemptMsgID(item.DedupeKey, role, kind.attempt), kind.keep)
				if err != nil {
					t.Fatal(err)
				}
				if err := drainKeptRole(ctx, cfg, role, cfg.now); err != nil {
					t.Fatal(err)
				}
				moved := 0
				if cause.ofOneItem {
					moved = 1
				}
				rig.requireHeld(t, moved, "at the start of the window")
				rig.ahead.Store(int64(roleKeepWindow - waitingRoleMargin + time.Minute))
				if err := drainKeptRole(ctx, cfg, role, cfg.now); err != nil {
					t.Fatal(err)
				}
				rig.requireHeld(t, 1, "at the end of the window")
				cursor, err := rig.harness.client.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
				if err != nil || cursor.Cursor.Kept != ack.Sequence || cursor.Cursor.Claiming != 0 {
					t.Fatalf("the lane's cursor is %+v (%v) after its one copy moved, want it past %d with no claim", cursor.Cursor, err, ack.Sequence)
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

// A copy that Dispatch cannot judge yet holds back no other copy of its role. Control: leave it on the lane until its window
// ends, as a copy for which every answer is missing.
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
		return bus.DispatchSessionAccessAnswer{Allowed: true}, nil
	})
	rig.serveDispatch(t)
	cfg, ctx := *rig.deps.delivery, testwait.Context(t)
	first, next := dispatchItem(contracts.RoleTopicPrefix+role, undecided), dispatchItem(contracts.RoleTopicPrefix+role, "undecided-next")
	for _, item := range []contracts.Envelope{first, next} {
		if _, err := keepRoleMessage(cfg, role, item, bus.Keep{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := drainKeptRole(ctx, cfg, role, cfg.now); err != nil {
		t.Fatal(err)
	}
	if frame := receiveFrames(t, receiver, 1)[0]; frame.item.EventID != next.EventID {
		t.Fatalf("the holder received %s, want the copy behind the undecided one, %s", frame.item.EventID, next.EventID)
	}
	rig.requireHeld(t, 1, "after the walk")
	decided.Store(true)
	rig.handOut(t)
	if frame := receiveFrames(t, receiver, 1)[0]; frame.item.EventID != first.EventID {
		t.Fatalf("the holder received %s, want the copy that waited, %s", frame.item.EventID, first.EventID)
	}
}

// Dispatch has no copy of a message from a session to a role. Its role has no holder, and nobody can claim it while the answer
// that a claim needs is missing.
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

// A role that moves while its message waits is judged for the session that holds it then.
func TestACopyThatWaitedGoesToTheRolesPresentHolder(t *testing.T) {
	t.Parallel()
	const role = "waiting-moved"
	cause := unreadAnswer()
	rig := newWaitingRig(t, true)
	before, former := rig.register(t, privIntruder)
	after, present := rig.register(t, privOwner)
	requireStatus(t, rig.claimAs(t, before, privIntruder, role), http.StatusOK, "the first claim of the role")
	awaitKeptHandoversIdle(t, rig.deps.delivery, role)
	cause.begin(t, rig)
	cfg, ctx := *rig.deps.delivery, testwait.Context(t)
	item := dispatchItem(contracts.RoleTopicPrefix+role, "moved-role")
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

// Controls: take a refusal, or an error that Dispatch answers about the item, for a missing answer. The store then holds it.
func TestAnItemThatIsJudgedNeverWaitsPastItsAge(t *testing.T) {
	t.Parallel()
	refuses := func(contracts.Envelope) (bus.DispatchSessionAccessAnswer, error) {
		return bus.DispatchSessionAccessAnswer{}, nil
	}
	fails := func(contracts.Envelope) (bus.DispatchSessionAccessAnswer, error) {
		return bus.DispatchSessionAccessAnswer{}, errors.New("the item cannot be read")
	}
	for name, judges := range map[string]func(contracts.Envelope) (bus.DispatchSessionAccessAnswer, error){"refused": refuses, "answered with an error": fails} {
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
				return bus.DispatchSessionAccessAnswer{Allowed: true}, nil
			})
			rig.serveDispatch(t)
			rig.ahead.Store(int64(waitingSessionAge))
			own := contracts.LegacyAgentSubject(privIntruder)
			rig.publish(t, dispatchItem(own, ending), own)
			next := dispatchItem(own, "judged-next")
			rig.publish(t, next, own)
			receiver.noneBefore(t, next)
			testwait.Eventually(t, "the item to be judged again and again", func() bool { return rig.judged.Load() > 6 })
			rig.requireHeld(t, 0, "after an answer about the session's item")

			cfg, ctx := *rig.deps.delivery, testwait.Context(t)
			rig.ahead.Store(0)
			if _, err := keepRoleMessage(cfg, role, dispatchItem(contracts.RoleTopicPrefix+role, ending), bus.Keep{}); err != nil {
				t.Fatal(err)
			}
			later := dispatchItem(contracts.RoleTopicPrefix+role, "judged-later")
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

// keepSince starts the window of a copy at now, since the stream's own clock does not follow a test's.
func keepSince(publish keptRolePublish, now func() time.Time) keptRolePublish {
	return func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
		keep.Since = now()
		return publish(ctx, subject, item, msgID, keep)
	}
}

// An item that waited and is refused once it can be judged reaches nobody. One of a followed topic ends there and then, and one
// on the session's own subject waits as any refused item does, for one more age of the stream, and does not move again.
func TestAnItemThatWaitedAndIsRefusedReachesNobody(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject string
		ends          int64
	}{
		{"an event of a followed topic", infraEvent, 1},
		{"an item on the session's own subject", contracts.LegacyAgentSubject(privIntruder), 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cause := stoppedDispatch()
			rig := newWaitingRig(t, true)
			_, receiver := rig.register(t, privIntruder)
			cause.begin(t, rig)
			rig.ahead.Store(int64(waitingSessionAge))
			rig.runOut(t, rig.publishHeld(t, dispatchItem(row.subject, "waited-refused"), row.subject))
			rig.judge(func(contracts.Envelope) (bus.DispatchSessionAccessAnswer, error) { return bus.DispatchSessionAccessAnswer{}, nil })
			cause.end(t, rig)
			// The hand-out itself asks once, to learn that somebody answers.
			before := rig.judged.Load()
			rig.handOut(t)
			testwait.Eventually(t, "the relay to judge the item that went back", func() bool { return rig.judged.Load() > before+1 })
			marker, _ := rig.storeEvent(t, infraEvent)
			receiver.noneBefore(t, marker)
			rig.requireHeld(t, 0, "after the refusal")
			testwait.Eventually(t, "the refused event to end", func() bool { return rig.withheld(t, withheldRecipientRefused) == row.ends })
		})
	}
}

func (rig *waitingRig) publishHeld(t *testing.T, item contracts.Envelope, subject string) uint64 {
	t.Helper()
	seq := rig.publish(t, item, subject)
	rig.awaitHeld(t, 1)
	return seq
}

// A listener that cannot store what waits neither moves nor ends it, so another one still can. That holds for one whose hub has
// no store, and for one that never stores: a host's, and the one beside Dispatch, whose grant refuses it the store. It walks the
// lane first, and the other one's walk comes right after. Control: let it keep its claim on the copy, and the second walk leaves
// the lane alone until the copy has run out.
func TestAListenerThatCannotStoreWhatWaitsEndsNoneOfIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		keeps func(rig *waitingRig) *waitingItems
	}{
		{"the hub has no store", func(rig *waitingRig) *waitingItems { return rig.deps.delivery.waiting }},
		{"the listener keeps nothing", func(rig *waitingRig) *waitingItems { return newWaitingItems(metrics.New(), rig.harness.config.logger) }},
		{"the listener's grant refuses the store", func(rig *waitingRig) *waitingItems {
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
			cause := unreadAnswer()
			cause.begin(t, rig)
			cfg, ctx := *rig.deps.delivery, testwait.Context(t)
			cfg.waiting, cfg.roleKeepDrains = row.keeps(rig), newRoleKeepGuards()
			item := dispatchItem(contracts.RoleTopicPrefix+role, "unstored-role")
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
			if err != nil || cursor.Cursor.Kept >= kept.sequence || cursor.Cursor.Claiming != 0 {
				t.Fatalf("the lane's cursor is %+v (%v), want the copy left on it with no claim", cursor.Cursor, err)
			}
			if notices := storedForwards(t, rig.harness.client, bus.KeptExpiredSubject(role)); notices != 0 {
				t.Fatalf("Dispatch was told %d times that the copy ended, want never", notices)
			}

			createWaitingItems(t, rig.harness.client.JS())
			rig.deps.delivery.waiting.resumes.Store(0)
			sweep(*rig.deps.delivery)
			rig.requireHeld(t, 1, "once a listener that can store it walks the lane")
			cause.end(t, rig)
			rig.handOut(t)
			if frame := receiveFrames(t, receiver, 1)[0]; frame.item.EventID != item.EventID {
				t.Fatalf("the holder received %s, want %s", frame.item.EventID, item.EventID)
			}
		})
	}
}

// A frame is acknowledged only once it is stored. Control: acknowledge it first, and it is gone when the store appears.
func TestAFrameStaysWithItsConsumerUntilItIsStored(t *testing.T) {
	t.Parallel()
	cause := unreadAnswer()
	rig := newWaitingRig(t, false)
	_, receiver := rig.register(t, privIntruder)
	cause.begin(t, rig)
	rig.ahead.Store(int64(waitingSessionAge))
	own := contracts.LegacyAgentSubject(privIntruder)
	item := dispatchItem(own, "stays-unstored")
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
		item := dispatchItem(own, fmt.Sprintf("handed-out-at-once-%d", index))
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

// Items that cannot go out do not hold up the item behind them, although one pass gives up before it reaches that one.
func TestItemsThatCannotGoOutHoldUpNoOther(t *testing.T) {
	t.Parallel()
	rig := newWaitingRig(t, true)
	_, receiver := rig.register(t, privIntruder)
	rig.serveDispatch(t)
	own, items, ctx := contracts.LegacyAgentSubject(privIntruder), bus.NewWaitingItems(rig.harness.client), testwait.Context(t)
	for index := range waitingHandOutMisses {
		if err := items.Hold(ctx, fmt.Sprintf("a-key-of-no-item-%d", index), natsgo.Header{waitsForHeader: {waitsForSession + privIntruder}}, []byte("{}")); err != nil {
			t.Fatal(err)
		}
	}
	item := dispatchItem(own, "behind-the-others")
	waits := waitingItem{receiver: waitsForSession + privIntruder, subject: own, seq: 1, at: time.Now(), data: marshalListenerEnvelope(t, item)}
	if err := items.Hold(ctx, waits.key(), waits.heldHeader(), waits.data); err != nil {
		t.Fatal(err)
	}
	handOut := rig.startedListener(t)
	handOut.pass(testwait.Context(t))
	rig.requireHeld(t, waitingHandOutMisses+1, "after a pass that met only items it cannot hand out")
	handOut.pass(testwait.Context(t))
	if frame := receiveFrames(t, receiver, 1)[0]; frame.item.EventID != item.EventID {
		t.Fatalf("the session received %s, want %s", frame.item.EventID, item.EventID)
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
	item := dispatchItem(own, "edge-own")
	stored, others := rig.publish(t, item, own), rig.publish(t, dispatchItem(foreign, "edge-foreign"), foreign)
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
}

func TestAHostsListenerSaysOnceThatItemsEnd(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	fake := clocktest.New(time.Now())
	answer := listenerPrivacyAnswer(t, client, bus.PrivacyAnswerOpen)
	logs := &cmdtest.LockedBuffer{}
	done := warnThatItemsEnd(t.Context(), fake, answer, logging.NewWithWriter("test", logs))
	const line = "can keep no item that waits for a missing answer"
	fake.AwaitArmed(t, "the warning's first look", 1)
	fake.Advance(privacyAnswerRefresh)
	fake.AwaitArmed(t, "the warning's second look", 1)
	if strings.Contains(logs.String(), line) {
		t.Fatalf("the listener warned while everything is public:\n%s", logs.String())
	}
	storePrivacyAnswer(t, client, bus.PrivacyAnswerRestricted)
	answer.refresh(t.Context())
	fake.Advance(privacyAnswerRefresh)
	testwait.Receive(t, "the warning's loop to end", done)
	if got := strings.Count(logs.String(), line); got != 1 {
		t.Fatalf("the listener warned %d times, want once:\n%s", got, logs.String())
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
		if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" || refusal.Code != row.code ||
			refusal.Undecided != row.undecided || !strings.HasPrefix(refusal.Error, busUnansweredPrefix) {
			t.Errorf("%s: answered %d %s (Retry-After %q), want a 503 with the code %q and undecided %v", row.name, recorder.Code, recorder.Body.String(), recorder.Header().Get("Retry-After"), row.code, row.undecided)
		}
	}
}
