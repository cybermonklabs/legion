//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func EditIssueMessage(t *testing.T, handler http.Handler, id, body, login string) model.Message {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPatch, "/api/v1/messages/"+id, map[string]any{"body": body}, login)
	if login == "" {
		response = SessionRequest(t, handler, http.MethodPatch, "/api/v1/messages/"+id, map[string]any{
			"actor": SessionActor(), "body": body,
		})
	}
	if response.Code != http.StatusOK {
		t.Fatalf("edit message %s: status=%d body=%s", id, response.Code, response.Body.String())
	}
	return DecodeBody[model.Message](t, response)
}

func DeleteIssueMessage(t *testing.T, handler http.Handler, id, login string) model.Message {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodDelete, "/api/v1/messages/"+id, nil, login)
	if login == "" {
		response = SessionRequest(t, handler, http.MethodDelete, "/api/v1/messages/"+id, map[string]any{
			"actor": SessionActor(),
		})
	}
	if response.Code != http.StatusOK {
		t.Fatalf("delete message %s: status=%d body=%s", id, response.Code, response.Body.String())
	}
	return DecodeBody[model.Message](t, response)
}

// SeedConversationPost writes a post of author's to session as the release before wrote it, a moved comment of
// no issue and no document that names nobody and has no attempt, and returns its id.
func SeedConversationPost(t *testing.T, database *store.Store, author model.Actor, body, session string) string {
	t.Helper()
	encoded, err := json.Marshal(author)
	if err != nil {
		t.Fatalf("encode the author: %v", err)
	}
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into comments (direct_session_id, author, body, moved)
		values ($1, $2::jsonb, $3, true)
		returning id::text
	`, session, encoded, body).Scan(&id); err != nil {
		t.Fatalf("seed a post of a conversation: %v", err)
	}
	return id
}

// SeedPostParties writes the graph's node of the comment post, with parties as the people and the agents
// of its conversation.
func SeedPostParties(t *testing.T, database *store.Store, post string, parties ...string) {
	t.Helper()
	SeedExec(t, database, "name the parties of a conversation", `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, parties)
		select 'comment', id::text, 'comment', 'project', 'live', now(), author, 0, $2::text[] from comments where id = $1
	`, post, parties)
}

func CreateSessionIssueMessage(t *testing.T, handler http.Handler, issueKey, body string) model.Message {
	t.Helper()
	created := SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/messages", map[string]any{
		"actor": SessionActor(), "body": body,
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", created.Code, created.Body.String())
	}
	return DecodeBody[model.Message](t, created)
}
