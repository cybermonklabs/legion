package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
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

func recipientRoute(sessionID string) string {
	return "/v1/registry/" + sessionID + "?view=" + listenerwire.RecipientView
}

func recipientThrough(t *testing.T, mux http.Handler, sessionID string) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, recipientRoute(sessionID), nil))
	var recipient listenerwire.Recipient
	if err := json.Unmarshal(recorder.Body.Bytes(), &recipient); err != nil {
		t.Fatalf("decode the recipient %s: %v", sessionID, err)
	}
	read := fmt.Sprintf("%d %s", recorder.Code, recipient.State)
	if recipient.Handoff {
		read += ", handed on"
	}
	return read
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
		movesLate, hiddenBefore             = "ses_moves_while_held", "ses_priv_before"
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
	registerScoped(t, rig.deps.known, "named:INFRA:fleet@example.com", []string{"INFRA"}, agent, returned, unreadableAgent, moved, back, movedAgain)
	records.put(t, moved, moveEnded(native.SideNative, false))
	for _, sessionID := range []string{movedAlone, stays, staysRuns} {
		records.put(t, sessionID, moveEnded(native.SideNative, false))
	}
	records.put(t, back, moveEnded(native.SideLegacy, true))
	records.put(t, movedAgain, moveEnded(native.SideLegacy, true))
	records.look(t)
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
		recipient      string
	}{
		{began, sessionStateStopped, session.Gone, http.StatusOK, 1, 0, http.StatusServiceUnavailable, "200 stopped"},
		{marked, sessionStateStopped, session.Gone, http.StatusOK, 1, 0, http.StatusServiceUnavailable, "200 stopped"},
		{markedRuns, sessionStateConnected, session.Live, http.StatusOK, 1, 0, http.StatusOK, "200 live"},
		{staysRuns, sessionStateConnected, session.Live, http.StatusOK, 1, 0, http.StatusOK, "200 live"},
		{running, sessionStateConnected, session.Live, http.StatusOK, 1, 0, http.StatusOK, "200 live"},
		{replaced, sessionStateConnected, session.Live, http.StatusOK, 1, 0, http.StatusOK, "200 live"},
		{agent, sessionStateStopped, session.Gone, http.StatusOK, 1, 0, http.StatusServiceUnavailable, "200 stopped"},
		{cleared, sessionStateStopped, session.Gone, http.StatusOK, 1, 0, http.StatusServiceUnavailable, "200 stopped"},
		{returned, "", session.Gone, http.StatusOK, 0, 1, http.StatusConflict, "200 stopped, handed on"},
		{moved, sessionStateStopped, session.Gone, http.StatusOK, 1, 0, http.StatusServiceUnavailable, "200 stopped"},
		{back, "", session.Gone, http.StatusOK, 0, 1, http.StatusConflict, "200 stopped, handed on"},
		{movedAgain, sessionStateStopped, session.Gone, http.StatusOK, 1, 0, http.StatusServiceUnavailable, "200 stopped"},
		{unreadable, "", "", http.StatusServiceUnavailable, 0, 0, http.StatusServiceUnavailable, "503 "},
		{unreadableAgent, sessionStateStopped, session.Gone, http.StatusOK, 1, 0, http.StatusServiceUnavailable, "200 stopped"},
		{noTarget, string(session.Gone), "", http.StatusNotFound, 0, 0, http.StatusNotFound, "200 unknown"},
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
		if got := recipientThrough(t, rig.mux, to.session); got != to.recipient {
			t.Errorf("before the send the recipient %s reads %q, want %q", to.session, got, to.recipient)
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
	for parent, want := range map[string]struct {
		status int
		stored uint64
	}{running: {http.StatusOK, 1}, began: {http.StatusConflict, 0}, unreadable: {http.StatusServiceUnavailable, 0}, noTarget: {http.StatusNotFound, 0}} {
		child := taskSubagentOf(parent)
		subject := contracts.LegacyAgentSubject(child)
		answer := sendThroughRoutes(t, rig.mux, child, nil)
		info, err := rig.harness.client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
		if err != nil {
			t.Fatalf("read the stream: %v", err)
		}
		if stored := info.State.Subjects[subject]; answer.status != want.status || stored != want.stored {
			t.Errorf("a message to a subagent of %s is answered %d %s and stored %d times, want %d and %d", parent, answer.status, answer.raw, stored, want.status, want.stored)
		}
		if woken := wakesOf(child); woken != 0 {
			t.Errorf("a message to a subagent of %s wakes it %d times, want none", parent, woken)
		}
	}
	before, _ := handoffs(t, rig.harness.client, returned)
	for parent, want := range map[string]int{running: http.StatusOK, "ses_never_there": http.StatusForbidden} {
		answer := rig.call(t, http.MethodPost, rig.namedToken(parent, "INFRA"), sendRoute, fmt.Sprintf(
			`{"target_session":%q,"source_session":%q,"message":"from a subagent"}`, returned, taskSubagentOf(parent)))
		requireStatus(t, answer, want, "a message to an agent of Legion from a subagent of "+parent)
	}
	if handed, last := handoffs(t, rig.harness.client, returned); handed != before+1 || !strings.Contains(string(last), taskSubagentOf(running)) {
		t.Errorf("the daemon of %s holds %d messages, the last %s, want %d and the last one from the subagent of %s", returned, handed, last, before+1, running)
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
	reads := func(token, target string) string {
		answer := rig.call(t, http.MethodGet, token, recipientRoute(target), "")
		return fmt.Sprintf("%d %s", answer.Code, strings.ReplaceAll(answer.Body.String(), target, "<id>"))
	}
	unknown := reads(outsider, noTarget)
	if got := reads(outsider, hidden); got != unknown {
		t.Errorf("a recipient that the sender may not see reads %s, want what an unknown one reads, %s", got, unknown)
	}
	for token, want := range map[string]string{outsider: privIntruder, insider: hidden} {
		if got := reads(token, want); got == unknown || !strings.HasPrefix(got, "200 ") {
			t.Errorf("the recipient %s, which the sender may see, reads %s", want, got)
		}
	}
	missingStatus, missing := send(outsider, noTarget)
	for _, target := range []string{hidden, movedAlone} {
		if status, answer := send(outsider, target); status != missingStatus || answer != missing {
			t.Errorf("a message to %s, which its sender may not see or nobody can place, is answered %d %s, want the answer of an unknown one, %d %s", target, status, answer, missingStatus, missing)
		}
	}
	rig.placeElsewhere(t, hiddenBefore, "PRIV")
	for _, target := range []string{hidden, hiddenBefore, noTarget} {
		if status, answer := send(outsider, taskSubagentOf(target)); status != missingStatus || answer != missing {
			t.Errorf("a message to a subagent of %s is answered %d %s, want the answer of an unknown session, %d %s", target, status, answer, missingStatus, missing)
		}
		invented := sendThroughRoutes(t, rig.mux, running, map[string]any{"source_session": taskSubagentOf(target)})
		if invented.status != http.StatusForbidden || !strings.Contains(invented.raw, "has not registered this task subagent address") {
			t.Errorf("a caller without a token that sends as a subagent of %s is answered %d %s, want the 403 of an address that nobody registered", target, invented.status, invented.raw)
		}
	}
	if handed, _ := handoffs(t, rig.harness.client, movedAlone); handed != 0 {
		t.Errorf("the daemon was handed %d messages for an agent that the record of its move places on the new path, want none", handed)
	}
	if status, answer := send(insider, hidden); status != http.StatusOK {
		t.Errorf("a message to the same session from a sender that may see it is answered %d %s, want 200", status, answer)
	}
	rig.losesTheLog(t)
	rig.rebuildRoutes()
	if answer := sendThroughRoutes(t, rig.mux, taskSubagentOf(staysRuns), nil); answer.status != http.StatusServiceUnavailable {
		t.Errorf("a message to a subagent of %s, which moved and is still registered, is answered %d %s while the log does not answer, want 503", staysRuns, answer.status, answer.raw)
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
			view := rig.call(t, http.MethodGet, token, recipientRoute(target), "")
			answers[target] = fmt.Sprintf("%d %s, and its view %d %s", got.Code, strings.ReplaceAll(got.Body.String(), target, "<id>"),
				view.Code, strings.ReplaceAll(view.Body.String(), target, "<id>"))
		}
		if answers[hidden] != answers[noTarget] || !strings.HasPrefix(answers[hidden], fmt.Sprint(want)) {
			t.Errorf("%s, a send to a hidden session is answered %s and one to an unknown session %s, want %d for both", when, answers[hidden], answers[noTarget], want)
		}
	}
	compare("while the log answers", http.StatusNotFound)
	rig.losesTheLog(t)
	compare("while the log does not answer", http.StatusServiceUnavailable)
}
