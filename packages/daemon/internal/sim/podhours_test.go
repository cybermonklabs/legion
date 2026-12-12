package sim

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// A record knows the pod of an issue only from its pod facts: the lifetimes its reader rebuilt
// from the daemon's lines. A span of the measures in which an issue waits for a slot, and before
// whose end the record observed no pod, cannot give the pod-hours of the issues that wait (R4,
// assumption 11): the scorecard gives no number for it, and its JSON names it null, apart from a
// zero the record measured. Each span is read on its own, so the window's first day is too.
//
// The window runs two days from 08:00. Its one issue plans from 08:00 to 14:00 with a slot and
// its worker in a turn, gives the slot back then and waits for one, with no turn, to the window's
// end: eighteen hours of waiting in the first day and forty-two in the window.
func TestARecordGivesTheWaitingPodHoursOnlyWhereItObservedAPod(t *testing.T) {
	t.Parallel()
	pod := func(start, end time.Time) []window.PodSpan {
		return []window.PodSpan{{Start: start, End: end, Released: true}}
	}
	for _, row := range []struct {
		name string
		pods []window.PodSpan
		// holds says the issue holds its slot to the window's end, so no issue waits for one.
		holds bool
		// want is each span's pod-hours of the issues that wait, nil where the record cannot
		// give them: the whole window's and its first day's.
		want, firstDay *float64
	}{
		{
			name: "no pod observed while an issue waits for a slot",
		},
		{
			name: "a pod observed before the wait and released when it begins",
			pods: pod(at(t, "08:00"), at(t, "14:00")),
			want: new(0.0), firstDay: new(0.0),
		},
		{
			name: "a pod observed only after the window's end",
			pods: pod(onDay(t, 7, "09:00"), onDay(t, 7, "10:00")),
		},
		{
			name: "a pod observed first on the second day, an hour of it waiting",
			pods: pod(dayTwo(t, "12:00"), dayTwo(t, "13:00")),
			want: new(1.0),
		},
		{
			name:  "no pod observed and no issue waiting for a slot",
			holds: true,
			want:  new(0.0), firstDay: new(0.0),
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			slot := window.SlotSpan{Start: at(t, "08:00"), End: at(t, "14:00")}
			if row.holds {
				slot.End = time.Time{}
			}
			issue := &window.Issue{
				Key:      "ACME-1",
				Project:  "ACME",
				Priority: []window.PriorityAt{{At: at(t, "08:00"), Priority: "P2"}},
				Rank:     []window.RankAt{{At: at(t, "08:00"), Rank: "a"}},
				Status:   []window.StatusAt{{At: at(t, "08:00"), Status: "todo"}},
				Labels:   []window.LabelsAt{{At: at(t, "08:00"), Labels: []string{"legion"}}},
				Timeline: window.IssueTimeline{
					Entries:  []window.Entry{{At: at(t, "08:00"), Tree: "ACME-1", Generation: 1}},
					Slots:    []window.SlotSpan{slot},
					Turns:    turns(t, "planner", "08:00", "14:00"),
					Segments: segments(t, phase.Planning, "08:00", "14:00"),
					Moves: []window.PhaseMove{
						{At: at(t, "14:00"), From: "planning", To: "implementing", Trigger: "planner_completed"},
					},
					Pods: row.pods,
				},
			}
			w := window.Window{
				Format: window.Format, Project: "ACME",
				From: at(t, "08:00"), To: onDay(t, 7, "08:00"), After: window.Duration(24 * time.Hour),
				Caps:         []window.CapAt{{At: at(t, "00:00"), Cap: 2}},
				TickInterval: window.Duration(2 * time.Hour),
				Issues:       map[string]*window.Issue{"ACME-1": issue},
			}
			card := Score(w)
			measured := map[string]float64{}
			for _, each := range MeasuresOf(card) {
				measured[each.Name] = each.Value
			}
			for _, span := range []struct {
				name string
				want *float64
			}{{"waitingPods.hours", row.want}, {"firstDay.waitingPods.hours", row.firstDay}} {
				got, holds := measured[span.name]
				switch {
				case span.want == nil && holds:
					t.Errorf("the record's scorecard gives %s as %g; want no number, since the record observed no pod by the span's end", span.name, got)
				case span.want != nil && !holds:
					t.Errorf("the record's scorecard gives no %s; want %g", span.name, *span.want)
				case span.want != nil && math.Abs(got-*span.want) > 1e-9:
					t.Errorf("the record's scorecard gives %s as %g; want %g", span.name, got, *span.want)
				}
			}

			// The JSON of `legion-sim score --json` names the value of each span, null where
			// the record cannot give it.
			encoded, err := json.Marshal(card)
			if err != nil {
				t.Fatalf("encode the scorecard: %v", err)
			}
			var whole struct {
				WaitingPodHours json.RawMessage `json:"waitingPodHours"`
				FirstDay        struct {
					WaitingPodHours json.RawMessage `json:"waitingPodHours"`
				} `json:"firstDay"`
			}
			if err := json.Unmarshal(encoded, &whole); err != nil {
				t.Fatalf("decode the scorecard: %v", err)
			}
			for _, span := range []struct {
				name    string
				encoded json.RawMessage
				want    *float64
			}{{"waitingPodHours", whole.WaitingPodHours, row.want}, {"firstDay.waitingPodHours", whole.FirstDay.WaitingPodHours, row.firstDay}} {
				if want := encodedNumber(t, span.want); string(span.encoded) != want {
					t.Errorf("the scorecard's JSON gives %s as %s; want %s", span.name, span.encoded, want)
				}
			}
		})
	}
}

