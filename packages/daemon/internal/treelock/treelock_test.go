package treelock_test

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func TestMain(m *testing.M) {
	os.Exit(testpg.Main("legion_treelock_test", func() int { return testwait.Run(m) }))
}

type treeLockObserver struct {
	*metrics.Registry
	label string
	holds atomic.Int32
}

func (o *treeLockObserver) LockHeld(label string, held time.Duration) {
	if label == o.label {
		o.holds.Add(1)
	}
	o.Registry.LockHeld(label, held)
}

func (o *treeLockObserver) sample(t *testing.T, family string) float64 {
	t.Helper()
	response := httptest.NewRecorder()
	o.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
	prefix := family + `{lock="` + o.label + `",project="` + testpg.Project + `"} `
	for line := range strings.SplitSeq(response.Body.String(), "\n") {
		if value, ok := strings.CutPrefix(line, prefix); ok {
			n, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatalf("parse %s sample: %v", prefix, err)
			}
			return n
		}
	}
	t.Fatalf("missing %s sample", prefix)
	return 0
}

func TestEachLockRecordsWaitAndHold(t *testing.T) {
	// Do not run these cases in parallel: an exclusive take also acquires the older fact lock.
	const root = "TEST-701"
	for _, row := range []struct {
		name, label, key, mode, holderSQL string
		namespace                         int32
		scope                             treelock.Scope
	}{
		{"tree", "tree", "tree/" + root, "ExclusiveLock", `select pg_advisory_xact_lock(1208003, hashtext('tree/' || $1::text))`,
			1208003, treelock.ForTrees(root)},
		{"barrier", "barrier", testpg.Project, "ExclusiveLock", `select pg_advisory_xact_lock_shared(1208004, hashtext($1))`,
			1208004, treelock.Exclusive()},
		{"no_tree", "tree", testpg.Project, "ShareLock", `select pg_advisory_xact_lock(1208004, hashtext($1))`,
			1208004, treelock.None()},
	} {
		t.Run(row.name, func(t *testing.T) {
			rollback := errors.New("roll back after taking the lock")
			for _, end := range []struct {
				name string
				err  error
			}{{"commit", nil}, {"rollback", rollback}} {
				t.Run(end.name, func(t *testing.T) {
					obs := &treeLockObserver{Registry: metrics.New(testpg.Project, metrics.BuildInfo{}, metrics.Sets{}), label: row.label}
					pool := testpg.CloneStore(t, "legion_treelock_test", pg.WithLockObserver(obs)).Pool()
					ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
					defer cancel()
					holder, err := pool.BeginTx(ctx, pgx.TxOptions{})
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = holder.Rollback(context.Background()) }()
					holderKey := row.key
					if row.name == "tree" {
						holderKey = root
					}
					if _, err := holder.Exec(ctx, row.holderSQL, holderKey); err != nil {
						t.Fatal(err)
					}
					holderPID := int32(holder.Conn().PgConn().PID())
					entered := make(chan int32, 1)
					finish := make(chan struct{})
					done := make(chan error, 1)
					go func() {
						done <- store.TransactScoped(ctx, pool, "take a lock for timing", row.scope, func(ctx context.Context, tx pgx.Tx) error {
							// Another caller in the same scope must not start another wait or hold.
							if err := treelock.Take(ctx, tx, row.scope); err != nil {
								return fmt.Errorf("take the same scope again: %w", err)
							}
							if row.name == "no_tree" {
								var locks int
								if err := tx.QueryRow(ctx, `select count(*) from pg_locks
									where pid = pg_backend_pid() and locktype = 'advisory'`).Scan(&locks); err != nil {
									return err
								}
								if locks != 1 {
									return fmt.Errorf("no-tree scope holds %d advisory locks, want only the shared barrier", locks)
								}
							}
							entered <- int32(tx.Conn().PgConn().PID())
							select {
							case <-finish:
								return end.err
							case <-ctx.Done():
								return ctx.Err()
							}
						})
					}()

					// Look through the holder connection for this exact two-part key in this clone;
					// a wait on the older fact lock, or on another database, is not this wait.
					blockedPID := func() int32 {
						var pid int32
						if err := holder.QueryRow(ctx, `select coalesce(min(pid), 0) from pg_locks
							where database = (select oid from pg_database where datname = current_database())
							and locktype = 'advisory' and objsubid = 2 and not granted
							and classid = $1::int::oid and objid = hashtext($2)::oid and mode = $3
							and $4::int = any(pg_blocking_pids(pid))`, row.namespace, row.key, row.mode, holderPID).Scan(&pid); err != nil {
							t.Fatal(err)
						}
						return pid
					}
					var waiter int32
					testwait.WithinPolling(t, testpg.BarrierWaitBound, testwait.Poll, "the transaction to wait on the fixture's key", func() bool {
						select {
						case pid := <-entered:
							t.Fatalf("backend %d took the scope while backend %d held its key", pid, holderPID)
						case err := <-done:
							t.Fatalf("transaction returned before waiting on backend %d: %v", holderPID, err)
						default:
						}
						waiter = blockedPID()
						return waiter != 0
					})
					const waitFamily = "legion_lock_wait_seconds_total"
					const takesFamily = "legion_lock_takes_total"
					obs.SampleLockWaits()
					first := obs.sample(t, waitFamily)
					const extraWait = 300 * time.Millisecond
					time.Sleep(extraWait)
					if pid := blockedPID(); pid != waiter {
						t.Fatalf("after %s, backend waiting on the key = %d, want %d", extraWait, pid, waiter)
					}
					obs.SampleLockWaits()
					second := obs.sample(t, waitFamily)
					if second-first < extraWait.Seconds() {
						t.Fatalf("%s wait grew from %g to %g seconds while blocked, want at least %s of growth", row.label, first, second, extraWait)
					}
					if takes, holds := obs.sample(t, takesFamily), obs.holds.Load(); takes != 0 || holds != 0 {
						t.Fatalf("blocked: takes=%g ended holds=%d, want neither", takes, holds)
					}
					// Leave one interval for acquisition to account, without sampling it here.
					time.Sleep(extraWait)
					if pid := blockedPID(); pid != waiter {
						t.Fatalf("before release, backend waiting on the key = %d, want %d", pid, waiter)
					}
					if err := holder.Commit(ctx); err != nil {
						t.Fatal(err)
					}
					select {
					case pid := <-entered:
						if pid != waiter {
							t.Fatalf("backend that acquired the lock = %d, want the observed waiter %d", pid, waiter)
						}
					case err := <-done:
						t.Fatalf("transaction returned before entering its body: %v", err)
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					}
					if wait, takes, holds := obs.sample(t, waitFamily), obs.sample(t, takesFamily), obs.holds.Load(); wait-second < extraWait.Seconds() || takes != 1 || holds != 0 {
						t.Fatalf("open: wait grew from %g to %g seconds after the last sample, takes=%g ended holds=%d; want at least %s of growth, one take and no ended hold", second, wait, takes, holds, extraWait)
					}
					close(finish)
					select {
					case err := <-done:
						if !errors.Is(err, end.err) {
							t.Fatalf("ending the transaction: %v, want %v", err, end.err)
						}
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					}
					if takes, holds := obs.sample(t, takesFamily), obs.holds.Load(); takes != 1 || holds != 1 {
						t.Fatalf("ended: takes=%g ended holds=%d, want one each", takes, holds)
					}
					if held := obs.sample(t, "legion_lock_hold_seconds_total"); held <= 0 {
						t.Fatalf("ended: held seconds=%g, want a positive hold duration", held)
					}
				})
			}
		})
	}
}

