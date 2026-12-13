package treelock_test

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func TestMain(m *testing.M) { os.Exit(testpg.Main("legion_treelock_test", m.Run)) }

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
	tx, err := pool.BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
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

func TestUnorderedTreeKeysDeadlockControl(t *testing.T) {
	t.Parallel()
	pool := testpg.CloneStore(t, "legion_treelock_test").Pool()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	a, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Rollback(context.Background()) }()
	b, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Rollback(context.Background()) }()
	var pid int
	if err := a.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Exec(ctx, `select pg_advisory_xact_lock(1208003, hashtext('tree/A'))`); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Exec(ctx, `select pg_advisory_xact_lock(1208003, hashtext('tree/B'))`); err != nil {
		t.Fatal(err)
	}
	type answer struct {
		which string
		err   error
	}
	done := make(chan answer, 2)
	go func() {
		_, err := a.Exec(ctx, `select pg_advisory_xact_lock(1208003, hashtext('tree/B'))`)
		done <- answer{"a", err}
	}()
	testwait.WithinPolling(t, 2*time.Second, testwait.Poll, "the first unordered lock request", func() bool {
		var waiting bool
		err := b.QueryRow(ctx, `select exists(select 1 from pg_locks where pid = $1 and locktype = 'advisory' and not granted)`, pid).Scan(&waiting)
		return err == nil && waiting
	})
	go func() {
		_, err := b.Exec(ctx, `select pg_advisory_xact_lock(1208003, hashtext('tree/A'))`)
		done <- answer{"b", err}
	}()
	// PostgreSQL releases the victim's locks as it raises 40P01, so the survivor's answer can arrive
	// first: both answers are read before either transaction is touched again.
	answers := []answer{<-done, <-done}
	var deadlocked, survived int
	for _, got := range answers {
		var pgerr *pgconn.PgError
		switch {
		case errors.As(got.err, &pgerr) && pgerr.Code == "40P01":
			deadlocked++
		case got.err == nil:
			survived++
		default:
			t.Errorf("request %s: %v, want deadlock 40P01 or the lock", got.which, got.err)
		}
	}
	if deadlocked != 1 || survived != 1 {
		t.Fatalf("unordered keys control: %d deadlocked and %d took the lock, want one of each", deadlocked, survived)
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
	if _, err := tx.Exec(ctx, `select legion_take_exclusive('', '{}')`); err != nil {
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
		"Take":          func(ctx context.Context, tx pgx.Tx) error { return treelock.Take(ctx, tx, treelock.Exclusive()) },
		"Ensure":        treelock.Ensure,
		"RequireTrees":  func(ctx context.Context, tx pgx.Tx) error { return treelock.RequireTrees(ctx, tx, "A") },
		"RequireIssues": func(ctx context.Context, tx pgx.Tx) error { return treelock.RequireIssues(ctx, tx, "TEST-1") },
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

// HoldExclusiveForTests holds, in a test's own transaction with no held record, exactly the
// advisory locks a runner's exclusive take holds: the project's barrier and the key every
// project's exclusive holders share, each in the same mode. So the holder of a writer row
// (testpg.WaitsBehindTheBarrier) stands for an exclusive write of the project.
func TestHoldExclusiveForTestsHoldsWhatAnExclusiveTakeHolds(t *testing.T) {
	t.Parallel()
	pool := testpg.CloneStore(t, "legion_treelock_test").Pool()
	ctx := context.Background()
	locks := func(t *testing.T, tx pgx.Tx) []string {
		t.Helper()
		rows, err := tx.Query(ctx, `select format('%s/%s/%s %s', classid, objid, objsubid, mode) from pg_locks
			where pid = pg_backend_pid() and locktype = 'advisory' and granted order by 1`)
		if err != nil {
			t.Fatal(err)
		}
		held, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return held
	}
	taken, err := pool.BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = taken.Rollback(ctx) }()
	runner := runnerHeld(ctx, testpg.Project, pgx.ReadCommitted)
	defer treelock.HeldOf(runner).End()
	if err := treelock.Take(runner, taken, treelock.Exclusive()); err != nil {
		t.Fatal(err)
	}
	want := locks(t, taken)
	if len(want) != 2 {
		t.Fatalf("control: an exclusive take holds %v, want the barrier and the shared key", want)
	}
	if err := taken.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	holder, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := treelock.HoldExclusiveForTests(ctx, holder, testpg.Project); err != nil {
		t.Fatalf("hold the barrier exclusive for a test: %v", err)
	}
	if got := locks(t, holder); !slices.Equal(got, want) {
		t.Fatalf("HoldExclusiveForTests holds %v, want %v as an exclusive take holds", got, want)
	}
}
