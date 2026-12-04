package sim

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file holds what `legion-sim expect` does: it runs a hand-written fixture window under
// each rule and each seed the window's own file names, twice with the same seed and once with
// another, and compares every measure of the spec's R4 with the value the window's author
// worked out by hand (window.Expect). It also reads the window's scorecard from its record,
// with no run, and compares that. The windows of internal/sim/testdata/windows are the ones
// that comparison is run over.

// expectTolerance is how far a run's measure may stand from the file's and still be the same
// number: a hand-worked value such as a third of an hour is written as a decimal, which no
// float64 holds exactly, so the two are read as one number while they stand this close,
// relative to the larger of them and never below this much.
const expectTolerance = 1e-9

// CheckExpected answers one line for each hand-worked value of w that a run does not give:
// each measure of R4 whose value differs from the file's, under each rule and seed the file
// names; each pair of runs of one seed that differ from each other, which no run of one
// window, rule and seed may; each name a run's output must hold (missingNames) that the
// output does not; and each measure of the window's own record, read with no run, that differs
// from the file's. No line is the answer that every hand-worked value of the window stands.
//
// name is what the lines call the window, the name of its file without the extension, and
// rules the registry its rules are picked from, the simulator's own (Rules) where it is nil.
func CheckExpected(name string, w window.Window, rules *Registry) []string {
	expect := w.Expect
	if expect == nil {
		return []string{fmt.Sprintf("%s: the window holds no hand-worked values", name)}
	}
	lines := compareMeasures(fmt.Sprintf("%s record", name), expect.Record, MeasuresOf(Score(w)))
	if len(expect.Runs) == 0 {
		return lines
	}
	if len(expect.Seeds) == 0 {
		return append(lines, fmt.Sprintf("%s: the window names no seed to run its rules with", name))
	}
	for _, each := range expect.Runs {
		lines = append(lines, checkRun(name, w, each, rules)...)
	}
	return lines
}

// checkRun is CheckExpected over one of the window's runs: one rule of each kind, run twice
// with each seed the window names and once with a seed it does not.
func checkRun(name string, w window.Window, each window.ExpectRun, rules *Registry) []string {
	expect := w.Expect
	under := fmt.Sprintf("%s under %s, %s and %s", name, each.Admission, each.Merge, each.Priority)
	opts := Options{
		Rules:     rules,
		Admission: each.Admission, Merge: each.Merge, Priority: each.Priority,
		Scenario: Scenario(each.Scenario), Slowdown: each.Slowdown,
	}
	var lines []string
	// The window's own seeds run twice each, so that two runs of one seed that differ in any
	// measure are caught; another seed runs once, since a fixture window's measures are the
	// same whatever is drawn.
	for _, seed := range append(slices.Clone(expect.Seeds), otherSeed(expect.Seeds)) {
		at := fmt.Sprintf("%s at seed %d", under, seed)
		first, err := RunSeeds(w, withSeed(opts, seed))
		if err != nil {
			lines = append(lines, fmt.Sprintf("%s: %v", at, err))
			continue
		}
		if slices.Contains(expect.Seeds, seed) {
			again, err := RunSeeds(w, withSeed(opts, seed))
			if err != nil {
				lines = append(lines, fmt.Sprintf("%s: %v", at, err))
				continue
			}
			lines = append(lines, compareRuns(at, first.Scorecard, again.Scorecard)...)
		}
		for _, missing := range missingNames(w, first) {
			lines = append(lines, fmt.Sprintf("%s: the output names no %s", at, missing))
		}
		lines = append(lines, compareMeasures(at, each.Measures, MeasuresOf(first.Scorecard))...)
	}
	return lines
}

// withSeed is opts run at that one seed.
func withSeed(opts Options, seed uint64) Options {
	opts.Seed, opts.Seeds = seed, []uint64{seed}
	return opts
}

// otherSeed is a seed the window does not name: one past the largest it does.
func otherSeed(seeds []uint64) uint64 {
	largest := uint64(0)
	for _, seed := range seeds {
		largest = max(largest, seed)
	}
	return largest + 1
}

