package sim

import (
	"math"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// A slot is held over its own span, not the span of the issue's work: a release just
// after a leave still ends it, and a slot with no recorded work still counts.
func TestTheRecordCountsSlotsAtTheirOwnBoundaries(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, workFrom, leave, taken, given string
		inFlight, inTurn, noTurn            time.Duration
	}{
		{
			name:     "a release one second after the final leave",
			workFrom: "09:00", leave: "10:00", taken: "09:00", given: "10:00:01",
			inFlight: time.Hour, inTurn: time.Hour, noTurn: time.Second,
		},
		{
			name:     "a leave before the window and a release just inside it",
			workFrom: "08:00", leave: "08:59:59", taken: "08:00", given: "09:00:00.000001",
			noTurn: time.Microsecond,
		},
		{
			name:     "a leave and its release both before the window",
			workFrom: "08:00", leave: "08:59:59", taken: "08:00", given: "08:59:59.000001",
		},
		{
			name:     "a slot taken before the first work",
			workFrom: "10:00", leave: "11:00", taken: "09:00", given: "11:00:01",
			inFlight: time.Hour, inTurn: time.Hour, noTurn: time.Hour + time.Second,
		},
		{
			name:  "a slot with no recorded flight",
			taken: "10:00", given: "10:00:01", noTurn: time.Second,
		},
		{
			name:  "an open slot with no recorded flight",
			taken: "10:00", noTurn: 2 * time.Hour,
		},
		{
			name:     "a slot taken after the final flight",
			workFrom: "09:00", leave: "10:00", taken: "11:00", given: "11:00:01",
			inFlight: time.Hour, noTurn: time.Second,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			issue := fixtureIssue(t, "ACME-1", "07:00")
			issue.Timeline.Slots = []window.SlotSpan{{Start: at(t, row.taken), End: moment(t, row.given)}}
			if row.workFrom != "" {
				issue.Timeline.Segments = segments(t, phase.Implementing, row.workFrom, row.leave)
				issue.Timeline.Turns = turns(t, "implementer", row.workFrom, row.leave)
				issue.Timeline.Leaves = []window.Leave{{At: at(t, row.leave), Status: "done"}}
			}
			w := fixtureWindow(t, 1, issue)
			w.From, w.To = at(t, "09:00"), at(t, "12:00")
			card := Score(w)
			for _, measure := range []struct {
				name string
				got  float64
				want time.Duration
			}{
				{"inFlight.hours", card.InFlight.Hours, row.inFlight},
				{"slotHours.inTurn", card.SlotHoursInTurn, row.inTurn},
				{"slotHours.noTurn", card.SlotHoursNoTurn, row.noTurn},
			} {
				if want := measure.want.Hours(); math.Abs(measure.got-want) > 1e-12 {
					t.Errorf("the record gives %s as %.12g; want %.12g", measure.name, measure.got, want)
				}
			}
		})
	}
}

