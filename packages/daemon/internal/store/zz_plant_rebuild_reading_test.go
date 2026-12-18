package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Control rows for TestBuildClaimIndexesDropsAnInvalidLeftoverAndBuildsItAgain's reading of what
// waits behind the open claim write, on a scratch branch only and not part of any change.
// plantBeforeDrop holds the rebuild just before its drop of the leftover, its backend idle after
// the commit of its catalog read. The reading's connection takes its pg_stat_activity snapshot
// there, in a transaction it keeps open. The first reading made once the live lock table has the
// drop waiting behind the write runs in that transaction, so it sees the backend as the snapshot
// did: what a reading saw in run 49996574183 when its snapshot came before the drop and its
// pg_blocking_pids after. The transaction then ends, so each later reading has a snapshot of its
// own, as every reading of the row has.

// activityReading is one reading of what waits behind holder. failed is the text a check of the
// row's would stop the row on, "" where it would not.
type activityReading func(t *testing.T, ctx context.Context, conn *pgx.Conn, holder, writerBackend int32) (pid int32, failed string, ok bool)

// mainReading is the reading as main has it: one statement, and the check of its query text.
func mainReading(t *testing.T, ctx context.Context, conn *pgx.Conn, holder, writerBackend int32) (int32, string, bool) {
	var pid int32
	var query string
	err := conn.QueryRow(ctx, `select pid, query from pg_stat_activity
		where $1::int = any(pg_blocking_pids(pid)) and pid <> $2 order by pid limit 1`, holder, writerBackend).Scan(&pid, &query)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", false
	}
	if err != nil {
		t.Fatalf("read what waits behind the open claim write: %v", err)
	}
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(query)), "drop index") {
		return 0, query, true
	}
	return pid, "", true
}

// fixReading is the reading as fix/store-claim-index-blocked-reading has it.
func fixReading(t *testing.T, ctx context.Context, conn *pgx.Conn, holder, writerBackend int32) (int32, string, bool) {
	var pid int32
	var query, state, wait string
	err := conn.QueryRow(ctx, `select pid, query, state, coalesce(wait_event_type, '') from pg_stat_activity
		where $1::int = any(pg_blocking_pids(pid)) and pid <> $2 order by pid limit 1`, holder, writerBackend).Scan(&pid, &query, &state, &wait)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", false
	}
	if err != nil {
		t.Fatalf("read what waits behind the open claim write: %v", err)
	}
	if state != "active" || wait != "Lock" {
		return 0, "", false
	}
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(query)), "drop index") {
		return 0, query, true
	}
	return pid, "", true
}

// staleRebuildReading runs the row's set-up, as its pg_terminate_backend case does, and then its
// wait for the rebuild's drop with read under the plant. It answers the text a check stopped on,
// "" where none did, and what the stale snapshot showed of the rebuild's backend.
func staleRebuildReading(t *testing.T, read activityReading) (failed, staleSaw string) {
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
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })

	database := st.pool.Config().ConnConfig.Database
	before, release := make(chan int32, 1), make(chan struct{})
	plantBeforeDrop.Store(database, func(pid int32) {
		before <- pid
		<-release
	})
	t.Cleanup(func() { plantBeforeDrop.Delete(database) })

	rebuilding := make(chan error, 1)
	go func() { rebuilding <- st.BuildClaimIndexes(ctx) }()
	var rebuildBackend int32
	stale := false
	rebuilder := testwait.Until(t, "the rebuild's drop of the leftover to wait behind the open claim write", func() (int32, bool) {
		if len(rebuilding) > 0 {
			return 0, true
		}
		select {
		case rebuildBackend = <-before:
			if _, err := conn.Exec(ctx, "begin"); err != nil {
				t.Fatalf("open the reading's transaction: %v", err)
			}
			var state, query string
			if err := conn.QueryRow(ctx, "select state, query from pg_stat_activity where pid = $1", rebuildBackend).Scan(&state, &query); err != nil {
				t.Fatalf("take the reading's snapshot: %v", err)
			}
			staleSaw = state + " " + query
			stale = true
			close(release)
			return 0, false
		default:
		}
		if stale {
			var waiting bool
			if err := st.pool.QueryRow(ctx, "select $1::int = any(pg_blocking_pids($2::int))", holder, rebuildBackend).Scan(&waiting); err != nil {
				t.Fatalf("read whether the drop waits: %v", err)
			}
			if !waiting {
				return 0, false
			}
			pid, f, ok := read(t, ctx, conn, holder, writerBackend)
			if _, err := conn.Exec(ctx, "commit"); err != nil {
				t.Fatalf("end the reading's transaction: %v", err)
			}
			stale = false
			if f != "" {
				failed = f
				return 0, true
			}
			return pid, ok
		}
		pid, f, ok := read(t, ctx, conn, holder, writerBackend)
		if f != "" {
			failed = f
			return 0, true
		}
		return pid, ok
	})
	if failed == "" && rebuilder == 0 {
		t.Fatalf("BuildClaimIndexes answered %v before its drop of the leftover waited behind the open claim write", <-rebuilding)
	}
	if err := holding.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "BuildClaimIndexes once the claim write ended", rebuilding); err != nil {
		t.Fatalf("BuildClaimIndexes: %v", err)
	}
	return failed, staleSaw
}

func TestPlantRebuildReadingMainShapeStopsOnAStaleSnapshot(t *testing.T) {
	// Not parallel: a control row of a scratch branch, which runs alone so no other row shares its
	// timing.
	failed, staleSaw := staleRebuildReading(t, mainReading)
	t.Logf("control: the stale snapshot showed the rebuild's backend as %q", staleSaw)
	if !strings.HasPrefix(staleSaw, "idle ") {
		t.Fatalf("control did not force a stale view: the snapshot showed %q", staleSaw)
	}
	if failed == "" {
		t.Fatal("control did not reproduce: main's check passed the stale reading")
	}
	t.Logf("reproduced: main's check stops the row: the rebuild waits behind the open claim write in %q, want its drop of the leftover", failed)
}

func TestPlantRebuildReadingFixShapeReadsAgain(t *testing.T) {
	// Not parallel: a control row of a scratch branch, which runs alone so no other row shares its
	// timing.
	failed, staleSaw := staleRebuildReading(t, fixReading)
	t.Logf("control: the stale snapshot showed the rebuild's backend as %q", staleSaw)
	if !strings.HasPrefix(staleSaw, "idle ") {
		t.Fatalf("control did not force a stale view: the snapshot showed %q", staleSaw)
	}
	if failed != "" {
		t.Fatalf("the fixed check stopped the row in %q", failed)
	}
	t.Log("fixed: the stale reading was read again, and a later reading named the drop")
}
