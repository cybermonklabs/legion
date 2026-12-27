package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const removedTaskRowsFencesVersion = 20261227115931

var removedTaskArchives = []string{"daemon_task_writes_removed", "task_branch_rows_removed"}

const removedTaskTriggerDefinitions = `select c.relname || ':' || t.tgname || ':' || pg_get_triggerdef(t.oid)
	from pg_trigger t join pg_class c on c.oid = t.tgrelid
	where not t.tgisinternal and c.relnamespace = current_schema()::regnamespace
	and c.relname in ('daemon_task_writes_removed', 'task_branch_rows_removed') order by c.relname, t.tgname`

const otherTaskTriggerDefinitions = `select c.relname || ':' || t.tgname || ':' || pg_get_triggerdef(t.oid)
	from pg_trigger t join pg_class c on c.oid = t.tgrelid
	where not t.tgisinternal and c.relnamespace = current_schema()::regnamespace
	and c.relname not in ('daemon_task_writes_removed', 'task_branch_rows_removed') order by c.relname, t.tgname`

func assertRemovedTaskRows(t *testing.T, st *Store, query string, want []string) {
	t.Helper()
	if got := rowsAsText(t, st, query); !slices.Equal(got, want) {
		t.Fatalf("%s = %q; want %q", query, got, want)
	}
}

func removedTaskWholeRows(table string) string {
	return `select to_jsonb(o)::text from ` + pgx.Identifier{table}.Sanitize() + ` o order by id`
}

func assertRemovedTaskFences(t *testing.T, st *Store, tables ...string) []string {
	t.Helper()
	var want []string
	for _, table := range tables {
		want = append(want,
			table+"|"+table+"_tree_fence|29|legion_tree_fence|1|6578636c757369766500|O",
			table+"|"+table+"_truncate_fence|34|legion_tree_fence|0||O")
	}
	slices.Sort(want)
	assertRemovedTaskRows(t, st, `select concat_ws('|', c.relname, t.tgname, t.tgtype::int,
		p.proname, t.tgnargs, encode(t.tgargs, 'hex'), t.tgenabled)
		from pg_trigger t join pg_class c on c.oid = t.tgrelid join pg_proc p on p.oid = t.tgfoid
		where not t.tgisinternal and c.relnamespace = current_schema()::regnamespace
		and c.relname in ('daemon_task_writes_removed', 'task_branch_rows_removed') order by c.relname, t.tgname`, want)
	definitions := rowsAsText(t, st, removedTaskTriggerDefinitions)
	if len(definitions) != 2*len(tables) {
		t.Fatalf("archive trigger definitions = %q; want exactly %d", definitions, 2*len(tables))
	}
	return definitions
}

func migrateRemovedTaskFences(t *testing.T, st *Store, want int) {
	t.Helper()
	if applied, err := st.Migrate(t.Context()); err != nil || applied != want {
		t.Fatalf("Store.Migrate applied %d, error %v; want %d and no error", applied, err, want)
	}
}

func migrateWithoutRemovedTaskFences(t *testing.T, st *Store) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(all, func(migration migrations.Migration) bool {
		return migration.Version == removedTaskRowsFencesVersion
	}) {
		t.Fatalf("no embedded migration has version %d", removedTaskRowsFencesVersion)
	}
	before := slices.DeleteFunc(all, func(migration migrations.Migration) bool {
		return migration.Version == removedTaskRowsFencesVersion
	})
	if _, err := st.migrate(t.Context(), before); err != nil {
		t.Fatalf("migrate without the removed-task-row fences: %v", err)
	}
}

