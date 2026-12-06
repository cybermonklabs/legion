package workflow

import (
	"cmp"
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// rowStep is the step a phases row runs (record.PhaseRow.StepTask, StepPlace), which with the issue
// and the role is the row's key: ("", 0) for a row of no step, (task, 0) for the retro's and the
// merge's rows.
type rowStep struct {
	task  string
	place int
}

// rolesRows is every phases row of key's role, by the step it runs, so a row of no step and the
// retro's row, both at place 0, are two rows here.
func rolesRows(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) map[rowStep]record.PhaseRow {
	t.Helper()
	rows := map[rowStep]record.PhaseRow{}
	for _, row := range issuePhases(t, pool, key) {
		if row.Role == role {
			rows[rowStep{row.StepTask, row.StepPlace}] = row
		}
	}
	return rows
}

// roleRowNow is role's row of key now, the one with the highest entry (latestRow), read with no
// walk: where an entry of the role rose since, whichever step's, it is the row that rose.
func roleRowNow(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) record.PhaseRow {
	t.Helper()
	return latestRow(issuePhases(t, pool, key), role)
}

// latestRow is role's row among rows with the highest entry, of rows level on one entry the later
// step, and the zero row where rows hold none of role: a test's read of the row the role's last
// entry raised, whatever task's step it runs, which a test asserts an entry's raise on.
func latestRow(rows []record.PhaseRow, role claim.Role) record.PhaseRow {
	var latest record.PhaseRow
	found := false
	for _, row := range rows {
		if row.Role == role && (!found || cmp.Or(cmp.Compare(row.Entry, latest.Entry), cmp.Compare(row.StepTask, latest.StepTask),
			cmp.Compare(row.StepPlace, latest.StepPlace)) > 0) {
			latest, found = row, true
		}
	}
	return latest
}

// A role's row of no step, the row a new generation cleared, is the row its first step's entry
// raises (record.Store.MovePhaseToStep): the role keeps one row, which carries the record it last
// named across the generation, and no row of no step stands beside the step's.
func TestARowOfNoStepBecomesTheRowOfTheRolesStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := textEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Entry: 4,
		LastHandoff: "implement-of-the-generation-before", EntryRaisedAt: stepClock})
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	rows := rolesRows(t, pool, root.Key, claim.RoleImplementer)
	if row, ok := rows[rowStep{"a", 1}]; len(rows) != 1 || !ok || row.Entry != 5 || row.LastHandoff != "implement-of-the-generation-before" {
		t.Fatalf("the implementer's rows = %+v, want one, at step 1 of task a, raised to entry 5, keeping the record it last named", rows)
	}
}

// A role read and written before its first step is written on the row of that step: a reviewer's
// row read and written back while the task stands at the implementer's step is the row of the
// reviewer's step (Engine.phaseRow, record.RoleRowAt), which the reviewer's start then raises, so
// the role keeps one row and what was written stands on it.
func TestAWriteBeforeARolesFirstStepLandsOnThatStepsRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := textEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		row, err := engine.phaseRow(ctx, tx, *issue, claim.RoleReviewer)
		if err != nil {
			return err
		}
		row.ReviewedHead = "head-read-before"
		return engine.store.PutPhase(ctx, tx, row)
	})
	completes(t, pool, engine, claim.RoleImplementer, "implement", 1)
	assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, record.TaskPlace{Kind: record.PlaceStep, Position: 2})
	rows := rolesRows(t, pool, root.Key, claim.RoleReviewer)
	if row, ok := rows[rowStep{"a", 2}]; len(rows) != 1 || !ok || row.ReviewedHead != "head-read-before" || row.Entry == 0 {
		t.Fatalf("the reviewer's rows = %+v, want one, at step 2, raised, with the commit written before its step", rows)
	}
}

