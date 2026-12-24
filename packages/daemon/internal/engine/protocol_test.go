package engine_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The global engine key must serialize engine work across database connections.
func TestTheGlobalKeyTakesTheEngineLock(t *testing.T) {
	t.Parallel()
	st := storeRig(t, `create table written (v text not null)`)
	ctx := context.Background()
	holder, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(1208006, hashtext('global'))`); err != nil {
		t.Fatal(err)
	}
	e := newEngine(t, engine.Config{Pool: st.PG()})
	submitted := make(chan error, 1)
	go func() {
		_, err := e.Submit(ctx, writeTask(st, "global", engine.AllTrees(), "written", "global", engine.Global()))
		submitted <- err
	}()
	testwait.Eventually(t, "the task's backend waits on an advisory lock", func() bool {
		return count(t, st, `select count(*) from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock' and wait_event = 'advisory'`) == 1
	})
	if got := count(t, st, `select count(*) from written`); got != 0 {
		t.Fatalf("the global task wrote %d rows while its key was held elsewhere, want 0", got)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the global task's Submit", submitted); err != nil {
		t.Fatalf("Submit of the global task: %v", err)
	}
	if got := count(t, st, `select count(*) from written`); got != 1 {
		t.Fatalf("the global task wrote %d rows once its key was free, want 1", got)
	}
}

// A Submit inside a task's body joins the body's transaction: it runs at once, with no queue,
// commits in the same transaction, and rolls back with it.
func TestASubmitInATaskBodyJoinsIt(t *testing.T) {
	t.Parallel()
	st := storeRig(t, `create table written (v text not null, xid text not null)`)
	e := newEngine(t, engine.Config{Pool: st.PG()})
	write := func(ctx context.Context, tx pg.Tx, value string) error {
		_, err := tx.Exec(ctx, pg.Write(`insert into written (v, xid) values ($1, pg_current_xact_id()::text)`, value))
		return err
	}
	errOuter := errors.New("the outer task fails after its inner one ran")
	for _, fail := range []bool{true, false} {
		var inner engine.Done
		var innerErr error
		_, err := e.Submit(context.Background(), engine.Task{Name: "outer", Keys: []engine.Key{engine.Global()}, Root: engine.AllTrees(),
			Open: engine.Write(st.PG(), func(ctx context.Context, tx pg.Tx, _ engine.Turn) (engine.Outcome, error) {
				if err := write(ctx, tx, "outer"); err != nil {
					return engine.Outcome{}, err
				}
				inner, innerErr = e.Submit(ctx, engine.Task{Name: "inner", Keys: []engine.Key{engine.Global()}, Root: engine.AllTrees(),
					Open: engine.Write(st.PG(), func(ctx context.Context, tx pg.Tx, _ engine.Turn) (engine.Outcome, error) {
						return engine.Outcome{}, write(ctx, tx, "inner")
					})})
				if fail {
					return engine.Outcome{}, errOuter
				}
				return engine.Outcome{}, innerErr
			})})
		if innerErr != nil || !inner.Ran {
			t.Fatalf("the joined Submit returned %+v, %v; want it run", inner, innerErr)
		}
		if fail {
			if !errors.Is(err, errOuter) {
				t.Fatalf("the failing outer task returned %v, want its own error", err)
			}
			if got := count(t, st, `select count(*) from written`); got != 0 {
				t.Fatalf("the outer task rolled back and %d rows stayed, want its inner task's write gone too", got)
			}
			continue
		}
		if err != nil {
			t.Fatalf("the outer task: %v", err)
		}
		if got := count(t, st, `select count(distinct xid) from written where v in ('outer', 'inner')`); got != 1 {
			t.Fatalf("the outer and the inner task wrote in %d transactions, want one", got)
		}
	}
	if s := e.Series(); s.Tasks != 2 {
		t.Fatalf("the engine started %d tasks, want 2: a joined task takes no queue place", s.Tasks)
	}
}

