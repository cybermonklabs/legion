package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func childStatusEvent(t *testing.T, issue dispatch.Issue, actor dispatch.Actor, authorized bool) intake.DispatchIssue {
	t.Helper()
	payload := map[string]any{
		"key": issue.Key, "title": issue.Title, "status": issue.Status, "parent": issue.Parent, "rank": issue.Rank,
		"labels": issue.Labels, "resolved_repo": issue.ResolvedRepo, "blocked_by": issue.BlockedBy,
		"last_seq": issue.LastSeq, "changed": []string{"status"},
	}
	if authorized {
		payload["status_rights"] = true
	}
	raw := issueEvent(issue.Key, issue.LastSeq, "issue.updated", actor, payload)
	fact, _, err := intake.DecodeDispatchEvent("LEGION", issue.Key, raw)
	if err != nil {
		t.Fatal(err)
	}
	return fact.(intake.DispatchIssue)
}

func deliverChildTodo(t *testing.T, line *ancestryLine, child, parent, writer string, authorized bool) {
	t.Helper()
	shown := shownUnder(child, "todo", parent, true)
	shown.LastSeq, shown.Labels = 2, []string{"legion"}
	line.client.issues[child] = shown
	line.deliver(childStatusEvent(t, shown, dispatch.Actor{Kind: "session", ID: writer}, authorized))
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
	todo := shownUnder(child, "todo", tree, true)
	todo.LastSeq, todo.Labels = 2, []string{"legion"}
	event := childStatusEvent(t, todo, dispatch.Actor{Kind: "session", ID: "ses-managing-architect"}, true)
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

	line.client.failing = child
	if _, err := line.w.prepareRepository(t.Context(), event); err != nil {
		t.Fatalf("prepare the replay of outdated Todo sequence %d while Dispatch cannot read the child: %v", event.Seq, err)
	}
}