// The implementer's retro keeps a row of its own, at place 0 of the task, beside the row of its
// step, and no other row of the implementer stands, a row of no step among them: the retro's entry
// is raised on that row, above the step's, and the step's row keeps its report, which the engine
// reads where the task stands. A move back out of the retro to the implementer's step raises that
// step's row above the retro's, so the row with the highest entry, which a reader of the role's
// latest row reads (latestRow), is the row where the task stands.
func TestTheRetroKeepsARowOfItsOwnBesideTheImplementersStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := textEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	completes(t, pool, engine, claim.RoleImplementer, "implement", 1)
	completes(t, pool, engine, claim.RoleReviewer, "review", 1)
	move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})

	rows := rolesRows(t, pool, root.Key, claim.RoleImplementer)
	step, stepOK := rows[rowStep{"a", 1}]
	retro, retroOK := rows[rowStep{"a", 0}]
	if len(rows) != 2 || !stepOK || !retroOK {
		t.Fatalf("the implementer's rows in the retro = %+v, want two of task a, and no other: its step's at place 1 and its retro's at place 0", rows)
	}
	if step.HandoffRecord != "implement-1" || retro.Completed() || retro.Entry <= step.Entry {
		t.Fatalf("the implementer's step row = %+v and retro row = %+v, want the step's report kept and the retro raised above it with none", step, retro)
	}
	if row := roleRowOf(t, pool, engine, root.Key, claim.RoleImplementer); row.StepPlace != 0 || row.Entry != retro.Entry {
		t.Fatalf("the engine's implementer row in the retro = %+v, want the retro's", row)
	}

	move(t, pool, engine, root.Key, TriggerBackward, stepPlace(1), record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1})
	rows = rolesRows(t, pool, root.Key, claim.RoleImplementer)
	step, retro = rows[rowStep{"a", 1}], rows[rowStep{"a", 0}]
	if len(rows) != 2 || step.Entry <= retro.Entry || step.Completed() {
		t.Fatalf("the implementer's rows after the move back = %+v, want its step's and its retro's alone, the step raised above the retro with no report", rows)
	}
	if now := roleRowNow(t, pool, root.Key, claim.RoleImplementer); now.StepPlace != 1 {
		t.Errorf("the implementer's row now after the move back = %+v, want the row of step 1, where the task stands", now)
	}
}

// raisedRow runs act and answers the one phases row of key's role whose entry act raised, a row
// act wrote anew among them, failing the test where act raised none or more than one.
func raisedRow(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, act func()) record.PhaseRow {
	t.Helper()
	before := rolesRows(t, pool, key, role)
	act()
	var raised []record.PhaseRow
	for step, row := range rolesRows(t, pool, key, role) {
		if was, ok := before[step]; !ok || row.Entry != was.Entry {
			raised = append(raised, row)
		}
	}
	if len(raised) != 1 {
		t.Fatalf("the %s's rows of %s whose entry rose = %+v, want one", role, key, raised)
	}
	return raised[0]
}

// readsOfRole is role's row of key as the engine reads it on the walk of its run (phaseRowIn) and
// as the completion route reads it, from the stored plan's task, the place it stands at and its
// steps, and the phase the issue stands in (record.PhaseRowAt), both in one transaction.
func readsOfRole(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role) (engineRow, routeRow record.PhaseRow) {
	t.Helper()
	onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		s, _, err := engine.standingScope(ctx, tx, issue)
		if err != nil {
			return err
		}
		rows, err := engine.store.Phases(ctx, tx, key)
		if err != nil {
			return err
		}
		engineRow = phaseRowIn(rows, s.issue, s.walk, role)
		stored, err := engine.store.Plan(ctx, tx, key, issue.Generation)
		if err != nil {
			return err
		}
		running, err := stored.Task()
		if err != nil {
			return err
		}
		merging, ok := stored.MergingTask()
		task, _ := record.TaskOf(running.Task)
		routeRow = record.PhaseRowAt(rows, role, task, running.Place, stored.Steps[running.Task], ok && running.Task == merging, record.StandsAt(issue))
		return nil
	})
	return engineRow, routeRow
}

// readsTheRaisedRow fails the test unless the engine and the completion route both read role's
// row of key as raised, the row an entry of the role raised (raisedRow): its step and its entry.
func readsTheRaisedRow(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role, raised record.PhaseRow, entry string) {
	t.Helper()
	engineRow, routeRow := readsOfRole(t, pool, engine, key, role)
	for _, read := range []struct {
		reader string
		row    record.PhaseRow
	}{{"the engine", engineRow}, {"the completion route", routeRow}} {
		if read.row.StepTask != raised.StepTask || read.row.StepPlace != raised.StepPlace || read.row.Entry != raised.Entry {
			t.Fatalf("after %s, %s reads the %s's row of step (%q, %d) at entry %d, want the row the entry raised, step (%q, %d) at entry %d",
				entry, read.reader, role, read.row.StepTask, read.row.StepPlace, read.row.Entry, raised.StepTask, raised.StepPlace, raised.Entry)
		}
	}
}

