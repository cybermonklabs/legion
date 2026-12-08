package sim

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The spec's Design supplies the first eighteen assumptions. Their numbers and
// order are a contract, not an incidental copy of their explanatory wording.
const designAssumptionCount = 18

// Every assumption of the spec's Design is in sim.Assumptions under its own number and in the
// Design's order, and each assumption the simulator makes, those the plan added among them,
// gives its evidence in a recorded window, the direction it moves each measure of R4 in if it
// is wrong, and the reading of a window that would test it, so that a reader of a run can weigh
// what it rests on.
func TestEveryAssumptionOfTheDesignIsListed(t *testing.T) {
	t.Parallel()
	byNumber := map[int]Assumption{}
	for at, assumption := range Assumptions {
		if assumption.Number != at+1 {
			t.Errorf("the assumption in place %d is numbered %d; the list runs 1 up in order", at+1, assumption.Number)
		}
		if _, twice := byNumber[assumption.Number]; twice {
			t.Errorf("two assumptions are numbered %d", assumption.Number)
		}
		byNumber[assumption.Number] = assumption
	}
	for number := 1; number <= designAssumptionCount; number++ {
		if _, ok := byNumber[number]; !ok {
			t.Errorf("assumption %d of the Design is in no list", number)
		}
	}
	if len(Assumptions) <= designAssumptionCount {
		t.Errorf("the list holds %d assumptions; want the Design's %d and the simulator's own",
			len(Assumptions), designAssumptionCount)
	}
	for _, assumption := range Assumptions {
		switch {
		case assumption.Evidence == "":
			t.Errorf("assumption %d gives no evidence in a recorded window", assumption.Number)
		case assumption.Reading == "":
			t.Errorf("assumption %d gives no reading of a window that would test it", assumption.Number)
		case len(assumption.Directions) == 0:
			t.Errorf("assumption %d gives no direction it moves a measure in", assumption.Number)
		}
		for _, direction := range assumption.Directions {
			if direction.Moves == "" {
				t.Errorf("assumption %d names the measure %s with no direction", assumption.Number, direction.Measure)
			}
			if direction.Measure != EveryMeasure && !slices.Contains(MeasureGroups, direction.Measure) {
				t.Errorf("assumption %d gives a direction for %q, which is no measure of R4",
					assumption.Number, direction.Measure)
			}
		}
		for _, measure := range MeasureGroups {
			named := slices.ContainsFunc(assumption.Directions, func(d Direction) bool {
				return d.Measure == measure || d.Measure == EveryMeasure
			})
			if !named {
				t.Errorf("assumption %d gives no direction for the measure %s", assumption.Number, measure)
			}
		}
	}
}

// Assumption 35 is about a conflicting head that keeps its phase. A run rests on it only where
// its window holds a repository and the run's own rule keeps such a head in its phase, or is a
// caller's own rule, whose conflict path is unknown. The rule the run picks decides, not the
// rule the window was recorded under.
func TestOnlyARunWhoseRuleCanKeepAConflictInItsPhaseNamesTheMergeForwardAssumption(t *testing.T) {
	t.Parallel()
	const mergeForward = 35
	for _, row := range []struct {
		name, recorded, admission string
		noRepository              bool
		want                      bool
	}{
		{name: "w1 under its own rule", recorded: "legion-v20.42.5", admission: "legion-v20.42.5"},
		{name: "w2 under its own rule", recorded: "legion-v19.57.3", admission: "legion-v19.57.3"},
		{name: "w3 under its own rule", recorded: "legion-v22.14.1", admission: "legion-v22.14.1", want: true},
		{name: "w1 under main", recorded: "legion-v20.42.5", admission: "main", want: true},
		{name: "w3 under the w1 rule", recorded: "legion-v22.14.1", admission: "legion-v20.42.5"},
		{name: "w1 under a caller's own rule", recorded: "legion-v20.42.5", admission: "test-cap+cap=1", want: true},
		{name: "no repository under main", recorded: "legion-v22.14.1", admission: "main", noRepository: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := queueFixture(t)
			if row.noRepository {
				w = fixtureWindow(t, 1, fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "10:00", "11:00")))
			}
			report, err := RunSeeds(recordedBy(w, row.recorded), Options{
				Admission: row.admission, Merge: "recorded", Priority: "rank", Seeds: []uint64{1},
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := slices.Contains(report.Assumptions, mergeForward); got != row.want {
				t.Errorf("the run names the assumptions %v; want assumption %d named %v", report.Assumptions, mergeForward, row.want)
			}
		})
	}
}

// plain removes markdown quoting and normalizes spacing for the page's
// assumption and measure comparisons (page_doc_test.go).
func plain(text string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(text, "`", "")), " ")
}
