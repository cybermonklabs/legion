package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/sessionpath"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

func (p *sessionConsumerRig) readsListEntries(t *testing.T) {
	t.Helper()
	addStreamSubject(t, p.harness.client.JS(), native.SessionListPrefix+">")
	testnats.CreateKeyValueOn(t, p.harness.client.Conn, &natsgo.KeyValueConfig{Bucket: native.PresenceBucket})
	p.deps.delivery.recipients = &nativeRecipients{client: p.harness.client, clock: p.deps.clk(), delivery: p.deps.consumers, logger: p.harness.config.logger}
}

func (p *sessionConsumerRig) putListEntry(t *testing.T, sessionID, project string, change func(*listentry.List)) {
	t.Helper()
	scope, err := native.EncodeTokenAnswer(native.TokenAnswer{
		Scope: native.RoleScopeNamed, Projects: []string{project}, Owner: "fleet", BindingGeneration: 1,
		OnBehalfOf: "person:fleet@example.com", Member: native.TokenMemberFull,
	})
	if err != nil {
		t.Fatalf("encode the rights of %s: %v", sessionID, err)
	}
	list := listentry.List{ContextID: strings.Repeat("c", 64), ListID: "list-1", Scope: scope, Topics: []string{}, TakenOff: map[string][]string{}}
	if change != nil {
		change(&list)
	}
	header, body, err := listentry.Encode(listentry.Entry{Write: strings.Repeat("a", 32), Count: 1, List: list})
	if err != nil {
		t.Fatalf("encode the list entry of %s: %v", sessionID, err)
	}
	p.putRawListEntry(t, sessionID, header, body)
}

func (p *sessionConsumerRig) putRawListEntry(t *testing.T, sessionID string, header natsgo.Header, body []byte) {
	t.Helper()
	if _, err := p.harness.client.JS().PublishMsg(&natsgo.Msg{Subject: native.SessionListPrefix + sessionID, Header: header, Data: body}, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("store the list entry of %s: %v", sessionID, err)
	}
}

func (p *privateRig) putReadServiceRecord(t *testing.T, record []byte) {
	t.Helper()
	if _, err := p.harness.client.JS().Publish("$KV."+native.PresenceBucket+"."+native.ReadServiceKey, record, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("store the read service's record: %v", err)
	}
}

