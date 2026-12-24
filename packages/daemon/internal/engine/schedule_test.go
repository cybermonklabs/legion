package engine_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// newEngine is an engine of cfg, failing the test on New's error.
func newEngine(t *testing.T, cfg engine.Config) *engine.Engine {
	t.Helper()
	e, err := engine.New(cfg)
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	return e
}

// task is a task on keys of no tree whose Open is open.
func task(name string, open func(ctx context.Context) error, keys ...engine.Key) engine.Task {
	return engine.Task{Name: name, Keys: keys, Root: engine.NoTree(), Open: open}
}

// submitInOrder submits n tasks from n goroutines, each only after the one before it has taken its
// place in the queues (Series.QueuedTasks counts it), so the engine sees them in index order.
// Nothing may end before every task is submitted: the caller's bodies wait on a gate. The returned
// wait blocks until every Submit has returned, or bound has passed, and fails the test on any
// Submit's error or on the bound.
func submitInOrder(t *testing.T, e *engine.Engine, n int, build func(i int) engine.Task) (wait func(bound time.Duration)) {
	t.Helper()
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = e.Submit(context.Background(), build(i))
		}()
		testwait.Eventually(t, fmt.Sprintf("task %d takes its place", i), func() bool { return e.Series().QueuedTasks == i+1 })
	}
	return func(bound time.Duration) {
		t.Helper()
		returned := make(chan struct{})
		go func() { wg.Wait(); close(returned) }()
		select {
		case <-returned:
		case <-time.After(bound):
			t.Fatalf("the %d Submits did not all return within %s", n, bound)
		}
		for i, err := range errs {
			if err != nil {
				t.Errorf("Submit of task %d: %v", i, err)
			}
		}
	}
}

// Three keys get forty tasks each from forty goroutines in a known order, on four workers. On each
// key no two tasks' runs overlap and the runs follow the order of submission, and no key ever runs
// on two workers. Each task stays in its body until every task the engine started has entered its
// own, so a second task the engine started on a held key enters before the first one leaves.
func TestOneTaskPerKeyRunsAtATime(t *testing.T) {
	t.Parallel()
	const perKey = 40
	keys := []engine.Key{engine.Tree("A"), engine.Tree("B"), engine.Tree("C")}
	e := newEngine(t, engine.Config{Workers: 4})
	gate := make(chan struct{})
	type event struct {
		task  int
		enter bool
	}
	var mu sync.Mutex
	events := map[engine.Key][]event{}
	record := func(key engine.Key, i int, enter bool) {
		mu.Lock()
		defer mu.Unlock()
		events[key] = append(events[key], event{i, enter})
	}
	n := perKey * len(keys)
	var entered atomic.Uint64
	wait := submitInOrder(t, e, n, func(i int) engine.Task {
		key := keys[i%len(keys)]
		return task(fmt.Sprintf("task %d", i), func(context.Context) error {
			<-gate
			record(key, i, true)
			entered.Add(1)
			testwait.Eventually(t, "every task the engine started enters its body", func() bool { return entered.Load() == e.Series().Tasks })
			record(key, i, false)
			return nil
		}, key)
	})
	close(gate)
	wait(60 * time.Second)
	for _, key := range keys {
		got := events[key]
		if len(got) != 2*perKey {
			t.Fatalf("key %s ran %d events, want %d", key, len(got), 2*perKey)
		}
		last := -1
		for j := 0; j < len(got); j += 2 {
			enter, exit := got[j], got[j+1]
			if !enter.enter || exit.enter || enter.task != exit.task {
				t.Fatalf("key %s: runs overlap at event %d: %+v then %+v (all: %+v)", key, j, enter, exit, got)
			}
			if enter.task <= last {
				t.Fatalf("key %s: task %d ran after task %d, against the order of submission", key, enter.task, last)
			}
			last = enter.task
		}
	}
	if s := e.Series(); s.KeysOnTwoWorkers != 0 {
		t.Fatalf("KeysOnTwoWorkers = %d, want 0", s.KeysOnTwoWorkers)
	}
}

