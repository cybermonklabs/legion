package admit

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The tester's red test of INFRA-4730 at 19287708 (the implementer's deferral in implement handoff
// v9, deep-worker DropKept: "if the controller sends the same stop with children=include twice while
// the first row is still queued, the second call's drop of the first row briefly takes the children
// back into work"). Ruling dispatch://INFRA-4730/comment/6ec85067-a4c2-4dbb-9f33-abfa048cce93,
// item 1: "Then no pass reads a child in work under a root that is out of work, and readPass marks
// nothing." The controller's backlog with children include on LEGION-1 counts the backlog on every
// member and queues its row. While that row is still queued, the controller sends a plain backlog
// on LEGION-1. The call is either refused (CHILDREN_ARGUMENT_REQUIRED: Dispatch still shows the
// members in work, so the plain backlog would leave them in work under an issue out of work), or
// it leaves no member in work under LEGION-1 while the record counts LEGION-1 out of work: no pass
// then starts a member's role, and none marks a member as holding its own gate.
func TestAPlainBacklogOverAQueuedChildrenIncludeBacklogLeavesNoMemberInWorkUnderTheStoppedRoot(t *testing.T) {
	t.Parallel()
	rig := seedOwnerTree(t, nil)
	seedApprovedGate(t, rig.pool, ownerRoot, 1, 1)
	gateMarkPhases(t, rig)
	rig.controllerCall("red8-include-backlog", intake.StatusCallIssue{Key: ownerRoot, Status: "backlog", Children: intake.IncludeArgument})
	for _, key := range gateMarkMembers {
		if got := issue(t, rig.pool, key); record.InLegionsWork(got) {
			t.Fatalf("premise: %s after the controller's backlog with children include stands in Legion's work (%s, %s)", key, got.Phase, got.Status)
		}
	}
	mark := irrLastID(t, rig)
	result, err := intake.ApplyFact(context.Background(), rig.pool, "api", "red8-plain-backlog",
		intake.StatusCall{Op: intake.SetStatusCall, Issues: []intake.StatusCallIssue{{Key: ownerRoot, Status: "backlog"}}},
		blockers.NewMirror(record.NewStore(), testProject), rig.engine, rig.admission)
	if err != nil {
		t.Fatalf("the controller's plain backlog on %s: %v", ownerRoot, err)
	}
	if result.Refusal != nil {
		t.Logf("the controller's plain backlog on %s was refused %s: %s", ownerRoot, result.Refusal.Code, result.Refusal.Message)
	}
	tick(t, rig.pool, rig.admission, "red8-pass")
	root := issue(t, rig.pool, ownerRoot)
	for _, key := range gateMarkMembers {
		got := issue(t, rig.pool, key)
		t.Logf("after the plain backlog and a pass: %s %s %s (Dispatch %s), holds its gate %t; %s %s %s", key, got.Phase, got.Status, got.DispatchStatus, got.HoldsGate,
			ownerRoot, root.Phase, root.Status)
		if record.InLegionsWork(got) && !record.InLegionsWork(root) {
			t.Errorf("%s stands in Legion's work (%s, %s) under %s, which the record counts out of work (%s, %s; Dispatch %s)",
				key, got.Phase, got.Status, ownerRoot, root.Phase, root.Status, root.DispatchStatus)
		}
		if got.HoldsGate {
			t.Errorf("%s holds its own gate (issues.holds_gate) after the plain backlog and a pass, want no mark: it never ran as a root in Dispatch", key)
		}
		for _, row := range irrRowsAfter(t, rig, mark) {
			if start, ok := row.payload.(record.SuperviseRequest); ok && row.issue == key && start.Op == "start" && !record.InLegionsWork(root) {
				t.Errorf("a start of %s's %s was queued while %s stands out of work (%s, %s): %s", key, start.Role, ownerRoot, root.Phase, root.Status, irrDescribe(row))
			}
		}
	}
}
