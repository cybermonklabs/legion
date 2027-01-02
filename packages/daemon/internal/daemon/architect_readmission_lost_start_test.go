package daemon

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestALostReadmissionStartIsWrittenAgainPastTheTaskOfTheRunBefore(t *testing.T) {
	t.Parallel()
	r := newMainPathRig(t, true)
	r.put(r.waitingRoot())
	r.admitPass()
	r.runStarts()
	r.bringUp()

	r.park()
	r.runSuspend()
	r.handBack()
	dropArchitectStarts(t, r)
	r.recordClaim()
	if row := rolePhaseRow(t, r.pool, mainPathRoot, claim.RoleArchitect); row.Entry != 2 {
		t.Fatalf("the architect's phases row after the re-admission names entry %d, want the 2 its promotion raised", row.Entry)
	}

	for i := range 3 {
		applyFactPass(t, r.pool, r.key, fmt.Sprintf("lost-start-pass-%d", i), r.engine, r.admission)
	}
	starts := roleStartRows(t, r.pool, mainPathRoot, claim.RoleArchitect)
	if len(starts) != 1 {
		t.Fatalf("three fact passes wrote %d architect start rows of %s, want the one start of entry 2: a task of the run "+
			"re-admission ended is no start on its way", len(starts), mainPathRoot)
	}
	if got := starts[0].request; got.Entry != 2 || got.Generation != 2 || got.Task == "" {
		t.Fatalf("the start the passes wrote = entry %d of generation %d carrying %q, want the work of entry 2 of generation 2",
			got.Entry, got.Generation, got.Task)
	}

	r.runStarts()
	r.bringUp()
	if heard := r.hears(); len(heard) != 1 || strings.Contains(heard[0], workflow.ArchitectFreshTreeLabel+" 1") ||
		!strings.Contains(heard[0], workflow.ArchitectFreshTreeLabel+" 2") {
		t.Fatalf("the re-admitted architect heard %q, want the task of generation 2 alone: the task of generation 1 waited as its run ended", heard)
	}
	if given := r.machine().Claim().GivenEntry; given != 2 {
		t.Fatalf("the re-admitted architect was given entry %d, want 2", given)
	}
}