// Twelve tasks on twelve keys block on a gate, on three workers: three run at once, and no fourth
// starts while they hold their workers.
func TestAtMostEWorkersRunTasks(t *testing.T) {
	t.Parallel()
	const workers, tasks = 3, 12
	e := newEngine(t, engine.Config{Workers: workers})
	gate := make(chan struct{})
	var running, most atomic.Int64
	var wg sync.WaitGroup
	for i := range tasks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := e.Submit(context.Background(), task(fmt.Sprintf("task %d", i), func(context.Context) error {
				now := running.Add(1)
				for prev := most.Load(); now > prev && !most.CompareAndSwap(prev, now); prev = most.Load() {
				}
				<-gate
				running.Add(-1)
				return nil
			}, engine.Tree(fmt.Sprintf("T%d", i))))
			if err != nil {
				t.Errorf("Submit of task %d: %v", i, err)
			}
		}()
	}
	testwait.Eventually(t, "the workers fill", func() bool { return running.Load() >= workers })
	testwait.Eventually(t, "every task takes its place", func() bool { return e.Series().QueuedTasks == tasks })
	if testwait.Holds(200*time.Millisecond, 10*time.Millisecond, func() bool { return running.Load() > workers }) {
		t.Fatalf("%d tasks ran at once on %d workers", running.Load(), workers)
	}
	close(gate)
	wg.Wait()
	if got := most.Load(); got != workers {
		t.Fatalf("at most %d tasks ran at once, want %d", got, workers)
	}
}

// Tasks of one to three keys out of four, submitted in a random order on two workers, all end, and
// on each key they run in the order they were submitted, whichever other keys each also holds.
func TestMultiKeyTasksKeepOneOrderInMemory(t *testing.T) {
	t.Parallel()
	seed := time.Now().UnixNano()
	t.Logf("seed %d", seed)
	random := rand.New(rand.NewPCG(uint64(seed), 0))
	pool := []engine.Key{engine.Tree("a"), engine.Tree("b"), engine.Tree("c"), engine.Tree("d")}
	const tasks = 200
	plans := make([][]engine.Key, tasks)
	for i := range plans {
		for _, j := range random.Perm(len(pool))[:1+random.IntN(3)] {
			plans[i] = append(plans[i], pool[j])
		}
	}
	e := newEngine(t, engine.Config{Workers: 2})
	gate := make(chan struct{})
	var mu sync.Mutex
	order := map[engine.Key][]int{}
	want := map[engine.Key]int{}
	for _, plan := range plans {
		for _, key := range plan {
			want[key]++
		}
	}
	wait := submitInOrder(t, e, tasks, func(i int) engine.Task {
		return task(fmt.Sprintf("task %d", i), func(context.Context) error {
			<-gate
			mu.Lock()
			defer mu.Unlock()
			for _, key := range plans[i] {
				order[key] = append(order[key], i)
			}
			return nil
		}, plans[i]...)
	})
	close(gate)
	wait(60 * time.Second)
	for _, key := range pool {
		got := order[key]
		if len(got) != want[key] {
			t.Fatalf("key %s ran %d tasks, want %d (seed %d)", key, len(got), want[key], seed)
		}
		for j := 1; j < len(got); j++ {
			if got[j] <= got[j-1] {
				t.Fatalf("key %s: task %d ran after task %d (seed %d)", key, got[j], got[j-1], seed)
			}
		}
	}
}

