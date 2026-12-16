package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A person's move of a root to backlog, or the removal of its legion label, stops every issue
// below it as well as the root (design row 31 of dispatch://INFRA-3570/artifact/design-2026-12-15-md,
// row 35): the daemon reads the child's ancestors, finds one stopped, and pauses the child through
// the backlog's own save, so its work is saved and its agents stop with their sessions kept. No
// status is written to Dispatch for the child, which keeps the status it shows. The root's todo, or
// the label put back, brings the child back to the same work: its pause ends at the same
// generation and phase, and its architect resumes on its session (R36).
func TestAStoppedRootStopsTheChildBelowItAndItsReturnRestoresTheChild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		stop, back intake.DispatchIssue
	}{
		{name: "a move to backlog", stop: rootMoved(5, record.BacklogStatus, dispatch.LegionLabel), back: rootMoved(7, "todo", dispatch.LegionLabel)},
		{name: "the label taken off", stop: rootMoved(5, "in_progress"), back: rootMoved(7, "in_progress", dispatch.LegionLabel)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newChildArchitectRig(t)
			rootArchitect := superviseRunningRoot(t, rig)
			handleAll(t, rig.machine(doorRoot, claim.RoleArchitect), supervise.StreamTurnEnd{Claim: rootArchitect.Token})
			before, childArchitect := startedChild(t, rig)
			wrote := len(rig.dispatch.statuses)

			rig.apply("stop", tc.stop)
			rig.drain()
			if _, err := rig.pool.Exec(rig.ctx, `update outbox set next_at = now() where issue in ($1, $2)`, doorRoot, doorChild); err != nil {
				t.Fatal(err)
			}
			rig.drain()

			child := readIssue(t, rig.pool, doorChild)
			if child.Backlog == nil || child.Backlog.SavedAt == nil || child.Backlog.ReleasedAt == nil || child.Status != before.Status ||
				child.Phase != before.Phase || child.Generation != before.Generation || slotHeld(t, rig.pool, doorChild) {
				t.Fatalf("the child after its root stopped = %s at generation %d, status %s, pause %+v, slot held %t; want a saved pause that gave its slot back at %s and %d, its status %s kept",
					child.Phase, child.Generation, child.Status, child.Backlog, slotHeld(t, rig.pool, doorChild), before.Phase, before.Generation, before.Status)
			}
			if stopped := rig.machine(doorChild, claim.RoleArchitect).Claim(); stopped.State == childArchitect.State || stopped.Session != childArchitect.Session {
				t.Fatalf("the child's architect after its root stopped = %+v, want it stopped with its session %s kept", stopped, childArchitect.Session)
			}
			if got := rig.dispatch.statuses[wrote:]; len(got) != 0 {
				t.Fatalf("the stop wrote the statuses %v to Dispatch, want none", got)
			}
			called := len(rig.rt.Calls())

			rig.apply("back", tc.back)
			rig.drain()
			child = readIssue(t, rig.pool, doorChild)
			if child.Backlog != nil || child.Generation != before.Generation || child.Phase != before.Phase {
				t.Fatalf("the child after its root came back = %s at generation %d, pause %+v; want %s at %d with no pause",
					child.Phase, child.Generation, child.Backlog, before.Phase, before.Generation)
			}
			launches := launchesSince(rig.rt, childArchitect.Token, called)
			if len(launches) != 1 || launches[0].Method != "Resume" || launches[0].Spec.ResumeSessionFile != childArchitect.SessionFile {
				t.Fatalf("the root's return launched the child's architect %+v, want one resume of %s", launches, childArchitect.SessionFile)
			}
		})
	}
}

// stopRoot applies stop, a person's Dispatch event of the rig's root, and runs every row that waits
// for its stops again.
func stopRoot(t *testing.T, rig *childArchitectRig, id string, stop intake.DispatchIssue) {
	t.Helper()
	rig.apply(id, stop)
	rig.drain()
	if _, err := rig.pool.Exec(rig.ctx, `update outbox set next_at = now() where issue in ($1, $2)`, doorRoot, doorChild); err != nil {
		t.Fatal(err)
	}
	rig.drain()
}

