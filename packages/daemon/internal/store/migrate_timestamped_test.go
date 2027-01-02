package store

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/migrationid"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const (
	t1Version = 20261030120000
	t2Version = 20261031120000
)

func craftedMigration(version int, slug, table string) migrations.Migration {
	return migrations.Migration{
		Version: version,
		Name:    fmt.Sprintf("%d_%s.up.sql", version, slug),
		SQL: fmt.Sprintf(`create table %s (applied_at timestamptz not null default now());
insert into %s default values;`, table, table),
	}
}

func numberedWith(t *testing.T, extra ...migrations.Migration) []migrations.Migration {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	versions := make(map[int]string, len(all))
	for _, m := range all {
		versions[m.Version] = m.Name
	}
	closedAt, err := migrationid.ClosedAt(versions)
	if err != nil {
		t.Fatalf("find the number the daemon's numbered series closed at: %v", err)
	}
	set := make([]migrations.Migration, 0, len(all)+len(extra))
	for _, m := range all {
		if m.Version <= closedAt {
			set = append(set, m)
		}
	}
	set = append(set, extra...)
	slices.SortFunc(set, func(a, b migrations.Migration) int { return cmp.Compare(a.Version, b.Version) })
	return set
}

func countRows(t *testing.T, store *Store, table string) int {
	t.Helper()
	var count int
	if err := store.pool.QueryRow(context.Background(), "select count(*) from "+table).Scan(&count); err != nil {
		t.Fatalf("count rows in %s: %v", table, err)
	}
	return count
}

func timesRecorded(t *testing.T, store *Store, version int) int {
	t.Helper()
	var count int
	if err := store.pool.QueryRow(context.Background(),
		"select count(*) from schema_version where version = $1", version).Scan(&count); err != nil {
		t.Fatalf("count schema_version rows for %d: %v", version, err)
	}
	return count
}

func schemaVersionColumnType(t *testing.T, store *Store) string {
	t.Helper()
	var dataType string
	if err := store.pool.QueryRow(context.Background(), `select data_type from information_schema.columns
		where table_schema = current_schema() and table_name = 'schema_version' and column_name = 'version'`).Scan(&dataType); err != nil {
		t.Fatalf("read the type of schema_version.version: %v", err)
	}
	return dataType
}

func TestMigrateAppliesATimestampedMigrationMergedAfterALaterOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	t1 := craftedMigration(t1Version, "first_written", "timestamped_first_written")
	t2 := craftedMigration(t2Version, "merged_first", "timestamped_merged_first")

	withT2 := numberedWith(t, t2)
	applied, err := store.migrate(ctx, withT2)
	if err != nil {
		t.Fatalf("migrate with the later timestamp alone: %v", err)
	}
	if applied != len(withT2) {
		t.Fatalf("the first migrate applied %d migrations, want all %d", applied, len(withT2))
	}

	withBoth := numberedWith(t, t1, t2)
	applied, err = store.migrate(ctx, withBoth)
	if err != nil {
		t.Fatalf("migrate with the earlier timestamp added: %v", err)
	}
	if applied != 1 {
		t.Errorf("the second migrate applied %d migrations, want only the one it lacked", applied)
	}
	for _, m := range []struct {
		migration migrations.Migration
		table     string
	}{{t1, "timestamped_first_written"}, {t2, "timestamped_merged_first"}} {
		if recorded := timesRecorded(t, store, m.migration.Version); recorded != 1 {
			t.Errorf("schema_version has %d rows for %s, want 1", recorded, m.migration.Name)
		}
		if rows := countRows(t, store, m.table); rows != 1 {
			t.Errorf("%s has %d rows, want the one its migration inserts", m.table, rows)
		}
	}
	version, err := store.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("read the schema version: %v", err)
	}
	if version != t2Version {
		t.Errorf("schema version = %d, want the highest timestamp %d", version, t2Version)
	}

	applied, err = store.migrate(ctx, withBoth)
	if err != nil {
		t.Fatalf("third migrate: %v", err)
	}
	if applied != 0 {
		t.Errorf("the third migrate applied %d migrations, want 0", applied)
	}
}

