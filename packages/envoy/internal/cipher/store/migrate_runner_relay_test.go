package store

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/store/advisory"
	"github.com/sjawhar/envoy/internal/testwait"
)

// runnerUnlockCut arms the relay's one-response DataRow suppression on the
// backend that sends the migration runner's own unlock, just before pgx sends
// it, so only that statement's answer is lost, whatever the runner sent before.
// It runs on the runner's goroutine while the runner holds its pool connection,
// so it only records what it did; the test reads that after the run returns.
type runnerUnlockCut struct {
	relay      *pgrelay.Relay
	expression string
	once       sync.Once
	armed      chan runnerUnlockArm
}

type runnerUnlockArm struct {
	pid uint32
	cut <-chan pgrelay.Cut
	err error
}

func (u *runnerUnlockCut) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "pg_advisory_unlock(") && strings.Contains(data.SQL, u.expression) {
		u.once.Do(func() {
			pid := conn.PgConn().PID()
			cut, err := u.relay.Arm(pid, pgrelay.NextDataRows)
			u.armed <- runnerUnlockArm{pid: pid, cut: cut, err: err}
		})
	}
	return ctx
}

func (u *runnerUnlockCut) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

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
	unlock := &runnerUnlockCut{relay: relay, armed: make(chan runnerUnlockArm, 1)}
	for _, class := range advisory.Classes() {
		if class.Name == "migration-runner" {
			unlock.expression = class.Expression
		}
	}
	if unlock.expression == "" {
		t.Fatal("the advisory registry has no migration-runner class")
	}
	s, err := Open(ctx, through, func(cfg *pgxpool.Config) {
		cfg.MaxConns = 1
		cfg.MinConns = 0
		cfg.MinIdleConns = 0
		cfg.ConnConfig.Tracer = unlock
	})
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
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	err = testwait.Receive(t, "MigrateAll to report uncertain unlock before Store.Close", done)
	// The runner sends its unlock before migrateAll returns, so the arm is recorded by now.
	var arm runnerUnlockArm
	select {
	case arm = <-unlock.armed:
	default:
		t.Fatalf("the runner sent no migration-runner unlock; MigrateAll answered %v", err)
	}
	if arm.err != nil {
		t.Fatalf("arm the cut of the runner unlock's answer: %v", arm.err)
	}
	if arm.pid != pid {
		t.Fatalf("the runner unlock went to backend %d, not to the migration's backend %d", arm.pid, pid)
	}
	if got := testwait.Receive(t, "only the unlock DataRow to be dropped", arm.cut); got.PID != pid || got.Dropped == 0 {
		t.Fatalf("unlock fault=%+v", got)
	}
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
