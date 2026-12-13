package intake

import (
	"encoding/json"
	"testing"
	"time"
)

func TestBlockerHistoryFindsDoneAndReopenBetweenReads(t *testing.T) {
	t.Parallel()
	events := []json.RawMessage{
		json.RawMessage(`{"seq":1,"type":"issue.created","created_at":"2026-12-13T10:00:00Z","payload":{"status":"todo"}}`),
		json.RawMessage(`{"seq":2,"type":"issue.closed","created_at":"2026-12-13T11:00:00Z","payload":{"status":"done"}}`),
		json.RawMessage(`{"seq":3,"type":"issue.updated","created_at":"2026-12-13T12:00:00Z","payload":{"status":"in_progress","changed":["status"]}}`),
	}
	want := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	got, err := BlockerReopenedAt(events, 3, "in_progress")
	if err != nil || !got.Equal(want) { t.Fatalf("reopened = %v, %v; want %v", got, err, want) }
	if _, err := BlockerReopenedAt(events[:2], 3, "in_progress"); err == nil { t.Fatal("truncated history was accepted") }
	if _, err := BlockerReopenedAt(events, 3, "done"); err == nil { t.Fatal("history inconsistent with the row was accepted") }
	if got, err := BlockerReopenedAt(events, 1, "todo"); err != nil || !got.IsZero() { t.Fatalf("before reopen = %v, %v", got, err) }
}
