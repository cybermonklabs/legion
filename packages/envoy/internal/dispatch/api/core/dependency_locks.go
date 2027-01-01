package core

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/treelocks"
	"github.com/sjawhar/envoy/internal/metrics"
)

// TreeLockSeries counts what the issue-tree locks of the server's writes cost.
type TreeLockSeries struct {
	RoundsRepeated, Conflicts *metrics.FixedCounter
	Trees                     *metrics.FixedHistogram
}

type dependencyWriteMark struct{}

type dependencyWrite struct {
	locks atomic.Bool

	mu     sync.Mutex
	series *metrics.FixedHistogram
	trees  int
}

func (w *dependencyWrite) count(series *metrics.FixedHistogram, trees int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.series, w.trees = series, max(w.trees, trees)
}

func (w *dependencyWrite) end() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.series != nil {
		w.series.Observe(float64(w.trees))
	}
}

// MarkDependencyWrites answers a context that remembers whether a write under it is a dependency
// write, so that RefuseWriteConflict knows the deadlocks of those writes from the others. It is of one
// write, however often that write runs again. The caller runs ended when the write is over: the series
// of trees then gets one count for it, the largest of its attempts.
func MarkDependencyWrites(ctx context.Context) (marked context.Context, ended func()) {
	write := new(dependencyWrite)
	return context.WithValue(ctx, dependencyWriteMark{}, write), write.end
}

// MarkDependencyWrite notes in ctx a dependency write. A write calls it before it waits for its first
// lock, whatever that lock is: PostgreSQL can end it as a deadlock there, long before it asks for a
// tree. So a write whose request can change the graph is noted, also where its issue then shows that
// it changes nothing, and so is a plan write that changes no need: it takes issue owners in two steps,
// beside writes that take the same owners in one.
func MarkDependencyWrite(ctx context.Context) {
	if write, ok := ctx.Value(dependencyWriteMark{}).(*dependencyWrite); ok {
		write.locks.Store(true)
	}
}

func isDependencyWrite(ctx context.Context) bool {
	write, ok := ctx.Value(dependencyWriteMark{}).(*dependencyWrite)
	return ok && write.locks.Load()
}

// LockDependencyWrite is treelocks.Lock with refusals: tooMany is the code of a write that would
// lock more trees than one write may. It notes the write as MarkDependencyWrite does, so that a write
// without a note of its own is known at least from its trees on.
func (s *Server) LockDependencyWrite(ctx context.Context, tx pgx.Tx, write treelocks.Write, tooMany apicode.Code) (*treelocks.Trees, error) {
	MarkDependencyWrite(ctx)
	trees, err := treelocks.Lock(ctx, tx, write)
	if many, ok := errors.AsType[*treelocks.TooManyError](err); ok {
		s.countTrees(ctx, many.Rounds, many.Trees)
		return nil, Errorf(tooMany, "the dependency graph reads more than 1,024 issue trees")
	}
	if conflict, ok := errors.AsType[*treelocks.ConflictError](err); ok {
		s.countTrees(ctx, conflict.Rounds, conflict.Needed)
		return nil, s.WriteConflict(ctx, "its issue trees changed in each round", "trees", conflict.Trees, "rounds", conflict.Rounds)
	}
	if failed, ok := errors.AsType[*treelocks.FailedError](err); ok {
		s.countTrees(ctx, failed.Rounds, failed.Trees)
		return nil, failed.Err
	}
	if err != nil {
		return nil, err
	}
	s.countTrees(ctx, trees.Rounds, trees.Count())
	return trees, nil
}

func (s *Server) countTrees(ctx context.Context, rounds, trees int) {
	s.Deps.TreeLocks.RoundsRepeated.Add(int64(rounds - 1))
	if write, ok := ctx.Value(dependencyWriteMark{}).(*dependencyWrite); ok {
		write.count(s.Deps.TreeLocks.Trees, trees)
	} else {
		s.Deps.TreeLocks.Trees.Observe(float64(trees))
	}
}

// RefuseWriteConflict maps the error of a write's transaction. A check that meets an issue created
// after the write took its locks fails with a treelocks.ConflictError, long after
// LockDependencyWrite returned. Dependency writes also meet on rows that have no order of their own,
// where PostgreSQL ends one of them as a deadlock. Every other error stays as it is.
func (s *Server) RefuseWriteConflict(ctx context.Context, err error) error {
	if conflict, ok := errors.AsType[*treelocks.ConflictError](err); ok {
		return s.WriteConflict(ctx, "it reads an issue created after it took its locks", "trees", conflict.Trees, "rounds", conflict.Rounds)
	}
	if _, refused := errors.AsType[*apicode.Refused](err); !refused && isDependencyWrite(ctx) && store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
		refusal := s.WriteConflict(ctx, "PostgreSQL ended it as a deadlock", "err", err)
		refusal.Message = "this write and another one waited for each other; nothing was applied"
		refusal.Cause = err
		return refusal
	}
	return err
}

// RefuseMissedTrees counts a write that starts over: under the locks of its issues it found that it
// changes trees that it does not hold. Trees are those, and needed is how many it changes in all. It
// refuses the write that found so as often as treelocks.Lock looks for the trees of one.
func (s *Server) RefuseMissedTrees(ctx context.Context, rounds int, trees []string, needed int) error {
	s.countTrees(ctx, 1, needed)
	if rounds == treelocks.RoundLimit {
		return s.WriteConflict(ctx, "it changes issue trees that it did not hold, in each round", "trees", trees, "rounds", rounds)
	}
	s.Deps.TreeLocks.RoundsRepeated.Inc()
	return nil
}

// WriteConflict refuses a write that lost to another one, counts it, and logs its route and its cause.
func (s *Server) WriteConflict(ctx context.Context, cause string, attributes ...any) *apicode.Refused {
	s.Deps.TreeLocks.Conflicts.Inc()
	s.Log().WarnContext(ctx, "dispatch: a dependency write was refused with WRITE_CONFLICT",
		append([]any{"route", RouteName(ctx), "cause", cause}, attributes...)...)
	return WriteConflictRefusal()
}

// WriteConflictRefusal is the refusal of a write that lost to another one and that applied nothing, so
// its caller can send it again as it is.
func WriteConflictRefusal() *apicode.Refused {
	refusal := Errorf(apicode.WriteConflict, "the dependency graph changed while this write was locking it; nothing was applied")
	refusal.RetryAfter = 1
	return refusal
}
