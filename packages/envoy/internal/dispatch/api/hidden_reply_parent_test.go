package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAReplyWhoseParentIsHiddenNamesNoParent(t *testing.T) {
	t.Parallel()
	const (
		path       = "/api/v1/agents/" + recipientInOpen + "/messages"
		parentText = "The vault's build passed."
	)
	broker := newCanonicalUseBroker(t)
	rig := newMessageRecipientRig(t, messageRecipientOptions{broker: broker, relay: true})
	seedExec(t, rig.database, "a session with no use from before the records", `update agent_sessions set session_use_times = '{}' where id = $1`, recipientInOpen)
	if err := storetest.UseSession(t.Context(), rig.database, recipientInOpen, "", "OPEN"); err != nil {
		t.Fatalf("record a use of the session: %v", err)
	}
	caller := newBrokerCaller(t)
	worker := liveNamedToken(caller.jkt)
	worker.Session, worker.Person, worker.Projects = recipientInOpen, recipientInsider, []string{"OPEN"}
	broker.Says("the-worker", worker)
	before := eventHead(t, rig.database)
	live := map[string]*socketClient{}
	for _, login := range []string{recipientOutside, recipientInsider} {
		live[login] = rig.dialBuild(t, "dev", asUser(login))
		subscribeEvents(t, live[login], "events", nil)
	}

	asked := requireCreatedMessage(t, rig.person(recipientElsewhere).send(t, http.MethodPost, path, map[string]any{"body": "Did the build pass?", "delivery": "btw"})).ID
	awaitRelayAndOutboxIdle(t, rig.database)
	answered := httptest.NewRecorder()
	rig.handler.ServeHTTP(answered, caller.presenting(t, http.MethodPost, "/api/v1/messages/"+asked+"/reply", "the-worker", map[string]any{
		"actor": map[string]any{"kind": "session", "id": recipientInOpen}, "attempt": 1, "body": parentText,
	}))
	parent := requireCreatedMessage(t, answered).ID
	if err := pgx.BeginFunc(t.Context(), rig.database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `update messages set target_project_keys = array['VAULT'] where id = $1::uuid`, parent)
		return err
	}); err != nil {
		t.Fatalf("give the worker's message the project VAULT: %v", err)
	}
	reply := requireCreatedMessage(t, rig.person(recipientInsider).send(t, http.MethodPost, path, map[string]any{
		"body": "Then close dispatch://" + rig.issue + ".", "delivery": "btw", "in_reply_to": parent,
	})).ID
	if hidden := rig.person(recipientOutside).send(t, http.MethodGet, "/api/v1/messages/"+parent, nil); hidden.Code != http.StatusNotFound {
		t.Fatalf("an outsider reads the worker's message: %d %s", hidden.Code, hidden.Body.String())
	}

	createdEvent := func(t *testing.T, client *socketClient, message string) string {
		t.Helper()
		for {
			if _, event := eventOfType(t, client, "events", "message.answered"); strings.Contains(string(event.Payload), `"id":"`+message+`"`) {
				return string(event.Payload)
			}
		}
	}
	places := []struct {
		name string
		read func(t *testing.T, login string, viewer model.Viewer) string
	}{
		{"its answer", func(t *testing.T, login string, _ model.Viewer) string {
			return readingOf(rig.person(login).send(t, http.MethodGet, "/api/v1/messages/"+reply, nil))
		}},
		{"its answer at v2", func(t *testing.T, login string, _ model.Viewer) string {
			return readingOf(rig.person(login).send(t, http.MethodGet, "/api/v2/messages/"+reply, nil))
		}},
		{"its live event", func(t *testing.T, login string, _ model.Viewer) string { return createdEvent(t, live[login], reply) }},
		{"its replayed event", func(t *testing.T, login string, _ model.Viewer) string {
			client := rig.dialBuild(t, "dev", asUser(login))
			subscribeEvents(t, client, "events", &before)
			return createdEvent(t, client, reply)
		}},
		{"its frame", func(t *testing.T, _ string, viewer model.Viewer) string {
			item := contracts.Envelope{Source: "dispatch", EventID: "dispatch-1", InReplyTo: parent}
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select jsonb_build_object('id', id, 'type', type, 'issue_key', issue_key, 'project', '', 'actor', actor, 'payload', payload)::text
				from events where type = 'message.answered' and payload->>'id' = $1
			`, reply).Scan(&item.Payload); err != nil {
				t.Fatal(err)
			}
			projection, err := rig.served.projectListenerItem(rig.served.requestContext(withHeldViewer(t.Context(), viewer)), item, outbox.ProjectedSummary)
			if err != nil {
				t.Fatal(err)
			}
			if projection.payload != "" {
				item.Payload = projection.payload
			}
			if projection.omitInReplyTo {
				item.InReplyTo = ""
			}
			return item.Payload + " in reply to " + item.InReplyTo
		}},
	}
	for _, place := range places {
		t.Run(place.name, func(t *testing.T) {
			outside := place.read(t, recipientOutside, model.Viewer{Person: recipientOutside, Open: true, AnyPrivate: true, Sees: []string{"OPEN"}})
			if !strings.Contains(outside, reply) || strings.Contains(outside, parent) || strings.Contains(outside, parentText) {
				t.Errorf("an outsider reads %s, want the reply %s without its parent %s and the parent's text", outside, reply, parent)
			}
			inside := place.read(t, recipientInsider, model.Viewer{Person: recipientInsider, Open: true, AnyPrivate: true, Sees: []string{"OPEN", "VAULT"}})
			if !strings.Contains(inside, reply) || !strings.Contains(inside, parent) {
				t.Errorf("a reader inside reads %s, want the reply %s with its parent %s", inside, reply, parent)
			}
		})
	}

	t.Run("an outsider answers the reply", func(t *testing.T) {
		response := rig.person(recipientOutside).send(t, http.MethodPost, path, map[string]any{
			"body": "Thanks for the answer.", "delivery": "steer", "in_reply_to": reply,
		})
		if strings.Contains(response.Body.String(), parent) {
			t.Errorf("the answer to the outsider names the hidden root: %s", response.Body.String())
		}
		answer := requireCreatedMessage(t, response)
		if answer.Target == nil || *answer.Target != "session:"+recipientInOpen {
			t.Errorf("the outsider's answer goes to %v, want the agent of the conversation", answer.Target)
		}
		for login, starter := range map[string]string{recipientOutside: recipientInsider, recipientInsider: recipientElsewhere} {
			if payload, want := createdEvent(t, live[login], answer.ID), `"thread_logins":["`+starter+`"]`; !strings.Contains(strings.ReplaceAll(payload, " ", ""), want) {
				t.Errorf("the event of the answer, for %s, is %s, want %s: the author of the first message that they see", login, payload, want)
			}
		}
	})
}