// Every entry of a role raises the row the engine and the completion route read of that role where
// the task stands, since all three find it by one rule (record.RoleRowAt): a plan walked through
// its steps, a promotion of the role at its step, moves back out of the retro, the retro and the
// merge; a restart of a stopped task at its first step; and a return out of awaiting_children.
// After the retro's move back to the reviewer's step, the implementer's row where the task stands
// is its step's row, before the reviewer's, while its latest row (latestRow) is the retro's:
// the two rules give one row only while the role works where the task stands.
//
// A role the task gives no place, entered while the task waits at no act or while it stands at
// another role's step, raises its row in the task (record.TaskRowOf, RowOfTheTask): here it has
// no row at all, so the zero row stamped with task a at place 0, never a row of no step another
// task's step could take for its own. That is the row the engine and the route read of it before
// the entry, and so the row a reader writes back before it, as well as after it.
func TestEveryEntryRaisesTheRowItsRoleIsReadAt(t *testing.T) {
	t.Parallel()
	retro, merge := record.TaskPlace{Kind: record.PlaceRetro}, record.TaskPlace{Kind: record.PlaceMerge}
	// entered fails the test unless act raised the row of key's role at place of task a, the row
	// the engine and the route read of the role.
	entered := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role, at record.TaskPlace, entry string, act func()) {
		t.Helper()
		raised := raisedRow(t, pool, key, role, act)
		if raised.StepTask != "a" || raised.StepPlace != at.Position {
			t.Fatalf("%s raised the %s's row of step (%q, %d), want task a at %+v", entry, role, raised.StepTask, raised.StepPlace, at)
		}
		readsTheRaisedRow(t, pool, engine, key, role, raised, entry)
	}

	t.Run("a plan walked through its steps, a promotion, moves back and the retro to the merge", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := textEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
		approves := func(n int) func() {
			return func() {
				completes(t, pool, engine, claim.RoleReviewer, "review", n)
				move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
			}
		}

		entered(t, pool, engine, root.Key, claim.RoleImplementer, stepPlace(1), "the gate's opening", func() {
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		})
		entered(t, pool, engine, root.Key, claim.RoleTester, stepPlace(2), "the implementer's completion", func() {
			completes(t, pool, engine, claim.RoleImplementer, "implement", 1)
		})
		entered(t, pool, engine, root.Key, claim.RoleTester, stepPlace(2), "the tester's promotion", func() {
			onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
				s, _, err := engine.PromotedScope(ctx, tx, issue, record.ClaimWork{Role: claim.RoleTester})
				if err != nil {
					return err
				}
				_, err = engine.StartPromotedWorker(ctx, tx, s, claim.RoleTester, false)
				return err
			})
		})
		entered(t, pool, engine, root.Key, claim.RoleReviewer, stepPlace(3), "the tester's pass", func() {
			completes(t, pool, engine, claim.RoleTester, "test", 1)
		})
		entered(t, pool, engine, root.Key, claim.RoleImplementer, retro, "the first approval", approves(1))
		entered(t, pool, engine, root.Key, claim.RoleReviewer, stepPlace(3), "the retro's move back to reviewing", func() {
			move(t, pool, engine, root.Key, TriggerBackward, stepPlace(3), record.PhaseRow{})
		})
		if read, _ := readsOfRole(t, pool, engine, root.Key, claim.RoleImplementer); read.StepPlace != 1 {
			t.Fatalf("the implementer's row where the task stands at the reviewer's step = %+v, want its step's, before the reviewer's", read)
		}
		if now := roleRowNow(t, pool, root.Key, claim.RoleImplementer); now.StepTask != "a" || now.StepPlace != 0 {
			t.Fatalf("the implementer's row now after the move back to reviewing = %+v, want its retro's, which its last entry raised", now)
		}
		entered(t, pool, engine, root.Key, claim.RoleImplementer, retro, "the second approval", approves(2))
		entered(t, pool, engine, root.Key, claim.RoleImplementer, stepPlace(1), "the retro's move back to implementing", func() {
			move(t, pool, engine, root.Key, TriggerBackward, stepPlace(1), record.PhaseRow{})
		})
		entered(t, pool, engine, root.Key, claim.RoleTester, stepPlace(2), "the implementer's second completion", func() {
			completes(t, pool, engine, claim.RoleImplementer, "implement", 2)
		})
		entered(t, pool, engine, root.Key, claim.RoleReviewer, stepPlace(3), "the tester's second pass", func() {
			completes(t, pool, engine, claim.RoleTester, "test", 2)
		})
		entered(t, pool, engine, root.Key, claim.RoleImplementer, retro, "the third approval", approves(3))
		entered(t, pool, engine, root.Key, claim.RoleMerger, merge, "the retro's completion", func() {
			move(t, pool, engine, root.Key, TriggerRetroCompleted, record.TaskPlace{}, record.PhaseRow{})
		})
	})

	t.Run("a restart of a stopped task at its first step", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		held := stoppedAtTesting(t, pool, engine)
		entered(t, pool, engine, held.Key, claim.RoleImplementer, stepPlace(1), "the restart", func() {
			restartsAtStepOne(t, pool, engine, held.Key)
		})
	})

	t.Run("a return out of awaiting_children", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		waiting := waitsOnItsChild(t, pool, engine, "implementer", "reviewer")
		entered(t, pool, engine, waiting.Key, claim.RoleReviewer, stepPlace(2), "the return", func() {
			returnsFromChildren(t, pool, engine, waiting.Key)
		})
	})

	for _, tc := range []struct {
		name   string
		opened bool
	}{
		{"a role the task gives no place, entered while the task waits at no act", false},
		{"a role the task gives no place, entered while the task stands at another role's step", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := textEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
			if tc.opened {
				move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			}
			var before record.PhaseRow
			raised := raisedRow(t, pool, root.Key, claim.RoleTester, func() {
				onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
					s, _, err := engine.standingScope(ctx, tx, issue)
					if err != nil {
						return err
					}
					rows, err := engine.store.Phases(ctx, tx, issue.Key)
					if err != nil {
						return err
					}
					before = phaseRowIn(rows, s.issue, s.walk, claim.RoleTester)
					_, _, err = engine.enter(ctx, tx, &s, claim.RoleTester, "Test the widget.", "", false, nil)
					return err
				})
			})
			if raised.StepTask != "a" || raised.StepPlace != 0 || before.StepTask != raised.StepTask || before.StepPlace != raised.StepPlace {
				t.Fatalf("the tester's entry raised its row of step (%q, %d), and the engine read its row of step (%q, %d) before it; want both task a's row at place 0",
					raised.StepTask, raised.StepPlace, before.StepTask, before.StepPlace)
			}
			readsTheRaisedRow(t, pool, engine, root.Key, claim.RoleTester, raised, "the tester's entry")
		})
	}
}

