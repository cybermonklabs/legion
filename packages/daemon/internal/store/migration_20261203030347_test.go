package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// outboxKindsRelease names the release whose way back the migration's header carries, as a failure
// to read that block names it.
const outboxKindsRelease = "the release that keeps the outbox's kinds in a table"

// outboxKindKey is the foreign key from outbox.kind to outbox_kinds that 20261203030347 adds in
// place of outbox_kind_check.
const outboxKindKey = "outbox_kind_fkey"

// refusedForItsKind says whether err is the outbox's refusal of a row whose kind outbox_kinds does
// not hold: the foreign key's, SQLSTATE 23503 (outboxKindKey). A database migrated through the
// whole set refuses such a row so, where one below migrations.OutboxKinds refused it by the check
// (23514 on outbox_kind_check).
func refusedForItsKind(err error) bool {
	return refusedBy(err, "23503", outboxKindKey)
}

// runTheOutboxKindsWayBack runs the way back of the outbox kinds' release on conn, as a rollback to
// a release below a migration that writes outbox_kind_check runs it first: migrations.OutboxKinds
// stands above each of them, and the ways back of a rollback run newest first, so the way back of
// the task copies (runTheTaskCopiesWayBack) runs after this one, over the check this one writes
// again from the table's rows.
func runTheOutboxKindsWayBack(t *testing.T, conn *wayBackConn) {
	t.Helper()
	if _, err := conn.run(t, wayBackOf(t, migrations.OutboxKinds, outboxKindsRelease), ""); err != nil {
		t.Fatalf("run the way back of %s, which runs before the way back of every migration below it: %v", outboxKindsRelease, err)
	}
}

// withoutTheKindCheck is shape without its line of outbox_kind_check, whose list the way back
// writes from the table's rows, in the order of their names, so it differs from the list it
// replaced in its order and in each kind a later migration inserted; the test reads the check's
// kinds itself (admittedOutboxKinds).
func withoutTheKindCheck(shape []string) []string {
	return slices.DeleteFunc(slices.Clone(shape), func(line string) bool {
		return strings.HasPrefix(line, "constraint ") && strings.Contains(line, ".outbox_kind_check ")
	})
}

