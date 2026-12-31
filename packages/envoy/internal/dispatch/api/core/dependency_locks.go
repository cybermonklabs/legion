package core

import (
	"context"
	"errors"
	"sync"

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

type dependencyTreesKey struct{}

type dependencyTrees struct {
	mu     sync.Mutex
	series *metrics.FixedHistogram
	writes map[string]int
}

type dependencyTreesOf struct {
	*dependencyTrees
	issue string
}

func (of dependencyTreesOf) count(series *metrics.FixedHistogram, trees int) {
	of.mu.Lock()
	defer of.mu.Unlock()
	if of.writes == nil {
		of.writes = map[string]int{}
	}
	of.series, of.writes[of.issue] = series, max(of.writes[of.issue], trees)
}

func (t *dependencyTrees) end() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, trees := range t.writes {
		t.series.Observe(float64(trees))
	}
	clear(t.writes)
}

// CountDependencyTrees answers a context whose writes count the issue trees that they need. The caller
// runs ended when they are over: the series of trees then gets one count for each write, the largest of
// its attempts. A request counts its writes here, outside its attempts, since each attempt runs them again.
func CountDependencyTrees(ctx context.Context) (counted context.Context, ended func()) {
	trees := new(dependencyTrees)
	return context.WithValue(ctx, dependencyTreesKey{}, dependencyTreesOf{dependencyTrees: trees}), trees.end
}

func countTreesOfIssue(ctx context.Context, issue string) (counted context.Context, ended func()) {
	of, held := ctx.Value(dependencyTreesKey{}).(dependencyTreesOf)
	if !held {
		return CountDependencyTrees(ctx)
	}
	of.issue = issue
	return context.WithValue(ctx, dependencyTreesKey{}, of), func() {}
}

// LockDependencyWrite is treelocks.Lock with refusals: tooMany is the code of a write that would
// lock more trees than one write may.
func (s *Server) LockDependencyWrite(ctx context.Context, tx pgx.Tx, write treelocks.Write, tooMany apicode.Code) (*treelocks.Trees, error) {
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
	if of, held := ctx.Value(dependencyTreesKey{}).(dependencyTreesOf); held {
		of.count(s.Deps.TreeLocks.Trees, trees)
	} else {
		s.Deps.TreeLocks.Trees.Observe(float64(trees))
	}
}

// RefuseWriteConflict maps the error of a write's transaction. A check that meets an issue created
// after the write took its locks fails with a treelocks.ConflictError, long after
// LockDependencyWrite returned. Every other error stays as it is.
func (s *Server) RefuseWriteConflict(ctx context.Context, err error) error {
	if conflict, ok := errors.AsType[*treelocks.ConflictError](err); ok {
		return s.WriteConflict(ctx, "it reads an issue created after it took its locks", "trees", conflict.Trees, "rounds", conflict.Rounds)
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
	return WriteConflictRefusal("the dependency graph changed while this write was locking it; nothing was applied")
}

// WriteConflictRefusal is the refusal of a write that lost to another one, whose caller can send it
// again as it is. message says what ended the write and what it left stored.
func WriteConflictRefusal(message string) *apicode.Refused {
	refusal := Errorf(apicode.WriteConflict, "%s", message)
	refusal.RetryAfter = 1
	return refusal
}
