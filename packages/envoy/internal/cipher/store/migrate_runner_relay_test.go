package store

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMigrationRunnerDiscardsAnUncertainUnlockBeforeStoreClose(t *testing.T) {
	original := emptySchemaStore(t)
	ctx := testwait.Context(t)
	if _, err := original.MigrateAll(ctx); err != nil {
		t.Fatal(err)
	}
	raw := original.Pool.Config().ConnString()
	server, err := url.Parse(raw)
	if err != nil {
		t.Fatal("test database URL does not parse")
	}
	relay := pgrelay.Start(t, server.Host)
	through, err := relay.URL(raw)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, through, func(cfg *pgxpool.Config) { cfg.MaxConns = 1; cfg.MinConns = 0; cfg.MinIdleConns = 0 })
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	holder, err := original.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	// A fixture-only barrier, not an alternative migration-runner key.
	if _, err := holder.Exec(ctx, "select pg_advisory_xact_lock(712300099)"); err != nil {
		t.Fatal(err)
	}
	set := membershipSet(t)
	set["migrations/20991231000000_probe.up.sql"] = &fstest.MapFile{Data: []byte("create table migration_unlock_probe(id integer); select pg_advisory_xact_lock(712300099)")}
	done := make(chan error, 1)
	go func() { _, err := s.migrateAll(ctx, set); done <- err }()
	pid := testwait.Until(t, "actual migration held before its final commit", func() (uint32, bool) {
		var pid uint32
		if err := original.Pool.QueryRow(ctx, "select coalesce((select pid from pg_stat_activity where datname=current_database() and $1=any(pg_blocking_pids(pid)) limit 1),0)", int32(holder.Conn().PgConn().PID())).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return pid, pid != 0
	})
	// After the migration commit, the completed membership phase commits its
	// read-only readback. Drop only the unlock's answer.
	cut, err := relay.ArmAfterCommits(pid, pgrelay.NextDataRows, 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "only the unlock DataRow to be dropped", cut); got.PID != pid || got.Dropped == 0 {
		t.Fatalf("unlock fault=%+v", got)
	}
	err = testwait.Receive(t, "MigrateAll to report uncertain unlock before Store.Close", done)
	if !errors.Is(err, pgx.ErrNoRows) || !strings.Contains(err.Error(), "unlock the migration runner") {
		t.Fatalf("unlock answer=%v, want ErrNoRows from the explicit unlock", err)
	}
	testwait.Until(t, "uncertain-unlock backend to disappear while Store remains open", func() (bool, bool) {
		var alive bool
		if err := original.Pool.QueryRow(ctx, "select exists(select from pg_stat_activity where pid=$1)", pid).Scan(&alive); err != nil {
			t.Fatal(err)
		}
		return alive, !alive
	})
	var next uint32
	if err := s.Pool.QueryRow(ctx, "select pg_backend_pid()").Scan(&next); err != nil || next == pid {
		t.Fatalf("pool reused uncertain backend %d as %d: %v", pid, next, err)
	}
}
