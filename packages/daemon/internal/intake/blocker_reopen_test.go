package intake

import (
	"encoding/json"
	"testing"
	"time"
)

// A merge made before a blocker was last reopened from done counts for nothing, so the turn reads
// from the blocker's event log the last move from done to another status at or below the read of
// the issue. A log that ends before that read, or that leaves the issue in another status than the
// read showed, cannot say whether a reopen came between, and is refused.
func TestBlockerReopenedAtIsTheLastMoveFromDoneTheReadCovers(t *testing.T) {
	t.Parallel()
	events := []json.RawMessage{
		json.RawMessage(`{"seq":1,"type":"issue.created","created_at":"2026-12-13T10:00:00Z","payload":{"status":"todo"}}`),
		json.RawMessage(`{"seq":2,"type":"issue.closed","created_at":"2026-12-13T11:00:00Z","payload":{"status":"done"}}`),
		json.RawMessage(`{"seq":3,"type":"comment.created","created_at":"2026-12-13T11:30:00Z","payload":{"body":"reopening"}}`),
		json.RawMessage(`{"seq":4,"type":"issue.updated","created_at":"2026-12-13T12:00:00Z","payload":{"status":"in_progress","changed":["status"]}}`),
		json.RawMessage(`{"seq":5,"type":"issue.updated","created_at":"2026-12-13T13:00:00Z","payload":{"status":"verifying","changed":["status"]}}`),
		json.RawMessage(`{"seq":6,"type":"issue.closed","created_at":"2026-12-13T14:00:00Z","payload":{"status":"done"}}`),
		json.RawMessage(`{"seq":7,"type":"issue.updated","created_at":"2026-12-13T15:00:00Z","payload":{"status":"todo","changed":["status"]}}`),
	}
	for _, tc := range []struct {
		name   string
		events []json.RawMessage
		seq    int64
		status string
		want   time.Time
		fails  bool
	}{
		{name: "before any reopen", events: events, seq: 2, status: "done"},
		{name: "the one reopen the read covers", events: events, seq: 5, status: "verifying", want: time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)},
		{name: "the last of two reopens", events: events, seq: 7, status: "todo", want: time.Date(2026, 12, 13, 15, 0, 0, 0, time.UTC)},
		{name: "a reopen past the read", events: events, seq: 6, status: "done", want: time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)},
		{name: "a log that ends before the read", events: events[:4], seq: 5, status: "verifying", fails: true},
		{name: "a log whose status differs from the read", events: events, seq: 5, status: "in_progress", fails: true},
		{name: "a log with no issue event", events: events[2:3], seq: 3, status: "todo", fails: true},
		{name: "a reopen that names no time", events: []json.RawMessage{events[0], events[1],
			json.RawMessage(`{"seq":4,"type":"issue.updated","payload":{"status":"in_progress","changed":["status"]}}`)}, seq: 4, status: "in_progress", fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := BlockerReopenedAt(tc.events, tc.seq, tc.status)
			if tc.fails {
				if err == nil {
					t.Fatalf("BlockerReopenedAt = %v, want a refusal", got)
				}
				return
			}
			if err != nil || !got.Equal(tc.want) {
				t.Fatalf("BlockerReopenedAt = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func TestBlockerReopenedSinceUsesThePriorStatus(t *testing.T) {
	events := []json.RawMessage{
		json.RawMessage(`{"seq":3,"type":"issue.updated","created_at":"2026-12-13T12:00:00Z","payload":{"status":"in_progress"}}`),
		json.RawMessage(`{"seq":4,"type":"comment.created","payload":{}}`),
	}
	want := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	got, err := BlockerReopenedSince(events, 4, "in_progress", "done", time.Time{})
	if err != nil || !got.Equal(want) {
		t.Fatalf("reopen = %v, %v; want %v", got, err, want)
	}
	if _, err := BlockerReopenedSince(events[:1], 4, "in_progress", "done", time.Time{}); err == nil {
		t.Fatal("truncated event log must leave history unknown")
	}
	missingTime := []json.RawMessage{json.RawMessage(`{"seq":3,"type":"issue.updated","payload":{"status":"in_progress"}}`)}
	if _, err := BlockerReopenedSince(missingTime, 3, "in_progress", "done", time.Time{}); err == nil {
		t.Fatal("a reopen without a timestamp must leave history unknown")
	}
}
