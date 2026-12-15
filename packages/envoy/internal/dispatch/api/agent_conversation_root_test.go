package api

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAgentConversationRootOutsideTheWindowKeepsItsCurrentReaderState(t *testing.T) {
	t.Parallel()
	handler, database, root, reply, _ := directConversationFrom(t, "alice")
	answer := decodeBody[model.Message](t, reply("The answer that was read."))
	deleted := decodeBody[model.Message](t, reply("Words that must not return."))
	if _, err := database.Pool.Exec(context.Background(), `
		update messages set body = '', deleted_at = now(),
			deleted_by = '{"kind":"session","id":"s1"}'::jsonb where id = $1::uuid
	`, deleted.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		update message_deliveries set withdrawn_at = now() where message_id = $1::uuid
	`, root.ID); err != nil {
		t.Fatal(err)
	}
	marked := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/s1/state", map[string]any{
		"read_replies": []string{answer.ID, deleted.ID},
	}, "alice")
	if marked.Code != http.StatusOK {
		t.Fatalf("mark read: %d %s", marked.Code, marked.Body.String())
	}
	backdate(t, database, root.ID, 24*time.Hour)
	path := "/api/v1/agents/s1/messages"
	want := decodeBody[[]agentConversationRead](t, dispatchRequest(t, handler, http.MethodGet, path, nil, "alice"))
	if len(want) != 1 || want[0].Unread || len(want[0].Replies) != 2 ||
		want[0].Replies[1].Body != "" || want[0].Replies[1].DeletedAt == nil ||
		len(want[0].Message.Deliveries) != 1 || want[0].Message.Deliveries[0].WithdrawnAt == nil ||
		want[0].Message.SendRequestKey == nil {
		t.Fatalf("read-state fixture: %#v", want)
	}
	seedAnsweredConversations(t, database, 50, nil)
	if holds, count := windowHolds(t, handler, root.ID); holds || count != 50 {
		t.Fatalf("default window holds root=%v, count=%d, want false and 50", holds, count)
	}
	focused := dispatchRequest(t, handler, http.MethodGet, path+"?root="+root.ID, nil, "alice")
	if focused.Code != http.StatusOK {
		t.Fatalf("focused read: %d %s", focused.Code, focused.Body.String())
	}
	got := decodeBody[[]agentConversationRead](t, focused)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("focused read = %#v, want the same current reader-shaped conversation %#v", got, want)
	}
}

func TestAgentConversationRootMatchesTheListForEachActingReader(t *testing.T) {
	t.Parallel()
	handler, _, root, reply, _ := directConversationFrom(t, "alice")
	// The sender's unread rests on the follow-up alone, so the focused read's walk must reach a
	// reply below the first depth.
	read := decodeBody[model.Message](t, reply("A reply its sender has read."))
	reply("A follow-up under it, which only its sender has unread.")
	if marked := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/s1/state", map[string]any{
		"read_replies": []string{read.ID},
	}, "alice"); marked.Code != http.StatusOK {
		t.Fatalf("mark the first reply read: %d %s", marked.Code, marked.Body.String())
	}
	path := "/api/v1/agents/s1/messages"
	wants := make(map[string][]agentConversationRead)
	for _, login := range []string{"alice", "bob"} {
		wants[login] = decodeBody[[]agentConversationRead](t, dispatchRequest(t, handler, http.MethodGet, path, nil, login))
	}
	if len(wants["alice"]) != 1 || !wants["alice"][0].Unread || len(wants["alice"][0].Replies) != 2 ||
		wants["alice"][0].Message.SendRequestKey == nil ||
		len(wants["bob"]) != 1 || wants["bob"][0].Unread || wants["bob"][0].Message.SendRequestKey != nil {
		t.Fatalf("reader-shaping fixture: %#v", wants)
	}
	second := postAgentMessage(t, handler, "s1", map[string]any{"body": "An unrelated root.", "delivery": "aside"}, "alice")
	if second.Code != http.StatusCreated {
		t.Fatalf("second root: %d %s", second.Code, second.Body.String())
	}
	for _, login := range []string{"alice", "bob"} {
		response := dispatchRequest(t, handler, http.MethodGet, path+"?root="+root.ID, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s's focused read: %d %s", login, response.Code, response.Body.String())
		}
		if got := decodeBody[[]agentConversationRead](t, response); !reflect.DeepEqual(got, wants[login]) {
			t.Fatalf("%s's focused read = %#v, want %#v", login, got, wants[login])
		}
	}
}

func TestAgentConversationRootReadsADeliveredOnlyConversation(t *testing.T) {
	t.Parallel()
	handler, database, _, _, _ := directConversationFrom(t, "alice")
	var delivered, undelivered, elsewhere string
	for _, root := range []*string{&delivered, &undelivered, &elsewhere} {
		if err := database.Pool.QueryRow(context.Background(), `
			insert into messages (author, body, target)
			values ('{"kind":"user","id":"alice"}'::jsonb, 'A role question', 'role:planner')
			returning id::text
		`).Scan(root); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state)
		values ($1::uuid, 1, 'aside', 's1', 'sent'), ($2::uuid, 1, 'aside', 's2', 'sent')
	`, delivered, elsewhere); err != nil {
		t.Fatal(err)
	}
	window := decodeBody[[]agentConversationRead](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/s1/messages", nil, "alice"))
	var want []agentConversationRead
	for _, read := range window {
		if read.Message.ID == delivered {
			want = append(want, read)
		}
	}
	if len(want) != 1 {
		t.Fatalf("delivered-only fixture: window %#v", window)
	}
	got := decodeBody[[]agentConversationRead](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/s1/messages?root="+delivered, nil, "alice"))
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("delivered-only focused read = %#v, want %#v", got, want)
	}
	for _, unseen := range []struct{ root, why string }{
		{undelivered, "never delivered"},
		{elsewhere, "delivered only to s2"},
	} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/s1/messages?root="+unseen.root, nil, "alice")
		if response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != "[]" {
			t.Errorf("role root %s: %d %s, want 200 [] as for a conversation not in s1", unseen.why, response.Code, response.Body.String())
		}
	}
}

func TestAgentConversationRootDoesNotRevealNonMembersAndRefusesMalformedIDs(t *testing.T) {
	t.Parallel()
	handler, database, root, reply, _ := directConversationFrom(t, "alice")
	answer := decodeBody[model.Message](t, reply("A reply is not a root."))
	other := uuid.NewString()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into messages (id, author, body, target)
		values ($1::uuid, '{"kind":"user","id":"alice"}'::jsonb, 'Other session', 'session:s2')
	`, other); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{other, answer.ID, uuid.NewString()} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/s1/messages?root="+id, nil, "alice")
		if response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != "[]" {
			t.Errorf("non-member %s: %d %s, want 200 [] as for a conversation not in this session", id, response.Code, response.Body.String())
		}
	}
	for _, value := range []string{"", "not-a-uuid"} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/s1/messages?root="+value, nil, "alice")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"MESSAGE_ID_INPUT"`) {
			t.Errorf("malformed root %q: %d %s, want 400 MESSAGE_ID_INPUT", value, response.Code, response.Body.String())
		}
	}
	for _, suffix := range []string{"", "?root=" + root.ID} {
		response := bearerRequest(t, handler, http.MethodGet, "/api/v1/agents/s1/messages"+suffix, nil)
		if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "OAUTH_SCOPE_REQUIRED") {
			t.Errorf("caller without person scope (%s): %d %s", suffix, response.Code, response.Body.String())
		}
	}
}
