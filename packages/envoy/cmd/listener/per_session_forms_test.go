package main

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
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
	const conflicted = "ses-form-merge-state-stranger"
	mergeState, err := native.MergeStateSubject("acme", "widgets", "7", conflicted)
	if err != nil {
		t.Fatal(err)
	}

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

	formCopy := envelopeFor(contracts.AgentSubject("INFRA", agent), "form-copy-"+id.New(), "dispatch")
	formCopy.ControllerDelivery = contracts.ControllerDeliveryDeliberate
	deliver(formSubject(t, "INFRA", agent), formCopy.ForBroker())
	requireHandoffs(1, "a copy on Dispatch's form for the stopped agent")
	formForward := envelopeFor(contracts.RoleTopicPrefix+"INFRA.form-role", "form-forward-"+id.New(), "dispatch")
	formForward.ControllerDelivery = contracts.ControllerDeliveryDeliberate
	deliver(formSubject(t, "INFRA", agent), formForward.ForBroker())
	requireHandoffs(2, "a keep-again forward on Dispatch's form whose topic is a role's")

	deliver(formSubject(t, contracts.NoProject, stranger), envelopeFor(contracts.AgentSubject(contracts.NoProject, stranger), "form-stranger-"+id.New(), "dispatch"))
	awaitWake(t, wakes, wakeKindAgent, stranger)
	deliver(mergeState, envelopeFor(contracts.LegacyAgentSubject(conflicted), "form-merge-state-"+id.New(), "github"))
	awaitWake(t, wakes, wakeKindAgent, conflicted)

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
	requireNoWake(t, newTestWakeReporter(t, harness.client), wakes, wakeKindAgent, malformed)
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
		if source == "dispatch" {
			item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
			item = item.ForBroker()
		}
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

