package daemon

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

var (
	nativeManager    = dispatch.Actor{Kind: "session", ID: managingSession}
	nativePerson     = dispatch.Actor{Kind: "user", ID: "a-person"}
	nativeController = dispatch.Actor{Kind: "session", ID: "ses-controller"}
)

func nativeChildMove(seq int64, actor dispatch.Actor, status, statusRole string, changed ...string) json.RawMessage {
	fields := map[string]any{"parent": doorRoot, "rank": "V", "labels": []string{}}
	if statusRole != "" {
		fields["status_role"] = statusRole
	}
	if len(changed) != 0 {
		fields["changed"] = changed
	}
	return nativeStatusMove(doorChild, seq, actor, status, fields)
}

type nativeChildRig struct {
	*childArchitectRig
	board *nativeStopBoard
	queue *taskIssueQueue
}

func newNativeChildRig(t *testing.T) *nativeChildRig {
	t.Helper()
	rig := newChildArchitectRig(t)
	// The native worker reads its own board (nativeStopBoard), so the outbox keeps the fake's own
	// Dispatch here: on the child-architect board too, the child would have two histories.
	rig.dispatch.issueRow, rig.dispatch.statusWritten = nil, nil
	rig.runner.dispatch = rig.dispatch
	board := &nativeStopBoard{events: map[int64]json.RawMessage{}, children: map[string][]dispatch.IssueSummary{}}
	return &nativeChildRig{childArchitectRig: rig, board: board, queue: nativeStopQueue(t, rig.pool, rig.records, board, rig.handlers...)}
}

func newNativeRunningChild(t *testing.T) *nativeChildRig {
	t.Helper()
	rig := newNativeChildRig(t)
	rig.deliver(2, nativeChildMove(2, doorRootArchitect, "todo", ""), "todo", 2)
	if got := readIssue(t, rig.pool, doorChild); got == nil || !record.InWorkflow(*got) {
		t.Fatalf("premise: the released child stands %+v, want it in the workflow", got)
	}
	return rig
}

func (r *nativeChildRig) deliver(seq int64, event json.RawMessage, status string, revision int64) {
	r.t.Helper()
	if event != nil {
		r.board.events[1000+seq] = event
	}
	r.dispatch.issue = childAt(status, revision)
	snapshot := dispatch.WorkflowSnapshot{Issue: doorChild, Project: "LEGION", Open: status != record.DoneStatus, Status: status,
		Revision: revision, Parent: &dispatch.WorkflowTaskReference{Issue: doorRoot, TaskKey: "default/child"}}
	if _, err := r.queue.applyLifecycle(r.t.Context(), snapshot, nativeLifecycleHint(doorChild, seq), r.queue.work.dispatch.IssueEvent); err != nil {
		r.t.Fatalf("the native worker's apply of %s at %d: %v", doorChild, seq, err)
	}
	r.drain()
}

// TestANativeManagingSessionsTodoReentersTheChildItParkedOnce: on the new daemon's route the
// managing session's todo of the child it parked, which Dispatch commits with the session as its
// actor and no status_role, reaches the workflow through the native issue worker and re-enters the
// child once, at its own revision, with no backlog written back. The redelivered todo, and the same
// todo read again after the child was parked again, re-enter nothing more.
func TestANativeManagingSessionsTodoReentersTheChildItParkedOnce(t *testing.T) {
	t.Parallel()
	rig := newNativeRunningChild(t)
	rig.deliver(3, nativeChildMove(3, nativeManager, "backlog", "managing_parent"), "backlog", 3)
	parked := readIssue(t, rig.pool, doorChild)
	if parked.Phase != phase.Done || parked.Status != "backlog" || parked.StoppedBy != "" {
		t.Fatalf("premise: the managing park left the child %s/%s stopped by %q, want done/backlog with no mark", parked.Phase, parked.Status, parked.StoppedBy)
	}

	writes := len(rig.dispatch.statuses)
	rig.deliver(4, nativeChildMove(4, nativeManager, "todo", ""), "todo", 4)
	child := readIssue(t, rig.pool, doorChild)
	if !record.InWorkflow(*child) || child.Generation != parked.Generation+1 || child.LastDispatchSeq != 4 {
		t.Fatalf("the managing session's todo left the child %s/%s at generation %d, sequence %d; want it re-entered at generation %d at sequence 4",
			child.Phase, child.Status, child.Generation, child.LastDispatchSeq, parked.Generation+1)
	}
	if back := rig.dispatch.statuses[writes:]; slices.Contains(back, "backlog") {
		t.Fatalf("after the managing session's todo the daemon wrote statuses %v, want no backlog", back)
	}

	rig.deliver(4, nil, "todo", 4)
	if got := readIssue(t, rig.pool, doorChild); got.Generation != child.Generation || !record.InWorkflow(*got) {
		t.Fatalf("the redelivered todo left the child %s/%s at generation %d, want generation %d kept", got.Phase, got.Status, got.Generation, child.Generation)
	}

	rig.deliver(5, nativeChildMove(5, nativeManager, "backlog", "managing_parent"), "backlog", 5)
	again := readIssue(t, rig.pool, doorChild)
	if again.Phase != phase.Done || again.Status != "backlog" {
		t.Fatalf("premise: the second managing park left the child %s/%s, want done/backlog", again.Phase, again.Status)
	}
	rig.deliver(4, nil, "backlog", 5)
	if got := readIssue(t, rig.pool, doorChild); got.Phase != phase.Done || got.Status != "backlog" || got.Generation != again.Generation {
		t.Fatalf("the todo at 4 read again after the park at 5 moved the child to %s/%s at generation %d, want it parked at generation %d",
			got.Phase, got.Status, got.Generation, again.Generation)
	}
}

