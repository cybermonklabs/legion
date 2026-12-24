package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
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

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/dashboard"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/logtest"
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

// listRepairProject lists the project REL in DISPATCH_PARENT_STATUS_RULE_PROJECTS, made with
// migrateProject where db has none, so that migrate runs the parent status repair and readiness
// asks for its receipt.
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

func migrateSQL(t *testing.T, db *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := db.Pool.Exec(testwait.Context(t), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func migrateRead[T any](t *testing.T, db *store.Store, sql string, args ...any) T {
	t.Helper()
	var value T
	if err := db.Pool.QueryRow(testwait.Context(t), sql, args...).Scan(&value); err != nil {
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
	return db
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

func migrateEmbeddedVersions(t *testing.T, db *store.Store) {
	t.Helper()
	versions, err := store.EmbeddedVersions()
	if err != nil {
		t.Fatal(err)
	}
	got := migrateRead[[]int](t, db, `select array_agg(version order by version) from schema_migrations`)
	want := make([]int, len(versions))
	for i, version := range versions {
		want[i] = version.Version
	}
	if !slices.Equal(got, want) {
		t.Errorf("schema_migrations = %v, want %v", got, want)
	}
}

//nolint:paralleltest // its migrate wait --timeout 2s must exit 0 within those two seconds, a wall-clock bound load could make a correct product miss.
func TestMigrateAppliesEveryEmbeddedMigrationAndEveryPassThenExitsZero(t *testing.T) {
	dsn := storetest.Empty(t)
	env := migrateEnv(t, dsn)
	id, err := hashReleaseExecutable(cmdtest.Build(t, "envoy-dispatch", serverTag))
	if err != nil {
		t.Fatal(err)
	}
	releaseResult(t, env, 0, id, "migrate")
	migrateEmbeddedVersions(t, openReleaseDB(t, dsn))
	releaseResult(t, env, 0, "", "migrate", "wait", "--timeout", "2s")
}

func TestMigrateWritesNoServerProcessesRowAndAnnouncesNothing(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	env := migrateEnv(t, db.Pool.Config().ConnString())
	env["ENVOY_URL"], env["NATS_URLS"] = peer.URL, "ws://"+strings.TrimPrefix(peer.URL, "http://")
	migrateRefuseWrite(t, db, "server_processes", "insert", "")
	releaseResult(t, env, 0, "", "migrate")
	if n := migrateRead[int](t, db, `select count(*) from server_processes`); n != 0 {
		t.Errorf("server_processes holds %d rows, want zero", n)
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("migrate connected to the NATS or Envoy recorder %d times, want zero", n)
	}
}

// Allow a readiness snapshot to finish even when the test database shares a busy runner.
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
			env["DISPATCH_TEST_HOOKS"], env["DISPATCH_TEST_HOLD_DECISIONS_STEP"] = "1", "1"
			if count > 0 {
				migrateSQL(t, db, migrateProject+`
					insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
					values ('REL-1', 'REL', 'body', 'body.md', 'doc', true, '{"kind":"session","id":"old"}');
					insert into asks (issue_key, author, question, anchor, block_artifact_id)
					select 'REL-1', '{"kind":"session","id":"old"}', 'Outside?',
					jsonb_build_object('artifact_id', 'old-id-' || i, 'mark_id', 'old'), id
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
	env["DISPATCH_TEST_HOOKS"], env["DISPATCH_TEST_HOLD_DECISIONS_STEP"] = "1", "1"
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

// These are the durable conditions readiness reads, with a write each pass must make to restore it.
// Three passes record receipts in one table, so each refuses only its own row (when). The parent
// status repair's row asks for a listed project (listRepairProject).
var undoneReleasePass = map[string]struct{ change, table, verb, when, missing string }{
	readiness.PassMovedPostsCopy:     {`update moved_posts_copy set done = false`, "moved_posts_copy", "update", "", "pass moved-posts-copy"},
	readiness.PassDocumentSearchFill: {`update document_search_backfill set done = false`, "document_search_backfill", "update", "", "pass document-search-fill"},
	readiness.PassSessionTitlesFill:  {`insert into session_titles_backfill default values`, "session_titles_backfill", "delete", "", "pass session-titles-fill"},
	readiness.PassVersionCountsFill:  {`delete from release_pass_receipts where pass = 'version-counts-fill'`, "release_pass_receipts", "insert", "new.pass = 'version-counts-fill'", "pass version-counts-fill"},
	readiness.PassIssueSessionsFill:  {`insert into issue_sessions_fill default values`, "issue_sessions_fill", "delete", "", "pass issue-sessions-fill"},
	readiness.PassDecisionsPhase1:    {`delete from release_pass_receipts where pass = 'decisions-phase-1'`, "release_pass_receipts", "insert", "new.pass = 'decisions-phase-1'", "pass decisions-phase-1"},
	readiness.PassParentStatusRepair: {`delete from release_pass_receipts where pass = 'parent-status-repair'`, "release_pass_receipts", "insert", "new.pass = 'parent-status-repair'", "pass parent-status-repair"},
	readiness.PassProjectOwners:      {migrateOwnerless, "projects", "update", "", "pass project-owners"},
	readiness.PassDashboardAssets:    {`delete from dashboard_builds`, "dashboard_build_assets", "insert", "", "assets"},
}

// migrateRefuseWrite makes every verb on table fail, or only those whose row meets when.
func migrateRefuseWrite(t *testing.T, db *store.Store, table, verb, when string) {
	t.Helper()
	if when != "" {
		when = "when (" + when + ") "
	}
	migrateSQL(t, db, `create or replace function refuse_migrate_write() returns trigger language plpgsql as $$
		begin raise exception 'test refused the write'; end $$;`+
		fmt.Sprintf(`create trigger refuse_migrate_write before %s on %s for each row %sexecute function refuse_migrate_write()`, verb, table, when))
}

//nolint:paralleltest // each row's migrate wait --timeout releaseTestTimeout must read readiness within those 1500 ms to name its undone pass, a wall-clock bound load could break: a wait that reads nothing in time names only the database.
func TestMigrateExitsNonZeroWhenARequiredPassFails(t *testing.T) {
	for _, pass := range releasePasses {
		t.Run(pass.Name, func(t *testing.T) {
			row, ok := undoneReleasePass[pass.Name]
			if !ok {
				t.Fatal("no failing write staged for this pass")
			}
			db := storetest.Open(t)
			migrateSQL(t, db, migrateProject)
			env := migrateEnv(t, db.Pool.Config().ConnString())
			listRepairProject(t, db, env)
			releaseResult(t, env, 0, "", "migrate")
			migrateSQL(t, db, row.change)
			migrateRefuseWrite(t, db, row.table, row.verb, row.when)
			text := releaseResult(t, env, 1, pass.Name, "migrate")
			if !strings.Contains(text, "test refused the write") {
				t.Fatalf("the pass failed before the staged trigger: %s", text)
			}
			releaseResult(t, env, 1, row.missing, "migrate", "wait", "--timeout", releaseTestTimeout)
		})
	}
}

//nolint:paralleltest // its migrate wait --timeout releaseTestTimeout must read readiness within those 1500 ms to name the missing assets, a wall-clock bound load could break: a wait that reads nothing in time names only the database.
func TestMigrateExitsNonZeroWhenThePublishFails(t *testing.T) {
	db := storetest.Open(t)
	env := migrateEnv(t, db.Pool.Config().ConnString())
	migrateRefuseWrite(t, db, "dashboard_builds", "insert", "")
	releaseResult(t, env, 1, "dashboard-assets", "migrate")
	releaseResult(t, env, 1, "assets", "migrate", "wait", "--timeout", releaseTestTimeout)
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

//nolint:paralleltest // its migrate wait --timeout 2s must exit 0 within those two seconds, a wall-clock bound load could make a correct product miss.
func TestMigrateExitsNonZeroWhenThePruneFails(t *testing.T) {
	db := storetest.Open(t)
	env := migrateEnv(t, db.Pool.Config().ConnString())
	seedOldReleaseAssets(t, db)
	migrateRefuseWrite(t, db, "dashboard_builds", "delete", "")
	releaseResult(t, env, 1, "prune dashboard builds", "migrate")
	requireReleasedAssets(t, db, env["DISPATCH_WEB_DIST"])
	releaseResult(t, env, 0, "", "migrate", "wait", "--timeout", "2s")
	migrateSQL(t, db, `drop trigger refuse_migrate_write on dashboard_builds`)
	releaseResult(t, env, 0, "", "migrate")
	if n := migrateRead[int](t, db, `select count(*) from dashboard_builds`); n != dashboard.KeepNewest {
		t.Errorf("second migrate left %d builds, want %d", n, dashboard.KeepNewest)
	}
}

// Over the state a rollback leaves, text_trees a plain table while schema_migrations records the
// migrations that partition it, the migrations run nothing and no partition can be attached. The
// step fails naming the recovery as written, so no pod of this build starts, and it leaves the
// table as it is.
func TestMigrateRefusesATextTreesARollbackLeftPlain(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	migrateSQL(t, db, `drop table public.text_trees`)
	migrateSQL(t, db, `create table public.text_trees (
		sum bytea not null, mode smallint not null, version integer not null, tree bytea not null,
		created_at timestamptz not null default now(), primary key (sum, mode, version))`)
	out := releaseResult(t, migrateEnv(t, db.Pool.Config().ConnString()), 1, store.TextTreesRecoveryCommand, "migrate")
	if !strings.Contains(out, "migrate: text_trees is not partitioned") {
		t.Errorf("migrate did not name the refusal:\n%s", out)
	}
	if kind := migrateRead[string](t, db, `select relkind::text from pg_class where oid = 'public.text_trees'::regclass`); kind != "r" {
		t.Errorf("text_trees is of kind %q after the refused step, want the plain table r", kind)
	}
}

// The step makes the partition of text_trees for this build's display-tree version, so its pods
// find it attached when they first serve.
func TestMigrateAttachesThisBuildsTextTreePartition(t *testing.T) {
	t.Parallel()
	dsn := storetest.Empty(t)
	releaseResult(t, migrateEnv(t, dsn), 0, "", "migrate")
	if version := pmdoc.DisplayTreeVersionNow(); !textTreePartitionOf(t, openReleaseDB(t, dsn), version) {
		t.Errorf("text_trees has no attached partition of version %d after migrate", version)
	}
}

// The step gives each project with none its partition of moved_comment_vectors, whose migration
// makes only the default one, so the vector copy of this build's pods writes each project's
// copies into its own partition and no attach moves them out of the default. Where a transaction
// holds the default partition past the attach's lock timeout, the step logs the timeout and exits
// 0, and the project waits for the index pass.
func TestMigrateGivesEachProjectItsMovedCommentVectorPartition(t *testing.T) {
	t.Parallel()
	const attached = `select exists (select from pg_inherits
		where inhparent = 'public.moved_comment_vectors'::regclass
		  and inhrelid = to_regclass(public.moved_comment_vectors_partition_name('REL')))`
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprintf("default partition held=%t", held), func(t *testing.T) {
			t.Parallel()
			db := storetest.Open(t)
			migrateSQL(t, db, migrateProject)
			if migrateRead[bool](t, db, attached) {
				t.Fatal("control: project REL holds its partition of moved_comment_vectors before migrate")
			}
			want := ""
			if held {
				holder, err := db.Pool.Begin(testwait.Context(t))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = holder.Rollback(testwait.Context(t)) }()
				if _, err := holder.Exec(testwait.Context(t), `lock table public.moved_comment_vectors_default in access share mode`); err != nil {
					t.Fatal(err)
				}
				want = "dispatch: moved comment vector partition attach timed out"
			}
			releaseResult(t, migrateEnv(t, db.Pool.Config().ConnString()), 0, want, "migrate")
			if got := migrateRead[bool](t, db, attached); got == held {
				t.Errorf("project REL holds its partition of moved_comment_vectors after migrate: %t, want %t", got, !held)
			}
		})
	}
}

// copiedPostsBase is a database as the base release this one stands on leaves it, migrated through
// its newest migration (storetest.MovedPostsBaseMigration), holding project REL and its issue
// REL-1 (migrateProject).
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
		return database.MigrateThrough(ctx, base)
	})
	migrateSQL(t, db, migrateProject)
	return db
}

// indexBasePost indexes the blocks of message id from the body its row holds, in a transaction of
// its own, as the base's message route does (storetest.IndexBaseMessage).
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

// copiedQueue is the revisions comment_block_texts_owed holds of post, in order.
func copiedQueue(t *testing.T, db *store.Store, post string) []int32 {
	t.Helper()
	return migrateRead[[]int32](t, db, `
		select coalesce(array_agg(revision order by revision), '{}') from comment_block_texts_owed where comment_id = $1`, post)
}

// copiedTexts is how many block texts comment_block_texts records of post at revision.
func copiedTexts(t *testing.T, db *store.Store, post string, revision int) int {
	t.Helper()
	return migrateRead[int](t, db, `
		select count(*) from comment_block_texts where comment_id = $1 and revision = $2`, post, revision)
}

// copiedSecondSection is the text comment_block_texts records of the block at position 3 of post,
// the second section's paragraph, at revision, and nil where it records none.
func copiedSecondSection(t *testing.T, db *store.Store, post string, revision int) *string {
	t.Helper()
	return migrateRead[*string](t, db, `
		select (select t.text from comment_blocks b
		        join comment_block_texts t on t.comment_id = b.comment_id and t.block_id = b.block_id
		        where b.comment_id = $1 and b.position = 3 and t.revision = $2)`, post, revision)
}

// copiedTextsDrainFailed is the start of the line the copy's release pass logs where its drain of
// the copied block texts fails or runs out of its budget (copyMovedPosts).
const copiedTextsDrainFailed = "dispatch: record the block texts the copy queued"

// TestTheMigrateStepDrainsTheCopiedBlockTexts applies this release's migrations over a base
// database holding moved posts the base indexed, so the copy's record starts not done, and runs
// every step of the copy (store.CopyMovedPosts), which queues revision 1 of each post with no text
// recorded and leaves the record not done. Drained: with a base edit of one post after the copy,
// which queues its revision 2, envoy-dispatch migrate exits 0 and logs no failure of the drain,
// each post's revision 1 holds a text for each of its blocks, the edited one's from the body its
// edit kept, the edit's revision 2 stays queued with no text, for release 1's texts arm, and the
// copy is done. The drain's context ended: the copy's release pass (copyMovedPosts) with a budget
// already past returns no error, logs the context's error, leaves revision 1 queued with no text
// for the arm, and marks the copy done. Done with the queue dropped: migrate exits 0, and the test
// server's Postgres log gains no line of a read of the dropped queue.
//
// Production change that fails it: no drain in the pass (no text at revision 1); a drain of every
// queued revision of a post, as the arm drains (the edit's revision 2 is drained); a drain whose
// error fails the pass (the ended context's pass fails); or a pass that drains when the copy is
// already done (the dropped queue's read is logged).
//
//nolint:paralleltest // its second row replaces the process's default logger (logtest.SetDefault).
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
		if err := db.Migrate(testwait.Context(t)); err != nil {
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
			with history as (
				insert into post_body_history (message_id, body, edited_by)
				select id, body, '{"kind":"user","id":"alice"}' from messages where id = $1
			)
			update messages set body = $2, edited_at = now() where id = $1`, edited, strings.Replace(body, "The second section.", edit, 1))
		indexBasePost(t, db, edited)
		if queued := copiedQueue(t, db, edited); !slices.Equal(queued, []int32{1, 2}) {
			t.Fatalf("the base edit after the copy left the revisions %v of its post queued, want 1 and 2", queued)
		}

		output := releaseResult(t, migrateEnv(t, db.Pool.Config().ConnString()), 0, "migrate: completed release build", "migrate")
		if strings.Contains(output, copiedTextsDrainFailed) {
			t.Errorf("migrate logged a failure of the copied texts' drain:\n%s", output)
		}
		for _, id := range []string{kept, edited} {
			live := migrateRead[int](t, db, `select count(*) from comment_blocks where comment_id = $1 and removed_at is null`, id)
			if recorded := copiedTexts(t, db, id, 1); recorded != live {
				t.Errorf("migrate recorded %d texts of %s at revision 1, want one for each of its %d blocks", recorded, id, live)
			}
			if got := copiedSecondSection(t, db, id, 1); got == nil || *got != "The second section." {
				t.Errorf("the second section of %s reads %v at revision 1, want the copied body's text", id, got)
			}
		}
		if queued := copiedQueue(t, db, kept); len(queued) != 0 {
			t.Errorf("after migrate the revisions %v of the unedited post stay queued, want none", queued)
		}
		if queued, recorded := copiedQueue(t, db, edited), copiedTexts(t, db, edited, 2); !slices.Equal(queued, []int32{2}) || recorded != 0 {
			t.Errorf("after migrate the edited post queues the revisions %v and records %d texts at revision 2, want revision 2 left for the arm with no text", queued, recorded)
		}
		if !copyDone(t, db) {
			t.Error("after migrate the copy is not done")
		}
	})
	t.Run("the drain's context ended", func(t *testing.T) {
		db := copied(t, kept)
		logs := &logtest.Recorder{}
		logtest.SetDefault(t, logs)
		if err := copyMovedPosts(testwait.Context(t), db, 0); err != nil {
			t.Fatalf("the copy's release pass with its drain's budget already past: %v, want no error", err)
		}
		var failed []slog.Record
		for _, record := range logs.Records() {
			if record.Level == slog.LevelError && strings.HasPrefix(record.Message, copiedTextsDrainFailed) {
				failed = append(failed, record)
			}
		}
		var cause error
		if len(failed) == 1 {
			failed[0].Attrs(func(attribute slog.Attr) bool {
				if attribute.Key == "error" {
					cause, _ = attribute.Value.Any().(error)
				}
				return cause == nil
			})
		}
		if !errors.Is(cause, context.DeadlineExceeded) {
			t.Errorf("the drain under an ended context logged %d failure lines with the error %v, want one with the context's error", len(failed), cause)
		}
		if queued, recorded := copiedQueue(t, db, kept), copiedTexts(t, db, kept, 1); !slices.Equal(queued, []int32{1}) || recorded != 0 {
			t.Errorf("after the drain under an ended context the post queues the revisions %v and records %d texts, want revision 1 left with no text", queued, recorded)
		}
		if !copyDone(t, db) {
			t.Error("after the pass whose drain gave up the copy is not done")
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

// stepOffCopyPauseKey is the advisory key the copy of TestAStepOffBootRunsTheCopyPassBeforeItListens
// waits on at its first written comment while the test holds it.
const stepOffCopyPauseKey = 7074

// TestAStepOffBootRunsTheCopyPassBeforeItListens starts a step-off process over a database the base
// left holding a message on REL-1, with the copy of the messages' comments held at its first
// written comment (a trigger only the test installs waits there, under the copy's guard, for an
// advisory key the test holds): while it holds, the message has no comment, the process has logged
// no listening line, and a request to its port gets no answer within two seconds. Once the test
// lets the copy go, the process serves, the message has its comment and the copy's record is done.
// Production change that fails it: a boot that listens before its copy pass, so a request reaches
// the process while a moved message has no comment.
func TestAStepOffBootRunsTheCopyPassBeforeItListens(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := copiedPostsBase(t)
	message := migrateRead[string](t, db, `
		insert into messages (issue_key, author, body) values ('REL-1', '{"kind":"user","id":"alice"}', 'A post the base wrote.')
		returning id::text`)
	// The pause waits with no lock_timeout of its own, so the batch's 500 ms does not end it.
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
	// A session lock on a connection of its own: a transaction held open would hold a snapshot,
	// which a concurrent index build of the boot's migrations waits out.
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
	if strings.Contains(p.Output.String(), p.listeningLine()) {
		t.Errorf("the step-off process listened while its copy held:\n%s", p.Output.String())
	}

	if _, err := holder.Exec(ctx, `select pg_advisory_unlock($1)`, stepOffCopyPauseKey); err != nil {
		t.Fatalf("let the copy go: %v", err)
	}
	p.waitHealthy(t)
	if !migrateRead[bool](t, db, `select exists (select from comments where id = $1)`, message) {
		t.Error("the step-off process serves and the base's message has no comment")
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

func seedReleaseFill(t *testing.T, db *store.Store, documents int) {
	t.Helper()
	migrateSQL(t, db, migrateProject)
	migrateSQL(t, db, `with seeded as (
			insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
			select ('00000000-0000-0000-0000-' || lpad(n::text, 12, '0'))::uuid,
			'REL-1', 'REL', 'doc-' || n, 'doc-' || n || '.md', 'doc', false, '{"kind":"session","id":"old"}'
			from generate_series(1, $1::int) n returning id
		)
		insert into artifact_versions (artifact_id, number, created_at, markdown)
		select id, 1, '2026-10-01 UTC', 'The document' from seeded`, documents)
	migrateSQL(t, db, `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select 'REL-1', n, 'comment.created', jsonb_build_object('kind','session','id','ses_' || n,
			'origin', jsonb_build_object('session_title','Title ' || n)), '{}', false, '2026-10-01 UTC'
		from generate_series(1, 2) n`)
	// The events' deferred triggers write titles and issue/session pairs at commit. Clear them
	// only after those triggers have run so both release fills owe their rows.
	migrateSQL(t, db, `delete from session_titles;
		delete from session_titles_backfill;
		insert into session_titles_backfill default values;
		delete from issue_sessions;
		delete from issue_sessions_fill;
		insert into issue_sessions_fill default values;
		update document_search_backfill set artifact_id = '00000000-0000-0000-0000-000000000000', done = false;`)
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
				migrateSQL(t, db, migrateOwnerless+`delete from document_search;`)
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
				`select count(*) = 1 from release_pass_receipts where pass = 'version-counts-fill'`:  true,
				`select count(*) = 1 from release_pass_receipts where pass = 'decisions-phase-1'`:    true,
				`select count(*) = 1 from release_pass_receipts where pass = 'parent-status-repair'`: seeded,
				`select count(*) = 2 from document_search`:                                           seeded,
				`select count(*) = 2 from session_titles`:                                            seeded,
				`select count(*) = 2 from issue_sessions`:                                            seeded,
				`select not exists(select 1 from issue_sessions_fill)`:                               true,
				`select not exists(select 1 from projects where owner is null)`:                      true,
			} {
				if got := migrateRead[bool](t, db, sql); got != want {
					t.Errorf("%s = %t, want %t", sql, got, want)
				}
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

func TestAMigrateKilledAfterACommittedFillBatchEndsAsOneUninterruptedRun(t *testing.T) {
	t.Parallel()
	const documents = store.DocumentSearchFillBatch + 2
	resumed := storetest.Open(t)
	seedReleaseFill(t, resumed, documents)
	// Retain just the last search row. The fill's upsert waits on that row's lock, which
	// cannot affect the first batch (the artifact IDs are in order).
	migrateSQL(t, resumed, `delete from document_search where artifact_id < (select max(artifact_id::text)::uuid from document_search)`)
	ctx := testwait.Context(t)
	tx, err := resumed.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `select artifact_id from document_search for update`); err != nil {
		t.Fatal(err)
	}
	env := migrateEnv(t, resumed.Pool.Config().ConnString())
	p := startReleaseCommand(t, env, "migrate")
	waitForReleaseLock(t, resumed, "transactionid", "%insert into document_search%", 1, p)
	if got := migrateRead[string](t, resumed, `select artifact_id::text from document_search_backfill where not done`); got != "00000000-0000-0000-0000-000000001000" {
		t.Fatalf("first committed fill cursor = %s", got)
	}
	if err := p.Cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	releaseProcessExit(t, p, -1)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	releaseResult(t, env, 0, "", "migrate")
	whole := storetest.Open(t)
	seedReleaseFill(t, whole, documents)
	migrateSQL(t, whole, `delete from document_search where artifact_id < (select max(artifact_id::text)::uuid from document_search)`)
	env["DATABASE_URL"] = whole.Pool.Config().ConnString()
	releaseResult(t, env, 0, "", "migrate")
	for _, sql := range []string{
		`select md5(string_agg(d::text, ',' order by artifact_id)) from document_search d`,
		`select md5(string_agg(d::text, ',' order by artifact_id)) from document_search_backfill d`,
		`select md5(string_agg(s::text, ',' order by session_id)) from session_titles s`,
		`select md5(string_agg(s::text, ',' order by issue_key, session_id)) from issue_sessions s`,
		`select md5(string_agg(version::text, ',' order by version)) from schema_migrations`,
		`select md5(string_agg(pass || build, ',' order by pass, build)) from release_pass_receipts`,
		`select md5(string_agg(build || path, ',' order by build, path)) from dashboard_build_assets`,
	} {
		if got, want := migrateRead[string](t, resumed, sql), migrateRead[string](t, whole, sql); got != want {
			t.Errorf("%s: restarted digest %s differs from uninterrupted digest %s", sql, got, want)
		}
	}
}

// repairPlant is what a process of an older build leaves where the rule holds in REL, over
// migrateProject: REL-1 closed over REL-2, which is open, and the ask its close withdrew. The ask
// has an ask.opened and an ask.resolved event, as one Dispatch wrote has, numbered off REL-1's own
// counter as the broker numbers events: the reopen finds the ask through its events, and its own
// events take the next numbers.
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

// TestMigrateRepairsTheParentStatusesOnEveryRun: migrate reopens a listed issue that an older
// build closed over an open one, through a person's reopen as Dispatch's system actor, which
// comments and restores the ask the close withdrew, and records this build's receipt. A second run
// finds that receipt and repairs again: a process of an older build can close another such issue
// after the first run, and a roll forward to this build must still repair it.
func TestMigrateRepairsTheParentStatusesOnEveryRun(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := migrateEnv(t, db.Pool.Config().ConnString())
	listRepairProject(t, db, env)
	migrateSQL(t, db, repairPlant)
	releaseResult(t, env, 0, "reopened=1 failed=0", "migrate")
	requireReleaseIssues(t, db, map[string]string{"REL-1": "in_progress -", "REL-2": "todo REL-1"})
	requireRepairBootComments(t, db, "REL-1")
	if got := migrateRead[string](t, db, `select state from asks where issue_key = 'REL-1'`); got != "open" {
		t.Errorf("the ask that REL-1's close withdrew is %s after migrate, want it open again", got)
	}
	receipt := `select count(*) from release_pass_receipts where pass = 'parent-status-repair'`
	if got := migrateRead[int](t, db, receipt); got != 1 {
		t.Fatalf("parent status repair receipts = %d after migrate, want 1", got)
	}
	// Wait for the release state, not a single database probe. The test
	// context still bounds the command if the repair never becomes ready.
	releaseResult(t, env, 0, "", "migrate", "wait")

	migrateSQL(t, db, `
		insert into issues (key, project_key, number, title, status, parent_key, created_by, rank)
		values ('REL-3', 'REL', 3, 'A later open child', 'todo', 'REL-2', '{"kind":"session","id":"old"}', 'W');
		update issues set status = 'done', closed_at = now() where key = 'REL-2';`)
	releaseResult(t, env, 0, "reopened=1 failed=0", "migrate")
	requireReleaseIssues(t, db, map[string]string{"REL-1": "in_progress -", "REL-2": "in_progress REL-1", "REL-3": "todo REL-2"})
	requireRepairBootComments(t, db, "REL-1", "REL-2")
	if got := migrateRead[int](t, db, receipt); got != 1 {
		t.Errorf("parent status repair receipts = %d after the second migrate, want 1", got)
	}
}

// TestMigrateRecordsNoParentStatusReceiptWhenAReopenFails: a reopen the repair cannot write fails
// migrate's run with exit 1, naming the pass, and records no receipt, so a step-on process of this
// build is not ready on that run.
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

// TestTwoMigrateRunsAtOnceRepairEachParentOnce: two migrate runs at once over the same plant reopen
// REL-1 once, with one comment of Dispatch's system actor. Both read REL-1 closed: the test holds
// REL-1's row, so one run's reopen waits on it under REL-1's owner lock while the other's waits on
// that lock. Once the row is free the first reopens REL-1, and the second, under the lock, finds it
// open and writes nothing (parentStatusRepair.call's leaves), as migrate's run beside a step-on
// process's once-ready repair does.
func TestTwoMigrateRunsAtOnceRepairEachParentOnce(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := migrateEnv(t, db.Pool.Config().ConnString())
	// The decisions step's first phase takes the owner lock of REL-1, whose ask has no node, so a
	// run waiting there would read REL-1 only after the other run reopened it; held, the only
	// owner lock a run waits on is the reopen's.
	env["DISPATCH_TEST_HOOKS"], env["DISPATCH_TEST_HOLD_DECISIONS_STEP"] = "1", "1"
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
		for line := range strings.Lines(p.Output.String()) {
			if strings.Contains(line, `msg="dispatch: parent status repair finished"`) {
				lines = append(lines, strings.TrimSpace(line[strings.Index(line, "reopened="):]))
			}
		}
	}
	if slices.Sort(lines); !slices.Equal(lines, []string{"reopened=0 failed=0", "reopened=1 failed=0"}) {
		t.Errorf("the two runs' repairs ended %q, want one that reopened REL-1 and one that reopened nothing", lines)
	}
}

// requireReleaseIssues fails t unless db holds each issue as "<status> <parent>", with "-" for no
// parent, as want gives it.
func requireReleaseIssues(t *testing.T, db *store.Store, want map[string]string) {
	t.Helper()
	got := migrateRead[map[string]string](t, db, `select jsonb_object_agg(key, status || ' ' || coalesce(parent_key, '-')) from issues`)
	if !maps.Equal(got, want) {
		t.Errorf("the issues are %v, want %v", got, want)
	}
}

//nolint:paralleltest // its migrate wait --timeout releaseTestTimeout must read readiness within those 1500 ms to name the held assets, a wall-clock bound load could break: a wait that reads nothing in time names only the database.
func TestMigrateWaitWaitsForTheAssetsAfterTheDDLThenExitsZero(t *testing.T) {
	dsn := storetest.Empty(t)
	db := openReleaseDB(t, dsn)
	env := migrateEnv(t, dsn)
	unlock := holdReleaseAssetLock(t, db)
	migrate := startReleaseCommand(t, env, "migrate")
	waitForReleaseLock(t, db, "advisory", "%pg_advisory_xact_lock_shared%", 1, migrate)
	migrateEmbeddedVersions(t, db)
	// A timeout while the lock is held is a negative control: DDL (and all other passes)
	// have completed, but a command that only checks DDL would exit zero here.
	releaseResult(t, env, 1, "assets", "migrate", "wait", "--timeout", releaseTestTimeout)
	env["DATABASE_URL"] = releaseDSN(t, dsn, "application_name", "release-wait")
	wait := startReleaseCommand(t, env, "migrate", "wait", "--timeout", "30s")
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
}

//nolint:paralleltest // each row's migrate wait --timeout releaseTestTimeout must read readiness within those 1500 ms to name exactly its missing prerequisites, a wall-clock bound load could break: a wait that reads nothing in time names only the database.
func TestMigrateWaitTimesOutNamingEveryMissingPrerequisite(t *testing.T) {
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
		row := undoneReleasePass[pass.Name]
		rows = append(rows, struct{ sql, missing string }{row.change, row.missing})
	}
	for i := range len(rows) + 1 {
		all := i == len(rows)
		name := "all"
		if !all {
			name = rows[i].missing
		}
		t.Run(name, func(t *testing.T) {
			db := storetest.Open(t)
			env := migrateEnv(t, db.Pool.Config().ConnString())
			listRepairProject(t, db, env)
			releaseResult(t, env, 0, "", "migrate")
			for j, row := range rows {
				if all || i == j {
					migrateSQL(t, db, row.sql)
				}
			}
			text := releaseResult(t, env, 1, "", "migrate", "wait", "--timeout", releaseTestTimeout)
			for j, row := range rows {
				if got, want := strings.Contains(text, row.missing), all || i == j; got != want {
					t.Errorf("output names %q = %t, want %t:\n%s", row.missing, got, want, text)
				}
			}
		})
	}
}