// runnerHeld is ctx carrying a held record of one transaction of project, opened at iso, marked as
// the runner's: the test's own transaction stands for one store.TransactScoped opened.
func runnerHeld(ctx context.Context, project string, iso pgx.TxIsoLevel) context.Context {
	ctx = treelock.WithHeld(ctx, project, iso)
	treelock.HeldOf(ctx).MarkRunner()
	return ctx
}

func TestTakeRefusesRepeatableRead(t *testing.T) {
	t.Parallel()
	pool := testpg.CloneStore(t, "legion_treelock_test").Pool()
	ctx := context.Background()
	// The write opener refuses this isolation before starting a transaction. Open a read-only
	// transaction so the test reaches the tree lock's own isolation check.
	tx, err := pool.BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	ctx = runnerHeld(ctx, "project", pgx.RepeatableRead)
	defer treelock.HeldOf(ctx).End()
	if err := treelock.Take(ctx, tx, treelock.ForTrees("A")); !errors.Is(err, treelock.ErrNotReadCommitted) {
		t.Fatalf("repeatable read: %v, want ErrNotReadCommitted", err)
	}
}

func TestRequireTreesRules(t *testing.T) {
	t.Parallel()
	pool := testpg.CloneStore(t, "legion_treelock_test").Pool()
	ctx := context.Background()
	tx, err := pool.BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	ctx = runnerHeld(ctx, "project", pgx.ReadCommitted)
	defer treelock.HeldOf(ctx).End()
	if err := treelock.Take(ctx, tx, treelock.ForTrees("A")); err != nil {
		t.Fatal(err)
	}
	if err := treelock.RequireTrees(ctx, tx, "A"); err != nil {
		t.Fatalf("held tree: %v", err)
	}
	if err := treelock.RequireTrees(ctx, tx, "B"); !errors.Is(err, treelock.ErrNeedsExclusive) {
		t.Fatalf("unheld tree: %v, want ErrNeedsExclusive", err)
	}
}