// encodedNumber is how a scorecard's JSON writes value: null for none.
func encodedNumber(t *testing.T, value *float64) string {
	t.Helper()
	if value == nil {
		return "null"
	}
	encoded, err := json.Marshal(*value)
	if err != nil {
		t.Fatalf("encode %g: %v", *value, err)
	}
	return string(encoded)
}

// A run gives an issue in flight its pod while a worker of it is in a turn and for the idle
// period after its last turn ends, ten minutes, and takes it away at the end of that period
// whatever else happens then: the daemon releases an issue's pod that has been idle that long
// (assumption 11). A later turn brings the pod back, and a turn inside the period moves its end, so
// the end the turn before it set passes with no release. At the window's start a run reads the
// end of each issue's last turn from the record, so an issue that entered the window idle has its
// pod for what is left of that period and no more. The pod-hours of the issues that wait for a
// slot count only the waits that stand with the pod.
//
// The window is phase-goes-on-while-waiting with its moments given: ACME-1 plans with a slot,
// waits on ACME-9 through a link that gives its slot back under legion-v20.42.5 and leaves the
// planning running, and implements for an hour from the link's removal with a slot again.
func TestARunGivesAWaitingIssueItsPodForTheIdlePeriodAfterItsLastTurn(t *testing.T) {
	t.Parallel()
	day := func(clock string) time.Time { return at(t, clock) }
	next := func(clock string) time.Time { return dayTwo(t, clock) }
	span := func(from, to time.Time) [2]time.Time { return [2]time.Time{from, to} }
	for _, row := range []struct {
		name     string
		from, to time.Time
		before   time.Duration
		plan     [2]time.Time
		worked   [][2]time.Time
		wait     [2]time.Time
		want     float64
		firstDay *float64
	}{
		{
			// The planning's one turn ends at 11:00 and the implementing starts at 11:30: the
			// issue waits for its slot the half hour between, with its pod for the first ten
			// minutes of it.
			name: "the pod of a wait that outlasts the idle period",
			from: day("10:00"), to: day("14:00"),
			plan: span(day("10:00"), day("11:00")), worked: [][2]time.Time{span(day("10:00"), day("11:00"))},
			wait: span(day("10:30"), day("11:30")),
			want: 10.0 / 60,
		},
		{
			// A turn from 10:45 to 10:47 moves the end of the period from 10:50 to 10:57, so the
			// issue waits with its pod from 10:40 to 10:45 and from 10:47 to 10:57.
			name: "a turn inside the idle period moves its end",
			from: day("10:00"), to: day("14:00"),
			plan:   span(day("10:00"), day("11:00")),
			worked: [][2]time.Time{span(day("10:00"), day("10:40")), span(day("10:45"), day("10:47"))},
			wait:   span(day("10:30"), day("11:30")),
			want:   15.0 / 60,
		},
		{
			// The pod goes at 10:45, ten minutes after the first turn; the turn from 10:50 to
			// 10:55 brings it back, and it stays to 11:05.
			name: "a turn after the release brings the pod back",
			from: day("10:00"), to: day("14:00"),
			plan:   span(day("10:00"), day("11:00")),
			worked: [][2]time.Time{span(day("10:00"), day("10:35")), span(day("10:50"), day("10:55"))},
			wait:   span(day("10:30"), day("11:30")),
			want:   20.0 / 60,
		},
		{
			// The record shows the turn ending at 09:55, five minutes before the window's start,
			// and the issue waiting for its slot from then to 10:30: its pod stands for the
			// first five minutes of the window.
			name: "an issue that enters the window five minutes into its idle period",
			from: day("10:00"), to: day("14:00"), before: 2 * time.Hour,
			plan: span(day("09:00"), day("10:20")), worked: [][2]time.Time{span(day("09:00"), day("09:55"))},
			wait: span(day("09:30"), day("10:30")),
			want: 5.0 / 60,
		},
		{
			// The turn ended at 09:40, so the pod went at 09:50, before the window's start.
			name: "an issue that enters the window after its idle period",
			from: day("10:00"), to: day("14:00"), before: 2 * time.Hour,
			plan: span(day("09:00"), day("10:20")), worked: [][2]time.Time{span(day("09:00"), day("09:40"))},
			wait: span(day("09:30"), day("10:30")),
			want: 0,
		},
		{
			// A window of two days from 10:00: the turn ends at 09:55 of the second day, five
			// minutes before the first day ends, and the pod stands to 10:05.
			name: "an idle period across the end of the first day",
			from: day("10:00"), to: onDay(t, 7, "10:00"),
			plan: span(next("09:00"), next("09:55")), worked: [][2]time.Time{span(next("09:00"), next("09:55"))},
			wait: span(next("09:30"), next("10:30")),
			want: 10.0 / 60, firstDay: new(5.0 / 60),
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := linkWaitWindow(row.from, row.to, row.before, row.plan, row.worked, row.wait)
			got := runFixture(t, w, Options{Admission: "legion-v20.42.5", Merge: "recorded", Priority: "rank", Seed: 1})
			measured := map[string]float64{}
			for _, each := range MeasuresOf(got.Scorecard) {
				measured[each.Name] = each.Value
			}
			wants := map[string]float64{"waitingPods.hours": row.want}
			if row.firstDay != nil {
				wants["firstDay.waitingPods.hours"] = *row.firstDay
			}
			for name, want := range wants {
				if value, holds := measured[name]; !holds {
					t.Errorf("the run's scorecard gives no %s; want %g", name, want)
				} else if math.Abs(value-want) > 1e-9 {
					t.Errorf("the run's scorecard gives %s as %g; want %g", name, value, want)
				}
			}
		})
	}
}

