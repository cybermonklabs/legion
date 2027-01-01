package intake

import (
	"encoding/json"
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