func TestASharedHolderIsRefusedTheExclusiveBarrier(t *testing.T) {
	t.Parallel()
	pool := testpg.CloneStore(t, "legion_treelock_test").Pool()
	ctx := context.Background()
	tx, err := pool.BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	ctx = runnerHeld(ctx, "project", pgx.ReadCommitted)
	defer treelock.HeldOf(ctx).End()
	if err := treelock.Take(ctx, tx, treelock.None()); err != nil {
		t.Fatal(err)
	}
	if err := treelock.Take(ctx, tx, treelock.Exclusive()); !errors.Is(err, treelock.ErrNeedsExclusive) {
		t.Fatalf("upgrade: %v, want ErrNeedsExclusive", err)
	}
	var exclusive int
	err = tx.QueryRow(ctx, `select count(*) from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and classid = 1208004 and mode = 'ExclusiveLock'`).Scan(&exclusive)
	if err != nil {
		t.Fatal(err)
	}
	if exclusive != 0 {
		t.Fatalf("exclusive barrier requests = %d, want none", exclusive)
	}
}

func TestAScopeThatMovesWhileItsKeysAreTakenRaises(t *testing.T) {
	t.Parallel()
	pool := testpg.CloneStore(t, "legion_treelock_test").Pool()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('TEST-1', 'A', 'TEST', 'test', 'implementing', 1, 'in_progress', 'A', 1)`)
	if err != nil {
		t.Fatal(err)
	}
	holder, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(1208003, hashtext('tree/' || $1))`, "A"); err != nil {
		t.Fatal(err)
	}
	waiter, err := pool.BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = waiter.Rollback(ctx) }()
	var pid int
	if err := waiter.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	scoped := runnerHeld(ctx, "project", pgx.ReadCommitted)
	done := make(chan error, 1)
	go func() {
		err := treelock.Take(scoped, waiter, treelock.ForIssues("TEST-1"))
		treelock.HeldOf(scoped).End()
		done <- err
	}()
	testwait.WithinPolling(t, 2*time.Second, testwait.Poll, "the tree key request to wait", func() bool {
		var waiting bool
		err := holder.QueryRow(ctx, `select exists(select 1 from pg_locks where pid = $1 and locktype = 'advisory' and classid = 1208003 and not granted)`, pid).Scan(&waiting)
		return err == nil && waiting
	})
	if _, err := holder.Exec(ctx, `update issues set tree = 'B' where key = 'TEST-1'`); err != nil {
		t.Fatal(err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	err = <-done
	var pgerr *pgconn.PgError
	if !errors.As(err, &pgerr) || pgerr.Code != "LGT02" {
		t.Fatalf("moving scope: %v, want LGT02", err)
	}
}

func TestTreeKeysAreTakenInOneOrder(t *testing.T) {
	t.Parallel()
	pool := testpg.CloneStore(t, "legion_treelock_test").Pool()
	for range 200 {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		ready := make(chan struct{}, 2)
		start := make(chan struct{})
		done := make(chan error, 2)
		for _, roots := range [][]string{{"A", "B"}, {"B", "A"}} {
			go func(roots []string) {
				tx, err := pool.BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
				if err != nil {
					ready <- struct{}{}
					done <- err
					return
				}
				defer func() { _ = tx.Rollback(context.Background()) }()
				scoped := runnerHeld(ctx, "project", pgx.ReadCommitted)
				defer treelock.HeldOf(scoped).End()
				ready <- struct{}{}
				<-start
				if err := treelock.Take(scoped, tx, treelock.ForTrees(roots...)); err != nil {
					done <- err
					return
				}
				done <- tx.Commit(ctx)
			}(roots)
		}
		<-ready
		<-ready
		close(start)
		err1, err2 := <-done, <-done
		cancel()
		if err1 != nil || err2 != nil {
			t.Fatalf("crossed tree keys: %v, %v", err1, err2)
		}
	}
}

func TestASavepointRolledBackForgetsItsTreeKeys(t *testing.T) {
	t.Parallel()
	pool := testpg.CloneStore(t, "legion_treelock_test").Pool()
	pool.UseProject("project")
	ctx := context.Background()
	innerFailure := errors.New("roll back the joined write")
	err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		// The outer transaction stands for the runner's, which takes nothing before this join.
		treelock.HeldOf(ctx).MarkRunner()
		before := treelock.HeldOf(ctx).Mark()
		err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := treelock.Take(ctx, tx, treelock.ForTrees("A")); err != nil {
				return err
			}
			return innerFailure
		})
		if !errors.Is(err, innerFailure) {
			t.Errorf("joined transaction: %v, want %v", err, innerFailure)
			return err
		}
		if got := treelock.HeldOf(ctx).Mark(); got != before {
			t.Errorf("held mark after rollback = %v, want %v", got, before)
		}
		var held int
		if err := tx.QueryRow(ctx, `select count(*) from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and classid = 1208003 and granted`).Scan(&held); err != nil {
			return err
		}
		if held != 0 {
			t.Errorf("tree locks after rollback = %d, want none", held)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestTwoProjectsShareNoBarrierButExclusivesStillExclude(t *testing.T) {
	t.Parallel()
	pool := testpg.CloneStore(t, "legion_treelock_test").Pool()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	shared, err := pool.BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = shared.Rollback(context.Background()) }()
	a := runnerHeld(ctx, "project-a", pgx.ReadCommitted)
	defer treelock.HeldOf(a).End()
	if err := treelock.Take(a, shared, treelock.None()); err != nil {
		t.Fatal(err)
	}
	first, err := pool.BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(context.Background()) }()
	b := runnerHeld(ctx, "project-b", pgx.ReadCommitted)
	defer treelock.HeldOf(b).End()
	if err := treelock.Take(b, first, treelock.Exclusive()); err != nil {
		t.Fatalf("exclusive in another project while A is shared: %v", err)
	}
	second, err := pool.BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Rollback(context.Background()) }()
	var pid int
	if err := second.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	c := runnerHeld(ctx, "project-c", pgx.ReadCommitted)
	defer treelock.HeldOf(c).End()
	done := make(chan error, 1)
	go func() { done <- treelock.Take(c, second, treelock.Exclusive()) }()
	testwait.WithinPolling(t, 2*time.Second, testwait.Poll, "the second project's exclusive to wait", func() bool {
		var waiting bool
		err := first.QueryRow(ctx, `select exists(select 1 from pg_locks where pid = $1 and locktype = 'advisory' and not granted)`, pid).Scan(&waiting)
		return err == nil && waiting
	})
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("exclusive after the other commits: %v", err)
	}
}

