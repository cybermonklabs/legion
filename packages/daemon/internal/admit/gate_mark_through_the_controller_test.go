package admit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The tester's red tests of INFRA-4730 at 5f847898, on the architect's ruling
// dispatch://INFRA-4730/comment/2556444e-d01d-49ee-aba2-c0f5391b87a1 through the controller's set_status
// with an include option (R24), whose own write the daemon counts before Dispatch's echoes (R16).

// gateMarkMembers is every issue of the owner tree under its root (seedOwnerTree).
var gateMarkMembers = []string{ownerChild, ownerGrandchild, ownerSibling, ownerNephew}

// gateMarkPhases is the phase each member stands in after the tree's settle.
func gateMarkPhases(t *testing.T, rig *ownerRig) map[string]phase.Phase {
	t.Helper()
	stood := make(map[string]phase.Phase, len(gateMarkMembers))
	for _, key := range gateMarkMembers {
		stood[key] = issue(t, rig.pool, key).Phase
	}
	return stood
}

// gateMarkLog logs each member's record as it stands, for the reader of the Job log.
func gateMarkLog(t *testing.T, rig *ownerRig, when string) {
	t.Helper()
	for _, key := range append([]string{ownerRoot}, gateMarkMembers...) {
		got := issue(t, rig.pool, key)
		t.Logf("%s: %s phase=%s status=%s dispatch=%s holds_gate=%t in_work=%t", when, key, got.Phase, got.Status, got.DispatchStatus,
			got.HoldsGate, record.InLegionsWork(got))
	}
}

// assertNoMemberGate is the ruling's check (dispatch://INFRA-4730/comment/2556444e): after the
// root's stop and return and the members' return, every member is back at work in the phase it
// stood in, none carries HoldsGate, each has the root as its gate root, and LEGION-2's merge is held
// on no step of an unregistered gate.
func assertNoMemberGate(t *testing.T, rig *ownerRig, stood map[string]phase.Phase) {
	t.Helper()
	var child record.Issue
	for _, key := range gateMarkMembers {
		back := issue(t, rig.pool, key)
		if !record.InLegionsWork(back) || back.Phase != stood[key] {
			t.Fatalf("premise: %s after the return = phase %s, status %s, want it back at work in %s", key, back.Phase, back.Status, stood[key])
		}
		if back.HoldsGate {
			t.Errorf("%s after the stop and return of %s holds its own gate (issues.holds_gate), want no mark: it never ran as a root in Dispatch", key, ownerRoot)
		}
		if key == ownerChild {
			child = back
		}
	}
	inTx(t, rig.pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		chains, err := record.ReadChainsOf(ctx, tx, records, testProject, gateMarkMembers)
		if err != nil {
			t.Fatalf("read the chains: %v", err)
		}
		for _, key := range gateMarkMembers {
			if chains.HoldsOwnGate(key) || chains.GateRoot(key) != ownerRoot {
				t.Errorf("%s holds its own gate %t under gate root %q, want no gate of its own under %s", key, chains.HoldsOwnGate(key), chains.GateRoot(key), ownerRoot)
			}
		}
		root := chains.StateTree(ownerChild)
		rows, err := records.GatesOf(ctx, tx, root)
		if err != nil {
			t.Fatalf("read the gate of %s: %v", root, err)
		}
		if step, _, held := classify.MergeHold(rig.engine.GatedSteps(), rows, root == ownerChild && chains.HoldsOwnGate(ownerChild), child); held {
			t.Errorf("the merge of %s is held on step %q of %s's gate, want it held on no step: %s's gate stands approved", ownerChild, step, root, ownerRoot)
		}
	})
}

