package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAFreshAdmissionGivesItsArchitectItsStartTask(t *testing.T) {
	t.Parallel()
	r := newMainPathRig(t, true)
	r.put(r.waitingRoot())
	r.admitPass()
	r.runStarts()

	for _, want := range []string{mainPathRoot, workflow.ArchitectFreshTreeLabel, workflow.ArchitectDecompositionLabel} {
	}
	row := rolePhaseRow(t, r.pool, mainPathRoot, claim.RoleArchitect)
	if row.Entry != 1 || row.EntryRaisedAt.IsZero() {
		t.Fatalf("the architect's phases row = entry %d, task %q, raised at %s; want entry 1 carrying the task it was given, with the moment it was raised",
			row.Entry, row.EntryTask, row.EntryRaisedAt)
	}
	if row.EntryAwaiting != nil {
		t.Fatalf("the architect's phases row keeps the wait %+v beside the derivation's task %q, want none, so a send again derives it: "+
			"a send again names what is still unclaimed then (workflow.Engine.SendArchitectStart)", row.EntryAwaiting, row.EntryTask)
	}
	if given := r.machine().Claim().GivenEntry; given != 1 {
		t.Fatalf("the architect's claim was given entry %d, want 1: the delivery records the entry it carried", given)
	}

	r.bringUp()
	prompts := r.prompts()
	if len(prompts) != 1 {
		t.Fatalf("the architect was prompted %#v, want the one start task in its first turn", prompts)
	}
}
