package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Control rows for TestBuildClaimIndexesDropsAnInvalidLeftoverAndBuildsItAgain's reading of what
// waits behind the open claim write, on a scratch branch only and not part of any change.
// plantBeforeDrop stops the rebuild just before its drop of the leftover, in one of two ways:
//
//   - idle: the rebuild's goroutine waits, its backend idle after the commit of its catalog read;
//   - active: the rebuild's backend runs "select pg_sleep(1)", so it is active in a statement other
//     than the drop, one that waits on no lock, as its commit or its catalog read is.
//
// The reading's connection takes its pg_stat_activity snapshot there, in a transaction it keeps
// open, and the rebuild then goes on to its drop. The first statement of the first reading made
// once the live lock table has the drop waiting behind the write runs in that transaction, so it
// sees the backend's state and query as the snapshot did; the transaction then ends, so every
// later statement has a snapshot of its own, as each statement of the row has. That is the order
// of events of run 49996574183: the snapshot before the drop, pg_blocking_pids after it.

// querier is a connection or a pool a reading's statement runs on.
type querier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// activityReading is one reading of what waits behind holder: its first statement on first, any
// later one on rest. It fails t where the row's check would.
type activityReading func(t *testing.T, ctx context.Context, first, rest querier, holder, writerBackend int32) (int32, bool)

// mainReading is the reading as main has it.
func mainReading(t *testing.T, ctx context.Context, first, _ querier, holder, writerBackend int32) (int32, bool) {
	var pid int32
	var query string
	err := first.QueryRow(ctx, `select pid, query from pg_stat_activity
		where $1::int = any(pg_blocking_pids(pid)) and pid <> $2 order by pid limit 1`, holder, writerBackend).Scan(&pid, &query)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		t.Fatalf("read what waits behind the open claim write: %v", err)
	}
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(query)), "drop index") {
		t.Fatalf("the rebuild waits behind the open claim write in %q, want its drop of the leftover", query)
	}
	return pid, true
}

// guardReading is the reading as 2e88614c had it: one statement, with a guard on state and
// wait_event_type.
func guardReading(t *testing.T, ctx context.Context, first, _ querier, holder, writerBackend int32) (int32, bool) {
	var pid int32
	var query, state, wait string
	err := first.QueryRow(ctx, `select pid, query, state, coalesce(wait_event_type, '') from pg_stat_activity
		where $1::int = any(pg_blocking_pids(pid)) and pid <> $2 order by pid limit 1`, holder, writerBackend).Scan(&pid, &query, &state, &wait)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		t.Fatalf("read what waits behind the open claim write: %v", err)
	}
	if state != "active" || wait != "Lock" {
		return 0, false
	}
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(query)), "drop index") {
		t.Fatalf("the rebuild waits behind the open claim write in %q, want its drop of the leftover", query)
	}
	return pid, true
}

// fixReading is the reading as this change has it: the pid in one statement, its query in another.
func fixReading(t *testing.T, ctx context.Context, first, rest querier, holder, writerBackend int32) (int32, bool) {
	var pid int32
	err := first.QueryRow(ctx, `select pid from pg_stat_activity
		where $1::int = any(pg_blocking_pids(pid)) and pid <> $2 order by pid limit 1`, holder, writerBackend).Scan(&pid)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		t.Fatalf("read what waits behind the open claim write: %v", err)
	}
	var query string
	err = rest.QueryRow(ctx, `select query from pg_stat_activity where pid = $1 and $2::int = any(pg_blocking_pids(pid))`, pid, holder).Scan(&query)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		t.Fatalf("read the statement backend %d waits in behind the open claim write: %v", pid, err)
	}
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(query)), "drop index") {
		t.Fatalf("the rebuild waits behind the open claim write in %q, want its drop of the leftover", query)
	}
	return pid, true
}

