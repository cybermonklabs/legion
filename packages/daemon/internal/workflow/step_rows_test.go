package workflow

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

type rowStep struct {
	task  string
	place int
}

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

func TestARowOfNoStepBecomesTheRowOfTheRolesStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := textEngine()
	root := stepRootAt(t, pool, "LEGION-208", phase.Admitted, 2)
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Pass: 2})
	seedDefaultPlan(t, pool, root.Key, root.Generation-1)
	seedRunAt(t, pool, root.Key, root.Generation-1, record.StepPlace{Task: defaultTask, Kind: record.PlaceStep, Place: 2},
		wakeTokenOf(t, root.Key, claim.RoleImplementer), record.RunEntry{Entry: 4}, stepClock, false)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	rows := rolesRows(t, pool, root.Key, claim.RoleImplementer)
	if row, ok := rows[rowStep{"a", 1}]; len(rows) != 1 || !ok || row.Pass != 2 {
		t.Fatalf("the implementer's rows = %+v, want one, at step 1 of task a, keeping its counts", rows)
	}
	if raised := entryOf(t, pool, root.Key, claim.RoleImplementer); runStep(raised) != (rowStep{"a", 1}) || raised.Entry.Entry != 5 {
		t.Fatalf("the implementer's entry stands on the run %+v, want the run of step 1 of task a, raised to entry 5", raised)
	}
}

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
	if row, ok := rows[rowStep{"a", 2}]; len(rows) != 1 || !ok || row.ReviewedHead != "head-read-before" {
		t.Fatalf("the reviewer's rows = %+v, want one, at step 2, with the commit written before its step", rows)
	}
	if raised := entryOf(t, pool, root.Key, claim.RoleReviewer); runStep(raised) != (rowStep{"a", 2}) || raised.Entry.Entry == 0 {
		t.Fatalf("the reviewer's entry stands on the run %+v, want the run of step 2, which raised one", raised)
	}
}

func TestTheRetroKeepsARowOfItsOwnBesideTheImplementersStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := textEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	walksTodaysLine(t, pool, root.Key, root.Generation)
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
	runs := roleEntryRuns(t, pool, root.Key, claim.RoleImplementer)
	if step.HandoffRecord != "implement-1" || retro.Completed() || runs[rowStep{"a", 0}].Entry.Entry <= runs[rowStep{"a", 1}].Entry.Entry {
		t.Fatalf("the implementer's step row = %+v, retro row = %+v and runs %+v, want the step's report kept and the retro's run raised above the step's with none",
			step, retro, runs)
	}
	if row, entry := roleRowOf(t, pool, engine, root.Key, claim.RoleImplementer), roleEntryOf(t, pool, engine, root.Key, claim.RoleImplementer); row.StepPlace != 0 ||
		entry.Entry.Entry != runs[rowStep{"a", 0}].Entry.Entry {
		t.Fatalf("the engine's implementer row in the retro = %+v on the entry of the run %+v, want the retro's", row, entry)
	}

	move(t, pool, engine, root.Key, TriggerBackward, stepPlace(1), record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1})
	rows = rolesRows(t, pool, root.Key, claim.RoleImplementer)
	step, retro = rows[rowStep{"a", 1}], rows[rowStep{"a", 0}]
	runs = roleEntryRuns(t, pool, root.Key, claim.RoleImplementer)
	if len(rows) != 2 || runs[rowStep{"a", 1}].Entry.Entry <= runs[rowStep{"a", 0}].Entry.Entry || step.Completed() {
		t.Fatalf("the implementer's rows after the move back = %+v and runs %+v, want its step's and its retro's alone, the step's run raised above the retro's, its row with no report",
			rows, runs)
	}
	if now := rowNowOf(t, pool, root.Key, claim.RoleImplementer); now.StepPlace != 1 {
		t.Errorf("the implementer's row now after the move back = %+v, want the row of step 1, where the task stands", now)
	}
}

