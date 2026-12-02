package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// rolesRows is every phases row of key's role, by place.
func rolesRows(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role) map[int]record.PhaseRow {
	t.Helper()
	rows := map[int]record.PhaseRow{}
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		all, err := engine.store.Phases(ctx, tx, key)
		for _, row := range all {
			if row.Role == role {
				rows[row.StepPlace] = row
			}
		}
		return err
	})
	return rows
}

// roleRowNow is role's row of key now, the one with the highest entry (record.PhaseRowOf), read
// with no walk: where an entry of the role rose since, whichever step's, it is the row that rose.
func roleRowNow(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role) record.PhaseRow {
	t.Helper()
	var row record.PhaseRow
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := engine.store.Phases(ctx, tx, key)
		row = record.PhaseRowOf(rows, role)
		return err
	})
	return row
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
	move(t, pool, engine, root.Key, TriggerGateOpened, "", record.PhaseRow{})
	rows := rolesRows(t, pool, engine, root.Key, claim.RoleImplementer)
	if row, ok := rows[1]; len(rows) != 1 || !ok || row.StepTask != "a" || row.Entry != 5 || row.LastHandoff != "implement-of-the-generation-before" {
		t.Fatalf("the implementer's rows = %+v, want one, at step 1 of task a, raised to entry 5, keeping the record it last named", rows)
	}
}

// A role read and written before its first step is written on the row of that step, as the one
// row of a role was: a reviewer's row read and written back while the task stands at the
// implementer's step is the row of the reviewer's step (Engine.phaseRow, record.PhaseRowAt),
// which the reviewer's start then raises, so the role keeps one row and what was written stands
// on it.
func TestAWriteBeforeARolesFirstStepLandsOnThatStepsRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := textEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, "", record.PhaseRow{})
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
	rows := rolesRows(t, pool, engine, root.Key, claim.RoleReviewer)
	if row, ok := rows[2]; len(rows) != 1 || !ok || row.ReviewedHead != "head-read-before" || row.Entry == 0 {
		t.Fatalf("the reviewer's rows = %+v, want one, at step 2, raised, with the commit written before its step", rows)
	}
}

// The implementer's retro keeps a row of its own, at place 0 of the task, beside the row of its
// step: the retro's entry is raised on that row, above the step's, and the step's row keeps its
// report, which the engine reads where the task stands. A move back out of the retro to the
// implementer's step raises that step's row above the retro's, so the row with the highest entry,
// which every reader with no walk reads (record.PhaseRowOf), is the row where the task stands.
// Before, the retro's entry was raised on the implementer's one row, and a step's entry rose only
// above the row it raised, so the step's row would stand below the retro's after the move back.
func TestTheRetroKeepsARowOfItsOwnBesideTheImplementersStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := textEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, "", record.PhaseRow{})
	completes(t, pool, engine, claim.RoleImplementer, "implement", 1)
	completes(t, pool, engine, claim.RoleReviewer, "review", 1)
	move(t, pool, engine, root.Key, TriggerReviewApproved, "", record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})

	rows := rolesRows(t, pool, engine, root.Key, claim.RoleImplementer)
	step, retro := rows[1], rows[0]
	if len(rows) != 2 || step.StepTask != "a" || retro.StepTask != "a" {
		t.Fatalf("the implementer's rows in the retro = %+v, want two of task a: its step's at place 1 and its retro's at place 0", rows)
	}
	if step.HandoffRecord != "implement-1" || retro.Completed() || retro.Entry <= step.Entry {
		t.Fatalf("the implementer's step row = %+v and retro row = %+v, want the step's report kept and the retro raised above it with none", step, retro)
	}
	if row := roleRowOf(t, pool, engine, root.Key, claim.RoleImplementer); row.StepPlace != 0 || row.Entry != retro.Entry {
		t.Fatalf("the engine's implementer row in the retro = %+v, want the retro's", row)
	}

	move(t, pool, engine, root.Key, TriggerBackward, phase.Implementing, record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1})
	rows = rolesRows(t, pool, engine, root.Key, claim.RoleImplementer)
	if step := rows[1]; step.Entry <= rows[0].Entry || step.Completed() {
		t.Fatalf("the implementer's step row after the move back = %+v and its retro row = %+v, want the step raised above the retro with no report",
			step, rows[0])
	}
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		all, err := engine.store.Phases(ctx, tx, root.Key)
		if now := record.PhaseRowOf(all, claim.RoleImplementer); now.StepPlace != 1 {
			t.Errorf("the implementer's row now after the move back = %+v, want the row of step 1, where the task stands", now)
		}
		return err
	})
}