// staleRebuildReading runs the row's set-up, as its pg_terminate_backend case does, and then its
// wait for the rebuild's drop with read under the plant; active picks the active plant. want is
// the start of what the stale snapshot must show of the rebuild's backend, its state and query.
func staleRebuildReading(t *testing.T, active bool, want string, read activityReading) {
	ctx := context.Background()
	dsn, st := claimIndexClone(t)
	snapshot, err := holdingSession(t, dsn, "legion test: holds an old snapshot").BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = snapshot.Rollback(context.Background()) })
	if _, err := snapshot.Exec(ctx, "select count(*) from schema_version"); err != nil {
		t.Fatal(err)
	}
	built := make(chan error, 1)
	go func() { built <- st.BuildClaimIndexes(ctx) }()
	builder := buildWaitingIn(t, ctx, st, built, "waiting for old snapshots", backendOf(t, ctx, snapshot))
	if _, err := st.pool.Exec(ctx, "select pg_terminate_backend($1)", builder); err != nil {
		t.Fatalf("stop the build: %v", err)
	}
	if err := testwait.Receive(t, "BuildClaimIndexes once its build was stopped", built); err == nil {
		t.Fatal("BuildClaimIndexes answered nil for a build that was stopped")
	}
	testwait.Eventually(t, "the stopped build's backend to leave pg_stat_activity", func() bool {
		var alive bool
		if err := st.pool.QueryRow(ctx, "select exists (select 1 from pg_stat_activity where pid = $1)", builder).Scan(&alive); err != nil {
			t.Fatalf("read whether the stopped build's backend is alive: %v", err)
		}
		return !alive
	})
	if leftover := readClaimsArchitect(t, ctx, st); !leftover.found || leftover.valid {
		t.Fatalf("after the stop claims_architect reads %+v, want an INVALID leftover", leftover)
	}
	if err := snapshot.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	held := tmuxClaim(claim.Token("legion-legion-legion-700-" + string(claim.RoleImplementer)))
	held.Issue, held.Role, held.State = "LEGION-700", claim.RoleImplementer, supervise.StateIdle
	if err := st.PutClaim(ctx, held); err != nil {
		t.Fatalf("put %s: %v", held.Token, err)
	}
	holding, err := holdingSession(t, dsn, "legion test: holds a claim write open").BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holding.Rollback(context.Background()) })
	if _, err := holding.Exec(ctx, "update claims set generation = generation + 1 where token = $1", string(held.Token)); err != nil {
		t.Fatalf("hold a claim write open: %v", err)
	}
	holder := backendOf(t, ctx, holding)
	writer := meteredStore(t, dsn, nil)
	writerBackend := backendOf(t, ctx, writer.pool)
	watch, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(watch.Close)
	stale := holdingSession(t, dsn, "legion test: takes the stale snapshot")

	database := st.pool.Config().ConnConfig.Database
	before, release := make(chan int32, 1), make(chan struct{})
	plantBeforeDrop.Store(database, func(conn *pgx.Conn) {
		before <- int32(conn.PgConn().PID())
		if active {
			_, _ = conn.Exec(context.Background(), "select pg_sleep(1)")
			return
		}
		<-release
	})
	t.Cleanup(func() { plantBeforeDrop.Delete(database) })

	rebuilding := make(chan error, 1)
	go func() { rebuilding <- st.BuildClaimIndexes(ctx) }()
	var rebuildBackend int32
	inStale := false
	rebuilder := testwait.Until(t, "the rebuild's drop of the leftover to wait behind the open claim write", func() (int32, bool) {
		if len(rebuilding) > 0 {
			return 0, true
		}
		select {
		case rebuildBackend = <-before:
			if active {
				testwait.Eventually(t, "the rebuild to run the plant's sleep", func() bool {
					var sleeping bool
					if err := st.pool.QueryRow(ctx, "select exists (select 1 from pg_stat_activity where pid = $1 and state = 'active' and query like 'select pg_sleep%')",
						rebuildBackend).Scan(&sleeping); err != nil {
						t.Fatalf("read whether the rebuild runs the plant's sleep: %v", err)
					}
					return sleeping
				})
			}
			if _, err := stale.Exec(ctx, "begin"); err != nil {
				t.Fatalf("open the stale transaction: %v", err)
			}
			var state, query string
			if err := stale.QueryRow(ctx, "select state, query from pg_stat_activity where pid = $1", rebuildBackend).Scan(&state, &query); err != nil {
				t.Fatalf("take the stale snapshot: %v", err)
			}
			saw := state + " " + query
			t.Logf("control: the stale snapshot shows the rebuild's backend as %q", saw)
			if !strings.HasPrefix(saw, want) {
				t.Fatalf("control did not force the stale view: the snapshot shows %q, want %q", saw, want)
			}
			inStale = true
			if !active {
				close(release)
			}
			return 0, false
		default:
		}
		if inStale {
			var waiting bool
			if err := st.pool.QueryRow(ctx, "select $1::int = any(pg_blocking_pids($2::int))", holder, rebuildBackend).Scan(&waiting); err != nil {
				t.Fatalf("read whether the drop waits: %v", err)
			}
			if !waiting {
				return 0, false
			}
			var state, waitType, waitEvent, query string
			if err := stale.QueryRow(ctx, "select state, coalesce(wait_event_type, ''), coalesce(wait_event, ''), query from pg_stat_activity where pid = $1",
				rebuildBackend).Scan(&state, &waitType, &waitEvent, &query); err != nil {
				t.Fatalf("read the rebuild in the stale snapshot: %v", err)
			}
			t.Logf("control: with the drop waiting, the stale transaction reads state %q, wait %q/%q, query %q", state, waitType, waitEvent, query)
			pid, ok := read(t, ctx, stale, watch, holder, writerBackend)
			if _, err := stale.Exec(ctx, "commit"); err != nil {
				t.Fatalf("end the stale transaction: %v", err)
			}
			inStale = false
			return pid, ok
		}
		return read(t, ctx, watch, watch, holder, writerBackend)
	})
	if rebuilder == 0 {
		t.Fatalf("BuildClaimIndexes answered %v before its drop of the leftover waited behind the open claim write", <-rebuilding)
	}
	if err := holding.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "BuildClaimIndexes once the claim write ended", rebuilding); err != nil {
		t.Fatalf("BuildClaimIndexes: %v", err)
	}
}