func TestProjectReadRefusesASharedScope(t *testing.T) {
	t.Parallel()
	pool := testpg.CloneStore(t, "legion_treelock_test").Pool()
	ctx := context.Background()
	tx, err := pool.BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	ctx = runnerHeld(ctx, "project", pgx.ReadCommitted)
	defer treelock.HeldOf(ctx).End()
	if err := treelock.Take(ctx, tx, treelock.None()); err != nil {
		t.Fatal(err)
	}
	if err := treelock.ProjectRead(ctx); !errors.Is(err, treelock.ErrNeedsExclusive) {
		t.Fatalf("project read under shared barrier: %v, want ErrNeedsExclusive", err)
	}
	if err := treelock.ProjectRead(treelock.AllowProjectRead(ctx, "generation-fenced publication")); err != nil {
		t.Fatalf("explicitly allowed project read: %v", err)
	}
}

func TestAnUnrecordedIssueOrPullRequestRaises(t *testing.T) {
	t.Parallel()
	pool := testpg.CloneStore(t, "legion_treelock_test").Pool()
	for _, tc := range []struct {
		name  string
		scope treelock.Scope
	}{
		{"issue", treelock.ForIssues("NOT-RECORDED")},
		{"pull request", treelock.ForPullRequests(treelock.PullRequestRef{Repo: "org/repo", Number: 1})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			tx, err := pool.BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			ctx = runnerHeld(ctx, "project", pgx.ReadCommitted)
			defer treelock.HeldOf(ctx).End()
			err = treelock.Take(ctx, tx, tc.scope)
			var pgerr *pgconn.PgError
			if !errors.As(err, &pgerr) || pgerr.Code != "LGT03" {
				t.Fatalf("unrecorded %s: %v, want LGT03", tc.name, err)
			}
		})
	}
}