func TestTheRetroBesideTheMergeKeepsNoRowBesideTheImplementersStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := textEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	completes(t, pool, engine, claim.RoleImplementer, "implement", 1)
	completes(t, pool, engine, claim.RoleReviewer, "review", 1)
	reported := rolesRows(t, pool, root.Key, claim.RoleImplementer)
	stepRun := roleEntryRuns(t, pool, root.Key, claim.RoleImplementer)[rowStep{"a", 1}]
	if step, ok := reported[rowStep{"a", 1}]; len(reported) != 1 || !ok || step.HandoffRecord != "implement-1" || stepRun.Entry.Entry == 0 {
		t.Fatalf("the implementer's rows before the approval = %+v, its step's run %+v, want its step's row alone, with its report implement-1, its run raised",
			reported, stepRun)
	}

	merger := raisedRun(t, pool, root.Key, claim.RoleMerger, func() {
		move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	})
	assertWalksAt(t, pool, engine, root.Key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
	if retros := retroStartsOf(supervisesSince(t, pool, root.Key, 0)); len(retros) != 1 || retros[0].Role != claim.RoleImplementer {
		t.Fatalf("the starts of the retro at the approval = %+v, want the implementer's one, a task of no phase", retros)
	}
	if place := merger.Ref.Place(); place != (record.StepPlace{Task: "a", Kind: record.PlaceMerge}) {
		t.Fatalf("the approval raised the merger's entry on the run of %+v, want its merge's, task a at place 0", place)
	}
	if _, ok := rolesRows(t, pool, root.Key, claim.RoleMerger)[rowStep{"a", 0}]; !ok {
		t.Fatalf("the approval wrote the merger no row of its merge, task a at place 0")
	}
	if rows := rolesRows(t, pool, root.Key, claim.RoleImplementer); !reflect.DeepEqual(rows, reported) {
		t.Fatalf("the implementer's rows in merging = %+v, want its step's alone, as its report left it: %+v", rows, reported)
	}
	engineRow, routeRow, engineEntry, routeEntry := readsOfRole(t, pool, engine, root.Key, claim.RoleImplementer)
	for _, read := range []struct {
		reader string
		row    record.PhaseRow
		entry  record.Run
	}{{"the engine", engineRow, engineEntry}, {"the completion route", routeRow, routeEntry}} {
		if read.row.StepTask != "a" || read.row.StepPlace != 0 || read.entry.Entry.Entry != 0 || read.row.Completed() || read.row.HandoffRecord != "" {
			t.Fatalf("%s reads the implementer's row in merging as %+v on the entry of the run %+v, want the zero row of its retro's place, task a at place 0, which no entry raised",
				read.reader, read.row, read.entry)
		}
	}
	if now, entry := rowNowOf(t, pool, root.Key, claim.RoleImplementer), entryOf(t, pool, root.Key, claim.RoleImplementer); now.StepPlace != 1 ||
		entry.Entry.Entry != stepRun.Entry.Entry {
		t.Fatalf("the implementer's row now in merging = %+v on the entry of the run %+v, want its step's, which its last entry raised", now, entry)
	}

	step := raisedRun(t, pool, root.Key, claim.RoleImplementer, func() {
		move(t, pool, engine, root.Key, TriggerBackward, stepPlace(1), record.PhaseRow{})
	})
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1})
	if rows := rolesRows(t, pool, root.Key, claim.RoleImplementer); len(rows) != 1 || runStep(step) != (rowStep{"a", 1}) || rows[rowStep{"a", 1}].Completed() {
		t.Fatalf("the implementer's rows after the merger's return = %+v, its entry raised on the run %+v, want its step's row alone, with no report, and its step's run raised",
			rows, step)
	}
	readsTheRaisedRun(t, pool, engine, root.Key, claim.RoleImplementer, step, "the merger's return to implementing")
	if now, entry := rowNowOf(t, pool, root.Key, claim.RoleImplementer), entryOf(t, pool, root.Key, claim.RoleImplementer); now.StepPlace != 1 ||
		entry.Entry.Entry != step.Entry.Entry {
		t.Fatalf("the implementer's row now after the merger's return = %+v on the entry of the run %+v, want the row of step 1, where the task stands", now, entry)
	}
}

func raisedRuns(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, act func()) []record.Run {
	t.Helper()
	before := roleEntryRuns(t, pool, key, role)
	act()
	var raised []record.Run
	for step, run := range roleEntryRuns(t, pool, key, role) {
		if was, ok := before[step]; !ok || run.Entry.Entry != was.Entry.Entry {
			raised = append(raised, run)
		}
	}
	return raised
}