func removedTaskArchiveFixture(t *testing.T) (*Store, map[string][]string) {
	t.Helper()
	st := emptyStore(t)
	migrateThrough(t, st, daemonTaskWritesRemovedVersion-1)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('TEST-8401', 'TEST-8401', 'TEST', 'Archive fence root', 'implementing', 1, 'in_progress', 'A', 17),
			('TEST-8402', 'TEST-8401', 'TEST', 'Archive fence child', 'implementing', 1, 'in_progress', 'B', 19)`,
		`insert into tree_lifecycles (project, tree, epoch, authority)
			values ('test', 'TEST-8401', 1, 'workflow')`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('TEST-8402', 1, 1, 'owner', 'archive-plan', 'architect', '2026-12-24T01:02:03.123456Z')`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state)
			values ('TEST-8402', 1, 'work', 1, 'Keep the saved heads.', 'waiting')`,
		`insert into plan_steps (issue, generation, task, position, role, type)
			values ('TEST-8402', 1, 'work', 1, 'reviewer', 'review')`,
		`insert into project_pauses (id, project, began_at, by_kind, reason)
			values (84001, 'TEST', '2026-12-24T01:02:04.123456Z', 'operator', 'Archive rollback fixture')`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, created_at,
			lease_token, lease_until, write_mark, held_by_pause, state_seq, state_at, state_tx, awaits_pod_since, first_publish)
			values
			(840101, 'issue_branch', 'TEST-8402',
			 '{"generation":1,"heads":{"base":"0123456789abcdef0123456789abcdef01234567"},"saved":"branch α"}',
			 3, '2026-12-24T02:03:04.123456Z', 'issue retry', '2026-12-24T01:02:05.123456Z',
			 'issue-lease', '2026-12-24T02:04:05.123456Z', 991001, 84001, 71001, '2026-12-24T01:02:06.123456Z', 81001,
			 '2026-12-24T01:02:07.123456Z', '{"payload_summary":"issue","payload":{"saved":true},"dedupe_key":"issue-key"}'),
			(840102, 'task_branch', 'TEST-8402',
			 '{"generation":1,"task":"work","attempt":7,"heads":{"input":"89abcdef0123456789abcdef0123456789abcdef"},"saved":"task β"}',
			 5, '2026-12-24T03:04:05.234567Z', 'task retry', '2026-12-24T01:02:08.234567Z',
			 'task-lease', '2026-12-24T03:05:06.234567Z', 991002, 84001, 71002, '2026-12-24T01:02:09.234567Z', 81002,
			 '2026-12-24T01:02:10.234567Z', '{"payload_summary":"task","payload":{"saved":true},"dedupe_key":"task-key"}')`)
	want := map[string][]string{
		"daemon_task_writes_removed": rowsAsText(t, st, `select to_jsonb(o)::text from outbox o where id = 840101`),
		"task_branch_rows_removed":   rowsAsText(t, st, `select to_jsonb(o)::text from outbox o where id = 840102`),
	}
	for _, table := range removedTaskArchives {
		if len(want[table]) != 1 {
			t.Fatalf("%s's original whole row = %q; want one", table, want[table])
		}
	}
	migrateWithoutRemovedTaskFences(t, st)
	assertRemovedTaskFences(t, st)
	for _, table := range removedTaskArchives {
		assertRemovedTaskRows(t, st, removedTaskWholeRows(table), want[table])
	}
	assertRemovedTaskRows(t, st, `select count(*)::text from outbox where id in (840101, 840102)`, []string{"0"})
	assertRemovedTaskRows(t, st, `select count(*)::text from information_schema.columns
		where table_schema = current_schema() and table_name = 'outbox' and column_name = 'write_mark'`, []string{"0"})
	migrateRemovedTaskFences(t, st, 1)
	migrateRemovedTaskFences(t, st, 0)
	for _, table := range removedTaskArchives {
		assertRemovedTaskRows(t, st, removedTaskWholeRows(table), want[table])
	}
	return st, want
}

