package dispatch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// The issue and listing codecs read needs alone. An old member beside needs does not change
// it, and an answer containing only blocked_by supplies no dependencies.
func TestTheDaemonReadsNeedsAndHasNoBlockedByFallback(t *testing.T) {
	waits := []string{"LEGION-2", "OTHER-3"}
	answers := map[string]map[string]any{
		"LEGION-10": {"needs": waits},
		"LEGION-11": {"blocked_by": waits},
		"LEGION-12": {"needs": waits, "blocked_by": []string{"LEGION-9"}},
	}
	want := map[string][]string{"LEGION-10": waits, "LEGION-11": nil, "LEGION-12": waits}
	keys := []string{"LEGION-10", "LEGION-11", "LEGION-12"}
	answer := func(key string) map[string]any {
		body := map[string]any{"key": key, "project": "LEGION", "title": key, "status": "todo", "rank": key}
		for member, value := range answers[key] {
			body[member] = value
		}
		return body
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		if r.URL.Path == "/api/v1/issues" {
			listed := make([]map[string]any, 0, len(keys))
			for _, key := range keys {
				listed = append(listed, answer(key))
			}
			writeJSON(t, w, listed)
			return
		}
		writeJSON(t, w, answer(strings.TrimPrefix(r.URL.Path, "/api/v1/issues/")))
	}))
	defer server.Close()
	client := New(server.URL, BearerTransport(dispatchToken, nil))
	listed, err := client.ListIssues(context.Background(), "LEGION", nil)
	if err != nil {
		t.Fatalf("list issues: %v", err)
	}
	if len(listed) != len(keys) {
		t.Fatalf("listed %d issues, want %d", len(listed), len(keys))
	}
	for index, key := range keys {
		issue, err := client.GetIssue(context.Background(), key)
		if err != nil {
			t.Fatalf("get %s: %v", key, err)
		}
		if !slices.Equal(issue.BlockedBy, want[key]) {
			t.Errorf("the issue read of %s, answering %v, reads waits %v, want %v", key, answers[key], issue.BlockedBy, want[key])
		}
		if listed[index].Key != key || !slices.Equal(listed[index].BlockedBy, want[key]) {
			t.Errorf("the listing's row %s, answering %v, reads waits %v, want %v", listed[index].Key, answers[key], listed[index].BlockedBy, want[key])
		}
	}
}