// TestANativeManagingSessionsTodoReleasesAChildNoTaskBinds: a parent whose plan names no role binds
// none of its children to a task, so Dispatch's workflow read of such a child names no parent task.
// The managing session's todo of that child reaches the workflow all the same, through the native
// issue worker: the child enters its parent's tree, as a child a task binds does. Only the todo's
// own event names that parent, so a person's later move of the child to another parent, or off any
// parent, supersedes the todo, and the child does not enter the old parent's tree; a later title
// edit is the control that a later revision alone supersedes nothing.
func TestANativeManagingSessionsTodoReleasesAChildNoTaskBinds(t *testing.T) {
	t.Parallel()
	later := func(parent any, changed string) json.RawMessage {
		return nativeStatusMove(doorChild, 3, nativePerson, "todo", map[string]any{"parent": parent, "rank": "V", "labels": []string{},
			"changed": []string{changed}})
	}
	for _, tc := range []struct {
		name   string
		later  json.RawMessage
		enters bool
	}{
		{name: "read at its own revision", enters: true},
		{name: "control: a person's later title edit", later: later(doorRoot, "title"), enters: true},
		{name: "a person's later move of the child under another parent", later: later("LEGION-900", "parent")},
		{name: "a person's later move of the child off any parent", later: later(nil, "parent")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newNativeChildRig(t)
			rig.board.events[1002] = nativeChildMove(2, doorRootArchitect, "todo", "")
			revision := int64(2)
			if tc.later != nil {
				rig.board.events[1003], revision = tc.later, 3
			}
			rig.dispatch.issue = childAt("todo", revision)
			unbound := dispatch.WorkflowSnapshot{Issue: doorChild, Project: "LEGION", Open: true, Status: "todo", Revision: revision}
			if _, err := rig.queue.applyLifecycle(t.Context(), unbound, nativeLifecycleHint(doorChild, 2), rig.queue.work.dispatch.IssueEvent); err != nil {
				t.Fatalf("the native worker's apply of %s at 2: %v", doorChild, err)
			}
			rig.drain()
			got := readIssue(t, rig.pool, doorChild)
			if entered := got != nil && record.InWorkflow(*got) && got.Tree == doorRoot; entered != tc.enters {
				t.Fatalf("the managing session's todo of a child no task binds, %s, left it %+v; want it in %s's tree: %t",
					tc.name, got, doorRoot, tc.enters)
			}
		})
	}
}

// TestANativeManagingSessionsTodoKeepsAnotherStopAndARunningChild: through the native issue worker
// the managing session's todo clears no stop that a person's or the controller's park made, so the
// child stays held, and a running child keeps its run.
func TestANativeManagingSessionsTodoKeepsAnotherStopAndARunningChild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		park json.RawMessage
	}{
		{name: "a person's park", park: nativeChildMove(3, nativePerson, "backlog", "")},
		{name: "the controller's park", park: nativeChildMove(3, nativeController, "backlog", string(claim.RoleController))},
		{name: "a running child"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newNativeRunningChild(t)
			seq := int64(3)
			if tc.park != nil {
				rig.deliver(3, tc.park, "backlog", 3)
				if held := readIssue(t, rig.pool, doorChild); held.StoppedBy != doorChild || held.Phase != phase.Done {
					t.Fatalf("premise: %s left the child %s/%s stopped by %q, want done and held by its own stop", tc.name, held.Phase, held.Status, held.StoppedBy)
				}
				seq = 4
			}
			before := readIssue(t, rig.pool, doorChild)
			rig.deliver(seq, nativeChildMove(seq, nativeManager, "todo", ""), "todo", seq)
			got := readIssue(t, rig.pool, doorChild)
			if got.Generation != before.Generation || got.Phase != before.Phase || got.StoppedBy != before.StoppedBy || got.StopSeq != before.StopSeq {
				t.Fatalf("after %s the managing session's todo moved the child from %s at generation %d stopped by %q at %d to %s at generation %d stopped by %q at %d; want it kept",
					tc.name, before.Phase, before.Generation, before.StoppedBy, before.StopSeq, got.Phase, got.Generation, got.StoppedBy, got.StopSeq)
			}
		})
	}
}

// TestANativeManagingSessionsReopenOfAClosedChildReentersIt: the child's run ended and Dispatch
// closed it. The managing session's move of it back to todo reopens it, and the native issue worker
// gives that todo to the workflow as for a parked child: the child re-enters at its next generation.
// No person's reopen is read here, so no failure of the closed period is carried.
func TestANativeManagingSessionsReopenOfAClosedChildReentersIt(t *testing.T) {
	t.Parallel()
	rig := newNativeChildRig(t)
	closed := rig.member(doorChild, doorRoot, phase.Done, record.DoneStatus, "V")
	closed.DispatchStatus, closed.LastDispatchSeq = record.DoneStatus, 2
	rig.put(closed)
	rig.deliver(3, nativeChildMove(3, nativeManager, "todo", "", "status", "closed_at"), "todo", 3)
	got := readIssue(t, rig.pool, doorChild)
	if !record.InWorkflow(*got) || got.Generation != closed.Generation+1 || got.LastDispatchSeq != 3 || got.StoppedBy != "" {
		t.Fatalf("the managing session's reopen left the closed child %s/%s at generation %d, sequence %d, stopped by %q; want it re-entered at generation %d at sequence 3",
			got.Phase, got.Status, got.Generation, got.LastDispatchSeq, got.StoppedBy, closed.Generation+1)
	}
}