// The clear of a role's handoff when it starts its next run answers the row it leaves
// (clearHandoff), the row the store then holds, so a caller that builds on the cleared row takes it
// rather than build it again: the implementer's row of its step, read while the reviewer's step
// runs, comes back with no report and as the store holds it; a clear with nothing left to clear
// answers the row as it stands; and the architect, whose row it reads not, is answered the zero
// row.
func TestTheClearOfAHandoffAnswersTheRowItLeaves(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := textEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	completes(t, pool, engine, claim.RoleImplementer, "implement", 1)
	if reported := rolesRows(t, pool, root.Key, claim.RoleImplementer)[rowStep{"a", 1}]; !reported.Completed() {
		t.Fatalf("the implementer's row of step 1 before the clear = %+v, want its report: the clear would prove nothing", reported)
	}
	for _, tc := range []struct {
		name string
		role claim.Role
		want func() record.PhaseRow
	}{
		{"the implementer's reported step", claim.RoleImplementer, func() record.PhaseRow {
			return rolesRows(t, pool, root.Key, claim.RoleImplementer)[rowStep{"a", 1}]
		}},
		{"the implementer's step again, with nothing left to clear", claim.RoleImplementer, func() record.PhaseRow {
			return rolesRows(t, pool, root.Key, claim.RoleImplementer)[rowStep{"a", 1}]
		}},
		{"the architect", claim.RoleArchitect, func() record.PhaseRow { return record.PhaseRow{} }},
	} {
		var left record.PhaseRow
		onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			s, _, err := engine.standingScope(ctx, tx, issue)
			if err != nil {
				return err
			}
			left, err = engine.clearHandoff(ctx, tx, s.issue, s.walk, tc.role)
			return err
		})
		if want := tc.want(); !reflect.DeepEqual(left, want) || left.Completed() {
			t.Fatalf("%s: the clear answered %+v, want the row it left, with no report: %+v", tc.name, left, want)
		}
	}
}