func removedTaskArchiveWrite(t *testing.T, st *Store, table, operation, drop string, scope treelock.Scope, fence string) error {
	t.Helper()
	ctx := t.Context()
	tx, err := st.Pool().BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin %s %s: %v", table, operation, err)
	}
	defer func() {
		if err := tx.Rollback(context.Background()); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("roll back %s %s: %v", table, operation, err)
		}
	}()
	identifier := pgx.Identifier{table}.Sanitize()
	var before int
	if err := tx.QueryRow(ctx, `select count(*) from `+identifier).Scan(&before); err != nil || before != 1 {
		t.Fatalf("%s before %s holds %d rows, error %v; want one actual row", table, operation, before, err)
	}
	var originalError string
	if err := tx.QueryRow(ctx, `select last_error from `+identifier).Scan(&originalError); err != nil {
		t.Fatal(err)
	}
	if drop != "" {
		if _, err := tx.Exec(ctx, `drop trigger `+pgx.Identifier{table + drop}.Sanitize()+` on `+identifier); err != nil {
			t.Fatalf("drop %s%s: %v", table, drop, err)
		}
	}
	scoped := treelock.WithHeld(ctx, testProject, pgx.ReadCommitted)
	defer treelock.HeldOf(scoped).End()
	treelock.HeldOf(scoped).MarkRunner()
	if err := treelock.Take(scoped, tx, scope); err != nil {
		t.Fatalf("take %v for %s %s: %v", scope, table, operation, err)
	}
	var held string
	if err := tx.QueryRow(ctx, `select coalesce(current_setting('legion.fence', true), '')`).Scan(&held); err != nil || held != fence {
		t.Fatalf("%s %s has fence %q, error %v; want %q", table, operation, held, err, fence)
	}
	var sql string
	switch operation {
	case "INSERT":
		sql = `insert into ` + identifier + ` select * from ` + identifier
	case "UPDATE":
		sql = `update ` + identifier + ` set last_error = last_error || '/changed'`
	case "DELETE":
		sql = `delete from ` + identifier
	case "TRUNCATE":
		sql = `truncate ` + identifier
	default:
		t.Fatalf("unknown archive operation %q", operation)
	}
	tag, err := tx.Exec(ctx, sql)
	if err != nil {
		return err
	}
	if operation != "TRUNCATE" && tag.RowsAffected() != 1 {
		t.Fatalf("%s %s affected %d rows; want one", table, operation, tag.RowsAffected())
	}
	wantCount := 0
	if operation == "INSERT" {
		wantCount = 2
	} else if operation == "UPDATE" {
		wantCount = 1
		var changed string
		if err := tx.QueryRow(ctx, `select last_error from `+identifier).Scan(&changed); err != nil || changed != originalError+"/changed" {
			t.Fatalf("%s UPDATE read %q, error %v; want %q", table, changed, err, originalError+"/changed")
		}
	}
	var after int
	if err := tx.QueryRow(ctx, `select count(*) from `+identifier).Scan(&after); err != nil || after != wantCount {
		t.Fatalf("%s after %s holds %d rows, error %v; want %d", table, operation, after, err, wantCount)
	}
	return nil
}

func TestRemovedTaskRowsFencesRejectScopedWrites(t *testing.T) {
	t.Parallel()
	st, want := removedTaskArchiveFixture(t)
	definitions := assertRemovedTaskFences(t, st, removedTaskArchives...)
	for _, table := range removedTaskArchives {
		for _, held := range []struct {
			name  string
			scope treelock.Scope
			fence string
		}{
			{"same tree", treelock.ForTrees("TEST-8401"), "trees:TEST-8401"},
			{"no tree", treelock.None(), "trees:"},
			{"exclusive", treelock.Exclusive(), ""},
		} {
			for _, operation := range []string{"INSERT", "UPDATE", "DELETE", "TRUNCATE"} {
				t.Run(table+"/"+held.name+"/"+operation, func(t *testing.T) {
					err := removedTaskArchiveWrite(t, st, table, operation, "", held.scope, held.fence)
					if held.scope.Kind == treelock.KindExclusive {
						if err != nil {
							t.Fatalf("exclusive %s %s: %v", table, operation, err)
						}
						return
					}
					var pgErr *pgconn.PgError
					if !errors.As(err, &pgErr) || pgErr.Code != "LGT01" {
						t.Fatalf("%s %s under %s = %v; want SQLSTATE LGT01", table, operation, held.name, err)
					}
				})
			}
			if held.scope.Kind != treelock.KindExclusive {
				for _, control := range []struct{ name, operation, drop string }{
					{"row trigger dropped", "UPDATE", "_tree_fence"},
					{"truncate trigger dropped", "TRUNCATE", "_truncate_fence"},
				} {
					t.Run(table+"/"+held.name+"/"+control.name, func(t *testing.T) {
						if err := removedTaskArchiveWrite(t, st, table, control.operation, control.drop, held.scope, held.fence); err != nil {
							t.Fatalf("%s %s with %s dropped under %s: %v", table, control.operation, control.drop, held.name, err)
						}
					})
				}
			}
			assertRemovedTaskRows(t, st, removedTaskWholeRows(table), want[table])
			assertRemovedTaskRows(t, st, removedTaskTriggerDefinitions, definitions)
		}
	}
}