// The tree model's fault witness "stop of only the root" (Cores/Tree/Cases.lean on
// origin/infra-6532/tree-model, report "Table cases"): 1 todo, 2 in_progress under 1, and 1 has
// not started a run of its own. After a hold of 1, the engine's set must not hold 2: a hold stops
// the work at and below the issue whatever ran of the issue itself (rule 2, design row 31). So the
// child is paused with its status kept, and nothing of it starts while 1 stays held.
func TestAHoldOfARootThatNeverRanStopsTheChildBelowIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		stop intake.DispatchIssue
	}{
		{name: "setStatus 1 backlog", stop: rootMoved(5, record.BacklogStatus, dispatch.LegionLabel)},
		{name: "setStatus 1 icebox", stop: rootMoved(5, "icebox", dispatch.LegionLabel)},
		{name: "setLabel 1 false", stop: rootMoved(5, "todo")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newChildArchitectRig(t)
			// 1 todo with no run of its own: no slot, and its run never stood in a phase.
			if _, err := rig.pool.Exec(rig.ctx, `update issues set status = 'todo', taken_back = false where key = $1`, doorRoot); err != nil {
				t.Fatal(err)
			}
			if _, err := rig.pool.Exec(rig.ctx, `delete from slots where issue = $1`, doorRoot); err != nil {
				t.Fatal(err)
			}
			before, childArchitect := startedChild(t, rig)
			wrote := len(rig.dispatch.statuses)

			stopRoot(t, rig, "hold-1", tc.stop)

			child := readIssue(t, rig.pool, doorChild)
			if child.Backlog == nil || child.Status != before.Status || slotHeld(t, rig.pool, doorChild) {
				t.Fatalf("2 after the hold of 1 = status %s, pause %+v, slot held %t; want it paused at its status %s with no slot",
					child.Status, child.Backlog, slotHeld(t, rig.pool, doorChild), before.Status)
			}
			if stopped := rig.machine(doorChild, claim.RoleArchitect).Claim(); stopped.State == childArchitect.State {
				t.Fatalf("2's architect after the hold of 1 = %+v, want it stopped", stopped)
			}
			if got := rig.dispatch.statuses[wrote:]; len(got) != 0 {
				t.Fatalf("the hold of 1 wrote the statuses %v to Dispatch, want none", got)
			}
		})
	}
}

// The tree model's engine cases from `good` (Cores/Tree/Cases.lean): a hold of 1, or its label
// taken off, drops 2 from the engine's set while 2 keeps todo; 1 back in the workflow with its
// label puts 2 back, so the set equals rule 2's again; and every record is back where it was.
// No status is written to Dispatch for 2 either way.
func TestTheTreeModelsHoldAndReturnCasesFromGood(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		stop, back intake.DispatchIssue
	}{
		{name: "setStatus 1 backlog, then setStatus 1 in_progress", stop: rootMoved(5, record.BacklogStatus, dispatch.LegionLabel),
			back: rootMoved(7, "in_progress", dispatch.LegionLabel)},
		{name: "setLabel 1 false, then setLabel 1 true", stop: rootMoved(5, "in_progress"), back: rootMoved(7, "in_progress", dispatch.LegionLabel)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newChildArchitectRig(t)
			rootArchitect := superviseRunningRoot(t, rig)
			handleAll(t, rig.machine(doorRoot, claim.RoleArchitect), supervise.StreamTurnEnd{Claim: rootArchitect.Token})
			before, childArchitect := startedChild(t, rig)
			rootBefore := readIssue(t, rig.pool, doorRoot)
			wrote := len(rig.dispatch.statuses)

			stopRoot(t, rig, "stop", tc.stop)
			if child := readIssue(t, rig.pool, doorChild); child.Backlog == nil || child.Status != before.Status {
				t.Fatalf("2 after the stop of 1 = status %s, pause %+v; want it out of the engine's set (paused) at %s", child.Status, child.Backlog, before.Status)
			}
			called := len(rig.rt.Calls())

			rig.apply("back", tc.back)
			rig.drain()
			child, root := readIssue(t, rig.pool, doorChild), readIssue(t, rig.pool, doorRoot)
			if child.Backlog != nil || child.Status != before.Status || child.Phase != before.Phase || child.Generation != before.Generation {
				t.Fatalf("2 after 1 came back = %s at %d, status %s, pause %+v; want %s at %d, status %s, no pause",
					child.Phase, child.Generation, child.Status, child.Backlog, before.Phase, before.Generation, before.Status)
			}
			if root.Backlog != nil || root.Phase != rootBefore.Phase || root.Generation != rootBefore.Generation || !root.HandedOver {
				t.Fatalf("1 after its return = %s at %d, pause %+v, label %t; want %s at %d, no pause, its label on",
					root.Phase, root.Generation, root.Backlog, root.HandedOver, rootBefore.Phase, rootBefore.Generation)
			}
			if launches := launchesSince(rig.rt, childArchitect.Token, called); len(launches) != 1 || launches[0].Method != "Resume" {
				t.Fatalf("1's return launched 2's architect %+v, want it resumed once", launches)
			}
			if got := rig.dispatch.statuses[wrote:]; len(got) != 0 {
				t.Fatalf("the stop and return wrote the statuses %v to Dispatch, want none", got)
			}
		})
	}
}

