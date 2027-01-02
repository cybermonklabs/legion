package main

import (
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
)

func TestARolePublishRepeatedUnderOneIdempotencyKeyAnswersTheStoredCopy(t *testing.T) {
	t.Parallel()
	rig := newSenderLimitRig(t)
	rig.limit(600, 20)

	forwards := rig.interceptForwards(func(_ int, forward func() (func() (bus.StoredAck, error), error)) (func() (bus.StoredAck, error), error) {
		return forward()
	})

	for _, row := range []struct {
		name    string
		key     string
		forward bool
	}{
		{"case: a repeat forwarded again answers the stored forward with duplicate, and other words under the key learn the key is taken", uuid.NewString(), true},
		{"case: a repeat the route's confirm record answers gives the stored forward with duplicate, forwarding nothing, and other words under the key learn the key is taken", uuid.NewString(), false},
		{"case: a repeat under a key of another form, forwarded again, answers the stored forward with duplicate, and other words under the key learn the key is taken", "retry-1", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			role := "role-repeat-" + id.New()
			holder := "ses_role_repeat_holder_" + id.New()
			sender := "ses_role_repeat_sender_" + id.New()
			claimRoleFor(t, rig.deps.registry, rig.deps.sessions, holder, role, nil)
			first := held(t, rig.publishFrom(t, sender, contracts.RoleTopicPrefix+role, map[string]any{"idempotency_key": row.key}))
			first.requireHeld(t, "the first role publish", heldForward(t, rig.harness.client, holder), false)
			first.requireNamed(t, "the first role publish", sender)
			if row.forward {
				rig.deps.confirmed.Clear(bus.MsgIDKey(contracts.Envelope{DedupeKey: bus.PublishDedupePrefix + row.key}), holder)
			}
			before := *forwards
			repeat := held(t, rig.publishFrom(t, sender, contracts.RoleTopicPrefix+role, map[string]any{"idempotency_key": row.key}))
			repeat.requireHeld(t, "the repeated role publish", heldForward(t, rig.harness.client, holder), true)
			if repeat.Holder != holder {
				t.Fatalf("the repeated role publish named holder %q, want %s; body %s", repeat.Holder, holder, repeat.raw)
			}
			made := *forwards - before
			if row.forward {
				if made != 1 {
					t.Fatalf("the repeat made %d forwards, want the one the stream answered a duplicate", made)
				}
				repeat.requireNamed(t, "the repeat forwarded again, which the stream confirmed", sender)
			} else {
				if made != 0 {
					t.Fatalf("the repeat the confirm record answers made %d forwards, want none", made)
				}
				repeat.requireUnnamed(t, "the repeat the confirm record answers")
			}
			other := held(t, rig.publishFromReading(t, sender, contracts.RoleTopicPrefix+role,
				map[string]any{"idempotency_key": row.key, "message": "the repeat's own body"}))
			other.requireKeyTaken(t, "the role publish with other words under the key", http.StatusOK, heldForward(t, rig.harness.client, holder), countedMessage)
		})
	}

	t.Run("case: a send whose own first forward stored the copy, its acknowledgement lost, answers that copy with no duplicate", func(t *testing.T) {
		own := newSenderLimitRig(t)
		role := "role-own-forward-" + id.New()
		holder := "ses_role_own_forward_holder_" + id.New()
		claimRoleFor(t, own.deps.registry, own.deps.sessions, holder, role, nil)
		made := own.loseFirstForwardAck(func() {})
		answer := held(t, own.publishFrom(t, "ses_role_own_forward_sender", contracts.RoleTopicPrefix+role, map[string]any{"idempotency_key": uuid.NewString()}))
		if *made != 2 {
			t.Fatalf("the send made %d forwards, want 2: the first stored with its acknowledgement lost, the second a duplicate of it", *made)
		}
		answer.requireHeld(t, "a role send whose own first forward stored the copy", heldForward(t, own.harness.client, holder), false)
	})

	t.Run("case: a repeat asking for another reply answers the stored forward's expects_reply", func(t *testing.T) {
		role := "role-repeat-expects-" + id.New()
		holder := "ses_role_repeat_expects_" + id.New()
		sender := "ses_role_repeat_expects_sender_" + id.New()
		claimRoleFor(t, rig.deps.registry, rig.deps.sessions, holder, role, nil)
		key := uuid.NewString()
		if got := expectsReplyOf(t, "the first role publish", rig.publishFrom(t, sender, contracts.RoleTopicPrefix+role, map[string]any{"idempotency_key": key, "expects_reply": "none"})); got != `"none"` {
			t.Fatalf("the first role publish answered expects_reply %s, want the request's own \"none\"", got)
		}
		repeat := rig.publishFrom(t, sender, contracts.RoleTopicPrefix+role, map[string]any{"idempotency_key": key, "expects_reply": "required"})
		if got := expectsReplyOf(t, "the repeat asking for a required reply", repeat); !repeat.Duplicate || got != "false" {
			t.Fatalf("the role repeat asking for a required reply answered expects_reply %s and duplicate %t, want the stored forward's false and duplicate", got, repeat.Duplicate)
		}
	})

	t.Run("case: a repeat whose forward is refused while the first is in process is tried again and answers the stored forward with duplicate, and other words under the key learn the key is taken", func(t *testing.T) {
		role := "role-repeat-in-process-" + id.New()
		holder := "ses_role_repeat_in_process_" + id.New()
		sender := "ses_role_repeat_in_process_sender_" + id.New()
		claimRoleFor(t, rig.deps.registry, rig.deps.sessions, holder, role, nil)
		key := uuid.NewString()
		first := held(t, rig.publishFrom(t, sender, contracts.RoleTopicPrefix+role, map[string]any{"idempotency_key": key}))
		first.requireHeld(t, "the first role publish", heldForward(t, rig.harness.client, holder), false)
		rig.deps.confirmed.Clear(bus.MsgIDKey(contracts.Envelope{DedupeKey: bus.PublishDedupePrefix + key}), holder)
		saved := rig.deps.delivery
		t.Cleanup(func() { rig.deps.delivery = saved })
		inProcess := fmt.Errorf("%w: %w", bus.ErrForwardNotStored,
			&natsgo.APIError{Code: 409, ErrorCode: 10158, Description: "duplicate message id is in process"})
		made := rig.interceptForwards(func(n int, forward func() (func() (bus.StoredAck, error), error)) (func() (bus.StoredAck, error), error) {
			if n == 1 {
				return func() (bus.StoredAck, error) { return bus.StoredAck{}, inProcess }, nil
			}
			return forward()
		})
		repeat := held(t, rig.publishFrom(t, sender, contracts.RoleTopicPrefix+role, map[string]any{"idempotency_key": key}))
		repeat.requireHeld(t, "the repeat whose first forward was refused in process", heldForward(t, rig.harness.client, holder), true)
		if *made != 2 {
			t.Fatalf("the repeat made %d forwards, want 2: the one refused in process and the one the stream answered a duplicate", *made)
		}
		other := held(t, rig.publishFromReading(t, sender, contracts.RoleTopicPrefix+role,
			map[string]any{"idempotency_key": key, "message": "the repeat's own body"}))
		other.requireKeyTaken(t, "the role publish with other words under the key", http.StatusOK, heldForward(t, rig.harness.client, holder), countedMessage)
	})

	keptRole := func(t *testing.T) (first, repeat, other heldAnswer, kept contracts.Envelope) {
		t.Helper()
		role := "role-repeat-unclaimed-" + id.New()
		sender := "ses_role_repeat_unclaimed_sender_" + id.New()
		key := map[string]any{"idempotency_key": uuid.NewString()}
		first = held(t, rig.publishFrom(t, sender, contracts.RoleTopicPrefix+role, key))
		repeat = held(t, rig.publishFrom(t, sender, contracts.RoleTopicPrefix+role, key))
		other = held(t, rig.publishFromReading(t, sender, contracts.RoleTopicPrefix+role,
			map[string]any{"idempotency_key": key["idempotency_key"], "message": "the repeat's own body"}))
		return first, repeat, other, heldCopy(t, rig.harness.client, bus.KeptRoleSubject(role))
	}
	requireKept := func(t *testing.T, what string, answer heldAnswer, kept contracts.Envelope, duplicate bool) {
		t.Helper()
		answer.requireStatus(t, what, http.StatusAccepted)
		if !reflect.DeepEqual(answer.envelope, kept) {
			t.Fatalf("%s answered %+v, want the kept copy field for field: %+v", what, answer.envelope, kept)
		}
		if !answer.Kept || answer.Duplicate != duplicate {
			t.Fatalf("%s answered %s, want kept: true and duplicate %t", what, answer.raw, duplicate)
		}
	}

	t.Run("control: a publish and its repeat to a role nobody claims answer 202 with the kept copy", func(t *testing.T) {
		first, repeat, _, kept := keptRole(t)
		requireKept(t, "the first publish to the unclaimed role", first, kept, false)
		repeat.requireStatus(t, "the repeated publish to the unclaimed role", http.StatusAccepted)
		if repeat.envelope.EventID != kept.EventID || repeat.envelope.PayloadSummary != kept.PayloadSummary {
			t.Fatalf("the repeated publish to the unclaimed role answered %s, want the kept copy %+v", repeat.raw, kept)
		}
	})

	t.Run("case: a repeat to a role nobody claims answers 202 with the kept copy and duplicate, and other words under the key learn the key is taken", func(t *testing.T) {
		_, repeat, other, kept := keptRole(t)
		requireKept(t, "the repeated publish to the unclaimed role", repeat, kept, true)
		other.requireKeyTaken(t, "the publish with other words to the unclaimed role", http.StatusAccepted, kept, countedMessage)
	})
}

