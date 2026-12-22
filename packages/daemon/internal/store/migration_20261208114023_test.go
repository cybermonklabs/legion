package store

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// resultFloorVersion is the version of the migration this file tests, so the test can migrate
// through everything but it whatever lands beside it.
const resultFloorVersion = 20261208114023

// resultFloorRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const resultFloorRelease = "the release that fences a closing report's earlier results by its Dispatch prefix"

// 20261208114023 adds production_checks.result_floor at its default, 0 (unknown), on every check
// the table holds, and the release before's upsert, which names none of it, still lands at 0 on a
// check it inserts and leaves a floor this release wrote as it stands. The release before holds
// every other migration, a later stamp among them, since stamps do not give release order: this
// release's record store reads each of them. The record store reads the floor into its own field,
// apart from relook_seq and generation, each held at a value of its own so a swap of two reads back
// wrong. A negative floor is refused. Its way back, the last paragraph of the migration's header
// (migrations.WayBack), drops the column and deletes the migration's version row, so the release
// before's upsert still lands and the roll-forward adds the column again at 0 on every check.
func TestTheResultFloorComesAtZeroAndItsWayBackLetsItComeAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, migration := range all {
		if migration.Version == resultFloorVersion {
			continue
		}
		if _, err := st.apply(ctx, migration); err != nil {
			t.Fatalf("apply %s without the result-floor migration: %v", migration.Name, err)
		}
	}
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	for _, key := range []string{"LEGION-208", "LEGION-209"} {
		exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ($1, 'LEGION-208', 'LEGION', 'done', 'done', 1, 'done', 'A', 1)`, key)
	}
	opened := time.Date(2026, 12, 8, 6, 0, 0, 0, time.UTC)
	// The release before's upsert names these columns and no other (record's PutProductionCheck).
	const releaseBeforesUpsert = `insert into production_checks (issue, project, tree, repo, pr_number, merge_sha, opened_at, bound_at,
		role, looks, look_open, last_wake_kind, last_wake_detail, last, relook_seq, generation, task)
		values ($1, 'LEGION', 'LEGION-208', 'acme/widgets', 42, 'merge', $2::timestamptz, $2::timestamptz + interval '14 days',
		'tester', 1, false, 'merge', 'merge', false, $3, $4, '')
		on conflict (issue, opened_at) do update set relook_seq = excluded.relook_seq, generation = excluded.generation`
	upsert := func(issue string, relook, generation int64) {
		t.Helper()
		exec(releaseBeforesUpsert, issue, opened, relook, generation)
	}
	upsert("LEGION-208", 3, 5)
	const column = `select count(*)::text from information_schema.columns where table_name = 'production_checks' and column_name = 'result_floor'`
	if got := rowsAsText(t, st, column); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the column before the migration = %v, want none", got)
	}

	migrateThrough(t, st, resultFloorVersion)
	const floors = `select row(issue, relook_seq, generation, result_floor)::text from production_checks order by issue`
	if got, want := rowsAsText(t, st, floors), []string{"(LEGION-208,3,5,0)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the checks after the migration (issue, relook_seq, generation, result_floor) = %v, want %v: the check it found at 0, unknown", got, want)
	}
	exec(`update production_checks set result_floor = 17 where issue = 'LEGION-208'`)
	upsert("LEGION-208", 4, 6)
	upsert("LEGION-209", 2, 1)
	if got, want := rowsAsText(t, st, floors), []string{"(LEGION-208,4,6,17)", "(LEGION-209,2,1,0)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the checks after the release before's upserts = %v, want %v: the floor it left alone, and its new check at 0", got, want)
	}
	if _, err := st.Pool().Exec(ctx, `update production_checks set result_floor = -1 where issue = 'LEGION-209'`); err == nil {
		t.Fatal("a negative result floor was stored, want the column's check to refuse it")
	}
	// This release's record store reads each of the three into its own field.
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		check, err := record.NewStore().ProductionCheckAt(ctx, tx, "LEGION-208", opened)
		if err != nil {
			return err
		}
		if check == nil || check.RelookSeq != 4 || check.Generation != 6 || check.ResultFloor != 17 {
			t.Errorf("the check read through the record store = %+v, want relook 4, generation 6 and floor 17", check)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	exec(wayBackOf(t, resultFloorVersion, resultFloorRelease))
	const version = `select count(*)::text from schema_version where version = 20261208114023`
	if got := append(rowsAsText(t, st, column), rowsAsText(t, st, version)...); !reflect.DeepEqual(got, []string{"0", "0"}) {
		t.Fatalf("after the way back the column and the version row = %v, want neither", got)
	}
	upsert("LEGION-209", 5, 2)
	if _, err := st.Pool().Exec(ctx, "select result_floor from production_checks"); err == nil || !strings.Contains(err.Error(), "42703") {
		t.Fatalf("read result_floor after the way back = %v, want an undefined column", err)
	}
	migrateThrough(t, st, resultFloorVersion)
	if got, want := rowsAsText(t, st, floors), []string{"(LEGION-208,4,6,0)", "(LEGION-209,5,2,0)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the checks after the roll-forward = %v, want %v: the column again, at 0 on every check", got, want)
	}
}
