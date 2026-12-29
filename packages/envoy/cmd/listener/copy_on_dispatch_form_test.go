package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const formProject = "INFRA"

func roleFrameTo(holder string, item contracts.Envelope) contracts.Envelope {
	item.DedupeKey = contracts.RoleForwardDedupeKey(item, holder)
	return item
}

func storeOnForm(t *testing.T, client *bus.Client, holder string, item contracts.Envelope, msgID string) uint64 {
	t.Helper()
	ack, err := client.PublishStoredAck(testwait.Context(t), formSubject(t, formProject, holder), item, msgID)
	if err != nil || ack.Duplicate {
		t.Fatalf("store Dispatch's copy for %s: %+v, %v; want it stored", holder, ack, err)
	}
	return ack.Sequence
}

func (rig *crashRig) dispatchKeeps(role, message string) contracts.Envelope {
	rig.t.Helper()
	item := outboxCopy(role, crashSender, message)
	if err := rig.harness.client.PublishStoredAs(rig.ctx, bus.KeptRoleSubject(role), item, bus.KeptAttemptMsgID(item.DedupeKey, role, 1)); err != nil {
		rig.t.Fatalf("keep %q for role %s: %v", message, role, err)
	}
	return item
}

func (rig *crashRig) dispatchForwards(holder string, item contracts.Envelope) uint64 {
	rig.t.Helper()
	frame := roleFrameTo(holder, item)
	return storeOnForm(rig.t, rig.harness.client, holder, frame, bus.ForwardMsgID(frame.DedupeKey, contracts.LegacyAgentSubject(holder)))
}

func (rig *crashRig) withdrawn(role, holder string, frame contracts.Envelope, seq uint64) {
	rig.t.Helper()
	rig.storeOffsets.Store(seq, lateFrameAge)
	keep := bus.KeepOf(formSubject(rig.t, formProject, holder), nil)
	if withdrawn, err := withdrawLateForward(rig.ctx, rig.cfg(), role, holder, frame, seq, keep); err != nil || !withdrawn {
		rig.t.Fatalf("withdraw the late forward at %d: %t, %v; want it withdrawn", seq, withdrawn, err)
	}
}