// With a queue bound of two, a third Submit waits for a place; when its context ends it returns the
// context's error and leaves the two places it waited behind as they were. A Submit whose context
// ends while it waits behind another task on its key leaves no position on that key: the next task
// on the key runs once the first ends.
func TestSubmitWaitsAtTheQueueBoundHoldingNothing(t *testing.T) {
	t.Parallel()
	st := storeRig(t, "")
	e := newEngine(t, engine.Config{QueueBound: 2, Pool: st.PG()})
	gate := make(chan struct{})
	pids := make(chan int32, 2)
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := e.Submit(context.Background(), engine.Task{
				Name: "held", Keys: []engine.Key{engine.Tree(fmt.Sprint(i))}, Root: engine.NoTree(),
				Open: engine.Write(st.PG(), func(ctx context.Context, tx pg.Tx, _ engine.Turn) (engine.Outcome, error) {
					var pid int32
					if err := tx.QueryRow(ctx, pg.Observe(`select pg_backend_pid()`)).Scan(&pid); err != nil {
						return engine.Outcome{}, err
					}
					pids <- pid
					<-gate
					return engine.Outcome{}, nil
				}),
			})
			if err != nil {
				t.Errorf("Submit of a held task: %v", err)
			}
		}()
	}
	first := testwait.Receive(t, "first held transaction's backend", pids)
	second := testwait.Receive(t, "second held transaction's backend", pids)
	if first == second {
		t.Fatal("the two held transactions share a backend")
	}
	testwait.Eventually(t, "both held backends are idle in their transactions", func() bool {
		return count(t, st, `select count(*) from pg_stat_activity where pid = any($1) and state = 'idle in transaction'`, []int32{first, second}) == 2
	})
	backends := count(t, st, `select count(*) from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid()`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	opened := make(chan struct{}, 1)
	waiting := make(chan error, 1)
	go func() {
		_, err := e.Submit(ctx, task("third", func(context.Context) error { opened <- struct{}{}; return nil }, engine.Tree("third")))
		waiting <- err
	}()
	if testwait.Holds(150*time.Millisecond, 10*time.Millisecond, func() bool {
		return count(t, st, `select count(*) from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid()`) != backends
	}) {
		t.Fatal("the waiting Submit took a database connection")
	}
	cancel()
	if err := testwait.Receive(t, "the waiting Submit returns", waiting); !errors.Is(err, context.Canceled) {
		t.Fatalf("Submit past the queue bound returned %v, want context.Canceled", err)
	}
	select {
	case <-opened:
		t.Fatal("the task that never got a place was opened")
	default:
	}
	if s := e.Series(); s.QueuedTasks != 2 {
		t.Fatalf("QueuedTasks = %d after the waiting Submit gave up, want 2", s.QueuedTasks)
	}
	close(gate)
	wg.Wait()

	held, release := make(chan struct{}), make(chan struct{})
	key := engine.Tree("shared")
	go func() {
		_, _ = e.Submit(context.Background(), task("first", func(context.Context) error { close(held); <-release; return nil }, key))
	}()
	<-held
	behind, giveUp := context.WithCancel(context.Background())
	waited := make(chan error, 1)
	go func() {
		_, err := e.Submit(behind, task("behind", func(context.Context) error { return errors.New("the task that gave up was opened") }, key))
		waited <- err
	}()
	testwait.Eventually(t, "the second task waits behind the first", func() bool { return e.Series().QueuedTasks == 2 })
	giveUp()
	if err := testwait.Receive(t, "the waiting Submit's answer", waited); !errors.Is(err, context.Canceled) {
		t.Fatalf("Submit behind a running task on its key returned %v, want context.Canceled", err)
	}
	close(release)
	ran := make(chan struct{})
	go func() {
		_, _ = e.Submit(context.Background(), task("next", func(context.Context) error { close(ran); return nil }, key))
	}()
	testwait.Receive(t, "the next task on the key runs", ran)
	testwait.Eventually(t, "every place is free", func() bool { return e.Series().QueuedTasks == 0 })
}

// A task outside a transaction cannot wait for another task while holding a worker.
func TestASubmitOnAKeyItsTaskHoldsIsRefused(t *testing.T) {
	t.Parallel()
	e := newEngine(t, engine.Config{})
	var inner, other error
	otherRan := false
	_, err := e.Submit(context.Background(), task("outer", func(ctx context.Context) error {
		// Bounded, so an engine that queues the task behind its own holder answers the deadline
		// rather than hanging the test.
		bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		_, inner = e.Submit(bounded, task("same key", func(context.Context) error { return nil }, engine.Tree("A"), engine.Tree("B")))
		_, other = e.Submit(bounded, task("other key", func(context.Context) error { otherRan = true; return nil }, engine.Tree("C")))
		return nil
	}, engine.Tree("A")))
	if err != nil {
		t.Fatalf("Submit of the outer task: %v", err)
	}
	if !errors.Is(inner, engine.ErrSelfWait) {
		t.Fatalf("a task's Submit on a key it holds returned %v, want ErrSelfWait", inner)
	}
	if !errors.Is(other, engine.ErrSelfWait) || otherRan {
		t.Fatalf("a task's Submit on another key returned %v (ran %t), want ErrSelfWait", other, otherRan)
	}
}

func TestNestedSubmitOutsideTransactionWithOneWorkerIsRefused(t *testing.T) {
	t.Parallel()
	e := newEngine(t, engine.Config{Workers: 1})
	var nested error
	_, err := e.Submit(context.Background(), task("outer", func(ctx context.Context) error {
		bounded, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancel()
		_, nested = e.Submit(bounded, task("inner", func(context.Context) error { return nil }, engine.Tree("B")))
		return nil
	}, engine.Tree("A")))
	if err != nil || !errors.Is(nested, engine.ErrSelfWait) {
		t.Fatalf("outer = %v, nested = %v; want ErrSelfWait, not a worker deadlock", err, nested)
	}
}

