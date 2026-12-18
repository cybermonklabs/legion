package sim

import (
	"fmt"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testdoc"
)

// simulatorPageExtract is the committed copy of the two regions of the simulator's page that
// this test reads, in the page's own bytes, which internal/textcheck holds to the page's own
// lines between the same two markers. This test reads no page: a test that read it would put the
// page in its job's filter, since a declared read applies to every compiled source file of a
// run, and a documentation-only edit would then start the whole daemon Go lane.
const simulatorPageExtract = "simulator_page_extract.txt"

// The two markers of each region, which the extract names it by and internal/textcheck finds the
// page's own lines between.
const (
	measuresFrom    = "**`done`**: the issues that reach"
	measuresTo      = "given apart from the slots (assumption 11)."
	assumptionsFrom = "**1.** A work segment takes the length"
	assumptionsTo   = "past-review, in-flight and queue hours under both exit conventions."
)

// measureFacts is what the page says about each measure of R4 (MeasureGroups) beside naming it:
// the reading a person takes from the measure, in the words the page carries. The words of the
// parts a measure is counted by — each cause of a send-back loop, each word a wait ends by, each
// priority the wait of urgent work is read for and each cause of a removal from a merge queue —
// are not here: they are the lists the code counts by (Causes, WaitEnders, UrgentPriorities,
// RemovalCauses), which measureFactsOf adds, so a part added to one of them fails this test
// until the page names it too.
var measureFacts = map[string][]testdoc.Fact{
	"done": {
		{Fact: "the issues that reach done", Phrase: "the issues that reach done in the window"},
		{Fact: "that done counts only the project's issues that stood in Legion's line",
			Phrase: "only the issues of the window's project that stood in Legion's line"},
		{Fact: "that an issue is done at the daemon's close, a later write of done in Dispatch being that same close",
			Phrase: "a later write of done in Dispatch is that same close"},
		{Fact: "that the last close counts where Dispatch shows the issue reopened after the daemon's close",
			Phrase: "the last close counts"},
		{Fact: "that Dispatch's moment counts where the daemon shows no done",
			Phrase: "where the daemon shows no done, Dispatch's own moment does"},
		{Fact: "that a leave at backlog, triage or icebox is no done",
			Phrase: "A leave at backlog, triage or icebox is no done"},
		{Fact: "that exhausting unfinished observed work is not a close",
			Phrase: "Exhausting an unfinished segment"},
		{Fact: "that a Dispatch-only close after parking keeps its external time",
			Phrase: "A later Dispatch-only close after parking keeps its recorded time"},
		{Fact: "that a forecast ignores future recorded terminal dispositions",
			Phrase: "not the held-out window's future done, parked or censored disposition"},
		{Fact: "the issues done with no work in the window, counted apart", Phrase: "doneWithoutWork"},
		{Fact: "the work left at the window's end, counted apart", Phrase: "workLeft"},
		{Fact: "the issues the record never started, counted apart", Phrase: "neverStarted"},
	},
	"waitOnlyForSlot": {
		{Fact: "the started issues whose wait has ended and that wait only for a slot",
			Phrase: "whose wait has ended and that wait only for a slot"},
		{Fact: "the average over time, the maximum and the total hours",
			Phrase: "an average over time, a maximum and total hours"},
	},
	"startedWithoutSlot": {
		{Fact: "every started issue before its review that holds no slot, its waits on other issues included",
			Phrase: "before its review that holds no slot, its waits on other issues included"},
		{Fact: "that it stands beside the other reading of work that waits for a slot",
			Phrase: "beside waitOnlyForSlot"},
	},
	"pastReview": {
		{Fact: "the issues past their review that hold a slot", Phrase: "pastReview.holding"},
		{Fact: "the issues past their review that hold none", Phrase: "pastReview.notHolding"},
	},
	"lineWait": {
		{Fact: "the wait in the admission line before a first start", Phrase: "lineWait.firstStart"},
		{Fact: "the wait in the admission line before a return", Phrase: "lineWait.return"},
		{Fact: "the median and the 90th percentile of those waits", Phrase: "a median and a 90th percentile"},
	},
	"priorityTaken": {
		{Fact: "the share of pairs in which the holder ranks below the issue that waits for a slot",
			Phrase: "the holder ranks below the waiting issue"},
		{Fact: "the same share in the recorded releases' order, for a window before priority banding",
			Phrase: "priorityTaken.rank"},
		{Fact: "the same share in the banded order, for such a window", Phrase: "priorityTaken.priorityFirst"},
	},
	"loops": {
		{Fact: "the rounds and the hours of each send-back loop", Phrase: "the rounds and the hours of each send-back loop"},
	},
	"waits": {
		{Fact: "the count and the hours of each wait on another issue, by what ended it",
			Phrase: "the count and the hours of each wait on another issue"},
	},
	"slotHours": {
		{Fact: "the slot-hours held with a worker in a turn", Phrase: "slotHours.inTurn"},
		{Fact: "the slot-hours held with none", Phrase: "slotHours.noTurn"},
		{Fact: "the issues in flight", Phrase: "inFlight"},
		{Fact: "that an issue is in flight from the start of its first phase until it is done, in a run and a record alike",
			Phrase: "in flight from the start of its first phase until it is done or leaves the workflow, counted the same way in a run and in a window's record"},
	},
	"urgent": {
		{Fact: "the number of urgent issues", Phrase: "the number of issues"},
		{Fact: "the time from the first todo to the first slot", Phrase: "from the first todo to the first slot"},
		{Fact: "the time from the first todo to done", Phrase: "and to done"},
	},
	"queue": {
		{Fact: "the wait from an entry into a merge queue to its merge", Phrase: "toMerge"},
		{Fact: "the wait from an entry into a merge queue to its removal", Phrase: "toRemoval"},
		{Fact: "the groups the queue built again", Phrase: "rebuiltGroups"},
		{Fact: "that each queue is read for each repository", Phrase: "for each repository"},
	},
	"firstDay": {
		{Fact: "each measure over the window's first day", Phrase: "over the window's first day"},
		{Fact: "the assumption it is given apart for", Phrase: "assumption 6"},
	},
	"waitingPods": {
		{Fact: "the pod-hours of the issues that wait for a slot with a pod", Phrase: "pod-hours"},
		{Fact: "the assumption it is given apart for", Phrase: "assumption 11"},
	},
}

