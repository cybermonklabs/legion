package api

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const ownConnectionsSharedPool = 3

// TestTheOverdueCheckReadsWhileEachBackgroundBuildRuns runs each background index build of a
// worker process, the owed index build, the search index build and the meaning-vector index
// build, on a store whose shared pool holds 3 connections, 2 of them held by the test as long
// holders would hold them. Each build queues behind a lock the test holds and runs past its lock
// watch's first reading, and the overdue check still reads through the shared pool's one free
// connection and writes the overdue line of t_k, owed 7 hours. A build that took its session or
// its watch from the shared pool would leave the check no connection to read on.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the check's lines.
func TestTheOverdueCheckReadsWhileEachBackgroundBuildRuns(t *testing.T) {
	for _, row := range []struct {
		name  string
		setUp func(t *testing.T, database *store.Store) (table string)
		build func(ctx context.Context, database *store.Store) error
	}{
		{"owed index build", func(*testing.T, *store.Store) string { return "t" },
			func(ctx context.Context, database *store.Store) error {
				_, err := database.BuildOwedIndexes(ctx, nil, nil)
				return err
			}},
		{"search index build", func(t *testing.T, database *store.Store) string {
			dropSearchIndex(t, database, "search_items_kind_written_at")
			return "search_items"
		}, func(ctx context.Context, database *store.Store) error {
			_, err := database.BuildSearchIndexes(ctx)
			return err
		}},
		{"meaning-vector index build", func(t *testing.T, database *store.Store) string {
			ctx := context.Background()
			if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('OWNC', 'Own', 'alice')`); err != nil {
				t.Fatal(err)
			}
			if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(ctx, `update meaning_vectors_fill set done=true, paused=false, backup_ref='test backup'`); err != nil {
				t.Fatal(err)
			}
			return "meaning_vectors_p_ownc"
		}, func(ctx context.Context, database *store.Store) error {
			_, err := database.BuildMeaningVectorIndexes(ctx)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := ownConnectionsStore(t)
			since := owedHoursAgo(t, database, 29991231000002, 7)
			table := row.setUp(t, database)
			ctx := testwait.Context(t)
			held := make([]*pgxpool.Conn, ownConnectionsSharedPool-1)
			for i := range held {
				var err error
				if held[i], err = database.Pool.Acquire(ctx); err != nil {
					t.Fatalf("hold connection %d of the shared pool: %v", i+1, err)
				}
				t.Cleanup(held[i].Release)
			}
			holder, err := held[0].Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			if _, err := holder.Exec(ctx, "lock table "+pgx.Identifier{table}.Sanitize()+" in share update exclusive mode"); err != nil {
				t.Fatalf("hold %s: %v", table, err)
			}
			start := time.Unix(0, 0).UTC()
			watchClock := clocktest.New(start)
			database.SetLockingClockForTest(watchClock)
			done := make(chan error, 1)
			go func() { done <- row.build(ctx, database) }()
			holderPID := held[0].Conn().PgConn().PID()
			testwait.Until(t, "the build's backend to queue behind the test's lock on "+table, func() (string, bool) {
				select {
				case err := <-done:
					t.Fatalf("the build answered %v before it queued", err)
				default:
				}
				var queued bool
				if err := held[1].QueryRow(ctx, `select exists (select from pg_stat_activity
					where datname = current_database() and $1 = any(pg_blocking_pids(pid)))`, int32(holderPID)).Scan(&queued); err != nil {
					t.Fatal(err)
				}
				return fmt.Sprintf("the build queued behind the test's lock: %t", queued), queued
			})
			first := watchClock.AwaitArmed(t, "the build's lock watch to arm its first reading", 1)[0]
			watchClock.Set(first)
			watchClock.AwaitArmedWhere(t, "the watch's first reading to end or to wait for a connection", func(armed []time.Time) bool {
				return slices.ContainsFunc(armed, first.Before)
			})
			records := &logtest.Recorder{}
			logtest.SetDefault(t, records)
			checkClock := clocktest.New(time.Now())
			startOverdueCheck(t, checkClock, owedIndexBuildReads(database), time.Hour, 6*time.Hour)
			checkClock.AwaitArmed(t, "the overdue check's wait after its first read", 1)
			lines := linesFor(linesOf(records, slog.LevelError, indexBuildOverdueLine), "public.t_k")
			if len(lines) != 1 {
				t.Fatalf("while the %s runs the check wrote %d overdue lines for public.t_k; want 1", row.name, len(lines))
			}
			if value, ok := attrOf(lines[0], "owed_since"); !ok || value.Kind() != slog.KindTime || !value.Time().Equal(since) {
				t.Errorf("the overdue line has owed_since %v; want %v", value, since)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the build to answer once the test's lock is released", done); err != nil {
				t.Fatalf("the %s answered %v once the test's lock was released; want nil", row.name, err)
			}
		})
	}
}

func ownConnectionsStore(t *testing.T) *store.Store {
	t.Helper()
	earlier := storetest.Open(t)
	fsys := fstest.MapFS{
		"29991231000001_t.up.sql":   {Data: []byte("create table t (k integer); insert into t select generate_series(1, 10)")},
		"29991231000002_t_k.up.sql": {Data: []byte(markedIndexBuild("t_k", "t (k)"))},
	}
	later, err := store.Open(context.Background(), earlier.Pool.Config().ConnString(),
		store.WithLargeTableBytes(1), store.WithExtraMigrations(fsys),
		store.WithPoolSizes(store.PoolSizes{Shared: new(ownConnectionsSharedPool)}))
	if err != nil {
		t.Fatalf("open the later build's store: %v", err)
	}
	testcleanup.Add(t, func() {
		testwait.Returns(t, "every connection of the later build's pool to come back, so the pool closes", later.Pool.Close)
	})
	if err := later.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate the later build's set: %v", err)
	}
	return later
}
