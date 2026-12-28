package api

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestNoWayOutShowsThePreviewOfAHiddenMessage answers a message that only a member of HIDDEN sees, without a quote. The event of
// the answer holds the first words of the answered message (reply_body). Each way that this server sends the event out leaves
// them out for a reader who does not see that message, and sends the rest. So it does with the message's id in the event of a
// rewrite that read an agent's answer. The control in each case is a reader who sees the message.
func TestNoWayOutShowsThePreviewOfAHiddenMessage(t *testing.T) {
	t.Parallel()
	const preview, answer, rewritten = "The vault opens at noon", "Understood, thank you", "Shall the door stay open?"
	f, project := newProjectEventFixture(t, nil)
	issue := createdIssue(t, "file the issue", f.send(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": "An issue with an answer", "force": true}, accessOwner)).Key
	answered := uuid.NewString()
	seedExec(t, f.database, "write the message of a hidden agent", `insert into messages (id, author, body, target)
		values ($1::uuid, '{"kind": "session", "id": "an-agent-of-the-vault", "project": "HIDDEN"}', $2, 'session:an-agent')`, answered, preview)
	server := httptest.NewServer(f.handler)
	testcleanup.Add(t, server.Close)
	dial := func(login string) *socketClient {
		t.Helper()
		return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=reply-preview-test", asUser(login)).
			servedBy(f.database).read()
	}
	frame := func(client *socketClient, id int64) []byte {
		t.Helper()
		for {
			arrived := horizontest.WaitInProcess(t, "the event of the answer", client.arrival(), f.database)
			if arrived.ended {
				t.Fatalf("the socket ended before the event of the answer: %v", arrived.err)
			}
			sent, ok := decodeSocketFrame(t, arrived.data).(LiveEventFrame)
			if !ok {
				t.Fatalf("the feed sent %s, want an event", arrived.data)
			}
			var event feedEvent
			if err := json.Unmarshal(sent.Event, &event); err != nil {
				t.Fatal(err)
			}
			if event.ID == id {
				return arrived.data
			}
		}
	}
	readers := map[string]bool{accessOwner: true, accessFull: false, accessRestricted: false}
	live := map[string]*socketClient{}
	requireNoLiveFeed(t, server, asUser(accessRestricted))
	for login := range readers {
		if login == accessRestricted {
			continue
		}
		live[login] = dial(login)
		subscribeEvents(t, live[login], "events", nil)
	}
	since := eventHead(t, f.database)
	asker := map[string]any{"kind": "session", "id": "an-agent-of-the-vault", "project": "HIDDEN"}
	events := []struct {
		kind, shows, hides string
		payload            map[string]any
		id                 int64
	}{
		{kind: "message.created", shows: answer, hides: preview, payload: map[string]any{
			"id": uuid.NewString(), "issue_key": issue, "body": answer, "in_reply_to": answered, "reply_body": preview}},
		{kind: "ask.edited", shows: rewritten, hides: `"question_message"`, payload: map[string]any{
			"id": uuid.NewString(), "issue_key": issue, "question": rewritten, "author": asker,
			"rewrite": map[string]any{"by": model.RewriteByPerson, "reason": "", "agent_answer": true, "question_message": answered}}},
	}
	for index, event := range events {
		payload, err := json.Marshal(event.payload)
		if err != nil {
			t.Fatal(err)
		}
		events[index].id = f.appendEvents(t, model.Event{IssueKey: &issue, Type: event.kind, Actor: model.Actor{Kind: "user", ID: accessOwner}, Payload: json.RawMessage(payload)})[0]
	}

	for login, sees := range readers {
		var replay *socketClient
		if live[login] != nil {
			replay = dial(login)
			if start := subscribeEventsStart(t, replay, "events", &since); !start.ReplayComplete {
				t.Fatalf("the replay to %s left out events: %+v", login, start)
			}
		}
		lists := map[string][]byte{}
		for _, path := range []string{"/api/v1/events/log", "/api/v2/events", "/api/v1/issues/" + issue + "/events", "/api/v2/issues/" + issue + "/events"} {
			response := f.send(t, http.MethodGet, path, nil, login)
			requireTaken(t, path+" as "+login, response, http.StatusOK)
			lists[path] = response.Body.Bytes()
		}
		for _, event := range events {
			ways := maps.Clone(lists)
			if replay != nil {
				ways["the live socket"] = frame(live[login], event.id)
				ways["the replay"] = frame(replay, event.id)
			}
			for way, sent := range ways {
				if !bytes.Contains(sent, []byte(event.shows)) {
					t.Errorf("%s does not send %s the %s with %q, so it proves nothing: %s", way, login, event.kind, event.shows, sent)
				}
				if shown := bytes.Contains(sent, []byte(event.hides)); shown != sees {
					t.Errorf("%s shows %s %s in the %s: %t, want %t: %s", way, login, event.hides, event.kind, shown, sees, sent)
				}
				if !sees && bytes.Contains(sent, []byte(answered)) {
					t.Errorf("%s names the hidden message to %s: %s", way, login, sent)
				}
			}
		}
	}
}
