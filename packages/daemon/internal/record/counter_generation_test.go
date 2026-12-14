package record

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// legacyReviewerRunsMigration is the migration that writes the ended run of a reviewer's step that
// no start recorded (20261210084214_legacy_reviewer_runs), on the run rows the step runs make.
const legacyReviewerRunsMigration = 20261210084214

// lingerAndPromotionDeletedMigration is the migration that drops issues.linger_until, which the
// legacy reviewer runs read, and carries no way back (20261214080226_linger_and_promotion_deleted):
// a rollback that re-arms the legacy reviewer runs starts below it.
const lingerAndPromotionDeletedMigration = 20261214080226

// migrateBelow applies every embedded migration below version that st has not applied yet, each
// with its version row, as the Migrate of the release a rollback starts from applies them.
func migrateBelow(t *testing.T, st *store.Store, version int) {
	t.Helper()
	ctx := context.Background()
	applied := map[int64]bool{}
	rows, err := st.Pool().Query(ctx, "select version from schema_version")
	must(t, err)
	for rows.Next() {
		var v int64
		must(t, rows.Scan(&v))
		applied[v] = true
	}
	must(t, rows.Err())
	all, err := migrations.All()
	must(t, err)
	for _, migration := range all {
		if migration.Version >= version {
			break
		}
		if applied[int64(migration.Version)] {
			continue
		}
		if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, migration.SQL); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "insert into schema_version (version) values ($1::bigint)", migration.Version)
			return err
		}); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
	}
}

// A converted started run resets on tree return until the way back removes its provenance.
// Its retained plan then follows the native rule, including after the roll forward. A no-plan
// run begun during the rollback window gets the legacy rule when the roll forward converts it.
// The release the rollback starts from is the last below lingerAndPromotionDeletedMigration,
// which carries no way back; the roll forward is the newest release's Migrate.
func TestConvertedCounterResetRuleAcrossRollback(t *testing.T) {
	ctx, records := context.Background(), NewStore()
	st := releaseBeforeTheStepRuns(t)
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
	migrateBelow(t, st, lingerAndPromotionDeletedMigration)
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

	// A rollback runs the ways back newest first: the legacy reviewer runs', which deletes its
	// version row alone, before the step runs'.
	legacyWayBack, err := migrations.WayBack(legacyReviewerRunsMigration)
	must(t, err)
	_, err = st.Pool().Exec(ctx, legacyWayBack)
	must(t, err)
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
