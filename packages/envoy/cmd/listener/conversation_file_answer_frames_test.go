package main

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

const conversationFileAnswerFixture = "../../../contracts/fixtures/dispatch-events/conversation-file-answer.json"

const conversationFileAsker = "session-asker"

const conversationFileAskerPrefix = "session-ask"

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

func conversationFileAnswerRows(t *testing.T, project, withheldProject string) []conversationFileAnswerRow {
	own := contracts.LegacyAgentSubject(conversationFileAsker)
	other := contracts.LegacyAgentSubject(payloadSession)
	prefix := contracts.LegacyAgentSubject(conversationFileAskerPrefix)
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
		{"an ask by a session whose id begins the reader's", conversationFileAsker, own, own,
			func(_, _, author map[string]any) { author["id"] = conversationFileAskerPrefix }, frameDrop, withheldDispatchProjectUnread},
		{"the copy read by a session whose id begins the asker's, on its own subject", conversationFileAskerPrefix, prefix, prefix, nil, frameDrop, withheldDispatchProjectUnread},
		{"an event whose issue_key is no issue's key", conversationFileAsker, own, own,
			func(event, _, _ map[string]any) { event["issue_key"] = "pub" }, frameDrop, withheldDispatchProjectUnread},
		{"an ask.opened on the file", conversationFileAsker, own, own,
			func(event, _, _ map[string]any) { event["type"] = "ask.opened" }, frameDrop, withheldDispatchProjectUnread},
		{"an ask on another file than the event's", conversationFileAsker, own, own,
			func(_, ask, _ map[string]any) { ask["artifact_id"] = "00000000-0000-4000-8000-000000000099" }, frameDrop, withheldDispatchProjectUnread},
		{"an event with a key no answer's event carries", conversationFileAsker, own, own,
			func(event, _, _ map[string]any) { event["pinned"] = true }, frameDrop, withheldDispatchProjectUnread},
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
	for _, sessionID := range []string{conversationFileAsker, conversationFileAskerPrefix, payloadSession} {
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

func conversationFileAnswerEnvelope(t *testing.T, topic, asker string) contracts.Envelope {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(conversationFileAnswer(t, topic, func(_, _, author map[string]any) { author["id"] = asker }), &item); err != nil {
		t.Fatal(err)
	}
	item.EventID = id.New()
	item.DedupeKey = "dispatch-" + item.EventID
	return item
}

// The asker's copy of an answer on an ask of a file an agent's conversation holds, handed over by
// the listener to the session that replaced the asker, reaches that session through a shared
// listener's relay and an edge listener's relay socket, as a person's direct message does.
func TestAnAnswerOnAConversationsFileHandedOverReachesTheSessionThatReplacedTheAsker(t *testing.T) {
	t.Parallel()
	const replaced, successor, third = "ses_cf_replaced", "ses_cf_successor", "ses_cf_third"
	before, own := contracts.LegacyAgentSubject(replaced), contracts.LegacyAgentSubject(successor)
	rows := []struct {
		name     string
		withheld string
		store    func(t *testing.T, route handedRoute) string
	}{
		{"the asker's answer handed over to the session that replaced it", "", func(t *testing.T, route handedRoute) string {
			item := conversationFileAnswerEnvelope(t, before, replaced)
			route.handOver(t, replaced, successor, route.store(t, before, item, ""))
			return item.EventID
		}},
		{"an answer to a third session's ask, handed over", withheldDispatchProjectUnread, func(t *testing.T, route handedRoute) string {
			item := conversationFileAnswerEnvelope(t, before, third)
			route.handOver(t, replaced, successor, route.store(t, before, item, ""))
			return item.EventID
		}},
		{"the replaced asker's answer on the successor's subject with no origin", withheldDispatchProjectUnread, func(t *testing.T, route handedRoute) string {
			item := conversationFileAnswerEnvelope(t, own, replaced)
			route.store(t, own, item, "")
			return item.EventID
		}},
	}
	for _, through := range []struct {
		name string
		open func(*testing.T, string) handedRoute
	}{{"a shared listener's relay", throughTheSharedRelay}, {"an edge listener's relay socket", throughTheEdgeSocket}} {
		t.Run(through.name, func(t *testing.T) {
			t.Parallel()
			for _, row := range rows {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					route := through.open(t, successor)
					eventID := row.store(t, route)
					marker := route.mark(t)
					next := route.next(t)
					if shown := next == eventID; shown != (row.withheld == "") {
						t.Fatalf("the successor's next message is %s; the handed answer %s shown = %t, want withheld %q (marker %s)", next, eventID, shown, row.withheld, marker)
					}
					if row.withheld == "" {
						next = route.next(t)
					}
					if next != marker {
						t.Fatalf("the successor's message after it is %s, want the marker %s", next, marker)
					}
					if count := route.withheld(row.withheld); row.withheld != "" && count != 1 {
						t.Errorf("the relay counts %v frames withheld for %s, want 1", count, row.withheld)
					}
				})
			}
		})
	}
}