func TestRemovedTaskRowsFencesRollbackPreservesWholeRows(t *testing.T) {
	t.Parallel()
	st, want := removedTaskArchiveFixture(t)
	definitions := assertRemovedTaskFences(t, st, removedTaskArchives...)
	beforeVersions := rowsAsText(t, st, `select sv.version::text from schema_version sv order by sv.version`)
	otherTriggers := rowsAsText(t, st, otherTaskTriggerDefinitions)
	outbox := rowsAsText(t, st, removedTaskWholeRows("outbox"))
	recorded := rowsAsText(t, st, `select sv.version::text from schema_version sv where sv.version >= $1::bigint
		order by sv.applied_at desc, sv.version desc`, daemonTaskWritesRemovedVersion)
	fenceIndex := slices.Index(recorded, strconv.Itoa(removedTaskRowsFencesVersion))
	prepIndex := slices.Index(recorded, strconv.Itoa(taskPreparationRemovedVersion))
	writesIndex := slices.Index(recorded, strconv.Itoa(daemonTaskWritesRemovedVersion))
	if fenceIndex < 0 || prepIndex < 0 || writesIndex < 0 || fenceIndex > prepIndex || prepIndex > writesIndex {
		t.Fatalf("recorded reverse application order = %v; want %d before %d before %d",
			recorded, removedTaskRowsFencesVersion, taskPreparationRemovedVersion, daemonTaskWritesRemovedVersion)
	}
	conn := openWayBackConn(t, st)
	fenceDown, err := migrations.WayBack(removedTaskRowsFencesVersion)
	if err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		if _, err := conn.run(t, fenceDown, testProject); err != nil {
			t.Fatalf("archive fence way back run %d: %v", run, err)
		}
		assertRemovedTaskFences(t, st)
		for _, table := range removedTaskArchives {
			assertRemovedTaskRows(t, st, removedTaskWholeRows(table), want[table])
		}
		assertRemovedTaskRows(t, st, otherTaskTriggerDefinitions, otherTriggers)
		assertRemovedTaskRows(t, st, removedTaskWholeRows("outbox"), outbox)
		remaining := slices.DeleteFunc(slices.Clone(beforeVersions), func(version string) bool {
			return version == strconv.Itoa(removedTaskRowsFencesVersion)
		})
		assertRemovedTaskRows(t, st, `select sv.version::text from schema_version sv order by sv.version`, remaining)
	}
	for _, text := range recorded {
		version, err := strconv.Atoi(text)
		if err != nil {
			t.Fatal(err)
		}
		if version == removedTaskRowsFencesVersion {
			continue
		}
		if version == taskPreparationRemovedVersion {
			assertRemovedTaskRows(t, st, `select count(*)::text from information_schema.columns
				where table_schema = current_schema() and table_name = 'outbox' and column_name = 'write_mark'`, []string{"1"})
		}
		block, err := migrations.WayBack(version)
		if errors.Is(err, migrations.ErrNoWayBack) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.run(t, block, testProject); err != nil {
			t.Fatalf("newest-first way back of %d: %v", version, err)
		}
		if version == taskPreparationRemovedVersion || version == daemonTaskWritesRemovedVersion {
			table, id := "task_branch_rows_removed", 840102
			if version == daemonTaskWritesRemovedVersion {
				table, id = "daemon_task_writes_removed", 840101
			}
			assertRemovedTaskRows(t, st, fmt.Sprintf(`select to_jsonb(o)::text from outbox o where id = %d`, id), want[table])
			assertRemovedTaskRows(t, st, `select (to_regclass('`+table+`') is null)::text`, []string{"true"})
		}
	}
	assertRemovedTaskRows(t, st, `select count(*)::text from outbox where id in (840101, 840102)`, []string{"2"})
	afterVersions := rowsAsText(t, st, `select sv.version::text from schema_version sv order by sv.version`)
	for _, version := range []int{removedTaskRowsFencesVersion, daemonTaskWritesRemovedVersion, taskPreparationRemovedVersion} {
		if slices.Contains(afterVersions, strconv.Itoa(version)) {
			t.Fatalf("rollback left version %d recorded", version)
		}
	}
	migrateRemovedTaskFences(t, st, len(beforeVersions)-len(afterVersions))
	migrateRemovedTaskFences(t, st, 0)
	assertRemovedTaskRows(t, st, `select sv.version::text from schema_version sv order by sv.version`, beforeVersions)
	assertRemovedTaskRows(t, st, removedTaskTriggerDefinitions, definitions)
	assertRemovedTaskFences(t, st, removedTaskArchives...)
	for _, table := range removedTaskArchives {
		assertRemovedTaskRows(t, st, removedTaskWholeRows(table), want[table])
	}
	assertRemovedTaskRows(t, st, `select count(*)::text from outbox where id in (840101, 840102)`, []string{"0"})
	assertRemovedTaskRows(t, st, `select count(*)::text from (
		select id from daemon_task_writes_removed union all select id from task_branch_rows_removed) saved`, []string{"2"})
}