func TestMigrateAppliesEveryTimestampedMigrationOnceOnAFreshDatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	t1 := craftedMigration(t1Version, "first_written", "timestamped_first_written")
	t2 := craftedMigration(t2Version, "merged_first", "timestamped_merged_first")
	all := numberedWith(t, t1, t2)

	applied, err := store.migrate(ctx, all)
	if err != nil {
		t.Fatalf("migrate a fresh database: %v", err)
	}
	if applied != len(all) {
		t.Fatalf("migrate applied %d migrations, want all %d", applied, len(all))
	}
	for _, m := range []struct {
		version int
		table   string
	}{{t1Version, "timestamped_first_written"}, {t2Version, "timestamped_merged_first"}} {
		if recorded := timesRecorded(t, store, m.version); recorded != 1 {
			t.Errorf("schema_version has %d rows for %d, want 1", recorded, m.version)
		}
		if rows := countRows(t, store, m.table); rows != 1 {
			t.Errorf("%s has %d rows, want the one its migration inserts", m.table, rows)
		}
	}
	version, err := store.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("read the schema version: %v", err)
	}
	if version != t2Version {
		t.Errorf("schema version = %d, want the highest timestamp %d", version, t2Version)
	}
}

func TestTheFirstTimestampedMigrationWidensTheVersionColumn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	if _, err := store.migrate(ctx, numberedWith(t)); err != nil {
		t.Fatalf("migrate through the numbered set: %v", err)
	}
	if dataType := schemaVersionColumnType(t, store); dataType != "integer" {
		t.Fatalf("schema_version.version is %s on a database migrated through the numbered set, want integer", dataType)
	}

	t1 := craftedMigration(t1Version, "first_written", "timestamped_first_written")
	applied, err := store.migrate(ctx, numberedWith(t, t1))
	if err != nil {
		t.Fatalf("migrate with a timestamped migration: %v", err)
	}
	if applied != 1 {
		t.Fatalf("migrate applied %d migrations, want only the timestamped one", applied)
	}
	if dataType := schemaVersionColumnType(t, store); dataType != "bigint" {
		t.Errorf("schema_version.version is %s after a timestamped migration, want bigint", dataType)
	}
	version, err := store.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("read the schema version: %v", err)
	}
	if version != t1Version {
		t.Errorf("schema version = %d, want the timestamp %d", version, t1Version)
	}

	t2 := craftedMigration(t2Version, "merged_first", "timestamped_merged_first")
	applied, err = store.migrate(ctx, numberedWith(t, t1, t2))
	if err != nil {
		t.Fatalf("migrate with a second timestamped migration: %v", err)
	}
	if applied != 1 {
		t.Errorf("migrate applied %d migrations, want only the second timestamped one", applied)
	}
	if dataType := schemaVersionColumnType(t, store); dataType != "bigint" {
		t.Errorf("schema_version.version is %s after a second timestamped migration, want bigint", dataType)
	}
}

