package sim_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// TestARebuiltGroupCountsOnlyInTheSpanItWasBuiltIn proves R4's "the groups that the queue
// rebuilt" over the window: a measure over the window counts a rebuilt group only where its
// build started in the window's span. The window merge-queue, collected with two hours of
// reach before its start and after its end, holds two more groups of the pull request #30 that
// GitHub built twice before the window starts, and two more of #40 built twice after it ends.
// Neither pair is of the window, so the record's count of rebuilt groups stays the window's own.
func TestARebuiltGroupCountsOnlyInTheSpanItWasBuiltIn(t *testing.T) {
	t.Parallel()
	measuredOf := func(card sim.Scorecard) map[string]float64 {
		out := map[string]float64{}
		for _, each := range sim.MeasuresOf(card) {
			out[each.Name] = each.Value
		}
		return out
	}
	const name = "queue[acme/repo-1].rebuiltGroups"
	w := readFixture(t, filepath.Join(windowsDir, "merge-queue.json"))
	inSpan := measuredOf(sim.Score(w))[name]

	w.Before, w.After = window.Duration(2*time.Hour), window.Duration(2*time.Hour)
	repo := w.Repositories["acme/repo-1"]
	if repo == nil {
		t.Fatalf("the window merge-queue holds no repository acme/repo-1")
	}
	group := func(pull int, start time.Time) window.MergeGroup {
		return window.MergeGroup{
			PullRequest: pull, Base: "main", BaseSHA: "b0000000", Start: start, End: start.Add(10 * time.Minute),
			Conclusion: "success",
		}
	}
	before, after := w.From.Add(-90*time.Minute), w.To.Add(30*time.Minute)
	repo.MergeGroups = append(repo.MergeGroups,
		group(30, before), group(30, before.Add(10*time.Minute)),
		group(40, after), group(40, after.Add(10*time.Minute)))

	if got := measuredOf(sim.Score(w))[name]; got != inSpan {
		t.Errorf("the record gives %s %v once groups rebuilt before and after the window are in its reach; want %v, "+
			"the window's own", name, got, inSpan)
	}
}
