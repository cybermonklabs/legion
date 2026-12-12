package sim

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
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

// Assumption 36 is about the exits the recorded merge rule gives the project's own queue stays:
// each leaves at its recorded calendar moment, or at its entry where that comes later. A run
// rests on it only where the merge rule it picks is that rule, whatever its admission rule and
// the window's recorded release, where it keeps the record's own outcomes, since a run that draws
// them gives each stay a drawn length from its entry, and where its window holds a stay of the
// project's own pull request that the record ends after the window's start, or never ends. A
// stay that stood in the queue at the start is one: the run keeps its recorded entry, and its
// queue shows the stay leaving at its recorded exit. A stay that ended at or before the start is
// the record's past (run.readQueues), and none. The rule a name builds decides, not the name: a
// caller's registry may give "recorded" to a rule of its own, and the recorded rule a name of its
// own. github-queue and merge-window are registered by internal/sim/queue, which this package's
// external tests import (windows_test.go), so this test binary's Rules holds them.
func TestOnlyARunUnderTheRecordedMergeRuleNamesItsRecordedExitsAssumption(t *testing.T) {
	t.Parallel()
	const recordedExits = 36
	callers := NewRegistry()
	for _, err := range []error{
		Register(callers, Admission, Rule[AdmissionRule]{
			Name: "main", Doc: "the simulator's own main rule",
			New: func(Params) (AdmissionRule, error) { return Pick[AdmissionRule](Rules, Admission, "main") },
		}),
		Register(callers, Priority, Rule[PriorityRule]{
			Name: "rank", Doc: "the simulator's own rank rule",
			New: func(Params) (PriorityRule, error) { return Pick[PriorityRule](Rules, Priority, "rank") },
		}),
		Register(callers, Merge, Rule[MergeRule]{
			Name: "recorded", Doc: "a caller's own rule under the recorded rule's name",
			New: func(Params) (MergeRule, error) { return &newestFirstRule{due: map[string]pendingMerge{}}, nil },
		}),
		Register(callers, Merge, Rule[MergeRule]{
			Name: "kept-record", Doc: "the simulator's recorded rule under a caller's own name",
			New: func(Params) (MergeRule, error) { return recordedMergeRule{}, nil },
		}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	noRepository := func(t *testing.T) window.Window {
		return fixtureWindow(t, 1, fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "10:00", "11:00")))
	}
	otherProjects := func(t *testing.T) window.Window {
		w := queueFixture(t)
		pulls := w.Repositories["acme/repo-1"].PullRequests
		for i := range pulls {
			pulls[i].Issue, pulls[i].OtherProject = "", true
		}
		return w
	}
	standingAtStart := func(t *testing.T) window.Window {
		w := queueFixture(t)
		pulls := w.Repositories["acme/repo-1"].PullRequests
		for i := range pulls {
			pulls[i].QueueStays[0].Entered = at(t, "07:30")
		}
		return w
	}
	// stayedFrom is the fixture with each of its stays in the queue from entered to exited,
	// "" being a stay the record never ends, which neither merges nor is removed.
	stayedFrom := func(entered, exited string) func(*testing.T) window.Window {
		return func(t *testing.T) window.Window {
			w := queueFixture(t)
			pulls := w.Repositories["acme/repo-1"].PullRequests
			for i := range pulls {
				stay := &pulls[i].QueueStays[0]
				stay.Entered, stay.Exited = at(t, entered), moment(t, exited)
				if exited == "" {
					stay.Merged, stay.ExitCause = false, ""
				}
			}
			return w
		}
	}
	for _, row := range []struct {
		name, recorded, admission, merge string
		rules                            *Registry
		lengths                          Lengths
		fixture                          func(*testing.T) window.Window
		want                             bool
		stays                            []string
	}{
		{name: "w1 under its own rule", recorded: "legion-v20.42.5", admission: "legion-v20.42.5", merge: "recorded", want: true},
		{name: "w2 under its own rule", recorded: "legion-v19.57.3", admission: "legion-v19.57.3", merge: "recorded", want: true},
		{name: "w3 under its own rule", recorded: "legion-v22.14.1", admission: "legion-v22.14.1", merge: "recorded", want: true},
		{name: "w1 under main", recorded: "legion-v20.42.5", admission: "main", merge: "recorded", want: true},
		{name: "w1 under a caller's own admission rule", recorded: "legion-v20.42.5", admission: "test-cap+cap=1", merge: "recorded", want: true},
		{name: "GitHub's modelled queue", recorded: "legion-v20.42.5", admission: "legion-v20.42.5", merge: "github-queue"},
		{name: "the merge window", recorded: "legion-v20.42.5", admission: "main", merge: "merge-window"},
		{name: "a caller's queue that keeps each recorded stay length", recorded: "legion-v20.42.5", admission: "main", merge: "test-newest-first"},
		{name: "the recorded rule with stays drawn from the models", recorded: "legion-v20.42.5", admission: "legion-v20.42.5", merge: "recorded", lengths: drawnLengths{}},
		{name: "a caller's own rule named recorded", recorded: "legion-v20.42.5", admission: "main", merge: "recorded", rules: callers},
		{name: "the recorded rule under a caller's own name", recorded: "legion-v20.42.5", admission: "main", merge: "kept-record", rules: callers, want: true},
		{name: "no repository", recorded: "legion-v20.42.5", admission: "legion-v20.42.5", merge: "recorded", fixture: noRepository},
		{name: "another project's stays alone", recorded: "legion-v20.42.5", admission: "legion-v20.42.5", merge: "recorded", fixture: otherProjects},
		{name: "stays that stood in the queue at the window's start alone", recorded: "legion-v20.42.5", admission: "legion-v20.42.5", merge: "recorded", fixture: standingAtStart, want: true, stays: []string{"07:30:00-13:00:00 merged", "07:30:00-14:00:00 merged"}},
		{name: "unended stays that stood in the queue at the window's start alone", recorded: "legion-v20.42.5", admission: "legion-v20.42.5", merge: "recorded", fixture: stayedFrom("07:30", ""), want: true},
		{name: "stays that left the queue before the window's start alone", recorded: "legion-v20.42.5", admission: "legion-v20.42.5", merge: "recorded", fixture: stayedFrom("07:00", "07:30")},
		{name: "stays that left the queue at the window's start alone", recorded: "legion-v20.42.5", admission: "legion-v20.42.5", merge: "recorded", fixture: stayedFrom("07:30", "08:00")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fixture := queueFixture
			if row.fixture != nil {
				fixture = row.fixture
			}
			report, err := RunSeeds(recordedBy(fixture(t), row.recorded), Options{
				Rules: row.rules, Admission: row.admission, Merge: row.merge, Priority: "rank",
				Seeds: []uint64{1}, Lengths: row.lengths,
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := slices.Contains(report.Assumptions, recordedExits); got != row.want {
				t.Errorf("the run names the assumptions %v; want assumption %d named %v", report.Assumptions, recordedExits, row.want)
			}
			if row.stays != nil {
				// The assumption discloses the recorded exits a standing stay keeps; it moves
				// neither the stay's recorded entry nor its recorded exit.
				requireStays(t, recordedBy(fixture(t), row.recorded), Options{
					Rules: row.rules, Admission: row.admission, Merge: row.merge, Priority: "rank",
					Seed: 1, Lengths: row.lengths,
				}, row.stays...)
			}
		})
	}
}

// plain removes markdown quoting and normalizes spacing for the page's
// assumption and measure comparisons (page_doc_test.go).
func plain(text string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(text, "`", "")), " ")
}
