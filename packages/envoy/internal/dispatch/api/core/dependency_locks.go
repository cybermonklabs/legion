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

// MarkDependencyWrites answers a context that remembers whether a write under it took the locks of a
// dependency write, so that RefuseWriteConflict knows the deadlocks of those writes from the others.
func MarkDependencyWrites(ctx context.Context) context.Context {
	return context.WithValue(ctx, dependencyWriteMark{}, new(atomic.Bool))
}

// AsDependencyWrite is MarkDependencyWrites for a write that is one whatever locks it takes. A plan
// write that changes no need still takes issue owners in two steps, beside writes that take the same
// owners in one.
func AsDependencyWrite(ctx context.Context) context.Context {
	ctx = MarkDependencyWrites(ctx)
	markDependencyWrite(ctx)
	return ctx
}

func markDependencyWrite(ctx context.Context) {
	if mark, ok := ctx.Value(dependencyWriteMark{}).(*atomic.Bool); ok {
		mark.Store(true)
	}
}

func isDependencyWrite(ctx context.Context) bool {
	mark, ok := ctx.Value(dependencyWriteMark{}).(*atomic.Bool)
	return ok && mark.Load()
}

// LockDependencyWrite is treelocks.Lock with refusals: tooMany is the code of a write that would
// lock more trees than one write may.
func (s *Server) LockDependencyWrite(ctx context.Context, tx pgx.Tx, write treelocks.Write, tooMany apicode.Code) (*treelocks.Trees, error) {
	markDependencyWrite(ctx)
	trees, err := treelocks.Lock(ctx, tx, write)
	if many, ok := errors.AsType[*treelocks.TooManyError](err); ok {
		s.TreeLocks.Trees.Observe(float64(many.Trees))
		return nil, Errorf(tooMany, "the dependency graph reads more than 1,024 issue trees")
	}
	return trees, s.treesLocked(ctx, trees, err)
}

// LockIssueTree is treelocks.LockOne with the refusal of a conflict.
func (s *Server) LockIssueTree(ctx context.Context, tx pgx.Tx, issue string) (*treelocks.Trees, error) {
	markDependencyWrite(ctx)
	trees, err := treelocks.LockOne(ctx, tx, issue)
	return trees, s.treesLocked(ctx, trees, err)
}

func (s *Server) treesLocked(ctx context.Context, trees *treelocks.Trees, err error) error {
	if err == nil {
		s.TreeLocks.RoundsRepeated.Add(int64(trees.Rounds - 1))
		s.TreeLocks.Trees.Observe(float64(trees.Count()))
		return nil
	}
	if conflict, ok := errors.AsType[*treelocks.ConflictError](err); ok {
		s.TreeLocks.RoundsRepeated.Add(int64(conflict.Rounds - 1))
		s.TreeLocks.Trees.Observe(float64(conflict.Needed))
		return s.writeConflict(ctx, "its issue trees changed in each round", "trees", conflict.Trees, "rounds", conflict.Rounds)
	}
	return err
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
	refusal := Errorf(apicode.WriteConflict, "the dependency graph changed while this write was locking it; nothing was applied")
	refusal.RetryAfter = 1
	return refusal
}