// childChain is a quiet Dispatch event of the rig's child at seq naming ancestor_states alone, its
// status kept, with chain as the issues above it Dispatch shows.
func childChain(rig *childArchitectRig, seq int64, status string, chain ...record.AncestorState) intake.DispatchIssue {
	rig.dispatch.issue = childAt(status, seq)
	return intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: status, Title: doorChild,
		Parent: doorRoot, Rank: "V", AncestorStates: chain, AncestorStatesKnown: true}
}

// A held ancestor of a project the daemon does not record stops the work below it (rule 2 of
// INFRA-6532's tree model, design point 6): Dispatch's event on the child carries the chain, the
// daemon finds the foreign epic held and pauses the child as a move to backlog would, with no
// status written; the epic's return brings the child back to the same work.
func TestAHeldAncestorOfAnotherProjectStopsTheChildAndItsReturnRestoresIt(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	before, childArchitect := startedChild(t, rig)
	root := record.AncestorState{Key: doorRoot, Project: "LEGION", Labelled: true}
	wrote := len(rig.dispatch.statuses)

	rig.apply("epic-held", childChain(rig, 4, before.Status, root, record.AncestorState{Key: "OTHER-9", Project: "OTHER", Held: true}))
	rig.drain()
	if _, err := rig.pool.Exec(rig.ctx, `update outbox set next_at = now() where issue = $1`, doorChild); err != nil {
		t.Fatal(err)
	}
	rig.drain()
	child := readIssue(t, rig.pool, doorChild)
	if child.Backlog == nil || child.Backlog.SavedAt == nil || child.Status != before.Status || !child.AncestorStopped {
		t.Fatalf("the child under a held foreign epic = status %s, pause %+v, stopped %t; want it paused at %s", child.Status, child.Backlog, child.AncestorStopped, before.Status)
	}
	if got := rig.dispatch.statuses[wrote:]; len(got) != 0 {
		t.Fatalf("the epic's hold wrote the statuses %v to Dispatch, want none", got)
	}
	called := len(rig.rt.Calls())

	rig.apply("epic-back", childChain(rig, 5, before.Status, root, record.AncestorState{Key: "OTHER-9", Project: "OTHER"}))
	rig.drain()
	child = readIssue(t, rig.pool, doorChild)
	if child.Backlog != nil || child.AncestorStopped || child.Phase != before.Phase || child.Generation != before.Generation {
		t.Fatalf("the child after the epic came back = %s at %d, pause %+v, stopped %t; want %s at %d, running", child.Phase, child.Generation, child.Backlog, child.AncestorStopped, before.Phase, before.Generation)
	}
	if launches := launchesSince(rig.rt, childArchitect.Token, called); len(launches) != 1 || launches[0].Method != "Resume" {
		t.Fatalf("the epic's return launched the child's architect %+v, want it resumed once", launches)
	}
}

// The two ancestors Main named (rule 2 is final, Cases.sami): a root under an unlabelled epic of a
// project the deployment does not run (SAMI-1) keeps running, since that label is never read; a
// root under an unlabelled ancestor of a project it runs stops.
func TestARootUnderAForeignEpicRunsAndOneUnderAnUnlabelledRunAncestorStops(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		above record.AncestorState
		stops bool
	}{
		{name: "an unlabelled SAMI-1 epic", above: record.AncestorState{Key: "SAMI-1", Project: "SAMI"}, stops: false},
		{name: "an unlabelled ancestor of a run project", above: record.AncestorState{Key: "LEGION-55", Project: "LEGION"}, stops: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newChildArchitectRig(t)
			before, _ := startedChild(t, rig)
			root := record.AncestorState{Key: doorRoot, Project: "LEGION", Labelled: true}
			rig.apply("chain", childChain(rig, 4, before.Status, root, tc.above))
			rig.drain()
			if child := readIssue(t, rig.pool, doorChild); child.AncestorStopped != tc.stops || (child.Backlog != nil) != tc.stops {
				t.Fatalf("the child under %s = stopped %t, pause %+v; want stopped %t", tc.name, child.AncestorStopped, child.Backlog, tc.stops)
			}
		})
	}
}
