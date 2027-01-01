package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestASendRepeatedUnderOneIdempotencyKeyAnswersTheStoredCopy(t *testing.T) {
	t.Parallel()
	rig := newSenderLimitRig(t)
	rig.limit(4, 2)

	t.Run("control: the first send answers the copy the stream stored, with no duplicate, and costs one", func(t *testing.T) {
		const sender, target = "ses_repeat_first_send", "ses_repeat_first_send_target"
		rig.live(t, target, nil)
		first := held(t, rig.sendFrom(t, sender, target, map[string]any{"idempotency_key": uuid.NewString()}))
		first.requireHeld(t, "the first send", heldCopy(t, rig.harness.client, contracts.LegacyAgentSubject(target)), false)
		first.requireNamed(t, "the first send", sender)
	})

	t.Run("case: a repeat answers 200 with the stored copy and duplicate, and costs nothing", func(t *testing.T) {
		const sender, target = "ses_repeat_send", "ses_repeat_send_target"
		rig.live(t, target, nil)
		key := map[string]any{"idempotency_key": uuid.NewString()}
		first := held(t, rig.sendFrom(t, sender, target, key))
		repeat := held(t, rig.sendFrom(t, sender, target, map[string]any{"idempotency_key": key["idempotency_key"], "message": "the repeat's own body"}))
		kept := heldCopy(t, rig.harness.client, contracts.LegacyAgentSubject(target))
		first.requireHeld(t, "the first send", kept, false)
		repeat.requireHeld(t, "the repeated send", kept, true)
		repeat.requireUnnamed(t, "the repeated send")
		rig.requireCount(t, sender, true)
	})

	t.Run("case: a repeat under a key of the caller's own form answers 200 with the stored copy and duplicate, and costs nothing", func(t *testing.T) {
		const sender, target = "ses_repeat_own_key_send", "ses_repeat_own_key_send_target"
		rig.live(t, target, nil)
		key := map[string]any{"idempotency_key": "the-caller's-own-key-" + id.New()}
		first := held(t, rig.sendFrom(t, sender, target, key))
		repeat := held(t, rig.sendFrom(t, sender, target, map[string]any{"idempotency_key": key["idempotency_key"], "message": "the repeat's own body"}))
		kept := heldCopy(t, rig.harness.client, contracts.LegacyAgentSubject(target))
		first.requireHeld(t, "the first send", kept, false)
		repeat.requireHeld(t, "the repeated send", kept, true)
		repeat.requireUnnamed(t, "the repeated send")
		rig.requireCount(t, sender, true)
	})
}

