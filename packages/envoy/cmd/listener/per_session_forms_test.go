package main

import (
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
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
	malformed := listenerTestEnvelope(agent, contracts.AgentSendDedupeKey(replaced, id.New()))
	malformed.Role = role
	malformedSubject := native.DispatchAgentPrefix + "invalid-project." + replaced
	if _, err := js.Publish(malformedSubject, marshalListenerEnvelope(t, malformed)); err != nil {
		t.Fatalf("store the malformed role-marked form: %v", err)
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
	if copies := rig.handedOverCopies(t, successor, malformed.EventID); copies != 0 {
		t.Errorf("the successor received %d copies of the malformed role-marked form, want none", copies)
	}
	if copies := rig.keptCopiesOf(t, role, malformed.EventID); copies != 0 {
		t.Errorf("the takeover kept %d copies of the malformed role-marked form, want none", copies)
	}
	for _, each := range stored {
		requireOrigin(t, "the copy of "+each.eventID+" handed over to "+successor, originsOf(t, rig.harness.client, handed, each.eventID), each.subject)
	}
}

// TestTheOwnSubjectScanReadsAgainASubjectItFoundEmpty holds the scan's order where a copy lands
// between its reads: the agent subject is read empty, and while Dispatch's form is read, one copy is
// stored on the agent subject and a later one on the form. The scan answers the earlier one first.
func TestTheOwnSubjectScanReadsAgainASubjectItFoundEmpty(t *testing.T) {
	t.Parallel()
	const session = "ses_scan_between"
	ctx := testwait.Context(t)
	url := testnats.URL(t)
	owner := setupPublishTestClientOn(t, url)
	proxy := testnats.StartProxy(t, url)
	scan := newOwnSubjectScan(setupPublishTestClientOn(t, proxy.URL()), session, 0)
	read := proxy.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"next_by_subj":"`+native.DispatchAgentPrefix+"*."+session+`"`)
	t.Cleanup(read.Release)
	type answer struct {
		message bus.StoredMessage
		err     error
	}
	first := make(chan answer, 1)
	go func() {
		message, err := scan.next(ctx, 1)
		first <- answer{message, err}
	}()
	testwait.Receive(t, "the read of Dispatch's form after the empty agent-subject reads", read.Held())
	var stored []uint64
	for _, subject := range []string{contracts.LegacyAgentSubject(session), formSubject(t, "INFRA", session)} {
		ack, err := owner.JS().Publish(subject, marshalListenerEnvelope(t, listenerTestEnvelope(contracts.LegacyAgentSubject(session), "scan-"+id.New())))
		if err != nil {
			t.Fatalf("store a copy on %s: %v", subject, err)
		}
		stored = append(stored, ack.Sequence)
	}
	read.Release()
	if got := testwait.Receive(t, "the scan's first answer", first); got.err != nil || got.message.Sequence != stored[0] {
		t.Fatalf("the scan's first answer is %d, %v; want the agent subject's copy at %d, stored before the form's at %d", got.message.Sequence, got.err, stored[0], stored[1])
	}
	if next, err := scan.next(ctx, stored[0]+1); err != nil || next.Sequence != stored[1] {
		t.Fatalf("the scan's next answer is %d, %v; want the form's copy at %d", next.Sequence, err, stored[1])
	}
}

func TestAHandoverWithNoFloorKeepsCopiesStoredBetweenItsOwnSubjectReads(t *testing.T) {
	t.Parallel()
	const role, previous, successor = "forms-floor", "ses_forms_floor_old", "ses_forms_floor_new"
	url := testnats.URL(t)
	proxy := testnats.StartProxy(t, url)
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, proxy.URL()))
	ctx := testwait.Context(t)
	cfg := harness.config
	cfg.known = openKnownSessionsOn(t, harness.client.Conn, time.Now)
	registerScoped(t, cfg.known, "person:ada@example.com", nil, previous, successor)
	if _, _, err := harness.registry.SetRole(successor, cfg.machineID, role, false); err != nil {
		t.Fatalf("claim the role for the successor: %v", err)
	}
	subject := bus.HandoverSubject(role, previous, successor)
	record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: cfg.now().UnixMilli(), FloorMissed: true}
	if err := harness.client.WriteHandoverRecord(ctx, subject, record); err != nil {
		t.Fatalf("write the handover record: %v", err)
	}
	records, err := harness.client.TakeoverRecords(ctx, role)
	if err != nil || len(records) != 1 {
		t.Fatalf("read the handover record: %v, %v", records, err)
	}
	if floor, known, err := harness.client.SessionReadFloor(ctx, previous); err != nil || known {
		t.Fatalf("the previous session's floor is %d, known=%v, error=%v; want no consumer or resume floor", floor, known, err)
	}
	read := proxy.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"next_by_subj":"`+native.DispatchAgentPrefix+"*."+previous+`"`)
	t.Cleanup(read.Release)
	type passResult struct {
		result takeoverPassResult
		err    error
	}
	returned := make(chan passResult, 1)
	go func() {
		result, err := runTakeoverPass(ctx, cfg, records[0])
		returned <- passResult{result, err}
	}()
	testwait.Receive(t, "the Dispatch-form read after the empty agent-subject reads", read.Held())
	direct, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	agent := contracts.LegacyAgentSubject(previous)
	first := listenerTestEnvelope(agent, contracts.AgentSendDedupeKey(previous, id.New()))
	second := listenerTestEnvelope(agent, contracts.AgentSendDedupeKey(previous, id.New()))
	ack, err := direct.Publish(agent, marshalListenerEnvelope(t, first))
	if err != nil {
		t.Fatalf("store the earlier agent copy: %v", err)
	}
	next, err := direct.Publish(formSubject(t, "INFRA", previous), marshalListenerEnvelope(t, second))
	if err != nil {
		t.Fatalf("store the later Dispatch copy: %v", err)
	}
	if next.Sequence != ack.Sequence+1 {
		t.Fatalf("the interleaved copies stored at %d and %d, want consecutive sequences", ack.Sequence, next.Sequence)
	}
	read.Release()
	pass := testwait.Receive(t, "the handover pass to return", returned)
	if pass.err != nil {
		t.Fatalf("hand over the interleaved copies: %v", pass.err)
	}
	handed := storedEnvelopes(t, harness.client, contracts.LegacyAgentSubject(successor))
	var got []string
	for _, message := range handed {
		got = append(got, message.item.EventID)
	}
	if want := []string{first.EventID, second.EventID}; !slices.Equal(got, want) {
		t.Errorf("the pass handed over %q, want the earlier agent copy and later Dispatch copy in order: %q", got, want)
	}
	if pass.result.record.Record.Next != next.Sequence+1 {
		t.Errorf("the pass persisted Next=%d, want %d", pass.result.record.Record.Next, next.Sequence+1)
	}
}
