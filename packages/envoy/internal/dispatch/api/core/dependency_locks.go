package core

import (
	"context"
	"errors"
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

// MarkDependencyWrites answers a context that remembers whether a write under it is a dependency
// write, so that RefuseWriteConflict knows the deadlocks of those writes from the others.
func MarkDependencyWrites(ctx context.Context) context.Context {
	return context.WithValue(ctx, dependencyWriteMark{}, new(atomic.Bool))
}

// MarkDependencyWrite notes in ctx a dependency write. A write calls it before it waits for its first
// lock, whatever that lock is: PostgreSQL can end it as a deadlock there, long before it asks for a
// tree. So a write whose request can change the graph is noted, also where its issue then shows that
// it changes nothing, and so is a plan write that changes no need: it takes issue owners in two steps,
// beside writes that take the same owners in one.
func MarkDependencyWrite(ctx context.Context) {
	if mark, ok := ctx.Value(dependencyWriteMark{}).(*atomic.Bool); ok {
		mark.Store(true)
	}
}

func isDependencyWrite(ctx context.Context) bool {
	mark, ok := ctx.Value(dependencyWriteMark{}).(*atomic.Bool)
	return ok && mark.Load()
}

// LockDependencyWrite is treelocks.Lock with refusals: tooMany is the code of a write that would
// lock more trees than one write may. It notes the write as MarkDependencyWrite does, so that a write
// without a note of its own is known at least from its trees on. It counts a write that
// it refuses; the caller counts each other one (CountTreeLocks).
func (s *Server) LockDependencyWrite(ctx context.Context, tx pgx.Tx, write treelocks.Write, tooMany apicode.Code) (*treelocks.Trees, error) {
	MarkDependencyWrite(ctx)
	trees, err := treelocks.Lock(ctx, tx, write)
	if many, ok := errors.AsType[*treelocks.TooManyError](err); ok {
		s.TreeLocks.RoundsRepeated.Add(int64(many.Rounds - 1))
		s.TreeLocks.Trees.Observe(float64(many.Trees))
		return nil, Errorf(tooMany, "the dependency graph reads more than 1,024 issue trees")
	}
	if conflict, ok := errors.AsType[*treelocks.ConflictError](err); ok {
		s.TreeLocks.RoundsRepeated.Add(int64(conflict.Rounds - 1))
		s.TreeLocks.Trees.Observe(float64(conflict.Needed))
		return nil, s.writeConflict(ctx, "its issue trees changed in each round", "trees", conflict.Trees, "rounds", conflict.Rounds)
	}
	return trees, err
}

// CountTreeLocks counts the trees that a write took. A write calls it once, when its opening has ended,
// also where the opening refused it: in a turn LockDependencyWrite runs again after each wait.
func (s *Server) CountTreeLocks(trees *treelocks.Trees) {
	if trees == nil {
		return
	}
	s.TreeLocks.RoundsRepeated.Add(int64(trees.Rounds - 1))
	s.TreeLocks.Trees.Observe(float64(trees.Count()))
}

// RefuseWriteConflict maps the error of a write's transaction. A check that meets an issue created
// after the write took its locks fails with a treelocks.ConflictError, long after
// LockDependencyWrite returned. Dependency writes also meet on rows that have no order of their own,
// where PostgreSQL ends one of them as a deadlock. Every other error stays as it is.
func (s *Server) RefuseWriteConflict(ctx context.Context, err error) error {
	if conflict, ok := errors.AsType[*treelocks.ConflictError](err); ok {
		return s.writeConflict(ctx, "it reads an issue created after it took its locks", "trees", conflict.Trees, "rounds", conflict.Rounds)
	}
	if _, refused := errors.AsType[*apicode.Refused](err); !refused && isDependencyWrite(ctx) && store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
		refusal := s.writeConflict(ctx, "PostgreSQL ended it as a deadlock", "err", err)
		refusal.Message = "this write and another one waited for each other; nothing was applied"
		refusal.Cause = err
		return refusal
	}
	return err
}

func (s *Server) writeConflict(ctx context.Context, cause string, attributes ...any) *apicode.Refused {
	s.TreeLocks.Conflicts.Inc()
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
