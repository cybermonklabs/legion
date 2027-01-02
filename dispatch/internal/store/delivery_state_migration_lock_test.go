package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/internal/pgmigrate"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

//nolint:paralleltest // captureLogs replaces the process logger while the runner reports its timeout and retry.
func TestDeliveryStateMigrationsRetryEventWritersWithoutBlockingReaders(t *testing.T) {
	const version, name = 20261229085819, "20261229085819_event_delivery_state.up.sql"
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	database := openMigratedTestStore(t, migrationBefore(t, version))
	before := schemaVersion(t, database)
	set := migrationsThrough(t, version)
	fake := underLocking(database, 0)
	logs := captureLogs(t)
	var original string
	if err := database.Pool.QueryRow(ctx, catalogOfTheSchema).Scan(&original); err != nil {
		t.Fatal(err)
	}
	writerConn := connectForTest(t, ctx, database)
	writer, err := writerConn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(context.Background())
	const appendEvent = `insert into events (seq, type, actor, payload, notify)
		values ($1, 'test.delivery_migration_lock', '{"kind":"system","id":"test"}', '{}', false) returning id`
	var heldID int64
	if err := writer.QueryRow(ctx, appendEvent, 1).Scan(&heldID); err != nil {
		t.Fatal(err)
	}
	readerConn := connectForTest(t, ctx, database)
	reader, err := readerConn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Rollback(context.Background())
	var count int
	if err := reader.QueryRow(ctx, `select count(*) from events`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	migrated := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		migrated <- database.migrate(ctx, set)
		close(finished)
	}()
	defer func() {
		cancel()
		_ = writer.Rollback(context.Background())
		_ = reader.Rollback(context.Background())
		testwait.ReceiveInCleanup(t, "the migration runner to stop before its connections close", finished)
	}()
	pause := fake.Now().Add(retryPause(1))
	ended := func() bool { return len(migrated) > 0 || slices.ContainsFunc(fake.Armed(), pause.Equal) }
	began := lockWaitBegan(t, database, "relation", ended)
	mode := deliveryMigrationEventsWait(t, database, ended)
	if mode != "ShareRowExclusiveLock" {
		if err := writer.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		watchReadsTheWait(t, database, fake, "events", mode)
		awaitThePause(t, fake, 1)
		deliveryMigrationUnapplied(t, database, version, original)
		fake.StepWall(pgmigrate.LockTimeoutRetryBudget)
		fake.Advance(retryPause(1))
		failure := testwait.Receive(t, "the runner to exhaust its unchanged retry budget behind the open read", migrated)
		var gaveUp *pgmigrate.LockTimeoutError
		if !errors.As(failure, &gaveUp) || gaveUp.Wait == nil || gaveUp.Wait.Mode != mode || gaveUp.Wait.Object != "events" ||
			!slices.ContainsFunc(gaveUp.Wait.Holders, func(holder pgmigrate.Session) bool { return holder.PID == readerConn.PgConn().PID() }) {
			t.Fatalf("migration queued %s on events but did not report that lock behind the open read: %v", mode, failure)
		}
		t.Fatalf("migration queued %s on events, want ShareRowExclusiveLock; the runner returned behind the open read: %v", mode, failure)
	}
	watchReadsTheWait(t, database, fake, "events", "ShareRowExclusiveLock")
	if seen := readWhileTheRunnerWaits(t, database, "events"); seen != before {
		t.Fatalf("a new read while the migration waited saw version %d, want %d", seen, before)
	}
	awaitThePause(t, fake, 1)
	if waited := waitedSince(t, database, began); waited < pgmigrate.LockTimeout {
		t.Fatalf("the first lock wait ended after %s, short of the unchanged %s lock_timeout", waited, pgmigrate.LockTimeout)
	}
	deliveryMigrationUnapplied(t, database, version, original)
	var committedID int64
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, appendEvent, 2).Scan(&committedID)
	}); err != nil {
		t.Fatalf("a new event insert could not commit between migration attempts: %v", err)
	}
	if committedID <= heldID {
		t.Fatalf("new committed event %d did not follow held event %d", committedID, heldID)
	}
	if err := writer.QueryRow(ctx, appendEvent, 3).Scan(&heldID); err != nil {
		t.Fatal(err)
	}
	if heldID <= committedID {
		t.Fatalf("the held writer's last event %d did not follow committed event %d", heldID, committedID)
	}
	fake.Advance(retryPause(1))
	secondPause := fake.Now().Add(retryPause(2))
	ended = func() bool { return len(migrated) > 0 || slices.ContainsFunc(fake.Armed(), secondPause.Equal) }
	if mode := deliveryMigrationEventsWait(t, database, ended); mode != "ShareRowExclusiveLock" {
		t.Fatalf("retry queued %s on events, want ShareRowExclusiveLock", mode)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the file to apply after the writer committed while its reader stays open", migrated); err != nil {
		t.Fatal(err)
	}
	if err := reader.QueryRow(ctx, `select count(*) from events`).Scan(&count); err != nil {
		t.Fatalf("the original read did not stay open through migration commit: %v", err)
	}
	var recorded int
	if err := database.Pool.QueryRow(ctx, `select count(*) from schema_migrations where version = $1`, version).Scan(&recorded); err != nil || recorded != 1 {
		t.Fatalf("the file was recorded %d times, want once: %v", recorded, err)
	}
	var through int64
	if err := database.Pool.QueryRow(ctx, `select through_id from event_delivery_rollout where one`).Scan(&through); err != nil {
		t.Fatal(err)
	}
	if through < heldID {
		t.Fatalf("rollout through_id %d does not cover held event %d", through, heldID)
	}
	holder := "pid " + strconv.FormatUint(uint64(writerConn.PgConn().PID()), 10)
	for _, want := range []string{
		"migration=" + name, "attempt=1", "budget=" + pgmigrate.LockTimeoutRetryBudget.String(),
		"gave up waiting for ShareRowExclusiveLock on events", holder, "diagnosis of " + holder,
	} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("runner logs lack %q:\n%s", want, logs.String())
		}
	}
}

