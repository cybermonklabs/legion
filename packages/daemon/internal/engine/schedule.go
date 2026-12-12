package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

const (
	// Workers is the default and maximum number of concurrent tasks (Config.Workers).
	Workers = 8
	// QueueBound is the default and maximum number of tasks waiting or running
	// (Config.QueueBound). A Submit past it waits for a place holding nothing.
	QueueBound = 1024
	// MaxReroutes is how many times Submit runs a task again on the keys its Route moved it to.
	MaxReroutes = 2
	// FactsConnections is the connections of class facts the engine holds at most: one per worker
	// and the message pump's read.
	FactsConnections = Workers + 1
)

// Config is what New builds an engine from.
type Config struct {
	// Pool is the database the pump reads its due messages from and delivers them on.
	Pool *pg.Pool
	// Project is the project whose messages the engine sends and pumps; "" sends and pumps none.
	Project string
	// Owners is the owner table Submit checks each fact against; nil checks none.
	Owners *Owners
	// Messages are the handlers of the message kinds the pump delivers, at most MaxMessageHandlers.
	Messages []MessageHandler
	// Workers is how many tasks run at once; 0 is Workers, which is also the maximum.
	Workers int
	// QueueBound is how many tasks wait or run at once; 0 is QueueBound, which is also the maximum.
	QueueBound int
	// Log is where the engine writes; nil is slog.Default().
	Log *slog.Logger
	// Now is the engine's clock; nil is time.Now.
	Now func() time.Time
}

// Engine runs tasks on their keys: one task per key at a time, in the order they were submitted on
// that key, at most Workers at once and at most QueueBound waiting or running.
type Engine struct {
	pool       *pg.Pool
	project    string
	owners     *Owners
	workers    int
	queueBound int
	log        *slog.Logger
	now        func() time.Time
	// handlers is each message kind's handler, and kinds their kinds, as the pump's read takes them.
	handlers map[MessageKind]MessageHandler
	kinds    []string
	// wake tells the pump a sent message committed; dropWakes is a test's crash before the wake.
	wake      chan struct{}
	dropWakes atomic.Bool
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

// ErrTwoHandlers is New's refusal of two message handlers of one kind; it names the kind and both
// owners.
var ErrTwoHandlers = errors.New("engine: a message kind has two handlers")

// New is an engine of cfg.
func New(cfg Config) (*Engine, error) {
	workers, queueBound := cfg.Workers, cfg.QueueBound
	if workers == 0 {
		workers = Workers
	}
	if queueBound == 0 {
		queueBound = QueueBound
	}
	if workers < 1 || workers > Workers {
		return nil, fmt.Errorf("engine: workers %d exceed the Workers bound of %d or are negative", cfg.Workers, Workers)
	}
	if queueBound < 1 || queueBound > QueueBound {
		return nil, fmt.Errorf("engine: queue bound %d exceeds QueueBound %d or is negative", cfg.QueueBound, QueueBound)
	}
	if len(cfg.Messages) > MaxMessageHandlers {
		return nil, fmt.Errorf("engine: %d message handlers exceed MaxMessageHandlers %d", len(cfg.Messages), MaxMessageHandlers)
	}
	log, now := cfg.Log, cfg.Now
	if log == nil {
		log = slog.Default()
	}
	if now == nil {
		now = time.Now
	}
	handlers := make(map[MessageKind]MessageHandler, len(cfg.Messages))
	kinds := make([]string, 0, len(cfg.Messages))
	for _, h := range cfg.Messages {
		if h.Kind == "" || h.Handle == nil {
			return nil, fmt.Errorf("engine: a message handler needs a kind and a Handle (kind %q)", h.Kind)
		}
		if first, ok := handlers[h.Kind]; ok {
			return nil, fmt.Errorf("%w: kind %s is handled by %s and by %s", ErrTwoHandlers, h.Kind, first.Owner, h.Owner)
		}
		handlers[h.Kind] = h
		kinds = append(kinds, string(h.Kind))
	}
	slices.Sort(kinds)
	e := &Engine{
		pool: cfg.Pool, project: cfg.Project, owners: cfg.Owners, workers: workers, queueBound: queueBound,
		log: log, now: now, handlers: handlers, kinds: kinds, wake: make(chan struct{}, 1),
		places: make(chan struct{}, queueBound),
		queues: map[Key][]*run{}, holders: map[Key]int{}, flight: map[Root]int{},
	}
	e.series.Workers = workers
	return e, nil
}

// Submit runs t once it heads the queue of each of its keys and a worker is free, and returns
// when t's Open has returned. It refuses an invalid task (ErrInvalidTask), an unowned fact
// (ErrUnownedFact), or a nested task that waits outside its enclosing transaction (ErrSelfWait).
// A Submit inside an open write transaction joins it, without a queue or worker; if it belongs to
// an engine task, the joined task may use only keys the enclosing task already holds. A Submit
// whose context ends while it waits leaves no place, key position or connection behind. A task
// whose Route moved runs again on its new keys, at most MaxReroutes times.
func (e *Engine) Submit(ctx context.Context, t Task) (Done, error) {
	for reroutes := 0; ; reroutes++ {
		done, err := e.submit(ctx, t)
		var moved *RerouteError
		if !errors.As(err, &moved) || reroutes == MaxReroutes {
			return done, err
		}
		t.Keys = moved.Keys
	}
}

// submit runs t once on its keys.
func (e *Engine) submit(ctx context.Context, t Task) (Done, error) {
	if err := ctx.Err(); err != nil {
		return Done{}, err
	}
	if err := checkTask(&t); err != nil {
		return Done{}, err
	}
	if err := e.checkOwner(t.Fact); err != nil {
		return Done{}, err
	}
	keys := lockOrder(t.Keys)
	if pg.CommitScoped(ctx) {
		return runJoined(ctx, e, &t, keys)
	}
	if outer := scopeOf(ctx); outer != nil && outer.engine != nil && outer.run != nil && !outer.engine.isReleased(outer.run) {
		return Done{}, fmt.Errorf("%w: %q inside %q on %v", ErrSelfWait, t.Name, outer.name, keys)
	}
	select {
	case e.places <- struct{}{}:
	case <-ctx.Done():
		return Done{}, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		<-e.places
		return Done{}, err
	}
	r := e.enqueue(keys, t.Root)
	select {
	case <-r.start:
	case <-ctx.Done():
		e.release(r)
		return Done{}, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		e.release(r)
		return Done{}, err
	}
	scope := newScope(e, r, &t, keys)
	defer e.release(r)
	scope.firstSent = true
	openCtx := pg.WithFirst(pg.InClass(ctx, pg.ClassFacts), scope.opening()...)
	err := t.Open(withScope(openCtx, scope))
	return scope.result(err)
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
