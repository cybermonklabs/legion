package store

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/testwait"
)

// relayedMigrationStore answers a store on a fresh empty schema whose one connection passes
// through relay, and original, a store on the same schema that does not.
func relayedMigrationStore(t *testing.T) (original, s *Store, relay *pgrelay.Relay) {
	t.Helper()
	original = emptySchemaStore(t)
	raw := original.Pool.Config().ConnString()
	server, err := url.Parse(raw)
	if err != nil {
		t.Fatal("test database URL does not parse")
	}
	relay = pgrelay.Start(t, server.Host)
	through, err := relay.URL(raw)
	if err != nil {
		t.Fatal(err)
	}
	s, err = Open(testwait.Context(t), through, func(cfg *pgxpool.Config) { cfg.MaxConns = 1; cfg.MinConns = 0; cfg.MinIdleConns = 0 })
	if err != nil {
		t.Fatal(err)
	}
	return original, s, relay
}

// requireDiscardedBeforeClose requires, while s is still open, that pid's backend ends and that s's
// next connection is another backend.
func requireDiscardedBeforeClose(t *testing.T, ctx context.Context, original, s *Store, pid uint32) {
	t.Helper()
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

func TestMigrationRunnerDiscardsAnUncertainUnlockBeforeStoreClose(t *testing.T) {
	original, s, relay := relayedMigrationStore(t)
	defer s.Close()
	ctx := testwait.Context(t)
	holder, err := original.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	// A fixture-only barrier, not an alternative migration-runner key.
	if _, err := holder.Exec(ctx, "select pg_advisory_xact_lock(712300099)"); err != nil {
		t.Fatal(err)
	}
	set := fstest.MapFS{"migrations/0001_probe.up.sql": {Data: []byte("create table migration_unlock_probe(id integer); select pg_advisory_xact_lock(712300099)")}}
	done := make(chan error, 1)
	go func() { done <- s.migrateAll(ctx, set) }()
	pid := testwait.Until(t, "actual migration held before its final commit", func() (uint32, bool) {
		var pid uint32
		if err := original.Pool.QueryRow(ctx, "select coalesce((select pid from pg_stat_activity where datname=current_database() and $1=any(pg_blocking_pids(pid)) limit 1),0)", int32(holder.Conn().PgConn().PID())).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return pid, pid != 0
	})
	cut, err := relay.ArmAfterCommits(pid, pgrelay.NextDataRows, 1)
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
	requireDiscardedBeforeClose(t, ctx, original, s, pid)
}

// The unlock of 8330002 after 0061 runs on the server, but its answer never reaches the runner, so
// the backend's hold is unknown. The run stops there, before 0062, whose build would take the key
// again and whose success would hand the backend to DISCARD ALL and the pool.
func TestMigrationRunnerDiscardsAnUncertainMixedUnlockBeforeTheNextBuild(t *testing.T) {
	original, s, relay := relayedMigrationStore(t)
	defer s.Close()
	ctx := testwait.Context(t)
	first := make(chan struct{}, 1)
	first <- struct{}{}
	// The row alone is lost and both sockets stay open, so only the runner can end the backend.
	stop := relay.Steer(func(statement pgrelay.StatementStart) pgrelay.Steering {
		if statement.SQL != "select pg_advisory_unlock(8330002)" {
			return pgrelay.Steering{}
		}
		select {
		case <-first:
		default:
			return pgrelay.Steering{}
		}
		return pgrelay.Steering{Rewrite: func(kind byte, payload []byte) (byte, []byte, bool) { return kind, payload, kind == 'D' }}
	})
	defer stop()
	set := fstest.MapFS{
		"migrations/0001_source.up.sql": {Data: []byte("create table mixed_unlock_items(id integer)")},
		"migrations/0061_first.up.sql":  {Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists mixed_unlock_first on mixed_unlock_items (id)")},
		"migrations/0062_second.up.sql": {Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists mixed_unlock_second on mixed_unlock_items (id)")},
	}
	done := make(chan error, 1)
	go func() { done <- s.migrateAll(ctx, set) }()
	err := testwait.Receive(t, "MigrateAll to answer after 0061's mixed-key unlock lost its row", done)
	steered := relay.Steered()
	if len(steered) != 1 || steered[0].Rows != 1 || steered[0].Tag != "SELECT 1" {
		t.Fatalf("mixed unlock fault=%+v, want one unlock of 8330002 whose one DataRow was dropped", steered)
	}
	lost := steered[0]
	var after []string
	for _, statement := range relay.Statements() {
		if statement.Conn == lost.Conn && statement.Ordinal > lost.Ordinal {
			after = append(after, statement.SQL)
		}
	}
	wentOn := slices.ContainsFunc(after, func(sql string) bool {
		return strings.Contains(sql, "mixed_unlock_second") || strings.Contains(strings.ToLower(sql), "discard all")
	})
	if !errors.Is(err, pgx.ErrNoRows) || !strings.Contains(err.Error(), "unlock the mixed migration key") || wentOn {
		t.Fatalf("mixed unlock answer=%v; backend %d then ran %q; want ErrNoRows from the mixed-key unlock, and no 0062 build or session reset", err, lost.PID, after)
	}
	requireDiscardedBeforeClose(t, ctx, original, s, lost.PID)
}
