package api

// rls_send_request_keys_test.go holds a direct Send's request key (message_send_request_keys) to
// its row security: the table is class MC of store.RowSecurityClasses, whose policy
// (20261206113030_row_security_message_send_request_keys) passes a key row to the request role
// only through the message it names (dispatch_message_id_visible) once no statement takes the fast
// path, which is while any project is private. main's send_request_keys_test.go and
// agent_message_repeat_test.go hold the same Send with every project public alone.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAKeyedDirectSendKeepsItsKeyWhileAProjectIsPrivate: rlsOwner's keyed direct Send to s1, a
// session that acted in rlsHush and is tied to her, is stored with its key, a repeat under the key
// answers the message the first Send made and makes no second message and no second attempt, and
// her agent conversation reads, v1 and v2, give her the message with its key, while rlsHush is
// private, as with every project public. In the private row no request statement takes the fast
// path: the Send's insert of its key row in the write batch that inserts the message
// (createStoredMessage) passes the policy's WITH CHECK, and the conversation reads' read of the
// key (sendRequestKeys) its USING, only through the message's own rule, which passes her as the
// author of a conversation whose session she sees. rlsMember, a full member rlsHush's list does
// not name, reads the message only while every project is public: s1 acted in rlsHush, so while it
// is private he sees neither the session nor its conversation (access.SessionClause, PartyClause),
// which is what makes the row the private arm's and not the fast path's. The control row makes the
// same calls and gets the same answers, so a difference between them is the arm's, not the setup's.
func TestAKeyedDirectSendKeepsItsKeyWhileAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// private makes rlsHush private once s1 is placed in it (makeRLSPrivate).
		private bool
		// memberReads is the status of rlsMember's read of the stored message.
		memberReads int
	}{
		{name: "with every project public", private: false, memberReads: http.StatusOK},
		{name: "while the session's project is private", private: true, memberReads: http.StatusNotFound},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			seedRLSPeople(t, database)
			listener, sends := newBroadcastListener(t, agentSessions)
			w := newRLSServer(t, database, rlsServerConfig{envoyURL: listener.URL})
			w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/projects", map[string]any{"key": rlsHush, "name": "The " + rlsHush + " project"}, http.StatusCreated)
			// s1 acted in rlsHush, and a write of rlsOwner's tied it to her, so while rlsHush is
			// private she reads it and its content (access.SessionContentClause: every private
			// project its person sees is one she sees) and rlsMember reads neither.
			placeSessions(t, database, rlsHush, "s1")
			if _, err := database.Pool.Exec(ctx, `insert into session_owners (session_id, login) values ($1, $2)`, "s1", rlsOwner); err != nil {
				t.Fatalf("tie s1 to %s: %v", rlsOwner, err)
			}
			if row.private {
				makeRLSPrivate(t, database, w.deps.Events, rlsHush)
			}
			w.awaitWork(t)

			send := func() *httptest.ResponseRecorder {
				t.Helper()
				request := withPerson(brokerRequest(t, http.MethodPost, "/api/v1/agents/s1/messages", map[string]any{
					"body": "Where is the dashboard?", "delivery": "aside",
				}, "", ""), rlsOwner)
				request.Header.Set(contracts.IdempotencyKeyHeader, "press-1")
				return w.serve(t, request)
			}
			first := send()
			if first.Code != http.StatusCreated {
				t.Fatalf("%s's keyed send: status=%d body=%s, want 201", rlsOwner, first.Code, first.Body.String())
			}
			original := decodeBody[model.Message](t, first)
			if len(original.Deliveries) != 1 || original.Deliveries[0].State != "sent" {
				t.Fatalf("the keyed send's deliveries = %#v, want one sent attempt", original.Deliveries)
			}
			if code := w.as(t, rlsMember, http.MethodGet, "/api/v1/messages/"+original.ID, nil).Code; code != row.memberReads {
				t.Fatalf("%s reads the message %s with status %d, want %d: the row proves nothing", rlsMember, original.ID, code, row.memberReads)
			}
			// The key row, read as the owner.
			if key := w.text(t, `select send_request_key from message_send_request_keys where message_id = $1::uuid`, original.ID); key != "press-1" {
				t.Fatalf("message_send_request_keys holds %q for message %s, want press-1", key, original.ID)
			}

			repeat := send()
			if repeat.Code != http.StatusCreated || !replayed(repeat) {
				t.Fatalf("repeat: status=%d replayed=%v body=%s, want the original message replayed", repeat.Code, replayed(repeat), repeat.Body.String())
			}
			again := decodeBody[model.Message](t, repeat)
			if again.ID != original.ID || again.Body != original.Body {
				t.Fatalf("the repeat answered %#v, want the original %s", again, original.ID)
			}
			if len(again.Deliveries) != 1 || again.Deliveries[0].Attempt != 1 || again.Deliveries[0].State != "sent" {
				t.Fatalf("the repeat's deliveries = %#v, want the original's one sent attempt", again.Deliveries)
			}
			if messages := countMessages(t, database); messages != 1 {
				t.Fatalf("the database holds %d messages, want the one send", messages)
			}
			if attempts := messageAttempts(t, database, original.ID); len(attempts) != 1 || attempts[0].Attempt != 1 {
				t.Fatalf("message %s has the attempts %#v, want its first alone", original.ID, attempts)
			}
			if keys := w.text(t, `select count(*)::text from message_send_request_keys`); keys != "1" {
				t.Fatalf("message_send_request_keys holds %s rows, want the one send's", keys)
			}
			if got := sends.targets(); !equalStrings(got, []string{"s1"}) {
				t.Fatalf("listener sends = %v, want one frame", got)
			}

			v1 := decodeBody[[]agentConversationRead](t, w.asOK(t, rlsOwner, http.MethodGet, "/api/v1/agents/s1/messages", nil, http.StatusOK))
			if len(v1) != 1 || v1[0].Message.ID != original.ID ||
				v1[0].Message.SendRequestKey == nil || *v1[0].Message.SendRequestKey != "press-1" {
				t.Fatalf("%s's v1 read of s1's conversation: %#v, want message %s with its key press-1", rlsOwner, v1, original.ID)
			}
			v2 := decodeBody[page[agentMessageV2]](t, w.asOK(t, rlsOwner, http.MethodGet, "/api/v2/agents/s1/messages", nil, http.StatusOK))
			if len(v2.Items) != 1 || v2.Items[0].ID != original.ID ||
				v2.Items[0].SendRequestKey == nil || *v2.Items[0].SendRequestKey != "press-1" {
				t.Fatalf("%s's v2 read of s1's conversation: %#v, want message %s with its key press-1", rlsOwner, v2, original.ID)
			}
		})
	}
}
