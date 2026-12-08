package sim

import (
	"maps"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// startedWindow is a window of the fixtures' day from 08:00 whose record began before it, under
// the rule main with one slot, which its one part names.
//
//   - ACME-1 reached the line at 05:30 and implements from 06:00 to 10:00 with the slot, so it
//     stands in flight at the window's start; it leaves the workflow at done at 10:00.
//   - ACME-2 reached the line at 07:00 and waits for the slot until 10:00, implements to 11:00
//     and leaves at done then.
//   - ACME-3 reached the line at 07:30 and the daemon took it out at backlog at 09:00, with no
//     phase started.
//   - ACME-4 implemented from 04:00 to 05:00 and left the workflow at done then, before the
//     window's start.
//   - ACME-5 reached the line at 08:30 and left the workflow at done at 09:30, with no phase
//     started.
func startedWindow(t *testing.T) window.Window {
	t.Helper()
	worked := func(key, todo, from, to string) *window.Issue {
		issue := fixtureIssue(t, key, todo, work(t, phase.Implementing, from, to))
		issue.Status = append(issue.Status, window.StatusAt{At: at(t, to), Status: "done"})
		issue.Timeline.Entries = []window.Entry{{At: at(t, todo), Tree: key, Generation: 1}}
		issue.Timeline.Slots = []window.SlotSpan{{Start: at(t, from), End: at(t, to)}}
		issue.Timeline.Turns = turns(t, "implementer", from, to)
		return issue
	}
	idle := func(key, todo, left, status string) *window.Issue {
		issue := fixtureIssue(t, key, todo)
		issue.Status = append(issue.Status, window.StatusAt{At: at(t, left), Status: status})
		issue.Timeline.Entries = []window.Entry{{At: at(t, todo), Tree: key, Generation: 1}}
		issue.Timeline.Leaves = []window.Leave{{At: at(t, left), Status: status}}
		return issue
	}
	w := fixtureWindow(t, 1,
		worked("ACME-1", "05:30", "06:00", "10:00"),
		worked("ACME-2", "07:00", "10:00", "11:00"),
		idle("ACME-3", "07:30", "09:00", "backlog"),
		worked("ACME-4", "04:00", "04:00", "05:00"),
		idle("ACME-5", "08:30", "09:30", "done"),
	)
	w.Parts = []window.Part{{From: w.From, To: w.To, Release: "fixture", Commit: "0000000", Rule: "main"}}
	return w
}

// startedRun is how startedWindow's tests run it: under the rule its record was written under,
// with the record's own lengths and outcomes.
var startedRun = Options{Admission: "main", Merge: "recorded", Priority: "priority-first", Seed: 1}

// runTimeline runs w under opts as Run does and answers the run's own work as the measures read
// it, the timeline Run measures its scorecard from.
func runTimeline(t *testing.T, w window.Window, opts Options) Timeline {
	t.Helper()
	r, err := prepare(w, opts)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	r.loop()
	return r.timeline()
}

// inFlightAt is how many issues tl stands in flight at at: each course whose last stretch begun
// by then stands in flight.
func inFlightAt(tl Timeline, at time.Time) int {
	count := 0
	for _, course := range tl.Issues {
		stood := false
		for _, stint := range course.States {
			if stint.At.After(at) {
				break
			}
			stood = stint.InFlight
		}
		if stood {
			count++
		}
	}
	return count
}

// The run's timeline and the record's count an issue in flight by one definition, started and
// not done (R3's slowdown compares the two counts, and R4 compares a run with its record): a
// window run under the rule its record was written under, with the record's own lengths, stands
// the same issues in flight as its record at each moment from its start. ACME-2's wait in the
// line before 10:00, ACME-3's entry and ACME-5's, which started no phase, are in flight in
// neither, and ACME-1, which started before the window, is in flight in both from its start.
// The two scorecards give the same issues done, with ACME-5 apart as an issue done with no work.
func TestTheRunAndItsRecordStandTheSameIssuesInFlight(t *testing.T) {
	t.Parallel()
	w := startedWindow(t)
	run, record := runTimeline(t, w, startedRun), recordTimeline(w)
	moments := []time.Time{w.From}
	for _, tl := range []Timeline{run, record} {
		for _, course := range tl.Issues {
			for _, stint := range course.States {
				if !stint.At.Before(w.From) && stint.At.Before(w.To) {
					moments = append(moments, stint.At)
				}
			}
		}
	}
	slices.SortFunc(moments, time.Time.Compare)
	for _, moment := range slices.Compact(moments) {
		if got, want := inFlightAt(run, moment), inFlightAt(record, moment); got != want {
			t.Errorf("at %s the run stands %d issues in flight and its record %d", clock(moment), got, want)
		}
	}
	if got := inFlightAt(record, at(t, "09:00")); got != 1 {
		t.Errorf("at 09:00 the record stands %d issues in flight; want 1, ACME-1", got)
	}
	runCard, recordCard := Measure(run), Measure(record)
	for _, row := range []struct {
		name      string
		run, want int
	}{
		{"done", runCard.Done, 3},
		{"doneWithoutWork", runCard.DoneWithoutWork, 1},
		{"done of the record", recordCard.Done, 3},
		{"doneWithoutWork of the record", recordCard.DoneWithoutWork, 1},
	} {
		if row.run != row.want {
			t.Errorf("%s is %d; want %d", row.name, row.run, row.want)
		}
	}
}

// Each reopened stretch ends at its own workflow exit, whether the daemon or only Dispatch
// recorded that exit. Both timelines stand ACME-1 in flight from 10:00 to 11:00 and from 13:00
// to 14:00, with no flight between those stretches or after the second close.
func TestAReopenedIssuesRecordAndRunEndEachFlightAtItsOwnExit(t *testing.T) {
	t.Parallel()
	for _, leave := range []string{"11:00", "14:00"} {
		t.Run("daemon leave at "+leave, func(t *testing.T) {
			t.Parallel()
			iss := fixtureIssue(t, "ACME-1", "10:00",
				work(t, phase.Implementing, "10:00", "11:00"),
				work(t, phase.Implementing, "13:00", "14:00"))
			iss.Status = append(iss.Status,
				window.StatusAt{At: at(t, "11:00"), Status: "done"},
				window.StatusAt{At: at(t, "13:00"), Status: "todo"},
				window.StatusAt{At: at(t, "14:00"), Status: "done"})
			iss.Timeline.Entries = []window.Entry{
				{At: at(t, "10:00"), Tree: iss.Key, Generation: 1},
				{At: at(t, "13:00"), Tree: iss.Key, Generation: 2, Reopen: true},
			}
			iss.Timeline.Leaves = []window.Leave{{At: at(t, leave), Status: "done"}}
			w := fixtureWindow(t, 1, iss)
			for name, timeline := range map[string]Timeline{
				"run": runTimeline(t, w, startedRun), "record": recordTimeline(w),
			} {
				for _, row := range []struct {
					clock string
					want  int
				}{
					{"09:00", 0}, {"10:00", 1}, {"10:30", 1}, {"11:00", 0},
					{"12:00", 0}, {"13:00", 1}, {"13:30", 1}, {"14:00", 0}, {"15:00", 0},
				} {
					if got := inFlightAt(timeline, at(t, row.clock)); got != row.want {
						t.Errorf("at %s the %s stands %d issues in flight; want %d", row.clock, name, got, row.want)
					}
				}
			}
		})
	}
}

// A run starts at the window's start, with each issue in the state the record shows it in
// there (assumption 6): ACME-1, which started before the window, enters running its
// implementing with its slot and finishes at 10:00, its recorded time, under the rule and the
// lengths of its record; ACME-4, whose work ended before the window, runs nothing; and no fact
// of the run falls before the window's start.
func TestARunStartsAtTheWindowsStartWithEachIssueInItsRecordedState(t *testing.T) {
	t.Parallel()
	w := startedWindow(t)
	got := runFixture(t, w, startedRun)
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "", []string{"08:00-10:00"}, "10:00"),
		"ACME-2": ran(t, "10:00", []string{"10:00-11:00"}, "11:00"),
		"ACME-3": ran(t, "", nil, ""),
		"ACME-4": ran(t, "", nil, ""),
		"ACME-5": ran(t, "", nil, ""),
	})
	tl := runTimeline(t, w, startedRun)
	for _, key := range slices.Sorted(maps.Keys(tl.Issues)) {
		course := tl.Issues[key]
		var moments []time.Time
		for _, stint := range course.States {
			moments = append(moments, stint.At)
		}
		for _, wait := range course.LineWaits {
			moments = append(moments, wait.At)
		}
		moments = append(moments, course.Slots...)
		for _, moment := range moments {
			if moment.Before(w.From) {
				t.Errorf("the run's course of %s holds a fact at %s, before the window's start at %s",
					key, clock(moment), clock(w.From))
			}
		}
	}
	if course := tl.Issues["ACME-4"]; len(course.States) > 0 || len(course.LineWaits) > 0 {
		t.Errorf("the run's course of ACME-4, whose work ended before the window, holds %d stretches and %d "+
			"waits in the line; want none", len(course.States), len(course.LineWaits))
	}
}

