package sim

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// A run's output names what it ran and what it rested on: the rule of each kind with the
// parameters its name gave, the seeds it ran, the assumptions of R3 its measures rest on by
// number, the scenario it gave the work the window never shows, each distribution it drew a
// length from, each queue's settings with their source, the count of each kind of conflict
// decision, the removals whose cause the reader's classifier gave rather than GitHub, and the
// choices of the rule's own record that the loop does not act on.
func TestARunsOutputNamesItsRulesSeedAssumptionsScenarioDistributionsSettingsAndConflictCounts(t *testing.T) {
	t.Parallel()
	// The run's cap holds every issue of the window at once, so that no issue's start waits on
	// another's unfinished work: what the test reads is the output, not the line.
	w := scoredWindow(t)
	report, err := RunSeeds(w, Options{
		Admission: "main+cap=4", Merge: "recorded", Priority: "priority-first",
		Seeds: []uint64{1, 2, 3}, Scenario: ScenarioDrawn, Slowdown: 1.2,
	})
	if err != nil {
		t.Fatalf("RunSeeds: %v", err)
	}

	picked := map[Kind]RuleUsed{}
	for _, rule := range report.Picked {
		picked[rule.Kind] = rule
	}
	for _, want := range []RuleUsed{
		{Kind: Admission, Rule: "main", Params: map[string]string{"cap": "4"}},
		{Kind: Merge, Rule: "recorded"},
		{Kind: Priority, Rule: "priority-first"},
	} {
		got, ok := picked[want.Kind]
		switch {
		case !ok:
			t.Errorf("the output names no %s rule", want.Kind)
		case got.Rule != want.Rule:
			t.Errorf("the output names the %s rule %s; want %s", want.Kind, got.Rule, want.Rule)
		default:
			for name, value := range want.Params {
				if got.Params[name] != value {
					t.Errorf("the %s rule's parameter %s is %q; want %q", want.Kind, name, got.Params[name], value)
				}
			}
		}
	}
	if !slices.Equal(report.Seeds, []uint64{1, 2, 3}) {
		t.Errorf("the output names the seeds %v; want 1, 2 and 3", report.Seeds)
	}
	if report.Scenario != ScenarioDrawn {
		t.Errorf("the output names the scenario %q; want %q", report.Scenario, ScenarioDrawn)
	}
	if report.Slowdown != 1.2 {
		t.Errorf("the output names the slowdown factor %g; want 1.2", report.Slowdown)
	}

	if len(report.Assumptions) == 0 {
		t.Errorf("the output names no assumption")
	}
	numbers := map[int]bool{}
	for _, assumption := range Assumptions {
		numbers[assumption.Number] = true
	}
	for _, number := range report.Assumptions {
		if !numbers[number] {
			t.Errorf("the output names the assumption %d, which no assumption has", number)
		}
	}
	// The scenario drawn gives the work of a started issue of the window to ACME-4, whose work
	// the record never shows, so the run draws one length from the window's own work.
	if len(report.Distributions) == 0 {
		t.Fatalf("the output names no distribution a length was drawn from")
	}
	for _, drawn := range report.Distributions {
		switch {
		case drawn.Name == "":
			t.Errorf("a distribution of the output has no name")
		case drawn.From == "":
			t.Errorf("the distribution %s names no source", drawn.Name)
		case drawn.Draws <= 0:
			t.Errorf("the distribution %s was drawn from %d times", drawn.Name, drawn.Draws)
		}
	}
	if report.Issues["ACME-4"].FirstStart.IsZero() {
		t.Errorf("under the scenario drawn, ACME-4, whose work the record never shows, never starts")
	}

	if len(report.QueueSettings) != 1 {
		t.Fatalf("the output names %d queues' settings; the window holds one queue", len(report.QueueSettings))
	}
	settings := report.QueueSettings[0]
	if settings.Repo != "acme/repo-1" || settings.Source != "history" {
		t.Errorf("the output names the settings of %s from %q; want acme/repo-1 from \"history\"",
			settings.Repo, settings.Source)
	}
	if settings.Params.MergeMethod != "squash" {
		t.Errorf("the settings name the merge method %q; want squash", settings.Params.MergeMethod)
	}

	for _, source := range ConflictSources {
		if _, ok := report.Conflicts.Counts[source]; !ok {
			t.Errorf("the output counts no conflict decisions of the kind %s", source)
		}
	}
	// One of the window's two queue stays ended at a cause the reader's classifier gave; the
	// other ended at GitHub's own reason.
	if report.ClassifiedRemovals != 1 {
		t.Errorf("the output counts %d removals the classifier named; want 1", report.ClassifiedRemovals)
	}

	choices := map[string]string{}
	for _, choice := range report.RecordedChoices {
		choices[choice.Choice] = choice.Value
	}
	for _, want := range []struct{ choice, value string }{
		{"openChildHoldsAcceptance", "true"},
		{"conflictPath", "merge-forward"},
		{"retroAfterClose", "true"},
		{"retroBesideMerge", "true"},
		{"conflictDefersForRound", "true"},
	} {
		if got, ok := choices[want.choice]; !ok {
			t.Errorf("the output names no recorded choice %s of the rule", want.choice)
		} else if got != want.value {
			t.Errorf("the output names the recorded choice %s as %q; want %q", want.choice, got, want.value)
		}
	}
}