// All three issues are inside their first planning segment. ACME-3 gives its slot
// back at 09:30 and ACME-1 at 10:00, both for link waits. Their last turns end at
// those releases; ACME-2 holds its slot in a turn throughout. Before 09:30 there
// is no pair; after it every holder/waiter pair is inverted, because returned work
// precedes new work even though both waiters have worse board ranks. The share
// over the three-hour window is therefore 2.5/3 = 5/6 on the record and the run.
func TestAFirstSegmentWaitReleaseUsesItsReturnedPlaceInTheScorecard(t *testing.T) {
	t.Parallel()
	first := scoredIssue(t, "ACME-3", "P2", "z", "09:00")
	second := scoredIssue(t, "ACME-1", "P2", "b", "09:00")
	holder := scoredIssue(t, "ACME-2", "P2", "a", "09:00")
	blocker := fixtureIssue(t, "ACME-4", "08:00")
	for _, row := range []struct {
		issue   *window.Issue
		release string
	}{
		{first, "09:30"}, {second, "10:00"}, {holder, "14:00"},
	} {
		issue := row.issue
		issue.Timeline.Segments = segments(t, phase.Planning, "09:00", "14:00")
		issue.Timeline.Turns = turns(t, "planner", "09:00", row.release)
		issue.Timeline.Slots = []window.SlotSpan{{Start: at(t, "09:00"), End: at(t, row.release), ForWait: issue != holder}}
		if issue != holder {
			issue.BlockedBy = []window.BlockLink{{Blocker: blocker.Key, From: at(t, row.release), To: at(t, "14:00")}}
			issue.Timeline.Waits = []window.Wait{{Kind: WaitLink, Start: at(t, row.release), End: at(t, "14:00"), On: []string{blocker.Key}}}
		}
	}
	w := fixtureWindow(t, 3, first, second, holder, blocker)
	w.From, w.To = at(t, "09:00"), at(t, "12:00")
	run := runTimeline(t, w, Options{Admission: "legion-v20.42.5", Merge: "recorded", Priority: "rank", Seed: 1})
	for _, tl := range []Timeline{recordTimeline(w), run} {
		for _, row := range []struct {
			key, release string
		}{
			{first.Key, "09:30"}, {second.Key, "10:00"},
		} {
			var stand Stand
			for _, stint := range tl.Issues[row.key].States {
				if stint.At.After(at(t, row.release)) {
					break
				}
				stand = stint.Stand
			}
			if !stand.InFlight || !stand.Waiting || stand.Holds || !stand.Place.returned || !stand.Place.due.Equal(at(t, row.release)) {
				t.Errorf("the %s places %s at its %s release as %+v; want running, slotless returned work due at the release", tl.Source, row.key, row.release, stand)
			}
		}
		card := Measure(tl)
		for _, share := range []struct {
			name string
			got  float64
		}{
			{"priorityTaken", card.PriorityTaken.Rule},
			{"priorityTaken.rank", card.PriorityTaken.Rank},
			{"priorityTaken.priorityFirst", card.PriorityTaken.PriorityFirst},
		} {
			if math.Abs(share.got-5.0/6) > 1e-12 {
				t.Errorf("the %s gives %s as %g; want 5/6", tl.Source, share.name, share.got)
			}
		}
	}
}

// A return mark belongs to the current release for a wait, not to every slot the
// issue ever gave back. A later take clears it and a non-wait release sets none.
func TestOnlyTheCurrentWaitReleaseSuppliesTheRecordsReturnedPlace(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		slots    []window.SlotSpan
		at, due  string
		returned bool
	}{
		{
			name:  "a release for a wait inside the first segment",
			slots: []window.SlotSpan{{Start: at(t, "09:00"), End: at(t, "10:00"), ForWait: true}},
			at:    "10:00", due: "10:00", returned: true,
		},
		{
			name:  "a release not for a wait",
			slots: []window.SlotSpan{{Start: at(t, "09:00"), End: at(t, "10:00")}},
			at:    "10:00",
		},
		{
			name:  "a wait release not reached yet",
			slots: []window.SlotSpan{{Start: at(t, "09:00"), End: at(t, "10:00"), ForWait: true}},
			at:    "09:30",
		},
		{
			name: "the slot was taken again",
			slots: []window.SlotSpan{
				{Start: at(t, "09:00"), End: at(t, "10:00"), ForWait: true},
				{Start: at(t, "10:30")},
			},
			at: "10:30",
		},
		{
			name: "the latest release was not for a wait",
			slots: []window.SlotSpan{
				{Start: at(t, "09:00"), End: at(t, "10:00"), ForWait: true},
				{Start: at(t, "10:30"), End: at(t, "11:00")},
			},
			at: "11:00",
		},
		{
			name: "the latest wait release supplies the moment",
			slots: []window.SlotSpan{
				{Start: at(t, "09:00"), End: at(t, "10:00"), ForWait: true},
				{Start: at(t, "10:30"), End: at(t, "11:00"), ForWait: true},
			},
			at: "11:00", due: "11:00", returned: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			issue := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Planning, "09:00", "14:00"))
			issue.Timeline.Slots = row.slots
			w := fixtureWindow(t, 1, issue)
			when := at(t, row.at)
			stand := Stand{InFlight: true, Waiting: true,
				Holds: inSpans(row.slots, when, func(s window.SlotSpan) (time.Time, time.Time) { return s.Start, s.End })}
			got := recordPlace(w, issue, treeAt(w, issue.Key, when), when, stand)
			if got.returned != row.returned || !got.due.Equal(moment(t, row.due)) {
				t.Errorf("the record gives returned=%t, due=%s; want returned=%t, due=%s", got.returned, got.due, row.returned, moment(t, row.due))
			}
		})
	}
}