func TestNestedSubmitOutsideTransactionWithAFullQueueIsRefused(t *testing.T) {
	t.Parallel()
	e := newEngine(t, engine.Config{Workers: 2, QueueBound: 2})
	entered, release := make(chan struct{}), make(chan struct{})
	outerDone := make(chan error, 1)
	innerDone := make(chan error, 1)
	go func() {
		_, err := e.Submit(context.Background(), task("outer", func(ctx context.Context) error {
			close(entered)
			<-release
			bounded, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
			defer cancel()
			_, err := e.Submit(bounded, task("inner", func(context.Context) error { return nil }, engine.Tree("B")))
			innerDone <- err
			return nil
		}, engine.Tree("A")))
		outerDone <- err
	}()
	testwait.Receive(t, "the outer task starts", entered)
	behind := make(chan error, 1)
	go func() {
		_, err := e.Submit(context.Background(), task("behind", func(context.Context) error { return nil }, engine.Tree("A")))
		behind <- err
	}()
	testwait.Eventually(t, "the queue fills behind the outer task", func() bool { return e.Series().QueuedTasks == 2 })
	close(release)
	if err := testwait.Receive(t, "the nested submission returns", innerDone); !errors.Is(err, engine.ErrSelfWait) {
		t.Errorf("nested submit returned %v, want ErrSelfWait", err)
	}
	if err := testwait.Receive(t, "the outer task returns", outerDone); err != nil {
		t.Error(err)
	}
	if err := testwait.Receive(t, "the queued task returns", behind); err != nil {
		t.Error(err)
	}
}

// Submit refuses, before it opens anything, a task with no key, an invalid key, the global key
// beside another, more keys than a task may hold, no root, no Open, or a fact mark with no id or
// policy.
func TestSubmitRefusesAnInvalidTaskBeforeOpeningIt(t *testing.T) {
	t.Parallel()
	e := newEngine(t, engine.Config{})
	open := func(context.Context) error { t.Error("an invalid task was opened"); return nil }
	tooMany := make([]engine.Key, 17)
	for i := range tooMany {
		tooMany[i] = engine.Tree(fmt.Sprint(i))
	}
	for name, task := range map[string]engine.Task{
		"no key":          {Root: engine.NoTree(), Open: open},
		"zero key":        {Keys: []engine.Key{{}}, Root: engine.NoTree(), Open: open},
		"empty tree":      {Keys: []engine.Key{engine.Tree("")}, Root: engine.NoTree(), Open: open},
		"global beside":   {Keys: []engine.Key{engine.Global(), engine.Tree("A")}, Root: engine.AllTrees(), Open: open},
		"too many keys":   {Keys: tooMany, Root: engine.NoTree(), Open: open},
		"no root":         {Keys: []engine.Key{engine.Tree("A")}, Open: open},
		"empty tree root": {Keys: []engine.Key{engine.Tree("A")}, Root: engine.TreeRoot(""), Open: open},
		"no open":         {Keys: []engine.Key{engine.Tree("A")}, Root: engine.NoTree()},
		"mark with no id": {Keys: []engine.Key{engine.Global()}, Root: engine.AllTrees(), Open: open,
			Fact: &engine.FactMark{Kind: "intake.X", Repeat: engine.Final, Source: "dispatch"}},
		"mark with no policy": {Keys: []engine.Key{engine.Global()}, Root: engine.AllTrees(), Open: open,
			Fact: &engine.FactMark{Kind: "intake.X", Source: "dispatch", EventID: "1"}},
	} {
		for submitter, s := range map[string]engine.Submitter{"engine": e, "alone": engine.Alone(nil)} {
			if _, err := s.Submit(context.Background(), task); !errors.Is(err, engine.ErrInvalidTask) {
				t.Errorf("%s: Submit of a task with %s returned %v, want ErrInvalidTask", submitter, name, err)
			}
		}
	}
	if s := e.Series(); s.QueuedTasks != 0 || s.Tasks != 0 {
		t.Fatalf("refused tasks took places or ran: %+v", s)
	}
}

// Alone runs a task at once on the caller's goroutine, with no queue: two tasks on one key run at
// the same time.
func TestAloneRunsTasksAtOnceWithNoQueue(t *testing.T) {
	t.Parallel()
	both := make(chan struct{})
	var wg sync.WaitGroup
	var entered atomic.Int64
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := engine.Alone(nil).Submit(context.Background(), task(fmt.Sprint(i), func(context.Context) error {
				if entered.Add(1) == 2 {
					close(both)
				}
				<-both
				return nil
			}, engine.Global()))
			if err != nil {
				t.Errorf("Alone's Submit: %v", err)
			}
		}()
	}
	testwait.Receive(t, "both tasks on one key run at once", both)
	wg.Wait()
}
