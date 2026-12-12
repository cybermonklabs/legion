package engine

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"
)

const (
	// Workers is how many tasks run at once by default (Config.Workers).
	Workers = 8
	// QueueBound is how many tasks wait or run at once by default (Config.QueueBound). A Submit
	// past it waits for a place holding nothing.
	QueueBound = 1024
	// FactsConnections is the connections of class facts the engine holds at most: one per worker
	// and the message pump's read.
	FactsConnections = Workers + 1
)

// Config is what New builds an engine from.
type Config struct {
	// Project is the project whose messages the engine sends and pumps; "" sends and pumps none.
	Project string
	// Owners is the owner table Submit checks each fact against; nil checks none.
	Owners *Owners
	// Workers is how many tasks run at once; 0 is Workers.
	Workers int
	// QueueBound is how many tasks wait or run at once; 0 is QueueBound.
	QueueBound int
	// Log is where the engine writes; nil is slog.Default().
	Log *slog.Logger
	// Now is the engine's clock; nil is time.Now.
	Now func() time.Time
}

// Engine runs tasks on their keys: one task per key at a time, in the order they were submitted on
// that key, at most Workers at once and at most QueueBound waiting or running.
type Engine struct {
	project    string
	owners     *Owners
	workers    int
	queueBound int
	log        *slog.Logger
	now        func() time.Time
	// places holds one token per task that waits or runs; Submit waits on it holding nothing.
	places chan struct{}

	mu  sync.Mutex
	seq uint64
	// queues is each key's waiting and running tasks in submission order. A task runs only at the
	// head of each of its queues and stays there until it is released. An empty queue is deleted,
	// so the map holds at most maxTaskKeys × QueueBound keys.
	queues map[Key][]*run
	// pending is the tasks that wait for a start, in submission order.
	pending []*run
	// holders is how many running tasks hold each key: 1, unless the scheduler is wrong
	// (Series.KeysOnTwoWorkers).
	holders map[Key]int
	// flight is how many tasks of each counted root are between the end of their handlers and the
	// end of their commit; each holds a worker, so it holds at most Workers roots.
	flight map[Root]int
	series Series
}

// run is one submitted task's place in the scheduler.
type run struct {
	seq      uint64
	keys     []Key
	root     Root
	queuedAt time.Time
	// start is closed when the task starts.
	start chan struct{}
	// started, inFlight and released are read and written under Engine.mu.
	started, inFlight, released bool
}

// New is an engine of cfg.
func New(cfg Config) (*Engine, error) {
	workers, queueBound := cfg.Workers, cfg.QueueBound
	if workers == 0 {
		workers = Workers
	}
	if queueBound == 0 {
		queueBound = QueueBound
	}
	if workers < 0 || queueBound < 0 {
		return nil, fmt.Errorf("engine: workers %d and queue bound %d must not be negative", cfg.Workers, cfg.QueueBound)
	}
	log, now := cfg.Log, cfg.Now
	if log == nil {
		log = slog.Default()
	}
	if now == nil {
		now = time.Now
	}
	e := &Engine{
		project: cfg.Project, owners: cfg.Owners, workers: workers, queueBound: queueBound, log: log, now: now,
		places: make(chan struct{}, queueBound),
		queues: map[Key][]*run{}, holders: map[Key]int{}, flight: map[Root]int{},
	}
	e.series.Workers = workers
	return e, nil
}

// Submit runs t once it heads the queue of each of its keys and a worker is free, and returns
// when t's Open has returned. It refuses an invalid task (ErrInvalidTask), a fact whose kind the
// owner table does not list (ErrUnownedFact), and a task on a key the submitting context's own
// task still holds (ErrSelfWait), each before t's Open runs. A Submit whose ctx ends while it
// waits returns ctx's error and leaves no place, key position or connection behind.
func (e *Engine) Submit(ctx context.Context, t Task) (Done, error) {
	if err := checkTask(&t); err != nil {
		return Done{}, err
	}
	if err := e.checkOwner(t.Fact); err != nil {
		return Done{}, err
	}
	keys := lockOrder(t.Keys)
	if outer := scopeOf(ctx); outer != nil && outer.engine == e && overlaps(outer.run.keys, keys) && !e.isReleased(outer.run) {
		return Done{}, fmt.Errorf("%w: %q inside %q on %v", ErrSelfWait, t.Name, outer.name, keys)
	}
	select {
	case e.places <- struct{}{}:
	case <-ctx.Done():
		return Done{}, ctx.Err()
	}
	r := e.enqueue(keys, t.Root)
	select {
	case <-r.start:
	case <-ctx.Done():
		e.release(r)
		return Done{}, ctx.Err()
	}
	scope := &taskScope{engine: e, run: r, name: t.Name, fact: t.Fact}
	defer e.release(r)
	err := t.Open(withScope(ctx, scope))
	return scope.done, err
}

// checkOwner returns ErrUnownedFact for a fact the owner table does not list, and ErrInvalidTask
// for a mark whose policy is not its owner row's.
func (e *Engine) checkOwner(f *FactMark) error {
	if f == nil || e.owners == nil {
		return nil
	}
	row, err := e.owners.Check(f.Kind)
	if err != nil {
		return err
	}
	if row.Repeat != f.Repeat {
		return fmt.Errorf("%w: fact %s is marked %s, and its owner table says %s", ErrInvalidTask, f.Kind, f.Repeat, row.Repeat)
	}
	return nil
}