func raisedRun(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, act func()) record.Run {
	t.Helper()
	raised := raisedRuns(t, pool, key, role, act)
	if len(raised) != 1 {
		t.Fatalf("the %s's runs of %s whose start raised an entry = %+v, want one", role, key, raised)
	}
	return raised[0]
}

func readsOfRole(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role) (engineRow, routeRow record.PhaseRow, engineEntry, routeEntry record.Run) {
	t.Helper()
	onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		s, err := engine.standingScope(ctx, tx, issue)
		if err != nil {
			return err
		}
		rows, err := engine.store.Phases(ctx, tx, key)
		if err != nil {
			return err
		}
		runs, err := engine.store.EntryRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		engineRow, engineEntry = phaseRowIn(rows, s.issue, s.walk, role), entryRunIn(runs, s.issue, s.walk, role)
		stored, err := engine.store.Plan(ctx, tx, key, issue.Generation)
		if err != nil {
			return err
		}
		running, ok := stored.TaskOf(s.walk.Task)
		if !ok {
			return fmt.Errorf("the plan of %s holds no task %s, the task the engine's scope walks", key, s.walk.Task)
		}
		merging, ok := stored.MergingTask()
		merges := ok && running.Task == merging
		routeRow = record.PhaseRowAt(rows, role, running.Task, running.Place, stored.Steps[running.Task], merges, record.StandsAt(issue))
		place, placed := record.RunPlaceAt(role, running.Task, running.Place, stored.Steps[running.Task], merges, record.StandsAt(issue))
		routeEntry = record.EntryRunAt(runs, key, issue.Generation, role, place, placed)
		return nil
	})
	return engineRow, routeRow, engineEntry, routeEntry
}

func readsTheRaisedRun(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role, raised record.Run, entry string) {
	t.Helper()
	engineRow, routeRow, engineEntry, routeEntry := readsOfRole(t, pool, engine, key, role)
	step := runStep(raised)
	for _, read := range []struct {
		reader string
		row    record.PhaseRow
		entry  record.Run
	}{{"the engine", engineRow, engineEntry}, {"the completion route", routeRow, routeEntry}} {
		if read.row.StepTask != step.task || read.row.StepPlace != step.place || read.entry.Entry.Entry != raised.Entry.Entry {
			t.Fatalf("after %s, %s reads the %s's row of step (%q, %d) at entry %d, want the row of the step of the run the entry raised, step (%q, %d) at entry %d",
				entry, read.reader, role, read.row.StepTask, read.row.StepPlace, read.entry.Entry.Entry, step.task, step.place, raised.Entry.Entry)
		}
	}
}