func TestAPublishRepeatedUnderOneIdempotencyKeyAnswersTheStoredCopy(t *testing.T) {
	t.Parallel()
	rig := newSenderLimitRig(t)
	topic := func() string { return "notifications.team.repeat-answer-" + id.New() }

	t.Run("control: the first publish under a sender limit answers the copy the stream stored, with no duplicate, and costs one", func(t *testing.T) {
		rig.limit(4, 2)
		const sender = "ses_repeat_first_limited_publish"
		subject := topic()
		first := held(t, rig.publishFrom(t, sender, subject, map[string]any{"idempotency_key": uuid.NewString()}))
		first.requireHeld(t, "the first publish", heldCopy(t, rig.harness.client, subject), false)
		first.requireNamed(t, "the first publish", sender)
	})

	t.Run("case: a repeat with no sender limit answers 200 with the stored copy and duplicate", func(t *testing.T) {
		rig.deps.senderLimit = nil
		const sender = "ses_repeat_publish"
		subject := topic()
		key := map[string]any{"idempotency_key": uuid.NewString()}
		first := held(t, rig.publishFrom(t, sender, subject, key))
		repeat := held(t, rig.publishFrom(t, sender, subject, map[string]any{"idempotency_key": key["idempotency_key"], "message": "the repeat's own body"}))
		kept := heldCopy(t, rig.harness.client, subject)
		first.requireHeld(t, "the first publish", kept, false)
		repeat.requireHeld(t, "the repeated publish", kept, true)
	})

	t.Run("case: a repeat under a sender limit that counts the session answers 200 with the stored copy and duplicate, and costs nothing", func(t *testing.T) {
		rig.limit(4, 2)
		const sender = "ses_repeat_limited_publish"
		subject := topic()
		key := map[string]any{"idempotency_key": uuid.NewString()}
		first := held(t, rig.publishFrom(t, sender, subject, key))
		repeat := held(t, rig.publishFrom(t, sender, subject, map[string]any{"idempotency_key": key["idempotency_key"], "message": "the repeat's own body"}))
		kept := heldCopy(t, rig.harness.client, subject)
		first.requireHeld(t, "the first publish", kept, false)
		repeat.requireHeld(t, "the repeated publish", kept, true)
		repeat.requireUnnamed(t, "the repeated publish")
		rig.requireCount(t, sender, true)
	})

	t.Run("case: a repeat under a key of the caller's own form answers 200 with the stored copy and duplicate", func(t *testing.T) {
		rig.deps.senderLimit = nil
		const sender = "ses_repeat_own_key_publish"
		subject := topic()
		key := map[string]any{"idempotency_key": "the-caller's-own-key-" + id.New()}
		first := held(t, rig.publishFrom(t, sender, subject, key))
		repeat := held(t, rig.publishFrom(t, sender, subject, map[string]any{"idempotency_key": key["idempotency_key"], "message": "the repeat's own body"}))
		kept := heldCopy(t, rig.harness.client, subject)
		first.requireHeld(t, "the first publish", kept, false)
		repeat.requireHeld(t, "the repeated publish", kept, true)
	})

	storedTwice := func(t *testing.T, sender, subject string, fields map[string]any) {
		t.Helper()
		first := held(t, rig.publishFrom(t, sender, subject, fields))
		again := maps.Clone(fields)
		again["message"] = "the repeat's own body"
		repeat := held(t, rig.publishFrom(t, sender, subject, again))
		stored, err := readStored(testwait.Context(t), rig.harness.client, subject)
		if err != nil {
			t.Fatalf("read what the stream holds on %s: %v", subject, err)
		}
		if len(stored) != 2 {
			t.Fatalf("the stream holds %d copies on %s, want 2: an explicit dedupe_key's repeat is stored again", len(stored), subject)
		}
		for _, answer := range []heldAnswer{first, repeat} {
			answer.requireStatus(t, "a publish under an explicit dedupe_key", http.StatusOK)
			if answer.Duplicate {
				t.Fatalf("a publish under an explicit dedupe_key answered duplicate; body %s", answer.raw)
			}
		}
		if first.envelope.EventID == repeat.envelope.EventID {
			t.Fatalf("the repeat answered the first publish's event %s, want its own", first.envelope.EventID)
		}
	}
	t.Run("control: a repeat under an explicit dedupe_key of the caller's own form is stored again, with no duplicate", func(t *testing.T) {
		rig.deps.senderLimit = nil
		storedTwice(t, "ses_repeat_explicit_key_publish", topic(), map[string]any{"dedupe_key": "legion-outbox:" + id.New()})
	})

	t.Run("control: a state message published again under its outbox row's dedupe_key is stored again, with no duplicate", func(t *testing.T) {
		rig.deps.senderLimit = nil
		subject := "notifications.legion.repeat" + strings.ToLower(id.New()[:8]) + ".state"
		storedTwice(t, "ses_repeat_state_publish", subject, map[string]any{"dedupe_key": "legion-outbox:" + id.New(), "payload": `{"events":[]}`, "keep": false, "handoff": false})
	})
}