// A hook a task registers to run before the next task runs before the next task on the task's key
// starts: when it runs, the engine has started only the first task.
func TestBeforeNextHooksRunBeforeTheNextTaskOnTheKey(t *testing.T) {
	t.Parallel()
	st := storeRig(t, "")
	e := newEngine(t, engine.Config{Pool: st.PG()})
	key := engine.Tree("K")
	var mu sync.Mutex
	var order []string
	record := func(what string) {
		mu.Lock()
		defer mu.Unlock()
		order = append(order, what)
	}
	first := make(chan error, 1)
	var startedAtHook uint64
	go func() {
		_, err := e.Submit(context.Background(), engine.Task{Name: "first", Keys: []engine.Key{key}, Root: engine.RootOf(key),
			Open: engine.Write(st.PG(), func(ctx context.Context, _ pg.Tx, _ engine.Turn) (engine.Outcome, error) {
				engine.OnCommitBeforeNext(ctx, func() { startedAtHook = e.Series().Tasks; record("before next") })
				testwait.Eventually(t, "the second task waits behind the first", func() bool { return e.Series().QueuedTasks == 2 })
				return engine.Outcome{}, nil
			})})
		first <- err
	}()
	testwait.Eventually(t, "the first task runs", func() bool { return e.Series().BusyWorkers == 1 })
	_, err := e.Submit(context.Background(), engine.Task{Name: "second", Keys: []engine.Key{key}, Root: engine.RootOf(key),
		Open: engine.Write(st.PG(), func(context.Context, pg.Tx, engine.Turn) (engine.Outcome, error) {
			record("second")
			return engine.Outcome{}, nil
		})})
	if err != nil {
		t.Fatalf("the second task: %v", err)
	}
	if err := testwait.Receive(t, "the first task's Submit", first); err != nil {
		t.Fatalf("the first task: %v", err)
	}
	if startedAtHook != 1 {
		t.Fatalf("the hook ran when the engine had started %d tasks, want 1: the second task started before it", startedAtHook)
	}
	if !slices.Equal(order, []string{"before next", "second"}) {
		t.Fatalf("order %v, want the hook before the second task", order)
	}
}

// A commit hook registered after the task's release runs once the task's key is free: a Submit on
// that key from the hook runs, neither refused as a wait on itself nor stuck behind its task.
func TestALaterCommitHookCanSubmitOnTheKeyItsTaskHeld(t *testing.T) {
	t.Parallel()
	st := storeRig(t, `create table written (v text not null)`)
	e := newEngine(t, engine.Config{Pool: st.PG()})
	key := engine.Tree("K")
	fromHook := make(chan error, 1)
	_, err := e.Submit(context.Background(), engine.Task{Name: "first", Keys: []engine.Key{key}, Root: engine.RootOf(key),
		Open: engine.Write(st.PG(), func(ctx context.Context, _ pg.Tx, _ engine.Turn) (engine.Outcome, error) {
			pg.OnCommit(ctx, func() {
				_, err := e.Submit(ctx, writeTask(st, "from the hook", engine.RootOf(key), "written", "hook", key))
				fromHook <- err
			})
			return engine.Outcome{}, nil
		})})
	if err != nil {
		t.Fatalf("the first task: %v", err)
	}
	if err := testwait.Receive(t, "the hook's Submit", fromHook); err != nil {
		t.Fatalf("the hook's Submit on its task's key: %v", err)
	}
	if got := count(t, st, `select count(*) from written where v = 'hook'`); got != 1 {
		t.Fatalf("the hook's task wrote %d rows, want 1", got)
	}
}

// layerPool is a layer pool over its own pgx pool of dsn.
func layerPool(t *testing.T, dsn string) *pg.Pool {
	t.Helper()
	raw, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(raw.Close)
	return pg.Wrap(raw)
}

