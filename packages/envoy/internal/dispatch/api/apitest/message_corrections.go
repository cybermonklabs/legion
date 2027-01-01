//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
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

func SeedConversationMessage(t *testing.T, database *store.Store, author model.Actor, body, target string) string {
	t.Helper()
	encoded, err := json.Marshal(author)
	if err != nil {
		t.Fatalf("encode the author: %v", err)
	}
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into messages (issue_key, author, body, target)
		values (null, $1::jsonb, $2, $3)
		returning id::text
	`, encoded, body, target).Scan(&id); err != nil {
		t.Fatalf("seed a message of a conversation: %v", err)
	}
	return id
}

func SeedMessageParties(t *testing.T, database *store.Store, message string, parties ...string) {
	t.Helper()
	SeedExec(t, database, "name the parties of a conversation", `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, parties)
		select 'message', id::text, 'message', 'project', 'live', now(), author, 0, $2::text[] from messages where id = $1
	`, message, parties)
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
