package record

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// legacyReviewerRunsMigration is the migration that writes the ended run of a reviewer's step that
// no start recorded (20261210084214_legacy_reviewer_runs), on the run rows the step runs make.
const legacyReviewerRunsMigration = 20261210084214

// A converted started run resets on tree return until the way back removes its provenance.
// Its retained plan then follows the native rule, including after the roll forward. A no-plan
// run begun during the rollback window gets the legacy rule when the roll forward converts it.
// The test upgrades to the newest embedded release, then rolls back every migration from
// legacyReviewerRunsMigration up, newest first.
func TestConvertedCounterResetRuleAcrossRollback(t *testing.T) {
	ctx, records := context.Background(), NewStore()
	st := releaseBeforeTheStepRuns(t)
	all, err := migrations.All()
	must(t, err)
	if len(all) == 0 {
		t.Fatal("no embedded migration")
	}
	newest := all[len(all)-1]
	wantNewestApplied := func(when string) {
		t.Helper()
		var applied bool
		must(t, st.Pool().QueryRow(ctx, `select exists (select 1 from schema_version where version = $1::bigint)`,
			newest.Version).Scan(&applied))
		if !applied {
			t.Fatalf("%s: the newest embedded migration %s has no version row", when, newest.Name)
		}
	}
	const root, converted, duringRollback = "LEGION-300", "LEGION-301", "LEGION-302"
	counts := ReturnCounts{Pass: 3, Rounds: 2, ConflictRounds: 1,
		BackwardMoves: map[string]int{"reviewing-implementing": 2}, CapTold: 2}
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
	_, err = st.Migrate(ctx)
	must(t, err)
	wantNewestApplied("after the upgrade")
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

	// A migration whose header declares no way back has nothing for the rollback to run.
	var rolledBack []int
	for _, migration := range slices.Backward(all) {
		if migration.Version < legacyReviewerRunsMigration {
			break
		}
		wayBack, err := migrations.WayBack(migration.Version)
		if errors.Is(err, migrations.ErrNoWayBack) && migration.Version != legacyReviewerRunsMigration {
			continue
		}
		if err != nil {
			t.Fatalf("the way back of %s: %v", migration.Name, err)
		}
		_, err = st.Pool().Exec(ctx, wayBack)
		if err != nil {
			t.Fatalf("run the way back of %s: %v", migration.Name, err)
		}
		rolledBack = append(rolledBack, migration.Version)
	}
	if len(rolledBack) == 0 || rolledBack[len(rolledBack)-1] != legacyReviewerRunsMigration {
		t.Fatalf("the rollback ran the ways back of %v, want it to end at %d", rolledBack, legacyReviewerRunsMigration)
	}
	var stillRecorded int
	must(t, st.Pool().QueryRow(ctx, `select count(*) from schema_version where version = any($1::bigint[])`,
		rolledBack).Scan(&stillRecorded))
	if stillRecorded != 0 {
		t.Fatalf("%d rolled-back migrations still have version rows: %v", stillRecorded, rolledBack)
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
	wantNewestApplied("after the roll forward")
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
