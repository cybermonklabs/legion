package sim_test

import (
	"maps"
	"math"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// TestDoneCountsTheIssuesThatStoodInTheLineAtTheirLastClose proves R4's "The issues that reach
// done" over the work the simulator runs (R2's "each issue's arrival in the line"): done and
// doneWithoutWork count only the issues of the window's project that stood in Legion's line at
// some moment of the window's reach, on the record and on a run alike. An issue is done at the
// daemon's leave at done, which a later Dispatch write of the same close moves nowhere, unless
// Dispatch shows it leaving done after that leave and reaching done again, when its last close
// counts. Each row adds one issue that does no work to the window arrival-at-once-and-waiting,
// whose ACME-1 and ACME-2 work to done at 11:00 and 12:00, and runs it under the rule it ran.
// The added issue alone stands at P0, so the wait of urgent work at P0 is the minutes from its
// arrival in the line at 10:00 to the moment it is done.
func TestDoneCountsTheIssuesThatStoodInTheLineAtTheirLastClose(t *testing.T) {
	t.Parallel()
	minutes := func(opens time.Time, n int) time.Time { return opens.Add(time.Duration(n) * time.Minute) }
	urgent := func(opens time.Time, key string, timeline window.IssueTimeline, status ...window.StatusAt) *window.Issue {
		return &window.Issue{
			Key: key, Project: "ACME",
			Status:   append([]window.StatusAt{{At: opens, Status: "todo"}}, status...),
			Labels:   []window.LabelsAt{{At: opens, Labels: []string{"legion"}}},
			Priority: []window.PriorityAt{{At: opens, Priority: "P0"}},
			Rank:     []window.RankAt{{At: opens, Rank: "z7"}},
			Timeline: timeline,
		}
	}
	for _, row := range []struct {
		name  string
		issue func(opens time.Time) *window.Issue
		want  map[string]float64
	}{
		{
			// ACME-8 moves to in_progress at 10:00 with no label and Dispatch moves it to done
			// at 10:30: it never stood at todo with the legion label, so no rule could move it.
			name: "an issue of the project that never stood in the line",
			issue: func(opens time.Time) *window.Issue {
				return &window.Issue{
					Key: "ACME-8", Project: "ACME",
					Status: []window.StatusAt{{At: opens, Status: "in_progress"}, {At: minutes(opens, 30), Status: "done"}},
					Labels: []window.LabelsAt{{At: opens, Labels: []string{}}},
					Rank:   []window.RankAt{{At: opens, Rank: "z8"}},
				}
			},
			want: map[string]float64{"done": 2, "doneWithoutWork": 0},
		},
		{
			// OTHERA-1 stands at todo with the legion label from 10:00 and Dispatch moves it to
			// done at 10:30, but it is another project's: the window holds it only as a blocker
			// or a parent of the project's work.
			name: "an issue of another project",
			issue: func(opens time.Time) *window.Issue {
				return &window.Issue{
					Key: "OTHERA-1", Project: "OTHERA",
					Status: []window.StatusAt{{At: opens, Status: "todo"}, {At: minutes(opens, 30), Status: "done"}},
					Labels: []window.LabelsAt{{At: opens, Labels: []string{"legion"}}},
					Rank:   []window.RankAt{{At: opens, Rank: "z1"}},
				}
			},
			want: map[string]float64{"done": 2, "doneWithoutWork": 0},
		},
		{
			// ACME-9 enters the line at 10:00 with the tree of ACME-1, an entry the reader
			// records though the issue carries no label of its own, and Dispatch moves it to
			// done at 10:30, before the line reaches it: no daemon line shows that close.
			name: "an issue that stood in the line, did no work and closes only in Dispatch",
			issue: func(opens time.Time) *window.Issue {
				return &window.Issue{
					Key: "ACME-9", Project: "ACME",
					Status:   []window.StatusAt{{At: opens, Status: "todo"}, {At: minutes(opens, 30), Status: "done"}},
					Labels:   []window.LabelsAt{{At: opens, Labels: []string{}}},
					Rank:     []window.RankAt{{At: opens, Rank: "z9"}},
					Timeline: window.IssueTimeline{Entries: []window.Entry{{At: opens, Tree: "ACME-1", Generation: 1}}},
				}
			},
			want: map[string]float64{"done": 3, "doneWithoutWork": 1},
		},
		{
			// ACME-6 is a child released to todo at 10:00 with no label of its own, so the reader
			// records no entry of it; the daemon held it all the same, and takes it out of the
			// workflow at done at 10:30: the daemon's leave shows it stood in the line.
			name: "a child the daemon held with no entry of the reader's",
			issue: func(opens time.Time) *window.Issue {
				return &window.Issue{
					Key: "ACME-6", Project: "ACME",
					Status:   []window.StatusAt{{At: opens, Status: "todo"}, {At: minutes(opens, 30), Status: "done"}},
					Labels:   []window.LabelsAt{{At: opens, Labels: []string{}}},
					Rank:     []window.RankAt{{At: opens, Rank: "z6"}},
					Timeline: window.IssueTimeline{Leaves: []window.Leave{{At: minutes(opens, 30), Status: "done"}}},
				}
			},
			want: map[string]float64{"done": 3, "doneWithoutWork": 1},
		},
		{
			// The daemon takes ACME-7 out of the workflow at done at 11:00 and Dispatch shows
			// done at 11:05, the daemon's own write arriving late: one close, at 11:00.
			name: "a Dispatch write that lags the daemon's leave at done",
			issue: func(opens time.Time) *window.Issue {
				return urgent(opens, "ACME-7", window.IssueTimeline{
					Entries: []window.Entry{{At: opens, Tree: "ACME-7", Generation: 1}},
					Leaves:  []window.Leave{{At: minutes(opens, 60), Status: "done"}},
				}, window.StatusAt{At: minutes(opens, 65), Status: "done"})
			},
			want: map[string]float64{"done": 3, "doneWithoutWork": 1, "urgent.P0.done.medianMinutes": 60},
		},
		{
			// The daemon takes ACME-7 out at done at 11:00 and Dispatch shows it done then; a
			// person moves it back to in_progress at 11:30 and to done again at 12:00, which no
			// daemon line shows: its last close, at 12:00, counts.
			name: "a close Dispatch shows after the issue left done again",
			issue: func(opens time.Time) *window.Issue {
				return urgent(opens, "ACME-7", window.IssueTimeline{
					Entries: []window.Entry{{At: opens, Tree: "ACME-7", Generation: 1}},
					Leaves:  []window.Leave{{At: minutes(opens, 60), Status: "done"}},
				},
					window.StatusAt{At: minutes(opens, 60), Status: "done"},
					window.StatusAt{At: minutes(opens, 90), Status: "in_progress"},
					window.StatusAt{At: minutes(opens, 120), Status: "done"})
			},
			want: map[string]float64{"done": 3, "doneWithoutWork": 1, "urgent.P0.done.medianMinutes": 120},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := readFixture(t, filepath.Join(windowsDir, "arrival-at-once-and-waiting.json"))
			added := row.issue(w.From)
			w.Issues[added.Key] = added
			got, err := sim.Run(w, sim.Options{Admission: "main", Merge: "recorded", Priority: "priority-first", Seed: 1})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			for _, side := range []struct {
				name string
				card sim.Scorecard
			}{{"the record", sim.Score(w)}, {"the run", got.Scorecard}} {
				measured := map[string]float64{}
				for _, each := range sim.MeasuresOf(side.card) {
					measured[each.Name] = each.Value
				}
				for _, name := range slices.Sorted(maps.Keys(row.want)) {
					if value, ok := measured[name]; !ok {
						t.Errorf("%s holds no measure %s", side.name, name)
					} else if math.Abs(value-row.want[name]) > 1e-9 {
						t.Errorf("%s gives %s %v; want %v", side.name, name, value, row.want[name])
					}
				}
			}
		})
	}
}
