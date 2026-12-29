package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionagents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionclaim"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func putReleasedEntry(t *testing.T, client *bus.Client, agents *legionagents.Store, entry legionagents.Entry) {
	t.Helper()
	ctx := testwait.Context(t)
	stored, err := agents.Put(ctx, entry)
	if err != nil {
		t.Fatalf("record %s: %v", entry.SessionID, err)
	}
	encoded, err := json.Marshal(stored)
	if err != nil {
		t.Fatalf("encode %s's entry: %v", entry.SessionID, err)
	}
	released := append(encoded[:len(encoded)-1:len(encoded)-1], `,"released":true}`...)
	kv, err := client.JS().KeyValue(bus.LegionAgentBucket)
	if err != nil {
		t.Fatalf("open the %s bucket: %v", bus.LegionAgentBucket, err)
	}
	for _, key := range []string{
		"session." + stored.SessionID,
		"role." + stored.RoleToken + "." + stored.SessionID,
		"issue." + stored.Issue + "." + stored.SessionID,
	} {
		if _, err := kv.Put(key, released); err != nil {
			t.Fatalf("write %s carrying the undeclared field \"released\": true: %v", key, err)
		}
	}
}

func reportWakes(t *testing.T, d *listenerDeps) *natsgo.Subscription {
	t.Helper()
	lifetime, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	d.wakes = newWakeReporter(lifetime, d.client)
	d.wakes.clock = heldBoundsToTheGiveUp(t)
	return subscribeWakes(t, d.client.Conn)
}

func TestReleasedAgentsSendIsHandedToItsDaemonAndRaisesNoWake(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t, startGuardAtGiveUp(t))
	const released, unnamed = "ses_released_send", "ses_unnamed_send"
	entry := legionAgentEntry(released, "INFRA-204", "tester")
	agents := withLegionAgent(t, rig.deps, entry, legionagents.WithReadWait(untilGiveUp(t)), legionagents.WithOpenWait(untilGiveUp(t)))
	putReleasedEntry(t, rig.harness.client, agents, entry)
	for _, id := range []string{released, unnamed} {
		rig.register(t, id, nil)
		rig.stop(t, id)
		rig.record(t, id)
	}
	wakes := reportWakes(t, rig.deps)

	subject := contracts.LegacyAgentSubject(released)
	handed := rig.send(t, released, nil)
	if handed.status != http.StatusOK || handed.Recipient != released || handed.State != "" {
		t.Fatalf("a send to the released agent %s: status %d, body %s; want 200 handed off to its daemon, recipient %s and no state",
			released, handed.status, handed.raw, released)
	}
	count, data := handoffs(t, rig.harness.client, released)
	if count != 1 {
		t.Fatalf("the stream holds %d hand-offs on %s, want the send's", count, "notifications.legion.infra.agents."+released)
	}
	if wire := decodeHandoff(t, data); wire.TargetSession != released || wire.OriginalTopic != subject || wire.Project != "infra" {
		t.Fatalf("the stored hand-off is %+v, want the send's topic handed to %s under the project infra", wire, released)
	}
	if held := rig.storedOn(t, subject); held != 0 {
		t.Fatalf("the stream holds %d messages on %s, want none: the send was handed off", held, subject)
	}
	requireNoWake(t, rig.deps.wakes, wakes, wakeKindAgent, released)

	stored := rig.send(t, unnamed, nil)
	stored.requireAnswer(t, "control: a send to a stopped session the registry does not name", sessionStateStopped, session.Gone)
	if held := rig.storedOn(t, contracts.LegacyAgentSubject(unnamed)); held != 1 {
		t.Fatalf("control: the stream holds %d messages on %s's subject, want the one the send stored", held, unnamed)
	}
	awaitWake(t, wakes, wakeKindAgent, unnamed)
	if count, _ := handoffs(t, rig.harness.client, unnamed); count != 0 {
		t.Fatalf("control: the stream holds %d hand-offs for %s, want none", count, unnamed)
	}
}

