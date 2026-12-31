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

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
)

const (
	Workers          = 8
	QueueBound       = 1024
	MaxReroutes      = 2
	FactsConnections = Workers + 1
)

type Config struct {
	Pool       *pg.Pool
	Project    string
	Owners     *Owners
	Messages   []MessageHandler
	Workers    int
	QueueBound int
	Log        *slog.Logger
	Now        func() time.Time
}

type Engine struct {
	pool      *pg.Pool
	project   string
	owners    *Owners
	workers   int
	log       *slog.Logger
	now       func() time.Time
	handlers  map[MessageKind]MessageHandler
	kinds     []string
	wake      chan struct{}
	dropWakes atomic.Bool
	places    chan struct{}

	mu      sync.Mutex
	queues  map[Key][]*run
	pending []*run
	holders map[Key]int
	flight  map[Root]int
	series  Series
}

type run struct {
	keys                        []Key
	root                        Root
	queuedAt                    time.Time
	start                       chan struct{}
	started, inFlight, released bool
}

var ErrTwoHandlers = errors.New("engine: a message kind has two handlers")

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
		pool: cfg.Pool, project: cfg.Project, owners: cfg.Owners, workers: workers,
		log: log, now: now, handlers: handlers, kinds: kinds, wake: make(chan struct{}, 1),
		places: make(chan struct{}, queueBound),
		queues: map[Key][]*run{}, holders: map[Key]int{}, flight: map[Root]int{},
	}
	e.series.Workers = workers
	return e, nil
}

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

func (e *Engine) submit(ctx context.Context, t Task) (Done, error) {
	if err := ctx.Err(); err != nil {
		return Done{}, err
	}
	if err := checkTask(&t); err != nil {
		return Done{}, err
	}
	if err := checkFactOwner(e.owners, t.Fact); err != nil {
		return Done{}, err
	}
	keys := lockOrder(t.Keys)
	if pg.CommitScoped(ctx) {
		return runJoined(ctx, e, &t, keys)
	}
	if outer := scopeOf(ctx); outer.holdsKeys() {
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
	return e.waitRun(ctx, r, &t, keys)
}

// Offer queues work without making a receiver hold a broker delivery through capacity or execution.
func (e *Engine) Offer(ctx context.Context, t Task, completed func(Done, error)) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if pg.CommitScoped(ctx) || scopeOf(ctx).holdsKeys() {
		return false, fmt.Errorf("%w: cannot offer %q from another task's scope", ErrSelfWait, t.Name)
	}
	if err := checkTask(&t); err != nil {
		return false, err
	}
	if err := checkFactOwner(e.owners, t.Fact); err != nil {
		return false, err
	}
	select {
	case e.places <- struct{}{}:
	default:
		return false, nil
	}
	keys := lockOrder(t.Keys)
	r := e.enqueue(keys, t.Root)
	go func() {
		done, err := e.waitRun(ctx, r, &t, keys)
		if completed != nil {
			completed(done, err)
		}
	}()
	return true, nil
}

func (e *Engine) waitRun(ctx context.Context, r *run, t *Task, keys []Key) (Done, error) {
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
	scope := newScope(e, r, t, keys)
	defer e.release(r)
	openCtx := pg.WithFirst(pg.InClass(ctx, pg.ClassFacts), scope.opening()...)
	err := t.Open(withScope(openCtx, scope))
	return scope.result(err)
}

func (e *Engine) enqueue(keys []Key, root Root) *run {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := &run{keys: keys, root: root, queuedAt: e.now(), start: make(chan struct{})}
	e.series.QueuedTasks++
	e.series.PeakQueuedTasks = max(e.series.PeakQueuedTasks, e.series.QueuedTasks)
	for _, key := range keys {
		e.queues[key] = append(e.queues[key], r)
	}
	e.pending = append(e.pending, r)
	e.promoteLocked()
	return r
}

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

func (e *Engine) headsLocked(r *run) bool {
	for _, key := range r.keys {
		if queue := e.queues[key]; len(queue) == 0 || queue[0] != r {
			return false
		}
	}
	return true
}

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

func (e *Engine) isReleased(r *run) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return r.released
}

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
