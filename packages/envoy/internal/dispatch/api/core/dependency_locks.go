package core

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgerrcode"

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

type DependencyWriteMark struct{}

type DependencyWrite struct {
	Locks atomic.Bool `json:"-" dispatch:"private"`

	mu     sync.Mutex
	series *metrics.FixedHistogram
	trees  int
}

func (w *DependencyWrite) Count(series *metrics.FixedHistogram, trees int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.series, w.trees = series, max(w.trees, trees)
}

func (w *DependencyWrite) end() {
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
	write := new(DependencyWrite)
	return context.WithValue(ctx, DependencyWriteMark{}, write), write.end
}

func isDependencyWrite(ctx context.Context) bool {
	write, ok := ctx.Value(DependencyWriteMark{}).(*DependencyWrite)
	return ok && write.Locks.Load()
}

// RefuseWriteConflict maps the error of a write's transaction. A check that meets an issue created
// after the write took its locks fails with a treelocks.ConflictError, long after
// LockDependencyWrite returned. Dependency writes also meet on rows that have no order of their own,
// where PostgreSQL ends one of them as a deadlock. An offered project key that went stale while the
// comment moved also returns a conflict that the caller can retry.
func (s *Server) RefuseWriteConflict(ctx context.Context, err error) error {
	if conflict, ok := errors.AsType[*treelocks.ConflictError](err); ok {
		return s.WriteConflict(ctx, "it reads an issue created after it took its locks", "trees", conflict.Trees, "rounds", conflict.Rounds)
	}
	if state := store.ReadSQLState(err); state.Is(pgerrcode.SerializationFailure) && state.PgError().ConstraintName == "dispatch_offered_project_key" {
		refusal := Errorf(apicode.WriteConflict, "the comment's project changed while this write was running")
		refusal.RetryAfter = 1
		return refusal
	}
	if _, refused := errors.AsType[*apicode.Refused](err); !refused && isDependencyWrite(ctx) && store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
		refusal := s.WriteConflict(ctx, "PostgreSQL ended it as a deadlock", "err", err)
		refusal.Message = "this write and another one waited for each other; nothing was applied"
		refusal.Cause = err
		return refusal
	}
	return err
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
