//go:build testhooks

package store

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheEmptiedDropsRunWhereTheirFirstTextsRanAndWhereTheyDidNot boots the build that takes the deletion back on a
// database that ran the four first texts, as staging did, and on one that ran none, as production.
func TestTheEmptiedDropsRunWhereTheirFirstTextsRanAndWhereTheyDidNot(t *testing.T) {
	t.Parallel()
	const before, last = 20270101142000, 20270101142006
	const marks = "project_role_holder_marks"
	const standing = `select count(*)::text from unnest(array['repo_projects', 'project_role_holder_marks', 'ci_loss_interior_scan',
		'merge_bot_runner_events', 'merge_bot_runner_events_parked', 'merge_bot_runner_event_positions', 'merge_bot_runner_event_failures']) name
		where to_regclass('public.' || name) is not null`
	first, err := filepath.Glob("testdata/taken_back/*.up.sql")
	if err != nil || len(first) != 4 {
		t.Fatalf("the first texts are %v (%v), want 4 files", first, err)
	}
	seeded := func(t *testing.T) *Store {
		database := openMigratedTestStore(t, before)
		contentWant(t, database, standing, "7")
		changeRow(t, database, `insert into projects (key, name, default_assignee) values ('ALPHA', 'Alpha', 'alice@d.example')`)
		changeRow(t, database, `insert into repo_projects (repo, project, created_by) values ('org/repo', 'ALPHA', '{"kind":"user","id":"alice"}')`)
		return database
	}
	boots := func(t *testing.T, database *Store, tables string) {
		ctx := testwait.Context(t)
		if err := database.Migrate(ctx); err != nil {
			t.Fatalf("the build that takes the deletion back: %v", err)
		}
		contentWant(t, database, standing, tables)
		check, err := CheckVersions(ctx, database.Pool.Config().ConnString())
		if err != nil || !check.OK() || len(check.Pending) != 0 {
			t.Fatalf("its version check: ok %t, pending %v, without a file %v, refused %v (%v)", check.OK(), check.Pending, check.NoFile, check.Refusals, err)
		}
		steps := slices.DeleteFunc(RowSecurityClasses.keyFills(), func(fill keyFill) bool { return fill.table != marks })
		if len(steps) != 1 {
			t.Fatalf("its key fill has %d steps over %s, want 1", len(steps), marks)
		}
		if err := database.fillKeys(ctx, discardLog, RowSecurityClasses, steps); err != nil {
			t.Fatalf("its key fill over %s: %v", marks, err)
		}
		contentWant(t, database, `select coalesce(stopped_because, 'none') from key_fill_control`, "none")
	}

	t.Run("the first texts ran", func(t *testing.T) {
		ctx := testwait.Context(t)
		database := seeded(t)
		set := migrationsThrough(t, last)
		for _, file := range first {
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			name := "migrations/" + filepath.Base(file)
			if set[name] == nil || strings.Contains(string(set[name].Data), "lock table") || string(set[name].Data) == string(data) {
				t.Fatalf("this build's %s is not emptied", name)
			}
			set[name].Data = data
		}
		if err := database.MigrateSet(ctx, set); err != nil {
			t.Fatalf("the first texts: %v", err)
		}
		contentWant(t, database, standing, "0")

		shipped, err := pgmigrate.Load(migrationFiles, "migrations")
		if err != nil {
			t.Fatal(err)
		}
		without := slices.DeleteFunc(slices.Clone(shipped), func(m pgmigrate.Migration) bool {
			return slices.ContainsFunc(first, func(file string) bool { return filepath.Base(file) == m.Name })
		})
		conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(ctx)
		control, err := pgmigrate.CheckVersions(ctx, conn, without, versionTable)
		if err != nil || control.OK() || len(control.NoFile) != 4 {
			t.Fatalf("control: a build without the four files: ok %t, without a file %v (%v)", control.OK(), control.NoFile, err)
		}
		boots(t, database, "0")
	})
	t.Run("the first texts did not run", func(t *testing.T) {
		database := seeded(t)
		boots(t, database, "7")
		contentWant(t, database, `select string_agg(repo || ' ' || project, ',') from repo_projects`, "org/repo ALPHA")
	})
}
