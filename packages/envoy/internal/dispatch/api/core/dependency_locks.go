package core

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/treelocks"
	"github.com/sjawhar/envoy/internal/metrics"
)

// TreeLockSeries counts what the issue-tree locks of the server's writes cost.
type TreeLockSeries struct {
	RoundsRepeated, Conflicts *metrics.FixedCounter
	Trees                     *metrics.FixedHistogram
}

// LockDependencyWrite is treelocks.Lock with refusals: tooMany is the code of a write that would
// lock more trees than one write may.
func (s *Server) LockDependencyWrite(ctx context.Context, tx pgx.Tx, write treelocks.Write, tooMany apicode.Code) (*treelocks.Trees, error) {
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
	if err != nil {
		return nil, err
	}
	s.TreeLocks.RoundsRepeated.Add(int64(trees.Rounds - 1))
	s.TreeLocks.Trees.Observe(float64(trees.Count()))
	return trees, nil
}

// RefuseWriteConflict maps the error of a write's transaction. A check that meets an issue created
// after the write took its locks fails with a treelocks.ConflictError, long after
// LockDependencyWrite returned. Every other error stays as it is.
func (s *Server) RefuseWriteConflict(ctx context.Context, err error) error {
	if conflict, ok := errors.AsType[*treelocks.ConflictError](err); ok {
		return s.writeConflict(ctx, "it reads an issue created after it took its locks", "trees", conflict.Trees, "rounds", conflict.Rounds)
	}
	return err
}

func (s *Server) writeConflict(ctx context.Context, cause string, attributes ...any) *apicode.Refused {
	s.TreeLocks.Conflicts.Inc()
	s.Log().WarnContext(ctx, "dispatch: a dependency write was refused with WRITE_CONFLICT",
		append([]any{"route", RouteName(ctx), "cause", cause}, attributes...)...)
	return WriteConflictRefusal("the dependency graph changed while this write was locking it; nothing was applied")
}

// WriteConflictRefusal is the refusal of a write that lost to another one, whose caller can send it
// again as it is. message says what ended the write and what it left stored.
func WriteConflictRefusal(message string) *apicode.Refused {
	refusal := Errorf(apicode.WriteConflict, "%s", message)
	refusal.RetryAfter = 1
	return refusal
}
