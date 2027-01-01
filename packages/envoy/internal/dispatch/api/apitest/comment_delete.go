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

func DeleteThreadComment(t *testing.T, handler http.Handler, id, login string) model.Comment {
	t.Helper()
	var response = DispatchRequest(t, handler, http.MethodDelete, "/api/v1/comments/"+id, nil, login)
	if login == "" {
		response = SessionRequest(t, handler, http.MethodDelete, "/api/v1/comments/"+id, map[string]any{
			"actor": SessionActor(),
		})
	}
	if response.Code != http.StatusOK {
		t.Fatalf("delete comment %s: status=%d body=%s", id, response.Code, response.Body.String())
	}
	return DecodeBody[model.Comment](t, response)
}

func PostEmbeddingWindows(t *testing.T, database *store.Store, ownerKey string) int {
	t.Helper()
	var windows int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from embeddings e full join embedding_queue q using (kind, id) where split_part(id, '#', 1) = $1
	`, ownerKey).Scan(&windows); err != nil {
		t.Fatalf("count the embedding windows of %s: %v", ownerKey, err)
	}
	return windows
}

type StoredCommentEvent struct {
	EventType string
	Raw       string
	Payload   map[string]any
}

func StoredCommentEvents(t *testing.T, database *store.Store, commentID string, afterID int64) []StoredCommentEvent {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select type, payload::text from events where payload->>'id' = $1 and id > $2 order by id
	`, commentID, afterID)
	if err != nil {
		t.Fatalf("read the stored events of %s: %v", commentID, err)
	}
	defer rows.Close()
	var stored []StoredCommentEvent
	for rows.Next() {
		var event StoredCommentEvent
		if err := rows.Scan(&event.EventType, &event.Raw); err != nil {
			t.Fatalf("scan a stored event of %s: %v", commentID, err)
		}
		if err := json.Unmarshal([]byte(event.Raw), &event.Payload); err != nil {
			t.Fatalf("decode the stored %s of %s: %v", event.EventType, commentID, err)
		}
		stored = append(stored, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stored events of %s: %v", commentID, err)
	}
	return stored
}