// linkWaitWindow is the window of TestARunGivesAWaitingIssueItsPodForTheIdlePeriodAfterItsLastTurn
// over [from, to) with before of reach ahead of it: ACME-1 reaches the line and plans over plan,
// with its architect in a turn over each stretch of worked; its blocked_by link on ACME-9 stands
// over wait, from whose start it holds no slot; and it implements for an hour from the link's
// removal, its implementer in a turn and holding a slot, and is done then. ACME-9 is an issue
// Legion does not work, in progress throughout.
func linkWaitWindow(from, to time.Time, before time.Duration, plan [2]time.Time, worked [][2]time.Time, wait [2]time.Time) window.Window {
	implementing := [2]time.Time{wait[1], wait[1].Add(time.Hour)}
	issue := &window.Issue{
		Key:       "ACME-1",
		Project:   "ACME",
		Status:    []window.StatusAt{{At: plan[0], Status: "todo"}},
		Labels:    []window.LabelsAt{{At: plan[0], Labels: []string{"legion"}}},
		Rank:      []window.RankAt{{At: plan[0], Rank: "a0"}},
		BlockedBy: []window.BlockLink{{Blocker: "ACME-9", From: wait[0], To: wait[1]}},
		Timeline: window.IssueTimeline{
			Slots: []window.SlotSpan{{Start: plan[0], End: wait[0]}, {Start: implementing[0], End: implementing[1]}},
			Segments: []window.WorkSegment{
				{Phase: string(phase.Planning), Role: "architect", Start: plan[0], End: plan[1], EndedBy: "move"},
				{Phase: string(phase.Implementing), Role: "implementer", Start: implementing[0], End: implementing[1], EndedBy: "move"},
			},
			Waits: []window.Wait{{
				Kind: window.WaitLink, Start: wait[0], End: wait[1], EndedBy: "link_removed", On: []string{"ACME-9"},
			}},
			Pods:   []window.PodSpan{{Start: plan[0], End: implementing[1]}},
			Leaves: []window.Leave{{At: implementing[1], Status: "done"}},
		},
	}
	for _, turn := range worked {
		issue.Timeline.Turns = append(issue.Timeline.Turns, window.Turn{Role: "architect", Start: turn[0], End: turn[1], EndedBy: "ended"})
	}
	issue.Timeline.Turns = append(issue.Timeline.Turns,
		window.Turn{Role: "implementer", Start: implementing[0], End: implementing[1], EndedBy: "move"})
	blocker := &window.Issue{
		Key:     "ACME-9",
		Project: "ACME",
		Status:  []window.StatusAt{{At: plan[0].Add(-time.Hour), Status: "in_progress"}},
		Rank:    []window.RankAt{{At: plan[0].Add(-time.Hour), Rank: "z0"}},
	}
	return window.Window{
		Format:       window.Format,
		Project:      "ACME",
		From:         from,
		To:           to,
		Before:       window.Duration(before),
		Parts:        []window.Part{{From: from, To: to, Release: "fixture", Commit: "0000000", Rule: "legion-v20.42.5"}},
		Caps:         []window.CapAt{{At: from.Truncate(24 * time.Hour), Cap: 2}},
		TickInterval: window.Duration(time.Hour),
		Issues:       map[string]*window.Issue{"ACME-1": issue, "ACME-9": blocker},
	}
}