// An issue that waits in the line at the window's start enters there at its recorded place: in
// a line ordered by arrival, ACME-3, which reached the line at 06:00, stands before ACME-2, which
// reached it at 07:00, so ACME-3 takes the slot ACME-1 gives back at 10:00 and ACME-2 the one
// ACME-3 gives back at 11:00. Two issues entered at the window's start itself would tie and fall
// to their keys.
func TestAnIssueWaitingInTheLineAtTheWindowsStartEntersAtItsRecordedPlace(t *testing.T) {
	t.Parallel()
	holder := fixtureIssue(t, "ACME-1", "05:30", work(t, phase.Implementing, "06:00", "10:00"))
	holder.Timeline.Slots = []window.SlotSpan{{Start: at(t, "06:00"), End: at(t, "10:00")}}
	later := fixtureIssue(t, "ACME-2", "07:00", work(t, phase.Implementing, "11:00", "12:00"))
	earlier := fixtureIssue(t, "ACME-3", "06:00", work(t, phase.Implementing, "10:00", "11:00"))
	got := runFixture(t, fixtureWindow(t, 1, holder, later, earlier), Options{
		Admission: "test-cap+cap=1", Merge: "recorded", Priority: "test-arrival", Seed: 1,
	})
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "", []string{"08:00-10:00"}, "10:00"),
		"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
		"ACME-3": ran(t, "10:00", []string{"10:00-11:00"}, "11:00"),
	})
}

