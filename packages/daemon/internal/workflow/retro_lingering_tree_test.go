package workflow

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// waitingMember is the member of LEGION-208's tree whose retro beside the merge waits for its task
// in the tests of a tree that lingers, at generation 3 (retroRig.member).
const waitingMember = "LEGION-209"

// configLinger is the linger of a project that names none (config's default `linger_hours`), longer
// than the retro's bound (RetroAfterCloseBound): the linger's start, the retro's bound and the
// linger's end come due in that order.
const configLinger = 72 * time.Hour

// memberSentBack seeds waitingMember under the root LEGION-208, which stands in implementing, and
// runs it on the default steps into merging, on the line of the retro beside the merge, or on the
// line of the release before where oldLine is set (runTodaysLineTo: the retro a phase before the
// merge). An hour later its merger sends the work back to implementing: on the line of the retro
// beside the merge, its retro is open with its task waiting (retroTaskOwed); on the old line, its
// retro ran before the merge and nothing of it is open.
func memberSentBack(t *testing.T, r *retroRig, oldLine bool) {
	t.Helper()
	r.root(t, phase.Implementing)
	r.member(t, waitingMember, "LEGION-208", phase.Admitted, 43)
	if oldLine {
		r.runTodaysLineTo(t, waitingMember, phase.Merging)
	} else {
		r.runTo(t, waitingMember, phase.Merging)
	}
	r.at(time.Hour)
	mergerSendsBack(t, r)
}

// memberHeldForChildren seeds waitingMember on `implementer reviewer` under the root LEGION-208,
// which stands in implementing, on the line of the retro beside the merge, or on the line of the
// release before where oldLine is set. Its review passes with nothing beneath it, which moves it
// into merging (on the old line through its retro, whose completion moves it there), and an hour
// later its merger sends the work back. LEGION-210 then enters the workflow beneath it, and the
// next pass of its review, two hours after the first, holds it for its children: from merging,
// its retro open with its task waiting (retroTaskOwed), or from retro on the old line, where
// nothing of its retro is open.
func memberHeldForChildren(t *testing.T, r *retroRig, oldLine bool) {
	t.Helper()
	r.root(t, phase.Implementing)
	r.member(t, waitingMember, "LEGION-208", phase.Admitted, 43)
	seedStepsPlan(t, r.pool, waitingMember, 3, "implementer", "reviewer")
	firstStep(t, r.pool, r.engine, waitingMember)
	from := phase.Merging
	if oldLine {
		walksTodaysLine(t, r.pool, waitingMember, 3)
		from = phase.Retro
	}
	r.walkTo(t, waitingMember, phase.Reviewing)
	approvesReviewOf(t, r.pool, r.engine, waitingMember)
	r.walkTo(t, waitingMember, phase.Merging)
	r.at(time.Hour)
	mergerSendsBack(t, r)
	r.member(t, "LEGION-210", waitingMember, phase.Implementing, 0)
	move(t, r.pool, r.engine, waitingMember, TriggerImplementationReady, "", record.PhaseRow{})
	issueStandsIn(t, r.pool, waitingMember, phase.Reviewing)
	r.at(2 * time.Hour)
	approvesReviewOf(t, r.pool, r.engine, waitingMember)
	want := record.Hold{From: from, Reason: record.HoldForChildren}
	if held := issueRecord(t, r.pool, waitingMember); held.Phase != phase.Held || held.Hold == nil || *held.Hold != want {
		t.Fatalf("%s after its second review stands in %s with hold %+v, want held %+v", waitingMember, held.Phase, held.Hold, want)
	}
}

// mergerSendsBack is waitingMember's merger moving its work back to implementing.
func mergerSendsBack(t *testing.T, r *retroRig) {
	t.Helper()
	if result := r.apply("merger-moves-back", intake.BackwardMove{Issue: waitingMember, Requester: claim.RoleMerger, To: phase.Implementing,
		Reason: "the merge queue refused the head"}); result.Refusal != nil {
		t.Fatalf("the merger's move back was refused: %+v", result.Refusal)
	}
	issueStandsIn(t, r.pool, waitingMember, phase.Implementing)
}

// boundComesDue is the retro_bound row of waitingMember's run 3 coming due, as the outbox applies
// it, under the row's one event id; it answers the fact's error.
func boundComesDue(r *retroRig) error {
	_, err := intake.ApplyFact(context.Background(), r.pool, "outbox", "retro-bound:LEGION-209:3", intake.RetroBoundEnded{Issue: waitingMember, Generation: 3},
		r.engine, admissionStub{})
	return err
}

