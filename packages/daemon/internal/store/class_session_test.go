package store

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/jackc/pgx/v5"
)

func TestTheMigratorCountsItsPooledConnectionInBoot(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := testwait.Context(t)
	locker, err := pgx.ConnectConfig(ctx, store.Pool().Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = locker.Close(context.Background()) })
	lock, err := locker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback(context.Background()) }()
	if err := pg.TakeLock(ctx, lock, pg.KeyMigrate); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	release := func() {
		_ = lock.Rollback(context.Background())
	}
	t.Cleanup(func() {
		release()
		_ = testwait.Receive(t, "the migration to finish", done)
	})
	go func() {
		_, err := store.apply(pg.Track(ctx, pg.ClassAPI), migrations.Migration{Version: 99999999999999, Name: "class_test", SQL: "select 1"})
		done <- err
	}()
	testwait.Eventually(t, "the migration to wait on the server's migration lock", func() bool {
		var waiting bool
		err := lock.QueryRow(ctx, `select exists (select 1 from pg_locks
			where locktype = 'advisory' and not granted and classid = 0 and objid = 1208001
			and database = (select oid from pg_database where datname = current_database()))`).Scan(&waiting)
		if err != nil {
			t.Errorf("read the server's migration lock wait: %v", err)
		}
		return waiting
	})
	counts := store.PG().ClassCounts()
	if counts[pg.ClassBoot].InUse != 1 || counts[pg.ClassAPI].InUse != 0 {
		t.Errorf("while migration waits: boot=%d api=%d, want 1 and 0", counts[pg.ClassBoot].InUse, counts[pg.ClassAPI].InUse)
	}
	release()
	if err := testwait.Receive(t, "the migration to finish", done); err != nil {
		t.Fatal(err)
	}
	done <- nil
	if got := store.PG().ClassCounts()[pg.ClassBoot].InUse; got != 0 {
		t.Fatalf("boot connections after migration = %d, want 0", got)
	}
}

func TestTheMergeReadSlotCountsInItsCallersClass(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	for _, class := range []pg.Class{pg.ClassOutbox, pg.ClassAPI} {
		ctx := pg.Track(context.Background(), class)
		slot, acquired, err := store.Pool().TakeMergeReadSlot(ctx)
		if err != nil || !acquired {
			t.Fatalf("take the %s slot: acquired=%t error=%v", class, acquired, err)
		}
		t.Cleanup(func() { slot.Release(context.Background()) })
		if got := store.PG().ClassCounts()[class].InUse; got != 1 {
			t.Errorf("%s connections while the slot is held = %d, want 1", class, got)
		}
		if err := slot.Transact(ctx, func(context.Context, pgx.Tx) error {
			if got := store.PG().ClassCounts()[class].InUse; got != 1 {
				t.Errorf("%s connections in the slot's transaction = %d, want 1", class, got)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		slot.Release(ctx)
		if got := store.PG().ClassCounts()[class].InUse; got != 0 {
			t.Errorf("%s connections after slot release = %d, want 0", class, got)
		}
	}
}