func TestARepeatedIssueScopeUsesTheHeldTree(t *testing.T) {
	t.Parallel()
	pool := testpg.CloneStore(t, "legion_treelock_test").Pool()
	ctx := context.Background()
	_, err := pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('TEST-1', 'A', 'TEST', 'test', 'implementing', 1, 'in_progress', 'A', 1)`)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := pool.BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	ctx = runnerHeld(ctx, "project", pgx.ReadCommitted)
	defer treelock.HeldOf(ctx).End()
	if err := treelock.Take(ctx, tx, treelock.ForIssues("TEST-1")); err != nil {
		t.Fatal(err)
	}
	if err := treelock.Take(ctx, tx, treelock.ForIssues("TEST-1")); err != nil {
		t.Fatalf("repeated issue scope: %v", err)
	}
}

func TestRequireTreesWithoutHeldProjectRefusesWithoutTakingALock(t *testing.T) {
	t.Parallel()
	pool := testpg.CloneStore(t, "legion_treelock_test").Pool()
	ctx := context.Background()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := treelock.RequireTrees(ctx, tx, "A"); !errors.Is(err, treelock.ErrNoHeld) {
		t.Fatalf("RequireTrees without a held record: %v, want ErrNoHeld", err)
	}
	empty := runnerHeld(ctx, "", pgx.ReadCommitted)
	defer treelock.HeldOf(empty).End()
	if err := treelock.Take(empty, tx, treelock.Exclusive()); !errors.Is(err, treelock.ErrNoHeld) {
		t.Fatalf("Take with an empty project: %v, want ErrNoHeld", err)
	}
	count := func() int {
		t.Helper()
		var n int
		if err := tx.QueryRow(ctx, `select count(*) from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and granted`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := count(); got != 0 {
		t.Fatalf("refusal took %d advisory locks, want none", got)
	}
	if _, err := tx.Exec(ctx, `select legion_take_exclusive('')`); err != nil {
		t.Fatal(err)
	}
	if got := count(); got != 2 {
		t.Fatalf("empty-project control took %d advisory locks, want 2", got)
	}
}

// A take on a transaction whose connection does not count in facts is refused, whatever its
// scope, before it sends anything: the transaction holds no advisory lock afterwards and is not
// aborted. The same take on a transaction counted in facts goes through.
func TestATakeOnAConnectionNotCountedInFactsIsRefusedBeforeItSends(t *testing.T) {
	t.Parallel()
	pool := testpg.CloneStore(t, "legion_treelock_test").Pool()
	for _, tc := range []struct {
		name  string
		scope treelock.Scope
	}{
		{"shared", treelock.None()},
		{"exclusive", treelock.Exclusive()},
		{"scope", treelock.ForTrees("A")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, class := range []pg.Class{pg.ClassAPI, pg.ClassUnmarked} {
				ctx := context.Background()
				tx, err := pool.BeginTx(pg.InClass(ctx, class), pgx.TxOptions{})
				if err != nil {
					t.Fatal(err)
				}
				held := runnerHeld(ctx, testpg.Project, pgx.ReadCommitted)
				if err := treelock.Take(held, tx, tc.scope); !errors.Is(err, treelock.ErrNotFacts) {
					t.Errorf("%s take on a %s transaction: %v, want ErrNotFacts", tc.name, class, err)
				}
				var locks int
				if err := tx.QueryRow(ctx, `select count(*) from pg_locks where pid = pg_backend_pid() and locktype = 'advisory'`).Scan(&locks); err != nil {
					t.Fatalf("read the refused transaction's locks (it must not be aborted): %v", err)
				}
				if locks != 0 {
					t.Errorf("%s take refused on a %s transaction left %d advisory locks, want none", tc.name, class, locks)
				}
				treelock.HeldOf(held).End()
				_ = tx.Rollback(ctx)
			}
			ctx := context.Background()
			tx, err := pool.BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			held := runnerHeld(ctx, testpg.Project, pgx.ReadCommitted)
			defer treelock.HeldOf(held).End()
			if err := treelock.Take(held, tx, tc.scope); err != nil {
				t.Fatalf("control: %s take on a transaction counted in facts: %v", tc.name, err)
			}
		})
	}
}

// advisoryLocks is how many advisory locks tx's backend holds or waits for.
func advisoryLocks(t *testing.T, ctx context.Context, tx pgx.Tx) int {
	t.Helper()
	var n int
	if err := tx.QueryRow(ctx, `select count(*) from pg_locks where pid = pg_backend_pid() and locktype = 'advisory'`).Scan(&n); err != nil {
		t.Fatalf("read the transaction's advisory locks (it must not be aborted): %v", err)
	}
	return n
}

// twoCallsDeep is take behind two calls of helpers, as a *Tx helper's take sits under its caller.
func twoCallsDeep(take func(context.Context, pgx.Tx) error) func(context.Context, pgx.Tx) error {
	inner := func(ctx context.Context, tx pgx.Tx) error { return take(ctx, tx) }
	return func(ctx context.Context, tx pgx.Tx) error { return inner(ctx, tx) }
}

// A take of the barrier in a transaction that store.TransactScoped did not open is refused at any
// depth of its callers, before it sends anything: a plain transaction (store.Transact) waited in no
// fact gate and has no runner to run it again exclusive. Take, Ensure, RequireTrees and
// RequireIssues two calls deep, and a runner's write that joins the plain transaction, are each
// refused there, and the transaction holds no advisory lock and is not aborted. The same calls in
// a transaction the runner opened take the barrier.
func TestABarrierTakeInATransactionTheRunnerDidNotOpenIsRefused(t *testing.T) {
	t.Parallel()
	pool := testpg.CloneStore(t, "legion_treelock_test").Pool()
	ctx := context.Background()
	takes := map[string]func(context.Context, pgx.Tx) error{
		"Take":         func(ctx context.Context, tx pgx.Tx) error { return treelock.Take(ctx, tx, treelock.Exclusive()) },
		"Ensure":       treelock.Ensure,
		"RequireTrees": func(ctx context.Context, tx pgx.Tx) error { return treelock.RequireTrees(ctx, tx, "A") },
		"RequireIssues": func(ctx context.Context, tx pgx.Tx) error {
			return treelock.RequireIssues(ctx, tx, testpg.Project+"-1")
		},
		"a joined runner's write": func(ctx context.Context, tx pgx.Tx) error {
			return store.TransactScoped(ctx, pool, "joined", treelock.Exclusive(), func(context.Context, pgx.Tx) error { return nil })
		},
	}
	for name, take := range takes {
		deep := twoCallsDeep(take)
		err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := deep(ctx, tx); !errors.Is(err, treelock.ErrNotRunner) {
				t.Errorf("%s two calls deep in a plain transaction: %v, want ErrNotRunner", name, err)
			}
			if locks := advisoryLocks(t, ctx, tx); locks != 0 {
				t.Errorf("%s refused in a plain transaction left %d advisory locks, want none", name, locks)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("%s: plain transaction: %v", name, err)
		}
		err = store.TransactScoped(ctx, pool, "control", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			if err := deep(ctx, tx); err != nil {
				return err
			}
			if locks := advisoryLocks(t, ctx, tx); locks != 2 {
				t.Errorf("control: %s under the runner holds %d advisory locks, want the barrier's 2", name, locks)
			}
			return nil
		})
		if err != nil {
			t.Errorf("control: %s two calls deep in the runner's transaction: %v", name, err)
		}
	}
}

// The facts-class refusal holds inside a savepoint and for a write joined to the opener, as #9158's
// refusal of the fact lock did: in a transaction counted in an API route's class or in none, a take
// in a savepoint of it (a plain join) and a runner's write in facts joined to it are both refused
// with ErrNotFacts, sending nothing and leaving the transaction usable. The opener stands for the
// runner's transaction, so only the class decides; in a transaction counted in facts both take the
// barrier.
func TestATakeNotCountedInFactsIsRefusedInASavepointAndInAJoinedWrite(t *testing.T) {
	t.Parallel()
	pool := testpg.CloneStore(t, "legion_treelock_test").Pool()
	paths := map[string]func(context.Context) error{
		"a take in a savepoint": func(ctx context.Context) error {
			return store.Transact(ctx, pool, func(ctx context.Context, savepoint pgx.Tx) error {
				return treelock.Take(ctx, savepoint, treelock.Exclusive())
			})
		},
		"a write in facts joined to the opener": func(ctx context.Context) error {
			return store.TransactScoped(pg.InClass(ctx, pg.ClassFacts), pool, "joined", treelock.Exclusive(),
				func(context.Context, pgx.Tx) error { return nil })
		},
	}
	for _, class := range []pg.Class{pg.ClassAPI, pg.ClassUnmarked, pg.ClassFacts} {
		for name, run := range paths {
			err := store.Transact(pg.InClass(context.Background(), class), pool, func(ctx context.Context, tx pgx.Tx) error {
				treelock.HeldOf(ctx).MarkRunner()
				err := run(ctx)
				switch {
				case class != pg.ClassFacts && !errors.Is(err, treelock.ErrNotFacts):
					t.Errorf("%s in a transaction counted in %s: %v, want ErrNotFacts", name, class, err)
				case class != pg.ClassFacts && advisoryLocks(t, ctx, tx) != 0:
					t.Errorf("%s refused in a transaction counted in %s left advisory locks", name, class)
				case class == pg.ClassFacts && err != nil:
					t.Errorf("control: %s in a transaction counted in facts: %v", name, err)
				case class == pg.ClassFacts && advisoryLocks(t, ctx, tx) != 2:
					t.Errorf("control: %s in a transaction counted in facts took no barrier", name)
				}
				return nil
			})
			if err != nil {
				t.Fatalf("%s in %s: opener: %v", name, class, err)
			}
		}
	}
}

// RequireIssues acts as RequireTrees: under an exclusive hold it is nil and reads nothing, so an
// issue with no record is no refusal there; under a shared hold it reads each issue's tree and
// requires it, raising LGT03 for an issue with no record.
func TestRequireIssuesActsAsRequireTreesUnderAnExclusiveHold(t *testing.T) {
	t.Parallel()
	pool := testpg.CloneStore(t, "legion_treelock_test").Pool()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('TEST-1', 'A', 'TEST', 'test', 'implementing', 1, 'in_progress', 'A', 1)`); err != nil {
		t.Fatal(err)
	}
	begin := func(t *testing.T) (context.Context, pgx.Tx) {
		t.Helper()
		tx, err := pool.BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(ctx) })
		held := runnerHeld(ctx, testpg.Project, pgx.ReadCommitted)
		t.Cleanup(treelock.HeldOf(held).End)
		return held, tx
	}
	t.Run("exclusive", func(t *testing.T) {
		held, tx := begin(t)
		if err := treelock.Take(held, tx, treelock.Exclusive()); err != nil {
			t.Fatal(err)
		}
		if err := treelock.RequireIssues(held, tx, "NOT-RECORDED", "TEST-1"); err != nil {
			t.Fatalf("RequireIssues under an exclusive hold: %v, want nil as RequireTrees answers", err)
		}
		if err := treelock.RequireTrees(held, tx, "B"); err != nil {
			t.Fatalf("RequireTrees under an exclusive hold: %v", err)
		}
	})
	t.Run("shared", func(t *testing.T) {
		held, tx := begin(t)
		if err := treelock.Take(held, tx, treelock.ForTrees("A")); err != nil {
			t.Fatal(err)
		}
		if err := treelock.RequireIssues(held, tx, "TEST-1"); err != nil {
			t.Fatalf("RequireIssues of a held tree's issue: %v", err)
		}
		var pgerr *pgconn.PgError
		if err := treelock.RequireIssues(held, tx, "NOT-RECORDED"); !errors.As(err, &pgerr) || pgerr.Code != "LGT03" {
			t.Fatalf("RequireIssues of an unrecorded issue under a shared hold: %v, want LGT03", err)
		}
	})
}

