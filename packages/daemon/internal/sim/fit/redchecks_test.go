package fit

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// A synthesized ambiguous endpoint proved clean at its original base belongs once in the
// ordinary send-back outcomes, over the same four merging segments. It is neither a conflict
// label nor a conflict-loop donor. An original conflict, an observed answer and missing original
// git evidence retain the existing conflict representation instead.
func TestAFitCountsAProvenCleanAmbiguousEndpointAsOneOrdinarySendBack(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		logged   bool
		conflict bool
		missing  bool
	}{
		{name: "a clean synthesized endpoint"},
		{name: "a real synthesized conflict", conflict: true},
		{name: "an observed conflict is not disambiguated", logged: true},
		{name: "an unanswered original verdict is not clean", missing: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const day = "2001-03-05"
			each := fixture(t, "one", day, 0)
			w := &each.W
			three := w.Issues["ACME-3"]
			three.Timeline.Moves[0].Trigger = string(raw.TriggerChecksRed)
			three.Timeline.Moves[0].Cause = raw.CauseRedChecksOrConflict
			three.Timeline.Segments[1].Outcome = string(raw.TriggerChecksRed)
			three.Timeline.MergeStateReads = []window.MergeStateRead{{
				At: at(t, day, "09:30"), Repo: fixtureRepo, PullRequest: 40, HeadSHA: "h3",
				Base: "main", BaseSHA: "c1", Mergeable: window.MergeableConflicting, Built: !row.logged,
			}}
			w.Paths, w.PathSets = []string{"a.go"}, [][]int{{0}}
			repo := w.Repositories[fixtureRepo]
			repo.BaseCommits[1].At = at(t, day, "09:00")
			for place := range repo.BaseCommits {
				repo.BaseCommits[place].PathSet = 0
			}
			head := window.PRHead{
				SHA: "h3", At: at(t, day, "08:30"), MergeBase: "c0", Tip: "c2", PathSet: 0,
				Verdicts: []window.HeadVerdict{{Base: 1, Conflict: row.conflict}},
			}
			if row.missing {
				head.Verdicts = nil
			}
			repo.PullRequests = append(repo.PullRequests, window.PullRequest{
				Number: 40, Issue: three.Key, Base: "main", Heads: []window.PRHead{head},
			})
			models := Fit([]Window{each}, "abc1234")
			wantConflicts, wantLoops := 0, 0
			want := SendBacks{
				Phase: phase.Merging, Segments: 4,
				Causes: []CauseCount{{Cause: raw.CauseRedChecksOrConflict, Count: 1}},
				Moves:  []MoveCount{{Cause: raw.CauseRedChecksOrConflict, To: phase.Implementing, Count: 1}},
			}
			if row.logged || row.conflict || row.missing {
				wantConflicts, wantLoops = 1, 1
				want.Causes, want.Moves = nil, nil
			}
			if models.Conflicts.Stretches != 2 || models.Conflicts.Conflicts != wantConflicts {
				t.Errorf("fit = %d stretches, %d conflicts; want 2 and %d",
					models.Conflicts.Stretches, models.Conflicts.Conflicts, wantConflicts)
			}
			if len(models.Loops) != wantLoops {
				t.Errorf("conflict donors = %+v; want %d", models.Loops, wantLoops)
			} else if wantLoops == 1 {
				loop := models.Loops[0]
				if loop.Turns() != 2 || loop.Length() != 50*time.Minute ||
					!reflect.DeepEqual(loop.Rework, []sim.Duration{sim.Duration(30 * time.Minute)}) ||
					loop.Return != sim.Duration(20*time.Minute) {
					t.Errorf("conflict donor = %+v; want 30 minutes of rework and 20 of return", loop)
				}
			}
			found := false
			for _, got := range models.SendBacks {
				if got.Phase == phase.Merging {
					found = true
					if !reflect.DeepEqual(got, want) {
						t.Errorf("ordinary merging send-backs = %+v; want %+v", got, want)
					}
				}
			}
			if !found {
				t.Fatal("the fit omitted merging's segment denominator")
			}
		})
	}
}