// A run that takes its outcomes from the models keeps the piece the window's start falls in,
// with what the record ran of it before the start, where the record sends that piece back after
// the start: the send-back and its rework are outcomes of the window (forwardWork), and the piece
// running at the start is the forward visit of its phase (assumption 6). ACME-1 reviews from
// 07:00 to 09:00 with the slot, the review asks for changes, it implements again to 10:00 and is
// reviewed again to 11:00, where it leaves at done; in the second row it implemented from 06:00
// to 07:00 before the review. The models give every segment two hours and send none back, so the
// review the run enters at 08:00 has run an hour and runs one more: ACME-1 is done at 09:00.
func TestASendBackAfterTheWindowsStartKeepsThePieceRunningThere(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		before []window.WorkSegment
	}{
		{name: "the review is the first piece"},
		{name: "an implementing piece comes before the review", before: []window.WorkSegment{
			work(t, phase.Implementing, "06:00", "07:00"),
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			segments := append(slices.Clone(row.before),
				work(t, phase.Reviewing, "07:00", "09:00"),
				work(t, phase.Implementing, "09:00", "10:00"),
				work(t, phase.Reviewing, "10:00", "11:00"))
			iss := fixtureIssue(t, "ACME-1", "06:00", segments...)
			iss.Timeline.Slots = []window.SlotSpan{{Start: segments[0].Start, End: at(t, "11:00")}}
			iss.Timeline.Moves = []window.PhaseMove{{
				At: at(t, "09:00"), From: string(phase.Reviewing), To: string(phase.Implementing),
				Trigger: "review_rejected", Cause: "review_changes",
			}}
			got := runFixture(t, fixtureWindow(t, 1, iss), Options{
				Admission: "test-cap+cap=1", Merge: "recorded", Priority: "test-arrival",
				Seed: 1, Lengths: twoHourWork{},
			})
			requireIssues(t, got, map[string]IssueResult{"ACME-1": ran(t, "", []string{"08:00-09:00"}, "09:00")})
		})
	}
}

// twoHourWork is models that give every work segment two hours, and every other length and
// outcome as drawnLengths gives it.
type twoHourWork struct{ drawnLengths }

func (twoHourWork) Segment(phase.Phase, *rand.Rand) Work { return Work{Length: 2 * time.Hour} }
