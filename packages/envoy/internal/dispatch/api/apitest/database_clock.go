//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

type timedEvent struct {
	Type      string          `json:"type"`
	CreatedAt time.Time       `json:"created_at"`
	Payload   json.RawMessage `json:"payload"`
}

func IssueEventsOfType(t *testing.T, handler http.Handler, key, eventType string) []timedEvent {
	t.Helper()
	listed := DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/events?limit=200", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("read %s's events: status=%d body=%s", key, listed.Code, listed.Body.String())
	}
	var matched []timedEvent
	for _, event := range DecodeBody[[]timedEvent](t, listed) {
		if event.Type == eventType {
			matched = append(matched, event)
		}
	}
	return matched
}
