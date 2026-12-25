package store

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"testing"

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
	const forwardRead = `{"id":"observation","generation":1,"repo":"acme/widgets","number":42,"baseBranch":"main","from":"c0de","head":"d00d"}`
	store := migratedStore(t)
	ctx := t.Context()
	if _, err := store.Pool().Exec(ctx, `insert into project_pauses (id, project, began_at, by_kind, reason)
		values (17, 'LEGION', now(), 'operator', 'paused for maintenance')`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool().Exec(ctx, `insert into outbox
		(id, kind, issue, payload, attempts, next_at, last_error, lease_token, lease_until, held_by_pause)
		values
		(1, 'merge_forward', 'LEGION-208', $4::jsonb, 1, now(), 'retry', 'lease', now() + interval '1 hour', null),
		(2, 'merge_forward', 'LEGION-208', '{"role":"tester","step":"hold","head":"c0de","base":"main","phase":"testing","pullRequest":42,"why":"base-requires-current"}', 0, now(), '', '', null, 17),
		(3, 'phase_ended', 'LEGION-208', $1::jsonb || $2::jsonb, 0, now(), '', '', null, null),
		(4, 'phase_ended', 'LEGION-208', $1::jsonb || $2::jsonb, 2, now(), 'retry', '', null, 17),
		(5, 'phase_ended', 'LEGION-208', $1::jsonb, 0, now(), '', '', null, null),
		(6, 'forward_merge_read', 'LEGION-208', $3::jsonb, 0, now(), '', '', null, null),
		(7, 'dispatch_message', 'LEGION-208', '{"body":"leave this alone","mergeForward":"unrelated"}', 0, now(), '', '', null, null),
		(8, 'merge_forward', 'CIVIC-208', $4::jsonb, 0, now(), '', '', null, null),
		(9, 'phase_ended', 'CIVIC-208', $1::jsonb || $2::jsonb, 0, now(), '', '', null, null)`,
		phaseEnded, dropped, forwardRead, ask); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-208','LEGION-208','LEGION','own','testing',1,'testing','A',1),
		('CIVIC-208','CIVIC-208','CIVIC','other','testing',1,'testing','A',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool().Exec(ctx, `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at,
		failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state, merge_forward, forward_read)
		values
		('LEGION-208','acme/widgets',42,'legion/LEGION-208','d00d',now(),'[]',0,0,'[]',1,'','','open',$1::jsonb,$2::jsonb),
		('CIVIC-208','acme/widgets',43,'legion/CIVIC-208','d00d',now(),'[]',0,0,'[]',1,'','','open',$1::jsonb,$2::jsonb)`,
		ask, forwardRead); err != nil {
		t.Fatal(err)
	}
	const unchangedFields = `select (to_jsonb(outbox) - 'payload')::text from outbox where id >= 3 order by id`
	before := rowsAsText(t, store, unchangedFields)
	if len(before) != 7 {
		t.Fatalf("fixture has %d surviving rows, want 7", len(before))
	}
	assertRetirement := func() {
		t.Helper()
		if _, err := store.RetireObsoleteOutboxAtBoot(ctx, "LEGION"); err != nil {
			t.Fatal(err)
		}
		legacy := rowsAsText(t, store, `select issue || ' ' || (merge_forward is null)::text || ' ' ||
			coalesce((forward_read = $1::jsonb)::text, 'missing') from pull_requests order by issue`, forwardRead)
		if want := []string{"CIVIC-208 false true", "LEGION-208 true true"}; !slices.Equal(legacy, want) {
			t.Errorf("legacy holds and forward reads after boot = %q, want %q", legacy, want)
		}
		if got := rowsAsText(t, store, unchangedFields); !slices.Equal(got, before) {
			t.Errorf("surviving row metadata = %q, want unchanged %q", got, before)
		}
		got := rowsAsText(t, store, `select id || ' ' || kind || ' ' || (payload = case
			when id = 8 then $3::jsonb
			when id = 9 then $1::jsonb || $4::jsonb
			when kind = 'phase_ended' then $1::jsonb
			when kind = 'forward_merge_read' then $2::jsonb
			when kind = 'dispatch_message' then '{"body":"leave this alone","mergeForward":"unrelated"}'::jsonb
			else '{}'::jsonb end)::text from outbox order by id`, phaseEnded, forwardRead, ask, dropped)
		want := []string{"3 phase_ended true", "4 phase_ended true", "5 phase_ended true", "6 forward_merge_read true", "7 dispatch_message true",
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
	if _, err := store.RetireObsoleteOutboxAtBoot(ctx, "CIVIC"); err != nil {
		t.Fatal(err)
	}
	got := rowsAsText(t, store, `select id || ' ' || kind || ' ' || (payload = $1::jsonb)::text
		from outbox where project = 'CIVIC' order by id`, phaseEnded)
	if want := []string{"9 phase_ended true"}; !slices.Equal(got, want) {
		t.Errorf("CIVIC's queue after its own boot = %q, want %q", got, want)
	}
}

func TestBootSettlesOnlyItsProjectsReleasedEscalationAndStallNotices(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := t.Context()
	if _, err := store.Pool().Exec(ctx, `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error)
		values
		(1, 'controller_notice', 'LEGION-208', '{"kind":"architect-escalation","role":"architect","reason":"stop the implementer"}', 0, now(), ''),
		(2, 'controller_notice', 'LEGION-208', '{"kind":"stall-stopped","role":"architect","reason":"the stall watch stopped"}', 3, now(), 'retry'),
		(3, 'controller_notice', 'LEGION', '{"kind":"tick"}', 0, now(), ''),
		(4, 'notice', 'LEGION-208', '{"kind":"architect-escalation","role":"architect","reason":"not a controller notice"}', 0, now(), ''),
		(5, 'controller_notice', 'CIVIC-208', '{"kind":"architect-escalation","role":"architect","reason":"another project"}', 0, now(), ''),
		(6, 'controller_notice', 'CIVIC-208', '{"kind":"stall-stopped","role":"architect","reason":"another project"}', 0, now(), '')`); err != nil {
		t.Fatal(err)
	}
	remaining := func() []string {
		t.Helper()
		return rowsAsText(t, store, `select id::text from outbox order by id`)
	}
	for _, boot := range []struct {
		project string
		settled int64
		want    []string
	}{
		{"LEGION", 2, []string{"3", "4", "5", "6"}},
		{"LEGION", 0, []string{"3", "4", "5", "6"}},
		{"CIVIC", 2, []string{"3", "4"}},
	} {
		settled, err := store.RetireObsoleteOutboxAtBoot(ctx, boot.project)
		if err != nil {
			t.Fatal(err)
		}
		if got := remaining(); settled != boot.settled || !slices.Equal(got, boot.want) {
			t.Errorf("%s's boot settled %d rows and left %q, want %d and %q", boot.project, settled, got, boot.settled, boot.want)
		}
	}
}
