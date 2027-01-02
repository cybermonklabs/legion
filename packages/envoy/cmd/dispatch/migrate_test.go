package main

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/dashboard"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

func migrateEnv(t *testing.T, dsn string) map[string]string {
	t.Helper()
	return map[string]string{
		"DATABASE_URL": dsn, "DISPATCH_WEB_DIST": migrateDashboard(t),
		"DISPATCH_PROJECT_OWNER_FALLBACK": "operator@example.com",
	}
}

func listRepairProject(t *testing.T, db *store.Store, env map[string]string) {
	t.Helper()
	if !migrateRead[bool](t, db, `select exists (select 1 from projects where key = 'REL')`) {
		migrateSQL(t, db, migrateProject)
	}
	env["DISPATCH_PARENT_STATUS_RULE_PROJECTS"] = "REL"
}

func migrateDashboard(t *testing.T) string {
	t.Helper()
	dist := t.TempDir()
	if err := os.Mkdir(filepath.Join(dist, "assets"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"index.html":     `<script type="module" src="/assets/main.js"></script>`,
		"assets/main.js": "console.log('release');", "assets/style.css": "body {margin: 0}",
	} {
		if err := os.WriteFile(filepath.Join(dist, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dist
}

func releaseResult(t *testing.T, env map[string]string, code int, want string, args ...string) string {
	t.Helper()
	got, out, errOut := runReleaseCommand(t, env, args...)
	if got != code || !strings.Contains(out+errOut, want) {
		t.Fatalf("%v: exit %d, want %d and output containing %q:\n%s%s", args, got, code, want, out, errOut)
	}
	return out + errOut
}

func releaseWaitSnapshot(t *testing.T, env map[string]string, code int, want string, flags ...string) string {
	t.Helper()
	env = maps.Clone(env)
	env["DISPATCH_TEST_MIGRATE_WAIT_ONCE"] = "1"
	return releaseResult(t, env, code, want, append([]string{"migrate", "wait"}, flags...)...)
}

func migrateSQL(t *testing.T, db *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := db.Pool.Exec(testwait.Context(t), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func migrateRead[T any](t *testing.T, db *store.Store, sql string, args ...any) T {
	t.Helper()
	var value T
	if err := db.Pool.QueryRow(testwait.ReadingContext(t), sql, args...).Scan(&value); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return value
}

func openReleaseDB(t *testing.T, dsn string) *store.Store {
	t.Helper()
	db, err := store.Open(testwait.Context(t), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Pool.Close)
	return storetest.WithTestDeadline(t, db)
}

func releaseDSN(t *testing.T, dsn, parameter, value string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	query := u.Query()
	query.Set(parameter, value)
	u.RawQuery = query.Encode()
	return u.String()
}

func requireNoReleaseDDL(t *testing.T, db *store.Store) {
	t.Helper()
	if migrateRead[bool](t, db, `select to_regclass('public.schema_migrations') is not null`) {
		t.Fatal("migrate wrote schema_migrations")
	}
}

func TestMigrateHelpExitsZeroAndOpensNoDatabase(t *testing.T) {
	t.Parallel()
	dsn := storetest.Empty(t)
	db := openReleaseDB(t, dsn)
	env := map[string]string{"DATABASE_URL": dsn, "DISPATCH_PARENT_STATUS_RULE_PROJECTS": "invalid-secret"}
	for _, flag := range []string{"--help", "-h"} {
		releaseResult(t, env, 0, "Usage:", "migrate", flag)
	}
	releaseResult(t, env, 2, "Usage:", "migrate", "wait", "--timeout", "bad")
	if migrateRead[int](t, db, `select sessions::int from pg_stat_database where datname = current_database()`) > 1 {
		t.Error("migrate help opened a database session")
	}
	requireNoReleaseDDL(t, db)
}

func TestMigrateRefusesAnInvalidConfigurationBeforeItTouchesTheDatabase(t *testing.T) {
	t.Parallel()
	dsn := storetest.Empty(t)
	env := map[string]string{"DATABASE_URL": dsn, "DISPATCH_PARENT_STATUS_RULE_PROJECTS": "invalid-secret"}
	releaseResult(t, env, 1, "DISPATCH_PARENT_STATUS_RULE_PROJECTS: invalid", "migrate")
	requireNoReleaseDDL(t, openReleaseDB(t, dsn))
}

func TestMigrateNamesTheQueryModeToRemoveFromTheDatabaseURL(t *testing.T) {
	t.Parallel()
	requireDatabaseURLRefusals(t, "migrate")
	address := storetest.Open(t).Pool.Config().ConnString()
	for _, accepted := range []string{address, releaseDSN(t, address, "default_query_exec_mode", "cache_statement")} {
		releaseResult(t, migrateEnv(t, accepted), 0, "config check: OK\n", "migrate")
	}
}

func migrateEmbeddedVersions(t *testing.T, db *store.Store) {
	t.Helper()
	versions, err := store.EmbeddedVersions()
	if err != nil {
		t.Fatal(err)
	}
	got := migrateRead[[]int](t, db, `select array_agg(version order by version) from schema_migrations`)
	want := pgmigrate.CoveredWithoutFile(versions)
	for _, version := range versions {
		want = append(want, version.Version)
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("schema_migrations = %v, want %v", got, want)
	}
}

func TestMigrateAppliesEveryEmbeddedMigrationAndEveryPassThenExitsZero(t *testing.T) {
	t.Parallel()
	dsn := storetest.Empty(t)
	env := migrateEnv(t, dsn)
	id, err := identifyReleaseExecutable(cmdtest.Build(t, "envoy-dispatch", serverTag))
	if err != nil {
		t.Fatal(err)
	}
	releaseResult(t, env, 0, id, "migrate")
	migrateEmbeddedVersions(t, openReleaseDB(t, dsn))
	releaseWaitSnapshot(t, env, 0, "")
}

func TestMigrateWritesNoServerProcessesRowAndAnnouncesNothing(t *testing.T) {
	t.Parallel()
	db := storetest.OpenThroughMigration(t, serverProcessesSchemaVersion)
	requireMigrationsPending(t, db)
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	env := migrateEnv(t, db.Pool.Config().ConnString())
	env["ENVOY_URL"], env["NATS_URLS"] = peer.URL, "ws://"+strings.TrimPrefix(peer.URL, "http://")
	inserted := witnessServerProcessInserts(t, db)
	releaseResult(t, env, 0, "", "migrate")
	migrateEmbeddedVersions(t, db)
	if n := migrateRead[int](t, db, `select count(*) from server_processes`); n != 0 {
		t.Errorf("server_processes holds %d rows, want zero", n)
	}
	if n := inserted(); n != 0 {
		t.Errorf("migrate inserted %d server_processes rows, want zero", n)
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("migrate connected to the NATS or Envoy recorder %d times, want zero", n)
	}
}

const serverProcessesSchemaVersion = 20261231211518

func requireMigrationsPending(t *testing.T, db *store.Store) {
	t.Helper()
	versions, err := store.EmbeddedVersions()
	if err != nil {
		t.Fatal(err)
	}
	newest := versions[len(versions)-1].Version
	if !migrateRead[bool](t, db, `select to_regclass('public.server_processes') is not null`) ||
		migrateRead[bool](t, db, `select exists (select from schema_migrations where version = $1)`, newest) {
		t.Fatalf("the database must hold server_processes and lack migration %d, the newest embedded one", newest)
	}
}

func witnessServerProcessInserts(t *testing.T, db *store.Store) func() int {
	t.Helper()
	migrateSQL(t, db, `
		create schema release_witness;
		create table release_witness.server_process_inserts (instance text not null);
		create function release_witness.server_process_insert() returns trigger language plpgsql as $$
		begin
			insert into release_witness.server_process_inserts values (new.instance::text);
			return new;
		end $$;
		create trigger release_witness_insert after insert on server_processes
			for each row execute function release_witness.server_process_insert();`)
	return func() int {
		return migrateRead[int](t, db, `select count(*) from release_witness.server_process_inserts`)
	}
}

const releaseTestTimeout = "1500ms"

const migrateProject = `
	insert into people (email, member_kind) values ('operator@example.com', 'full');
	insert into projects (key, name, default_assignee) values ('REL', 'Release', 'operator@example.com');
	insert into issues (key, project_key, number, title, created_by, rank)
	values ('REL-1', 'REL', 1, 'An issue', '{"kind":"session","id":"old"}', 'U');`

const migrateOwnerless = `
	alter table projects disable trigger projects_owner_from_default;
	insert into projects (key, name, default_assignee) values ('STRAY', 'Stray', 'missing@example.com');
	alter table projects enable trigger projects_owner_from_default;`

func TestMigrateLogsTheOutsideAnchorCountEvenWhenItIsZero(t *testing.T) {
	t.Parallel()
	for _, count := range []int{0, 2} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			db := storetest.Open(t)
			env := migrateEnv(t, db.Pool.Config().ConnString())
			if count > 0 {
				migrateSQL(t, db, migrateProject+`
					insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
					values ('REL-1', 'REL', 'body', 'body.md', 'doc', true, '{"kind":"session","id":"old"}');
					insert into asks (issue_key, author, question, anchor, block_artifact_id)
					select 'REL-1', '{"kind":"session","id":"old"}', 'Outside?',
					jsonb_build_object('artifact_id', (array['old-id', 'AAAAAAAA-0000-4000-8000-000000000001'])[i], 'mark_id', 'old'), id
					from artifacts cross join generate_series(1, 2) i where issue_key = 'REL-1';`)
			}
			releaseResult(t, env, 0, fmt.Sprintf("AsksOutsideAnchorArtifactIndex count=%d", count), "migrate")
		})
	}
}

func TestMigrateExitsNonZeroWhenTheOutsideAnchorCountCannotBeRead(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	dsn := releaseDSN(t, db.Pool.Config().ConnString(), "lock_timeout", "750ms")
	env := migrateEnv(t, dsn)
	ctx := testwait.Context(t)
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `lock table asks in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	releaseResult(t, env, 1, "AsksOutsideAnchorArtifactIndex:", "migrate")
}

type releasePassFixture struct{ name, change, table, verb, when, missing string }

var releasePassFixtures = []releasePassFixture{
	{"moved-posts-copy", `update moved_posts_copy set done = false`, "moved_posts_copy", "update", "", "pass moved-posts-copy"},
	{"moved-post-writers-copy", `delete from release_pass_receipts where pass = 'moved-post-writers-copy'`, "release_pass_receipts", "insert", "new.pass = 'moved-post-writers-copy'", "pass moved-post-writers-copy"},
	{"attempt-sends-copy", `delete from release_pass_receipts where pass = 'attempt-sends-copy'`, "release_pass_receipts", "insert", "new.pass = 'attempt-sends-copy'", "pass attempt-sends-copy"},
	{"workflow-step-order-fill", `update workflow_step_fill set done = false`, "workflow_step_fill", "update", "new.done", "pass workflow-step-order-fill"},
	{"workflow-task-attempt-keys-fill", `update workflow_task_attempt_keys_fill set done = false`, "workflow_task_attempt_keys_fill", "update", "new.done", "pass workflow-task-attempt-keys-fill"},
	{"person-nodes-from-records", `update release_pass_receipts set pass = 'person-nodes-fill' where pass = 'person-nodes-from-records'`, "release_pass_receipts", "insert", "new.pass = 'person-nodes-from-records'", "pass person-nodes-from-records"},
	{"parent-status-repair", `delete from release_pass_receipts where pass = 'parent-status-repair'`, "release_pass_receipts", "insert", "new.pass = 'parent-status-repair'", "pass parent-status-repair"},
	{"project-owners", migrateOwnerless, "projects", "update", "", "pass project-owners"},
	{"dashboard-assets", `delete from dashboard_builds`, "dashboard_builds", "insert", "", "assets"},
}

func releasePassFixtureFor(t *testing.T, name string) releasePassFixture {
	t.Helper()
	for _, row := range releasePassFixtures {
		if row.name == name {
			return row
		}
	}
	t.Fatalf("no fixture for release pass %q", name)
	return releasePassFixture{}
}

func migrateRefuseWrite(t *testing.T, db *store.Store, table, verb, when string) {
	t.Helper()
	if when != "" {
		when = "when (" + when + ") "
	}
	migrateSQL(t, db, `create or replace function refuse_migrate_write() returns trigger language plpgsql as $$
		begin raise exception 'test refused the write'; end $$;`+
		fmt.Sprintf(`create trigger refuse_migrate_write before %s on %s for each row %sexecute function refuse_migrate_write()`, verb, table, when))
}

func TestMigrateExitsNonZeroWhenARequiredPassFails(t *testing.T) {
	t.Parallel()
	for _, pass := range releasePasses {
		t.Run(pass.Name, func(t *testing.T) {
			row := releasePassFixtureFor(t, pass.Name)
			db := storetest.Open(t)
			migrateSQL(t, db, migrateProject)
			env := migrateEnv(t, db.Pool.Config().ConnString())
			listRepairProject(t, db, env)
			releaseResult(t, env, 0, "", "migrate")
			migrateSQL(t, db, row.change)
			migrateRefuseWrite(t, db, row.table, row.verb, row.when)
			text := releaseResult(t, env, 1, row.name, "migrate")
			if !strings.Contains(text, "test refused the write") {
				t.Fatalf("the pass failed before the staged trigger: %s", text)
			}
			releaseWaitSnapshot(t, env, 1, row.missing)
		})
	}
}

func TestMigrateRefusesOriginOnlyAttemptKeyMaintenance(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := migrateEnv(t, db.Pool.Config().ConnString())
	releaseResult(t, env, 0, "", "migrate")
	migrateSQL(t, db, `alter table workflow_task_attempts enable trigger workflow_task_attempt_keys_update`)
	text := releaseResult(t, env, 1, "ENABLE ALWAYS", "migrate")
	if !strings.Contains(text, "workflow-task-attempt-keys-fill") {
		t.Fatalf("migrate refusal did not name the attempt key pass:\n%s", text)
	}
	releaseWaitSnapshot(t, env, 1, "pass workflow-task-attempt-keys-fill")
}

func TestMigrateWaitReportsMissingPassAfterASlowRead(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := migrateEnv(t, db.Pool.Config().ConnString())
	listRepairProject(t, db, env)
	releaseResult(t, env, 0, "", "migrate")
	row := releasePassFixtureFor(t, readiness.PassParentStatusRepair)
	migrateSQL(t, db, row.change)
	slowReleaseWait(t, db, env, 1, "missing "+row.missing)
}

func slowReleaseWait(t *testing.T, db *store.Store, env map[string]string, code int, want string) {
	t.Helper()
	const app = "slow-release-wait"
	migrateSQL(t, db, fmt.Sprintf(`
		alter table release_pass_receipts rename to release_pass_receipts_state;
		create view release_pass_receipts as
		with delayed as materialized (
			select state.* from pg_sleep(case when current_setting('application_name') = '%s'
				then extract(epoch from interval '%s') else 0 end)
			cross join release_pass_receipts_state state
		)
		select * from delayed`, app, releaseTestTimeout))
	defer migrateSQL(t, db, `drop view release_pass_receipts;
		alter table release_pass_receipts_state rename to release_pass_receipts`)
	waitEnv := maps.Clone(env)
	waitEnv["DATABASE_URL"] = releaseDSN(t, env["DATABASE_URL"], "application_name", app)
	releaseWaitSnapshot(t, waitEnv, code, want, "--timeout", releaseTestTimeout)
}

func TestMigrateExitsNonZeroWhenThePublishFails(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := migrateEnv(t, db.Pool.Config().ConnString())
	migrateRefuseWrite(t, db, "dashboard_builds", "insert", "")
	releaseResult(t, env, 1, "dashboard-assets", "migrate")
	releaseWaitSnapshot(t, env, 1, "assets")
}

func seedOldReleaseAssets(t *testing.T, db *store.Store) {
	t.Helper()
	migrateSQL(t, db, `insert into dashboard_builds (build, entry, last_started_at, owner_lock_protocol)
		select 'old-' || i, 'assets/old-' || i || '.js', now() - i * interval '1 day', $2 from generate_series(1, $1::int) i`,
		dashboard.KeepNewest+2, store.OwnerLockProtocol)
	migrateSQL(t, db, `insert into dashboard_assets (path, content, size, sha256)
		select entry, ''::bytea, 0, sha256(''::bytea) from dashboard_builds;
		insert into dashboard_build_assets (build, path) select build, entry from dashboard_builds;`)
}

func requireReleasedAssets(t *testing.T, db *store.Store, dist string) {
	t.Helper()
	build, _, err := dashboard.BuildID(dist)
	if err != nil {
		t.Fatal(err)
	}
	want, err := dashboard.ListAssets(dist)
	if err != nil {
		t.Fatal(err)
	}
	got := migrateRead[[]string](t, db, `select array_agg(path order by path) from dashboard_build_assets where build = $1`, build)
	if !slices.Equal(got, want) {
		t.Errorf("published asset links = %v, want %v", got, want)
	}
	assets := dashboard.NewStore(db.Pool)
	for _, path := range want {
		content, err := os.ReadFile(filepath.Join(dist, filepath.FromSlash(path)))
		if err != nil {
			t.Fatal(err)
		}
		if _, stored, err := assets.GetAsset(testwait.Context(t), []string{path}); err != nil || !bytes.Equal(stored, content) {
			t.Errorf("published asset %s has %q, %v; want %q", path, stored, err, content)
		}
	}
}

func TestMigratePublishesThisBuildsAssetsAndPrunesBeyondTheNewest(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := migrateEnv(t, db.Pool.Config().ConnString())
	seedOldReleaseAssets(t, db)
	releaseResult(t, env, 0, "", "migrate")
	requireReleasedAssets(t, db, env["DISPATCH_WEB_DIST"])
	if n := migrateRead[int](t, db, `select count(*) from dashboard_builds`); n != dashboard.KeepNewest {
		t.Errorf("prune left %d builds, want %d", n, dashboard.KeepNewest)
	}
	if n := migrateRead[int](t, db, `select count(*) from dashboard_builds
		where build in (select 'old-' || i from generate_series(1, $1::int) i)`, dashboard.KeepNewest-1); n != dashboard.KeepNewest-1 {
		t.Errorf("prune kept only %d of the newest %d older builds", n, dashboard.KeepNewest-1)
	}
	if n := migrateRead[int](t, db, `select count(*) from dashboard_assets where path like 'assets/old-%'`); n != dashboard.KeepNewest-1 {
		t.Errorf("prune left %d older build assets, want %d", n, dashboard.KeepNewest-1)
	}
}

func TestMigrateExitsNonZeroWhenThePruneFails(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := migrateEnv(t, db.Pool.Config().ConnString())
	seedOldReleaseAssets(t, db)
	migrateRefuseWrite(t, db, "dashboard_builds", "delete", "")
	releaseResult(t, env, 1, "prune dashboard builds", "migrate")
	requireReleasedAssets(t, db, env["DISPATCH_WEB_DIST"])
	releaseWaitSnapshot(t, env, 0, "")
	migrateSQL(t, db, `drop trigger refuse_migrate_write on dashboard_builds`)
	releaseResult(t, env, 0, "", "migrate")
	if n := migrateRead[int](t, db, `select count(*) from dashboard_builds`); n != dashboard.KeepNewest {
		t.Errorf("second migrate left %d builds, want %d", n, dashboard.KeepNewest)
	}
}

func TestMigrateRefusesATextTreesARollbackLeftPlain(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	migrateSQL(t, db, `drop table public.text_trees`)
	migrateSQL(t, db, `create table public.text_trees (
		sum bytea not null, mode smallint not null, version integer not null, tree bytea not null,
		created_at timestamptz not null default now(), primary key (sum, mode, version))`)
	out := releaseResult(t, migrateEnv(t, db.Pool.Config().ConnString()), 1, "Run release ", "migrate")
	if !strings.Contains(out, "migrate: text_trees is not partitioned") {
		t.Errorf("migrate did not name the refusal:\n%s", out)
	}
	if kind := migrateRead[string](t, db, `select relkind::text from pg_class where oid = 'public.text_trees'::regclass`); kind != "r" {
		t.Errorf("text_trees is of kind %q after the refused step, want the plain table r", kind)
	}
}

func TestMigrateAttachesThisBuildsTextTreePartition(t *testing.T) {
	t.Parallel()
	dsn := storetest.Empty(t)
	releaseResult(t, migrateEnv(t, dsn), 0, "", "migrate")
	if version := pmdoc.DisplayTreeVersionNow(); !textTreePartitionOf(t, openReleaseDB(t, dsn), version) {
		t.Errorf("text_trees has no attached partition of version %d after migrate", version)
	}
}

func copiedPostsBase(t *testing.T) *store.Store {
	t.Helper()
	base := storetest.MovedPostsBaseMigration
	db := storetest.OpenFrom(t, fmt.Sprintf("this tree's runner through %d (copiedPostsBase)", base), func(databaseURL string) error {
		ctx := context.Background()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the database: %w", err)
		}
		defer database.Pool.Close()
		return storetest.MigrateThrough(ctx, database, base)
	})
	migrateSQL(t, db, migrateProject)
	return db
}

func indexBasePost(t *testing.T, db *store.Store, id string) {
	t.Helper()
	ctx := testwait.Context(t)
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the base's index of message %s: %v", id, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := storetest.IndexBaseMessage(ctx, tx, id, time.Now(), text.Origins{}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the base's index of message %s: %v", id, err)
	}
}

func copiedQueue(t *testing.T, db *store.Store, post string) []int32 {
	t.Helper()
	return migrateRead[[]int32](t, db, `
		select coalesce(array_agg(revision order by revision), '{}') from comment_block_texts_owed where comment_id = $1`, post)
}

func copiedTexts(t *testing.T, db *store.Store, post string, revision int) int {
	t.Helper()
	return migrateRead[int](t, db, `
		select count(*) from comment_block_texts where comment_id = $1 and revision = $2`, post, revision)
}

func copiedSecondSection(t *testing.T, db *store.Store, post string, revision int) *string {
	t.Helper()
	return migrateRead[*string](t, db, `
		select (select t.text from comment_blocks b
		        join comment_block_texts t on t.comment_id = b.comment_id and t.block_id = b.block_id
		        where b.comment_id = $1 and b.position = 3 and t.revision = $2)`, post, revision)
}

// TestTheMigrateStepDrainsTheCopiedBlockTexts applies this release's migrations over a base
// database holding moved posts the base indexed, so the copy's record starts not done, and runs
// every step of the copy (store.CopyMovedPosts), which queues revision 1 of each post with no text
// recorded and leaves the record not done. Drained: with a base edit of one post after the copy,
// envoy-dispatch migrate exits 0, each post's revision 1 holds a text for each of its blocks, the
// edited one's from the body its edit kept, and the copy is done. The drain failed: the copy's
// release pass (copyMovedPosts) returns the error and leaves the copy not done, and its next run
// drains the posts and marks it. Done with the queue dropped: migrate exits 0, and the test server's
// Postgres log gains no line of a read of the dropped queue.
//
// Production change that fails it: no drain in the pass (no text at revision 1); a pass that marks
// the copy done after a drain that failed (a post's texts are never recorded); or a pass that drains
// when the copy is already done (the dropped queue's read is logged).
func TestTheMigrateStepDrainsTheCopiedBlockTexts(t *testing.T) {
	const body = "# First\n\nThe body at the migration.\n\n# Second\n\nThe second section."
	const kept, edited = "00000000-0000-4000-8000-000000000081", "00000000-0000-4000-8000-000000000082"
	copyDone := func(t *testing.T, db *store.Store) bool {
		t.Helper()
		return migrateRead[bool](t, db, `select done from moved_posts_copy`)
	}
	copied := func(t *testing.T, posts ...string) *store.Store {
		t.Helper()
		db := copiedPostsBase(t)
		for _, id := range posts {
			migrateSQL(t, db, `
				insert into messages (id, issue_key, author, body) values ($1, 'REL-1', '{"kind":"user","id":"alice"}', $2)`, id, body)
			indexBasePost(t, db, id)
		}
		if err := storetest.MigrateWithTheCopyOpen(testwait.Context(t), db); err != nil {
			t.Fatalf("apply this release's migrations over the base's posts: %v", err)
		}
		if done, err := store.CopyMovedPosts(testwait.Context(t), db.Pool, store.MovedPostsCopy{}); err != nil || done {
			t.Fatalf("run every step of the copy: done %t, %v; want the steps run over the base's posts", done, err)
		}
		if copyDone(t, db) {
			t.Fatal("every step of the copy ran and the copy is done, want it left for the pass to mark after its drain")
		}
		for _, id := range posts {
			if queued, recorded := copiedQueue(t, db, id), copiedTexts(t, db, id, 1); !slices.Equal(queued, []int32{1}) || recorded != 0 {
				t.Fatalf("after the copy %s queues the revisions %v and records %d texts at revision 1, want revision 1 queued and no text", id, queued, recorded)
			}
		}
		return db
	}
	t.Run("drained", func(t *testing.T) {
		db := copied(t, kept, edited)
		const edit = "The second section, edited by the base."
		migrateSQL(t, db, `
			insert into post_body_history (message_id, body, edited_by)
			select id, body, '{"kind":"user","id":"alice"}' from messages where id = $1`, edited)
		migrateSQL(t, db, `update messages set body = $2, edited_at = now() where id = $1`,
			edited, strings.Replace(body, "The second section.", edit, 1))
		indexBasePost(t, db, edited)
		if queued := copiedQueue(t, db, edited); !slices.Equal(queued, []int32{1}) {
			t.Fatalf("the base edit after the copy left the revisions %v of its post queued, want 1 alone", queued)
		}

		releaseResult(t, migrateEnv(t, db.Pool.Config().ConnString()), 0, "migrate: completed release build", "migrate")
		for _, id := range []string{kept, edited} {
			live := migrateRead[int](t, db, `select count(*) from comment_blocks where comment_id = $1 and removed_at is null`, id)
			if recorded := copiedTexts(t, db, id, 1); recorded != live {
				t.Errorf("migrate recorded %d texts of %s at revision 1, want one for each of its %d blocks", recorded, id, live)
			}
			if got := copiedSecondSection(t, db, id, 1); got == nil || *got != "The second section." {
				t.Errorf("the second section of %s reads %v at revision 1, want the copied body's text", id, got)
			}
		}
		for _, id := range []string{kept, edited} {
			if queued := copiedQueue(t, db, id); len(queued) != 0 {
				t.Errorf("after migrate the revisions %v of %s stay queued, want none", queued, id)
			}
		}
		if !copyDone(t, db) {
			t.Error("after migrate the copy is not done")
		}
	})
	t.Run("the drain failed", func(t *testing.T) {
		db := copied(t, kept)
		migrateSQL(t, db, `alter table comment_block_texts rename to comment_block_texts_away`)
		if err := copyMovedPosts(testwait.Context(t), db); err == nil {
			t.Error("the copy's release pass answered no error for a drain that failed")
		}
		migrateSQL(t, db, `alter table comment_block_texts_away rename to comment_block_texts`)
		if queued := copiedQueue(t, db, kept); !slices.Equal(queued, []int32{1}) || copyDone(t, db) {
			t.Errorf("after a drain that failed the post queues the revisions %v and the copy is done %t, want revision 1 queued and not done", queued, copyDone(t, db))
		}
		if err := copyMovedPosts(testwait.Context(t), db); err != nil {
			t.Errorf("the pass's next run: %v", err)
		}
		if queued, recorded := copiedQueue(t, db, kept), copiedTexts(t, db, kept, 1); len(queued) != 0 || recorded == 0 || !copyDone(t, db) {
			t.Errorf("after the next run the post queues %v and records %d texts, and the copy is done %t; want its texts recorded and the copy done", queued, recorded, copyDone(t, db))
		}
	})
	t.Run("done with the queue dropped", func(t *testing.T) {
		db := copied(t, kept)
		if err := store.MarkMovedPostsCopyDone(testwait.Context(t), db.Pool); err != nil {
			t.Fatal(err)
		}
		migrateSQL(t, db, `drop table comment_block_texts_owed`)
		logPath, logFrom := droppedSchemaPostgresLog(t, db)
		releaseResult(t, migrateEnv(t, db.Pool.Config().ConnString()), 0, "migrate: completed release build", "migrate")
		lines := droppedSchemaLogLines(t, logPath)
		if logFrom > len(lines) {
			logFrom = 0
		}
		for _, line := range lines[logFrom:] {
			if strings.Contains(line, `relation "comment_block_texts_owed" does not exist`) {
				t.Errorf("migrate over a done copy read the dropped texts queue: %s", line)
			}
		}
	})
}

// TestTheReleasePassWritesACopiedPostsSearchRowBeforeItDeletesTheMessages runs the pass over posts
// the base's worker had filed, with no worker running, so the queue holds each copied comment. A
// trigger only the test installs fails the delete of a message's row whose comment has none.
func TestTheReleasePassWritesACopiedPostsSearchRowBeforeItDeletesTheMessages(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := copiedPostsBase(t)
	const posts = 40
	migrateSQL(t, db, `
		insert into messages (issue_key, author, body)
		select 'REL-1', '{"kind":"user","id":"alice"}', 'Fathom ' || n from generate_series(1, $1::int) n`, posts)
	migrateSQL(t, db, `
		insert into search_items (kind, id, project_key, issue_key, written_at, node_kind, node_id, text, search)
		select 'message', id::text, 'REL', issue_key, created_at, 'message', id::text, body, to_tsvector('english', body) from messages`)
	migrateSQL(t, db, `delete from search_items_queue`)
	if err := storetest.MigrateWithTheCopyOpen(ctx, db); err != nil {
		t.Fatalf("apply this release's migrations over the base's posts: %v", err)
	}
	migrateSQL(t, db, `
		create function found_by_its_words() returns trigger language plpgsql as $$
		begin
		  if not exists (select from search_items s where s.kind = 'comment' and s.id = old.id) then
		    raise exception 'post % has no row of either kind', old.id;
		  end if;
		  return old;
		end $$`)
	migrateSQL(t, db, `
		create trigger found_by_its_words before delete on search_items
		for each row when (old.kind = 'message') execute function found_by_its_words()`)
	if err := copyMovedPosts(ctx, db); err != nil {
		t.Fatalf("the copy's release pass: %v", err)
	}
	if got, want := migrateRead[string](t, db, `
		select string_agg(kind || ' ' || n, ', ' order by kind) from (
			select kind, count(*) n from search_items where text like 'Fathom %' group by kind) k`), fmt.Sprintf("comment %d", posts); got != want {
		t.Errorf("after the pass the posts' rows are %q, want %q", got, want)
	}
}

const stepOffCopyPauseKey = 7074

// TestAStepOffBootRunsTheCopyPassBeforeItListens starts a step-off process over a database the base
// left holding a message on REL-1, with the copy of the messages' comments held at its first
// written comment (a trigger only the test installs waits there, under the copy's guard, for an
// advisory key the test holds): while it holds, the message has no comment, the process has logged
// no listening line, and a request to its port gets no answer within two seconds. Once the test
// lets the copy go, the process serves, the message has its comment, the copy's record is done, and the message's waiting
// attempt has its place in the queue.
// Production change that fails it: a boot that listens before its copy pass, so a request reaches
// the process while a moved message has no comment, or one that copies the queue before the messages, so that nobody ever
// sends a message that waited.
func TestAStepOffBootRunsTheCopyPassBeforeItListens(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := copiedPostsBase(t)
	message := migrateRead[string](t, db, `
		insert into messages (issue_key, author, body, target) values ('REL-1', '{"kind":"user","id":"alice"}', 'A post the base wrote.', 'session:one')
		returning id::text`)
	migrateSQL(t, db, `insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
		values ($1, 1, 'aside', 'one', 'pending', '{"kind":"user","id":"alice"}')`, message)
	migrateSQL(t, db, `insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery, dedupe_id)
		values ('message', $1, 'session:one', 1, 'issue:REL-1', 'one', 'direct', 'aside', 'key of the base')`, message)
	if err := storetest.MigrateWithTheCopyOpen(ctx, db); err != nil {
		t.Fatalf("migrate the base and leave its message uncopied: %v", err)
	}
	migrateSQL(t, db, fmt.Sprintf(`
		create function step_off_copy_pause() returns trigger language plpgsql set lock_timeout = 0 as $$
		begin
			if current_setting('dispatch.mirroring', true) = 'on' then
				perform pg_advisory_xact_lock(%d);
			end if;
			return new;
		end $$;
		create trigger step_off_copy_pause before insert on comments for each row execute function step_off_copy_pause()`,
		stepOffCopyPauseKey))
	holder, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the holder of the copy's pause: %v", err)
	}
	defer func() { _ = holder.Close(context.WithoutCancel(ctx)) }()
	if _, err := holder.Exec(ctx, `select pg_advisory_lock($1)`, stepOffCopyPauseKey); err != nil {
		t.Fatalf("hold the copy's pause: %v", err)
	}

	p := startDispatchProcessWith(t, db.Pool.Config().ConnString(), dispatchOptions{WebDist: migrateDashboard(t)})
	testwait.Until(t, "the step-off boot's copy to hold at its pause", func() (bool, bool) {
		select {
		case <-p.Exited:
			t.Fatalf("the step-off process exited before its copy held:\n%s", p.Output.String())
		default:
		}
		waiting := migrateRead[bool](t, db, `
			select exists (select from pg_locks where locktype = 'advisory' and not granted and classid = 0 and objid = $1 and objsubid = 1)`,
			stepOffCopyPauseKey)
		return waiting, waiting
	})
	if migrateRead[bool](t, db, `select exists (select from comments where id = $1)`, message) {
		t.Fatal("the base's message has a comment while the copy holds at its first comment")
	}
	client := http.Client{Timeout: 2 * time.Second}
	if response, err := client.Get(p.url("/livez")); err == nil {
		_ = response.Body.Close()
		t.Errorf("a request reached the step-off process (status %d) while the copy held and the base's message had no comment", response.StatusCode)
	}
	if p.loggedLine(p.listeningWant()) {
		t.Errorf("the step-off process listened while its copy held:\n%s", p.Output.String())
	}

	if _, err := holder.Exec(ctx, `select pg_advisory_unlock($1)`, stepOffCopyPauseKey); err != nil {
		t.Fatalf("let the copy go: %v", err)
	}
	p.waitHealthy(t)
	if !migrateRead[bool](t, db, `select exists (select from comments where id = $1)`, message) {
		t.Error("the step-off process serves and the base's message has no comment")
	}
	if key := migrateRead[string](t, db, `select coalesce(min(send_key), '') from comment_deliveries where comment_id = $1`, message); key != "key of the base" {
		t.Errorf("the step-off process serves, and the waiting attempt of the base's message holds the key %q, want %q", key, "key of the base")
	}
	if !migrateRead[bool](t, db, `select done from moved_posts_copy`) {
		t.Error("the step-off process serves and the copy's record is not done")
	}
}

func startReleaseCommand(t *testing.T, env map[string]string, args ...string) *cmdtest.Process {
	t.Helper()
	return cmdtest.Start(t, strings.Join(args, " "), releaseCommand(t, env, args...))
}

func releaseProcessExit(t *testing.T, p *cmdtest.Process, want int) {
	t.Helper()
	p.WaitExit(t, "its command")
	if got := p.Cmd.ProcessState.ExitCode(); got != want {
		t.Fatalf("%v: exit %d, want %d:\n%s", p.Cmd.Args, got, want, p.Output.String())
	}
}

func TestTwoMigrateRunsAtOnceApplyEachMigrationAndPassOnce(t *testing.T) {
	t.Parallel()
	for _, seeded := range []bool{false, true} {
		t.Run(fmt.Sprintf("seeded=%t", seeded), func(t *testing.T) {
			var db *store.Store
			var dsn string
			if seeded {
				db = storetest.Open(t)
				dsn = db.Pool.Config().ConnString()
				seedReleaseFill(t, db, 2)
				facts.LetRowsDiffer(t, db.Pool)
				seedReleasePassWork(t, db)
				migrateSQL(t, db, migrateOwnerless)
			} else {
				dsn = storetest.Empty(t)
				db = openReleaseDB(t, dsn)
			}
			env := migrateEnv(t, dsn)
			if seeded {
				listRepairProject(t, db, env)
			}
			unlock := holdReleaseAssetLock(t, db)
			first := startReleaseCommand(t, env, "migrate")
			second := startReleaseCommand(t, env, "migrate")
			waitForReleaseLock(t, db, "advisory", "%pg_advisory_xact_lock_shared%", 2, first, second)
			unlock()
			releaseProcessExit(t, first, 0)
			releaseProcessExit(t, second, 0)
			migrateEmbeddedVersions(t, db)
			requireReleasedAssets(t, db, env["DISPATCH_WEB_DIST"])
			for sql, want := range map[string]bool{
				`select count(*) = 1 from release_pass_receipts where pass = 'moved-post-writers-copy'`:   true,
				`select count(*) = 1 from release_pass_receipts where pass = 'attempt-sends-copy'`:        true,
				`select done from workflow_step_fill where singleton`:                                     true,
				`select count(*) = 1 from release_pass_receipts where pass = 'person-nodes-from-records'`: true,
				`select count(*) = 1 from release_pass_receipts where pass = 'parent-status-repair'`:      seeded,
				`select not exists(select 1 from projects where owner is null)`:                           true,
			} {
				if got := migrateRead[bool](t, db, sql); got != want {
					t.Errorf("%s = %t, want %t", sql, got, want)
				}
			}
			if seeded {
				requireReleaseFillEffects(t, db)
			}
		})
	}
}

func waitForReleaseLock(t *testing.T, db *store.Store, kind, query string, count int, processes ...*cmdtest.Process) {
	t.Helper()
	testwait.Eventually(t, "migrate backends waiting on "+query, func() bool {
		for _, p := range processes {
			select {
			case <-p.Exited:
				t.Fatalf("%v exited before it queued on the lock:\n%s", p.Cmd.Args, p.Output.String())
			default:
			}
		}
		return migrateRead[int](t, db, `select count(*) from pg_stat_activity where datname = current_database()
			and `+lockwaittest.WaitingOn(kind)+` and query like $1`, query) == count
	})
}

func holdReleaseAssetLock(t *testing.T, db *store.Store) func() {
	t.Helper()
	ctx := testwait.Context(t)
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Release)
	if _, err := conn.Exec(ctx, `select pg_advisory_lock(hashtext('dispatch-dashboard-assets'))`); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if _, err := conn.Exec(ctx, `select pg_advisory_unlock(hashtext('dispatch-dashboard-assets'))`); err != nil {
			t.Fatal(err)
		}
	}
}

// killWaitingMigrate kills a migrate whose statement waits for the transaction of holder, and ends the backend that it leaves,
// which PostgreSQL may keep until the wait is over.
func killWaitingMigrate(t *testing.T, db *store.Store, p *cmdtest.Process, holder int32, query string) {
	t.Helper()
	ctx := testwait.Context(t)
	var blockedPID int32
	var blockedStart string
	if err := db.Pool.QueryRow(ctx, `
		select pid, backend_start::text from pg_stat_activity
		where datname = current_database() and $1 = any(pg_blocking_pids(pid))
			and `+lockwaittest.WaitingOn("transactionid")+`
			and query like $2`, holder, query).Scan(&blockedPID, &blockedStart); err != nil {
		t.Fatalf("identify the backend of the migrate that waits on the held rows: %v", err)
	}
	if err := p.Cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	releaseProcessExit(t, p, -1)
	backendGone := func() bool {
		return migrateRead[bool](t, db, `
			select not exists (select from pg_stat_activity
				where datname = current_database() and pid = $1 and backend_start::text = $2)`, blockedPID, blockedStart)
	}
	if backendGone() {
		t.Logf("the killed migrate's backend %d (%s) ended without termination while the lock held", blockedPID, blockedStart)
		return
	}
	t.Logf("the killed migrate's backend %d (%s) still stood while the lock held; requesting termination", blockedPID, blockedStart)
	migrateSQL(t, db, `
		select pg_terminate_backend(pid) from pg_stat_activity
		where datname = current_database() and pid = $1 and backend_start::text = $2`, blockedPID, blockedStart)
	testwait.Eventually(t, "the killed migrate's blocked database backend to end before unlock", backendGone)
}

// TestAMigrateKilledWhileItCopiesWhatMessagesKnowGoesOnWhereItStopped: the key fill has not begun, so every post waits for its
// keys. The first migrate dies after a whole batch, before it has written a row of the next one, and the second when it has
// written a batch and not committed it. A batch stands whole or not at all, no post is written twice, and the receipt comes
// with the last one.
func TestAMigrateKilledWhileItCopiesWhatMessagesKnowGoesOnWhereItStopped(t *testing.T) {
	t.Parallel()
	const batch, posts = store.MovedPostWritersBatch, 2*store.MovedPostWritersBatch + 10
	db := storetest.Open(t)
	ctx := testwait.Context(t)
	for _, statement := range []string{
		`alter table messages disable trigger write_comment_of_message`,
		`insert into messages (author, body, target, created_at) select '{"kind":"user","id":"carol"}', 'Words.', 'session:an-agent', now() - interval '1 hour' + n * interval '1 second'
			from generate_series(1, ` + strconv.Itoa(posts) + `) n`,
		`create table test_written (id uuid not null)`,
		`create function test_note_written() returns trigger language plpgsql as $$ begin insert into test_written values (new.id); return null; end $$`,
		`create trigger test_note_written after update on comments for each row execute function test_note_written()`,
	} {
		migrateSQL(t, db, statement)
	}
	if err := storetest.RunScript(ctx, db.Pool, `begin; set local session_replication_role = replica;
		insert into comments (id, author, body, created_at, direct_session_id) select id, author, body, created_at, 'an-agent' from messages; commit`); err != nil {
		t.Fatal(err)
	}
	if waiting := migrateRead[int](t, db, `select count(*) from messages where project_key is null and owner is null and writer_person = 'carol'`); waiting != posts {
		t.Fatalf("%d messages know their writer and wait for their keys, want all %d", waiting, posts)
	}
	require := func(when string, written int, whole bool) {
		t.Helper()
		got := migrateRead[string](t, db, `select format('%s writes of %s posts, %s posts lack their writer, the pass ended %s, receipts %s',
			(select count(*) from test_written), (select count(distinct id) from test_written), (select count(*) from comments where writer_person is distinct from 'carol'),
			exists (select from key_fills where table_name = 'moved_post_writers' and done_at is not null), (select count(*) from release_pass_receipts where pass = 'moved-post-writers-copy'))`)
		receipts, ended := 0, "f"
		if whole {
			receipts, ended = 1, "t"
		}
		if want := fmt.Sprintf("%d writes of %d posts, %d posts lack their writer, the pass ended %s, receipts %d", written, written, posts-written, ended, receipts); got != want {
			t.Fatalf("%s: %s, want %s", when, got, want)
		}
	}
	require("before the first migrate", 0, false)
	env := migrateEnv(t, db.Pool.Config().ConnString())
	for _, stop := range []struct{ when, holds, waits string }{
		{"between two batches", `select from comments where id = (select id from comments order by created_at, id offset ` + strconv.Itoa(batch) + ` limit 1) for update`, "%select post.id, post.created_at from public.comments post%"},
		{"inside a batch", `select from key_fills where table_name = 'direct_posts' for update`, "%update public.key_fills set next_block = 0%"},
	} {
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, stop.holds); err != nil {
			t.Fatal(err)
		}
		p := startReleaseCommand(t, env, "migrate")
		waitForReleaseLock(t, db, "transactionid", stop.waits, 1, p)
		killWaitingMigrate(t, db, p, int32(storetest.ConnOf(tx).PgConn().PID()), stop.waits)
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		require("after the migrate that was killed "+stop.when, batch, false)
	}
	releaseResult(t, env, 0, "", "migrate")
	require("after the migrate that went on", posts, true)
	releaseResult(t, env, 0, "", "migrate")
	require("after one migrate more", posts, true)
}

// TestAMigrateGoesOnPastAPostThatMeetsItsTimeLimit: on a busy database a batch of the pass can meet the time limit of its statement.
// The pass then takes smaller ones, down to a single post. Where that one meets the limit as well, the pass stops and the
// release goes on: migrate ends well, nothing is missing for the server, and no receipt says that all is brought. The next
// migrate finds the rest.
func TestAMigrateGoesOnPastAPostThatMeetsItsTimeLimit(t *testing.T) {
	t.Parallel()
	const posts, held = store.MovedPostWritersBatch + 10, 30
	db := storetest.Open(t)
	ctx := testwait.Context(t)
	migrateSQL(t, db, `alter table messages disable trigger write_comment_of_message`)
	migrateSQL(t, db, `insert into messages (author, body, target, created_at) select '{"kind":"user","id":"carol"}', 'Words.', 'session:an-agent', now() - interval '1 hour' + n * interval '1 second'
		from generate_series(1, `+strconv.Itoa(posts)+`) n`)
	if err := storetest.RunScript(ctx, db.Pool, `begin; set local session_replication_role = replica;
		insert into comments (id, author, body, created_at, direct_session_id) select id, author, body, created_at, 'an-agent' from messages; commit`); err != nil {
		t.Fatal(err)
	}
	migrateSQL(t, db, `create function test_slow_post() returns trigger language plpgsql as $$ begin
		raise exception 'canceling statement due to statement timeout' using errcode = 'query_canceled'; end $$`)
	migrateSQL(t, db, `create table test_held as select id from comments order by created_at offset `+strconv.Itoa(held-1)+` limit 1`)
	migrateSQL(t, db, `create function test_is_held(post uuid) returns boolean language sql stable as $$ select exists (select from test_held where id = post) $$`)
	migrateSQL(t, db, `create trigger test_slow_post before update on comments for each row when (test_is_held(new.id)) execute function test_slow_post()`)
	stands := func(when string, brought int, whole bool) {
		t.Helper()
		got := migrateRead[string](t, db, `select format('%s posts say who wrote them, the row is open %s, receipts %s', (select count(*) from comments where writer_person = 'carol'),
			exists (select from key_fills where table_name = 'moved_post_writers' and done_at is null), (select count(*) from release_pass_receipts where pass = 'moved-post-writers-copy'))`)
		open, receipts := "t", 0
		if whole {
			open, receipts = "f", 1
		}
		if want := fmt.Sprintf("%d posts say who wrote them, the row is open %s, receipts %d", brought, open, receipts); got != want {
			t.Fatalf("%s: %s, want %s", when, got, want)
		}
	}
	env := migrateEnv(t, db.Pool.Config().ConnString())
	releaseResult(t, env, 0, "comment "+migrateRead[string](t, db, `select id::text from test_held`), "migrate")
	stands("after the migrate that met the limit", held-1, false)
	releaseWaitSnapshot(t, env, 0, "")
	migrateSQL(t, db, `drop trigger test_slow_post on comments`)
	said := releaseResult(t, env, 0, "the pass has its receipt", "migrate")
	if !strings.Contains(said, "moved-post-writers-copy") {
		t.Errorf("the migrate that ends the pass does not name it:\n%s", said)
	}
	stands("after the next migrate", posts, true)
}

// TestMigrateCopiesThePlacesInTheQueueOnce: the triggers bring each later write to its attempt, so one run of the copy is
// enough for every build, and a receipt of any build lets a server serve.
func TestMigrateCopiesThePlacesInTheQueueOnce(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := migrateEnv(t, db.Pool.Config().ConnString())
	migrateSQL(t, db, migrateProject)
	storedBefore := func(post string) {
		t.Helper()
		migrateSQL(t, db, fmt.Sprintf(`
			insert into comments (id, issue_key, author, body) values ('%[1]s', 'REL-1', '{"kind":"session","id":"old"}', 'For one agent.');
			insert into comment_deliveries (comment_id, target, attempt, delivery, state) values ('%[1]s', 'session:one', 1, 'aside', 'pending');
			alter table delivery_intents disable trigger delivery_intents_to_attempt;
			insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id)
				values ('comment', '%[1]s', 'session:one', 1, 'one', 'mention', 'aside', 'key of %[1]s');
			alter table delivery_intents enable trigger delivery_intents_to_attempt`, post))
	}
	requireKey := func(when, post, want string) {
		t.Helper()
		if got := migrateRead[string](t, db, `select coalesce(send_key, '') from comment_deliveries where comment_id = $1`, post); got != want {
			t.Errorf("%s: the attempt holds the key %q, want %q", when, got, want)
		}
	}
	const first, second = "00000000-0000-4000-8000-000000000011", "00000000-0000-4000-8000-000000000012"
	storedBefore(first)
	releaseResult(t, env, 0, `"pass":"attempt-sends-copy"`, "migrate")
	requireKey("after the first migrate", first, "key of "+first)

	storedBefore(second)
	migrateSQL(t, db, `update release_pass_receipts set build = 'the-release-before' where pass = 'attempt-sends-copy'`)
	releaseWaitSnapshot(t, env, 0, "")
	releaseResult(t, env, 0, "", "migrate")
	requireKey("after a migrate that found the receipt of another build", second, "")

	migrateSQL(t, db, `delete from release_pass_receipts where pass = 'attempt-sends-copy'`)
	releaseWaitSnapshot(t, env, 1, "pass attempt-sends-copy")
	releaseResult(t, env, 0, "", "migrate")
	requireKey("after a migrate without a receipt", second, "key of "+second)
}

const repairPlant = `
	insert into issues (key, project_key, number, title, status, parent_key, created_by, rank)
	values ('REL-2', 'REL', 2, 'An open child', 'todo', 'REL-1', '{"kind":"session","id":"old"}', 'V');
	update issues set status = 'done', closed_at = now() where key = 'REL-1';
	with ask as (
		insert into asks (issue_key, author, question, state, resolution)
		values ('REL-1', '{"kind":"session","id":"old"}', 'Still needed?', 'resolved', jsonb_build_object(
			'kind', 'withdrawn', 'reason', 'Withdrawn by the close of REL-1.',
			'actor', jsonb_build_object('kind', 'user', 'id', 'operator@example.com'), 'at', now()))
		returning id, issue_key, author, question, resolution
	), bumped as (
		update issues set last_seq = last_seq + 2, last_event_at = now(), last_event_at_seq = last_seq + 2
		where key = 'REL-1' returning last_seq
	)
	insert into events (issue_key, seq, type, actor, payload, notify)
	select ask.issue_key, bumped.last_seq - 1, 'ask.opened', ask.author, jsonb_build_object('id', ask.id,
		'issue_key', ask.issue_key, 'author', ask.author, 'question', ask.question, 'state', 'open'), false
	from ask, bumped
	union all
	select ask.issue_key, bumped.last_seq, 'ask.resolved', ask.resolution->'actor', jsonb_build_object('id', ask.id,
		'issue_key', ask.issue_key, 'author', ask.author, 'question', ask.question, 'state', 'resolved',
		'resolution', ask.resolution), false
	from ask, bumped;`

var (
	parentStatusRepairFinished    = logLine("dispatch: parent status repair finished")
	parentStatusRepairReopenedOne = parentStatusRepairFinished.with("reopened", "1", "failed", "0")
)

func requireOneParentReopened(t *testing.T, output string) {
	t.Helper()
	if !parentStatusRepairReopenedOne.in(output) {
		t.Fatalf("migrate logged no line of %s:\n%s", parentStatusRepairReopenedOne, output)
	}
}

func TestMigrateRepairsTheParentStatusesOnEveryRun(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := migrateEnv(t, db.Pool.Config().ConnString())
	listRepairProject(t, db, env)
	migrateSQL(t, db, repairPlant)
	requireOneParentReopened(t, releaseResult(t, env, 0, "", "migrate"))
	requireReleaseIssues(t, db, map[string]string{"REL-1": "in_progress -", "REL-2": "todo REL-1"})
	requireRepairBootComments(t, db, "REL-1")
	if got := migrateRead[string](t, db, `select state from asks where issue_key = 'REL-1'`); got != "open" {
		t.Errorf("the ask that REL-1's close withdrew is %s after migrate, want it open again", got)
	}
	receipt := `select count(*) from release_pass_receipts where pass = 'parent-status-repair'`
	if got := migrateRead[int](t, db, receipt); got != 1 {
		t.Fatalf("parent status repair receipts = %d after migrate, want 1", got)
	}
	releaseResult(t, env, 0, "", "migrate", "wait")

	migrateSQL(t, db, `
		insert into issues (key, project_key, number, title, status, parent_key, created_by, rank)
		values ('REL-3', 'REL', 3, 'A later open child', 'todo', 'REL-2', '{"kind":"session","id":"old"}', 'W');
		update issues set status = 'done', closed_at = now() where key = 'REL-2';`)
	requireOneParentReopened(t, releaseResult(t, env, 0, "", "migrate"))
	requireReleaseIssues(t, db, map[string]string{"REL-1": "in_progress -", "REL-2": "in_progress REL-1", "REL-3": "todo REL-2"})
	requireRepairBootComments(t, db, "REL-1", "REL-2")
	if got := migrateRead[int](t, db, receipt); got != 1 {
		t.Errorf("parent status repair receipts = %d after the second migrate, want 1", got)
	}
}

func TestMigrateRecordsNoParentStatusReceiptWhenAReopenFails(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := migrateEnv(t, db.Pool.Config().ConnString())
	listRepairProject(t, db, env)
	migrateSQL(t, db, repairPlant)
	migrateRefuseWrite(t, db, "issues", "update", "new.key = 'REL-1'")
	if out := releaseResult(t, env, 1, "parent-status-repair", "migrate"); !strings.Contains(out, "test refused the write") {
		t.Errorf("migrate failed the repair for another cause than the refused update of REL-1:\n%s", out)
	}
	if got := migrateRead[int](t, db, `select count(*) from release_pass_receipts where pass = 'parent-status-repair'`); got != 0 {
		t.Errorf("parent status repair receipts = %d after a migrate whose reopen failed, want none", got)
	}
	if got := migrateRead[string](t, db, `select status from issues where key = 'REL-1'`); got != "done" {
		t.Errorf("REL-1 is %s after a migrate whose reopen failed, want it still done", got)
	}
}

func TestTwoMigrateRunsAtOnceRepairEachParentOnce(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := migrateEnv(t, db.Pool.Config().ConnString())
	listRepairProject(t, db, env)
	migrateSQL(t, db, repairPlant)
	ctx := testwait.Context(t)
	hold, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback(ctx) }()
	var holder int32
	if err := hold.QueryRow(ctx, `select pg_backend_pid() from issues where key = 'REL-1' for no key update`).Scan(&holder); err != nil {
		t.Fatalf("hold REL-1's row: %v", err)
	}
	first := startReleaseCommand(t, env, "migrate")
	second := startReleaseCommand(t, env, "migrate")
	testwait.Eventually(t, "one run's reopen to wait on REL-1's row and the other's on its owner lock", func() bool {
		for _, p := range []*cmdtest.Process{first, second} {
			select {
			case <-p.Exited:
				t.Fatalf("%v exited while the test held REL-1's row:\n%s", p.Cmd.Args, p.Output.String())
			default:
			}
		}
		return migrateRead[bool](t, db, `
			with row_wait as (
				select pid from pg_stat_activity
				where datname = current_database() and $1 = any(pg_blocking_pids(pid))
				  and `+lockwaittest.WaitingOn("transactionid")+`
			)
			select exists (select from row_wait) and exists (
				select from pg_stat_activity
				where datname = current_database()
				  and exists (select from row_wait w where w.pid = any(pg_blocking_pids(pg_stat_activity.pid)))
				  and `+lockwaittest.WaitingOn("advisory")+`)`, holder)
	})
	if err := hold.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	releaseProcessExit(t, first, 0)
	releaseProcessExit(t, second, 0)
	requireReleaseIssues(t, db, map[string]string{"REL-1": "in_progress -", "REL-2": "todo REL-1"})
	requireRepairBootComments(t, db, "REL-1")
	var lines []string
	for _, p := range []*cmdtest.Process{first, second} {
		for _, line := range dispatchlog.ServerLines(p.Output.String()) {
			if parentStatusRepairFinished.holds(line) {
				reopened, _ := line.Field("reopened")
				failed, _ := line.Field("failed")
				lines = append(lines, "reopened="+reopened+" failed="+failed)
			}
		}
	}
	if slices.Sort(lines); !slices.Equal(lines, []string{"reopened=0 failed=0", "reopened=1 failed=0"}) {
		t.Errorf("the two runs' repairs ended %q, want one that reopened REL-1 and one that reopened nothing", lines)
	}
}

func requireReleaseIssues(t *testing.T, db *store.Store, want map[string]string) {
	t.Helper()
	got := migrateRead[map[string]string](t, db, `select jsonb_object_agg(key, status || ' ' || coalesce(parent_key, '-')) from issues`)
	if !maps.Equal(got, want) {
		t.Errorf("the issues are %v, want %v", got, want)
	}
}

func TestMigrateWaitWaitsForTheAssetsAfterTheDDLThenExitsZero(t *testing.T) {
	t.Parallel()
	dsn := storetest.Empty(t)
	db := openReleaseDB(t, dsn)
	env := migrateEnv(t, dsn)
	unlock := holdReleaseAssetLock(t, db)
	migrate := startReleaseCommand(t, env, "migrate")
	waitForReleaseLock(t, db, "advisory", "%pg_advisory_xact_lock_shared%", 1, migrate)
	migrateEmbeddedVersions(t, db)
	inserted := witnessServerProcessInserts(t, db)
	releaseWaitSnapshot(t, env, 1, "assets")
	env["DATABASE_URL"] = releaseDSN(t, dsn, "application_name", "release-wait")
	wait := startReleaseCommand(t, env, "migrate", "wait", "--timeout", testwait.PastTheRun.String())
	testwait.Eventually(t, "migrate wait to read assets before release", func() bool {
		select {
		case <-wait.Exited:
			t.Fatalf("migrate wait exited before publication: %s", wait.Output.String())
		default:
		}
		return migrateRead[bool](t, db, `select exists(select 1 from pg_stat_activity
			where datname=current_database() and application_name='release-wait' and query = 'rollback')`)
	})
	unlock()
	releaseProcessExit(t, migrate, 0)
	releaseProcessExit(t, wait, 0)
	if n := migrateRead[int](t, db, `select count(*) from server_processes`); n != 0 {
		t.Errorf("server_processes = %d, want zero", n)
	}
	if n := inserted(); n != 0 {
		t.Errorf("migrate inserted %d server_processes rows, want zero", n)
	}
}

func TestMigrateWaitNamesEveryMissingPrerequisite(t *testing.T) {
	t.Parallel()
	t.Run("database unreachable", func(t *testing.T) {
		dsn := "postgres://dispatch@" + testport.Refused(t) + "/dispatch?sslmode=disable"
		releaseResult(t, migrateEnv(t, dsn), 1, "missing database", "migrate", "wait", "--timeout", "250ms")
	})
	versions, err := store.EmbeddedVersions()
	if err != nil {
		t.Fatal(err)
	}
	middle := versions[len(versions)/2]
	missingMigration := "migration " + strings.TrimSuffix(middle.Name, ".up.sql")
	rows := []struct{ sql, missing string }{{fmt.Sprintf(`delete from schema_migrations where version = %d`, middle.Version), missingMigration}}
	for _, pass := range releasePasses {
		row := releasePassFixtureFor(t, pass.Name)
		rows = append(rows, struct{ sql, missing string }{row.change, row.missing})
	}
	for i := range len(rows) + 1 {
		all := i == len(rows)
		name := "all"
		if !all {
			name = rows[i].missing
		}
		t.Run(name, func(t *testing.T) {
			env := migrateEnv(t, "")
			env["DISPATCH_PARENT_STATUS_RULE_PROJECTS"] = "REL"
			db := storetest.OpenBuilt(t, storetest.Built{
				Key: "migrate wait with all prerequisites",
				Build: func(ctx context.Context, dsn string) error {
					db, err := store.Open(ctx, dsn)
					if err != nil {
						return err
					}
					defer db.Pool.Close()
					env["DATABASE_URL"] = dsn
					listRepairProject(t, db, env)
					releaseResult(t, env, 0, "", "migrate")
					return nil
				},
			})
			env["DATABASE_URL"] = db.Pool.Config().ConnString()
			for j, row := range rows {
				if all || i == j {
					migrateSQL(t, db, row.sql)
				}
			}
			text := releaseWaitSnapshot(t, env, 1, "")
			for j, row := range rows {
				if got, want := strings.Contains(text, row.missing), all || i == j; got != want {
					t.Errorf("output names %q = %t, want %t:\n%s", row.missing, got, want, text)
				}
			}
		})
	}
}

func TestMigrateNamesASettingItDoesNotKnowAtWarnAndGoesOn(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := migrateEnv(t, db.Pool.Config().ConnString())
	const unknown, value = "DISPATCH_SET_AHEAD_OF_ITS_RELEASE", "a-value-migrate-never-prints"
	env[unknown] = value
	code, out, errOut := runReleaseCommand(t, env, "migrate")
	if code != 0 {
		t.Fatalf("migrate with %s set: exit %d, want 0:\n%s%s", unknown, code, out, errOut)
	}
	warned := 0
	for _, line := range dispatchlog.ServerLines(errOut) {
		if migrateGoesOnPast.with("setting", unknown).holds(line) {
			warned++
		}
	}
	if warned != 1 {
		t.Errorf("migrate named %s at WARN %d times, want once:\n%s", unknown, warned, errOut)
	}
	if strings.Contains(out+errOut, value) {
		t.Errorf("migrate printed the value of a setting it does not know:\n%s%s", out, errOut)
	}
	wait := maps.Clone(env)
	delete(wait, unknown)
	releaseWaitSnapshot(t, wait, 0, "")
	requireConfigCheck(t, env, 1, unknown+": unknown")
}

func TestMigrateEndsOnARemovedOrInvalidSettingBeforeItOpensTheDatabase(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	database := "postgres://" + strings.TrimPrefix(peer.URL, "http://") + "/dispatch"
	for _, row := range []struct{ name, value, class string }{
		{removedSettings[0].Name, "a-removed-value", "removed"},
		{"DISPATCH_MAX_DOC_CONNECTIONS", "not-a-count", "invalid"},
	} {
		t.Run(row.class, func(t *testing.T) {
			env := migrateEnv(t, database)
			env[row.name] = row.value
			code, out, errOut := runReleaseCommand(t, env, "migrate")
			if code != 1 || !strings.Contains(errOut, row.name+": "+row.class) {
				t.Errorf("migrate with a %s setting: exit %d, stdout %q, stderr %q; want exit 1 naming %s: %s", row.class, code, out, errOut, row.name, row.class)
			}
			if strings.Contains(out+errOut, row.value) {
				t.Errorf("migrate printed the value of a %s setting:\n%s%s", row.class, out, errOut)
			}
			requireConfigCheck(t, env, 1, row.name+": "+row.class)
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("migrate with a removed or an invalid setting made %d connections to its database, want none", n)
	}
}
