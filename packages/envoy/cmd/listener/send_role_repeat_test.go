package main

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARoleMarkedSendKeptForTheRoleAnswersTheKeptCopy(t *testing.T) {
	t.Parallel()
	rig := newSenderLimitRig(t)
	const principal = "system:serviceaccount:dispatch:dispatch"
	useDispatchPrincipal(rig.deps, principal)
	target := "ses_marked_send_target_" + id.New()
	rig.live(t, target, nil)
	holder := "ses_marked_send_holder_" + id.New()
	heldLive := func(t *testing.T, role string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		release, held := rig.deps.delivery.roleKeepDrains.hold(ctx, role)
		if !held {
			t.Fatalf("take role %s's handover guard", role)
		}
		t.Cleanup(release)
		claimRole(t, rig.deps, holder, role)
	}
	sendAs := func(t *testing.T, reads bool, role, key, words, reply string) heldAnswer {
		t.Helper()
		body := messageJSON(t, map[string]any{
			"target_session": target, "source": "dispatch", "message": words, "idempotency_key": key,
			"role": role, "expects_reply": reply, "controller_delivery": contracts.ControllerDeliveryDeliberate,
		}, nil)
		request := postJSON("/v1/messages/send", body)
		request = request.WithContext(withVerifiedPrincipal(request.Context(), principal))
		if reads {
			request = readingKeyTaken(request)
		}
		return held(t, serveLimited(t, rig.mux, rig.harness.logs.String, request))
	}
	send := func(t *testing.T, role, key, words, reply string) heldAnswer {
		t.Helper()
		return sendAs(t, true, role, key, words, reply)
	}
	expectsReply := func(t *testing.T, answer heldAnswer) string {
		t.Helper()
		answer.requireStatus(t, "the marked send", http.StatusAccepted)
		var fields map[string]any
		if err := json.Unmarshal([]byte(answer.raw), &fields); err != nil {
			t.Fatalf("decode %s: %v", answer.raw, err)
		}
		reply, _ := fields["expects_reply"].(string)
		return reply
	}

	t.Run("control: the first marked send answers its own kept copy whole with no duplicate", func(t *testing.T) {
		role := "marked-send-first-" + id.New()
		heldLive(t, role)
		first := send(t, role, uuid.NewString(), "dispatch's first words", "optional")
		first.requireStatus(t, "the first marked send", http.StatusAccepted)
		kept := heldCopy(t, rig.harness.client, bus.KeptRoleSubject(role))
		if !reflect.DeepEqual(first.envelope.ForBroker(), kept) || first.envelope.DispatchDeliveryClass() != contracts.ControllerDeliveryDeliberate || first.Duplicate || !first.Kept {
			t.Fatalf("the first marked send answered %s, want its own kept copy %+v whole, kept, with no duplicate", first.raw, kept)
		}
		if got := expectsReply(t, first); got != "optional" {
			t.Fatalf("the first marked send answered expects_reply %q, want its own %q", got, "optional")
		}
	})

	t.Run("case: a repeat asking for another reply answers the first send's kept copy's ids, times and expects_reply alone, with duplicate", func(t *testing.T) {
		role, key := "marked-send-repeat-"+id.New(), uuid.NewString()
		heldLive(t, role)
		send(t, role, key, "dispatch's words", "optional").requireStatus(t, "the first marked send", http.StatusAccepted)
		kept := heldCopy(t, rig.harness.client, bus.KeptRoleSubject(role))
		repeat := send(t, role, key, "dispatch's words again", "required")
		repeat.requireKeyTaken(t, "the repeated marked send", http.StatusAccepted, kept, "dispatch's words")
		if got := expectsReply(t, repeat); got != "optional" {
			t.Fatalf("the repeated marked send answered expects_reply %q, want the kept copy's %q", got, "optional")
		}
		if repeat.line["event_id"] != kept.EventID {
			t.Fatalf("the repeated marked send wrote the line %v, want the kept copy's event_id %s", repeat.line, kept.EventID)
		}
	})

	t.Run("case: a repeat whose client does not read the key-taken answer gets its own envelope, kept, with duplicate", func(t *testing.T) {
		role, key := "marked-send-unread-"+id.New(), uuid.NewString()
		heldLive(t, role)
		words := "dispatch's first words " + id.New()
		send(t, role, key, words, "optional").requireStatus(t, "the first marked send", http.StatusAccepted)
		kept := heldCopy(t, rig.harness.client, bus.KeptRoleSubject(role))
		repeat := sendAs(t, false, role, key, "the repeat's own words", "required")
		repeat.requireOwnEnvelope(t, "the repeated marked send that does not read the key-taken answer", http.StatusAccepted, kept, words, "", "the repeat's own words")
		if !repeat.Kept {
			t.Fatalf("the repeated marked send that does not read the key-taken answer answered %s, want kept", repeat.raw)
		}
	})

	t.Run("case: an agent's copy kept under Dispatch's send key leaves Dispatch's marked send kept as its own message, with no duplicate", func(t *testing.T) {
		role, key := "marked-send-other-"+id.New(), uuid.NewString()
		words := "alice's own words " + id.New()
		planted := held(t, serveLimited(t, rig.mux, rig.harness.logs.String, postJSON("/v1/messages/publish", messageJSON(t, map[string]any{
			"topic": contracts.RoleTopicPrefix + role, "source_session": "ses_marked_send_alice", "message": words, "expects_reply": "optional",
			"dedupe_key": contracts.AgentSendDedupeKey(target, key),
		}, nil))))
		planted.requireStatus(t, "the agent's publish to the role nobody claims", http.StatusAccepted)
		agents := heldCopy(t, rig.harness.client, bus.KeptRoleSubject(role))
		heldLive(t, role)
		answer := send(t, role, key, "dispatch's words", "required")
		answer.requireStatus(t, "the marked send under the agent's key", http.StatusAccepted)
		if answer.Duplicate || !answer.Kept || answer.envelope.EventID == agents.EventID || answer.envelope.Source != "dispatch" {
			t.Fatalf("the marked send under the agent's key answered %s, want Dispatch's own envelope, kept, with no duplicate, not the agent's copy %s", answer.raw, agents.EventID)
		}
		if got := expectsReply(t, answer); got != "required" {
			t.Fatalf("the marked send under the agent's key answered expects_reply %q, want its own %q", got, "required")
		}
		if answer.line["event_id"] != answer.envelope.EventID || answer.line["source"] != "dispatch" {
			t.Fatalf("the marked send under the agent's key wrote the line %v, want its own event_id %s and Dispatch as the asker", answer.line, answer.envelope.EventID)
		}
		stored, err := readStored(testwait.Context(t), rig.harness.client, bus.KeptRoleSubject(role))
		if err != nil {
			t.Fatalf("read the role's kept lane: %v", err)
		}
		lane := make([]contracts.Envelope, len(stored))
		for i, message := range stored {
			if err := json.Unmarshal(message.Data, &lane[i]); err != nil {
				t.Fatalf("decode copy %d of the role's kept lane: %v", i, err)
			}
		}
		if len(lane) != 2 || !reflect.DeepEqual(lane[0], agents) || lane[1].EventID != answer.envelope.EventID {
			t.Fatalf("the role's kept lane holds %+v, want the agent's copy %s and then Dispatch's %s", lane, agents.EventID, answer.envelope.EventID)
		}
	})
}