func TestPlantRebuildIdleSnapshotMainFails(t *testing.T) {
	// Not parallel: a control row of a scratch branch, which runs alone so no other row shares its
	// timing.
	staleRebuildReading(t, false, "idle ", mainReading)
	t.Error("control did not reproduce: main's check passed under the idle snapshot")
}

func TestPlantRebuildIdleSnapshotFixPasses(t *testing.T) {
	// Not parallel: a control row of a scratch branch, which runs alone so no other row shares its
	// timing.
	staleRebuildReading(t, false, "idle ", fixReading)
	t.Log("fixed: under the idle snapshot the query was read after the wait was seen, and named the drop")
}

func TestPlantRebuildActiveSnapshotMainFails(t *testing.T) {
	// Not parallel: a control row of a scratch branch, which runs alone so no other row shares its
	// timing.
	staleRebuildReading(t, true, "active select pg_sleep(1)", mainReading)
	t.Error("control did not reproduce: main's check passed under the active snapshot")
}

func TestPlantRebuildActiveSnapshotGuardFails(t *testing.T) {
	// Not parallel: a control row of a scratch branch, which runs alone so no other row shares its
	// timing.
	staleRebuildReading(t, true, "active select pg_sleep(1)", guardReading)
	t.Error("control did not reproduce: the state and wait guard passed under the active snapshot")
}

func TestPlantRebuildActiveSnapshotFixPasses(t *testing.T) {
	// Not parallel: a control row of a scratch branch, which runs alone so no other row shares its
	// timing.
	staleRebuildReading(t, true, "active select pg_sleep(1)", fixReading)
	t.Log("fixed: under the active snapshot the query was read after the wait was seen, and named the drop")
}
