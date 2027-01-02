//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"testing"
)

func DecodedIssueEvents(t *testing.T, handler http.Handler, issueKey string) []struct {
	Type    string
	Payload map[string]any
} {
	t.Helper()
	read := []struct {
		Type    string
		Payload map[string]any
	}{}
	for _, event := range IssueEvents(t, handler, issueKey) {
		payload := map[string]any{}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode %s payload %s: %v", event.Type, event.Payload, err)
		}
		read = append(read, struct {
			Type    string
			Payload map[string]any
		}{Type: event.Type, Payload: payload})
	}
	return read
}
