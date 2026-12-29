package store

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const signOffTimeVersion = 20261217084900

const signOffTimeRelease = "the release that keeps the moment of a sign-off"

const signOffInsert = `insert into step_sign_offs (issue, task, kind, place, generation, unproved)
	values ($1, 'default', 'step', 5, 1, null)`

func TestASignOffKeepsItsMomentFromTheMigrationOn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, signOffTimeVersion-1)
	exec := func(sql string, args ...any) error { _, err := store.Pool().Exec(ctx, sql, args...); return err }
	if err := exec(signOffInsert, "LEGION-1"); err != nil {
		t.Fatalf("a sign-off the release before records = %v, want it taken", err)
	}
	var before time.Time
	if err := store.Pool().QueryRow(ctx, `select clock_timestamp()`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if applied := migrateThrough(t, store, signOffTimeVersion); applied != 1 {
		t.Fatalf("migrate through the sign-off's moment applied %d migrations, want this one", applied)
	}
	var kept time.Time
	if err := store.Pool().QueryRow(ctx, `select signed_at from step_sign_offs where issue = 'LEGION-1'`).Scan(&kept); err != nil || kept.Before(before) {
		t.Fatalf("the sign-off recorded before the migration holds the moment %v, %v; want the migration's, at or after %v", kept, err, before)
	}
	if shape := columnShape(t, store, "step_sign_offs", "signed_at"); shape != "timestamp with time zone nullable=NO default=" {
		t.Fatalf("step_sign_offs.signed_at is %q, want a timestamp with time zone, not null, with no default", shape)
	}
	var pgErr *pgconn.PgError
	if err := exec(signOffInsert, "LEGION-2"); !errors.As(err, &pgErr) || pgErr.Code != "23502" || pgErr.ColumnName != "signed_at" {
		t.Fatalf("a sign-off that names no moment = %v, want it refused for its missing signed_at (23502)", err)
	}
	at := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	if err := exec(`insert into step_sign_offs (issue, task, kind, place, generation, unproved, signed_at)
		values ('LEGION-2', 'default', 'step', 5, 1, null, $1)`, at); err != nil {
		t.Fatalf("the control, the same sign-off naming its moment = %v, want it taken", err)
	}
	if got := rowsAsText(t, store, `select issue || ' ' || to_char(signed_at at time zone 'UTC', 'YYYY-MM-DD HH24:MI') from step_sign_offs
		where issue = 'LEGION-2'`); !reflect.DeepEqual(got, []string{"LEGION-2 2026-12-15 09:00"}) {
		t.Fatalf("the sign-off written with its moment reads %q, want it at that moment", got)
	}
}

func TestTheSignOffMomentWayBackRestoresTheReleaseBeforeAndRunsTwice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	shape := schemaShape(t, store)
	for pass := 1; pass <= 2; pass++ {
		execAll(t, store, wayBackOf(t, signOffTimeVersion, signOffTimeRelease))
		if got := columnShape(t, store, "step_sign_offs", "signed_at"); got != "" {
			t.Fatalf("step_sign_offs.signed_at after way back run %d is %q, want no such column", pass, got)
		}
		if got := timesRecorded(t, store, signOffTimeVersion); got != 0 {
			t.Fatalf("the version rows of the migration after way back run %d = %d, want none", pass, got)
		}
	}
	if _, err := store.Pool().Exec(ctx, signOffInsert, "LEGION-1"); err != nil {
		t.Fatalf("the release before's sign-off after the way back = %v, want it taken", err)
	}
	if applied, err := store.Migrate(ctx); err != nil || applied != 1 {
		t.Fatalf("the roll forward applied %d migrations, %v; want this one, over the sign-off the release before wrote", applied, err)
	}
	if got := schemaShape(t, store); !reflect.DeepEqual(got, shape) {
		extra, missing := shapeDiff(got, shape)
		t.Fatalf("the schema after the roll forward differs: extra %q; missing %q", extra, missing)
	}
	if got := rowsAsText(t, store, `select issue || ' ' || (signed_at is not null)::text from step_sign_offs`); !reflect.DeepEqual(got, []string{"LEGION-1 true"}) {
		t.Fatalf("the release before's sign-off after the roll forward reads %q, want it with a moment", got)
	}

	execAll(t, store, taskRetrosWayBack(t))
	execAll(t, store, wayBackOf(t, signOffTimeVersion, signOffTimeRelease), wayBackOf(t, generationBoundsVersion, generationBoundsRelease),
		wayBackOf(t, legacyReviewerRunsVersion, legacyReviewerRunsRelease), wayBackOf(t, stepRunsVersion, stepRunsRelease),
		wayBackOf(t, signOffTimeVersion, signOffTimeRelease))
	if got := rowsAsText(t, store, `select (to_regclass('step_sign_offs') is null)::text`); !reflect.DeepEqual(got, []string{"true"}) {
		t.Fatalf("step_sign_offs after the step runs' way back: dropped = %q, want true", got)
	}
}
