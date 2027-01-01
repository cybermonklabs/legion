package issuekit

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/treelocks"
)

// MarkDependencyWrite notes in ctx a dependency write. A write calls it before it waits for its first
// lock, whatever that lock is: PostgreSQL can end it as a deadlock there, long before it asks for a
// tree. So a write whose request can change the graph is noted, also where its issue then shows that
// it changes nothing, and so is a plan write that changes no need: it takes issue owners in two steps,
// beside writes that take the same owners in one.
func MarkDependencyWrite(ctx context.Context) {
	if write, ok := ctx.Value(core.DependencyWriteMark{}).(*core.DependencyWrite); ok {
		write.Locks.Store(true)
	}
}

// LockDependencyWrite is treelocks.Lock with refusals: tooMany is the code of a write that would
// lock more trees than one write may. It notes the write as MarkDependencyWrite does, so that a write
// without a note of its own is known at least from its trees on.
func (s *Server) LockDependencyWrite(ctx context.Context, tx pgx.Tx, write treelocks.Write, tooMany apicode.Code) (*treelocks.Trees, error) {
	MarkDependencyWrite(ctx)
	trees, err := treelocks.Lock(ctx, tx, write)
	if many, ok := errors.AsType[*treelocks.TooManyError](err); ok {
		s.countTrees(ctx, many.Rounds, many.Trees)
		return nil, core.Errorf(tooMany, "the dependency graph reads more than 1,024 issue trees")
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
	if write, ok := ctx.Value(core.DependencyWriteMark{}).(*core.DependencyWrite); ok {
		write.Count(s.Deps.TreeLocks.Trees, trees)
	} else {
		s.Deps.TreeLocks.Trees.Observe(float64(trees))
	}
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
