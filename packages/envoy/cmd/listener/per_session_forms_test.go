package main

import (
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func formSubject(t *testing.T, project, sid string) string {
	t.Helper()
	subject, err := native.DispatchAgentSubject(project, sid)
	if err != nil {
		t.Fatalf("Dispatch's form for %s under %s: %v", sid, project, err)
	}
	return subject
}

func TestAFormsCopyIsDecidedForTheSessionItsSubjectNames(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	ctx := testwait.Context(t)
	const agent, stranger, recorded, malformed = "ses-form-stopped-agent", "ses-form-stranger", "ses-form-recorded", "ses-form-malformed"

	agents, err := legionagents.Open(t.Context(), harness.client.Conn, legionagents.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	if _, err := agents.Put(ctx, legionagents.Entry{
		SessionID: agent, LegionProject: "infra", Issue: "INFRA-204", Role: "implementer",
		RoleToken: "legion-infra-infra-204-implementer", Title: "Legion implementer · INFRA-204",
		Harness: "omp", StartedAt: "2026-11-08T18:35:44Z",
	}); err != nil {
		t.Fatalf("record the stopped agent: %v", err)
	}
	if _, err := agents.PutProject(ctx, "infra", legionagents.Project{
		Answering: true, UpdatedAt: time.Now().UTC().Format("2006-01-02T15:04:05Z"),
	}); err != nil {
		t.Fatalf("state that the project answers: %v", err)
	}
	cfg := harness.config
	cfg.handoff = &legionHandoff{
		client: cfg.client, registry: cfg.registry, sessions: cfg.sessions,
		agents: newLegionAgentRegistry(agents), logger: logging.NewWithWriter("test", harness.logs),
	}
	wakes := subscribeWakes(t, harness.client.Conn)
	handler := durableTestHandler(t, cfg)
	if _, err := harness.registry.Upsert(store.Interest{SessionID: agent, MachineID: cfg.machineID, Dir: "/legion/workspaces/infra-204"}, nil); err != nil {
		t.Fatalf("record the interest row the stopped agent left: %v", err)
	}
	if err := harness.sessions.Put(recorded, session.SessionEntry{
		SelfSubscribed: true, MachineID: cfg.machineID, Delivery: session.DeliveryConsumer, Epoch: "e",
	}); err != nil {
		t.Fatalf("register %s: %v", recorded, err)
	}
	deliver := func(subject string, item contracts.Envelope) {
		t.Helper()
		handler(&natsgo.Msg{Subject: subject, Data: marshalListenerEnvelope(t, item)})
	}
	requireHandoffs := func(want uint64, what string) {
		t.Helper()
		if count, last := handoffs(t, harness.client, agent); count != want {
			t.Fatalf("after %s the stream holds %d hand-offs for %s, want %d; the last: %s", what, count, agent, want, last)
		}
	}

	if verdict, _ := durableNeedsDelivery(cfg, formSubject(t, "INFRA", recorded), 1, false); verdict != durableHoldForConsumer {
		t.Errorf("a copy on Dispatch's form for %s, whose consumer holds it, is %v, want held for that consumer", recorded, verdict)
	}

	deliver(formSubject(t, "INFRA", agent), envelopeFor(contracts.AgentSubject("INFRA", agent), "form-copy-"+id.New(), "dispatch"))
	requireHandoffs(1, "a copy on Dispatch's form for the stopped agent")
	deliver(formSubject(t, "INFRA", agent), envelopeFor(contracts.RoleTopicPrefix+"INFRA.form-role", "form-forward-"+id.New(), "dispatch"))
	requireHandoffs(2, "a keep-again forward on Dispatch's form whose topic is a role's")

	deliver(formSubject(t, contracts.NoProject, stranger), envelopeFor(contracts.AgentSubject(contracts.NoProject, stranger), "form-stranger-"+id.New(), "dispatch"))
	awaitWake(t, wakes, wakeKindAgent, stranger)

	for _, tc := range []struct{ subject, named string }{
		{formSubject(t, "INFRA", agent) + ".extra", agent},
		{native.DispatchAgentPrefix + malformed, malformed},
		{formSubject(t, "INFRA", malformed) + ".extra", malformed},
	} {
		if verdict, skipped := durableNeedsDelivery(cfg, tc.subject, 1, false); verdict != durableAcknowledge || skipped != 0 {
			t.Errorf("durableNeedsDelivery(%s) = %v, %d; want acknowledged with no skip counted: it names no session", tc.subject, verdict, skipped)
		}
		deliver(tc.subject, envelopeFor(contracts.LegacyAgentSubject(tc.named), "form-malformed-"+id.New(), "dispatch"))
	}
	requireHandoffs(2, "copies under Dispatch's form's prefix that name no session")
	requireNoWake(t, newWakeReporter(t.Context(), harness.client), wakes, wakeKindAgent, malformed)
}

func TestTheTakeoverPassCopiesTheFormsInStreamOrder(t *testing.T) {
	t.Parallel()
	rig := newCopiesRig(t)
	const role, replaced, successor = "forms-handover", "ses_forms_replaced", "ses_forms_successor"
	js := rig.harness.client.JS()
	addStreamSubject(t, js, native.BrokerWakePrefix+">")
	old := rig.startHolder(t, replaced)
	rig.claim(t, replaced, role, false)
	rig.crash(t, replaced, old)

	agent := contracts.LegacyAgentSubject(replaced)
	dispatch := formSubject(t, "INFRA", replaced)
	wake, err := native.BrokerWakeSubject(replaced)
	if err != nil {
		t.Fatal(err)
	}
	type copied struct{ subject, eventID string }
	var stored []copied
	keep := func(subject, topic, source string) {
		t.Helper()
		item := listenerTestEnvelope(topic, contracts.AgentSendDedupeKey(replaced, id.New()))
		item.Source = source
		msg := natsgo.NewMsg(subject)
		msg.Data = marshalListenerEnvelope(t, item)
		if subject == wake {
			msgID, err := native.BrokerWakeMessageID(id.New())
			if err != nil {
				t.Fatal(err)
			}
			msg.Header.Set(natsgo.MsgIdHdr, msgID)
		}
		if _, err := js.PublishMsg(msg); err != nil {
			t.Fatalf("store a copy for %s on %s: %v", replaced, subject, err)
		}
		stored = append(stored, copied{subject: subject, eventID: item.EventID})
	}
	for range 2 {
		keep(agent, agent, "agent")
		keep(dispatch, contracts.AgentSubject("INFRA", replaced), "dispatch")
		keep(wake, agent, "envoy")
	}
	rig.sessionClock.advance(session.LiveWindow + 30*time.Second)

	taker := rig.startTaker(t, successor)
	rig.claimReplacing(t, successor, role, replaced, "")
	want := make([]string, len(stored))
	for i, each := range stored {
		want[i] = each.eventID
	}
	rig.watch(t, taker, successor, role, want...)

	handed := contracts.LegacyAgentSubject(successor)
	var got []string
	for _, message := range rig.stored(t, handed) {
		if slices.Contains(want, message.item.EventID) {
			got = append(got, message.item.EventID)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s's own subject holds the replaced session's copies %q, want each once in the order the stream stored them: %q", successor, got, want)
	}
	for _, each := range stored {
		requireOrigin(t, "the copy of "+each.eventID+" handed over to "+successor, originsOf(t, rig.harness.client, handed, each.eventID), each.subject)
	}
}