func TestEveryEntryRaisesTheRowItsRoleIsReadAt(t *testing.T) {
	t.Parallel()
	retro, merge := record.TaskPlace{Kind: record.PlaceRetro}, record.TaskPlace{Kind: record.PlaceMerge}
	entered := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role, at record.TaskPlace, entry string, act func()) {
		t.Helper()
		raised := raisedRun(t, pool, key, role, act)
		if place := raised.Ref.Place(); place != at.StepPlace("a") {
			t.Fatalf("%s raised the %s's entry on the run of %+v, want task a at %+v", entry, role, place, at)
		}
		if _, ok := rolesRows(t, pool, key, role)[runStep(raised)]; !ok {
			t.Fatalf("%s wrote the %s no row of its step, task a at %+v", entry, role, at)
		}
		readsTheRaisedRun(t, pool, engine, key, role, raised, entry)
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
		walksTodaysLine(t, pool, root.Key, root.Generation)
		entered(t, pool, engine, root.Key, claim.RoleTester, stepPlace(2), "the implementer's completion", func() {
			completes(t, pool, engine, claim.RoleImplementer, "implement", 1)
		})
		entered(t, pool, engine, root.Key, claim.RoleTester, stepPlace(2), "the tester's promotion", func() {
			onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
				s, err := engine.PromotedScope(ctx, tx, issue, claim.RoleTester)
				if err != nil {
					return err
				}
				_, err = engine.StartPromotedWorker(ctx, tx, s, claim.RoleTester, false, nil)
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
		if read, _, _, _ := readsOfRole(t, pool, engine, root.Key, claim.RoleImplementer); read.StepPlace != 1 {
			t.Fatalf("the implementer's row where the task stands at the reviewer's step = %+v, want its step's, before the reviewer's", read)
		}
		if now := rowNowOf(t, pool, root.Key, claim.RoleImplementer); now.StepTask != "a" || now.StepPlace != 0 {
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

	t.Run("on the line of the retro beside the merge, a plan walked through its steps, a promotion, approvals into the merge and the merger's returns", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := textEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
		approves := func(n int) func() {
			return func() {
				if raised := raisedRuns(t, pool, root.Key, claim.RoleImplementer, func() {
					completes(t, pool, engine, claim.RoleReviewer, "review", n)
					move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
				}); len(raised) != 0 {
					t.Fatalf("approval %d raised the implementer's entry on the runs %+v, want none: the retro beside the merge is a task of no phase", n, raised)
				}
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
				s, err := engine.PromotedScope(ctx, tx, issue, claim.RoleTester)
				if err != nil {
					return err
				}
				_, err = engine.StartPromotedWorker(ctx, tx, s, claim.RoleTester, false, nil)
				return err
			})
		})
		entered(t, pool, engine, root.Key, claim.RoleReviewer, stepPlace(3), "the tester's pass", func() {
			completes(t, pool, engine, claim.RoleTester, "test", 1)
		})
		entered(t, pool, engine, root.Key, claim.RoleMerger, merge, "the first approval", approves(1))
		if retros := retroStartsOf(supervisesSince(t, pool, root.Key, 0)); len(retros) != 1 || retros[0].Role != claim.RoleImplementer {
			t.Fatalf("the starts of the retro at the first approval = %+v, want the implementer's one, a task of no phase", retros)
		}
		entered(t, pool, engine, root.Key, claim.RoleReviewer, stepPlace(3), "the merger's return to reviewing", func() {
			move(t, pool, engine, root.Key, TriggerBackward, stepPlace(3), record.PhaseRow{})
		})
		read, _, entry, _ := readsOfRole(t, pool, engine, root.Key, claim.RoleImplementer)
		if now, nowEntry := rowNowOf(t, pool, root.Key, claim.RoleImplementer), entryOf(t, pool, root.Key, claim.RoleImplementer); read.StepPlace != 1 ||
			now.StepTask != "a" || now.StepPlace != 1 || nowEntry.Entry.Entry != entry.Entry.Entry {
			t.Fatalf("the implementer's row where the task stands at the reviewer's step = %+v on the entry of the run %+v and its row now = %+v on the entry of the run %+v, want both its step's",
				read, entry, now, nowEntry)
		}
		entered(t, pool, engine, root.Key, claim.RoleMerger, merge, "the second approval", approves(2))
		entered(t, pool, engine, root.Key, claim.RoleImplementer, stepPlace(1), "the merger's return to implementing", func() {
			move(t, pool, engine, root.Key, TriggerBackward, stepPlace(1), record.PhaseRow{})
		})
		entered(t, pool, engine, root.Key, claim.RoleTester, stepPlace(2), "the implementer's second completion", func() {
			completes(t, pool, engine, claim.RoleImplementer, "implement", 2)
		})
		entered(t, pool, engine, root.Key, claim.RoleReviewer, stepPlace(3), "the tester's second pass", func() {
			completes(t, pool, engine, claim.RoleTester, "test", 2)
		})
		entered(t, pool, engine, root.Key, claim.RoleMerger, merge, "the third approval", approves(3))
		if rows := rolesRows(t, pool, root.Key, claim.RoleImplementer); len(rows) != 1 {
			t.Fatalf("the implementer's rows after the walk = %+v, want its step's alone: no entry raised a row at its retro's place", rows)
		}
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
			rowsBefore := rolesRows(t, pool, root.Key, claim.RoleTester)
			var before record.PhaseRow
			var refused error
			if raised := raisedRuns(t, pool, root.Key, claim.RoleTester, func() {
				onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
					s, err := engine.standingScope(ctx, tx, issue)
					if err != nil {
						return err
					}
					rows, err := engine.store.Phases(ctx, tx, issue.Key)
					if err != nil {
						return err
					}
					before = phaseRowIn(rows, s.issue, s.walk, claim.RoleTester)
					open, err := engine.store.OpenRuns(ctx, tx, []string{issue.Key})
					if err != nil {
						return err
					}
					_, _, refused = engine.enter(ctx, tx, &s, claim.RoleTester, "Test the widget.", "", false, nil, taskPull{})
					after, err := engine.store.OpenRuns(ctx, tx, []string{issue.Key})
					if err != nil {
						return err
					}
					if !reflect.DeepEqual(after, open) {
						t.Errorf("the tester's raise left the open runs %+v, want %+v as they stood", after, open)
					}
					return nil
				})
			}); len(raised) != 0 {
				t.Fatalf("the tester's raise raised its entry on the runs %+v, want none: it stands at no step of its own", raised)
			}
			if refused == nil || !strings.Contains(refused.Error(), string(claim.RoleTester)) {
				t.Fatalf("the tester's raise answered %v, want a refusal naming the tester: no run of its would keep the entry", refused)
			}
			if rows := rolesRows(t, pool, root.Key, claim.RoleTester); !reflect.DeepEqual(rows, rowsBefore) {
				t.Fatalf("the tester's rows after its refused raise = %+v, want %+v as they stood", rows, rowsBefore)
			}
			engineRow, routeRow, engineEntry, routeEntry := readsOfRole(t, pool, engine, root.Key, claim.RoleTester)
			for _, read := range []struct {
				reader string
				row    record.PhaseRow
				entry  record.Run
			}{{"the engine before the raise", before, record.Run{}}, {"the engine", engineRow, engineEntry}, {"the completion route", routeRow, routeEntry}} {
				if read.row.StepTask != "" || read.row.StepPlace != 0 || read.entry.Entry.Entry != 0 {
					t.Fatalf("%s reads the tester's row of step (%q, %d) on the entry of the run %+v, want its row of no step, on no entry",
						read.reader, read.row.StepTask, read.row.StepPlace, read.entry)
				}
			}
		})
	}

	t.Run("a role entered while the task stands at another role's step", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := textEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		rowsBefore := rolesRows(t, pool, root.Key, claim.RoleReviewer)
		var refused error
		if raised := raisedRuns(t, pool, root.Key, claim.RoleReviewer, func() {
			onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
				s, err := engine.standingScope(ctx, tx, issue)
				if err != nil {
					return err
				}
				open, err := engine.store.OpenRuns(ctx, tx, []string{issue.Key})
				if err != nil {
					return err
				}
				_, _, refused = engine.enter(ctx, tx, &s, claim.RoleReviewer, "Review the widget.", "", false, nil, taskPull{})
				after, err := engine.store.OpenRuns(ctx, tx, []string{issue.Key})
				if err != nil {
					return err
				}
				if !reflect.DeepEqual(after, open) {
					t.Errorf("the reviewer's raise left the open runs %+v, want %+v as they stood", after, open)
				}
				return nil
			})
		}); len(raised) != 0 {
			t.Fatalf("the reviewer's raise raised its entry on the runs %+v, want none: the task stands at the implementer's step", raised)
		}
		if refused == nil || !strings.Contains(refused.Error(), string(claim.RoleReviewer)) || !strings.Contains(refused.Error(), `task "a" stands at step 1`) {
			t.Fatalf("the reviewer's raise answered %v, want a refusal naming the reviewer, task a and the step 1 it stands at", refused)
		}
		if rows := rolesRows(t, pool, root.Key, claim.RoleReviewer); !reflect.DeepEqual(rows, rowsBefore) {
			t.Fatalf("the reviewer's rows after its refused raise = %+v, want %+v as they stood", rows, rowsBefore)
		}
		engineRow, routeRow, engineEntry, routeEntry := readsOfRole(t, pool, engine, root.Key, claim.RoleReviewer)
		for _, read := range []struct {
			reader string
			row    record.PhaseRow
			entry  record.Run
		}{{"the engine", engineRow, engineEntry}, {"the completion route", routeRow, routeEntry}} {
			if read.row.StepTask != "a" || read.row.StepPlace != 2 || read.entry.Entry.Entry != 0 {
				t.Fatalf("%s reads the reviewer's row of step (%q, %d) on the entry of the run %+v, want its own step's, (a, 2), on no entry",
					read.reader, read.row.StepTask, read.row.StepPlace, read.entry)
			}
		}
	})
}
