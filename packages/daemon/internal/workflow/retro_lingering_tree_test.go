package workflow

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// returnedMember is the member of LEGION-208's tree whose merger sent its work back in the tests
// of a tree that lingers, at generation 3 (retroRig.member).
const returnedMember = "LEGION-209"

// configLinger is the linger of a project that names none (config's default `linger_hours`), longer
// than the retro's bound (RetroAfterCloseBound).
const configLinger = 72 * time.Hour

// memberSentBack seeds returnedMember under the root LEGION-208, which stands in implementing, and
// runs it on the default steps into merging, on the line of the retro beside the merge, or on the
// line of the release before where oldLine is set (runTodaysLineTo: the retro a phase before the
// merge). An hour later its merger sends the work back to implementing: on the line of the retro
// beside the merge, that return ends no retro (LEGION's Q9 of INFRA-3570 S6), so the retro stays
// open; on the old line, its retro ran before the merge and nothing of it is open.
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
// later its merger sends the work back (which ends no retro on the line of the retro beside the
// merge: Q9). LEGION-210 then enters the workflow beneath it, and the next pass of its review, two
// hours after the first, holds it for its children: from merging on the line of the retro beside
// the merge, where its retro stays open, or from retro on the old line, where none is open.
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
	r.member(t, "LEGION-210", returnedMember, phase.Implementing, 0)
	move(t, r.pool, r.engine, returnedMember, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	issueStandsIn(t, r.pool, returnedMember, phase.Reviewing)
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

// lingerEndComesDue is the linger_close row of the root LEGION-208 at generation 1 coming due, as
// the outbox applies it, under its event (LingerEventID), so the end of a retro of the tree after
// it reads the linger's end as applied (closeTreeAfterRetros); it answers the fact's error.
func lingerEndComesDue(r *retroRig) error {
	_, err := intake.ApplyFact(context.Background(), countedFixturePool(r.pool), "outbox", LingerEventID("LEGION-208", 1), intake.LingerExpired{Issue: "LEGION-208", Generation: 1},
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

// A member of a tree whose root a person moved to the backlog, its merger having sent its work
// back, or held for its children after that return, has no open retro on the line of the release
// before: its retro ran before the merge. So the linger's start suspends every claim of the member,
// the implementer among them, and takes its pod, and the linger's end closes the member immediately
// — under a linger longer than 24 hours and under a linger shorter than 24 hours alike — as a
// tree_close of each of its roles and the removal of its workspace. On the line of the retro beside
// the merge the merger's return ends no retro (LEGION's Q9 of INFRA-3570 S6), so the member keeps
// it open: TestAMergersReturnInALingeringTreeKeepsItsRetroBesideTheMergeOpen.
func TestAReturnedMemberInALingeringTreeHasNoOpenRetroAndClosesWithTheTree(t *testing.T) {
	t.Parallel()
	for _, member := range []struct {
		name string
		seed func(t *testing.T, r *retroRig, oldLine bool)
	}{
		{"a member its merger sent back", memberSentBack},
		{"a member held for its children after its merger sent it back", memberHeldForChildren},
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

// A member of a lingering tree whose merger sent its work back on the line of the release before
// has no open retro: it completed as a phase before the merge. When a person moves that member to
// done, no retro is owed, its claims close as any close that owes none, and the linger's end closes
// the member. On the line of the retro beside the merge the return ends no retro (LEGION's Q9 of
// INFRA-3570 S6): TestAMergersReturnInALingeringTreeKeepsItsRetroBesideTheMergeOpen.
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

// On the line of the retro beside the merge, a member whose merger sent its work back, or held for
// its children after that return, keeps its retro beside the merge open: the merger's move back
// ends no retro (LEGION's Q9 of INFRA-3570 S6). When a person moves the tree's root to the backlog,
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
		{"a member held for its children after its merger sent it back", memberHeldForChildren},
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
