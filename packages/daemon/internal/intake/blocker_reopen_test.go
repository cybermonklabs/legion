package intake

import (
	"encoding/json"
	"reflect"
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
	t.Parallel()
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

// The window a started issue stood past a done blocker ends at the blocker's first move from done
// after the sequence it stood past it at, which the log times; a later reopen does not move it.
func TestBlockerLeftDoneAfterIsTheFirstMoveFromDonePastTheSequence(t *testing.T) {
	t.Parallel()
	events := []json.RawMessage{
		json.RawMessage(`{"seq":1,"type":"issue.created","created_at":"2026-12-13T10:00:00Z","payload":{"status":"todo"}}`),
		json.RawMessage(`{"seq":2,"type":"issue.closed","created_at":"2026-12-13T11:00:00Z","payload":{"status":"done"}}`),
		json.RawMessage(`{"seq":3,"type":"comment.created","created_at":"2026-12-13T11:30:00Z","payload":{"body":"reopening"}}`),
		json.RawMessage(`{"seq":4,"type":"issue.updated","created_at":"2026-12-13T12:00:00Z","payload":{"status":"in_progress","changed":["status"]}}`),
		json.RawMessage(`{"seq":5,"type":"issue.closed","created_at":"2026-12-13T14:00:00Z","payload":{"status":"done"}}`),
		json.RawMessage(`{"seq":6,"type":"issue.updated","created_at":"2026-12-13T15:00:00Z","payload":{"status":"todo","changed":["status"]}}`),
	}
	for _, tc := range []struct {
		name   string
		events []json.RawMessage
		seq    int64
		want   time.Time
		found  bool
		fails  bool
	}{
		{name: "the first of two reopens", events: events, seq: 2, want: time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC), found: true},
		{name: "past a comment on the done issue", events: events, seq: 3, want: time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC), found: true},
		{name: "a reopen at the sequence itself", events: events, seq: 4, want: time.Date(2026, 12, 13, 15, 0, 0, 0, time.UTC), found: true},
		{name: "no move past the last event", events: events, seq: 6},
		{name: "a log that ends before the reopen", events: events[:3], seq: 2},
		{name: "a reopen that names no time", events: []json.RawMessage{events[0], events[1],
			json.RawMessage(`{"seq":3,"type":"issue.updated","payload":{"status":"in_progress","changed":["status"]}}`)}, seq: 2, fails: true},
		{name: "an issue payload that is no object", events: []json.RawMessage{events[0], events[1],
			json.RawMessage(`{"seq":3,"type":"issue.updated","created_at":"2026-12-13T12:00:00Z","payload":null}`)}, seq: 2, fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, found, err := BlockerLeftDoneAfter(tc.events, tc.seq)
			if tc.fails {
				if err == nil {
					t.Fatalf("BlockerLeftDoneAfter = %v, %t; want a refusal", got, found)
				}
				return
			}
			if err != nil || found != tc.found || !got.Equal(tc.want) {
				t.Fatalf("BlockerLeftDoneAfter = %v, %t, %v; want %v, %t", got, found, err, tc.want, tc.found)
			}
		})
	}
}

func TestHistoricalPullRequestLinksRequiresTheLastIssueEventToNameLinks(t *testing.T) {
	t.Parallel()
	events := []json.RawMessage{
		json.RawMessage(`{"seq":1,"type":"issue.created","payload":{"status":"todo","external_links":[{"url":"https://github.com/other/repo/pull/7"}]}}`),
		json.RawMessage(`{"seq":2,"type":"issue.closed","payload":{"status":"done","external_links":[{"url":"https://github.com/other/repo/pull/8"}]}}`),
		json.RawMessage(`{"seq":3,"type":"issue.updated","payload":{"status":"todo"}}`),
	}
	links, known := HistoricalPullRequestLinks(events, 2)
	if !known || len(links) != 1 || links[0].Repo != "other/repo" || links[0].Number != 8 {
		t.Fatalf("links at 2 = %+v, known %t; want other/repo#8", links, known)
	}
	if _, known := HistoricalPullRequestLinks(events, 3); known {
		t.Fatal("an issue event with no links must leave the historical set unknown")
	}
}

// A link history decoded once answers at each sequence what one scan to that sequence answers: the
// last issue event's links at or before it, unknown before any issue event, and unknown from the
// point where the log holds an event or a payload that does not decode, the moment a scan reaches it.
func TestALinkHistoryDecodedOnceAnswersAsAScanToEachSequence(t *testing.T) {
	t.Parallel()
	scan := func(events []json.RawMessage, seq int64) ([]PullRequestLink, bool) {
		var links []PullRequestLink
		known := false
		for _, raw := range events {
			var event EventLogEntry
			if json.Unmarshal(raw, &event) != nil {
				return nil, false
			}
			if event.Seq > seq {
				break
			}
			if !IsIssueEvent(event.Type) {
				continue
			}
			var payload struct {
				ExternalLinks json.RawMessage `json:"external_links"`
			}
			if !isJSONObject(event.Payload) || json.Unmarshal(event.Payload, &payload) != nil {
				return nil, false
			}
			var unread []string
			links, known = issueEventLinks(payload.ExternalLinks, &unread)
			if len(unread) != 0 {
				known = false
			}
		}
		return links, known
	}
	logs := map[string][]json.RawMessage{
		"links that change": {
			json.RawMessage(`{"seq":1,"type":"comment.created","payload":{}}`),
			json.RawMessage(`{"seq":2,"type":"issue.created","payload":{"status":"todo","external_links":[{"url":"https://github.com/other/repo/pull/7"}]}}`),
			json.RawMessage(`{"seq":3,"type":"comment.created","payload":{}}`),
			json.RawMessage(`{"seq":4,"type":"issue.updated","payload":{"status":"done","external_links":[{"url":"https://github.com/other/repo/pull/8"}]}}`),
			json.RawMessage(`{"seq":5,"type":"issue.updated","payload":{"status":"todo"}}`),
		},
		"an event that does not decode": {
			json.RawMessage(`{"seq":1,"type":"issue.created","payload":{"status":"todo","external_links":[{"url":"https://github.com/other/repo/pull/7"}]}}`),
			json.RawMessage(`{"seq":2,"type":"comment.created","payload":{}}`),
			json.RawMessage(`{"seq":`),
		},
		"an issue payload that does not decode": {
			json.RawMessage(`{"seq":1,"type":"issue.created","payload":{"status":"todo","external_links":[{"url":"https://github.com/other/repo/pull/7"}]}}`),
			json.RawMessage(`{"seq":2,"type":"issue.updated","payload":"not an object"}`),
		},
	}
	for name, events := range logs {
		history := NewPullRequestLinkHistory(events)
		for seq := int64(0); seq <= 6; seq++ {
			gotLinks, gotKnown := history.At(seq)
			wantLinks, wantKnown := scan(events, seq)
			if gotKnown != wantKnown || !reflect.DeepEqual(gotLinks, wantLinks) {
				t.Errorf("%s at %d: history = %+v, %t; a scan = %+v, %t", name, seq, gotLinks, gotKnown, wantLinks, wantKnown)
			}
		}
	}
}