func TestBootRetiresOnlyItsProjectsQueuedMergeForwardWork(t *testing.T) {
	t.Parallel()
	const ask = `{"role":"implementer","step":"ask","head":"c0de","base":"main","phase":"testing","pullRequest":42,"why":"base-requires-current"}`
	const phaseEnded = `{"role":"tester","from":"testing","to":"awaiting_children","reason":"LEGION-209 is open","claim":"legion-legion-legion-208-tester"}`
	const dropped = `{"mergeForward":{"head":"c0de","base":"main","role":"implementer"}}`
	store := migratedStore(t)
	ctx := t.Context()
	if _, err := store.Pool().Exec(ctx, `insert into project_pauses (id, project, began_at, by_kind, reason)
		values (17, 'LEGION', now(), 'operator', 'paused for maintenance')`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool().Exec(ctx, `insert into outbox
		(id, kind, issue, payload, attempts, next_at, last_error, lease_token, lease_until, held_by_pause)
		values
		(1, 'merge_forward', 'LEGION-208', $3::jsonb, 1, now(), 'retry', 'lease', now() + interval '1 hour', null),
		(2, 'merge_forward', 'LEGION-208', '{"role":"tester","step":"hold","head":"c0de","base":"main","phase":"testing","pullRequest":42,"why":"base-requires-current"}', 0, now(), '', '', null, 17),
		(3, 'phase_ended', 'LEGION-208', $1::jsonb || $2::jsonb, 0, now(), '', '', null, null),
		(4, 'phase_ended', 'LEGION-208', $1::jsonb || $2::jsonb, 2, now(), 'retry', '', null, 17),
		(5, 'phase_ended', 'LEGION-208', $1::jsonb, 0, now(), '', '', null, null),
		(7, 'dispatch_message', 'LEGION-208', '{"body":"leave this alone","mergeForward":"unrelated"}', 0, now(), '', '', null, null),
		(8, 'merge_forward', 'CIVIC-208', $3::jsonb, 0, now(), '', '', null, null),
		(9, 'phase_ended', 'CIVIC-208', $1::jsonb || $2::jsonb, 0, now(), '', '', null, null)`,
		phaseEnded, dropped, ask); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-208','LEGION-208','LEGION','own','testing',1,'testing','A',1),
		('CIVIC-208','CIVIC-208','CIVIC','other','testing',1,'testing','A',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool().Exec(ctx, `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at,
		failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state, merge_forward)
		values
		('LEGION-208','acme/widgets',42,'legion/LEGION-208','d00d',now(),'[]',0,0,'[]',1,'','','open',$1::jsonb),
		('CIVIC-208','acme/widgets',43,'legion/CIVIC-208','d00d',now(),'[]',0,0,'[]',1,'','','open',$1::jsonb)`,
		ask); err != nil {
		t.Fatal(err)
	}
	const unchangedFields = `select (to_jsonb(outbox) - 'payload')::text from outbox where id >= 3 order by id`
	before := rowsAsText(t, store, unchangedFields)
	if len(before) != 6 {
		t.Fatalf("fixture has %d surviving rows, want 6", len(before))
	}
	assertRetirement := func() {
		t.Helper()
		if err := store.RetireObsoleteWorkAtBoot(ctx, "LEGION", time.Now()); err != nil {
			t.Fatal(err)
		}
		legacy := rowsAsText(t, store, `select issue || ' ' || (merge_forward is null)::text from pull_requests order by issue`)
		if want := []string{"CIVIC-208 false", "LEGION-208 true"}; !slices.Equal(legacy, want) {
			t.Errorf("legacy holds after boot = %q, want %q", legacy, want)
		}
		if got := rowsAsText(t, store, unchangedFields); !slices.Equal(got, before) {
			t.Errorf("surviving row metadata = %q, want unchanged %q", got, before)
		}
		got := rowsAsText(t, store, `select id || ' ' || kind || ' ' || (payload = case
			when id = 8 then $2::jsonb
			when id = 9 then $1::jsonb || $3::jsonb
			when kind = 'phase_ended' then $1::jsonb
			when kind = 'dispatch_message' then '{"body":"leave this alone","mergeForward":"unrelated"}'::jsonb
			else '{}'::jsonb end)::text from outbox order by id`, phaseEnded, ask, dropped)
		want := []string{"3 phase_ended true", "4 phase_ended true", "5 phase_ended true", "7 dispatch_message true",
			"8 merge_forward true", "9 phase_ended true"}
		if !slices.Equal(got, want) {
			t.Errorf("row, kind and payload match after boot = %q, want %q", got, want)
		}
	}
	assertRetirement()
	assertRetirement()
	if _, err := store.Pool().Exec(ctx, `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error)
		values (1, 'merge_forward', 'LEGION-208', $1::jsonb, 0, now(), '')`, ask); err != nil {
		t.Fatalf("queue an ask after rollback: %v", err)
	}
	if _, err := store.Pool().Exec(ctx, `update outbox set payload = payload || $1::jsonb where id = 4`, dropped); err != nil {
		t.Fatalf("write old phase-ended payload after rollback: %v", err)
	}
	assertRetirement()
	if err := store.RetireObsoleteWorkAtBoot(ctx, "CIVIC", time.Now()); err != nil {
		t.Fatal(err)
	}
	got := rowsAsText(t, store, `select id || ' ' || kind || ' ' || (payload = $1::jsonb)::text
		from outbox where project = 'CIVIC' order by id`, phaseEnded)
	if want := []string{"9 phase_ended true"}; !slices.Equal(got, want) {
		t.Errorf("CIVIC's queue after its own boot = %q, want %q", got, want)
	}
}

func TestBootDropsOnlyItsProjectsNoticesOfAHeldRefresh(t *testing.T) {
	t.Parallel()
	const held = `{"kind":"refresh-held","role":"tester","claim":"legion-legion-legion-208-tester","heldSince":"2027-01-01T00:00:00Z","reason":"a turn"}`
	store := migratedStore(t)
	ctx := t.Context()
	if _, err := store.Pool().Exec(ctx, `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
		(1, 'notice', 'LEGION-208', $1::jsonb, 3, now(), 'retry'),
		(2, 'notice', 'LEGION-208', '{"kind":"child-closed","role":"architect","reason":"a child"}', 0, now(), ''),
		(3, 'dispatch_message', 'LEGION-208', '{"kind":"refresh-held","body":"unrelated row"}', 0, now(), ''),
		(4, 'notice', 'CIVIC-208', $1::jsonb, 0, now(), '')`, held); err != nil {
		t.Fatal(err)
	}
	for _, boot := range []struct {
		project string
		want    []string
	}{
		{"LEGION", []string{"2", "3", "4"}},
		{"LEGION", []string{"2", "3", "4"}},
		{"CIVIC", []string{"2", "3"}},
	} {
		if err := store.RetireObsoleteWorkAtBoot(ctx, boot.project, time.Now()); err != nil {
			t.Fatal(err)
		}
		if got := rowsAsText(t, store, `select id::text from outbox order by id`); !slices.Equal(got, boot.want) {
			t.Errorf("the queue after a boot of %s holds the rows %q, want %q", boot.project, got, boot.want)
		}
	}
}

func TestBootTakesTheLeastPluginContractOutOfItsProjectsQueuedStarts(t *testing.T) {
	t.Parallel()
	const start = `{"op":"start","tree":"LEGION-208","role":"implementer","generation":1,"task":"t1"}`
	const least = `{"minPluginContract":481}`
	store := migratedStore(t)
	ctx := t.Context()
	if _, err := store.Pool().Exec(ctx, `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
		(1, 'supervise', 'LEGION-208', $1::jsonb || $2::jsonb, 2, now(), 'retry'),
		(2, 'supervise', 'LEGION-208', $1::jsonb, 0, now(), ''),
		(3, 'dispatch_message', 'LEGION-208', $1::jsonb || $2::jsonb, 0, now(), ''),
		(4, 'supervise', 'CIVIC-208', $1::jsonb || $2::jsonb, 0, now(), '')`, start, least); err != nil {
		t.Fatal(err)
	}
	const others = `select (to_jsonb(outbox) - 'payload')::text from outbox order by id`
	before := rowsAsText(t, store, others)
	for _, boot := range []struct {
		project string
		want    []string
	}{
		{"LEGION", []string{"1 plain", "2 plain", "3 least", "4 least"}},
		{"LEGION", []string{"1 plain", "2 plain", "3 least", "4 least"}},
		{"CIVIC", []string{"1 plain", "2 plain", "3 least", "4 plain"}},
	} {
		if err := store.RetireObsoleteWorkAtBoot(ctx, boot.project, time.Now()); err != nil {
			t.Fatal(err)
		}
		got := rowsAsText(t, store, `select id || ' ' || case payload when $1::jsonb then 'plain'
			when $1::jsonb || $2::jsonb then 'least' else payload::text end from outbox order by id`, start, least)
		if !slices.Equal(got, boot.want) {
			t.Errorf("the queue after a boot of %s = %q, want %q", boot.project, got, boot.want)
		}
		if got := rowsAsText(t, store, others); !slices.Equal(got, before) {
			t.Errorf("the rest of each row after a boot of %s = %q, want it as it was: %q", boot.project, got, before)
		}
	}
}

func TestIssueStopSourceMigrationKeepsTheDonorColumn(t *testing.T) {
	t.Parallel()
	const version = 20261228153503
	const issue = "LEGION-903"
	ctx := t.Context()
	st := emptyStore(t)
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	baseline := slices.DeleteFunc(slices.Clone(all), func(m migrations.Migration) bool { return m.Version == version })
	if _, err := st.migrate(ctx, baseline); err != nil {
		t.Fatalf("migrate the database without the donor migration: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'LEGION-901', 'LEGION', 'Grandchild with retained work', 'done', 1, 'backlog', 'A', 4)`, issue); err != nil {
		t.Fatal(err)
	}
	if applied, err := st.Migrate(ctx); err != nil || applied != 1 {
		t.Fatalf("upgrade without the donor column: applied %d migrations, want the exact donor migration once: %v", applied, err)
	}
	assertSource := func(want string) {
		t.Helper()
		var got string
		err := st.Pool().QueryRow(ctx, `select stopped_by from issues where key = $1`, issue).Scan(&got)
		if err != nil || got != want {
			t.Fatalf("stored stop source = %q, want %q: %v", got, want, err)
		}
	}
	assertSource("")
	if _, err := st.Pool().Exec(ctx, `update issues set stopped_by = 'LEGION-902' where key = $1`, issue); err != nil {
		t.Fatal(err)
	}
	if applied, err := st.Migrate(ctx); err != nil || applied != 0 {
		t.Fatalf("upgrade with the donor migration already recorded: applied %d migrations, want zero: %v", applied, err)
	}
	assertSource("LEGION-902")
}

func TestTaskImportStagesTheExistingAncestorStopSource(t *testing.T) {
	t.Parallel()
	const donor = 20261228153503
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, taskWorkflowImportsVersion-1)
	applyVersion(t, st, donor)
	if _, err := st.Pool().Exec(ctx, `insert into issues
		(key, tree, parent, project, title, phase, generation, status, rank, last_dispatch_seq, stopped_by)
		values ('LEGION-901', 'LEGION-901', null, 'LEGION', 'Root', 'admitted', 1, 'in_progress', 'A', 1, ''),
		       ('LEGION-902', 'LEGION-901', 'LEGION-901', 'LEGION', 'Non-root stopper', 'done', 1, 'backlog', 'B', 3, ''),
		       ('LEGION-903', 'LEGION-901', 'LEGION-902', 'LEGION', 'Stopped descendant', 'testing', 1, 'in_progress', 'C', 4, 'LEGION-902')`); err != nil {
		t.Fatal(err)
	}
	if got := migrateThrough(t, st, taskWorkflowImportsVersion); got != 1 {
		t.Fatalf("upgrade applied %d migrations, want only task import staging", got)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("finish migrating the staged database: %v", err)
	}
	var current, staged string
	err := st.Pool().QueryRow(ctx, `select i.stopped_by, coalesce(w.legacy->'issue'->>'stopped_by', '')
		from issues i join task_workflow_imports w on w.issue = i.key where i.key = 'LEGION-903'`).Scan(&current, &staged)
	if err != nil || current != "LEGION-902" || staged != "LEGION-902" {
		t.Fatalf("stop source through import staging: current %q, rollback evidence %q, want LEGION-902 for both: %v", current, staged, err)
	}
}