func TestReleasedRolesPublishIsHandedToItsDaemonAndRaisesNoWake(t *testing.T) {
	t.Parallel()
	d, client := answeredKeptRoleDeps(t)
	const released = "ses_released_publish"
	entry := legionAgentEntry(released, "INFRA-207", "reviewer")
	role := entry.RoleToken
	agents := withLegionAgent(t, d, entry, legionagents.WithReadWait(untilGiveUp(t)), legionagents.WithOpenWait(untilGiveUp(t)))
	putReleasedEntry(t, client, agents, entry)
	wakes := reportWakes(t, d)
	publish := func(role string) string {
		return `{"topic":"` + contracts.RoleTopicPrefix + role + `","source":"agent","source_session":"ses-architect","message":"what did the review find?"}`
	}

	recorder, _ := publishToRole(t, d, role, publish(role))
	var handed handedPublishAnswer
	if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &handed) != nil || handed.Kept || handed.Recipient != released {
		t.Fatalf("a publish to the role %s whose newest agent %s is released: status %d, body %s; want 200 handed off to %s with nothing kept",
			role, released, recorder.Code, recorder.Body.String(), released)
	}
	count, data := handoffs(t, client, released)
	if count != 1 {
		t.Fatalf("the stream holds %d hand-offs on %s, want the publish's", count, "notifications.legion.infra.agents."+released)
	}
	if wire := decodeHandoff(t, data); wire.TargetSession != released || wire.RoleToken != role || wire.OriginalTopic != contracts.RoleTopicPrefix+role {
		t.Fatalf("the stored hand-off is %+v, want the publish to %s handed to %s", wire, role, released)
	}
	assertNothingKept(t, client, role)
	requireNoWake(t, d.wakes, wakes, wakeKindRole, role)

	unheld := legionclaim.RoleToken("infra", "INFRA-208", "reviewer")
	recorder, kept := publishToRole(t, d, unheld, publish(unheld))
	if recorder.Code != http.StatusAccepted || !kept.Kept || kept.KeptReason != "unclaimed" {
		t.Fatalf("control: a publish to the role %s the registry holds no entry for: status %d, body %s; want 202 kept unclaimed for its first holder",
			unheld, recorder.Code, recorder.Body.String())
	}
	waitForKeptRoleMessage(t, client, unheld, kept.EventID)
	awaitWake(t, wakes, wakeKindRole, unheld)
}

func TestReleasedRolesMarkedSendIsHandedToItsDaemonAndRaisesNoWake(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t, startGuardAtGiveUp(t))
	const principal = "system:serviceaccount:dispatch:example-dispatch"
	useDispatchPrincipal(rig.deps, principal)
	const released = "ses_released_marked"
	entry := legionAgentEntry(released, "INFRA-209", "planner")
	role := entry.RoleToken
	agents := withLegionAgent(t, rig.deps, entry, legionagents.WithReadWait(untilGiveUp(t)), legionagents.WithOpenWait(untilGiveUp(t)))
	putReleasedEntry(t, rig.harness.client, agents, entry)
	rig.register(t, released, nil)
	rig.stop(t, released)
	rig.record(t, released)
	client := rig.harness.client
	wakes := reportWakes(t, rig.deps)

	handed := sendMarkedByDispatch(t, rig.mux, principal, released, role, "what did the plan leave out?")
	if handed.status != http.StatusOK || handed.Recipient != released || handed.State != "" || handed.Kept {
		t.Fatalf("a send marked with the role %s to its released newest agent: status %d, body %s; want 200 handed off to %s with no state and nothing kept",
			role, handed.status, handed.raw, released)
	}
	count, data := handoffs(t, client, released)
	if count != 1 {
		t.Fatalf("the stream holds %d hand-offs on %s, want the send's", count, "notifications.legion.infra.agents."+released)
	}
	if wire := decodeHandoff(t, data); wire.TargetSession != released || wire.RoleToken != role || wire.Project != "infra" {
		t.Fatalf("the stored hand-off is %+v, want the send handed to %s on the role token %s", wire, released, role)
	}
	assertNothingKept(t, client, role)
	if held := rig.storedOn(t, contracts.LegacyAgentSubject(released)); held != 0 {
		t.Fatalf("the stream holds %d messages on %s's subject, want none: the send was handed off", held, released)
	}
	requireNoWake(t, rig.deps.wakes, wakes, wakeKindRole, role)

	unheld := legionclaim.RoleToken("infra", "INFRA-210", "planner")
	refused := sendMarkedByDispatch(t, rig.mux, principal, "ses_unheld_marked", unheld, "who plans this?")
	if refused.status != http.StatusNotFound || !strings.Contains(refused.raw, "nothing was kept, because the send names no source_session") {
		t.Fatalf("control: a send marked with the role %s the registry holds no entry for: status %d, body %s; want 404 saying nothing was kept because the send names no source_session",
			unheld, refused.status, refused.raw)
	}
	assertNothingKept(t, client, unheld)
	awaitWake(t, wakes, wakeKindRole, unheld)
}