// faultRig is a clone with a table fault_marker (v text), the layer pool direct over it, and the
// layer pool faulted over a proxy whose fault breaks a COMMIT of a transaction that wrote to it.
func faultRig(t *testing.T) (direct, faulted *pg.Pool, fault *testdb.CommitFault) {
	t.Helper()
	dsn := testpg.Clone(t, "legion_engine_test")
	proxied, fault := testdb.CommitFaults(t, dsn)
	direct, faulted = layerPool(t, dsn), layerPool(t, proxied)
	if err := direct.Write(context.Background(), func(ctx context.Context, tx pg.Tx) error {
		_, err := tx.Exec(ctx, pg.Write(`create table fault_marker (v text not null)`))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return direct, faulted, fault
}

// A task whose commit outcome the store cannot say hands its key on as its Open returns: the next
// task on the key runs while the first task's commit hooks still wait for the store's answer.
func TestAnUnknownCommitOutcomeHandsTheKeyOnAtOnce(t *testing.T) {
	t.Parallel()
	direct, faulted, fault := faultRig(t)
	e := newEngine(t, engine.Config{Pool: direct})
	key := engine.Tree("K")
	fired := fault.Cut("fault_marker", testdb.CutAfterCommitRefusing)
	hookRan := make(chan struct{})
	first := make(chan error, 1)
	go func() {
		_, err := e.Submit(context.Background(), engine.Task{Name: "lost reply", Keys: []engine.Key{key}, Root: engine.RootOf(key),
			Open: engine.Write(faulted, func(ctx context.Context, tx pg.Tx, _ engine.Turn) (engine.Outcome, error) {
				pg.OnCommit(ctx, func() { close(hookRan) })
				return engine.Outcome{}, insert(ctx, tx, "fault_marker", "first")
			})})
		first <- err
	}()
	testdb.Met(t, fired)
	if err := testwait.Receive(t, "the first task's Submit", first); !errors.Is(err, pg.ErrCommitOutcomeUnknown) {
		t.Fatalf("the task whose commit reply was lost returned %v, want ErrCommitOutcomeUnknown", err)
	}
	next := make(chan error, 1)
	go func() {
		_, err := e.Submit(context.Background(), engine.Task{Name: "next", Keys: []engine.Key{key}, Root: engine.RootOf(key),
			Open: engine.Write(direct, func(context.Context, pg.Tx, engine.Turn) (engine.Outcome, error) { return engine.Outcome{}, nil })})
		next <- err
	}()
	if err := testwait.ReceiveWithin(t, 5*time.Second, "the next task on the key", "the key passes on when the first task's Open returns", next); err != nil {
		t.Fatalf("the next task on the key: %v", err)
	}
	select {
	case <-hookRan:
		t.Fatal("the first task's commit hook ran although the store could not say whether it committed: the test proved nothing")
	default:
	}
}

// A fact task whose commit reply is lost is settled by its transaction's id, which the opening
// batch read: one the store says committed returns its turn with its mark kept, so its next
// delivery is a repeat; one the store says never committed returns the commit's error with no mark,
// so its next delivery applies.
func TestALostCommitReplyIsSettledByTheTransactionsID(t *testing.T) {
	t.Parallel()
	direct, faulted, fault := faultRig(t)
	const kind engine.Kind = "test.lost"
	e := newEngine(t, engine.Config{Pool: direct, Owners: finalFactOwners(t, kind)})
	deliver := func(pool *pg.Pool, event string) (engine.Done, error) {
		return e.Submit(context.Background(), engine.Task{Name: "fact " + event, Keys: []engine.Key{engine.Tree("K")}, Root: engine.TreeRoot("K"),
			Fact: &engine.FactMark{Kind: kind, Repeat: engine.Final, Source: "test", EventID: event},
			Open: engine.Write(pool, func(ctx context.Context, tx pg.Tx, turn engine.Turn) (engine.Outcome, error) {
				if !turn.Applies {
					return engine.Outcome{}, nil
				}
				return engine.Outcome{}, insert(ctx, tx, "fault_marker", event)
			})})
	}
	for _, c := range []struct {
		cut       testdb.Cut
		event     string
		committed bool
	}{
		{testdb.CutAfterCommit, "committed", true},
		{testdb.CutBeforeCommit, "rolled back", false},
	} {
		fired := fault.Cut("fault_marker", c.cut)
		done, err := deliver(faulted, c.event)
		testdb.Met(t, fired)
		switch {
		case c.committed && (err != nil || !done.Ran || done.Turn != (engine.Turn{Applies: true, FirstSeen: true})):
			t.Fatalf("%s: Submit = %+v, %v; want the first delivery's turn and no error", c.event, done, err)
		case !c.committed && (err == nil || errors.Is(err, pg.ErrCommitOutcomeUnknown)):
			t.Fatalf("%s: Submit = %+v, %v; want the error of a commit the store says did not land", c.event, done, err)
		}
		again, err := deliver(direct, c.event)
		if err != nil || again.Turn.Applies == c.committed {
			t.Fatalf("%s: the next delivery = %+v, %v; want it to apply only if the first did not commit", c.event, again, err)
		}
		var rows int
		if err := direct.Read(context.Background(), pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
			return tx.QueryRow(ctx, pg.Read(`select count(*) from fault_marker where v = $1`, c.event)).Scan(&rows)
		}); err != nil || rows != 1 {
			t.Fatalf("%s: fault_marker holds %d rows of the event (%v), want 1", c.event, rows, err)
		}
	}
}

// A task whose route names a key it does not hold runs again on that key; a route that keeps
// moving gives up after MaxReroutes runs again.
func TestATaskWhoseRouteMovedRunsOnItsNewKeys(t *testing.T) {
	t.Parallel()
	st := storeRig(t, `create table written (v text not null)`)
	e := newEngine(t, engine.Config{Pool: st.PG()})
	var routed []engine.Key
	ran := 0
	_, err := e.Submit(context.Background(), engine.Task{Name: "moved", Keys: []engine.Key{engine.Tree("A")}, Root: engine.TreeRoot("A"),
		Route: func(ctx context.Context, tx pg.Tx) ([]engine.Key, error) {
			routed = append(routed, engine.Tree("B"))
			return []engine.Key{engine.Tree("B")}, nil
		},
		Open: engine.Write(st.PG(), func(ctx context.Context, tx pg.Tx, _ engine.Turn) (engine.Outcome, error) {
			ran++
			return engine.Outcome{}, insert(ctx, tx, "written", "moved")
		})})
	if err != nil || ran != 1 || len(routed) != 2 {
		t.Fatalf("a task moved from A to B: err %v, body ran %d times, route read %d times; want it run once on B after two reads", err, ran, len(routed))
	}
	reads := 0
	_, err = e.Submit(context.Background(), engine.Task{Name: "always moving", Keys: []engine.Key{engine.Tree("start")}, Root: engine.NoTree(),
		Route: func(context.Context, pg.Tx) ([]engine.Key, error) {
			reads++
			return []engine.Key{engine.Tree(fmt.Sprintf("moved-%d", reads))}, nil
		},
		Open: engine.Write(st.PG(), func(context.Context, pg.Tx, engine.Turn) (engine.Outcome, error) {
			t.Error("a task whose route never settles ran its body")
			return engine.Outcome{}, nil
		})})
	var moved *engine.RerouteError
	if !errors.As(err, &moved) || reads != engine.MaxReroutes+1 {
		t.Fatalf("a route that never settles: err %v after %d reads, want a RerouteError after %d", err, reads, engine.MaxReroutes+1)
	}
}

// Under Alone the task's Body runs its opening statements itself, in the transaction the layer
// opened: its key's lock is held there and its fact is marked. A transaction the layer did not
// open is refused before the Body sends anything.
func TestAloneRunsTheOpeningStatementsInTheBody(t *testing.T) {
	t.Parallel()
	st := storeRig(t, "")
	var locks int
	const kind engine.Kind = "test.alone"
	alone := engine.Alone(finalFactOwners(t, kind))
	done, err := alone.Submit(context.Background(), engine.Task{
		Name: "alone", Keys: []engine.Key{engine.Tree("A")}, Root: engine.TreeRoot("A"),
		Fact: &engine.FactMark{Kind: kind, Repeat: engine.Final, Source: "test", EventID: "a1"},
		Open: engine.Write(st.PG(), func(ctx context.Context, tx pg.Tx, _ engine.Turn) (engine.Outcome, error) {
			return engine.Outcome{}, tx.QueryRow(ctx, pg.Observe(`select count(*) from pg_locks
				where locktype = 'advisory' and pid = pg_backend_pid() and granted`)).Scan(&locks)
		}),
	})
	if err != nil || done.Turn != (engine.Turn{Applies: true, FirstSeen: true}) {
		t.Fatalf("Alone's task: done %+v, err %v; want it applied and first seen", done, err)
	}
	if locks != 1 {
		t.Fatalf("the task's body held %d advisory locks, want its key's one", locks)
	}
	if !marked(t, st, "a1") {
		t.Fatal("Alone's task left no mark of its fact")
	}

	raw := testpg.ClonePool(t, "legion_engine_test")
	_, err = alone.Submit(context.Background(), engine.Task{
		Name: "raw", Keys: []engine.Key{engine.Tree("A")}, Root: engine.TreeRoot("A"),
		Fact: &engine.FactMark{Kind: kind, Repeat: engine.Final, Source: "test", EventID: "a2"},
		Open: func(ctx context.Context) error {
			return pgx.BeginFunc(ctx, raw, func(raw pgx.Tx) error {
				return engine.Body(ctx, pg.FromRaw(raw, pg.ClassFacts), func(context.Context, engine.Turn) (engine.Outcome, error) {
					t.Error("a task over a transaction the layer did not open ran its handlers")
					return engine.Outcome{}, nil
				})
			})
		},
	})
	if !errors.Is(err, pg.ErrUnrecognizedRawTx) {
		t.Fatalf("a task over a raw transaction = %v, want %v", err, pg.ErrUnrecognizedRawTx)
	}
	var marks int
	if err := raw.QueryRow(context.Background(), `select count(*) from processed_events where source = 'test' and event_id = 'a2'`).Scan(&marks); err != nil || marks != 0 {
		t.Fatalf("the refused task left %d marks (%v), want none", marks, err)
	}
}

// The engine exports the peak of tree commits in flight: two tasks of distinct roots that wait for
// each other after their handlers read 2; two tasks of one root read 1; two tasks of distinct roots
// whose handlers take one shared lock read 1, because the lock holds until the first commits. The
// first to take the lock holds it until the other's handler waits on it; the other's handler, which
// takes it once the first commits, ends once the engine counts the first's commit ended, which is
// after the database released the lock.
func TestTheEngineExportsThePeakOfTreeCommitsInFlight(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		roots  [2]engine.Root
		meet   bool
		shared bool
		want   int
	}{
		{"two roots meeting after their handlers", [2]engine.Root{engine.TreeRoot("A"), engine.TreeRoot("B")}, true, false, 2},
		{"one root", [2]engine.Root{engine.TreeRoot("A"), engine.TreeRoot("A")}, true, false, 1},
		{"two roots sharing a lock in their handlers", [2]engine.Root{engine.TreeRoot("A"), engine.TreeRoot("B")}, false, true, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st := storeRig(t, "")
			e := newEngine(t, engine.Config{Pool: st.PG()})
			var barrier sync.WaitGroup
			barrier.Add(2)
			var tookFirst atomic.Bool
			var wg sync.WaitGroup
			for i, root := range row.roots {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, err := e.Submit(context.Background(), engine.Task{
						Name: fmt.Sprintf("task %d", i), Keys: []engine.Key{engine.Tree(fmt.Sprintf("K%d", i))}, Root: root,
						Open: func(ctx context.Context) error {
							return st.PG().Write(ctx, func(ctx context.Context, tx pg.Tx) error {
								err := engine.Body(ctx, tx, func(ctx context.Context, _ engine.Turn) (engine.Outcome, error) {
									if row.shared {
										if _, err := tx.Exec(ctx, pg.Write(`select pg_advisory_xact_lock(7)`)); err != nil {
											return engine.Outcome{}, err
										}
										if tookFirst.CompareAndSwap(false, true) {
											testwait.Eventually(t, "the other task's handler waits on the shared lock", func() bool {
												return count(t, st, `select count(*) from pg_stat_activity
													where datname = current_database() and wait_event_type = 'Lock' and wait_event = 'advisory'`) == 1
											})
										} else {
											testwait.Eventually(t, "the engine counts the first task's commit ended", func() bool {
												return e.Series().TreeCommitsInFlight == 0
											})
										}
									}
									return engine.Outcome{}, nil
								})
								if row.meet {
									barrier.Done()
									barrier.Wait()
								}
								return err
							})
						},
					})
					if err != nil {
						t.Errorf("task %d: %v", i, err)
					}
				}()
			}
			wg.Wait()
			if s := e.Series(); s.PeakTreeCommitsInFlight != row.want || s.TreeCommitsInFlight != 0 {
				t.Fatalf("peak of tree commits in flight %d (now %d), want %d (now 0)", s.PeakTreeCommitsInFlight, s.TreeCommitsInFlight, row.want)
			}
		})
	}
}