// enqueue gives a task that holds a place the next sequence number, appends it to each of its
// keys' queues, and starts it if it can start now.
func (e *Engine) enqueue(keys []Key, root Root) *run {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.seq++
	r := &run{seq: e.seq, keys: keys, root: root, queuedAt: e.now(), start: make(chan struct{})}
	e.series.QueuedTasks++
	e.series.PeakQueuedTasks = max(e.series.PeakQueuedTasks, e.series.QueuedTasks)
	for _, key := range keys {
		e.queues[key] = append(e.queues[key], r)
	}
	e.pending = append(e.pending, r)
	e.promoteLocked()
	return r
}

// promoteLocked starts, in submission order, each waiting task that heads every one of its queues
// while a worker is free. The waiting task of the lowest sequence number waits only on running
// tasks, which each end, so the scheduler cannot deadlock.
func (e *Engine) promoteLocked() {
	kept := e.pending[:0]
	for _, r := range e.pending {
		if e.series.BusyWorkers < e.workers && e.headsLocked(r) {
			e.startLocked(r)
			continue
		}
		kept = append(kept, r)
	}
	clear(e.pending[len(kept):])
	e.pending = kept
}

// headsLocked reports whether r heads the queue of each of its keys.
func (e *Engine) headsLocked(r *run) bool {
	for _, key := range r.keys {
		if queue := e.queues[key]; len(queue) == 0 || queue[0] != r {
			return false
		}
	}
	return true
}

// startLocked gives r a worker and its keys. A key another running task holds is counted
// (Series.KeysOnTwoWorkers): the scheduler never starts such a task.
func (e *Engine) startLocked(r *run) {
	r.started = true
	e.series.BusyWorkers++
	e.series.PeakBusyWorkers = max(e.series.PeakBusyWorkers, e.series.BusyWorkers)
	e.series.Tasks++
	e.series.QueueWait += e.now().Sub(r.queuedAt)
	for _, key := range r.keys {
		if e.holders[key] > 0 {
			e.series.KeysOnTwoWorkers++
		}
		e.holders[key]++
	}
	close(r.start)
}

// release ends r's hold, once: it leaves flight, frees r's keys, its worker and its place, and
// starts what can start now.
func (e *Engine) release(r *run) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if r.released {
		return
	}
	r.released = true
	e.leaveFlightLocked(r)
	if r.started {
		e.series.BusyWorkers--
		for _, key := range r.keys {
			if e.holders[key]--; e.holders[key] == 0 {
				delete(e.holders, key)
			}
		}
	} else {
		e.pending = slices.DeleteFunc(e.pending, func(p *run) bool { return p == r })
	}
	for _, key := range r.keys {
		queue := slices.DeleteFunc(e.queues[key], func(p *run) bool { return p == r })
		if len(queue) == 0 {
			delete(e.queues, key)
		} else {
			e.queues[key] = queue
		}
	}
	e.series.QueuedTasks--
	<-e.places
	e.promoteLocked()
}

// isReleased reports whether r has been released.
func (e *Engine) isReleased(r *run) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return r.released
}

// enterFlight counts r among the tree commits in flight: its handlers have ended and its commit
// has not.
func (e *Engine) enterFlight(r *run) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if r.released || r.inFlight || !r.root.counted() {
		return
	}
	r.inFlight = true
	e.flight[r.root]++
	e.series.TreeCommitsInFlight = len(e.flight)
	e.series.PeakTreeCommitsInFlight = max(e.series.PeakTreeCommitsInFlight, e.series.TreeCommitsInFlight)
}

func (e *Engine) leaveFlightLocked(r *run) {
	if !r.inFlight {
		return
	}
	r.inFlight = false
	if e.flight[r.root]--; e.flight[r.root] == 0 {
		delete(e.flight, r.root)
	}
	e.series.TreeCommitsInFlight = len(e.flight)
}

// taskScope is a running task as its context carries it.
type taskScope struct {
	engine *Engine
	run    *run
	name   string
	fact   *FactMark
	done   Done
}

type scopeKey struct{}

func withScope(ctx context.Context, s *taskScope) context.Context {
	return context.WithValue(ctx, scopeKey{}, s)
}

func scopeOf(ctx context.Context) *taskScope {
	s, _ := ctx.Value(scopeKey{}).(*taskScope)
	return s
}

// alone runs each task at once on the caller's goroutine: no queue, no worker, no key.
type alone struct{}

// Alone is a Submitter with no queue and no workers, for a pool that has no engine: it checks a
// task and runs its Open at once.
func Alone() Submitter { return alone{} }

func (alone) Submit(ctx context.Context, t Task) (Done, error) {
	if err := checkTask(&t); err != nil {
		return Done{}, err
	}
	scope := &taskScope{name: t.Name, fact: t.Fact, run: &run{keys: lockOrder(t.Keys), root: t.Root}}
	err := t.Open(withScope(ctx, scope))
	return scope.done, err
}