func TestReleasedAgentsThreadReplyIsHandedToItsDaemonAndRaisesNoWake(t *testing.T) {
	t.Parallel()
	harness := unplaceableHarness(t)
	const released, unnamed = "ses_released_thread", "ses_unnamed_thread"
	agents, err := legionagents.Open(t.Context(), harness.client.Conn, append(handoffRegistryOptions(t), legionagents.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	putReleasedEntry(t, harness.client, agents, legionAgentEntry(released, "INFRA-211", "architect"))
	stateAnswering(t, agents, "infra", true)

	cfg := harness.config
	cfg.handoff = &legionHandoff{
		client: cfg.client, registry: cfg.registry, sessions: cfg.sessions,
		agents: newLegionAgentRegistry(agents), logger: logging.NewWithWriter("test", harness.logs),
		clock: heldToTheGiveUp(t),
	}
	cfg.handoffGiveUpClock = heldToTheGiveUp(t)
	wakes := subscribeWakes(t, harness.client.Conn)
	handler := durableTestHandler(t, cfg)
	reply := func(sessionID string) (contracts.Envelope, *natsgo.Subscription) {
		t.Helper()
		if _, err := harness.registry.Upsert(store.Interest{
			SessionID: sessionID, MachineID: cfg.machineID, Dir: "/legion/workspaces/infra-211",
		}, nil); err != nil {
			t.Fatalf("record the interest row %s left: %v", sessionID, err)
		}
		item := envelopeFor(contracts.AgentTopicPrefix+sessionID, "dispatch-thread-reply-"+sessionID, "dispatch")
		probe, err := harness.client.Conn.SubscribeSync("notifications.envoy.exceptions." + item.Topic)
		if err != nil {
			t.Fatalf("subscribe the exception probe: %v", err)
		}
		t.Cleanup(func() { _ = probe.Unsubscribe() })
		if err := harness.client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the exception probe: %v", err)
		}
		handler(&natsgo.Msg{Data: marshalListenerEnvelope(t, item)})
		return item, probe
	}
	wakeLines := func(sessionID string) int {
		count := 0
		for _, record := range deliveryRecords(t, harness.logs.String(), "listener agent wake reported") {
			if record.SessionID == sessionID {
				count++
			}
		}
		return count
	}

	item, probe := reply(released)
	count, data := handoffs(t, harness.client, released)
	if count != 1 {
		t.Fatalf("the stream holds %d hand-offs on %s, want the reply's. The listener said:\n%s",
			count, "notifications.legion.infra.agents."+released, harness.logs.String())
	}
	if wire := decodeHandoff(t, data); wire.TargetSession != released || wire.OriginalTopic != item.Topic {
		t.Fatalf("the stored hand-off is %+v, want the reply on %s handed to %s", wire, item.Topic, released)
	}
	requireNoException(t, unplaceableDeliveryRun{harness: harness, item: item, exceptions: probe})
	if count := wakeLines(released); count != 0 {
		t.Fatalf("%d lines report the wake of %s, want none: the reply was handed off:\n%s", count, released, harness.logs.String())
	}
	requireNoWake(t, newWakeReporter(t.Context(), harness.client), wakes, wakeKindAgent, released)

	item, probe = reply(unnamed)
	requireNoException(t, unplaceableDeliveryRun{harness: harness, item: item, exceptions: probe})
	if count := wakeLines(unnamed); count != 1 {
		t.Fatalf("control: %d lines report the wake of %s, want one:\n%s", count, unnamed, harness.logs.String())
	}
	awaitWake(t, wakes, wakeKindAgent, unnamed)
	if count, _ := handoffs(t, harness.client, unnamed); count != 0 {
		t.Fatalf("control: the stream holds %d hand-offs for %s, want none", count, unnamed)
	}
}
