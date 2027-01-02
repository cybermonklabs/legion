//go:build testhooks

package apitest

import (
	"net/http"
	"testing"
)

type EditableAsk struct {
	ID            string  `json:"id"`
	OpenedEventID int64   `json:"opened_event_id"`
	EditedAt      *string `json:"edited_at"`
}

func CreateEditableAsk(t *testing.T, handler http.Handler, issueKey string) EditableAsk {
	t.Helper()
	created := SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/asks", map[string]any{
		"question": "Which implementation?",
		"options":  []map[string]string{{"label": "HTTP"}, {"label": "MCP"}},
		"urgency":  "low",
		"actor":    SessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", created.Code, created.Body.String())
	}
	return DecodeBody[EditableAsk](t, created)
}