func TestRemovedTaskRowsFencesWithMissingArchives(t *testing.T) {
	t.Parallel()
	for _, keep := range []string{"", "daemon_task_writes_removed", "task_branch_rows_removed"} {
		name := keep
		if name == "" {
			name = "both absent"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := emptyStore(t)
			migrateWithoutRemovedTaskFences(t, st)
			for _, table := range removedTaskArchives {
				assertRemovedTaskRows(t, st, `select count(*)::text from `+pgx.Identifier{table}.Sanitize(), []string{"0"})
				if table != keep {
					execAll(t, st, `drop table `+pgx.Identifier{table}.Sanitize())
				}
			}
			assertRelations := func() {
				t.Helper()
				var want []string
				if keep != "" {
					want = []string{keep}
				}
				assertRemovedTaskRows(t, st, `select relname::text from pg_class
					where relnamespace = current_schema()::regnamespace and relkind in ('r', 'p')
					and relname in ('daemon_task_writes_removed', 'task_branch_rows_removed') order by relname`, want)
				if keep != "" {
					assertRemovedTaskRows(t, st, `select count(*)::text from `+pgx.Identifier{keep}.Sanitize(), []string{"0"})
				}
			}
			assertFences := func() {
				t.Helper()
				if keep == "" {
					assertRemovedTaskFences(t, st)
				} else {
					assertRemovedTaskFences(t, st, keep)
				}
			}
			assertRelations()
			migrateRemovedTaskFences(t, st, 1)
			migrateRemovedTaskFences(t, st, 0)
			assertRelations()
			assertFences()
			conn := openWayBackConn(t, st)
			block, err := migrations.WayBack(removedTaskRowsFencesVersion)
			if err != nil {
				t.Fatal(err)
			}
			for run := 1; run <= 2; run++ {
				if _, err := conn.run(t, block, testProject); err != nil {
					t.Fatalf("archive fence way back with keep=%q run %d: %v", keep, run, err)
				}
				assertRelations()
				assertRemovedTaskFences(t, st)
				if got := timesRecorded(t, st, removedTaskRowsFencesVersion); got != 0 {
					t.Fatalf("archive fence after absence down is recorded %d times; want zero", got)
				}
			}
			migrateRemovedTaskFences(t, st, 1)
			migrateRemovedTaskFences(t, st, 0)
			assertRelations()
			assertFences()
		})
	}
}