func TestARepeatWhoseStoredCopyCannotBeReadAnswers503(t *testing.T) {
	t.Parallel()
	denied := listenerGrantConfig("$JS.API.STREAM.MSG.GET." + bus.Stream)
	server, uri := testnats.StartConfig(t, denied, []string{"-js"}, false)
	uri = asListenerUser(t, uri)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener's user: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	rig := newSenderLimitRigOn(t, client, uri)

	const sender, target = "ses_unread_sender", "ses_unread_target"
	rig.live(t, target, nil)
	team := "notifications.team.unread-repeat-" + id.New()
	routes := []struct {
		name    string
		subject string
		send    func(t *testing.T, key map[string]any) heldAnswer
	}{
		{"send", contracts.LegacyAgentSubject(target), func(t *testing.T, key map[string]any) heldAnswer {
			return held(t, rig.sendFrom(t, sender, target, key))
		}},
		{"topic publish", team, func(t *testing.T, key map[string]any) heldAnswer {
			return held(t, rig.publishFrom(t, sender, team, key))
		}},
	}
	keys := make([]map[string]any, len(routes))
	firsts := make([]heldAnswer, len(routes))

	t.Run("control: the first send and the first publish, which read no copy back, answer 200 with no duplicate", func(t *testing.T) {
		for i, route := range routes {
			keys[i] = map[string]any{"idempotency_key": uuid.NewString()}
			firsts[i] = route.send(t, keys[i])
			firsts[i].requireStatus(t, "the first "+route.name, http.StatusOK)
			if firsts[i].Duplicate || firsts[i].envelope.EventID == "" {
				t.Fatalf("the first %s answered %s, want its envelope with no duplicate", route.name, firsts[i].raw)
			}
			if stored := rig.storedOn(t, route.subject); stored != 1 {
				t.Fatalf("the stream holds %d messages on %s after the first %s, want 1", stored, route.subject, route.name)
			}
		}
	})

	t.Run("case: a repeat answers 503 with Retry-After 1 and no envelope while the read is denied, and the stored copy once it is granted", func(t *testing.T) {
		for i, route := range routes {
			if keys[i] == nil {
				t.Fatalf("the first %s was not sent", route.name)
			}
			repeat := route.send(t, keys[i])
			repeat.requireStatus(t, "the "+route.name+" repeated while the read is denied", http.StatusServiceUnavailable)
			if repeat.retryAfter != "1" {
				t.Fatalf("the %s repeated while the read is denied answered Retry-After %q, want 1", route.name, repeat.retryAfter)
			}
			if repeat.envelope.EventID != "" || repeat.Duplicate {
				t.Fatalf("the %s repeated while the read is denied answered an envelope: %s", route.name, repeat.raw)
			}
			if repeat.Error == "" {
				t.Fatalf("the %s repeated while the read is denied answered no error: %s", route.name, repeat.raw)
			}
			for _, private := range []string{route.subject, "$JS.API.STREAM.MSG.GET", "Permissions Violation", firsts[i].envelope.DedupeKey} {
				if private != "" && strings.Contains(repeat.Error, private) {
					t.Errorf("the %s repeated while the read is denied exposes %q: %s", route.name, private, repeat.raw)
				}
			}
			repeat.requireOutcome(t, "the "+route.name+" repeated while the read is denied", "stored_copy_unreadable")
			if stored := rig.storedOn(t, route.subject); stored != 1 {
				t.Fatalf("the stream holds %d messages on %s after the denied repeat, want the first %s's one", stored, route.subject, route.name)
			}
		}
		if err := server.Reload(t, listenerGrantConfig()); err != nil {
			t.Fatalf("grant the read: %v", err)
		}
		for i, route := range routes {
			kept := heldCopy(t, client, route.subject)
			if kept.EventID != firsts[i].envelope.EventID {
				t.Fatalf("the stream holds event %s on %s, want the first %s's %s", kept.EventID, route.subject, route.name, firsts[i].envelope.EventID)
			}
			route.send(t, keys[i]).requireHeld(t, "the "+route.name+" repeated once the read is granted", kept, true)
		}
	})
}

func TestTheStoredCopyIsReadOnlyAtTheSequenceTheVerdictNamed(t *testing.T) {
	t.Parallel()
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	client := setupPublishTestClientOn(t, reads.URL())
	topic := "notifications.team.stored-copy-" + id.New()
	message := func(text string) contracts.Envelope {
		return contracts.MessageEnvelope(contracts.Message{SourceSession: "ses_stored_copy", Text: text}, topic, bus.PublishDedupePrefix+uuid.NewString())
	}
	ctx := testwait.Context(t)
	first, other := message("the first message"), message("another message")
	firstAck, err := client.PublishAckWithin(ctx, first)
	if err != nil {
		t.Fatalf("publish the first message: %v", err)
	}
	otherAck, err := client.PublishAckWithin(ctx, other)
	if err != nil {
		t.Fatalf("publish another message: %v", err)
	}

	held, _, err := storedCopy(ctx, client, topic, first, firstAck.Sequence)
	if err != nil || !reflect.DeepEqual(held, first) {
		t.Fatalf("the copy at the first message's sequence %d = %+v (%v), want the first message %+v", firstAck.Sequence, held, err, first)
	}
	refusedOn := func(what, subject string, item contracts.Envelope, from *bus.Client, seq uint64) {
		t.Helper()
		held, _, err := storedCopy(ctx, from, subject, item, seq)
		if !errors.Is(err, errStoredCopyUnread) || held.EventID != "" {
			t.Fatalf("the copy %s = %+v (%v), want a refusal wrapping errStoredCopyUnread and no envelope", what, held, err)
		}
	}
	refused := func(what string, from *bus.Client, seq uint64) {
		t.Helper()
		refusedOn(what, topic, first, from, seq)
	}
	reads.Fail(bustest.SequenceRead, "", -1)
	if _, _, err := storedCopy(ctx, client, topic, first, firstAck.Sequence); !errors.Is(err, errStoredCopyUnread) || !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the copy at a sequence the server cannot read, with a later message on its topic = %v, want errStoredCopyUnread and bus.ErrUnreadableSubject", err)
	}
	reads.Heal()
	refused("at sequence 0", nil, 0)
	refused("at another message's sequence", client, otherAck.Sequence)
	refused("past the topic's last message", client, otherAck.Sequence+1)
	if err := client.JS().DeleteMsg(bus.Stream, firstAck.Sequence); err != nil {
		t.Fatalf("delete the first message: %v", err)
	}
	refused("at the first message's sequence once the stream no longer holds it", client, firstAck.Sequence)

	sameKeyTopic := "notifications.team.stored-copy-same-key-" + id.New()
	sameKey := contracts.MessageEnvelope(contracts.Message{SourceSession: "ses_stored_copy", Text: "one key, two copies"}, sameKeyTopic, bus.PublishDedupePrefix+uuid.NewString())
	keptAck, err := client.PublishStoredAck(ctx, sameKeyTopic, sameKey, bus.KeyedMsgID(sameKey, sameKeyTopic))
	if err != nil {
		t.Fatalf("publish the copy under its message id: %v", err)
	}
	again := sameKey
	again.EventID = id.New()
	againAck, err := client.PublishStoredAck(ctx, sameKeyTopic, again, "")
	if err != nil {
		t.Fatalf("publish a second copy under the same dedupe key and no message id: %v", err)
	}
	if err := client.JS().DeleteMsg(bus.Stream, keptAck.Sequence); err != nil {
		t.Fatalf("delete the copy the message id named: %v", err)
	}
	refusedOn("at a deleted copy's sequence, the next copy carrying its dedupe key", sameKeyTopic, sameKey, client, keptAck.Sequence)
	refusedOn("at the sequence of a copy with its dedupe key on another topic", topic, sameKey, client, againAck.Sequence)

	const holder, key = "ses_stored_copy_holder", "3f2a9c1e-5b7d-4e8f-9a0b-1c2d3e4f5a6c"
	subject := contracts.LegacyAgentSubject(holder)
	send := contracts.AgentSendEnvelope(holder, key, contracts.Message{SourceSession: "ses_stored_copy", Text: "a repeat of the forward"})
	forward := contracts.MessageEnvelope(contracts.Message{SourceSession: "ses_stored_copy", Text: "a comment"}, contracts.RoleTopicPrefix+"stored-copy-role", send.DedupeKey)
	forwardAck, err := client.PublishStoredAck(ctx, subject, forward, bus.KeyedMsgID(forward, subject))
	if err != nil {
		t.Fatalf("store the forward on %s: %v", subject, err)
	}
	held, _, err = storedCopy(ctx, client, subject, send, forwardAck.Sequence)
	if err != nil || !reflect.DeepEqual(held, forward) {
		t.Fatalf("the forward stored on %s under the send's key = %+v (%v), want the forward %+v, its role topic kept", subject, held, err, forward)
	}
	reads.RequireNoSearch(t)
}