// 20261203030347 puts the outbox's kinds in the table outbox_kinds and holds outbox.kind to it by a
// foreign key, in place of the check outbox_kind_check. The database is one the release before
// wrote, migrated through every version below this one, with a pending row of each kind its check
// admits, each read off the check (admittedOutboxKinds) and each on an issue of its own with a
// payload, an attempt count, a due time and an error of its own. Migrated through this one and no
// later migration, it keeps every row whole, the table holds exactly the kinds the check named,
// forty-one, and the check is gone. After every embedded migration (Migrate) the table holds each
// of the forty-one beside any kind a later migration inserted, the foreign key refuses a row of a
// kind the table does not hold (23503), and a row inserted into the table, as a later migration
// that adds a kind inserts one, admits its kind.
//
// The negative controls are the migration with a kind cut from its rows, which fails the upgrade
// on the pending row of that kind, the migration without the foreign key, where the row of no
// kind is taken, and the migration that keeps the check, which refuses the kind the inserted row
// adds.
func TestMigrationOutboxKindsKeepsEveryRowAndAdmitsTheKindsOfTheTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, migrations.OutboxKinds-1)
	named := admittedOutboxKinds(t, store)
	if len(named) != 41 {
		t.Fatalf("the check below the migration names %d kinds, want the 41 of 20261202072600: %v", len(named), named)
	}
	for i, kind := range named {
		if _, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, jsonb_build_object('pending', $1::text), $3, now() + make_interval(mins => $3), $4)`,
			kind, fmt.Sprintf("LEGION-%d", 300+i), i, fmt.Sprintf("attempt %d failed", i)); err != nil {
			t.Fatalf("queue a pending %s row under the release before: %v", kind, err)
		}
	}
	const pendingRows = `select row(id, kind, issue, payload, attempts, next_at, last_error)::text from outbox order by id`
	before := rowsAsText(t, store, pendingRows)

	migrateThrough(t, store, migrations.OutboxKinds)
	if got := rowsAsText(t, store, pendingRows); !slices.Equal(got, before) {
		t.Fatalf("the pending rows after the migration = %v, want the release before's rows whole: %v", got, before)
	}
	held := rowsAsText(t, store, `select kind from outbox_kinds`)
	slices.Sort(held)
	if want := slices.Sorted(slices.Values(named)); !slices.Equal(held, want) {
		t.Fatalf("outbox_kinds after the migration holds %v, want the kinds the check named: %v", held, want)
	}
	const check = `select count(*)::text from pg_constraint where conrelid = 'outbox'::regclass and conname = 'outbox_kind_check'`
	if got := rowsAsText(t, store, check); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("outbox_kind_check after the migration = %v constraints, want none: the foreign key stands in its place", got)
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through every embedded migration: %v", err)
	}
	held = rowsAsText(t, store, `select kind from outbox_kinds`)
	for _, kind := range named {
		if !slices.Contains(held, kind) {
			t.Fatalf("outbox_kinds after every embedded migration lacks %s, want each kind the check named among its rows: %v", kind, held)
		}
	}
	if err := queueRowOfKind(store, "nope"); !refusedForItsKind(err) {
		t.Fatalf("queueing a row of a kind that is none = %v, want the foreign key to refuse it (23503)", err)
	}
	const later = "a_later_releases_kind"
	if err := queueRowOfKind(store, later); !refusedForItsKind(err) {
		t.Fatalf("queueing a %s row before the table holds it = %v, want the foreign key to refuse it (23503)", later, err)
	}
	if _, err := store.Pool().Exec(ctx, `insert into outbox_kinds (kind) values ($1) on conflict do nothing`, later); err != nil {
		t.Fatalf("insert the kind %s, as a later migration that adds a kind does: %v", later, err)
	}
	if err := queueRowOfKind(store, later); err != nil {
		t.Fatalf("queue a %s row once the table holds its kind: %v", later, err)
	}
}

// The way back of 20261203030347, the last paragraph of its header (migrations.WayBack), writes
// outbox_kind_check again from the rows of outbox_kinds, so the check admits exactly the kinds the
// table holds, one a later migration inserted among them, and it drops the foreign key, the table
// and the version row. The database is built with every migration below this one, whose shape is
// the store the release before migrated (schemaShape), and then migrated through this one, whose
// shape is the store this migration leaves. Its table then takes a kind a later migration inserts,
// and the outbox a pending row of that kind and one of issue_branch: the check, which validates
// every row of the outbox as it is added, keeps both. The store after the way back is the store the
// release before migrated, but for the check's list, which names the table's kinds in the order of
// their names, the later kind among them. The roll forward applies the file again: the version is
// recorded, and the store is the one this migration left. No step migrates the database above this
// version, so no later migration reaches a shape the test compares.
//
// The negative controls are a way back that writes the task copies' list in place of the table's
// rows, which the pending row of the later kind fails, one that keeps the table, and one that keeps
// the version row, which the roll forward would not apply again.
func TestTheOutboxKindsWayBackWritesTheCheckFromTheTableAndTheMigrationAppliesAgain(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, migrations.OutboxKinds-1)
	released := withoutTheKindCheck(schemaShape(t, store))
	migrateThrough(t, store, migrations.OutboxKinds)
	fresh := schemaShape(t, store)
	const later = "a_later_releases_kind"
	execAll(t, store,
		`insert into outbox_kinds (kind) values ('`+later+`') on conflict do nothing`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('issue_branch', 'LEGION-208', '{"generation": 1}', 0, now(), '')`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('`+later+`', 'LEGION-208', '{}', 0, now(), '')`,
	)
	held := rowsAsText(t, store, `select kind from outbox_kinds`)
	slices.Sort(held)
	if len(held) < 42 || !slices.Contains(held, later) {
		t.Fatalf("outbox_kinds before the way back holds %v, want the migration's 41 kinds and %s", held, later)
	}

	execAll(t, store, wayBackOf(t, migrations.OutboxKinds, outboxKindsRelease))
	admitted := admittedOutboxKinds(t, store)
	slices.Sort(admitted)
	if !slices.Equal(admitted, held) {
		t.Fatalf("the check after the way back admits %v, want exactly the kinds the table held: %v", admitted, held)
	}
	const key = `select count(*)::text from pg_constraint where conrelid = 'outbox'::regclass and conname = $1`
	for _, gone := range []struct {
		what   string
		stands bool
	}{
		{what: "the table outbox_kinds", stands: tableExists(t, store, "outbox_kinds")},
		{what: "the foreign key " + outboxKindKey, stands: !slices.Equal(rowsAsText(t, store, key, outboxKindKey), []string{"0"})},
		{what: "the version row", stands: timesRecorded(t, store, migrations.OutboxKinds) != 0},
	} {
		if gone.stands {
			t.Fatalf("%s stands after the way back, want it gone", gone.what)
		}
	}
	const queued = `select kind || ' ' || issue from outbox order by id`
	if got, want := rowsAsText(t, store, queued), []string{"issue_branch LEGION-208", later + " LEGION-208"}; !slices.Equal(got, want) {
		t.Fatalf("the queued rows after the way back = %v, want %v: the way back deletes no row", got, want)
	}
	if err := queueRowOfKind(store, "nope"); !refusedBy(err, "23514", "outbox_kind_check") {
		t.Fatalf("queueing a row of a kind that is none after the way back = %v, want the check to refuse it (23514), as the release before's does", err)
	}
	if got := withoutTheKindCheck(schemaShape(t, store)); !slices.Equal(got, released) {
		extra, missing := shapeDiff(got, released)
		t.Fatalf("the store after the way back is not the store the release before migrated:\nit holds besides: %q\nit lacks: %q", extra, missing)
	}

	// The roll forward inserts this file's forty-one kinds alone, and a pending row of any other kind
	// would fail it. The delete stands in for the way back of the later migration that inserted the
	// kind, which deletes the queued rows of that kind first and in a real rollback runs before this
	// one.
	execAll(t, store, `delete from outbox where kind = '`+later+`'`)
	migrateThrough(t, store, migrations.OutboxKinds)
	if got := timesRecorded(t, store, migrations.OutboxKinds); got != 1 {
		t.Fatalf("the version rows after the roll forward = %d, want it recorded again", got)
	}
	if got := schemaShape(t, store); !slices.Equal(got, fresh) {
		extra, missing := shapeDiff(got, fresh)
		t.Fatalf("the store after the roll forward is not the store the migration left:\nit holds besides: %q\nit lacks: %q", extra, missing)
	}
	if got, want := rowsAsText(t, store, queued), []string{"issue_branch LEGION-208"}; !slices.Equal(got, want) {
		t.Fatalf("the queued rows after the roll forward = %v, want %v", got, want)
	}
	if err := queueRowOfKind(store, "nope"); !refusedForItsKind(err) {
		t.Fatalf("queueing a row of a kind that is none after the roll forward = %v, want the foreign key to refuse it (23503)", err)
	}
}

// TestTheOutboxKindsReapplyPreservesInstalledForceStartKind proves that reapplying
// 20261203030347_outbox_kinds after a rollback preserves force_start_publish whenever
// 20261208121431_force_start_decisions remains installed (with its table, immutable decisions and
// schema_version row intact), both when a force_start_publish outbox row is queued and when none
// is queued (even after a deeper rollback rewrote outbox_kind_check without it).
func TestTheOutboxKindsReapplyPreservesInstalledForceStartKind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		queued         bool
		deeperRollback bool
	}{
		{name: "queued force_start_publish row survives rollback and roll forward", queued: true},
		{name: "empty force_start_publish queue still restores kind after outbox_kinds rollback"},
		{name: "empty queue after deeper task_copies rollback still restores kind", deeperRollback: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := migratedStore(t)
			const decisionID = "11111111-1111-1111-1111-111111111111"
			execAll(t, st, `insert into force_start_decisions (request_id, project, issue, decision) values (
				'`+decisionID+`', 'LEGION', 'LEGION-208',
				'{"action":"force-start","request":{"request_id":"`+decisionID+`","project":"LEGION","issue":"LEGION-208"},"result":{"request_id":"`+decisionID+`","issue":"LEGION-208","state":"started"}}'::jsonb
			)`)
			execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
				run_permit_generation, run_permit_granted_at, run_permit_source, run_permit_owner, run_permit_session)
				values ('LEGION-208', 'LEGION-208', 'LEGION', 'forced', 'admitted', 1, 'in_progress', 'A', 1,
					1, '2026-12-08 12:00:00+00', 'force', 'owner@example.test', '')`)
			if tc.queued {
				if err := queueRowOfKind(st, string(record.OutboxKindForceStartPublish)); err != nil {
					t.Fatalf("queue force_start_publish before rollback: %v", err)
				}
			}
			// Roll back every migration above outbox_kinds that drops its own kind/version row,
			// then outbox_kinds itself, leaving 20261208121431_force_start_decisions untouched.
			for _, version := range []int{20261204085751, 20261203151000, migrations.OutboxKinds} {
				execAll(t, st, wayBackOf(t, version, fmt.Sprintf("version %d", version)))
			}
			if tc.deeperRollback {
				for _, version := range []int{20261203030000, 20261202160500, 20261202072700, migrations.TaskCopies} {
					execAll(t, st, wayBackOf(t, version, fmt.Sprintf("version %d", version)))
				}
			}
			if got := timesRecorded(t, st, 20261208121431); got != 1 {
				t.Fatalf("20261208121431 version rows after rollback = %d, want 1 (untouched)", got)
			}
			if _, err := st.Migrate(ctx); err != nil {
				t.Fatalf("roll forward after rollback: %v", err)
			}
			if got := rowsAsText(t, st, `select request_id::text from force_start_decisions`); !slices.Equal(got, []string{decisionID}) {
				t.Fatalf("force_start_decisions after roll forward = %v, want immutable row %s kept", got, decisionID)
			}
			if _, err := st.Pool().Exec(ctx, `delete from force_start_decisions where request_id = $1`, decisionID); err == nil || !strings.Contains(err.Error(), "immutable") {
				t.Fatalf("delete from force_start_decisions = %v, want immutability trigger refusal", err)
			}
			if got := rowsAsText(t, st, `select run_permit_generation || ':' || run_permit_source || ':' || run_permit_owner from issues where key = 'LEGION-208'`); !slices.Equal(got, []string{"1:force:owner@example.test"}) {
				t.Fatalf("force run permit after roll forward = %v, want unchanged 1:force:owner@example.test", got)
			}
			if got := timesRecorded(t, st, 20261208121431); got != 1 {
				t.Fatalf("20261208121431 version rows after roll forward = %d, want 1", got)
			}
			if got := rowsAsText(t, st, `select kind from outbox_kinds where kind = 'force_start_publish'`); !slices.Equal(got, []string{"force_start_publish"}) {
				t.Fatalf("outbox_kinds force_start_publish after roll forward = %v, want present", got)
			}
			if err := queueRowOfKind(st, string(record.OutboxKindForceStartPublish)); err != nil {
				t.Fatalf("queue force_start_publish after roll forward: %v", err)
			}
		})
	}
}
