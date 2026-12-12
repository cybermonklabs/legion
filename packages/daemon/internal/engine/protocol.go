package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

var (
	// ErrNoTask is Body's refusal outside a task's Open, or of a second Body in one task, and
	// Send's outside a task.
	ErrNoTask = errors.New("engine: no task runs on this context")
	// ErrFinalLeftUnspent fails a task whose Final fact its handlers left unspent: the fact applies
	// once, so a refusal that should retry must be its type's policy, never a silent mark.
	ErrFinalLeftUnspent = errors.New("engine: a final fact was left unspent")
)

// RerouteError is Body's answer for a task whose Route names keys it does not hold: Submit runs
// the task again on Keys.
type RerouteError struct{ Keys []Key }

func (e *RerouteError) Error() string {
	names := make([]string, len(e.Keys))
	for i, key := range e.Keys {
		names[i] = key.String()
	}
	return "engine: the task's route moved to " + strings.Join(names, ", ")
}

// maxBeforeNextHooks bounds the hooks one task runs before the next task on its keys.
const maxBeforeNextHooks = 64

// taskScope is a task as its context carries it from Submit to Body.
type taskScope struct {
	// engine is the engine that runs the task: nil under Alone.
	engine *Engine
	// run is the task's place in the scheduler: nil for a task that joined a transaction or runs
	// under Alone, which holds no key of its own.
	run     *run
	outer   *taskScope
	name    string
	keys    []Key
	fact    *FactMark
	route   func(ctx context.Context, tx pg.Tx) ([]Key, error)
	message int64

	mu         sync.Mutex
	bodyRan    bool
	beforeNext []func()
	done       Done
}

type scopeKey struct{}

func withScope(ctx context.Context, s *taskScope) context.Context {
	return context.WithValue(ctx, scopeKey{}, s)
}

func scopeOf(ctx context.Context) *taskScope {
	s, _ := ctx.Value(scopeKey{}).(*taskScope)
	return s
}

func newScope(e *Engine, r *run, t *Task, keys []Key) *taskScope {
	return &taskScope{engine: e, run: r, name: t.Name, keys: keys, fact: t.Fact, route: t.Route, message: t.message}
}