func (p *sessionConsumerRig) losesTheLog(t *testing.T) {
	t.Helper()
	client, err := bus.Connect([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect a client of its own: %v", err)
	}
	client.Close()
	p.deps.delivery.recipients.client = client
}

func TestADirectMessageReachesASessionOnTheNewPath(t *testing.T) {
	t.Parallel()
	const (
		began, running, replaced, successor = "ses_began_there", "ses_runs_there", "ses_before_clear", "ses_after_clear"
		agent, returned                     = "ses_agent_there", "ses_agent_came_back"
		cleared, continued                  = "ses_agent_before_clear", "ses_agent_after_clear"
		moved, back, movedAgain             = "ses_agent_moved", "ses_agent_back", "ses_agent_moved_again"
		unreadable, unreadableAgent         = "ses_unreadable", "ses_unreadable_agent"
		hidden, marked, markedRuns          = "ses_priv_there", "ses_marked_there", "ses_marked_runs_there"
		movedAlone                          = "ses_agent_known_by_its_move"
		stays, staysOn, staysRuns           = "ses_moved_registered", "ses_after_moved_registered", "ses_moved_registered_runs"
		movesLate                           = "ses_moves_while_held"
		ended, endedBack                    = "ses_agent_path_ended", "ses_agent_back_path_ended"
	)
	relay := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	records := followMoves(t, relay.sessionConsumerRig)
	rig := newPrivateRigWith(t, privateRigOptions{relay: relay})
	rig.readsListEntries(t)

	agents := withLegionAgent(t, rig.deps, legionAgentEntry(agent, "INFRA-301", "implementer"))
	putLegionAgent(t, agents, legionAgentEntry(returned, "INFRA-302", "implementer"))
	putLegionAgent(t, agents, legionAgentEntry(continued, "INFRA-304", "implementer"))
	putLegionAgent(t, agents, legionAgentEntry(unreadableAgent, "INFRA-303", "implementer"))
	putLegionAgent(t, agents, legionAgentEntry(moved, "INFRA-305", "implementer"))
	putLegionAgent(t, agents, legionAgentEntry(back, "INFRA-306", "implementer"))
	putLegionAgent(t, agents, legionAgentEntry(movedAgain, "INFRA-307", "implementer"))
	putLegionAgent(t, agents, legionAgentEntry(movedAlone, "INFRA-308", "implementer"))
	putLegionAgent(t, agents, legionAgentEntry(staysOn, "INFRA-309", "implementer"))
	putLegionAgent(t, agents, legionAgentEntry(ended, "INFRA-310", "implementer"))
	putLegionAgent(t, agents, legionAgentEntry(endedBack, "INFRA-311", "implementer"))
	registerScoped(t, rig.deps.known, "named:INFRA:fleet@example.com", []string{"INFRA"}, agent, returned, unreadableAgent, moved, back, movedAgain, ended, endedBack)
	records.put(t, moved, moveEnded(native.SideNative, false))
	for _, sessionID := range []string{movedAlone, stays, staysRuns} {
		records.put(t, sessionID, moveEnded(native.SideNative, false))
	}
	records.put(t, back, moveEnded(native.SideLegacy, true))
	records.put(t, movedAgain, moveEnded(native.SideLegacy, true))
	records.put(t, endedBack, moveEnded(native.SideLegacy, true))
	records.look(t)
	for _, sessionID := range []string{ended, endedBack} {
		if side := records.delivery.askSide(testwait.Context(t), sessionID, &sessionpath.Told{Path: "ended"}).Side; side != sessionpath.NotOld {
			t.Fatalf("the side of %s, whose path has ended, is %d", sessionID, side)
		}
	}
	records.put(t, movedAgain, moveEnded(native.SideNative, false))
	for sessionID, marks := range map[string]bool{marked: true, markedRuns: true, stays: false, staysRuns: false, movesLate: false} {
		entry := session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, Projects: []string{"INFRA"}, AdmissionToken: sessionID, Delivery: session.DeliveryConsumer, Epoch: "e"}
		if err := rig.deps.sessions.Put(sessionID, entry); err != nil {
			t.Fatal(err)
		}
		if !marks {
			continue
		}
		if err := rig.deps.sessions.MarkServedElsewhere(testwait.Context(t), sessionID, sessionID, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, sessionID := range []string{began, running, successor, agent, marked, markedRuns, continued, back, staysOn, staysRuns, movesLate} {
		rig.putListEntry(t, sessionID, "INFRA", nil)
	}
	for before, after := range map[string]string{replaced: successor, cleared: continued, stays: staysOn} {
		rig.putListEntry(t, before, "INFRA", func(list *listentry.List) {
			list.Topics, list.Handover = nil, &listentry.HandoverTo{To: after, Since: 1, OfList: 1}
		})
	}
	came, left := uint64(1), uint64(2)
	rig.putListEntry(t, returned, "INFRA", func(list *listentry.List) { list.Ended, list.CameBy, list.LeftBy = "move", &came, &left })
	for _, sessionID := range []string{unreadable, unreadableAgent} {
		rig.putRawListEntry(t, sessionID, nil, []byte("{"))
	}
	for _, sessionID := range []string{running, successor, markedRuns, staysRuns, movesLate} {
		if _, err := presence.Write(testwait.Context(t), rig.harness.client.Conn, sessionID, native.Presence{SessionID: sessionID, ClientInstanceID: "process-1"}); err != nil {
			t.Fatalf("write the presence of %s: %v", sessionID, err)
		}
	}
	rig.putReadServiceRecord(t, []byte("{"))
	rig.rebuildRoutes()
	shared := rig.harness.config
	shared.recipients, shared.handoff = rig.deps.delivery.recipients, rig.deps.handoff
	handle := durableTestHandler(t, shared)
	sentBack := func() (count int64) {
		for _, sample := range shared.messagesNAKed.Samples() {
			count += sample.Value
		}
		return count
	}
	acks, err := rig.harness.client.Conn.SubscribeSync(natsgo.NewInbox())
	if err != nil {
		t.Fatal(err)
	}
	waits := func(message *natsgo.RawStreamMsg, try uint64) bool {
		before, copied := sentBack(), ackedDelivery(acks, "listener-box", message.Sequence, try)
		copied.Subject, copied.Header, copied.Data = message.Subject, message.Header, message.Data
		handle(copied)
		return sentBack() > before
	}

	requireConnectedOnly := func(when, target string, want int) {
		t.Helper()
		if only := sendThroughRoutes(t, rig.mux, target, map[string]any{"connected_only": true}); only.status != want {
			t.Errorf("a message to %s that asks for a running agent only is answered %d %s %s, want %d", target, only.status, only.raw, when, want)
		}
	}
	for _, to := range []struct {
		session, state string
		recipientState session.State
		status         int
		stored, handed uint64
		connectedOnly  int
	}{
		{began, sessionStateStopped, session.Gone, http.StatusOK, 1, 0, http.StatusServiceUnavailable},
		{marked, sessionStateStopped, session.Gone, http.StatusOK, 1, 0, http.StatusServiceUnavailable},
		{markedRuns, sessionStateConnected, session.Live, http.StatusOK, 1, 0, http.StatusOK},
		{staysRuns, sessionStateConnected, session.Live, http.StatusOK, 1, 0, http.StatusOK},
		{running, sessionStateConnected, session.Live, http.StatusOK, 1, 0, http.StatusOK},
		{replaced, sessionStateConnected, session.Live, http.StatusOK, 1, 0, http.StatusOK},
		{agent, sessionStateStopped, session.Gone, http.StatusOK, 1, 0, http.StatusServiceUnavailable},
		{cleared, sessionStateStopped, session.Gone, http.StatusOK, 1, 0, http.StatusServiceUnavailable},
		{returned, "", session.Gone, http.StatusOK, 0, 1, http.StatusConflict},
		{moved, sessionStateStopped, session.Gone, http.StatusOK, 1, 0, http.StatusServiceUnavailable},
		{back, "", session.Gone, http.StatusOK, 0, 1, http.StatusConflict},
		{ended, "", session.Gone, http.StatusOK, 0, 1, http.StatusConflict},
		{endedBack, "", session.Gone, http.StatusOK, 0, 1, http.StatusConflict},
		{movedAgain, sessionStateStopped, session.Gone, http.StatusOK, 1, 0, http.StatusServiceUnavailable},
		{unreadable, "", "", http.StatusServiceUnavailable, 0, 0, http.StatusServiceUnavailable},
		{unreadableAgent, sessionStateStopped, session.Gone, http.StatusOK, 1, 0, http.StatusServiceUnavailable},
		{noTarget, string(session.Gone), "", http.StatusNotFound, 0, 0, http.StatusNotFound},
	} {
		subject, woken, named := contracts.LegacyAgentSubject(to.session), 0, to.session
		if to.session == cleared {
			named = continued
		}
		if to.state == sessionStateStopped {
			woken = 1
		}
		holds := func(when string) {
			t.Helper()
			info, err := rig.harness.client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
			if err != nil {
				t.Fatalf("read the stream: %v", err)
			}
			handed, _ := handoffs(t, rig.harness.client, to.session)
			if stored := info.State.Subjects[subject]; stored != to.stored || handed != to.handed {
				t.Errorf("%s the stream holds %d messages for %s and its daemon %d, want %d and %d", when, stored, to.session, handed, to.stored, to.handed)
			}
			awaitNoWakeInFlight(t, rig.deps.wakes)
			wakes := storedWakeCopies(t, rig.harness.client, wakeKindAgent, named)
			if to.stored > 0 && len(wakes[bus.LegionWakeTopic]) != woken {
				t.Errorf("%s the stream holds the wakes %v of %s for the message to %s, want %d", when, wakes, named, to.session, woken)
			}
			if to.session != cleared {
				return
			}
			if old := storedWakeCopies(t, rig.harness.client, wakeKindAgent, cleared); len(old) != 0 || len(wakes[contracts.LegionWakeSubject("infra")]) != 1 {
				t.Errorf("%s the stream holds the wakes %v of %s and %v of %s, want one in the project of the second alone", when, old, cleared, wakes, continued)
			}
		}
		answer := sendThroughRoutes(t, rig.mux, to.session, nil)
		if answer.status != to.status || answer.State != to.state || answer.RecipientState != string(to.recipientState) {
			t.Errorf("a message to %s is answered %d %s, want %d, state %q and recipient state %q", to.session, answer.status, answer.raw, to.status, to.state, to.recipientState)
		}
		holds("after the send")
		if to.stored > 0 {
			message, err := rig.harness.client.JS().GetLastMsg(bus.Stream, subject)
			if err != nil {
				t.Errorf("read the message to %s: %v", to.session, err)
				continue
			}
			if waited := waits(message, 2); waited != (to.session == unreadableAgent) {
				t.Errorf("the listener sends the stored message to %s back to wait: %t, want it only where the path cannot be read", to.session, waited)
			}
			if waits(message, consumerMaxDeliver) {
				t.Errorf("the listener sends the stored message to %s back at its last try", to.session)
			}
			holds("once the listener has handled the stored message")
			var item contracts.Envelope
			if err := json.Unmarshal(message.Data, &item); err != nil {
				t.Fatalf("decode the message to %s: %v", to.session, err)
			}
			if key := bus.MsgIDKey(item).String(); ledgerDelivered(t, shared, key, to.session) != (woken == 1) {
				t.Errorf("the delivery ledger holds the message %s to %s as decided: %t, want %t", key, to.session, woken != 1, woken == 1)
			}
		}
		requireConnectedOnly("while the read service's record cannot be read", to.session, to.connectedOnly)
	}

	storedByDispatch := func(target string) *natsgo.RawStreamMsg {
		t.Helper()
		subject := contracts.LegacyAgentSubject(target)
		item := listenerTestEnvelope(subject, "answer-for-"+target)
		item.Source = "dispatch"
		if _, err := rig.harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item)); err != nil {
			t.Fatalf("store the message for %s: %v", target, err)
		}
		message, err := rig.harness.client.JS().GetLastMsg(bus.Stream, subject)
		if err != nil {
			t.Fatalf("read the message for %s: %v", target, err)
		}
		return message
	}
	wakesOf := func(sessionID string) int {
		t.Helper()
		awaitNoWakeInFlight(t, rig.deps.wakes)
		return len(storedWakeCopies(t, rig.harness.client, wakeKindAgent, sessionID)[bus.LegionWakeTopic])
	}
	if waits(storedByDispatch(stays), 1) {
		t.Errorf("the listener holds the message that Dispatch stored for %s, which has moved", stays)
	}
	if old, next := wakesOf(stays), wakesOf(staysOn); old != 0 || next != 1 {
		t.Errorf("a message that Dispatch stored for %s wakes it %d times and %s, as which it goes on, %d times, want the second once", stays, old, staysOn, next)
	}
	held := storedByDispatch(movesLate)
	if !waits(held, 1) {
		t.Errorf("the listener does not hold the message for %s, whose consumer on the old path still serves it", movesLate)
	}
	records.put(t, movesLate, moveEnded(native.SideNative, false))
	records.delivery.refreshSide(testwait.Context(t), movesLate)
	if waits(held, 2) {
		t.Errorf("the listener goes on holding the message for %s, which has moved meanwhile", movesLate)
	}
	if woken := wakesOf(movesLate); woken != 0 {
		t.Errorf("the message that waited while %s moved wakes it %d times, though it runs", movesLate, woken)
	}

	now := time.Now()
	serves, err := native.EncodeReadServiceRecord(native.ReadServiceRecord{Since: now.Add(-time.Hour), Previous: now.Add(-time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	rig.putReadServiceRecord(t, serves)
	for _, sessionID := range []string{began, agent} {
		requireConnectedOnly("while the read service runs", sessionID, http.StatusConflict)
	}
	rig.deps.delivery.recipients.clock = clocktest.WithNow(clock.Real(), func() time.Time { return time.Now().Add(session.LiveWindow + time.Minute) })
	requireConnectedOnly("once its presence and the read service's record are old", running, http.StatusServiceUnavailable)

	rig.putListEntry(t, hidden, "PRIV", nil)
	outsider, insider := rig.namedToken(privIntruder, "INFRA"), rig.personToken(privIntruder, "INFRA", "PRIV")
	requireStatus(t, rig.subscribe(t, outsider, privIntruder), http.StatusOK, "the sender's registration")
	rig.makePrivate(t, "PRIV")
	send := func(token, target string) (int, string) {
		answer := rig.call(t, http.MethodPost, token, sendRoute, fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for the target"}`, target, privIntruder))
		return answer.Code, strings.ReplaceAll(answer.Body.String(), target, "<id>")
	}
	missingStatus, missing := send(outsider, noTarget)
	for _, target := range []string{hidden, movedAlone} {
		if status, answer := send(outsider, target); status != missingStatus || answer != missing {
			t.Errorf("a message to %s, which its sender may not see or nobody can place, is answered %d %s, want the answer of an unknown one, %d %s", target, status, answer, missingStatus, missing)
		}
	}
	if handed, _ := handoffs(t, rig.harness.client, movedAlone); handed != 0 {
		t.Errorf("the daemon was handed %d messages for an agent that the record of its move places on the new path, want none", handed)
	}
	if status, answer := send(insider, hidden); status != http.StatusOK {
		t.Errorf("a message to the same session from a sender that may see it is answered %d %s, want 200", status, answer)
	}
}

func TestAMessageToASessionOnTheNewPathNamesItsSenderAsOnTheOldPath(t *testing.T) {
	t.Parallel()
	const sender, old, there = "ses_names_its_sender", "ses_named_to_old", "ses_named_to_there"
	rig := newPrivateRig(t)
	rig.readsListEntries(t)
	rig.putListEntry(t, there, "INFRA", nil)
	rig.rebuildRoutes()
	token := rig.namedToken(sender, "INFRA")
	requireStatus(t, rig.subscribe(t, token, sender), http.StatusOK, "the sender's registration")
	requireStatus(t, rig.subscribe(t, rig.namedToken(old, "INFRA"), old), http.StatusOK, "the registration on the old path")
	senderTo := func(target string) *contracts.EnvelopeSender {
		t.Helper()
		requireStatus(t, rig.call(t, http.MethodPost, token, sendRoute, fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for the target"}`, target, sender)), http.StatusOK, "the send to "+target)
		stored, err := rig.harness.client.JS().GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(target))
		if err != nil {
			t.Fatalf("read the message to %s: %v", target, err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(stored.Data, &item); err != nil {
			t.Fatalf("decode the message to %s: %v", target, err)
		}
		return item.Sender
	}
	want := senderTo(old)
	if want == nil || want.SessionID != sender || want.Machine == "" {
		t.Fatalf("control: the message on the old path names the sender %+v, want %s with its machine", want, sender)
	}
	if got := senderTo(there); !reflect.DeepEqual(got, want) {
		t.Errorf("the message on the new path names the sender %+v, want %+v", got, want)
	}
}

func TestASendToASessionOnTheNewPathTakesItsProjectFromItsListEntry(t *testing.T) {
	t.Parallel()
	const agent, issue, role = "ses_agent_listed_elsewhere", "PRIV-7", "implementer"
	rig := newPrivateRig(t)
	rig.readsListEntries(t)
	entry := legionAgentEntry(agent, issue, role)
	entry.LegionProject, entry.RoleToken = "priv", legionclaim.RoleToken("priv", issue, role)
	withLegionAgent(t, rig.deps, entry)
	rig.putListEntry(t, agent, "INFRA", nil)
	rig.rebuildRoutes()
	outsider := rig.namedToken(privIntruder, "INFRA")
	requireStatus(t, rig.subscribe(t, outsider, privIntruder), http.StatusOK, "the sender's registration")
	rig.makePrivate(t, "PRIV")
	answer := rig.call(t, http.MethodPost, outsider, sendRoute, fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for the target"}`, agent, privIntruder))
	requireStatus(t, answer, http.StatusOK, "the send to a session of INFRA whose Legion agent is recorded in PRIV")
}

func TestAMessageToASessionOnTheNewPathProbesNoRelay(t *testing.T) {
	t.Parallel()
	const running, stopped = "ses_unprobed_runs_there", "ses_unprobed_stopped_there"
	rig := newEndpointsRig(t)
	rig.readsListEntries(t)
	for _, sessionID := range []string{running, stopped} {
		recordKnown(t, rig.known, session.KnownSession{SessionID: sessionID, Principal: "person:fleet@example.com"})
		rig.putListEntry(t, sessionID, "INFRA", nil)
	}
	if _, err := presence.Write(testwait.Context(t), rig.harness.client.Conn, running, native.Presence{SessionID: running, ClientInstanceID: "process-1"}); err != nil {
		t.Fatalf("write the presence of %s: %v", running, err)
	}
	var probes atomic.Int64
	rig.deps.probeRequest = func(context.Context, string, string, natsgo.Header) (*natsgo.Msg, error) {
		probes.Add(1)
		return nil, fmt.Errorf("bus: %w: %w", bus.ErrReconnecting, context.DeadlineExceeded)
	}
	rig.serve(t)
	for sessionID, state := range map[string]string{running: sessionStateConnected, stopped: sessionStateStopped} {
		if answer := rig.resolve(t, resolveRequest(dispatchItem(sessionID), sessionID)); answer["outcome"] != state {
			t.Errorf("the resolve for %s answers %v, want %s", sessionID, answer, state)
		}
		if answer := rig.send(t, sessionID, nil); answer.status != http.StatusOK || answer.State != state {
			t.Errorf("the send to %s is answered %d %s, want 200 %s", sessionID, answer.status, answer.raw, state)
		}
	}
	if probed := probes.Load(); probed != 0 {
		t.Errorf("the listener probed a relay %d times for sessions on the new path, want none", probed)
	}
}

func TestAnEdgeListenerAnswersForAHiddenSessionAsForNone(t *testing.T) {
	t.Parallel()
	const sender, hidden = "ses_edge_sender", "ses_edge_hidden"
	rig := newEdgeRigServing(t, []string{"INFRA"})
	rig.readsListEntries(t)
	rig.placeElsewhere(t, hidden, "PRIV")
	token := rig.namedToken(sender, "INFRA")
	requireStatus(t, rig.subscribe(t, token, sender), http.StatusOK, "the sender's registration")
	compare := func(when string, want int) {
		t.Helper()
		answers := map[string]string{}
		for _, target := range []string{hidden, noTarget} {
			got := rig.call(t, http.MethodPost, token, sendRoute, fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for the target"}`, target, sender))
			answers[target] = fmt.Sprintf("%d %s", got.Code, strings.ReplaceAll(got.Body.String(), target, "<id>"))
		}
		if answers[hidden] != answers[noTarget] || !strings.HasPrefix(answers[hidden], fmt.Sprint(want)) {
			t.Errorf("%s, a send to a hidden session is answered %s and one to an unknown session %s, want %d for both", when, answers[hidden], answers[noTarget], want)
		}
	}
	compare("while the log answers", http.StatusNotFound)
	rig.losesTheLog(t)
	compare("while the log does not answer", http.StatusServiceUnavailable)
}