// Each scenario of R2 gives the work of an issue the record never started its own answer: none
// keeps it out of the run and counts it apart, drawn gives it the work of a started issue of the
// window and drawn-done the work of one that finished.
func TestTheScenarioDecidesTheWorkOfAnIssueTheRecordNeverStarted(t *testing.T) {
	t.Parallel()
	w := scoredWindow(t)
	for _, row := range []struct {
		scenario Scenario
		starts   bool
	}{
		{ScenarioNone, false},
		{ScenarioDrawn, true},
		{ScenarioDrawnDone, true},
	} {
		t.Run(string(row.scenario), func(t *testing.T) {
			got := runFixture(t, w, Options{Admission: "main+cap=2", Merge: "recorded", Priority: "rank",
				Seed: 2, Scenario: row.scenario})
			if started := !got.Issues["ACME-4"].FirstStart.IsZero(); started != row.starts {
				t.Errorf("under the scenario %s ACME-4 started: %t; want %t", row.scenario, started, row.starts)
			}
			if got.Scorecard.NeverStarted != 1 {
				t.Errorf("the scorecard counts %d issues the record never started; want 1", got.Scorecard.NeverStarted)
			}
		})
	}
}

// Drawing a donor's hour of work does not draw its recorded close. ACME-2 starts at 10:00
// and finishes at 11:00, whether its donor worked before or after ACME-2's own Dispatch close
// at 12:00. That close describes unworked recorded history, not the drawn work's completion.
func TestADrawnIssuesDoneDoesNotCompareItsCloseWithTheDonorsExit(t *testing.T) {
	t.Parallel()
	for _, scenario := range []Scenario{ScenarioDrawn, ScenarioDrawnDone} {
		t.Run(string(scenario), func(t *testing.T) {
			t.Parallel()
			for _, row := range []struct{ from, to string }{
				{"09:00", "10:00"}, {"12:00", "13:00"},
			} {
				t.Run(row.from, func(t *testing.T) {
					t.Parallel()
					donor := fixtureIssue(t, "ACME-1", row.from, work(t, phase.Implementing, row.from, row.to))
					drawn := fixtureIssue(t, "ACME-2", "10:00")
					drawn.Status = append(drawn.Status, window.StatusAt{At: at(t, "12:00"), Status: "done"})
					got := runTimeline(t, fixtureWindow(t, 2, donor, drawn), Options{
						Admission: "main+cap=2", Merge: "recorded", Priority: "rank", Seed: 1, Scenario: scenario,
					})
					if done := got.Issues[drawn.Key].Done; !done.Equal(at(t, "11:00")) {
						t.Errorf("%s is done at %s; want 11:00:00", drawn.Key, clock(done))
					}
				})
			}
		})
	}
}