func (rig *crashRig) requireSentAgainFromForm(holder, eventID string) {
	rig.t.Helper()
	agent, form := contracts.LegacyAgentSubject(holder), formSubject(rig.t, formProject, holder)
	stored, err := readStored(rig.ctx, rig.harness.client, agent)
	if err != nil {
		rig.t.Fatalf("read %s: %v", agent, err)
	}
	if len(stored) != 1 {
		rig.t.Fatalf("the stream holds %d messages on %s, want the one sent again past the withdrawn forward", len(stored), agent)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(stored[0].Data, &item); err != nil {
		rig.t.Fatalf("decode %s: %v", stored[0].Data, err)
	}
	if item.EventID != eventID || !strings.Contains(stored[0].MsgID, withdrawnFrameMark) {
		rig.t.Errorf("%s holds event %s under %s, want the withdrawn forward's %s past its mark", agent, item.EventID, stored[0].MsgID, eventID)
	}
	if origin := stored[0].Keep.Origin; origin != form {
		rig.t.Errorf("the message sent again names %s as the subject it was first published on, want %s", origin, form)
	}
}

func TestADrainGoesPastAForwardThatDispatchStoredOnItsForm(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const holder, role = "ses_form_drained", "form-drained"
	first, second := rig.dispatchKeeps(role, "Dispatch forwarded this one itself"), rig.dispatchKeeps(role, "this one waits behind it")
	rig.dispatchForwards(holder, first)
	rig.gone(holder)

	rig.claim(rig.mux, holder, role)
	rig.idle(rig.cfg(), role)

	if got := rig.events(contracts.LegacyAgentSubject(holder)); !slices.Equal(got, []string{second.EventID}) {
		t.Errorf("after the drain the holder's agent subject holds %q, want the second message alone, %s", got, second.EventID)
	}
	standIn := rig.relayed(holder, answerDone)
	heard := crashAwaitEvents(t, standIn, []string{first.EventID, second.EventID}, nil, holder)
	requireFrames(t, append(heard, crashDrain(standIn, 2*time.Second)...), first, second)

	rig.clock.advance(2 * time.Hour)
	rig.sweep(rig.cfg(), role)
	if notices := rig.events(bus.KeptExpiredSubject(role)); len(notices) != 0 {
		t.Errorf("after the keep time Dispatch reads that %d messages expired, want none: the holder has both", len(notices))
	}
	if letters := rig.events(contracts.LegacyAgentSubject(crashSender)); len(letters) != 0 {
		t.Errorf("the sender has %d letters, want none: the holder has both messages", len(letters))
	}
}

func TestARepeatedSendWhoseFirstCopyLiesOnDispatchsFormIsADuplicate(t *testing.T) {
	t.Parallel()
	rig := newSenderLimitRig(t)
	const sender, target = "ses_form_repeat_sender", "ses_form_repeat_target"
	rig.live(t, target, nil)
	agent, key := contracts.LegacyAgentSubject(target), uuid.NewString()
	first := contracts.MessageEnvelope(contracts.Message{SourceSession: sender, Text: "the first send"}, agent, contracts.AgentSendDedupeKey(target, key))
	storeOnForm(t, rig.harness.client, target, first, bus.KeyedMsgID(first, agent))

	repeat := held(t, rig.sendFrom(t, sender, target, map[string]any{"idempotency_key": key}))

	repeat.requireHeld(t, "the repeated send", first, true)
	if stored := rig.storedOn(t, agent); stored != 0 {
		t.Fatalf("the stream holds %d messages on %s after the repeat, want none", stored, agent)
	}
}

func TestARepeatedRolePublishWhoseForwardLiesOnDispatchsFormIsADuplicate(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const holder, role, message = "ses_form_role_repeat", "form-role-repeat", "the first publish"
	standIn := rig.relayed(holder, answerDone)
	rig.claim(rig.mux, holder, role)
	key := uuid.NewString()
	first := listenerCopy(role, crashSender, message)
	first.DedupeKey = bus.PublishDedupePrefix + key
	frame := roleFrameTo(holder, first)
	storeOnForm(t, rig.harness.client, holder, frame, bus.KeyedMsgID(frame, contracts.LegacyAgentSubject(holder)))

	fields := roleMessage(role, crashSender, message)
	fields["idempotency_key"] = key
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	answer := requireAnswered(t, "the repeated role publish", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", string(body)), holder)

	if !answer.Duplicate || answer.EventID != first.EventID {
		t.Errorf("the repeated role publish answered event %s, duplicate %t; want the first publish's %s as a duplicate", answer.EventID, answer.Duplicate, first.EventID)
	}
	heardOnce(t, standIn, holder, message, first.EventID)
}

func TestALateForwardOnDispatchsFormIsSentAgainOnceWithdrawn(t *testing.T) {
	t.Parallel()
	const message = "stored for its holder an hour late"

	t.Run("by the drain of its kept copy", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		const holder, role = "ses_form_late_drained", "form-late-drained"
		item := rig.dispatchKeeps(role, message)
		rig.withdrawn(role, holder, roleFrameTo(holder, item), rig.dispatchForwards(holder, item))
		rig.gone(holder)

		rig.claim(rig.mux, holder, role)
		rig.idle(rig.cfg(), role)

		rig.requireSentAgainFromForm(holder, item.EventID)
	})

	t.Run("by a repeat of its publish", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		const holder, role = "ses_form_late_repeat", "form-late-repeat"
		body := keyedRoleMessage(t, role, crashSender, message)
		var asked struct {
			Key string `json:"idempotency_key"`
		}
		if err := json.Unmarshal([]byte(body), &asked); err != nil {
			t.Fatal(err)
		}
		item := listenerCopy(role, crashSender, message)
		item.DedupeKey = bus.PublishDedupePrefix + asked.Key
		frame := roleFrameTo(holder, item)
		rig.withdrawn(role, holder, frame, storeOnForm(t, rig.harness.client, holder, frame, bus.KeyedMsgID(frame, contracts.LegacyAgentSubject(holder))))
		rig.relayed(holder, answerDone)
		rig.claim(rig.mux, holder, role)
		rig.idle(rig.cfg(), role)

		answer := requireAnswered(t, "the repeated publish", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body), holder)

		if answer.EventID != item.EventID {
			t.Errorf("the repeated publish answered event %s, want the withdrawn forward's %s", answer.EventID, item.EventID)
		}
		rig.requireSentAgainFromForm(holder, item.EventID)
	})
}