// TestTheTakeoverPassRecordsClasslessDispatchFormsInCustody stores Dispatch copies with no delivery
// class on the replaced session's form, as releases before the class wrote them. Each goes to
// Dispatch's custody and not to the successor, and the pass finishes. While custody answers with an
// error, the pass keeps its place before the copy, hands it to no one and tries again. Proven
// deliberate Dispatch copies beside them, one with the deliberate class and one historical
// issue-less aside, go to the successor and never to custody. The replaced session's own relay may
// also ask custody for a classless copy it still holds; the test counts those asks apart from the
// takeover's and checks that the relay asks for no other copy.
func TestTheTakeoverPassRecordsClasslessDispatchFormsInCustody(t *testing.T) {
	t.Parallel()
	for _, failsFirst := range []bool{false, true} {
		name := "custody records each copy"
		if failsFirst {
			name = "custody answers with an error until it recovers"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCopiesRig(t)
			ctx := testwait.Context(t)
			client := rig.harness.client
			const role, replaced, successor = "forms-custody", "ses_forms_custody_replaced", "ses_forms_custody_successor"
			db := migratedDispatchDatabase(t)
			gate := dispatchstore.NewControllerDeliveryGate(db.Pool)
			var mu sync.Mutex
			failing, asked, relayAsked := failsFirst, map[uint64]int{}, map[uint64]int{}
			askedFor := func(seq uint64) int {
				mu.Lock()
				defer mu.Unlock()
				return asked[seq]
			}
			custody, err := bus.SubscribeControllerDeliveryOperation(ctx, client.Conn, bus.ControllerHistoricalMailOperation,
				func(ctx context.Context, _ string, data []byte) bus.ControllerDeliveryAnswer {
					return keptDeliveryTestReply(data, func(req bus.ControllerHistoricalMailRequest) (any, error) {
						mu.Lock()
						if req.ConsumerSequence != 0 {
							relayAsked[req.Sequence]++
						} else {
							asked[req.Sequence]++
						}
						fail := failing
						mu.Unlock()
						if fail {
							return nil, errors.New("custody is unavailable")
						}
						return gate.RecordHistoricalDispatchMail(ctx, client, req)
					})
				})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = custody.Unsubscribe() })
			floor, err := client.ServeHistoricalMailFloor(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = floor.Unsubscribe() })
			if err := client.Conn.FlushWithContext(ctx); err != nil {
				t.Fatal(err)
			}
			old := rig.startHolder(t, replaced)
			rig.claim(t, replaced, role, false)
			rig.crash(t, replaced, old)

			agent, form := contracts.LegacyAgentSubject(replaced), formSubject(t, "INFRA", replaced)
			var handed, classless, deliberate []string
			var sequences, deliberateAt []uint64
			for range 2 {
				for _, kind := range []string{"agent", "classless", "deliberate"} {
					subject, topic, source := agent, agent, "agent"
					if kind != "agent" {
						subject, topic, source = form, contracts.AgentSubject("INFRA", replaced), "dispatch"
					}
					item := listenerTestEnvelope(topic, contracts.AgentSendDedupeKey(replaced, id.New()))
					item.Source = source
					if kind == "deliberate" {
						item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
						item = item.ForBroker()
					}
					ack, err := client.JS().Publish(subject, marshalListenerEnvelope(t, item))
					if err != nil {
						t.Fatalf("store a copy for %s on %s: %v", replaced, subject, err)
					}
					switch kind {
					case "agent":
						handed = append(handed, item.EventID)
					case "classless":
						classless, sequences = append(classless, item.EventID), append(sequences, ack.Sequence)
					default:
						deliberate, deliberateAt = append(deliberate, item.EventID), append(deliberateAt, ack.Sequence)
					}
				}
			}
			payload, key := servingDispatchAside(t, replaced, "")
			aside := contracts.AgentSendEnvelope(replaced, key, contracts.Message{Source: "dispatch", Text: "Please take this manuscript.", Payload: payload})
			ack, err := storeServingDispatchSend(t, client, aside)
			if err != nil {
				t.Fatalf("store the historical deliberate aside for %s: %v", replaced, err)
			}
			deliberate, deliberateAt = append(deliberate, aside.EventID), append(deliberateAt, ack.Sequence)
			last := ack.Sequence
			custodyRows := func(seq uint64) int {
				t.Helper()
				var rows int
				if err := db.Pool.QueryRow(ctx, `select count(*) from public.historical_dispatch_mail where stream_sequence = $1`, int64(seq)).Scan(&rows); err != nil {
					t.Fatalf("read custody at %d: %v", seq, err)
				}
				return rows
			}
			takeover := func() bus.TakeoverRecord {
				t.Helper()
				read, _, err := client.ReadHistoricalTakeover(ctx, bus.HandoverSubject(role, replaced, successor))
				if err != nil {
					t.Fatalf("read the handover record: %v", err)
				}
				return read.Record
			}
			rig.sessionClock.advance(session.LiveWindow + 30*time.Second)
			taker := rig.startTaker(t, successor)
			rig.claimReplacing(t, successor, role, replaced, "")

			if failsFirst {
				testwait.Eventually(t, "the takeover to ask custody for the first classless copy three times", func() bool {
					rig.sweepPass()
					return askedFor(sequences[0]) >= 3
				})
				if record := takeover(); record.Finished || record.Next > sequences[0] {
					t.Fatalf("while custody fails the handover record is finished %t at %d, want it unfinished at or before %d", record.Finished, record.Next, sequences[0])
				}
				if rows := custodyRows(sequences[0]); rows != 0 {
					t.Fatalf("custody holds %d rows for the first classless copy while it answers with an error, want none", rows)
				}
				if askedFor(sequences[1]) != 0 {
					t.Errorf("the takeover asked custody for the second classless copy past the first, unrecorded one")
				}
				for _, eventID := range slices.Concat([]string{handed[1]}, classless, deliberate) {
					if copies := rig.handedOverCopies(t, successor, eventID); copies != 0 {
						t.Errorf("while custody fails the successor received %d copies of %s, stored after the unrecorded copy, want none", copies, eventID)
					}
				}
				mu.Lock()
				failing = false
				mu.Unlock()
				testwait.Eventually(t, "the takeover to pass the classless copies once custody records them", func() bool {
					rig.sweepPass()
					read, _, err := client.ReadHistoricalTakeover(ctx, bus.HandoverSubject(role, replaced, successor))
					return err == nil && (read.Record.Finished || read.Record.Next > last)
				})
			}

			rig.watch(t, taker, successor, role, slices.Concat(handed, deliberate)...)
			if record := takeover(); !record.Finished && record.Next <= last {
				t.Errorf("the handover record stopped at %d, before the last copy at %d", record.Next, last)
			}
			for i, eventID := range deliberate {
				if copies := rig.handedOverCopies(t, successor, eventID); copies != 1 {
					t.Errorf("the successor holds %d copies of the deliberate Dispatch copy %s, want one", copies, eventID)
				}
				if asks := askedFor(deliberateAt[i]); asks != 0 {
					t.Errorf("the takeover asked custody %d times for the deliberate Dispatch copy %s, want never", asks, eventID)
				}
				if rows := custodyRows(deliberateAt[i]); rows != 0 {
					t.Errorf("custody holds %d rows for the deliberate Dispatch copy %s, want none", rows, eventID)
				}
			}
			for i, eventID := range classless {
				if copies := rig.handedOverCopies(t, successor, eventID); copies != 0 {
					t.Errorf("the successor received %d copies of the classless Dispatch copy %s, want none", copies, eventID)
				}
				var recorded string
				if err := db.Pool.QueryRow(ctx, `select event_id from public.historical_dispatch_mail where stream_sequence = $1`, int64(sequences[i])).Scan(&recorded); err != nil || recorded != eventID {
					t.Errorf("custody at %d holds event %q (%v), want the classless copy %s", sequences[i], recorded, err, eventID)
				}
			}
			mu.Lock()
			for seq := range relayAsked {
				if !slices.Contains(sequences, seq) {
					t.Errorf("the replaced session's relay asked custody for the copy at %d, want only its classless Dispatch copies at %v", seq, sequences)
				}
			}
			mu.Unlock()
		})
	}
}

