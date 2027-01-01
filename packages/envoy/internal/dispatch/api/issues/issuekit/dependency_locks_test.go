package issuekit

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/treelocks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

func TestTheRefusalOfADeadlockHoldsPostgreSQLsError(t *testing.T) {
	t.Parallel()
	server := &core.Server{Deps: core.Deps{TreeLocks: core.TreeLockSeries{Conflicts: metrics.New().NewFixedCounter("conflicts", "The refused writes.")}}}
	ended := fmt.Errorf("record the event: %w", &pgconn.PgError{Code: pgerrcode.DeadlockDetected, Message: "deadlock detected"})
	write, _ := core.MarkDependencyWrites(t.Context())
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

func TestAWriteThatStartsOverInEachRoundIsRefusedWithTheTreesThatItMissed(t *testing.T) {
	t.Parallel()
	registry, logged := metrics.New(), &strings.Builder{}
	server := &core.Server{Deps: core.Deps{Logger: slog.New(slog.NewTextHandler(logged, nil)), TreeLocks: core.TreeLockSeries{
		RoundsRepeated: registry.NewFixedCounter("rounds", "The repeated rounds."),
		Conflicts:      registry.NewFixedCounter("conflicts", "The refused writes."),
		Trees:          registry.NewFixedHistogram("trees", "The trees of a write.", []float64{1, 1024}),
	}}}
	write, ended := core.MarkDependencyWrites(t.Context())
	for round := 1; round < treelocks.RoundLimit; round++ {
		if err := Of(server).RefuseMissedTrees(write, round, []string{"LEG-1"}, 7); err != nil || logged.Len() != 0 {
			t.Fatalf("round %d is refused with %v and logs %q, want a further round", round, err, logged)
		}
	}
	err := Of(server).RefuseMissedTrees(write, treelocks.RoundLimit, []string{"LEG-2", "LEG-3"}, 5)
	ended()
	if refusal, ok := errors.AsType[*apicode.Refused](err); !ok || refusal.Code != apicode.WriteConflict || refusal.RetryAfter != 1 {
		t.Errorf("the last round answers %#v, want WRITE_CONFLICT with a Retry-After of 1", err)
	}
	for _, named := range []string{"LEG-2", "LEG-3", fmt.Sprintf("rounds=%d", treelocks.RoundLimit)} {
		if !strings.Contains(logged.String(), named) {
			t.Errorf("the log of the refusal does not hold %s: %s", named, logged)
		}
	}
	for series, want := range map[string]string{"rounds": "rounds 2", "conflicts": "conflicts 1", "trees": "trees_sum 7\ntrees_count 1"} {
		if got := string(registry.Text(series)); !strings.Contains(got, want) {
			t.Errorf("the series are\n%s\nwant %s", got, want)
		}
	}
}

func TestTheSeriesOfTreesTakesTheLargestCountOfAWrite(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	server := &core.Server{Deps: core.Deps{TreeLocks: core.TreeLockSeries{
		RoundsRepeated: registry.NewFixedCounter("rounds", "The repeated rounds."),
		Trees:          registry.NewFixedHistogram("trees", "The trees of a write.", []float64{1, 1024}),
	}}}
	write, ended := core.MarkDependencyWrites(t.Context())
	for _, trees := range []int{1024, 1025, 1} {
		Of(server).countTrees(write, 1, trees)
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
	_, ended = core.MarkDependencyWrites(t.Context())
	if ended(); !strings.Contains(string(registry.Text("trees")), "trees_count 1") {
		t.Error("a request that takes no trees is counted")
	}
}