// compareMeasures is one line for each measure of card whose value differs from the one want
// names, and for each measure want names that the card does not hold. A measure want does not
// name stands at 0: a fixture window names the measures its own events make.
func compareMeasures(at string, want map[string]float64, card []Measured) []string {
	var lines []string
	named := make(map[string]bool, len(card))
	for _, measured := range card {
		named[measured.Name] = true
		if same(want[measured.Name], measured.Value) {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s: %s is %s, and the window gives %s",
			at, measured.Name, Number(measured.Value), Number(want[measured.Name])))
	}
	for _, measure := range slices.Sorted(maps.Keys(want)) {
		if !named[measure] {
			lines = append(lines, fmt.Sprintf("%s: the run holds no measure %s, which the window gives as %s",
				at, measure, Number(want[measure])))
		}
	}
	return lines
}

// compareRuns is one line for each measure two runs of one window, one set of rules and one
// seed differ in: one window, one rule of each kind and one seed give one result (R1).
func compareRuns(at string, first, again Scorecard) []string {
	values := map[string]float64{}
	for _, measured := range MeasuresOf(again) {
		values[measured.Name] = measured.Value
	}
	var lines []string
	for _, measured := range MeasuresOf(first) {
		if same(values[measured.Name], measured.Value) {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s: two runs of the same seed give %s as %s and as %s",
			at, measured.Name, Number(measured.Value), Number(values[measured.Name])))
	}
	return lines
}

// missingNames is each name a run's output must hold that report does not:
// its rules with their parameters, its seeds, its scenario, the assumptions of R3 it rests on,
// the count of each kind of conflict decision with the model the questions git could not answer
// were drawn from, the reads its reader built counted apart from those the daemon's log held,
// the recorded moment of the work each conflict decision stands for, and the settings of each
// merge queue the window holds.
func missingNames(w window.Window, report Report) []string {
	var missing []string
	if len(report.Picked) != len(Kinds) {
		missing = append(missing, "rule of each kind")
	}
	for _, kind := range Kinds {
		if report.Rules[kind] == "" {
			missing = append(missing, string(kind)+" rule")
		}
	}
	if len(report.Seeds) == 0 {
		missing = append(missing, "seed")
	}
	if report.Scenario == "" {
		missing = append(missing, "scenario")
	}
	if len(report.Assumptions) == 0 {
		missing = append(missing, "assumption")
	}
	for _, source := range ConflictSources {
		if _, counted := report.Conflicts.Counts[source]; !counted {
			missing = append(missing, "count of the conflicts "+string(source))
		}
	}
	if report.Conflicts.Model == "" {
		missing = append(missing, "model the conflicts git could not answer were drawn from")
	}
	if reads := report.Conflicts.ReadsLogged + report.Conflicts.ReadsBuilt; reads != readDecisions(report.Conflicts) {
		missing = append(missing, "count of the reads its reader built, apart from the logged reads")
	}
	for _, decision := range report.Conflicts.Decisions {
		if decision.Recorded.IsZero() {
			missing = append(missing, fmt.Sprintf("recorded moment of the conflict decision of %s %d at %s",
				decision.Repo, decision.PullRequest, decision.At.Format(time.RFC3339)))
		}
	}
	named := map[string]bool{}
	for _, settings := range report.QueueSettings {
		named[settings.Repo] = true
	}
	for _, repo := range slices.Sorted(maps.Keys(w.Repositories)) {
		if len(w.Repositories[repo].QueueSettings) > 0 && !named[repo] {
			missing = append(missing, "settings of the merge queue of "+repo)
		}
	}
	return missing
}

// readDecisions is how many of the report's decisions answered a read of a pull request's
// merge state, which its counts of the logged reads and of the reads its reader built add up
// to: a decision of two heads answers no read.
func readDecisions(report ConflictReport) int {
	reads := 0
	for _, decision := range report.Decisions {
		if decision.With == 0 {
			reads++
		}
	}
	return reads
}

// same says whether two measures are one number: a hand-worked decimal and the run's own
// float64 stand this close (expectTolerance).
func same(want, got float64) bool {
	return math.Abs(want-got) <= expectTolerance*max(1, math.Abs(want), math.Abs(got))
}