func storeListedForm(t *testing.T, client *bus.Client, session string) uint64 {
	t.Helper()
	subject := formSubject(t, "INFRA", session)
	ack, err := client.JS().Publish(subject, marshalListenerEnvelope(t, listenerTestEnvelope(contracts.LegacyAgentSubject(session), "listed-"+id.New())))
	if err != nil {
		t.Fatalf("store a read message on %s: %v", subject, err)
	}
	return ack.Sequence
}

func TestTheOwnSubjectScanReadsAgainASubjectItFoundEmpty(t *testing.T) {
	t.Parallel()
	const session = "ses_scan_between"
	ctx := testwait.Context(t)
	url := testnats.URL(t)
	owner := setupPublishTestClientOn(t, url)
	proxy := testnats.StartProxy(t, url)
	scan := newTakenSubjectScan(setupPublishTestClientOn(t, proxy.URL()), session, 0, nil)
	from := storeListedForm(t, owner, session) + 1
	read := proxy.Withhold("$JS.API.STREAM.INFO."+bus.Stream, `"subjects_filter":"`+formSubject(t, "INFRA", session)+`"`)
	t.Cleanup(read.Release)
	type answer struct {
		message bus.StoredMessage
		err     error
	}
	first := make(chan answer, 1)
	go func() {
		message, err := scan.next(ctx, from)
		first <- answer{message, err}
	}()
	select {
	case <-read.Held():
	case got := <-first:
		t.Fatalf("the scan returned %d, %v before reading the end of its listed form", got.message.Sequence, got.err)
	case <-ctx.Done():
		t.Fatalf("wait for the read of the listed form's end: %v", ctx.Err())
	}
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

func TestTheOwnSubjectScanFailsWithItsCanceledRefresh(t *testing.T) {
	t.Parallel()
	const session = "ses_scan_refresh_retry"
	ctx := testwait.Context(t)
	url := testnats.URL(t)
	owner := setupPublishTestClientOn(t, url)
	proxy := testnats.StartProxy(t, url)
	scan := newTakenSubjectScan(setupPublishTestClientOn(t, proxy.URL()), session, 0, nil)
	from := storeListedForm(t, owner, session) + 1
	form := proxy.Withhold("$JS.API.STREAM.INFO."+bus.Stream, `"subjects_filter":"`+formSubject(t, "INFRA", session)+`"`)
	t.Cleanup(form.Release)
	readCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	type answer struct {
		message bus.StoredMessage
		err     error
	}
	returned := make(chan answer, 1)
	go func() {
		message, err := scan.next(readCtx, from)
		returned <- answer{message, err}
	}()
	select {
	case <-form.Held():
	case got := <-returned:
		t.Fatalf("the scan returned %d, %v before reading the end of its listed form", got.message.Sequence, got.err)
	case <-ctx.Done():
		t.Fatalf("wait for the read of the listed form's end: %v", ctx.Err())
	}
	var stored []bus.StoredMessage
	for _, subject := range []string{contracts.LegacyAgentSubject(session), formSubject(t, "INFRA", session)} {
		data := marshalListenerEnvelope(t, listenerTestEnvelope(contracts.LegacyAgentSubject(session), "refresh-"+id.New()))
		ack, err := owner.JS().Publish(subject, data)
		if err != nil {
			t.Fatalf("store a copy on %s before the horizon refresh: %v", subject, err)
		}
		stored = append(stored, bus.StoredMessage{Sequence: ack.Sequence, Subject: subject, Data: data})
	}
	recheck := proxy.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"next_by_subj":"`+contracts.LegacyAgentSubject(session)+`"`)
	t.Cleanup(recheck.Release)
	form.Release()
	select {
	case <-recheck.Held():
	case got := <-returned:
		t.Fatalf("the scan returned %d, %v without refreshing the empty agent head before the later Dispatch copy at %d", got.message.Sequence, got.err, stored[1].Sequence)
	case <-ctx.Done():
		t.Fatalf("wait for the empty agent head's second read: %v", ctx.Err())
	}
	cancel()
	failed := testwait.Receive(t, "the canceled refresh", returned)
	if !errors.Is(failed.err, context.Canceled) || failed.message.Sequence != 0 {
		t.Fatalf("the failed refresh returned %+v, %v; want no message and cancellation", failed.message, failed.err)
	}
}

func TestAHandoverRetriesFailedMetadataWithoutAdvancingItsPersistedCursor(t *testing.T) {
	t.Parallel()
	const role, previous, successor = "forms-metadata-retry", "ses_forms_metadata_old", "ses_forms_metadata_new"
	ctx := testwait.Context(t)
	url := testnats.URL(t)
	owner := setupPublishTestClientOn(t, url)
	proxy := testnats.StartProxy(t, url)
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, proxy.URL()))
	cfg := harness.config
	cfg.known = openKnownSessionsOn(t, harness.client.Conn, time.Now)
	registerScoped(t, cfg.known, "person:ada@example.com", nil, previous, successor)
	if _, _, err := harness.registry.SetRole(successor, cfg.machineID, role, false); err != nil {
		t.Fatalf("claim the role for the successor: %v", err)
	}
	agent := contracts.LegacyAgentSubject(previous)
	var want []string
	var sequences []uint64
	for _, subject := range []string{agent, formSubject(t, "INFRA", previous)} {
		item := listenerTestEnvelope(agent, contracts.AgentSendDedupeKey(previous, id.New()))
		ack, err := owner.JS().Publish(subject, marshalListenerEnvelope(t, item))
		if err != nil {
			t.Fatalf("store unread mail on %s: %v", subject, err)
		}
		want = append(want, item.EventID)
		sequences = append(sequences, ack.Sequence)
	}
	subject := bus.HandoverSubject(role, previous, successor)
	record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: cfg.now().UnixMilli(), Next: sequences[0]}
	if err := harness.client.WriteHandoverRecord(ctx, subject, record); err != nil {
		t.Fatalf("write the handover's unread cursor: %v", err)
	}
	records, err := harness.client.TakeoverRecords(ctx, role)
	if err != nil || len(records) != 1 {
		t.Fatalf("read the handover record: %v, %v", records, err)
	}
	type cursorAttempt struct {
		next     uint64
		finished bool
	}
	var attemptsMu sync.Mutex
	var attempts []cursorAttempt
	setTakeoverFaults(t, cfg, takeoverFaultSet{beforeRecordWrite: func(r, p string, next uint64, finished bool) {
		if r == role && p == previous {
			attemptsMu.Lock()
			attempts = append(attempts, cursorAttempt{next: next, finished: finished})
			attemptsMu.Unlock()
		}
	}})
	read := proxy.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"next_by_subj":"`+agent+`"`)
	t.Cleanup(read.Release)
	readCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	type passResult struct {
		result takeoverPassResult
		err    error
	}
	returned := make(chan passResult, 1)
	go func() {
		result, err := runTakeoverPass(readCtx, cfg, records[0])
		returned <- passResult{result, err}
	}()
	select {
	case <-read.Held():
	case pass := <-returned:
		t.Fatalf("the handover returned %+v, %v before reading the earlier unread mail's filtered metadata", pass.result, pass.err)
	case <-ctx.Done():
		t.Fatalf("wait for the earlier unread mail's filtered metadata: %v", ctx.Err())
	}
	cancel()
	failed := testwait.Receive(t, "the handover's canceled metadata read", returned)
	if !errors.Is(failed.err, context.Canceled) {
		t.Fatalf("the handover's metadata failure is %v, want cancellation", failed.err)
	}
	read.Release()
	attemptsMu.Lock()
	for _, attempt := range attempts {
		if attempt.next > sequences[0] || attempt.finished {
			t.Errorf("the failed metadata read attempted cursor Next=%d, Finished=%v; want no advance past unread mail %d and no finish", attempt.next, attempt.finished, sequences[0])
		}
	}
	attemptsMu.Unlock()
	persisted, err := harness.client.TakeoverRecords(ctx, role)
	if err != nil || len(persisted) != 1 {
		t.Fatalf("read the handover cursor after the metadata failure: %v, %v", persisted, err)
	}
	if got := persisted[0].Record; got.Next != sequences[0] || got.Finished {
		t.Fatalf("the failed metadata read persisted %+v; want the cursor at earlier unread mail %d, unfinished", got, sequences[0])
	}
	if handed := storedEnvelopes(t, harness.client, contracts.LegacyAgentSubject(successor)); len(handed) != 0 {
		t.Fatalf("the failed metadata read handed over %v, want no mail copied before its order was known", handed)
	}
	if _, err := runTakeoverPass(ctx, cfg, persisted[0]); err != nil {
		t.Fatalf("retry the handover from its persisted cursor: %v", err)
	}
	var got []string
	for _, message := range storedEnvelopes(t, harness.client, contracts.LegacyAgentSubject(successor)) {
		got = append(got, message.item.EventID)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the retried handover copied %q, want earlier agent mail then later Dispatch mail exactly once: %q", got, want)
	}
	persisted, err = harness.client.TakeoverRecords(ctx, role)
	if err != nil || len(persisted) != 1 {
		t.Fatalf("read the successful retry's persisted cursor: %v, %v", persisted, err)
	}
	if got := persisted[0].Record; got.Next != sequences[1]+1 || got.Finished {
		t.Fatalf("the successful retry persisted %+v; want the cursor after both copies at %d, unfinished", got, sequences[1]+1)
	}
}

