package core

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

func TestTheRefusalOfADeadlockHoldsPostgreSQLsError(t *testing.T) {
	t.Parallel()
	server := &Server{Deps: Deps{TreeLocks: TreeLockSeries{Conflicts: metrics.New().NewFixedCounter("conflicts", "The refused writes.")}}}
	ended := fmt.Errorf("record the event: %w", &pgconn.PgError{Code: pgerrcode.DeadlockDetected, Message: "deadlock detected"})
	write, _ := MarkDependencyWrites(t.Context())
	MarkDependencyWrite(write)

	err := server.RefuseWriteConflict(write, ended)
	if refusal, ok := errors.AsType[*apicode.Refused](err); !ok || refusal.Code != apicode.WriteConflict || refusal.RetryAfter != 1 {
		t.Errorf("the deadlock of a dependency write became %#v, want WRITE_CONFLICT with a Retry-After of 1", err)
	}
	if !store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
		t.Errorf("the refusal %#v lost PostgreSQL's error", err)
	}
	if again := server.RefuseWriteConflict(write, err); again != err {
		t.Errorf("the refusal became another one: %#v", again)
	}
	if other := server.RefuseWriteConflict(t.Context(), ended); other != ended {
		t.Errorf("the deadlock of a write outside the wait graph became %#v", other)
	}
}

func TestTheSeriesOfTreesTakesTheLargestCountOfAWrite(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	server := &Server{Deps: Deps{TreeLocks: TreeLockSeries{
		RoundsRepeated: registry.NewFixedCounter("rounds", "The repeated rounds."),
		Trees:          registry.NewFixedHistogram("trees", "The trees of a write.", []float64{1, 1024}),
	}}}
	write, ended := MarkDependencyWrites(t.Context())
	for _, trees := range []int{1024, 1025, 1} {
		server.countTrees(write, 1, trees)
	}
	for _, step := range []struct {
		when, count string
		end         func()
	}{{"before the write ends", "trees_count 0", func() {}}, {"once it ended", "trees_count 1", ended}} {
		step.end()
		if series := string(registry.Text("trees")); !strings.Contains(series, step.count) || !strings.Contains(series, `trees_bucket{le="1024"} 0`) {
			t.Errorf("%s the series are\n%s\nwant %s, and no write of 1,024 trees or fewer", step.when, series, step.count)
		}
	}
	_, ended = MarkDependencyWrites(t.Context())
	if ended(); !strings.Contains(string(registry.Text("trees")), "trees_count 1") {
		t.Error("a request that takes no trees is counted")
	}
}