// Ruling dispatch://INFRA-4730/comment/2556444e-d01d-49ee-aba2-c0f5391b87a1: "root stops (with a
// stopped member under it), admission passes run, root returns, member runs — member does not carry
// HoldsGate and its merge is not held on an unregistered gate." Here the root stops by the
// controller's set_status backlog with children include (R24: Dispatch moves the open issues under
// it with it, deepest first, then the root). The daemon counts its own write on the root before
// the echo (R16), and the children's moves only by their events, so between the count and the
// children's echoes the record shows the root out of work and its children in work: admission
// passes run there (the call's own pass, and a tick). Then Dispatch's events arrive in its order,
// a person returns the root and then each member.
func TestAControllersStopWithChildrenIncludeThenReturnMarksNoMemberAsHoldingItsOwnGate(t *testing.T) {
	rig := seedOwnerTree(t, nil)
	seedApprovedGate(t, rig.pool, ownerRoot, 1, 1)
	stood := gateMarkPhases(t, rig)
	gateMarkLog(t, rig, "settled")

	call := intake.StatusCall{Op: intake.SetStatusCall, Issues: []intake.StatusCallIssue{{Key: ownerRoot, Status: "backlog", Children: intake.IncludeArgument}}}
	result, err := intake.ApplyFact(context.Background(), rig.pool, "api", "gatemark-set-status-backlog", call,
		blockers.NewMirror(record.NewStore(), testProject), rig.engine, rig.admission)
	if err != nil || result.Refusal != nil {
		t.Fatalf("premise: the controller's set_status backlog with children include on %s = %+v, %v, want it taken", ownerRoot, result.Refusal, err)
	}
	if got := issue(t, rig.pool, ownerRoot); record.InLegionsWork(got) {
		t.Fatalf("premise: %s after the counted backlog = phase %s status %s, want it out of Legion's work", ownerRoot, got.Phase, got.Status)
	}
	gateMarkLog(t, rig, "after the counted set_status")
	tick(t, rig.pool, rig.admission, "gatemark-tick-window")
	gateMarkLog(t, rig, "after a tick before the echoes")

	// Dispatch's writes of the call (status_change.go: for a status not started, the descendants
	// deepest first, then the issue named), each an event of the daemon's own credential.
	rig.deliverStatusWrites(ownerRoot)
	for _, key := range []string{ownerGrandchild, ownerNephew, ownerChild, ownerSibling, ownerRoot} {
		rig.echo(key, "backlog")
	}
	tick(t, rig.pool, rig.admission, "gatemark-tick-stopped")
	gateMarkLog(t, rig, "stopped")
	for _, key := range gateMarkMembers {
		if got := issue(t, rig.pool, key); record.InLegionsWork(got) {
			t.Fatalf("premise: %s after its backlog echo = phase %s status %s, want it out of Legion's work", key, got.Phase, got.Status)
		}
	}

	rig.write(ownerRoot, "todo", "")
	tick(t, rig.pool, rig.admission, "gatemark-tick-root-back")
	for _, key := range []string{ownerChild, ownerSibling, ownerGrandchild, ownerNephew} {
		rig.write(key, "todo", "")
	}
	tick(t, rig.pool, rig.admission, "gatemark-tick-back")
	gateMarkLog(t, rig, "returned")

	assertNoMemberGate(t, rig, stood)
}