func TestTheOwnSubjectScanFailsWithAReadThatFails(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, api, field string
	}{
		{name: "filtered info", api: "$JS.API.STREAM.INFO.", field: "subjects_filter"},
		{name: "last message", api: "$JS.API.STREAM.MSG.GET.", field: "last_by_subj"},
		{name: "next message", api: "$JS.API.STREAM.MSG.GET.", field: "next_by_subj"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			session := "ses_scan_tail_retry_" + row.field
			ctx := testwait.Context(t)
			url := testnats.URL(t)
			owner := setupPublishTestClientOn(t, url)
			proxy := testnats.StartProxy(t, url)
			client := setupPublishTestClientOn(t, proxy.URL())
			agent := contracts.LegacyAgentSubject(session)
			var stored []bus.StoredMessage
			form := formSubject(t, "INFRA", session)
			store := func(subject string) {
				t.Helper()
				data := marshalListenerEnvelope(t, listenerTestEnvelope(agent, "tail-retry-"+id.New()))
				ack, err := owner.JS().Publish(subject, data)
				if err != nil {
					t.Fatalf("store a copy on %s: %v", subject, err)
				}
				stored = append(stored, bus.StoredMessage{Sequence: ack.Sequence, Subject: subject, Data: data})
			}
			store(form)
			store(agent)
			scan := newTakenSubjectScan(client, session, 0, nil)
			first, err := scan.next(ctx, 1)
			if want := stored[0]; err != nil || first.Sequence != want.Sequence || first.Subject != want.Subject || string(first.Data) != string(want.Data) {
				t.Fatalf("the initial scan returned %+v, %v; want the first form copy at %d with body %s", first, err, want.Sequence, want.Data)
			}
			read := proxy.Withhold(row.api+bus.Stream, `"`+row.field+`":"`+form+`"`)
			t.Cleanup(read.Release)
			readCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			type answer struct {
				message bus.StoredMessage
				err     error
			}
			returned := make(chan answer, 1)
			from := first.Sequence + 1
			go func() {
				message, err := scan.next(readCtx, from)
				returned <- answer{message, err}
			}()
			select {
			case <-read.Held():
			case got := <-returned:
				t.Fatalf("the scan after %d returned %+v, %v without a read of the form's %s", from, got.message, got.err, row.name)
			case <-ctx.Done():
				t.Fatalf("wait for the read of the form's %s: %v", row.name, ctx.Err())
			}
			cancel()
			failed := testwait.Receive(t, "the canceled read of the "+row.name, returned)
			if !errors.Is(failed.err, context.Canceled) || failed.message.Sequence != 0 {
				t.Fatalf("the failed read of the %s returned %+v, %v; want cancellation and no message", row.name, failed.message, failed.err)
			}
		})
	}
}
