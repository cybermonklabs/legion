package ompsessions

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const ohMyPiTablesLock = "advisory_xact_lock(x'6f6d705f73657373'::bit(64)::bigint)"

func TestTheSessionTablesAreMadeOnceBesideOhMyPi(t *testing.T) {
	t.Parallel()
	testdb.RequireUnderBazel(t)
	ctx := t.Context()
	begin := func(t *testing.T, dsn string) pgx.Tx {
		t.Helper()
		tx, err := connectFor(t, dsn).Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return tx
	}
	ensureUntilItWaits := func(t *testing.T, dsn string, sent *tracer) <-chan error {
		t.Helper()
		conn, watch := tracedConn(t, dsn, sent), connectFor(t, dsn)
		made := make(chan error, 1)
		go func() { made <- EnsureTables(ctx, conn, true) }()
		testwait.Eventually(t, "EnsureTables to wait for the other transaction", func() bool {
			select {
			case err := <-made:
				t.Fatalf("EnsureTables ended before the other transaction: %v", err)
			default:
			}
			var waiting int
			err := watch.QueryRow(ctx, lockwaittest.CountWaiting).Scan(&waiting)
			return err == nil && waiting == 1
		})
		return made
	}

	t.Run("Oh My Pi first", func(t *testing.T) {
		t.Parallel()
		dsn := testdb.PlainDatabase(t, "legion_tables_race")
		program := begin(t, dsn)
		for _, statement := range append([]string{"SELECT pg_" + ohMyPiTablesLock}, createTables...) {
			if _, err := program.Exec(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		sent := new(tracer)
		made := ensureUntilItWaits(t, dsn, sent)
		if err := program.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "EnsureTables to end", made); err != nil {
			t.Fatalf("EnsureTables while Oh My Pi makes the same tables: %v", err)
		}
		for _, statement := range sent.sent {
			if strings.HasPrefix(statement.sql, "CREATE") {
				t.Errorf("EnsureTables sent %q after Oh My Pi had made the tables", statement.sql)
			}
		}
	})

	t.Run("Legion first", func(t *testing.T) {
		t.Parallel()
		dsn := testdb.PlainDatabase(t, "legion_tables_race")
		held := begin(t, dsn)
		if _, err := held.Exec(ctx, createTables[1]); err != nil {
			t.Fatal(err)
		}
		made := ensureUntilItWaits(t, dsn, new(tracer))
		var free bool
		if err := begin(t, dsn).QueryRow(ctx, "SELECT pg_try_"+ohMyPiTablesLock).Scan(&free); err != nil {
			t.Fatal(err)
		}
		if free {
			t.Error("Oh My Pi's lock is free while EnsureTables makes the tables")
		}
		if err := held.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "EnsureTables to end", made); err != nil {
			t.Fatalf("EnsureTables after the other transaction gave up: %v", err)
		}
	})
}