// The ruling's second shape: a member stopped by a person while its root was at work, passes run,
// then the root stops (its other members first, as Dispatch orders a stop), passes run while the
// whole tree is out of work, the root returns, and then every member, the long-stopped one last.
func TestAMemberStoppedWhileItsRootWorkedThenTheRootStopsAndReturnsHoldsNoGate(t *testing.T) {
	rig := seedOwnerTree(t, nil)
	seedApprovedGate(t, rig.pool, ownerRoot, 1, 1)
	stood := gateMarkPhases(t, rig)

	rig.write(ownerGrandchild, "backlog", "")
	rig.write(ownerChild, "backlog", "")
	tick(t, rig.pool, rig.admission, "gatemark2-tick-member-stopped")
	tick(t, rig.pool, rig.admission, "gatemark2-tick-member-stopped-2")
	for _, key := range []string{ownerNephew, ownerSibling, ownerRoot} {
		rig.write(key, "backlog", "")
	}
	tick(t, rig.pool, rig.admission, "gatemark2-tick-tree-stopped")
	tick(t, rig.pool, rig.admission, "gatemark2-tick-tree-stopped-2")
	gateMarkLog(t, rig, "stopped")

	rig.write(ownerRoot, "todo", "")
	tick(t, rig.pool, rig.admission, "gatemark2-tick-root-back")
	rig.write(ownerSibling, "todo", "")
	rig.write(ownerNephew, "todo", "")
	tick(t, rig.pool, rig.admission, "gatemark2-tick-sibling-back")
	rig.write(ownerChild, "todo", "")
	rig.write(ownerGrandchild, "todo", "")
	tick(t, rig.pool, rig.admission, "gatemark2-tick-back")
	gateMarkLog(t, rig, "returned")

	assertNoMemberGate(t, rig, stood)
}

// The same through the other option (R24): the whole tree stopped by persons (deepest first, then
// the root), passes run, then the controller's set_status todo on LEGION-2 with parent include,
// which Dispatch writes as LEGION-1's in_progress first and then LEGION-2's todo
// (status_change.go: the ancestors include_parent moves, highest first; then the issue). The daemon
// counts its write on LEGION-2 before the echo (R16), and LEGION-1's move only by its event, so
// between them the record shows LEGION-2 in work under a root out of work: passes run there. Then
// the echoes, and persons return every other member. LEGION-2 was never a root in Dispatch.
func TestAControllersTodoWithParentIncludeMarksNoMemberAsHoldingItsOwnGate(t *testing.T) {
	rig := seedOwnerTree(t, nil)
	seedApprovedGate(t, rig.pool, ownerRoot, 1, 1)
	stood := gateMarkPhases(t, rig)
	for _, key := range []string{ownerGrandchild, ownerNephew, ownerChild, ownerSibling, ownerRoot} {
		rig.write(key, "backlog", "")
	}
	tick(t, rig.pool, rig.admission, "gatemark3-tick-stopped")
	gateMarkLog(t, rig, "stopped")

	call := intake.StatusCall{Op: intake.SetStatusCall, Issues: []intake.StatusCallIssue{{Key: ownerChild, Status: "todo", Parent: intake.IncludeArgument}}}
	result, err := intake.ApplyFact(context.Background(), rig.pool, "api", "gatemark3-set-status-todo", call,
		blockers.NewMirror(record.NewStore(), testProject), rig.engine, rig.admission)
	if err != nil || result.Refusal != nil {
		t.Fatalf("premise: the controller's set_status todo with parent include on %s = %+v, %v, want it taken", ownerChild, result.Refusal, err)
	}
	if got := issue(t, rig.pool, ownerChild); !record.InLegionsWork(got) {
		t.Fatalf("premise: %s after the counted todo = phase %s status %s, want it back in Legion's work", ownerChild, got.Phase, got.Status)
	}
	gateMarkLog(t, rig, "after the counted set_status")
	tick(t, rig.pool, rig.admission, "gatemark3-tick-window")

	rig.deliverStatusWrites(ownerChild)
	rig.echo(ownerRoot, "in_progress")
	rig.echo(ownerChild, "todo")
	tick(t, rig.pool, rig.admission, "gatemark3-tick-echoed")
	for _, key := range []string{ownerSibling, ownerGrandchild, ownerNephew} {
		rig.write(key, "todo", "")
	}
	tick(t, rig.pool, rig.admission, "gatemark3-tick-back")
	gateMarkLog(t, rig, "returned")

	if root := issue(t, rig.pool, ownerRoot); !record.InLegionsWork(root) {
		t.Fatalf("premise: %s after its in_progress echo = phase %s status %s, want it back in Legion's work", ownerRoot, root.Phase, root.Status)
	}
	assertNoMemberGate(t, rig, stood)
}
