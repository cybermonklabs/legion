package daemon

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func childTodoEvent(t *testing.T, child, parent, writer string, authorized bool) intake.DispatchIssue {
	t.Helper()
	const seq = 2
	payload := map[string]any{
		"key": child, "title": child, "status": "todo", "parent": parent, "rank": "B",
		"labels": []string{"legion"}, "resolved_repo": "acme/widgets", "blocked_by": []string{},
		"last_seq": seq, "changed": []string{"status"},
	}
	if authorized {
		payload["status_rights"] = true
	}
	raw, err := json.Marshal(map[string]any{
		"id": seq, "seq": seq, "type": "issue.updated", "project": "LEGION", "issue_key": child,
		"actor": map[string]string{"kind": "session", "id": writer}, "created_at": time.Unix(1, 0), "notify": false, "payload": payload,
	})
	if err != nil {
		t.Fatal(err)
	}
	fact, _, err := intake.DecodeDispatchEvent("LEGION", child, raw)
	if err != nil {
		t.Fatal(err)
	}
	return fact.(intake.DispatchIssue)
}

func deliverChildTodo(t *testing.T, line *ancestryLine, child, parent, writer string, authorized bool) {
	t.Helper()
	event := childTodoEvent(t, child, parent, writer, authorized)
	shown := shownUnder(child, "todo", parent, true)
	shown.LastSeq = event.Seq
	line.client.issues[child] = shown
	line.deliver(event)
}

func TestAnotherSessionsTodoOnAnUnrecordedChildRecordsNothing(t *testing.T) {
	t.Parallel()
	const tree, child = "LEGION-250", "LEGION-251"
	for _, tc := range []struct{ name, parent string }{
		{"child of the live tree", tree},
		{"parent has no daemon record", "LEGION-252"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			line := newAncestryLine(t, tree)
			if tc.parent != tree {
				line.client.issues[tc.parent] = shownUnder(tc.parent, "triage", tree, false)
			}
			deliverChildTodo(t, line, child, tc.parent, "ses-unrelated", false)
			if slotted, got := line.slotted(child); slotted || got != nil {
				t.Fatalf("an unmarked session todo of the labelled child %s recorded %#v, admitted %t; want neither", child, got, slotted)
			}
		})
	}
}

func TestAnAuthorizedTodoKeepsTheBoundChildsGeneration(t *testing.T) {
	t.Parallel()
	const tree, child = "LEGION-250", "LEGION-251"
	bound := recordedOn(child, tree, "triage")
	bound.Parent, bound.Phase, bound.DispatchStatus, bound.LastDispatchSeq = record.ParentOf(tree), phase.Admitted, "triage", 1
	line := newAncestryLine(t, tree, bound)
	deliverChildTodo(t, line, child, tree, "ses-managing-architect", true)
	if _, got := line.slotted(child); got == nil || got.Tree != tree || got.Generation != bound.Generation || got.Status == "triage" {
		t.Fatalf("authorized todo recorded %#v; want %s's generation %d runnable in %s", got, child, bound.Generation, tree)
	}
}

func TestAChildTodoDeliveredAfterAPauseDoesNotStartItsWork(t *testing.T) {
	t.Parallel()
	const tree, child = "LEGION-250", "LEGION-251"
	bound := recordedOn(child, tree, "triage")
	bound.Parent, bound.Phase, bound.DispatchStatus, bound.LastDispatchSeq = record.ParentOf(tree), phase.Admitted, "triage", 1
	line := newAncestryLine(t, tree, bound)
	event := childTodoEvent(t, child, tree, "ses-managing-architect", true)
	shown := shownUnder(child, "backlog", tree, true)
	shown.LastSeq = event.Seq + 1
	line.client.issues[child] = shown
	line.deliver(event)
	if slotted, got := line.slotted(child); slotted || got == nil || got.Generation != bound.Generation || got.Status != "triage" {
		t.Fatalf("the older Todo recorded %#v with slot %t before the backlog event, want unchanged child work with no slot", got, slotted)
	}
	line.deliver(intake.DispatchIssue{Key: child, Seq: shown.LastSeq, Parent: tree, Status: "backlog", PersonActor: "operator"})
	if slotted, got := line.slotted(child); slotted || got == nil || got.Status != "backlog" {
		t.Fatalf("the newer backlog recorded %#v with slot %t, want backlog with no slot", got, slotted)
	}
}