func TestAnAnswersExpectsReplyIsTheAnsweredEnvelopesInTheRequestsSpelling(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		requested string
		answered  contracts.ExpectsReply
		want      string
	}{
		{"nothing asked, nothing carried", "", contracts.ExpectsReplyUnset, ""},
		{"null asked, nothing carried", "null", contracts.ExpectsReplyUnset, ""},
		{"false asked and carried", "false", contracts.ExpectsReplyNone, "false"},
		{"the old word asked, no reply carried", `"none"`, contracts.ExpectsReplyNone, `"none"`},
		{"optional asked and carried", `"optional"`, contracts.ExpectsReplyOptional, `"optional"`},
		{"the old word asked, a required reply carried", `"none"`, contracts.ExpectsReplyRequired, `"required"`},
		{"nothing asked, no reply carried", "", contracts.ExpectsReplyNone, "false"},
		{"required asked, nothing carried", `"required"`, contracts.ExpectsReplyUnset, ""},
	} {
		var requested json.RawMessage
		if row.requested != "" {
			requested = json.RawMessage(row.requested)
		}
		if got := expectsReplyAnswer(requested, row.answered); !bytes.Equal(got, []byte(row.want)) {
			t.Errorf("%s: expects_reply %q, want %q", row.name, got, row.want)
		}
	}
}

func TestARepeatAnswersTheStoredCopysExpectsReply(t *testing.T) {
	t.Parallel()
	rig := newSenderLimitRig(t)
	const sender = "ses_repeat_expects_reply"
	topic := "notifications.team.repeat-expects-reply-" + id.New()
	key := uuid.NewString()
	if got := expectsReplyOf(t, "the first publish", rig.publishFrom(t, sender, topic, map[string]any{"idempotency_key": key, "expects_reply": "none"})); got != `"none"` {
		t.Fatalf("the first publish answered expects_reply %s, want the request's own \"none\"", got)
	}
	for _, row := range []struct {
		name      string
		requested any
		want      string
	}{
		{"a repeat in the same old word", "none", `"none"`},
		{"a repeat asking for a required reply", "required", "false"},
		{"a repeat saying nothing", nil, "false"},
	} {
		answer := rig.publishFrom(t, sender, topic, map[string]any{"idempotency_key": key, "expects_reply": row.requested})
		if !answer.Duplicate {
			t.Fatalf("%s answered %s, want duplicate", row.name, answer.raw)
		}
		if got := expectsReplyOf(t, row.name, answer); got != row.want {
			t.Fatalf("%s answered expects_reply %s, want the stored copy's %s", row.name, got, row.want)
		}
	}
}
