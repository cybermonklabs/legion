package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// returnedMember is the member of LEGION-208's tree whose merger sent its work back in the tests
// of a tree that lingers, at generation 3 (retroRig.member).
const returnedMember = "LEGION-209"

// configLinger is the linger of a project that names none (config's default `linger_hours`), longer
// than the retro's bound (RetroAfterCloseBound).
const configLinger = 72 * time.Hour

// memberSentBack seeds returnedMember under the root LEGION-208, which stands in implementing, and
// runs it on the default steps into merging. With oldLine set, the retro runs as a phase before
// the merge (runTodaysLineTo); otherwise it runs beside the merge. An hour later the merger
// sends the work back to implementing. A retro beside the merge stays open; a retro that ran
// before the merge has already completed.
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

// memberWaitingForChild seeds returnedMember on `implementer reviewer` under the root LEGION-208,
// which stands in implementing, on the line of the retro beside the merge, or on the line of the
// release before where oldLine is set. Its review passes with nothing beneath it, which moves it
// into merging (on the old line through its retro, whose completion moves it there), and an hour
// later its merger sends the work back without ending an open retro. LEGION-210 then enters the
// workflow beneath it during its next review. That approval, two hours after the first, saves the
// start of merging on the line of the retro beside the merge, whose retro stays open, or of retro
// on the old line, where no retro is open.
func memberWaitingForChild(t *testing.T, r *retroRig, oldLine bool) {
	t.Helper()
	r.root(t, phase.Implementing)
	r.member(t, returnedMember, "LEGION-208", phase.Admitted, 43)
	seedStepsPlan(t, r.pool, returnedMember, 3, "implementer", "reviewer")
	useDefaultPlanSource(t, r.pool, returnedMember, 3)
	firstStep(t, r.pool, r.engine, returnedMember)
	start, place := phase.Merging, record.TaskPlace{Kind: record.PlaceMerge}
	if oldLine {
		walksTodaysLine(t, r.pool, returnedMember, 3)
		start, place = phase.Retro, record.TaskPlace{Kind: record.PlaceRetro}
	}
	r.walkTo(t, returnedMember, phase.Reviewing)
	approvesReviewOf(t, r.pool, r.engine, returnedMember)
	r.walkTo(t, returnedMember, phase.Merging)
	r.at(time.Hour)
	mergerSendsBack(t, r)
	move(t, r.pool, r.engine, returnedMember, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	issueStandsIn(t, r.pool, returnedMember, phase.Reviewing)
	const child = "LEGION-210"
	r.member(t, child, returnedMember, phase.Implementing, 0)
	r.at(2 * time.Hour)
	approvesReviewOf(t, r.pool, r.engine, returnedMember)
	wait := assertTerminalChildrenWait(t, r.pool, r.engine, returnedMember, start, place, child)
	if want := retroOpened.Add(2 * time.Hour); !wait.Since.Equal(want) {
		t.Fatalf("%s after its second review has a wait begun at %s, want %s", returnedMember, wait.Since, want)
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

// lingerEndComesDue is the linger_close row of the root LEGION-208 at generation 1 coming due, as
// the outbox applies it, under its event (LingerEventID), so the end of a retro of the tree after
// it reads the linger's end as applied (closeTreeAfterRetros); it answers the fact's error.
func lingerEndComesDue(r *retroRig) error {
	_, err := intake.ApplyFact(context.Background(), testpg.ForProject(r.pool), "outbox", LingerEventID("LEGION-208", 1), intake.LingerExpired{Issue: "LEGION-208", Generation: 1},
		r.engine, admissionStub{})
	return err
}

// rootParks is a person's backlog on the root LEGION-208, which lingers its tree, as the rows of
// the outbox show it newer than the mark it answers.
func rootParks(t *testing.T, r *retroRig) int64 {
	t.Helper()
	mark := lastOutboxID(t, r.pool)
	r.person(t, "LEGION-208", "backlog")
	if root := issueRecord(t, r.pool, "LEGION-208"); root.Phase != phase.Done || !root.Lingers() || InWorkflow(*root) {
		t.Fatalf("the root after a person's backlog = %+v, want it out of the workflow with its tree lingering", root)
	}
	return mark
}

// assertSuspendedByTheLinger fails unless the rows newer than mark suspend every claim of
// returnedMember once, its implementer among them, and take its pod with one IssueSuspend: what
// the linger's start does for a member with no spared claim.
func assertSuspendedByTheLinger(t *testing.T, r *retroRig, mark int64) {
	t.Helper()
	supervises := supervisesSince(t, r.pool, returnedMember, mark)
	for _, role := range claim.Roles {
		if stops := stopsOf(supervises, role); len(stops) != 1 || stops[0].Op != "suspend" {
			t.Fatalf("stops of %s's %s at the linger's start = %+v, want the linger's one suspend", returnedMember, role, stops)
		}
	}
	if suspends := rowsSince(t, r.pool, returnedMember, string(record.OutboxKindIssueSuspend), mark); len(suspends) != 1 {
		t.Fatalf("issue_suspend rows of %s at the linger's start = %d, want one: no spared claim holds its pod", returnedMember, len(suspends))
	}
}

// assertTreeClosesMember fails unless the rows newer than mark close returnedMember as the close
// of its tree does (closeTreeRows), where closed is set: a tree_close of each of its roles and the
// removal of its workspace, once each; and none of them where closed is unset.
func assertTreeClosesMember(t *testing.T, r *retroRig, mark int64, closed bool) {
	t.Helper()
	want := 0
	if closed {
		want = 1
	}
	closes := map[claim.Role]int{}
	for _, request := range supervisesSince(t, r.pool, returnedMember, mark) {
		if request.Op == "tree_close" {
			closes[request.Role]++
		}
	}
	for _, role := range claim.Roles {
		if closes[role] != want {
			t.Fatalf("tree_close rows of %s since the mark = %v, want %d of its %s", returnedMember, closes, want, role)
		}
	}
	if removals := rowsSince(t, r.pool, returnedMember, string(record.OutboxKindWorkspaceRemove), mark); len(removals) != want {
		t.Fatalf("workspace removals of %s since the mark = %d, want %d", returnedMember, len(removals), want)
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

// retroLines is each line a run of these tests walks: the line of the retro beside the merge, and
// the line of the release before, whose row of run_retros holds retro_beside_merge false.
var retroLines = []struct {
	name    string
	oldLine bool
}{{"beside the merge", false}, {"the release before", true}}

// With the retro-before-merge workflow, a member that the merger sent back has no open retro,
// including when waiting for its child after the return. When a person moves the root to the
// backlog, the start of linger suspends every claim of the member, including the implementer,
// and takes its pod. The end of linger closes each role (tree_close) and removes the workspace
// whether linger is longer or shorter than 24 hours. A retro beside the merge instead stays
// open after the return (TestAMergersReturnInALingeringTreeKeepsItsRetroBesideTheMergeOpen).
func TestAReturnedMemberInALingeringTreeHasNoOpenRetroAndClosesWithTheTree(t *testing.T) {
	t.Parallel()
	for _, member := range []struct {
		name string
		seed func(t *testing.T, r *retroRig, oldLine bool)
	}{
		{"a member its merger sent back", memberSentBack},
		{"a member waiting for its child after its merger sent it back", memberWaitingForChild},
	} {
		t.Run(member.name+", on the line of the release before", func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.engine.cfg.Linger = configLinger
			member.seed(t, r, true)
			assertNoRetroOfTheRunOpen(t, r)

			r.at(2 * time.Hour)
			assertSuspendedByTheLinger(t, r, rootParks(t, r))

			r.at(2*time.Hour + configLinger + time.Minute)
			expired := lastOutboxID(t, r.pool)
			if err := lingerEndComesDue(r); err != nil {
				t.Fatalf("the linger's end = %v, want it applied", err)
			}
			assertTreeClosesMember(t, r, expired, true)
			if retros := runRetrosOf(t, r.pool, returnedMember); len(retros) == 0 || retros[0].open() {
				t.Fatalf("the run_retros rows of %s after the linger's end = %+v, want its run's, with no retro open", returnedMember, retros)
			}
		})
	}

	t.Run("a member its merger sent back, under a linger shorter than the bound, on the line of the release before", func(t *testing.T) {
		t.Parallel()
		r := newRetroRig(t)
		memberSentBack(t, r, true)
		r.at(2 * time.Hour)
		assertSuspendedByTheLinger(t, r, rootParks(t, r))

		r.at(3*time.Hour + time.Minute)
		expired := lastOutboxID(t, r.pool)
		if err := lingerEndComesDue(r); err != nil {
			t.Fatalf("the linger's end = %v, want it applied", err)
		}
		assertTreeClosesMember(t, r, expired, true)
	})
}

// In the retro-before-merge workflow, a member whose merger sent it back has already completed
// its retro. Moving that member to done owes no retro and closes its claims. The end of linger
// closes the member. A retro beside the merge stays open after the return
// (TestAMergersReturnInALingeringTreeKeepsItsRetroBesideTheMergeOpen).
func TestAReturnedMemberOfALingeringTreeMovedDoneOwesNoRetro(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	r.engine.cfg.Linger = configLinger
	memberSentBack(t, r, true)
	r.at(2 * time.Hour)
	assertSuspendedByTheLinger(t, r, rootParks(t, r))

	r.at(3 * time.Hour)
	mark := lastOutboxID(t, r.pool)
	r.person(t, returnedMember, "done")
	issueStandsIn(t, r.pool, returnedMember, phase.Done)
	assertNoRetroQueued(t, r.pool, returnedMember, mark)
	assertClosedAsToday(t, r.pool, returnedMember, mark, 1, 1)
	assertNoRetroOfTheRunOpen(t, r)

	r.at(2*time.Hour + configLinger + time.Minute)
	expired := lastOutboxID(t, r.pool)
	if err := lingerEndComesDue(r); err != nil {
		t.Fatalf("the linger's end = %v, want it applied", err)
	}
	assertTreeClosesMember(t, r, expired, true)
}

// A retro beside the merge stays open after the merger sends a member back, including when the
// member then waits for its child. When a person moves the tree's root to the backlog,
// the linger's start spares the implementer, the open retro's agent, and the pod it works in, as it
// spares the agent of any open retro (linger.go's spared claims); and the linger's end leaves the
// member's close to the end of its retro (closeTreeAfterRetros), with the retro still open.
func TestAMergersReturnInALingeringTreeKeepsItsRetroBesideTheMergeOpen(t *testing.T) {
	t.Parallel()
	for _, member := range []struct {
		name string
		seed func(t *testing.T, r *retroRig, oldLine bool)
	}{
		{"a member its merger sent back", memberSentBack},
		{"a member waiting for its child after its merger sent it back", memberWaitingForChild},
	} {
		t.Run(member.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.engine.cfg.Linger = configLinger
			member.seed(t, r, false)
			if row, found := runRetroOf(t, r.pool, returnedMember, 3); !found || !row.open() {
				t.Fatalf("the run_retros row after the return = %+v (found %t), want it open: a merger's move back ends no retro", row, found)
			}

			r.at(2 * time.Hour)
			assertSpared(t, r.pool, returnedMember, rootParks(t, r), claim.RoleImplementer)

			r.at(2*time.Hour + configLinger + time.Minute)
			expired := lastOutboxID(t, r.pool)
			if err := lingerEndComesDue(r); err != nil {
				t.Fatalf("the linger's end = %v, want it applied", err)
			}
			assertTreeClosesMember(t, r, expired, false)
			if row, found := runRetroOf(t, r.pool, returnedMember, 3); !found || !row.open() {
				t.Fatalf("the run_retros row after the linger's end = %+v (found %t), want the retro still open", row, found)
			}
		})
	}
}