// The simulator's page gives a reader of a run what the run's own output cannot: what each
// measure of the spec's R4 counts, and each assumption the measures rest on with the evidence
// for it in a recorded window, the direction it moves each measure in if it is wrong, and the
// reading of a window that would test it (R3, R8). A reader who weighs a result reads the page
// beside the output, which names its assumptions by number alone, so an assumption the list
// gains and the page does not leaves those numbers pointing at nothing.
//
// What it proves: the page's own two regions name every measure of MeasureGroups and every
// assumption of Assumptions, one bullet each and no bullet more, and each bullet carries the
// words of what it is about — an assumption's own four sentences, byte for byte but for the
// page's backticks and line breaks, and a measure's reading with every part the code counts it
// by. What it does not: that the page says anything true of the simulator outside those two
// regions, and that the regions are the page's own lines, which
// internal/textcheck's TestTheSimulatorPageExtractIsThePagesOwnLines holds.
func TestThePageGivesEachAssumptionAndEachMeasure(t *testing.T) {
	t.Parallel()
	t.Run("the measures", func(t *testing.T) {
		t.Parallel()
		what := "the page's region on the measures of R4"
		lines, _ := testdoc.Region(t, simulatorPageExtract, what, measuresFrom, measuresTo)
		bullets := foldedBullets(lines)
		if len(bullets) != len(MeasureGroups) {
			t.Errorf("%s has %d bullets and R4 has %d measures (MeasureGroups): the region is one bullet "+
				"for each measure and no other", what, len(bullets), len(MeasureGroups))
		}
		for _, measure := range MeasureGroups {
			bullet, ok := testdoc.BulletNaming(t, what, bullets, "**"+measure+"**")
			if !ok {
				continue
			}
			testdoc.RequireDocFacts(t, what+", the bullet of "+measure, bullet, measureFactsOf(t, measure))
		}
		for measure := range measureFacts {
			if !slices.Contains(MeasureGroups, measure) {
				t.Errorf("this test holds the page's bullet of %q, which is no measure of R4 (MeasureGroups): "+
					"a measure the code dropped is one the page no longer has to give", measure)
			}
		}
	})
	t.Run("the assumptions", func(t *testing.T) {
		t.Parallel()
		what := "the page's region on the assumptions of R3"
		lines, _ := testdoc.Region(t, simulatorPageExtract, what, assumptionsFrom, assumptionsTo)
		bullets := foldedBullets(lines)
		if len(bullets) != len(Assumptions) {
			t.Errorf("%s has %d bullets and the simulator makes %d assumptions (Assumptions): the region is "+
				"one bullet for each assumption and no other", what, len(bullets), len(Assumptions))
		}
		for _, assumption := range Assumptions {
			number := strconv.Itoa(assumption.Number)
			bullet, ok := testdoc.BulletNaming(t, what, bullets, "**"+number+".**")
			if !ok {
				continue
			}
			testdoc.RequireDocFacts(t, what+", the bullet of assumption "+number, bullet,
				assumptionFacts(assumption))
		}
	})
}

