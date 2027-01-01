//go:build testhooks

package main

import (
	"errors"
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestMigrateBreaksAFileOffOnceASaveHasWaitedThreeSeconds(t *testing.T) {
	t.Parallel()
	const version, name = 29991231000001, "29991231000001_held_t.up.sql"
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	tableWithRows(t, database, "held_t")
	files := os.DirFS(extraMigrations(t, map[string]string{name: "alter table held_t add column v integer;\nselect pg_sleep(20);\n"}))
	migrated, err := store.Open(ctx, databaseURLOf(t, database), append(migrationOptions(), store.WithExtraMigrations(files))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(migrated.Pool.Close)
	migrated.SetLockingDeadlineForTest(pgmigrate.DeadlineForTest(testwait.GiveUpAt(t)))

	applied := make(chan error, 1)
	go func() { applied <- migrated.Migrate(ctx) }()
	testwait.Until(t, "the file to lock its table", func() (bool, bool) {
		var locked bool
		if err := database.Pool.QueryRow(ctx, "select exists (select 1 from pg_locks where relation = 'held_t'::regclass and mode = 'AccessExclusiveLock' and granted)").Scan(&locked); err != nil {
			t.Fatal(err)
		}
		return locked, locked
	})
	saved := make(chan error, 1)
	go func() {
		_, err := database.Pool.Exec(ctx, "insert into held_t (k) values (11)")
		saved <- err
	}()

	err = testwait.Receive(t, "migrate to end", applied)
	var held *pgmigrate.HeldSavesError
	if !errors.As(err, &held) {
		t.Fatalf("migrate returned %v, want a *pgmigrate.HeldSavesError", err)
	}
	if held.Migration != name || held.Held.Object != "held_t" || held.Held.Waited <= migrationHoldLimit {
		t.Errorf("the error names %s, a wait of %s and %s; want %s, more than %s and held_t", held.Migration, held.Held.Waited, held.Held.Object, name, migrationHoldLimit)
	}
	if err := testwait.Receive(t, "the save to go through", saved); err != nil {
		t.Errorf("the save that waited: %v", err)
	}
	var left int
	if err := database.Pool.QueryRow(ctx, `select (select count(*) from schema_migrations where version = $1)
		+ (select count(*) from pg_attribute where attrelid = 'held_t'::regclass and attname = 'v')`, int64(version)).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Error("the file that was broken off left its version or its column behind")
	}
}