func TestAnExclusiveFactCannotReadAnotherProjectsTreeWithoutItsBarrier(t *testing.T) {
	t.Parallel()
	pool := testpg.CloneStore(t, "legion_treelock_test").Pool()
	pool.UseProject("LEGION")
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('BET-2', 'BET-1', 'BET', 'foreign issue', 'implementing', 1, 'in_progress', 'A', 1),
			('LEGION-1', 'LEGION-1', 'LEGION', 'local issue', 'implementing', 1, 'in_progress', 'A', 1)`); err != nil {
		t.Fatal(err)
	}
	if err := store.TransactScoped(ctx, pool, "read issues while holding one tree", treelock.ForIssues("LEGION-1"), func(ctx context.Context, tx pgx.Tx) error {
		if err := treelock.ProjectReadOfIssues(ctx, tx, "LEGION-1"); err != nil {
			t.Fatalf("read of the held tree refused: %v", err)
		}
		if err := treelock.ProjectReadOfIssues(ctx, tx, "BET-2"); !errors.Is(err, treelock.ErrNeedsExclusive) {
			t.Fatalf("shared read of the unheld tree = %v, want ErrNeedsExclusive", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	attempts := 0
	if err := store.TransactScoped(ctx, pool, "read a foreign issue to decide local work", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		attempts++
		if err := treelock.ProjectReadOfIssues(ctx, tx, "BET-2"); err != nil {
			return err
		}
		var held bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from pg_locks
			where pid = pg_backend_pid() and locktype = 'advisory' and classid = 1208004
			and objid = hashtext('BET')::oid and mode = 'ExclusiveLock' and granted)`).Scan(&held); err != nil {
			return err
		}
		if !held {
			t.Error("a read-only decision on BET-2 ran without BET's project barrier")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if attempts != 2 {
		t.Errorf("the read-only decision took %d attempts, want the missing-project refusal and one retry", attempts)
	}
}