// result is Submit's answer once the task's Open returned err.
func (s *taskScope) result(err error) (Done, error) {
	if err != nil {
		return Done{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.done, nil
}

// project is the project the scope's engine sends messages for, "" for none.
func (s *taskScope) project() string {
	if s.engine == nil {
		return ""
	}
	return s.engine.project
}

// runJoined runs t inside the transaction ctx already has open: no queue, no worker, and Body takes
// t's keys' locks and its marks inside that transaction.
func runJoined(ctx context.Context, e *Engine, t *Task, keys []Key) (Done, error) {
	scope := &taskScope{engine: e, outer: scopeOf(ctx), name: t.Name, keys: keys, fact: t.Fact, route: t.Route}
	return scope.result(t.Open(withScope(ctx, scope)))
}

// alone runs each task at once on the caller's goroutine: no queue, no worker, no key.
type alone struct{}

// Alone is a Submitter with no queue and no workers, for a pool that has no engine: it checks a
// task and runs its Open at once, and the task's Body takes its locks and marks as an engine's
// would.
func Alone() Submitter { return alone{} }

func (alone) Submit(ctx context.Context, t Task) (Done, error) {
	if err := checkTask(&t); err != nil {
		return Done{}, err
	}
	scope := &taskScope{outer: scopeOf(ctx), name: t.Name, keys: lockOrder(t.Keys), fact: t.Fact, route: t.Route}
	return scope.result(t.Open(withScope(ctx, scope)))
}

// Body runs a task's work inside the write transaction its Open opened: first the task's opening
// statements (its keys' locks in order, the consume of its message, the mark of its fact), then its
// route check, then fn with the Turn the mark decided. A message another delivery consumed before
// runs no fn (Done.Ran false). Body registers the task's release as the transaction's first commit
// hook, before fn's: the hooks of OnCommitBeforeNext run in it, then the task's keys and worker
// pass on, and only then the commit hooks fn registered. A fact fn leaves unspent: a Final one
// fails the task (ErrFinalLeftUnspent), a RetryUnspent or Judge one whose mark this delivery made
// is unmarked again.
func Body(ctx context.Context, tx pg.Tx, fn func(ctx context.Context, turn Turn) (Outcome, error)) error {
	s := scopeOf(ctx)
	if s == nil {
		return ErrNoTask
	}
	s.mu.Lock()
	if s.bodyRan {
		s.mu.Unlock()
		return fmt.Errorf("%w: task %q called Body twice", ErrNoTask, s.name)
	}
	s.bodyRan = true
	s.mu.Unlock()
	tags, err := s.open(ctx, tx)
	if err != nil {
		return err
	}
	next := len(s.keys)
	if s.message != 0 {
		if tags[next].RowsAffected() == 0 {
			return nil
		}
		next++
	}
	turn := Turn{Applies: true}
	if f := s.fact; f != nil {
		first := tags[next].RowsAffected() == 1
		turn = Turn{FirstSeen: first, Applies: first || f.Repeat == Judge}
	}
	if s.route != nil {
		keys, err := s.route(ctx, tx)
		if err != nil {
			return err
		}
		if moved := lockOrder(keys); !holds(s.keys, moved) {
			return &RerouteError{Keys: moved}
		}
	}
	if s.run != nil {
		pg.OnCommit(ctx, s.releaseAtCommit)
	}
	outcome, err := fn(ctx, turn)
	if err != nil {
		return err
	}
	if f := s.fact; f != nil && outcome.Unspent && turn.Applies {
		if f.Repeat == Final {
			return fmt.Errorf("%w: %s %s/%s", ErrFinalLeftUnspent, f.Kind, f.Source, f.EventID)
		}
		if turn.FirstSeen {
			if _, err := tx.Exec(ctx, forgetStatement(f)); err != nil {
				return err
			}
		}
	}
	if s.run != nil {
		s.engine.enterFlight(s.run)
	}
	s.mu.Lock()
	s.done = Done{Turn: turn, Ran: true}
	s.mu.Unlock()
	return nil
}

// open runs the task's opening statements in order and returns their tags: one per key lock, then
// the consume of its message, then the mark of its fact.
func (s *taskScope) open(ctx context.Context, tx pg.Tx) ([]pg.CommandTag, error) {
	first := s.opening()
	tags := make([]pg.CommandTag, 0, len(first))
	for _, statement := range first {
		tag, err := tx.Exec(ctx, statement)
		if err != nil {
			return nil, err
		}
		tags = append(tags, tag)
	}
	return tags, nil
}

// opening is the task's opening statements: each key's lock in lock order, the consume of its
// message, the mark of its fact.
func (s *taskScope) opening() []pg.Statement {
	first := make([]pg.Statement, 0, len(s.keys)+2)
	for _, key := range s.keys {
		first = append(first, lockStatement(key))
	}
	if s.message != 0 {
		first = append(first, consumeStatement(s.message, s.project()))
	}
	if s.fact != nil {
		first = append(first, markStatement(s.fact))
	}
	return first
}

// releaseAtCommit is the task's first commit hook: the hooks registered to run before the next
// task, in order, then the release of the task's keys and worker.
func (s *taskScope) releaseAtCommit() {
	s.mu.Lock()
	hooks := s.beforeNext
	s.beforeNext = nil
	s.mu.Unlock()
	for _, hook := range hooks {
		hook()
	}
	s.engine.release(s.run)
}

// holds reports whether every key of want is among held.
func holds(held, want []Key) bool {
	for _, key := range want {
		if !overlaps(held, []Key{key}) {
			return false
		}
	}
	return true
}

// Write is a task's Open over p: one write transaction, in which Body runs fn with the task's Turn.
func Write(p *pg.Pool, fn func(ctx context.Context, tx pg.Tx, turn Turn) (Outcome, error)) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		return p.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
			return Body(ctx, tx, func(ctx context.Context, turn Turn) (Outcome, error) { return fn(ctx, tx, turn) })
		})
	}
}

// OnCommitBeforeNext runs fn once ctx's task has committed and before the next task on its keys
// starts: within the task's release, its first commit hook, while every hook of pg.OnCommit runs
// after the release. So what fn records in memory is there for the next task to read. A task that
// joined another's transaction registers fn with that task. A transaction no engine task holds runs
// fn as a hook of pg.OnCommit. A commit whose outcome is unknown runs fn late, with its other hooks,
// so fn must be safe to run late; it holds the task's keys while it runs, so it does no I/O and
// waits on nothing.
func OnCommitBeforeNext(ctx context.Context, fn func()) {
	s := scopeOf(ctx)
	for s != nil && s.run == nil {
		s = s.outer
	}
	if s != nil {
		s.mu.Lock()
		registered := s.bodyRan && !s.engine.isReleased(s.run)
		if registered {
			if len(s.beforeNext) >= maxBeforeNextHooks {
				s.mu.Unlock()
				panic(fmt.Sprintf("engine: task %q registers more than maxBeforeNextHooks (%d) hooks to run before the next task", s.name, maxBeforeNextHooks))
			}
			s.beforeNext = append(s.beforeNext, fn)
		}
		s.mu.Unlock()
		if registered {
			return
		}
	}
	pg.OnCommit(ctx, fn)
}
