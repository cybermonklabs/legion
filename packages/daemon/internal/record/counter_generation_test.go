package record

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// legacyReviewerRunsMigration is the migration that writes the ended run of a reviewer's step that
// no start recorded (20261210084214_legacy_reviewer_runs), on the run rows the step runs make.
const legacyReviewerRunsMigration = 20261210084214

// signOffTimeMigration is the version of the migration that keeps the moment of each sign-off on
// step_sign_offs (20261217084900_step_sign_off_time), a table the step runs make.
const signOffTimeMigration = 20261217084900

// noRoundCountMigration is the version of the migration that drops the counts of review rounds
// (20261217084908_no_round_count), the newest of the five this test rolls back.
const noRoundCountMigration = 20261217084908

// generationBoundsMigration is the migration that bounds the generation of a run and of a plan
// (20261215102522_plan_run_generation_bounds); it replaces the check the step runs write on
// step_starts.generation, so a rollback runs its way back before theirs.
const generationBoundsMigration = 20261215102522

// childrenHoldsMigration is the migration that drops the columns of an issue's wait on its open
// children (20261219223719_children_holds), which the step runs read, so a rollback runs its way
// back before theirs.
const childrenHoldsMigration = 20261219223719

// noLingerMigration is the migration that drops issues.linger_until (20261219224228_no_linger),
// which the legacy reviewer runs read, so a rollback runs its way back before theirs.
const noLingerMigration = 20261219224228

// A converted started run resets on tree return until the way back removes its provenance.
// Its retained plan then follows the native rule, including after the roll forward. A no-plan
// run begun during the rollback window gets the legacy rule when the roll forward converts it.
func TestConvertedCounterResetRuleAcrossRollback(t *testing.T) {
	ctx, records := context.Background(), NewStore()
	st := releaseBeforeTheStepRuns(t)
	const root, converted, duringRollback = "LEGION-300", "LEGION-301", "LEGION-302"
	counts := ReturnCounts{Pass: 3, BackwardMoves: map[string]int{"reviewing-implementing": 2}}
	inTx(t, st, func(tx pgx.Tx) {
		_, err := tx.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			($1, $1, 'LEGION', 'root', 'admitted', 2, 'todo', 'A', 1),
			($2, $1, 'LEGION', 'started before plans', 'reviewing', 1, 'needs_review', 'B', 1)`, root, converted)
		must(t, err)
		_, err = tx.Exec(ctx, `insert into phases (issue, role, claim, handoff_commit, rounds, verdict, pass,
			conflict_rounds, backward_moves, cap_told, entry_moved_back)
			values ($1, 'implementer', '', '', 2, '', 3, 1, '{"reviewing-implementing": 2}', 2, false)`, converted)
		must(t, err)
	})
	_, err := st.Migrate(ctx)
	must(t, err)
	inTx(t, st, func(tx pgx.Tx) {
		got, err := records.ReturnCounts(ctx, tx, converted, 1, "default")
		if err != nil || !reflect.DeepEqual(got, counts) {
			t.Fatalf("the converted counts = %+v, %v, want %+v", got, err, counts)
		}
		_, err = records.ClearTreeGeneration(ctx, tx, root, 1, forgetNothing)
		must(t, err)
		got, err = records.ReturnCounts(ctx, tx, converted, 1, "default")
		if err != nil || !reflect.DeepEqual(got, ReturnCounts{Pass: counts.Pass}) {
			t.Fatalf("the converted counts after tree return = %+v, %v, want only pass %d", got, err, counts.Pass)
		}
		must(t, records.PutReturnCounts(ctx, tx, converted, 1, "default", counts))
	})

	// A rollback runs the ways back newest first: the linger removal's, which adds back the
	// linger deadline the legacy reviewer runs read, the children holds', which adds back the
	// columns of a wait on open children the step runs read, the round counts', the sign-off
	// moment's, which drops its column of the step runs' step_sign_offs, the generation bounds',
	// which puts back the step runs' check on step_starts, and the legacy reviewer runs', which
	// deletes its version row alone, before the step runs'.
	for _, version := range []int{noLingerMigration, childrenHoldsMigration, noRoundCountMigration, signOffTimeMigration, generationBoundsMigration, legacyReviewerRunsMigration} {
		block, err := migrations.WayBack(version)
		must(t, err)
		_, err = st.Pool().Exec(ctx, block)
		must(t, err)
	}
	wayBack, err := migrations.WayBack(stepRunsMigration)
	must(t, err)
	_, err = st.Pool().Exec(ctx, wayBack)
	must(t, err)
	_, err = st.Pool().Exec(ctx, wayBack)
	must(t, err)
	inTx(t, st, func(tx pgx.Tx) {
		_, err := tx.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ($1, $2, 'LEGION', 'started during rollback', 'reviewing', 1, 'needs_review', 'C', 1)`, duringRollback, root)
		must(t, err)
		_, err = tx.Exec(ctx, `insert into phases (issue, role, claim, handoff_commit, rounds, verdict, pass,
			conflict_rounds, backward_moves, cap_told, entry_moved_back)
			values ($1, 'implementer', '', '', 2, '', 3, 1, '{"reviewing-implementing": 2}', 2, false)`, duringRollback)
		must(t, err)
	})
	_, err = st.Migrate(ctx)
	must(t, err)
	inTx(t, st, func(tx pgx.Tx) {
		for _, key := range []string{converted, duringRollback} {
			got, err := records.ReturnCounts(ctx, tx, key, 1, "default")
			if err != nil || !reflect.DeepEqual(got, counts) {
				t.Fatalf("%s's counts after roll forward = %+v, %v, want %+v", key, got, err, counts)
			}
		}
		_, err := records.ClearTreeGeneration(ctx, tx, root, 1, forgetNothing)
		must(t, err)
		for _, key := range []string{converted, duringRollback} {
			want := counts
			if key == duringRollback {
				want = ReturnCounts{Pass: counts.Pass}
			}
			got, err := records.ReturnCounts(ctx, tx, key, 1, "default")
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("%s's counts after the rolled-forward tree return = %+v, %v, want %+v", key, got, err, want)
			}
		}
	})
}