func TestACopyIsReadBackFromItsSessionsOwnSubjectsAlone(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	const target, other = "ses_form_own", "ses_form_other"
	agent := contracts.LegacyAgentSubject(target)
	subject := func(build func() (string, error)) string {
		t.Helper()
		built, err := build()
		if err != nil {
			t.Fatal(err)
		}
		return built
	}
	for _, row := range []struct {
		name, asked, on string
		taken           bool
	}{
		{"the agent subject", agent, agent, true},
		{"Dispatch's form for the session", agent, formSubject(t, formProject, target), true},
		{"Dispatch's form without a project", agent, formSubject(t, contracts.NoProject, target), true},
		{"Dispatch's form for another session", agent, formSubject(t, formProject, other), false},
		{"another session's agent subject", agent, contracts.LegacyAgentSubject(other), false},
		{"the session's merge-state form", agent, subject(func() (string, error) { return native.MergeStateSubject("acme", "widgets", "7", target) }), false},
		{"Dispatch's form, for a copy that no session is sent", "notifications.team." + target, formSubject(t, formProject, target), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			item := listenerTestEnvelope(row.asked, "read-back-"+id.New())
			ack, err := client.PublishStoredAck(testwait.Context(t), row.on, item, "read-back-"+id.New())
			if err != nil {
				t.Fatalf("store a copy on %s: %v", row.on, err)
			}

			held, _, err := storedCopy(testwait.Context(t), client, row.asked, item, ack.Sequence)

			switch {
			case row.taken && (err != nil || !reflect.DeepEqual(held, item)):
				t.Fatalf("the copy on %s was read back as %+v (%v), want it whole", row.on, held, err)
			case !row.taken && (!errors.Is(err, errStoredCopyUnread) || held.EventID != ""):
				t.Fatalf("the copy on %s was read back as %+v (%v), want no copy", row.on, held, err)
			case !row.taken && strings.Contains(err.Error(), row.on):
				t.Fatalf("the refusal %q tells the caller that the message lies on %s", err, row.on)
			}
		})
	}
}

func TestACopyThatAServerLagsBehindIsReadBackAtTheLeader(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.MSG.GET."+bus.Stream)
	client, err := bus.ConnectOwningStream([]string{relay.URL()}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	behind, lagging := testnats.Connect(t, url), "test.lagging-server."+id.New()
	t.Cleanup(behind.Close)
	testnats.RespondOn(t, behind, lagging, `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`)
	const target = "ses_form_lagging"
	agent := contracts.LegacyAgentSubject(target)
	item := listenerTestEnvelope(agent, "lagging-"+id.New())
	seq := storeOnForm(t, client, target, item, bus.KeyedMsgID(item, agent))
	relay.Misdirect(0, 1, lagging)

	held, _, err := storedCopy(testwait.Context(t), client, agent, item, seq)

	if err != nil || held.EventID != item.EventID {
		t.Fatalf("the copy that the first server did not hold yet was read back as %+v (%v), want event %s", held, err, item.EventID)
	}
	if sent := relay.Sent(); sent < 2 {
		t.Fatalf("the listener asked for the copy %d times, want again after the server that lagged", sent)
	}
}
