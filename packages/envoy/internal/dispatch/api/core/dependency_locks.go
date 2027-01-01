package core

import (
	"context"
	"errors"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/treelocks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

// TreeLockSeries counts what the issue-tree locks of the server's writes cost.
type TreeLockSeries struct {
	RoundsRepeated, Conflicts *metrics.FixedCounter
	Trees                     *metrics.FixedHistogram
}

type DependencyTreesKey struct{}

type dependencyTrees struct {
	mu     sync.Mutex
	series *metrics.FixedHistogram
	writes map[string]int
}

type DependencyTreesOf struct {
	*dependencyTrees
	issue string
}

func (of DependencyTreesOf) Count(series *metrics.FixedHistogram, trees int) {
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
	return context.WithValue(ctx, DependencyTreesKey{}, DependencyTreesOf{dependencyTrees: trees}), trees.end
}

func CountTreesOfIssue(ctx context.Context, issue string) (counted context.Context, ended func()) {
	of, held := ctx.Value(DependencyTreesKey{}).(DependencyTreesOf)
	if !held {
		return CountDependencyTrees(ctx)
	}
	of.issue = issue
	return context.WithValue(ctx, DependencyTreesKey{}, of), func() {}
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
