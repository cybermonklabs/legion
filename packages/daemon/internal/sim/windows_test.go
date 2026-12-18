// This file holds the check k1 of the issue's verification: the fixture windows of
// testdata/windows, each run under every rule and seed its own file names, with every measure
// of the spec's R4 compared with the value its author worked out by hand from the window's own
// events (testdata/windows/README.md works each one out).
//
// The tests stand in package sim_test because they pick the merge rules by name, which
// internal/sim/queue registers and which package sim itself cannot import.
package sim_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim"
	_ "github.com/sjawhar/legion/daemon/internal/sim/queue"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// windowsDir is where the fixture windows of k1 live, one file for each row of k1Rows.
const windowsDir = "testdata/windows"

// k1Row is one row of that list: the window file that holds the fact, the fact itself and the
// rules the row says the window runs under, of any kind.
type k1Row struct {
	file  string
	fact  string
	rules []string
}

// k1Rows lists the fixture windows of k1, one row for each fact they hold.
var k1Rows = []k1Row{
	{
		file:  "arrival-at-once-and-waiting",
		fact:  "one arrival starts at once; a second waits for a slot and starts when the first gives its slot back",
		rules: []string{"main", "legion-v20.42.5"},
	},
	{
		file:  "p0-child-inherits-p0",
		fact:  "a child with resolved P0 waits for the same runnable-run ceiling",
		rules: []string{"main"},
	},
	{
		file:  "p0-bound",
		fact:  "numeric P0 creates no separate admission capacity",
		rules: []string{"main"},
	},
	{
		file:  "phase-goes-on-while-waiting",
		fact:  "a phase goes on while its issue waits on a link; only its next start waits",
		rules: []string{"main", "legion-v20.42.5"},
	},
	{
		file:  "wait-stops-the-phase",
		fact:  "an open child moves a started parent to awaiting_children, and the phase's rest starts again from where it stopped",
		rules: []string{"main"},
	},
	{
		file:  "design-gate-holds-a-start",
		fact:  "a closed design gate holds a member's start until it opens",
		rules: []string{"main"},
	},
	{
		file:  "ancestor-hold",
		fact:  "native main does not inherit an ancestor's own hold, while the record keeps its later child start",
		rules: []string{"main"},
	},
	{
		file:  "link-added-and-removed",
		fact:  "a blocked_by link added and taken off inside the window",
		rules: []string{"main", "legion-v19.57.3"},
	},
	{
		file:  "child-filed-after-parent-start",
		fact:  "a child filed after its parent starts moves with the parent's start when the cap delays it",
		rules: []string{"main"},
	},
	{
		file:  "reopened-issue",
		fact:  "an issue that reopens keeps its later work",
		rules: []string{"main"},
	},
	{
		file:  "turns-working-and-idle",
		fact:  "turns that make a holder working and then idle",
		rules: []string{"main"},
	},
	{
		file:  "review-send-back-and-failed-test",
		fact:  "a review that asks for changes and a failed test",
		rules: []string{"main"},
	},
	{
		file:  "merge-queue",
		fact:  "a pull request enters a queue; a group that GitHub rebuilds after a failed check; a removal with its cause; an entry of another project; a merge",
		rules: []string{"main", "github-queue"},
	},
	{
		file:  "conflict-kept-as-recorded",
		fact:  "a conflict the rule does not move keeps its recorded time and outcome",
		rules: []string{"main"},
	},
	{
		file:  "conflict-git-decides",
		fact:  "a conflict that git decides when the rule moves the wait",
		rules: []string{"main"},
	},
	{
		file:  "conflict-model-decides",
		fact:  "a read that git cannot answer, which the window's model decides",
		rules: []string{"main"},
	},
	{
		file:  "conflict-moved-past-a-push",
		fact:  "a read a rule moves past a push of its pull request, which git decides on the head the read names",
		rules: []string{"main"},
	},
	{
		file:  "conflict-reads-built",
		fact:  "a window whose log holds no read of a merge state, whose reader builds one read at the end of each stretch after implementing",
		rules: []string{"main"},
	},
	{
		file:  "conflict-two-heads",
		fact:  "a conflict between two pull requests of one queue",
		rules: []string{"github-queue"},
	},
	{
		file:  "conflict-no-path-in-common",
		fact:  "two pull requests whose heads change no path in common, which the merge window lets in together",
		rules: []string{"github-queue", "merge-window"},
	},
	{
		file:  "merge-window",
		fact:  "the merge window's order holds a pull request behind a ready one of higher delivery rank that it conflicts with, decided on the head each pull request's work has reached where a rule moves that work past a push",
		rules: []string{"merge-window", "priority-first"},
	},
	{
		file:  "board-rank-alone",
		fact:  "board rank alone orders the line apart from priority",
		rules: []string{"main", "board-rank-alone"},
	},
	{
		file:  "combined-rules",
		fact:  "one run with admission by signals, the merge window's order and board rank alone together",
		rules: []string{"main", "merge-window", "board-rank-alone"},
	},
	{
		file:  "one-rule-of-each-kind",
		fact:  "one admission, one merge and one priority rule, each picked by its name, a recorded release's among them",
		rules: []string{"legion-v19.57.3", "github-queue", "priority-first"},
	},
	{
		file:  "every-recorded-rule",
		fact:  "the same work under each recorded rule and main, where the four differ",
		rules: []string{"legion-v19.57.3", "legion-v20.42.5", "legion-v22.14.1", "main"},
	},
	{
		file:  "both-orders",
		fact:  "a window before priority banding, read in the rank and priority-first orders",
		rules: []string{"legion-v20.42.5", "rank", "priority-first"},
	},
	{
		file:  "delivery-rank",
		fact:  "a start prerequisite takes the rank of the issue it blocks",
		rules: []string{"main", "delivery-rank"},
	},
	{
		file:  "signal-holds-a-start",
		fact:  "a signal over the limit that the window's file gives holds a start below P0, and a P0 issue still starts",
		rules: []string{"main"},
	},
	{
		file:  "forty-two-more-in-flight",
		fact:  "a segment's time under the slowdown factor",
		rules: []string{"main"},
	},
	{
		file:  "down-span",
		fact:  "the daemon's down span holds every start",
		rules: []string{"main"},
	},
	{
		file:  "never-started-work",
		fact:  "an issue the record never started, under each scenario",
		rules: []string{"main"},
	},
	{
		file:  "scorecard-from-record",
		fact:  "each measure of R4 read from the record with no simulation",
		rules: nil,
	},
	{
		file:  "rule-judge",
		fact:  "a queued entry, a head it shares, two heads in conflict and a pull request of no issue, whose verdicts at every moment the rule judge checks (windowjudge)",
		rules: nil,
	},
	{
		file:  "give-way",
		fact:  "a repository's complete reads with a gap of more than 15 minutes, in which the window gives way, and the read that ends it (windowjudge)",
		rules: nil,
	},
	{
		file:  "rule-judge-rank",
		fact:  "two pull requests of one issue, a third lower on the board of one project and one priority, and a pull request above all three that closes, whose planted holds the rule judge ranks, and a merge by a recorded squash commit whose pairs the merge lister leaves unjudged (windowjudge)",
		rules: nil,
	},
	{
		file:  "recorded-facts",
		fact:  "two heads with recorded draft, branch, stack, writer permission, required contexts and head results, one ready and one with a failed required check (windowjudge)",
		rules: nil,
	},
}

