//go:build testhooks

package apitest

import (
	"encoding/json"
	"testing"
)

type ThreadPageJSON struct {
	Threads   []map[string]any `json:"threads"`
	Before    *string          `json:"before"`
	Remaining int              `json:"remaining"`
}

func DecodeThreadPage(t *testing.T, body []byte, status int, target string) ThreadPageJSON {
	t.Helper()
	var page ThreadPageJSON
	if err := json.Unmarshal(body, &page); status != 200 || err != nil || page.Threads == nil {
		t.Fatalf("GET %s: want 200 with a threads page, got %d (%v): %.240s", target, status, err, body)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(body, &members); err != nil || len(members) != 3 || members["before"] == nil || members["remaining"] == nil {
		t.Fatalf("page members: %v (%v)", members, err)
	}
	return page
}
