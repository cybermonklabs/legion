package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// TestTheParentStatusRulesReopenStandsUntilALaterCloseOrAMoveOffAnActiveStatus: Dispatch's parent-status rule reopens
// a closed root to in_progress in the write that reopens a child below it (INFRA-3570 R41), as issue.updated by the
// system actor parent-status-rule with status and closed_at changed (core.queueReopenAboveEvents). The root then needs
// admission. A later close, or a move to a status that is not active (todo, a parked status, triage), takes the root
// out of that reopen; a person's move between active statuses leaves the root open over its child, so the reopen
// stands. A person's own reopen, or a rule event that did not reopen a closed issue, proves nothing.
func TestTheParentStatusRulesReopenStandsUntilALaterCloseOrAMoveOffAnActiveStatus(t *testing.T) {
	const issue = "ACME-1"
	rule := map[string]any{"kind": "system", "id": "parent-status-rule"}
	person := map[string]any{"kind": "user", "id": "a-person"}
	event := func(seq int64, typ string, actor map[string]any, payload map[string]any) json.RawMessage {
		payload["key"] = issue
		raw, err := json.Marshal(map[string]any{"id": 100 + seq, "seq": seq, "type": typ, "issue_key": issue, "actor": actor, "payload": payload})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	moved := func(seq int64, actor map[string]any, status string, changed ...string) json.RawMessage {
		return event(seq, "issue.updated", actor, map[string]any{"status": status, "labels": []string{"legion"}, "changed": changed})
	}
	childMoved := event(3, "child.status", person, map[string]any{"child_key": "ACME-2", "from": "done", "to": "todo"})
	reopened := moved(4, rule, "in_progress", "status", "closed_at")
	comment := event(5, "comment.created", rule, map[string]any{"body": "Dispatch moved this issue from `done` to `in_progress`."})
	for _, tc := range []struct {
		name  string
		after []json.RawMessage
		want  int64
	}{
		{name: "the rule's reopen and its comment", want: 4},
		{name: "a person's move to testing after it", after: []json.RawMessage{moved(6, person, "testing", "status")}, want: 4},
		{name: "a title edit after it", after: []json.RawMessage{moved(6, person, "in_progress", "title")}, want: 4},
		{name: "a close after it", after: []json.RawMessage{event(6, "issue.closed", person, map[string]any{"status": "done"})}},
		{name: "a person's todo after it", after: []json.RawMessage{moved(6, person, "todo", "status")}},
		{name: "a park after it", after: []json.RawMessage{moved(6, person, "backlog", "status")}},
		{name: "a close and the rule's second reopen after it", after: []json.RawMessage{
			event(6, "issue.closed", person, map[string]any{"status": "done"}),
			moved(7, rule, "in_progress", "status", "closed_at"),
		}, want: 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			history := append([]json.RawMessage{childMoved, reopened, comment}, tc.after...)
			if got := readAncestorReopen(t, issue, history); got != tc.want {
				t.Fatalf("ReadTaskAncestorReopen = %d, want %d", got, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		name    string
		reopen  json.RawMessage
		comment json.RawMessage
	}{
		{name: "a person's own reopen to in_progress", reopen: moved(4, person, "in_progress", "status", "closed_at")},
		{name: "a rule move of an open issue", reopen: moved(4, rule, "in_progress", "status")},
		{name: "a rule move to todo", reopen: moved(4, rule, "todo", "status", "closed_at")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := readAncestorReopen(t, issue, []json.RawMessage{childMoved, tc.reopen, comment}); got != 0 {
				t.Fatalf("ReadTaskAncestorReopen = %d, want 0", got)
			}
		})
	}
	t.Run("a gap in the history", func(t *testing.T) {
		read := func(context.Context, string, int64) (dispatch.EventPage, error) {
			return dispatch.EventPage{Events: []json.RawMessage{childMoved, comment}, Last: 5}, nil
		}
		if got, err := ReadTaskAncestorReopen(t.Context(), read, issue, 2, 5); err == nil {
			t.Fatalf("ReadTaskAncestorReopen over a history without revision 4 = %d, nil; want an error", got)
		}
	})
}

// TestTheParentStatusRulesReopenBindsARootOrAMemberToAdmission: the rule reopens every closed issue above the one a
// write reopens (INFRA-3570 R41), so its reopen binds to admission a handed-over root and a member of a tree, handed
// over or under a parent of its project, at an active status through the listing's revision. A root without the
// Legion label, a member under a parent of another project without it, a status that is not active, and a reopen
// the listing has not reached bind nothing.
func TestTheParentStatusRulesReopenBindsARootOrAMemberToAdmission(t *testing.T) {
	for _, tc := range []struct {
		name   string
		fact   DispatchIssue
		reopen bool
	}{
		{name: "a handed-over root", fact: DispatchIssue{Key: "ACME-1", Status: "in_progress", HandedOver: true, Seq: 5}, reopen: true},
		{name: "a root without the label", fact: DispatchIssue{Key: "ACME-1", Status: "in_progress", Seq: 5}},
		{name: "a member under a parent of its project", fact: DispatchIssue{Key: "ACME-2", Parent: "ACME-1", Status: "in_progress", Seq: 5}, reopen: true},
		{name: "a handed-over member under a parent of another project", fact: DispatchIssue{Key: "ACME-2", Parent: "OTHER-1", Status: "testing", HandedOver: true, Seq: 5}, reopen: true},
		{name: "a member under a parent of another project without the label", fact: DispatchIssue{Key: "ACME-2", Parent: "OTHER-1", Status: "in_progress", Seq: 5}},
		{name: "a member at todo", fact: DispatchIssue{Key: "ACME-2", Parent: "ACME-1", Status: "todo", Seq: 5}},
		{name: "a reopen past the listing", fact: DispatchIssue{Key: "ACME-2", Parent: "ACME-1", Status: "in_progress", Seq: 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.fact.AncestorReopenSeq = 4
			if got := tc.fact.AncestorReopened(); got != tc.reopen {
				t.Fatalf("AncestorReopened of %+v = %t, want %t", tc.fact, got, tc.reopen)
			}
			// A todo binds by its own rule; at an active status only the reopen binds.
			if got := tc.fact.AdmissionBound(); tc.fact.Status != "todo" && got != tc.reopen {
				t.Fatalf("AdmissionBound of %+v = %t, want %t", tc.fact, got, tc.reopen)
			}
		})
	}
	if (DispatchIssue{Key: "ACME-2", Parent: "ACME-1", Status: "in_progress", Seq: 5}).AncestorReopened() {
		t.Fatal("AncestorReopened of a fact the listing read no reopen for = true, want false")
	}
}

func readAncestorReopen(t *testing.T, issue string, history []json.RawMessage) int64 {
	t.Helper()
	through := int64(2 + len(history))
	read := func(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
		if key != issue || after < 2 || after >= through {
			return dispatch.EventPage{}, fmt.Errorf("read %s after %d, want %s after 2 through %d", key, after, issue, through)
		}
		return dispatch.EventPage{Events: history[after-2:], Last: through}, nil
	}
	got, err := ReadTaskAncestorReopen(t.Context(), read, issue, 2, through)
	if err != nil {
		t.Fatalf("ReadTaskAncestorReopen: %v", err)
	}
	return got
}
