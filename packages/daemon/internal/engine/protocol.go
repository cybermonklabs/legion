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
	run       *run
	name      string
	keys      []Key
	held      []Key
	fact      *FactMark
	route     func(ctx context.Context, tx pg.Tx) ([]Key, error)
	message   int64
	firstSent bool

	mu              sync.Mutex
	bodyRan         bool
	beforeNextCount int
	done            Done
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
	return &taskScope{engine: e, run: r, name: t.Name, keys: keys, held: keys, fact: t.Fact, route: t.Route, message: t.message}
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

// runJoined retains the enclosing task's lock set across every level of nested joins.
func runJoined(ctx context.Context, e *Engine, t *Task, keys []Key) (Done, error) {
	outer := scopeOf(ctx)
	if outer == nil {
		return Done{}, fmt.Errorf("%w: joined task %q has no enclosing engine task", ErrInvalidTask, t.Name)
	}
	if !holds(outer.held, keys) {
		return Done{}, fmt.Errorf("%w: joined task %q asks for keys outside its enclosing task", ErrInvalidTask, t.Name)
	}
	scope := &taskScope{engine: e, name: t.Name, keys: keys, held: outer.held, fact: t.Fact, route: t.Route, message: t.message}
	return scope.result(t.Open(withScope(ctx, scope)))
}

// alone runs each task at once on the caller's goroutine: no queue, no worker, no key.
type alone struct{}

// Alone is a Submitter with no queue and no workers, for a pool that has no engine: it checks a
// task and runs its Open at once, and the task's Body takes its locks and marks as an engine's
// would.
func Alone() Submitter { return alone{} }

func (alone) Submit(ctx context.Context, t Task) (Done, error) {
	for reroutes := 0; ; reroutes++ {
		if err := ctx.Err(); err != nil {
			return Done{}, err
		}
		if err := checkTask(&t); err != nil {
			return Done{}, err
		}
		keys := lockOrder(t.Keys)
		var done Done
		var err error
		if pg.CommitScoped(ctx) {
			done, err = runJoined(ctx, nil, &t, keys)
		} else {
			scope := &taskScope{name: t.Name, keys: keys, held: keys, fact: t.Fact, route: t.Route}
			done, err = scope.result(t.Open(withScope(pg.InClass(ctx, pg.ClassFacts), scope)))
		}
		var moved *RerouteError
		if !errors.As(err, &moved) || reroutes == MaxReroutes {
			return done, err
		}
		t.Keys = moved.Keys
	}
}

// Body runs a task inside its write transaction. The opening batch supplies the key locks, message
// consume and fact mark; joined and Alone tasks execute them in the body. Body checks the route,
// runs fn with the turn, and registers the key-release hook. A previously consumed message does not
// run fn. A Final fact left unspent fails; an unspent RetryUnspent or Judge fact loses a new mark.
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
	next := 1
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

// open reads the opening batch's results, or runs the statements for a joined or Alone task.
func (s *taskScope) open(ctx context.Context, tx pg.Tx) ([]pg.CommandTag, error) {
	if s.firstSent {
		tags := pg.Opened(ctx)
		want := 1
		if s.message != 0 {
			want++
		}
		if s.fact != nil {
			want++
		}
		if len(tags) != want {
			return nil, fmt.Errorf("%w: task %q received %d opening results, want %d", pg.ErrFirstUnsent, s.name, len(tags), want)
		}
		return tags, nil
	}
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

// opening is the lock statement, the consume of the message, and the mark of the fact.
func (s *taskScope) opening() []pg.Statement {
	first := make([]pg.Statement, 0, 3)
	first = append(first, lockStatement(s.keys))
	if s.message != 0 {
		first = append(first, consumeStatement(s.message, s.project()))
	}
	if s.fact != nil {
		first = append(first, markStatement(s.fact))
	}
	return first
}

// releaseAtCommit is the first ordinary commit hook. First-phase hooks already ran, so the
// engine can hand the keys and worker on.
func (s *taskScope) releaseAtCommit() {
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
			return Body(ctx, tx, func(_ context.Context, turn Turn) (Outcome, error) { return fn(ctx, tx, turn) })
		})
	}
}

// OnCommitBeforeNext registers fn before the task's key-release hook. The transaction layer
// discards it if its savepoint rolls back. A joined task uses an ordinary commit hook, as it
// holds no key of its own. A commit whose outcome is unknown can run fn late; fn must be safe to
// run late and must not wait or perform I/O.
func OnCommitBeforeNext(ctx context.Context, fn func()) {
	s := scopeOf(ctx)
	if s != nil && s.run != nil {
		s.mu.Lock()
		registered := s.bodyRan && !s.engine.isReleased(s.run)
		if registered {
			if s.beforeNextCount >= maxBeforeNextHooks {
				s.mu.Unlock()
				panic(fmt.Sprintf("engine: task %q registers more than maxBeforeNextHooks (%d) hooks to run before the next task", s.name, maxBeforeNextHooks))
			}
			s.beforeNextCount++
		}
		s.mu.Unlock()
		if registered {
			pg.OnCommitFirst(ctx, fn)
			return
		}
	}
	pg.OnCommit(ctx, fn)
}