func deliveryMigrationEventsWait(t *testing.T, database *Store, ended func() bool) string {
	t.Helper()
	return testwait.Until(t, "the real runner's pending lock on events", func() (string, bool) {
		var mode string
		if err := database.Pool.QueryRow(t.Context(), `select coalesce((select mode from pg_locks
			where relation = 'events'::regclass and not granted and pid in (`+runnerBackend+`)
			and database = (select oid from pg_database where datname = current_database()) limit 1), '')`, migrationLockKey).Scan(&mode); err != nil {
			t.Fatal(err)
		}
		if mode != "" {
			return mode, true
		}
		if ended() {
			t.Fatal("the migration ended or reached its retry pause before its events lock was observed")
		}
		return mode, false
	})
}

func deliveryMigrationUnapplied(t *testing.T, database *Store, version int, original string) {
	t.Helper()
	var recorded int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from schema_migrations where version = $1`, version).Scan(&recorded); err != nil || recorded != 0 {
		t.Fatalf("timed-out migration has %d recorded versions, want none: %v", recorded, err)
	}
	var after string
	if err := database.Pool.QueryRow(t.Context(), catalogOfTheSchema).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != original {
		t.Fatal("the timed-out migration left schema changes behind")
	}
}

// catalogOfTheSchema is one line for each column, constraint, index, function and trigger of the
// store's schema, in one order, so two stores' schemas compare as two strings.
const catalogOfTheSchema = `
	select string_agg(line, E'\n' order by line collate "C") from (
		select 'column ' || c.table_name || '.' || c.column_name || ' ' || c.data_type || ' ' ||
			c.is_nullable || ' ' || coalesce(c.column_default, '') as line
		from information_schema.columns c where c.table_schema = current_schema()
		union all
		select 'constraint ' || r.conrelid::regclass::text || ' ' || r.conname || ' ' || pg_get_constraintdef(r.oid)
		from pg_constraint r where r.connamespace = current_schema()::regnamespace
		union all
		select 'index ' || i.indexdef from pg_indexes i where i.schemaname = current_schema()
		union all
		select 'function ' || p.oid::regprocedure::text || ' ' || md5(pg_get_functiondef(p.oid))
		from pg_proc p where p.pronamespace = current_schema()::regnamespace and p.prokind = 'f'
		union all
		select 'trigger ' || g.tgrelid::regclass::text || ' ' || pg_get_triggerdef(g.oid)
		from pg_trigger g join pg_class k on k.oid = g.tgrelid
		where not g.tgisinternal and k.relnamespace = current_schema()::regnamespace
	) catalog`

func readWhileTheRunnerWaits(t *testing.T, store *Store, read string) int {
	t.Helper()
	ctx := context.Background()
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read of %s and schema_migrations: %v", read, err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "set local lock_timeout = '1ms'"); err != nil {
		t.Fatalf("bound the read's lock waits: %v", err)
	}
	var rows, version int
	if err := tx.QueryRow(ctx, "select count(*) from "+read).Scan(&rows); err != nil {
		t.Fatalf("while the runner waited, a read of %s waited for a lock, which a read must not while the runner waits on another table: %v", read, err)
	}
	if err := tx.QueryRow(ctx, "select max(version) from schema_migrations").Scan(&version); err != nil {
		t.Fatalf("while the runner waited, a read of schema_migrations waited for a lock, which a read must not while the runner waits on another table: %v", err)
	}
	return version
}
