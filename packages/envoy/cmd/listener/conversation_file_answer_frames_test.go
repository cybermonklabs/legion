package main

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// conversationFileAnswerFixture is the copy Dispatch's outbox sends the asker of an answer on an
// ask of a file an agent's conversation holds, but for its ids and times; the outbox's
// TestAnAnswerOnAConversationsFileNamingARoleNoSessionHoldsEndsInItsRecordAlone holds it.
const conversationFileAnswerFixture = "../../../contracts/fixtures/dispatch-events/conversation-file-answer.json"

// conversationFileAsker is the session that asked in conversationFileAnswerFixture.
const conversationFileAsker = "session-asker"

// conversationFileAnswer is conversationFileAnswerFixture under topic, with edit applied to its
// event, the event's ask and the ask's author first.
func conversationFileAnswer(t *testing.T, topic string, edit func(event, ask, author map[string]any)) []byte {
	t.Helper()
	data, err := os.ReadFile(conversationFileAnswerFixture)
	if err != nil {
		t.Fatal(err)
	}
	var envelope map[string]any
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatal(err)
	}
	var event map[string]any
	if err := json.Unmarshal([]byte(envelope["payload"].(string)), &event); err != nil {
		t.Fatal(err)
	}
	ask := event["payload"].(map[string]any)
	if edit != nil {
		edit(event, ask, ask["author"].(map[string]any))
	}
	payload, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	envelope["payload"], envelope["topic"] = string(payload), topic
	framed, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	return framed
}

type conversationFileAnswerRow struct {
	name, reader, subject, topic string
	edit                         func(event, ask, author map[string]any)
	action                       frameAction
	reason                       string
}

// conversationFileAnswerRows are the copies of the answer each listener judges: the asker's on its
// own subject, and on Dispatch's form of it under its own agent subject as a direct message's copy
// there is, pass; the same copy read by another session on that session's subject or form, an ask
// another session or a person wrote on the asker's own subject, the copy on a role lane, and a copy
// whose ask names an issue are withheld as no project's; an event of a project the reader may not
// see is withheld as that project's (withheldProject).
func conversationFileAnswerRows(t *testing.T, project, withheldProject string) []conversationFileAnswerRow {
	own := contracts.LegacyAgentSubject(conversationFileAsker)
	other := contracts.LegacyAgentSubject(payloadSession)
	lane := contracts.RoleTopicPrefix + "reviewer"
	return []conversationFileAnswerRow{
		{"the asker's copy on its own subject", conversationFileAsker, own, own, nil, framePass, ""},
		{"the asker's copy on Dispatch's form of its subject", conversationFileAsker, formSubject(t, contracts.NoProject, conversationFileAsker), own, nil, framePass, ""},
		{"the copy read by another session on its own subject", payloadSession, other, other, nil, frameDrop, withheldDispatchProjectUnread},
		{"the copy read by another session on Dispatch's form of its subject", payloadSession, formSubject(t, contracts.NoProject, payloadSession), other, nil, frameDrop, withheldDispatchProjectUnread},
		{"an ask of another author, on the reader's own subject", conversationFileAsker, own, own,
			func(_, _, author map[string]any) { author["id"] = payloadSession }, frameDrop, withheldDispatchProjectUnread},
		{"an ask a person wrote under the reader's id, on the reader's own subject", conversationFileAsker, own, own,
			func(_, _, author map[string]any) { author["kind"] = "user" }, frameDrop, withheldDispatchProjectUnread},
		{"the asker's copy on a role lane", conversationFileAsker, lane, lane, nil, frameDrop, withheldDispatchProjectUnread},
		{"an ask that names an issue", conversationFileAsker, own, own,
			func(_, ask, _ map[string]any) { ask["issue_key"] = project + "-1" }, frameDrop, withheldDispatchProjectUnread},
		{"an event of a project the reader may not see", conversationFileAsker, own, own,
			func(event, _, _ map[string]any) { event["project"] = project }, frameDrop, withheldProject},
	}
}

// A listener that serves only named projects delivers an answer on an ask of a file an agent's
// conversation holds, which names no project, to the session that asked, on its own subject or
// Dispatch's form of it, and on no other subject and to no other session.
func TestAnEdgeGivesAnAnswerOnAConversationsFileToItsAskerAlone(t *testing.T) {
	t.Parallel()
	for _, row := range conversationFileAnswerRows(t, "SECRET", withheldProjectNotHeld) {
		data := conversationFileAnswer(t, row.topic, row.edit)
		if got := edgeFrameVerdict(nil, []string{"PRIV"}, storedScope(row.reader, row.subject, data)); got.action != row.action || got.reason != row.reason {
			t.Errorf("%s: action %d (%q), want %d (%q)", row.name, got.action, got.reason, row.action, row.reason)
		}
	}
}

// A listener, for a session registered with a broker token while a private project exists that the
// token does not name, delivers an answer on an ask of a file an agent's conversation holds to the
// session that asked alone, as an edge does.
func TestAPrivateProjectsListenerGivesAnAnswerOnAConversationsFileToItsAskerAlone(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	for _, sessionID := range []string{conversationFileAsker, payloadSession} {
		if err := rig.deps.sessions.Put(sessionID, session.SessionEntry{MachineID: "test-machine", Projects: []string{"INFRA"}, BrokerToken: true}); err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, "the registry's copy of "+sessionID, func() bool {
			entry, err := rig.deps.sessions.Get(sessionID)
			return err == nil && entry.BrokerToken
		})
	}
	relays := &sessionRelays{sessions: rig.deps.sessions, private: listedCopy("PRIV")}
	for _, row := range conversationFileAnswerRows(t, "PRIV", withheldPrivateProject) {
		data := conversationFileAnswer(t, row.topic, row.edit)
		if got := relays.privateWithholds(row.reader, bus.SessionMessage{Subject: row.subject, Data: data}); got.action != row.action || got.reason != row.reason {
			t.Errorf("%s: action %d (%q), want %d (%q)", row.name, got.action, got.reason, row.action, row.reason)
		}
	}
}
