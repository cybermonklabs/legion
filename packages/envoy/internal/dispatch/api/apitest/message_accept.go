//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type AcceptedAttempt struct {
	Attempt     int          `json:"attempt"`
	Delivery    string       `json:"delivery"`
	SessionID   string       `json:"session_id"`
	State       string       `json:"state"`
	RequestedBy *model.Actor `json:"requested_by"`
	AcceptedAt  *time.Time   `json:"accepted_at"`
	AcceptedAs  *string      `json:"accepted_as"`
	Body        string       `json:"body"`

	AlreadyAccepted bool `json:"already_accepted"`
}

func AcceptDelivery(t *testing.T, handler http.Handler, messageID string, attempt int, session string) *httptest.ResponseRecorder {
	t.Helper()
	return BearerRequest(t, handler, http.MethodPost, fmt.Sprintf("/api/v1/messages/%s/deliveries/%d/accept", messageID, attempt), map[string]any{
		"actor": map[string]any{"kind": "session", "id": session},
	})
}

func ResponseCode(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &body)
	return body.Code
}

func AcceptedEvents(t *testing.T, database *store.Store, messageID string) []map[string]any {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select payload, actor from events
		where type = 'comment.accepted' and payload ->> 'comment_id' = $1
		order by id
	`, messageID)
	if err != nil {
		t.Fatalf("read comment.accepted events: %v", err)
	}
	defer rows.Close()
	events := []map[string]any{}
	for rows.Next() {
		var payload, actor []byte
		if err := rows.Scan(&payload, &actor); err != nil {
			t.Fatalf("scan comment.accepted event: %v", err)
		}
		event := map[string]any{}
		if err := json.Unmarshal(payload, &event); err != nil {
			t.Fatalf("decode comment.accepted payload: %v", err)
		}
		var by map[string]any
		if err := json.Unmarshal(actor, &by); err != nil {
			t.Fatalf("decode comment.accepted actor: %v", err)
		}
		event["actor"] = by
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read comment.accepted events: %v", err)
	}
	return events
}

func Requester(t *testing.T, database *store.Store, messageID string, attempt int) *model.Actor {
	t.Helper()
	var raw []byte
	if err := database.Pool.QueryRow(context.Background(), `
		select requested_by from comment_deliveries where comment_id = $1 and attempt = $2
	`, messageID, attempt).Scan(&raw); err != nil {
		t.Fatalf("read attempt %d's requester: %v", attempt, err)
	}
	if raw == nil {
		return nil
	}
	var actor model.Actor
	if err := json.Unmarshal(raw, &actor); err != nil {
		t.Fatalf("decode attempt %d's requester %s: %v", attempt, raw, err)
	}
	return &actor
}

func RetryDelivery(t *testing.T, handler http.Handler, messageID, delivery string, login string) *httptest.ResponseRecorder {
	t.Helper()
	return DispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+messageID+"/deliveries", map[string]any{"delivery": delivery}, login)
}

func AssertNothingAccepted(t *testing.T, database *store.Store, messageID string, attempt, before int) {
	t.Helper()
	if got := len(AcceptedEvents(t, database, messageID)); got != before {
		t.Fatalf("a refused accept left %d comment.accepted events, want %d", got, before)
	}
	var accepted int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from comment_deliveries
		where comment_id = $1 and attempt = $2 and (accepted_at is not null or accepted_as is not null)
	`, messageID, attempt).Scan(&accepted); err != nil {
		t.Fatalf("read the refused attempt: %v", err)
	}
	if accepted != 0 {
		t.Fatal("a refused accept recorded the attempt as accepted")
	}
}