// simRules is every rule the simulator's own packages register, by kind: the names a window
// file can pick. The registry a test binary holds also carries the rules that package sim's own
// tests register, so the list is written out here rather than read from it, and the test fails
// for a name the registry does not hold.
var simRules = map[sim.Kind][]string{
	sim.Admission: {"legion-v19.57.3", "legion-v20.42.5", "legion-v22.14.1", "main"},
	sim.Merge:     {"github-queue", "merge-window", "recorded"},
	sim.Priority:  {"board-rank-alone", "delivery-rank", "priority-first", "rank", "shared-rank"},
}

// Every fixture window runs under each rule and seed its own file names, and each measure of
// R4 of each of those runs, and of the window's own record with no run, is the value the
// window's author worked out by hand.
func TestTheWindowsOfK1(t *testing.T) {
	for _, path := range windowFiles(t) {
		name := nameOf(path)
		t.Run(name, func(t *testing.T) {
			w := readFixture(t, path)
			for _, line := range sim.CheckExpected(name, w, sim.Rules) {
				t.Error(line)
			}
		})
	}
}

// The windows cover every row of the plan's list "The windows of k1", and every rule the
// simulator registers is picked by the name of at least one of them.
func TestTheWindowsOfK1CoverEveryRow(t *testing.T) {
	picked := map[string]bool{}
	held := map[string]bool{}
	for _, path := range windowFiles(t) {
		name := nameOf(path)
		held[name] = true
		w := readFixture(t, path)
		for _, each := range w.Expect.Runs {
			for _, rule := range []string{each.Admission, each.Merge, each.Priority} {
				picked[baseName(rule)] = true
			}
		}
	}
	rows := map[string]bool{}
	for _, row := range k1Rows {
		rows[row.file] = true
		if !held[row.file] {
			t.Errorf("no window %s.json holds the fact %q", row.file, row.fact)
			continue
		}
		w := readFixture(t, filepath.Join(windowsDir, row.file+".json"))
		for _, rule := range row.rules {
			if !names(w, rule) {
				t.Errorf("the window %s does not run under %s, which its row names", row.file, rule)
			}
		}
	}
	for name := range held {
		if !rows[name] {
			t.Errorf("the window %s holds no row of the list of k1", name)
		}
	}
	for _, kind := range sim.Kinds {
		registered := map[string]bool{}
		for _, rule := range sim.Rules.Describe(kind) {
			registered[rule.Name] = true
		}
		for _, name := range simRules[kind] {
			if !registered[name] {
				t.Errorf("no %s rule is registered as %s", kind, name)
			}
			if !picked[name] {
				t.Errorf("no window of k1 picks the %s rule %s by its name", kind, name)
			}
		}
	}
}

