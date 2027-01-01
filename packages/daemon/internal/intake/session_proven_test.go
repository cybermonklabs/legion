package intake

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestASessionActorIsProvenOnlyWhereDispatchMarksItProven(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		actor map[string]any
		want  bool
	}{
		{name: "a session Dispatch proved", actor: map[string]any{"kind": "session", "id": "ses-architect", "proven": true}, want: true},
		{name: "a session Dispatch marks unproven", actor: map[string]any{"kind": "session", "id": "ses-architect", "proven": false}},
		{name: "a session with no proven mark", actor: map[string]any{"kind": "session", "id": "ses-architect"}},
		{name: "a person Dispatch proved", actor: map[string]any{"kind": "user", "id": "a-person", "proven": true}},
		{name: "the daemon of the issue", actor: map[string]any{"kind": "session", "id": "legion-daemon:LEGION", "proven": true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw, err := json.Marshal(map[string]any{"id": 7, "issue_key": "LEGION-2", "seq": 7, "type": "issue.closed", "notify": true, "actor": tc.actor,
				"created_at": "2026-12-31T20:00:00Z", "payload": map[string]any{"key": "LEGION-2", "status": "done", "title": "LEGION-2", "parent": "LEGION-1",
					"rank": "V", "labels": []string{}, "resolved_repo": "sjawhar/legion", "blocked_by": []string{}, "claim": nil,
					"changed": []string{"status", "closed_at"}}})
			if err != nil {
				t.Fatal(err)
			}
			fact, _, err := DecodeDispatchEvent("LEGION", "LEGION-2", raw)
			issue, ok := fact.(DispatchIssue)
			if err != nil || !ok {
				t.Fatalf("decode = %#v, %v; want an issue fact", fact, err)
			}
			if issue.SessionProven != tc.want {
				t.Fatalf("the fact's SessionProven = %t, want %t", issue.SessionProven, tc.want)
			}
			change, err := StatusChangeOf(raw)
			if err != nil || change.SessionProven != tc.want {
				t.Fatalf("the status change = %+v, %v; want SessionProven %t", change, err, tc.want)
			}
		})
	}
}

// A boot listing reads an issue's status write from its event log. What that event gave the issue besides the status
// is read as the event's own fact reads it, since the listing shows only the newest parent and links.
func TestAStatusWriteReadsTheParentAndLinksOfItsOwnEvent(t *testing.T) {
	t.Parallel()
	linked := []any{map[string]any{"url": "https://github.com/Acme/Widgets/pull/92"}, map[string]any{"url": "https://example.com/not-a-pull"}}
	for _, tc := range []struct {
		name         string
		payload      map[string]any
		want         StatusWrite
		eventDecodes bool
	}{
		{name: "a parent and a linked pull request", payload: map[string]any{"parent": "LEGION-1", "external_links": linked},
			want: StatusWrite{Parent: "LEGION-1", ParentKnown: true, Links: []PullRequestLink{{Repo: "acme/widgets", Number: 92}}, LinksKnown: true}, eventDecodes: true},
		{name: "no parent and no links", payload: map[string]any{"parent": nil, "external_links": []any{}},
			want: StatusWrite{ParentKnown: true, LinksKnown: true}, eventDecodes: true},
		{name: "a payload without a parent or links", payload: map[string]any{}},
		{name: "a parent that is no issue key", payload: map[string]any{"parent": "not a key", "external_links": nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			payload := map[string]any{"key": "LEGION-2", "status": "done", "title": "LEGION-2", "rank": "V", "labels": []string{},
				"resolved_repo": "sjawhar/legion", "blocked_by": []string{}, "claim": nil, "changed": []string{"status", "closed_at", "parent"}}
			for key, value := range tc.payload {
				payload[key] = value
			}
			raw, err := json.Marshal(map[string]any{"id": 7, "issue_key": "LEGION-2", "seq": 7, "type": "issue.closed", "notify": true,
				"actor": map[string]any{"kind": "session", "id": "ses-architect", "proven": true}, "created_at": "2026-12-31T20:00:00Z", "payload": payload})
			if err != nil {
				t.Fatal(err)
			}
			other, err := json.Marshal(map[string]any{"id": 8, "issue_key": "LEGION-2", "seq": 8, "type": "issue.updated", "notify": true,
				"actor": map[string]any{"kind": "user", "id": "a-person", "proven": true}, "created_at": "2026-12-31T20:01:00Z",
				"payload": map[string]any{"key": "LEGION-2", "status": "done", "title": "LEGION-2", "parent": "LEGION-9", "external_links": []any{}, "changed": []string{"parent"}}})
			if err != nil {
				t.Fatal(err)
			}
			events := []json.RawMessage{raw, other}
			write := StatusWriteIn(events, 7)
			if write.Parent != tc.want.Parent || write.ParentKnown != tc.want.ParentKnown || !slices.Equal(write.Links, tc.want.Links) || write.LinksKnown != tc.want.LinksKnown {
				t.Fatalf("the write of event 7 = %+v; want %+v", write, tc.want)
			}
			if missing := StatusWriteIn(events, 6); missing.ParentKnown || missing.LinksKnown {
				t.Fatalf("the write of an event not among the events = %+v; want nothing known", missing)
			}
			if !tc.eventDecodes {
				return
			}
			fact, _, err := DecodeDispatchEvent("LEGION", "LEGION-2", raw)
			issue, ok := fact.(DispatchIssue)
			if err != nil || !ok || issue.Parent != write.Parent || !slices.Equal(issue.Links, write.Links) || issue.LinksKnown != write.LinksKnown {
				t.Fatalf("the event's own fact = %#v, %v; want the parent and links of its status write %+v", fact, err, write)
			}
		})
	}
}