func TestARoleRepeatFromTheSenderThatTookTheRoleAnswersTheStoredForward(t *testing.T) {
	t.Parallel()
	rig := newSenderLimitRig(t)

	t.Run("control: a holder's first publish to its own role answers its own envelope with no duplicate", func(t *testing.T) {
		role := "role-echo-first-" + id.New()
		holder := "ses_role_echo_first_" + id.New()
		claimRoleFor(t, rig.deps.registry, rig.deps.sessions, holder, role, nil)
		echo := held(t, rig.publishFrom(t, holder, contracts.RoleTopicPrefix+role, map[string]any{"idempotency_key": uuid.NewString()}))
		echo.requireStatus(t, "the holder's publish to its own role", http.StatusOK)
		if echo.Duplicate || echo.envelope.SourceSession != holder || echo.Holder != holder || echo.line["event_id"] != echo.envelope.EventID {
			t.Fatalf("the holder's publish to its own role answered %s, want its own envelope, holder %s, no duplicate", echo.raw, holder)
		}
	})

	t.Run("case: the sender's repeat after it took the role answers the stored forward with duplicate, and other words under the key learn the key is taken", func(t *testing.T) {
		role := "role-echo-repeat-" + id.New()
		bob := "ses_role_echo_bob_" + id.New()
		alice := "ses_role_echo_alice_" + id.New()
		claimRoleFor(t, rig.deps.registry, rig.deps.sessions, bob, role, nil)
		key := uuid.NewString()
		first := held(t, rig.publishFrom(t, alice, contracts.RoleTopicPrefix+role, map[string]any{"idempotency_key": key}))
		stored := heldForward(t, rig.harness.client, bob)
		first.requireHeld(t, "Alice's publish to Bob's role", stored, false)
		claimRoleFor(t, rig.deps.registry, rig.deps.sessions, alice, role, nil)
		repeat := held(t, rig.publishFrom(t, alice, contracts.RoleTopicPrefix+role, map[string]any{"idempotency_key": key}))
		withoutEpoch := stored
		withoutEpoch.HolderEpoch = nil
		repeat.requireHeld(t, "Alice's repeat after she took the role", withoutEpoch, true)
		if repeat.Holder != alice {
			t.Fatalf("Alice's repeat after she took the role named holder %q, want %s; body %s", repeat.Holder, alice, repeat.raw)
		}
		other := held(t, rig.publishFromReading(t, alice, contracts.RoleTopicPrefix+role,
			map[string]any{"idempotency_key": key, "message": "the repeat's own body"}))
		other.requireKeyTaken(t, "Alice's other words under the key after she took the role", http.StatusOK, stored, countedMessage)
		heldForward(t, rig.harness.client, bob)
	})

	t.Run("case: the sender's repeat to a role it took answers that role's forward, not another role's under the same key", func(t *testing.T) {
		roleA, roleB := "role-echo-cross-a-"+id.New(), "role-echo-cross-b-"+id.New()
		bob, carol := "ses_role_echo_cross_bob_"+id.New(), "ses_role_echo_cross_carol_"+id.New()
		alice := "ses_role_echo_cross_alice_" + id.New()
		claimRoleFor(t, rig.deps.registry, rig.deps.sessions, bob, roleA, nil)
		claimRoleFor(t, rig.deps.registry, rig.deps.sessions, carol, roleB, nil)
		key := uuid.NewString()
		held(t, rig.publishFrom(t, alice, contracts.RoleTopicPrefix+roleA, map[string]any{"idempotency_key": key})).
			requireHeld(t, "Alice's publish to role A", heldForward(t, rig.harness.client, bob), false)
		held(t, rig.publishFrom(t, alice, contracts.RoleTopicPrefix+roleB, map[string]any{"idempotency_key": key, "message": "role B's different message"})).
			requireHeld(t, "Alice's publish to role B under the same key", heldForward(t, rig.harness.client, carol), false)
		claimRoleFor(t, rig.deps.registry, rig.deps.sessions, alice, roleA, nil)
		repeat := held(t, rig.publishFrom(t, alice, contracts.RoleTopicPrefix+roleA, map[string]any{"idempotency_key": key}))
		withoutEpoch := heldForward(t, rig.harness.client, bob)
		withoutEpoch.HolderEpoch = nil
		repeat.requireHeld(t, "Alice's repeat to role A after she took it", withoutEpoch, true)
	})

	for _, row := range []struct {
		name           string
		other, forward bool
	}{
		{"case: another sender's repeat the record answered, repeated after it took the role, learns only that the key is taken", true, false},
		{"case: the sender's request to a second role the record answered, repeated after it took that role, learns only that the key is taken", false, false},
		{"case: another sender's repeat forwarded again, not answered from the record, repeated after it took the role, learns only that the key is taken", true, true},
		{"case: the sender's request to a second role forwarded again, not answered from the record, repeated after it took that role, learns only that the key is taken", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			roleA, roleB := "role-echo-recorded-a-"+id.New(), "role-echo-recorded-b-"+id.New()
			bob := "ses_role_echo_recorded_bob_" + id.New()
			alice := "ses_role_echo_recorded_alice_" + id.New()
			claimRoleFor(t, rig.deps.registry, rig.deps.sessions, bob, roleA, nil)
			claimRoleFor(t, rig.deps.registry, rig.deps.sessions, bob, roleB, nil)
			key := uuid.NewString()
			words := "alice's own words " + id.New()
			held(t, rig.publishFrom(t, alice, contracts.RoleTopicPrefix+roleA, map[string]any{"idempotency_key": key, "message": words})).
				requireHeld(t, "Alice's publish to role A", heldForward(t, rig.harness.client, bob), false)
			stored := heldForward(t, rig.harness.client, bob)
			if stored.HolderEpoch == nil {
				t.Fatalf("UNKNOWN: the forward stored for %s carries no holder_epoch, so an answer without one tests nothing", bob)
			}
			second, role, who := alice, roleB, "Alice's request to role B"
			if row.other {
				second, role, who = "ses_role_echo_recorded_mallory_"+id.New(), roleA, "Mallory's request to role A"
			}
			answers := func(what string, answer heldAnswer) {
				t.Helper()
				answer.requireKeyTaken(t, what, http.StatusOK, stored, words)
			}
			if row.forward {
				rig.deps.confirmed.Clear(bus.MsgIDKey(contracts.Envelope{DedupeKey: bus.PublishDedupePrefix + key}), bob)
			}
			answers(who, held(t, rig.publishFromReading(t, second, contracts.RoleTopicPrefix+role,
				map[string]any{"idempotency_key": key, "message": "the second request's own body"})))
			claimRoleFor(t, rig.deps.registry, rig.deps.sessions, second, role, nil)
			answers(who+", repeated after it took the role", held(t, rig.publishFromReading(t, second, contracts.RoleTopicPrefix+role,
				map[string]any{"idempotency_key": key, "message": "the repeat's own body"})))
			heldForward(t, rig.harness.client, bob)
		})
	}
}
