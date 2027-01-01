package issuekit

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/treelocks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

func TestAWriteThatStartsOverInEachRoundIsRefusedWithTheTreesThatItMissed(t *testing.T) {
	t.Parallel()
	registry, logged := metrics.New(), &strings.Builder{}
	server := &core.Server{Deps: core.Deps{Logger: slog.New(slog.NewTextHandler(logged, nil)), TreeLocks: core.TreeLockSeries{
		RoundsRepeated: registry.NewFixedCounter("rounds", "The repeated rounds."),
		Conflicts:      registry.NewFixedCounter("conflicts", "The refused writes."),
		Trees:          registry.NewFixedHistogram("trees", "The trees of a write.", []float64{1, 1024}),
	}}}
	write, ended := core.CountDependencyTrees(t.Context())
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
	write, ended := core.CountDependencyTrees(t.Context())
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
	_, ended = core.CountDependencyTrees(t.Context())
	if ended(); !strings.Contains(string(registry.Text("trees")), "trees_count 1") {
		t.Error("a request that takes no trees is counted")
	}
}

func TestARequestCountsEachWriteOnceThatItsAttemptsRepeat(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	server := &core.Server{Deps: core.Deps{TreeLocks: core.TreeLockSeries{
		RoundsRepeated: registry.NewFixedCounter("rounds", "The repeated rounds."),
		Trees:          registry.NewFixedHistogram("trees", "The trees of a write.", []float64{1, 1024}),
	}}}
	request, ended := core.CountDependencyTrees(t.Context())
	for _, attempt := range []map[string]int{{"LEG-1": 3, "LEG-2": 5}, {"LEG-1": 4, "LEG-2": 1}} {
		for issue, trees := range attempt {
			write, over := core.CountTreesOfIssue(request, issue)
			Of(server).countTrees(write, 1, trees)
			over()
		}
	}
	if series := string(registry.Text("trees")); !strings.Contains(series, "trees_count 0") {
		t.Errorf("before the request ends the series are\n%s\nwant no count", series)
	}
	ended()
	if series := string(registry.Text("trees")); !strings.Contains(series, "trees_sum 9\ntrees_count 2") {
		t.Errorf("the series are\n%s\nwant one count for each of the two issues, 4 and 5", series)
	}
	write, over := core.CountTreesOfIssue(t.Context(), "LEG-3")
	Of(server).countTrees(write, 1, 2)
	over()
	if series := string(registry.Text("trees")); !strings.Contains(series, "trees_sum 11\ntrees_count 3") {
		t.Errorf("after a write outside a request the series are\n%s\nwant its count too", series)
	}
}
