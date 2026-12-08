package sim

import (
	"slices"
	"strings"
	"testing"
)

// designAssumptions is the list of the spec's Design, "The assumptions", copied here as data:
// the eighteen the spec names, in its order, each by its number. sim.Assumptions holds each of
// them, in the same order, and then the assumptions the simulator adds of its own.
var designAssumptions = map[int]string{
	1:  "A work segment takes the length that the record or its model gives, at any number in flight, times the slowdown factor of R3.",
	2:  "A stretch past the review keeps its recorded or modelled length and outcome.",
	3:  "Send-backs keep their recorded count and cause, or those of their model.",
	4:  "A link removal, a child moved out, a gate closing and an outside blocker's close happen at their recorded time, or at their recorded offset from the wait's start.",
	5:  "A person answers at the recorded time, or at the recorded offset.",
	6:  "The issues in flight at the window's start enter in their recorded state.",
	7:  "An issue may start once its todo, its links, its gate, its ancestors and its tree allow it, at the times recorded.",
	8:  "The work of an issue that never started in the window is unknown.",
	9:  "A link or a child has the lifetime that its events give it.",
	10: "A slot that comes free is given out in the same pass.",
	11: "A waiting issue costs no pod after the idle release.",
	12: "An issue that stops working at the window's end would not have finished.",
	13: "An issue that reopens keeps its later work.",
	14: "A child's filing moves with its parent's start.",
	15: "Arrivals, priorities and ranks are the same under every rule.",
	16: "The tokens and the kills move with the work in flight at the rates fitted on the other windows.",
	17: "The merge queue's entries of other projects arrive as recorded, and its settings are those in force in the window.",
	18: "The base takes its recorded merges at their recorded times under every rule, and a head holds what the record shows it held.",
}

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
	for number, text := range designAssumptions {
		assumption, ok := byNumber[number]
		if !ok {
			t.Errorf("assumption %d of the Design is in no list: %s", number, text)
			continue
		}
		if plain(assumption.Text) != plain(text) {
			t.Errorf("assumption %d reads\n  %s\nand the Design's reads\n  %s", number, assumption.Text, text)
		}
	}
	if len(Assumptions) <= len(designAssumptions) {
		t.Errorf("the list holds %d assumptions; want the Design's %d and the simulator's own",
			len(Assumptions), len(designAssumptions))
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

// plain is a text as the test compares two of them: its markdown quoting taken off, so that the
// spec's `todo` and the list's todo are one word, and its spacing made even.
func plain(text string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(text, "`", "")), " ")
}