// lingerEndComesDue is the linger_close row of the root LEGION-208 at generation 1 coming due, as
// the outbox applies it, under its event (LingerEventID), so the end of a retro of the tree after
// it reads the linger's end as applied (closeTreeAfterRetros); it answers the fact's error.
func lingerEndComesDue(r *retroRig) error {
	_, err := intake.ApplyFact(context.Background(), r.pool, "outbox", LingerEventID("LEGION-208", 1), intake.LingerExpired{Issue: "LEGION-208", Generation: 1},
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
// waitingMember once, its retro's agent among them, and take its pod with one IssueSuspend: what
// the linger's start does for a member with no spared claim.
func assertSuspendedByTheLinger(t *testing.T, r *retroRig, mark int64) {
	t.Helper()
	supervises := supervisesSince(t, r.pool, waitingMember, mark)
	for _, role := range claim.Roles {
		if stops := stopsOf(supervises, role); len(stops) != 1 || stops[0].Op != "suspend" {
			t.Fatalf("stops of %s's %s at the linger's start = %+v, want the linger's one suspend", waitingMember, role, stops)
		}
	}
	if suspends := rowsSince(t, r.pool, waitingMember, string(record.OutboxKindIssueSuspend), mark); len(suspends) != 1 {
		t.Fatalf("issue_suspend rows of %s at the linger's start = %d, want one: no spared claim holds its pod", waitingMember, len(suspends))
	}
}

// assertTreeClosesMember fails unless the rows newer than mark close waitingMember as the close
// of its tree does (closeTreeRows), where closed is set: a tree_close of each of its roles and the
// removal of its workspace, once each; and none of them where closed is unset.
func assertTreeClosesMember(t *testing.T, r *retroRig, mark int64, closed bool) {
	t.Helper()
	want := 0
	if closed {
		want = 1
	}
	closes := map[claim.Role]int{}
	for _, request := range supervisesSince(t, r.pool, waitingMember, mark) {
		if request.Op == "tree_close" {
			closes[request.Role]++
		}
	}
	for _, role := range claim.Roles {
		if closes[role] != want {
			t.Fatalf("tree_close rows of %s since the mark = %v, want %d of its %s", waitingMember, closes, want, role)
		}
	}
	if removals := rowsSince(t, r.pool, waitingMember, string(record.OutboxKindWorkspaceRemove), mark); len(removals) != want {
		t.Fatalf("workspace removals of %s since the mark = %d, want %d", waitingMember, len(removals), want)
	}
}

// assertNoRetroOfTheRunOpen fails unless no retro of no phase of waitingMember is open, nor was
// ever bound: the old line's run had its retro as a phase before its merge.
func assertNoRetroOfTheRunOpen(t *testing.T, r *retroRig) {
	t.Helper()
	for _, row := range runRetrosOf(t, r.pool, waitingMember) {
		if row.open() || row.openedAt != nil {
			t.Fatalf("the run_retros row of %s run %d = %+v, want no retro of no phase opened", waitingMember, row.generation, row)
		}
	}
	if bounds := rowsSince(t, r.pool, waitingMember, string(record.OutboxKindRetroBound), 0); len(bounds) != 0 {
		t.Fatalf("retro_bound rows of %s = %+v, want none", waitingMember, bounds)
	}
}

// assertEndedByItsBound fails unless the rows newer than mark end waitingMember's retro of run 3
// stopped by its bound, its step row ended stopped with no rating, and stop nothing more of the
// member, whose claims and pod the linger's start suspended: it is in the workflow, so the end
// takes none of them (finishRetroAfterClose).
func assertEndedByItsBound(t *testing.T, r *retroRig, mark int64) {
	t.Helper()
	if row, _ := runRetroOf(t, r.pool, waitingMember, 3); row.ended == nil || row.outcome != record.RetroOutcomeStopped || row.endedBy != record.RetroEndBound {
		t.Fatalf("the run_retros row of %s at its bound = %+v, want the retro ended stopped by its bound", waitingMember, row)
	}
	if _, ends, rated := retroStepsSince(t, r.pool, waitingMember, mark); len(ends) != 1 || resultOf(ends[0]) != string(ResultStopped) || len(rated) != 0 {
		t.Fatalf("the retro's step row at its bound: ends %+v, ratings %+v; want one end, stopped, and no rating", ends, rated)
	}
	supervises := supervisesSince(t, r.pool, waitingMember, mark)
	for _, role := range claim.Roles {
		if stops := stopsOf(supervises, role); len(stops) != 0 {
			t.Fatalf("stops of %s's %s at its retro's bound = %+v, want none: the linger's start suspended it", waitingMember, role, stops)
		}
	}
	if suspends := rowsSince(t, r.pool, waitingMember, string(record.OutboxKindIssueSuspend), mark); len(suspends) != 0 {
		t.Fatalf("issue_suspend rows of %s at its retro's bound = %d, want none: the linger's start took its pod", waitingMember, len(suspends))
	}
}

// retroLines is each line a run of these tests walks: the line of the retro beside the merge, and
// the line of the release before, whose row of run_retros holds retro_beside_merge false.
var retroLines = []struct {
	name    string
	oldLine bool
}{{"beside the merge", false}, {"the release before", true}}

// A member of a tree whose root a person moved to the backlog, its merger having sent its work
// back, or held for its children after that return, has its retro beside the merge open with its
// task waiting (retroTaskOwed). While the tree runs, the retro's bound ends nothing and comes due
// again a bound later, as before. Once the root's backlog lingers the tree, no move into merging
// can give that task (retroTaskWaits): the linger's start suspends every claim of the member, the
// retro's agent among them, and takes its pod, as it does for the twin of the member on the line of
// the release before, whose run had its retro as a phase before its merge; the bound's next come-due
// ends the retro stopped; and the linger's end closes the member, a tree_close of each of its roles
// and the removal of its workspace, as it closes the twin. Under a linger shorter than the bound,
// the linger's end keeps the member out of the close while its retro is open, and the bound's end
// of that retro, past the linger, leaves the member's close to the hour after it
// (closeTreeAfterRetros), which closes it then; the twin closes at the linger's end.
func TestAWaitingRetroInALingeringTreeEndsAtItsBoundAndItsMemberClosesAsOnTheOldLine(t *testing.T) {
	t.Parallel()
	for _, member := range []struct {
		name string
		seed func(t *testing.T, r *retroRig, oldLine bool)
	}{
		{"a member its merger sent back", memberSentBack},
		{"a member held for its children after its merger sent it back", memberHeldForChildren},
	} {
		for _, line := range retroLines {
			t.Run(member.name+", on the line "+line.name, func(t *testing.T) {
				t.Parallel()
				r := newRetroRig(t)
				r.engine.cfg.Linger = configLinger
				member.seed(t, r, line.oldLine)

				// The tree runs: the first come-due of the bound ends nothing.
				r.at(RetroAfterCloseBound + 2*time.Hour)
				if line.oldLine {
					assertNoRetroOfTheRunOpen(t, r)
				} else {
					again := retroOpened.Add(2*RetroAfterCloseBound + 2*time.Hour)
					err := boundComesDue(r)
					if at, ok := wait.UntilAt(err); !errors.Is(err, wait.ErrWaiting) || !ok || !at.Equal(again) {
						t.Fatalf("the bound row while the tree runs = %v, want a wait until %s, a bound later", err, again)
					}
					if row, _ := runRetroOf(t, r.pool, waitingMember, 3); !row.open() {
						t.Fatalf("the run_retros row past its bound while the tree runs = %+v, want the retro open, its task waiting", row)
					}
				}

				r.at(RetroAfterCloseBound + 3*time.Hour)
				assertSuspendedByTheLinger(t, r, rootParks(t, r))

				r.at(2*RetroAfterCloseBound + 3*time.Hour)
				bound := lastOutboxID(t, r.pool)
				if line.oldLine {
					assertNoRetroOfTheRunOpen(t, r)
				} else {
					if err := boundComesDue(r); err != nil {
						t.Fatalf("the bound row come due again while the tree lingers = %v, want the retro ended", err)
					}
					assertEndedByItsBound(t, r, bound)
				}

				r.at(RetroAfterCloseBound + 3*time.Hour + configLinger + time.Minute)
				expired := lastOutboxID(t, r.pool)
				if err := lingerEndComesDue(r); err != nil {
					t.Fatalf("the linger's end = %v, want it applied", err)
				}
				assertTreeClosesMember(t, r, expired, true)
				if retros := runRetrosOf(t, r.pool, waitingMember); len(retros) == 0 || retros[0].open() {
					t.Fatalf("the run_retros rows of %s after the linger's end = %+v, want its run's, with no retro open", waitingMember, retros)
				}
			})
		}
	}

	for _, line := range retroLines {
		t.Run("a member its merger sent back, under a linger shorter than the bound, on the line "+line.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			memberSentBack(t, r, line.oldLine)
			r.at(2 * time.Hour)
			assertSuspendedByTheLinger(t, r, rootParks(t, r))

			r.at(3*time.Hour + time.Minute)
			expired := lastOutboxID(t, r.pool)
			if err := lingerEndComesDue(r); err != nil {
				t.Fatalf("the linger's end = %v, want it applied", err)
			}
			assertTreeClosesMember(t, r, expired, line.oldLine)
			if line.oldLine {
				assertNoRetroOfTheRunOpen(t, r)
				return
			}

			r.at(RetroAfterCloseBound + 2*time.Hour)
			bound := lastOutboxID(t, r.pool)
			if err := boundComesDue(r); err != nil {
				t.Fatalf("the bound row past the linger's end = %v, want the retro ended", err)
			}
			assertEndedByItsBound(t, r, bound)
			ended, fact := retrosEndedRow(t, r.pool, waitingMember, 3, bound)
			r.clock.now = ended.Add(pods.RetroWakeWindow + time.Minute)
			closing := lastOutboxID(t, r.pool)
			if _, err := intake.ApplyFact(context.Background(), r.pool, "outbox", LingerAfterRetrosEventID("LEGION-208", 1, ended), fact, r.engine,
				admissionStub{}); err != nil {
				t.Fatalf("the close of the tree the hour after its last retro ended = %v, want it applied", err)
			}
			assertTreeClosesMember(t, r, closing, true)
		})
	}
}

// A member of a lingering tree whose retro beside the merge waits for its task, its merger having
// sent its work back, is moved to done by a person before the retro's bound comes due. The done
// gives that retro its task, the retro after a close's (retroAtClose, retroTaskOwed), whether or
// not the tree lingers: the implementer's one start of no phase naming the run, no second retro
// step row, its claim kept and no IssueSuspend, and the bound moved to 24 hours after the done. The
// twin on the line of the release before had its retro as a phase before its merge, so its done
// owes none and closes its claims as any close that owes no retro. Each retro of the run thus runs
// once, and the report of this one closes the claim of its agent and takes the member's pod. The
// linger's end then closes the member on both lines.
func TestAWaitingRetroOfALingeringTreesMemberMovedDoneIsGivenItsTask(t *testing.T) {
	t.Parallel()
	for _, line := range retroLines {
		t.Run("on the line "+line.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.engine.cfg.Linger = configLinger
			memberSentBack(t, r, line.oldLine)
			r.at(2 * time.Hour)
			assertSuspendedByTheLinger(t, r, rootParks(t, r))

			r.at(3 * time.Hour)
			mark := lastOutboxID(t, r.pool)
			r.person(t, waitingMember, "done")
			issueStandsIn(t, r.pool, waitingMember, phase.Done)
			if line.oldLine {
				assertNoRetroQueued(t, r.pool, waitingMember, mark)
				assertClosedAsToday(t, r.pool, waitingMember, mark, 1, 1)
				assertNoRetroOfTheRunOpen(t, r)
			} else {
				start := assertOneRetroStart(t, r.pool, waitingMember, 3, mark)
				if !strings.Contains(start.Task, "This issue is closed") || strings.Contains(start.Task, "This issue is not closed") {
					t.Fatalf("the retro's task at the done = %q, want the task of the retro after a close", start.Task)
				}
				if starts, ends, _ := retroStepsSince(t, r.pool, waitingMember, mark); len(starts) != 0 || len(ends) != 0 {
					t.Fatalf("the retro's step row at the done: starts %+v, ends %+v; want neither: the run's one retro runs on", starts, ends)
				}
				assertSpared(t, r.pool, waitingMember, mark, claim.RoleImplementer)
				assertRunRetroOpen(t, r.pool, waitingMember, 3, treeRoleToken(t, waitingMember, claim.RoleImplementer),
					retroOpened.Add(3*time.Hour+RetroAfterCloseBound), mark)

				r.at(4 * time.Hour)
				reported := lastOutboxID(t, r.pool)
				if result := r.report(t, waitingMember, 3); result.Refusal != nil {
					t.Fatalf("the report of the retro while the tree lingers was refused: %+v", result.Refusal)
				}
				if row, _ := runRetroOf(t, r.pool, waitingMember, 3); row.ended == nil || row.outcome != record.RetroOutcomePassed || row.endedBy != record.RetroEndReport {
					t.Fatalf("the run_retros row after the report = %+v, want the retro ended passed by its report", row)
				}
				assertRetroIssueStops(t, r.pool, waitingMember, reported, true)
			}

			r.at(2*time.Hour + configLinger + time.Minute)
			expired := lastOutboxID(t, r.pool)
			if err := lingerEndComesDue(r); err != nil {
				t.Fatalf("the linger's end = %v, want it applied", err)
			}
			assertTreeClosesMember(t, r, expired, true)
		})
	}
}
