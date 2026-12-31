package workflow

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestAPersonsTodoOfARootNoStopHeldInThisFactMarksNoListedResume: on the native route the listed
// resume, which lets admission take a person's todo that a listing recorded first, is only for the
// root whose stop the issue worker's custody write cleared in this same fact. A closed root that no
// stop holds, whose record already shows Dispatch's todo at the event's own sequence, gets no such
// mark: admission reads that event as outdated, as before any listing resume.
func TestAPersonsTodoOfARootNoStopHeldInThisFactMarksNoListedResume(t *testing.T) {
	t.Parallel()
	root := record.Issue{Key: "LEGION-1", Tree: "LEGION-1", Project: "LEGION", Phase: phase.Done, Status: record.DoneStatus,
		DispatchStatus: "todo", HandedOver: true, LastDispatchSeq: 4}
	todo := intake.DispatchIssue{Key: root.Key, Seq: 4, Type: "issue.updated", Status: "todo", HandedOver: true,
		PersonActor: "smoke", StatusChanged: true}
	if !root.Readmittable() || !TodoMoveClearsStop(root, todo) {
		t.Fatalf("premise: the closed root re-admits on a todo (%t) and the person's todo is an authorized move back to todo (%t); want both",
			root.Readmittable(), TodoMoveClearsStop(root, todo))
	}
	if listedTodoResumes(record.WithIssueWrites(context.Background()), root, todo) {
		t.Fatalf("the person's todo at %d of %s, which no stop held in this fact, marks a listed resume; want none: only a stop this fact "+
			"cleared lets admission take a todo the record already shows", todo.Seq, root.Key)
	}
}