// A run takes any combination of one registered admission rule, one merge rule and one
// priority rule: every combination over one fixture window completes and its output names the
// three rules it took. The combination of board rank alone, admission by signals and the merge
// window — the candidate of R7 that the simulator's parent spec adds — is one of them.
func TestOneRunTakesARuleOfEachKindInAnyCombination(t *testing.T) {
	w := readFixture(t, filepath.Join(windowsDir, "one-rule-of-each-kind.json"))
	// The rule that admits by signals is the same rule value under another name, so the
	// combinations hold it beside the four the registry lists.
	bySignals := "main+signals=ceiling+limit.idle=0.5"
	combined := 0
	for _, admission := range append(slices.Clone(simRules[sim.Admission]), bySignals) {
		for _, merge := range simRules[sim.Merge] {
			for _, priority := range simRules[sim.Priority] {
				report, err := sim.RunSeeds(w, sim.Options{
					Admission: admission, Merge: merge, Priority: priority, Seeds: []uint64{1},
				})
				if err != nil {
					t.Errorf("the run under %s, %s and %s: %v", admission, merge, priority, err)
					continue
				}
				took := map[sim.Kind]string{sim.Admission: admission, sim.Merge: merge, sim.Priority: priority}
				for kind, name := range took {
					if report.Rules[kind] != name {
						t.Errorf("the run under %s, %s and %s names its %s rule %q",
							admission, merge, priority, kind, report.Rules[kind])
					}
				}
				if len(report.Picked) != len(sim.Kinds) {
					t.Errorf("the run under %s, %s and %s names %d rules, not %d",
						admission, merge, priority, len(report.Picked), len(sim.Kinds))
				}
				for _, used := range report.Picked {
					if used.Rule != baseName(took[used.Kind]) {
						t.Errorf("the run under %s, %s and %s names its %s rule %q",
							admission, merge, priority, used.Kind, used.Rule)
					}
				}
				if admission == bySignals && merge == "merge-window" && priority == "board-rank-alone" {
					combined++
				}
			}
		}
	}
	if combined != 1 {
		t.Errorf("the combination of board rank alone, admission by signals and the merge window ran %d times, not once", combined)
	}
}

// windowFiles is every fixture window of k1, by path, failing the test for a directory it
// cannot read and for a directory that holds none.
func windowFiles(t *testing.T) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(windowsDir, "*.json"))
	if err != nil {
		t.Fatalf("the windows of k1: %v", err)
	}
	if len(paths) == 0 {
		t.Fatalf("%s holds no window", windowsDir)
	}
	slices.Sort(paths)
	return paths
}

// readFixture is the window file at path with the hand-worked values it holds, failing the test
// for a file it cannot read and for one that holds no such values.
func readFixture(t *testing.T, path string) window.Window {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the window %s: %v", path, err)
	}
	w, _, err := window.Read(path, "")
	if err != nil {
		t.Fatalf("the window %s: %v", path, err)
	}
	if w.Expect == nil {
		t.Fatalf("the window %s holds no hand-worked values", path)
	}
	return w
}

// names says whether the window runs under the rule of that name, parameters apart.
func names(w window.Window, rule string) bool {
	for _, each := range w.Expect.Runs {
		for _, took := range []string{each.Admission, each.Merge, each.Priority} {
			if baseName(took) == rule {
				return true
			}
		}
	}
	return false
}

// baseName is a rule's name without the parameters its name carries: `main` of
// `main+cap=1+p0bound=1`.
func baseName(rule string) string {
	name, _, _ := strings.Cut(rule, "+")
	return name
}

// nameOf is the window's name: the base of its path without the extension.
func nameOf(path string) string {
	return strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
}
