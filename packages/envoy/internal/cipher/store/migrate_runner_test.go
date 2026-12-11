package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/cipher/store/advisory"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMigrationRunnerWaitsIdleBeforeAnyVersionWriteAndCancels(t *testing.T) {
	for _, cancelWaiting := range []bool{true, false} {
		t.Run(fmt.Sprintf("cancel=%t", cancelWaiting), func(t *testing.T) {
			s := emptySchemaStore(t)
			ctx := testwait.Context(t)
			holder, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Close(context.Background())
			free, err := advisory.Hold(ctx, holder, advisory.MigrationRunner())
			if err != nil {
				t.Fatal(err)
			}
			fake := clocktest.New(time.Now())
			s.locking.Clock = fake
			waiting, cancel := context.WithCancel(ctx)
			defer cancel()
			done := make(chan error, 1)
			set := fstest.MapFS{"migrations/0001_probe.up.sql": {Data: []byte("create table migration_runner_probe(id integer)")}}
			go func() { done <- s.migrateAll(waiting, set) }()
			var pid int32
			for _, pause := range []time.Duration{50 * time.Millisecond, 100 * time.Millisecond} {
				armed := fake.AwaitArmed(t, "the migration runner's client-side retry pause", 1)
				if want := fake.Now().Add(pause); len(armed) != 1 || !armed[0].Equal(want) {
					t.Fatalf("the runner's retry pause is armed for %v; want one pause of %s, due %s", armed, pause, want)
				}
				var state string
				var idle bool
				err := holder.QueryRow(ctx, `select pid,state,xact_start is null and backend_xmin is null and not exists(select from pg_locks l where l.pid=a.pid and not l.granted)
					from pg_stat_activity a where datname=current_database() and pid<>pg_backend_pid() and query like 'select pg_try_advisory_lock%'`).Scan(&pid, &state, &idle)
				if err != nil || state != "idle" || !idle {
					t.Fatalf("runner between tries pid=%d state=%q no snapshot/transaction/waiter=%t: %v", pid, state, idle, err)
				}
				var table *string
				if err := holder.QueryRow(ctx, "select to_regclass('broker_schema_migrations')::text").Scan(&table); err != nil || table != nil {
					t.Fatalf("waiting runner wrote version table %v, %v", table, err)
				}
				if pause == 50*time.Millisecond {
					fake.Advance(pause)
				}
			}
			if cancelWaiting {
				cancel()
				if err := testwait.Receive(t, "cancelled migration runner", done); !errors.Is(err, context.Canceled) {
					t.Fatalf("cancel = %v", err)
				}
				testwait.Until(t, "cancelled runner backend to be discarded before Store.Close", func() (bool, bool) {
					var exists bool
					if err := holder.QueryRow(ctx, "select exists(select from pg_stat_activity where pid=$1)", pid).Scan(&exists); err != nil {
						t.Fatal(err)
					}
					return exists, !exists
				})
				var table *string
				if err := holder.QueryRow(ctx, "select to_regclass('migration_runner_probe')::text").Scan(&table); err != nil || table != nil {
					t.Fatalf("cancelled waiter built %v,%v", table, err)
				}
				if err := free(ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := free(ctx); err != nil {
					t.Fatal(err)
				}
				fake.Advance(100 * time.Millisecond)
				if err := testwait.Receive(t, "migration runner after session release", done); err != nil {
					t.Fatal(err)
				}
				var versions, locks int
				if err := holder.QueryRow(ctx, `select (select count(*) from broker_schema_migrations),(select count(*) from pg_locks where pid=$1 and locktype='advisory')`, pid).Scan(&versions, &locks); err != nil || versions != 1 || locks != 0 {
					t.Fatalf("after release versions=%d locks=%d err=%v", versions, locks, err)
				}
			}
		})
	}
}

// statementLog records, in order, each statement a store's connections send, with the backend
// that sent it, as pgx's tracer sees it before the statement goes out.
type statementLog struct {
	mu   sync.Mutex
	sent []sentStatement
}

type sentStatement struct {
	pid uint32
	sql string
}

func (l *statementLog) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sent = append(l.sent, sentStatement{pid: conn.PgConn().PID(), sql: strings.ToLower(data.SQL)})
	return ctx
}

func (l *statementLog) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestMigrationRunnerUsesOnePoolSlotAndUnlocksBeforeReset: the runner takes one pool slot, and on
// its backend the runner class's unlock goes out after the last version record and before the
// session reset (DISCARD ALL) that follows it, which would also free a session lock and so hide a
// missing unlock. Another session can then take the class: no backend kept it.
func TestMigrationRunnerUsesOnePoolSlotAndUnlocksBeforeReset(t *testing.T) {
	ctx := testwait.Context(t)
	original := emptySchemaStore(t)
	log := &statementLog{}
	s, err := Open(ctx, original.Pool.Config().ConnString(), func(cfg *pgxpool.Config) {
		cfg.MaxConns = 1
		cfg.MinConns = 0
		cfg.MinIdleConns = 0
		cfg.ConnConfig.Tracer = log
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	set := fstest.MapFS{"migrations/0001_probe.up.sql": {Data: []byte("create table migration_runner_probe(id integer)")}}
	if err := s.migrateAll(ctx, set); err != nil {
		t.Fatal(err)
	}
	log.mu.Lock()
	sent := slices.Clone(log.sent)
	log.mu.Unlock()
	last := func(fragment string) int {
		for i := len(sent) - 1; i >= 0; i-- {
			if strings.Contains(sent[i].sql, fragment) {
				return i
			}
		}
		return -1
	}
	lock := slices.IndexFunc(sent, func(s sentStatement) bool { return strings.Contains(s.sql, "pg_try_advisory_lock(") })
	if lock < 0 {
		t.Fatalf("the runner sent no pg_try_advisory_lock in its %d statements", len(sent))
	}
	for i, s := range sent {
		if s.pid != sent[lock].pid {
			t.Fatalf("statement %d went to backend %d, not the runner's %d: the runner used more than one pool slot", i, s.pid, sent[lock].pid)
		}
	}
	record, unlock := last(`insert into "broker_schema_migrations"`), last("pg_advisory_unlock(")
	reset := -1
	if unlock >= 0 {
		if after := slices.IndexFunc(sent[unlock:], func(s sentStatement) bool { return strings.Contains(s.sql, "discard all") }); after >= 0 {
			reset = unlock + after
		}
	}
	if record < 0 || unlock <= record || reset < 0 {
		t.Fatalf("on the runner's backend the last version record is statement %d, the last unlock %d and the reset after it %d: want record < unlock < reset", record, unlock, reset)
	}
	// From a session of another pool: an advisory lock is re-entrant within its own session, so
	// the runner's backend would be granted a class it still held.
	conn, err := original.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	free, acquired, err := advisory.TryHold(ctx, conn.Conn(), advisory.MigrationRunner())
	if err != nil || !acquired {
		t.Fatalf("another session could not take the runner class after the run: %t,%v", acquired, err)
	}
	if err := free(ctx); err != nil {
		t.Fatal(err)
	}
}
