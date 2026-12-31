package issuekit

import (
	"context"
	"errors"
	"sync/atomic"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/treelocks"
)

// MarkDependencyWrite notes in ctx a dependency write. A write calls it before it waits for its first
// lock, whatever that lock is: PostgreSQL can end it as a deadlock there, long before it asks for a
// tree. So a write whose request can change the graph is noted, also where its issue then shows that
// it changes nothing, and so is a plan write that changes no need: it takes issue owners in two steps,
// beside writes that take the same owners in one.
func MarkDependencyWrite(ctx context.Context) {
	if mark, ok := ctx.Value(core.DependencyWriteMark{}).(*atomic.Bool); ok {
		mark.Store(true)
	}
}

// LockDependencyWrite is treelocks.Lock with refusals: tooMany is the code of a write that would
// lock more trees than one write may. It notes the write as MarkDependencyWrite does, so that a write
// without a note of its own is known at least from its trees on.
func (s *Server) LockDependencyWrite(ctx context.Context, tx pgx.Tx, write treelocks.Write, tooMany apicode.Code) (*treelocks.Trees, error) {
	MarkDependencyWrite(ctx)
	trees, err := treelocks.Lock(ctx, tx, write)
	if many, ok := errors.AsType[*treelocks.TooManyError](err); ok {
		s.TreeLocks.RoundsRepeated.Add(int64(many.Rounds - 1))
		s.TreeLocks.Trees.Observe(float64(many.Trees))
		return nil, core.Errorf(tooMany, "the dependency graph reads more than 1,024 issue trees")
	}
	if conflict, ok := errors.AsType[*treelocks.ConflictError](err); ok {
		s.TreeLocks.RoundsRepeated.Add(int64(conflict.Rounds - 1))
		s.TreeLocks.Trees.Observe(float64(conflict.Needed))
		return nil, s.WriteConflict(ctx, "its issue trees changed in each round", "trees", conflict.Trees, "rounds", conflict.Rounds)
	}
	if err != nil {
		return nil, err
	}
	s.TreeLocks.RoundsRepeated.Add(int64(trees.Rounds - 1))
	s.TreeLocks.Trees.Observe(float64(trees.Count()))
	return trees, nil
}
