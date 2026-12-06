package workflow

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// returnedMember is the issue under LEGION-208 whose merger sent its work back in these tests, at
// generation 3 (retroRig.member).
const returnedMember = "LEGION-209"

// memberSentBack seeds returnedMember under the root LEGION-208, which stands in implementing, and
// runs it on the default steps into merging, on the line of the retro beside the merge, or on the
// line of the release before where oldLine is set (runTodaysLineTo: the retro a phase before the
// merge). An hour later its merger sends the work back to implementing: on the line of the retro
// beside the merge, that return stops the open retro; on the old line, its retro ran before the
// merge and nothing of it is open.
func memberSentBack(t *testing.T, r *retroRig, oldLine bool) {
	t.Helper()
	r.root(t, phase.Implementing)
	r.member(t, returnedMember, "LEGION-208", phase.Admitted, 43)
	if oldLine {
		r.runTodaysLineTo(t, returnedMember, phase.Merging)
	} else {
		r.runTo(t, returnedMember, phase.Merging)
	}
	r.at(time.Hour)
	mergerSendsBack(t, r)
}

// memberHeldForChildren seeds returnedMember on `implementer reviewer` under the root LEGION-208,
// which stands in implementing, on the line of the retro beside the merge, or on the line of the
// release before where oldLine is set. Its review passes with nothing beneath it, which moves it
// into merging (on the old line through its retro, whose completion moves it there), and an hour
// later its merger sends the work back (which stops the open retro on the line of the retro beside
// the merge). LEGION-210 then enters Legion's work beneath it, and the next pass of its review, two
// hours after the first, holds it for its children: from merging on the line of the retro beside
// the merge, or from retro on the old line; on neither line is any retro open.
func memberHeldForChildren(t *testing.T, r *retroRig, oldLine bool) {
	t.Helper()
	r.root(t, phase.Implementing)
	r.member(t, returnedMember, "LEGION-208", phase.Admitted, 43)
	seedStepsPlan(t, r.pool, returnedMember, 3, "implementer", "reviewer")
	firstStep(t, r.pool, r.engine, returnedMember)
	from := phase.Merging
	if oldLine {
		walksTodaysLine(t, r.pool, returnedMember, 3)
		from = phase.Retro
	}
	r.walkTo(t, returnedMember, phase.Reviewing)
	approvesReviewOf(t, r.pool, r.engine, returnedMember)
	r.walkTo(t, returnedMember, phase.Merging)
	r.at(time.Hour)
	mergerSendsBack(t, r)
	move(t, r.pool, r.engine, returnedMember, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	issueStandsIn(t, r.pool, returnedMember, phase.Reviewing)
	r.member(t, "LEGION-210", returnedMember, phase.Implementing, 0)
	r.at(2 * time.Hour)
	approvesReviewOf(t, r.pool, r.engine, returnedMember)
	want := &record.Hold{From: from, Reason: record.HoldForChildren, Since: new(r.engine.now())}
	if held := issueRecord(t, r.pool, returnedMember); held.Phase != phase.Held || !reflect.DeepEqual(held.Hold, want) {
		t.Fatalf("%s after its second review stands in %s with hold %+v, want held %+v", returnedMember, held.Phase, held.Hold, want)
	}
}

// mergerSendsBack is returnedMember's merger moving its work back to implementing.
func mergerSendsBack(t *testing.T, r *retroRig) {
	t.Helper()
	if result := r.apply("merger-moves-back", intake.BackwardMove{Issue: returnedMember, Requester: claim.RoleMerger, To: phase.Implementing,
		Reason: "the merge queue refused the head"}); result.Refusal != nil {
		t.Fatalf("the merger's move back was refused: %+v", result.Refusal)
	}
	issueStandsIn(t, r.pool, returnedMember, phase.Implementing)
}

// memberStops is a person's backlog on returnedMember, its own stop, as the rows of the outbox show
// it newer than the mark it answers: the issue leaves Legion's work in the phase it stood in.
func memberStops(t *testing.T, r *retroRig) int64 {
	t.Helper()
	mark := lastOutboxID(t, r.pool)
	stood := issueRecord(t, r.pool, returnedMember).Phase
	r.person(t, returnedMember, "backlog")
	leftIn(t, r.pool, returnedMember, "backlog", stood)
	return mark
}

// assertSuspendedByItsStop fails unless the rows newer than mark suspend every claim of
// returnedMember once, its implementer among them, and take its pod with one IssueSuspend: what
// the issue's own stop does where no open retro holds a spared claim.
func assertSuspendedByItsStop(t *testing.T, r *retroRig, mark int64) {
	t.Helper()
	supervises := supervisesSince(t, r.pool, returnedMember, mark)
	for _, role := range claim.Roles {
		if stops := stopsOf(supervises, role); len(stops) != 1 || stops[0].Op != "suspend" {
			t.Fatalf("stops of %s's %s at its stop = %+v, want the stop's one suspend", returnedMember, role, stops)
		}
	}
	if suspends := rowsSince(t, r.pool, returnedMember, string(record.OutboxKindIssueSuspend), mark); len(suspends) != 1 {
		t.Fatalf("issue_suspend rows of %s at its stop = %d, want one: no spared claim holds its pod", returnedMember, len(suspends))
	}
}

// assertNoRetroOfTheRunOpen fails unless no retro of no phase of returnedMember is open, nor was
// ever bound: the old line's run had its retro as a phase before its merge.
func assertNoRetroOfTheRunOpen(t *testing.T, r *retroRig) {
	t.Helper()
	for _, row := range runRetrosOf(t, r.pool, returnedMember) {
		if row.open() || row.openedAt != nil {
			t.Fatalf("the run_retros row of %s run %d = %+v, want no retro of no phase opened", returnedMember, row.generation, row)
		}
	}
	if bounds := rowsSince(t, r.pool, returnedMember, string(record.OutboxKindRetroBound), 0); len(bounds) != 0 {
		t.Fatalf("retro_bound rows of %s = %+v, want none", returnedMember, bounds)
	}
}

// assertNoRetroAfterTheReturn fails unless returnedMember has no open retro on the line its run
// walks: on the old line its retro ran before the merge (assertNoRetroOfTheRunOpen), and on the
// line of the retro beside the merge the merger's return ended it stopped (record.RetroEndReturn).
func assertNoRetroAfterTheReturn(t *testing.T, r *retroRig, oldLine bool, when string) {
	t.Helper()
	if oldLine {
		assertNoRetroOfTheRunOpen(t, r)
		return
	}
	if row, found := runRetroOf(t, r.pool, returnedMember, 3); !found || row.open() || row.outcome != record.RetroOutcomeStopped || row.endedBy != record.RetroEndReturn {
		t.Fatalf("the run_retros row %s = %+v (found %t), want ended stopped by %q", when, row, found, record.RetroEndReturn)
	}
}

// retroLines is each line a run of these tests walks: the line of the retro beside the merge, and
// the line of the release before, whose row of run_retros holds retro_beside_merge false.
var retroLines = []struct {
	name    string
	oldLine bool
}{{"beside the merge", false}, {"the release before", true}}

// An issue whose merger sent its work back, or held for its children after that return, has no
// open retro on either line: on the line of the retro beside the merge, the return stopped the
// retro (record.RetroEndReturn); on the line of the release before, its retro ran before the merge.
// So the issue's own stop, a person's backlog, spares no claim of it: it suspends every claim of
// the issue, the implementer among them, and takes its pod.
func TestAReturnedIssueHasNoOpenRetroAndItsStopSparesNoClaim(t *testing.T) {
	t.Parallel()
	for _, member := range []struct {
		name string
		seed func(t *testing.T, r *retroRig, oldLine bool)
	}{
		{"an issue its merger sent back", memberSentBack},
		{"an issue held for its children after its merger sent it back", memberHeldForChildren},
	} {
		for _, line := range retroLines {
			t.Run(member.name+", on the line "+line.name, func(t *testing.T) {
				t.Parallel()
				r := newRetroRig(t)
				member.seed(t, r, line.oldLine)
				assertNoRetroAfterTheReturn(t, r, line.oldLine, "after the return")

				r.at(2 * time.Hour)
				assertSuspendedByItsStop(t, r, memberStops(t, r))
				assertNoRetroAfterTheReturn(t, r, line.oldLine, "after its stop")
			})
		}
	}
}

// An issue whose merger sent its work back has no open retro on either line (stopped by the return
// on the line of the retro beside the merge, or completed as a phase before the merge on the old
// line). When a person moves that issue to done, neither line owes a retro, and its claims close as
// any close that owes none.
func TestAReturnedIssueMovedDoneOwesNoRetro(t *testing.T) {
	t.Parallel()
	for _, line := range retroLines {
		t.Run("on the line "+line.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			memberSentBack(t, r, line.oldLine)

			r.at(3 * time.Hour)
			mark := lastOutboxID(t, r.pool)
			r.person(t, returnedMember, "done")
			leftIn(t, r.pool, returnedMember, "done", phase.Implementing)
			assertNoRetroQueued(t, r.pool, returnedMember, mark)
			assertClosedAsToday(t, r.pool, returnedMember, mark, 1, 1)
			assertNoRetroAfterTheReturn(t, r, line.oldLine, "after the done")
		})
	}
}
