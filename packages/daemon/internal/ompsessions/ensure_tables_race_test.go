package ompsessions

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

const ohMyPiTablesLock = "SELECT pg_advisory_xact_lock(x'6f6d705f73657373'::bit(64)::bigint)"

func TestTheSessionTablesAreMadeOnceBesideOhMyPi(t *testing.T) {
	t.Parallel()
	testdb.RequireUnderBazel(t)
	ctx := t.Context()
	waits := func(t *testing.T, dsn string) {
		t.Helper()
		watch := connectFor(t, dsn)
		for end := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			var waiting int
			if err := watch.QueryRow(ctx, `select count(*) from pg_stat_activity
				where datname = current_database() and wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting == 1 {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("%d connections wait for a lock, want the one that came second", waiting)
			}
		}
	}

	t.Run("Oh My Pi first", func(t *testing.T) {
		t.Parallel()
		dsn := testdb.PlainDatabase(t, "legion_tables_race")
		program := connectFor(t, dsn)
		tx, err := program.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, statement := range append([]string{ohMyPiTablesLock}, createTables...) {
			if _, err := tx.Exec(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		conn := tracedConn(t, dsn, new(tracer))
		made := make(chan error, 1)
		go func() { made <- EnsureTables(ctx, conn, true) }()
		waits(t, dsn)
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-made; err != nil {
			t.Fatalf("EnsureTables while Oh My Pi makes the same tables: %v", err)
		}
	})

	t.Run("Legion first", func(t *testing.T) {
		t.Parallel()
		dsn := testdb.PlainDatabase(t, "legion_tables_race")
		blocker := connectFor(t, dsn)
		held, err := blocker.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := held.Exec(ctx, createTables[1]); err != nil {
			t.Fatal(err)
		}
		conn := tracedConn(t, dsn, new(tracer))
		made := make(chan error, 1)
		go func() { made <- EnsureTables(ctx, conn, true) }()
		waits(t, dsn)
		program := connectFor(t, dsn)
		tx, err := program.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var free bool
		if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock(x'6f6d705f73657373'::bit(64)::bigint)").Scan(&free); err != nil {
			t.Fatal(err)
		}
		if free {
			t.Error("Oh My Pi's lock is free while EnsureTables makes the tables")
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if err := held.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-made; err != nil {
			t.Fatalf("EnsureTables after the other transaction gave up: %v", err)
		}
	})
}
