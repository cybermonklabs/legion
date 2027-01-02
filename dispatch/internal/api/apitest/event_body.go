//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"testing"
)

func EventPayloads(t *testing.T, handler http.Handler, issueKey, eventType string) []map[string]any {
	t.Helper()
	rows := DecodeBody[[]struct {
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}](t, DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/events", nil, "alice"))
	payloads := []map[string]any{}
	for _, row := range rows {
		if row.Type != eventType {
			continue
		}
		payload := map[string]any{}
		if err := json.Unmarshal(row.Payload, &payload); err != nil {
			t.Fatalf("decode a %s payload: %v", eventType, err)
		}
		payloads = append(payloads, payload)
	}
	return payloads
}
