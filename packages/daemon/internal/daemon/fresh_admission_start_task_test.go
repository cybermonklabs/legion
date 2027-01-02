package daemon

import (
	"strings"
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

	row := rolePhaseRow(t, r.pool, mainPathRoot, claim.RoleArchitect)
	if row.Entry != 1 || row.EntryTask == "" || row.EntryRaisedAt.IsZero() {
		t.Fatalf("the architect's phases row = entry %d, task %q, raised at %s; want entry 1 with the root's first task and the moment it was raised",
			row.Entry, row.EntryTask, row.EntryRaisedAt)
	}
	for _, want := range []string{mainPathRoot, workflow.ArchitectFreshTreeLabel, workflow.ArchitectDecompositionLabel} {
		if !strings.Contains(row.EntryTask, want) {
			t.Fatalf("the architect's start task = %q, want it naming %q: a fresh tree's architect is given the whole first act", row.EntryTask, want)
		}
	}
	if row.EntryAwaiting != nil {
		t.Fatalf("the architect's phases row keeps the wait %+v beside the derivation's task %q, want none, so a send again derives it: "+
			"a send again names what is still unclaimed then (workflow.Engine.SendArchitectStart)", row.EntryAwaiting, row.EntryTask)
	}
	if given := r.machine().Claim().GivenEntry; given != 1 {
		t.Fatalf("the architect's claim was given entry %d, want the 1 that its start carries", given)
	}

	r.bringUp()
	if heard := r.hears(); len(heard) != 1 || heard[0] != claim.CommandWords(row.EntryTask) {
		t.Fatalf("the architect heard %q, want the one start task %q", heard, row.EntryTask)
	}
}
