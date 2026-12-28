package daemon

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestALostReadmissionStartIsWrittenAgainPastTheTaskOfTheRunBefore(t *testing.T) {
	t.Parallel()
	r := newMainPathRig(t, true)
	r.put(r.waitingRoot())
	r.admitPass()
	r.runStarts()
	r.bringUp()
	previous := r.machine().Claim().Pending
	if previous == nil || previous.Generation != 1 || previous.Entry != 1 ||
		previous.DeliveredAt.IsZero() || !previous.ConfirmedAt.IsZero() {
		t.Fatalf("the architect's task before the park = %#v, want its generation-1 task of entry 1, sent and unconfirmed", previous)
	}
	before := r.prompts()
	if len(before) != 1 || before[0].DeliveryID != previous.ID {
		t.Fatalf("the architect's prompts before the park = %+v, want only the previous task %s", before, previous.ID)
	}

	r.park()
	r.runSuspend()
	generation := r.handBack()
	original := roleStartRows(t, r.pool, r.key, claim.RoleArchitect)
	if len(original) != 1 || original[0].request.Generation != generation || original[0].request.Entry != 2 {
		t.Fatalf("architect starts before the loss = %+v, want the queued start of entry 2 of generation %d", original, generation)
	}
	dropArchitectStarts(t, r)
	r.recordClaim()
	if row := rolePhaseRow(t, r.pool, mainPathRoot, claim.RoleArchitect); row.Entry != 2 {
		t.Fatalf("the architect's phases row after the re-admission names entry %d, want the 2 its promotion raised", row.Entry)
	}
	if held := r.machine().Claim().Pending; held == nil || held.ID != previous.ID || held.Generation != 1 {
		t.Fatalf("the architect holds %#v after the re-admission's start was lost, want its previous task %s", held, previous.ID)
	}
	if got := len(r.prompts()); got != len(before) {
		t.Fatalf("the architect was prompted %d times before recovery, want the same %d as before the park", got, len(before))
	}

	for i := range 3 {
		applyFactPass(t, r.pool, r.key, fmt.Sprintf("lost-start-pass-%d", i), r.engine, r.admission)
	}
	starts := roleStartRows(t, r.pool, mainPathRoot, claim.RoleArchitect)
	if len(starts) != 1 {
		t.Fatalf("three fact passes wrote %d architect start rows of %s, want the one start of entry 2: a task of the run "+
			"re-admission ended is no start on its way", len(starts), mainPathRoot)
	}
	if starts[0].row.ID <= original[0].row.ID {
		t.Fatalf("the passes wrote start row %d, want a new row after lost row %d", starts[0].row.ID, original[0].row.ID)
	}
	if got := starts[0].request; got.Entry != 2 || got.Generation != generation || got.Task == "" {
		t.Fatalf("the start the passes wrote = entry %d of generation %d carrying %q, want the work of entry 2 of generation %d",
			got.Entry, got.Generation, got.Task, generation)
	}

	r.runStarts()
	r.bringUp()
	prompts := r.prompts()[len(before):]
	if len(prompts) != 1 || prompts[0].DeliveryID == "" || prompts[0].DeliveryID == previous.ID {
		t.Fatalf("the re-admitted architect was prompted %+v, want one new delivery in place of %s", prompts, previous.ID)
	}
	recorded := r.recordedClaim()
	if recorded.LastStartRow != starts[0].row.ID || recorded.Pending == nil || recorded.Pending.ID != prompts[0].DeliveryID ||
		recorded.Pending.Generation != generation || recorded.Pending.Entry != 2 || recorded.GivenEntry != 2 {
		t.Fatalf("the re-admitted architect recorded start row %d and delivery %#v, given entry %d, want row %d and delivery %s of generation %d entry 2",
			recorded.LastStartRow, recorded.Pending, recorded.GivenEntry, starts[0].row.ID, prompts[0].DeliveryID, generation)
	}
}
