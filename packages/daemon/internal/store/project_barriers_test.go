package store

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// twoProjectStores are two daemons' stores on one database: LEGION's and BET's pools, whose
// transactions meet only at PostgreSQL's locks. BET-1 is a recorded issue of BET in its own tree.
func twoProjectStores(t *testing.T) (legion, bet *Store) {
	t.Helper()
	url := migratedStoreTemplate.Clone(t, "legion_store_test")
	for _, store := range []**Store{&legion, &bet} {
		opened, err := Open(context.Background(), url)
		if err != nil {
			t.Fatalf("open the cloned database: %v", err)
		}
		t.Cleanup(opened.Close)
		*store = opened
	}
	legion.Pool().UseProject("LEGION")
	bet.Pool().UseProject("BET")
	if _, err := legion.Pool().Exec(context.Background(), `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('BET-1', 'BET-1', 'BET', 'a root of BET', 'implementing', 1, 'in_progress', 'A', 1)`); err != nil {
		t.Fatal(err)
	}
	return legion, bet
}

// barrierLocks are the barriers (namespace 1208004) of the projects named that backend pid holds
// or waits on, as "<project> <mode> <granted>".
func barrierLocks(t *testing.T, store *Store, pid uint32, projects ...string) []string {
	t.Helper()
	var got []string
	err := store.Pool().QueryRow(context.Background(), `select coalesce(array_agg(p.name || ' ' || l.mode || ' ' || l.granted order by p.name), '{}')
		from pg_locks l join unnest($2::text[]) p(name) on l.objid::int = hashtext(p.name)
		where l.pid = $1 and l.locktype = 'advisory' and l.classid = 1208004`, pid, projects).Scan(&got)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// A shared fact of LEGION that names BET's issue holds, in shared mode, the barrier of LEGION and of
// BET, the project whose tree it resolves, and reports both as the projects it holds. Control: a
// legion_take_trees that takes its own project's barrier alone holds no barrier of BET.
func TestASharedFactHoldsTheBarrierOfEachProjectWhoseTreeItResolves(t *testing.T) {
	t.Parallel()
	legion, _ := twoProjectStores(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err := TransactScoped(ctx, legion.Pool(), "a registration resting on BET-1", treelock.ForIssues("BET-1"), func(ctx context.Context, tx pgx.Tx) error {
		var pid uint32
		if err := tx.QueryRow(ctx, "select pg_backend_pid()").Scan(&pid); err != nil {
			return err
		}
		if got, want := barrierLocks(t, legion, pid, "BET", "LEGION"), []string{"BET ShareLock true", "LEGION ShareLock true"}; !slices.Equal(got, want) {
			t.Errorf("barriers held = %v, want %v", got, want)
		}
		if got := treelock.HeldOf(ctx).Projects(); len(got) != 2 || !slices.Contains(got, "BET") || !slices.Contains(got, "LEGION") {
			t.Errorf("projects held = %v, want BET and LEGION", got)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// An exclusive operation of LEGION writes a row of BET's tree, which it did not name, while a
// shared fact of BET holds that tree. The fence refuses the first attempt (LGT04), and the operation
// runs again holding BET's barrier in exclusive mode, so it waits for BET's fact and commits after
// it. Control: with the fence off, the write commits while BET's fact still holds its tree.
func TestAnExclusiveWriteToAnotherProjectsTreeWaitsForThatProjectsSharedFact(t *testing.T) {
	t.Parallel()
	legion, bet := twoProjectStores(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	held, finish := make(chan struct{}), make(chan struct{})
	betDone := make(chan error, 1)
	go func() {
		betDone <- TransactScoped(ctx, bet.Pool(), "BET's fact", treelock.ForTrees("BET-1"), func(ctx context.Context, tx pgx.Tx) error {
			close(held)
			<-finish
			return nil
		})
	}()
	<-held
	var attempts int
	legionDone := make(chan error, 1)
	go func() {
		legionDone <- TransactScoped(ctx, legion.Pool(), "LEGION's exclusive operation", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			attempts++
			_, err := tx.Exec(ctx, "update issues set title = 'written by LEGION' where key = 'BET-1'")
			return err
		})
	}()
	var ended error
	endedEarly := false
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "LEGION's operation waiting on BET's barrier in exclusive mode", func() bool {
		select {
		case ended = <-legionDone:
			endedEarly = true
			return true
		default:
		}
		var n int
		_ = legion.Pool().QueryRow(ctx, `select count(*) from pg_locks where locktype = 'advisory' and classid = 1208004
			and objid::int = hashtext('BET') and mode = 'ExclusiveLock' and not granted`).Scan(&n)
		return n == 1
	})
	close(finish)
	if err := <-betDone; err != nil {
		t.Fatal(err)
	}
	if endedEarly {
		t.Fatalf("LEGION's write ended while BET's fact held BET-1 (err %v, %d attempts)", ended, attempts)
	}
	if err := <-legionDone; err != nil {
		t.Fatal(err)
	}
	if attempts != 2 {
		t.Fatalf("LEGION's operation ran %d times, want 2: refused once by the fence, then holding BET's barrier", attempts)
	}
}

// A row of no tree, such as the controller's claim (its tree ”) or a tree lifecycle opened for it,
// is of no project's tree, so the cross-project fence does not read a project from it: an exclusive
// operation of LEGION writes it on its first attempt, holding LEGION's barrier alone. Control: the
// fence reading the project of tree ” as ” refuses the first attempt (LGT04 with detail ”), and
// the operation runs again holding a barrier of the project ”.
func TestAnExclusiveWriteOfARowOfNoTreeRunsOnce(t *testing.T) {
	t.Parallel()
	legion, _ := twoProjectStores(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var attempts int
	var barriers []string
	if err := TransactScoped(ctx, legion.Pool(), "LEGION's exclusive operation", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		attempts++
		if _, err := tx.Exec(ctx, `insert into tree_lifecycles (project, tree, epoch, authority) values ('legion', '', 1, 'operator')`); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select coalesce(array_agg(p.name order by p.name), '{}') from pg_locks l
			join unnest(array['LEGION', '']) p(name) on l.objid::int = hashtext(p.name)
			where l.pid = pg_backend_pid() and l.locktype = 'advisory' and l.classid = 1208004 and l.granted`).Scan(&barriers)
	}); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 {
		t.Fatalf("LEGION's operation ran %d times, want 1: a row of no tree is of no other project", attempts)
	}
	if !slices.Equal(barriers, []string{"LEGION"}) {
		t.Fatalf("LEGION's operation held the barriers of %q, want LEGION's alone", barriers)
	}
}

// Under fact_scope serial, the way back from tree, a write of LEGION that writes a row of BET's
// tree commits, as it does under tree: its first attempt runs exclusive holding LEGION's barrier,
// the fence refuses it (LGT04), and it runs again holding BET's barrier in exclusive mode too,
// whether its scope was the exclusive one or named BET's issue. The arm under tree is the
// comparison: the same writes commit there. Controls: a serial take that turns every scope into
// Exclusive(), dropping its projects, fails both serial writes (the second attempt is refused again
// by LGT04, since Take drops the project Next added); a runner that sends a serial write's first
// attempt as its scope asked fails the write for BET-1 after one attempt (Next gives up on LGT04
// under a scope that is not exclusive).
func TestUnderSerialAWriteToAnotherProjectsTreeCommits(t *testing.T) {
	// Not parallel: treelock.UseSerial sets the process's one fact scope.
	for _, mode := range []struct {
		name                   string
		serial                 bool
		exclusive, forBETIssue int
	}{
		{name: "serial", serial: true, exclusive: 2, forBETIssue: 2},
		{name: "tree", serial: false, exclusive: 2, forBETIssue: 1},
	} {
		t.Run(mode.name, func(t *testing.T) {
			treelock.UseSerial(mode.serial)
			t.Cleanup(func() { treelock.UseSerial(false) })
			for _, write := range []struct {
				name     string
				scope    treelock.Scope
				attempts int
			}{
				{"exclusive", treelock.Exclusive(), mode.exclusive},
				{"for BET-1", treelock.ForIssues("BET-1"), mode.forBETIssue},
			} {
				t.Run(write.name, func(t *testing.T) {
					legion, _ := twoProjectStores(t)
					ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
					defer cancel()
					var attempts int
					var barriers []string
					err := TransactScoped(ctx, legion.Pool(), "LEGION's write to BET-1", write.scope, func(ctx context.Context, tx pgx.Tx) error {
						attempts++
						if _, err := tx.Exec(ctx, "update issues set title = 'written by LEGION' where key = 'BET-1'"); err != nil {
							return err
						}
						var pid uint32
						if err := tx.QueryRow(ctx, "select pg_backend_pid()").Scan(&pid); err != nil {
							return err
						}
						barriers = barrierLocks(t, legion, pid, "BET", "LEGION")
						return nil
					})
					if err != nil {
						t.Fatalf("LEGION's write to BET-1 failed after %d attempts: %v", attempts, err)
					}
					if attempts != write.attempts {
						t.Fatalf("LEGION's write to BET-1 ran %d times, want %d", attempts, write.attempts)
					}
					want := []string{"BET ShareLock true", "LEGION ShareLock true"}
					if mode.serial || write.scope.Kind == treelock.KindExclusive {
						want = []string{"BET ExclusiveLock true", "LEGION ExclusiveLock true"}
					}
					if !slices.Equal(barriers, want) {
						t.Fatalf("the committing attempt held the barriers %v, want %v", barriers, want)
					}
				})
			}
		})
	}
}

// A shared approval of LEGION on BET's pull request takes BET's tree, and so holds BET's barrier,
// then finds under the key that the issue moved to reviewing (a fact committed between its read
// before the take and the take): the recheck ends the attempt (ErrConditionFailed) from inside the
// take, and the write runs again exclusive holding BET's barrier too, the project of the tree the
// attempt resolved (spec R2). Control: the runner keeping the projects only of a take that
// returned nil, so the exclusive rerun holds LEGION's barrier alone.
func TestAnExclusiveRerunAfterAFailedRecheckKeepsTheProjectsOfItsAttempt(t *testing.T) {
	// Not parallel: treelock.UseHooks sets the process's one AfterTake hook.
	legion, bet := twoProjectStores(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := legion.Pool().Exec(ctx, `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at,
		failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state, mergeability, merge_sha)
		values ('BET-1', 'acme/widgets', 7, 'legion/BET-1', 'a1', now(), '[]', 0, 0, '[]', 1, '', '', 'open', 'MERGEABLE', '')`); err != nil {
		t.Fatal(err)
	}
	moved := false
	restore := treelock.UseHooks(treelock.Hooks{AfterTake: func(ctx context.Context, scope treelock.Scope, _ []string) error {
		if scope.Approval == nil || scope.Kind != treelock.KindTrees || moved {
			return nil
		}
		moved = true
		_, err := bet.Pool().Exec(ctx, "update issues set phase = 'reviewing' where key = 'BET-1'")
		return err
	}})
	defer restore()
	var writes int
	var barriers, projects []string
	err := TransactScoped(ctx, legion.Pool(), "LEGION's approval of BET's pull request", treelock.ForApproval("acme/widgets", 7), func(ctx context.Context, tx pgx.Tx) error {
		writes++
		var pid uint32
		if err := tx.QueryRow(ctx, "select pg_backend_pid()").Scan(&pid); err != nil {
			return err
		}
		barriers, projects = barrierLocks(t, legion, pid, "BET", "LEGION"), treelock.HeldOf(ctx).Projects()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !moved || writes != 1 {
		t.Fatalf("premise: the issue moved %t and the write ran %d times, want the move and one write, after the recheck ended the shared attempt", moved, writes)
	}
	if want := []string{"BET ExclusiveLock true", "LEGION ExclusiveLock true"}; !slices.Equal(barriers, want) {
		t.Fatalf("the exclusive rerun held the barriers %v (projects %v), want %v: it dropped BET, whose tree its attempt resolved", barriers, projects, want)
	}
}

// takeOfTheReleaseBefore is the take of a daemon of the release before (C1's and C2's), which runs
// every write under it: `select legion_take_exclusive($1)` as the first statement of the write.
const takeOfTheReleaseBefore = "select legion_take_exclusive($1)"

// A daemon of the release before and a daemon of this release on one database exclude each other
// while the release rolls out. LEGION's old daemon takes its write's lock (takeOfTheReleaseBefore);
// BET's new daemon's shared fact on BET-1 and its exclusive operation then wait for it, and, the
// other way round, the old daemon's take waits for BET's shared fact: the old write may write a row
// of BET's tree (a step resting on BET's issue) and cannot run again on LGT04, so its take holds
// every project's barrier. Controls: the migration dropping legion_take_exclusive(text), as this
// pull request's head before the fix did, fails the old take (42883); the take of C2's body (its
// own project's barrier and legion.apply_fact) lets BET's shared fact run beside it.
func TestADaemonOfTheReleaseBeforeAndOneOfThisReleaseExcludeEachOther(t *testing.T) {
	t.Parallel()
	waitingAt := func(t *testing.T, store *Store, ctx context.Context, done <-chan error, what string) {
		t.Helper()
		testwait.WithinPolling(t, 10*time.Second, testwait.Poll, what+" waiting at a barrier or legion.apply_fact", func() bool {
			select {
			case err := <-done:
				t.Fatalf("%s ended while the other daemon's write held its lock: %v", what, err)
			default:
			}
			var n int
			_ = store.Pool().QueryRow(ctx, `select count(*) from pg_locks where locktype = 'advisory' and not granted
				and database = (select oid from pg_database where datname = current_database())`).Scan(&n)
			return n > 0
		})
	}
	t.Run("the old write holds", func(t *testing.T) {
		for _, fact := range []struct {
			name  string
			scope treelock.Scope
		}{
			{"BET's shared fact on BET-1", treelock.ForTrees("BET-1")},
			{"BET's exclusive operation", treelock.Exclusive()},
		} {
			t.Run(fact.name, func(t *testing.T) {
				t.Parallel()
				legion, bet := twoProjectStores(t)
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				old, err := legion.Pool().BeginTx(ctx, pgx.TxOptions{})
				if err != nil {
					t.Fatal(err)
				}
				defer old.Rollback(context.Background())
				if _, err := old.Exec(ctx, takeOfTheReleaseBefore, "LEGION"); err != nil {
					t.Fatalf("the take of a daemon of the release before: %v", err)
				}
				done := make(chan error, 1)
				go func() {
					done <- TransactScoped(ctx, bet.Pool(), fact.name, fact.scope, func(context.Context, pgx.Tx) error { return nil })
				}()
				waitingAt(t, bet, ctx, done, fact.name)
				if err := old.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if err := <-done; err != nil {
					t.Fatalf("%s after the old write ended: %v", fact.name, err)
				}
			})
		}
	})
	t.Run("the new shared fact holds", func(t *testing.T) {
		t.Parallel()
		legion, bet := twoProjectStores(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		held, finish := make(chan struct{}), make(chan struct{})
		let := sync.OnceFunc(func() { close(finish) })
		t.Cleanup(let)
		betDone := make(chan error, 1)
		go func() {
			betDone <- TransactScoped(ctx, bet.Pool(), "BET's shared fact on BET-1", treelock.ForTrees("BET-1"), func(context.Context, pgx.Tx) error {
				close(held)
				<-finish
				return nil
			})
		}()
		<-held
		oldDone := make(chan error, 1)
		go func() {
			oldDone <- pgx.BeginTxFunc(ctx, legion.Pool(), pgx.TxOptions{}, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, takeOfTheReleaseBefore, "LEGION")
				return err
			})
		}()
		waitingAt(t, legion, ctx, oldDone, "the old write's take")
		let()
		if err := <-betDone; err != nil {
			t.Fatal(err)
		}
		if err := <-oldDone; err != nil {
			t.Fatalf("the old write's take after BET's fact ended: %v", err)
		}
	})
}

// An exclusive operation of LEGION writes a row of BET-9, an issue of BET that no row records,
// while a shared fact of BET holds that issue's key (as an unlabelled issue's update does). The
// fence reads the row's project from the issue's key where no tree is recorded, refuses the first
// attempt (LGT04), and the operation runs again holding BET's barrier, so it waits for BET's fact.
// Control: the exclusive fence passing a row whose issue has no recorded tree, as it did: the write
// commits while BET's fact still holds BET-9's key (review of #9298, finding 9).
func TestAnExclusiveWriteOfAnotherProjectsUnrecordedIssueWaitsForItsKey(t *testing.T) {
	t.Parallel()
	legion, bet := twoProjectStores(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	held, finish := make(chan struct{}), make(chan struct{})
	let := sync.OnceFunc(func() { close(finish) })
	t.Cleanup(let)
	betDone := make(chan error, 1)
	betScope := treelock.Scope{Kind: treelock.KindTrees, OptionalIssues: []string{"BET-9"}, IssueKeys: []string{"BET-9"}}
	go func() {
		betDone <- TransactScoped(ctx, bet.Pool(), "BET's update of BET-9", betScope, func(ctx context.Context, tx pgx.Tx) error {
			close(held)
			<-finish
			return nil
		})
	}()
	<-held
	var attempts int
	legionDone := make(chan error, 1)
	go func() {
		legionDone <- TransactScoped(ctx, legion.Pool(), "LEGION's exclusive operation", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			attempts++
			_, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
				values ('supervise', 'BET-9', '{}', 0, now(), '')`)
			return err
		})
	}()
	var ended error
	endedEarly := false
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "LEGION's operation waiting on BET's barrier in exclusive mode", func() bool {
		select {
		case ended = <-legionDone:
			endedEarly = true
			return true
		default:
		}
		var n int
		_ = legion.Pool().QueryRow(ctx, `select count(*) from pg_locks where locktype = 'advisory' and classid = 1208004
			and objid::int = hashtext('BET') and mode = 'ExclusiveLock' and not granted
			and database = (select oid from pg_database where datname = current_database())`).Scan(&n)
		return n == 1
	})
	let()
	if err := <-betDone; err != nil {
		t.Fatal(err)
	}
	if endedEarly {
		t.Fatalf("LEGION's write ended while BET's fact held BET-9's key (err %v, %d attempts)", ended, attempts)
	}
	if err := <-legionDone; err != nil {
		t.Fatal(err)
	}
	if attempts != 2 {
		t.Fatalf("LEGION's operation ran %d times, want 2: refused once by the fence, then holding BET's barrier", attempts)
	}
}