// measureFactsOf is what the page's bullet of the measure must state: the facts written out for
// it, and the word of each part the code counts that measure by, so that a reader who meets
// `loops[other_backward].rounds` in a run's output finds other_backward on the page.
func measureFactsOf(t *testing.T, measure string) []testdoc.Fact {
	t.Helper()
	facts, ok := measureFacts[measure]
	if !ok {
		t.Errorf("this test says nothing the page's bullet of the measure %s must state: a measure of R4 the "+
			"page may name and leave unexplained is one a reader of a run cannot read", measure)
		return nil
	}
	parts := map[string][]string{
		"loops":  Causes,
		"waits":  WaitEnders,
		"urgent": UrgentPriorities,
		"queue":  RemovalCauses,
	}[measure]
	for _, part := range parts {
		facts = append(facts, testdoc.Fact{
			Fact:   fmt.Sprintf("the part %s, which a run's output counts the measure by", part),
			Phrase: plain(part),
		})
	}
	return facts
}

// assumptionFacts is what the page's bullet of the assumption must state: the assumption itself,
// the evidence for it in a recorded window, the direction it moves each measure of R4 in if it
// is wrong, and the reading of a window that would test it (R3). Each is held in the words the
// simulator itself carries, so that the page and the numbers a run's output names cannot say two
// different things.
func assumptionFacts(assumption Assumption) []testdoc.Fact {
	facts := []testdoc.Fact{
		{Fact: "the assumption itself", Phrase: plain(assumption.Text)},
		{Fact: "the evidence for it in a recorded window", Phrase: plain(assumption.Evidence)},
	}
	for _, direction := range assumption.Directions {
		facts = append(facts, testdoc.Fact{
			Fact:   "the direction it moves " + direction.Measure + " in if it is wrong",
			Phrase: plain(direction.Moves),
		})
	}
	return append(facts, testdoc.Fact{
		Fact:   "the reading of a window that would test it",
		Phrase: plain(assumption.Reading),
	})
}

// foldedBullets is each bullet of a region with its markdown quoting taken off and its spacing
// made even (plain), so the page writes a measure's name, an identifier or a word of the code as
// a code span and still carries the words the simulator holds.
func foldedBullets(lines []string) []string {
	bullets := testdoc.RegionBullets(lines)
	for at, bullet := range bullets {
		bullets[at] = plain(bullet)
	}
	return bullets
}
