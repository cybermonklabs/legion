package daemon

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func TestAFreshAdmissionGivesItsArchitectItsStartTask(t *testing.T) {
	t.Parallel()
	r := newMainPathRig(t, true)
	r.put(r.waitingRoot())
	r.admitPass()
	r.runStarts()

	pending := r.machine().Claim().Pending
	if pending == nil || pending.Task == "" {
		t.Fatalf("the architect's pending task after its admission's start = %#v, want the start carrying the root's first task", pending)
	}
	for _, want := range []string{mainPathRoot, workflow.ArchitectFreshTreeLabel, workflow.ArchitectDecompositionLabel} {
		if !strings.Contains(pending.Task, want) {
			t.Fatalf("the architect's start task = %q, want it naming %q: a fresh tree's architect is given the whole first act", pending.Task, want)
		}
	}
	row := rolePhaseRow(t, r.pool, mainPathRoot, claim.RoleArchitect)
	if row.Entry != 1 || row.EntryTask != pending.Task || row.EntryRaisedAt.IsZero() {
		t.Fatalf("the architect's phases row = entry %d, task %q, raised at %s; want entry 1 carrying the task it was given, with the moment it was raised",
			row.Entry, row.EntryTask, row.EntryRaisedAt)
	}
	if row.EntryAwaiting != nil {
		t.Fatalf("the architect's phases row keeps the wait %+v beside the derivation's task %q, want none, so a send again derives it: "+
			"a send again names what is still unclaimed then (workflow.Engine.SendArchitectStart)", row.EntryAwaiting, row.EntryTask)
	}
	if pending.Entry != 1 {
		t.Fatalf("the architect's pending task is of entry %d, want the 1 its row names: the start carries the entry its own transaction raised", pending.Entry)
	}
	if given := r.machine().Claim().GivenEntry; given != 1 {
		t.Fatalf("the architect's claim was given entry %d, want 1: the delivery records the entry it carried", given)
	}

	r.bringUp()
	prompts := r.prompts()
	if len(prompts) != 1 || prompts[0].Message != pending.Task {
		t.Fatalf("the architect was prompted %#v, want the one start task %q in its first turn", prompts, pending.Task)
	}
	registerProjectController(t, r.pool, mainPathProject)
	r.admitPass()
	if reasons := architectStalledWakes(t, r.pool, mainPathRoot); len(reasons) != 0 {
		t.Fatalf("the architect wakes of %s = %q, want none: the root was served its first task, so no arm of the stall reading holds",
			mainPathRoot, reasons)
	}
	if arms := architectStallArmsOf(t, r.pool, r.admission, mainPathRoot); len(arms) != 0 {
		t.Fatalf("the architect-stalled arms of %s = %v, want none: the root was served its first task", mainPathRoot, arms)
	}
}
