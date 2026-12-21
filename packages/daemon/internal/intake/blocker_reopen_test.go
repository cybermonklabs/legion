package intake

import (
	"encoding/json"
	"testing"
	"time"
)

func TestBlockerHistoryNeedsTheNewestReopenAndTheCompleteCut(t *testing.T) {
	t.Parallel()
	const issue = "CODE-1"
	events := []json.RawMessage{
		json.RawMessage(`{"issue_key":"CODE-1","seq":1,"type":"issue.created","payload":{"status":"todo"}}`),
		json.RawMessage(`{"issue_key":"CODE-1","seq":2,"type":"issue.closed","payload":{"status":"done"}}`),
		json.RawMessage(`{"issue_key":"CODE-1","seq":3,"type":"issue.updated","created_at":"2000-01-01T00:00:00Z","payload":{"status":"in_progress"}}`),
		json.RawMessage(`{"issue_key":"CODE-1","seq":4,"type":"issue.closed","payload":{"status":"done"}}`),
		json.RawMessage(`{"issue_key":"CODE-1","seq":5,"type":"issue.updated","created_at":"2000-01-02T00:00:00Z","payload":{"status":"verifying"}}`),
		json.RawMessage(`{"issue_key":"CODE-1","seq":6,"type":"comment.created","payload":{}}`),
	}
	want := time.Date(2000, 1, 2, 0, 0, 0, 0, time.UTC)
	got, err := BlockerReopenedAt(events, issue, 6, "verifying")
	if err != nil || !got.Equal(want) {
		t.Fatalf("full log gives %s, %v; want %s", got, err, want)
	}
	if got, err := BlockerReopenedAt(events[:5], issue, 6, "verifying"); err == nil {
		t.Fatalf("log that ends before the issue snapshot proved a reopen at %s", got)
	}
	if got, err := BlockerReopenedAt(events[1:], issue, 6, "verifying"); err == nil {
		t.Fatalf("log with no creation event proved a reopen at %s", got)
	}
}
