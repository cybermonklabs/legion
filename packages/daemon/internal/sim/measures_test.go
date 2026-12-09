package sim

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// dayTwo is a moment of the day after the fixtures' own, "10:00" or "10:15:30", as at is one of
// that day: the windows of these tests run over three days, so that a scorecard of more than a
// day gives its first day apart.
func dayTwo(t *testing.T, clock string) time.Time { return onDay(t, 6, clock) }

// onDay is the clock of the day of March the fixtures stand on.
func onDay(t *testing.T, of int, clock string) time.Time {
	t.Helper()
	if strings.Count(clock, ":") == 1 {
		clock += ":00"
	}
	moment, err := time.Parse(time.RFC3339, fmt.Sprintf("2001-03-%02dT%sZ", of, clock))
	if err != nil {
		t.Fatalf("the fixtures' days have no moment %q: %v", clock, err)
	}
	return moment
}

// scoredWindow is the window the measures are read from: four issues of one project over twelve
// hours of the fixtures' day, with a slot, a turn, a wait, a send-back loop, a pod and a merge
// queue each measure of the spec's R4 is read from, worked out by hand in
// TestTheRecordsScorecardNeedsNoSimulation.
//
//   - ACME-1, P0: todo at 09:00, started at 10:00, planning to 11:00, implementing 11:30 to
//     12:30, done at 13:00, holding a slot and a pod throughout.
//   - ACME-2, P1: todo at 09:00, waiting on ACME-1 until it is done, started at 13:00, planning
//     to 14:00, implementing 15:00 to 16:00, then testing with no slot to the window's end, its
//     pod released at 17:00.
//   - ACME-3, P1: todo at 10:00 and started at once, implementing to 11:00, reviewing 12:00 to
//     13:00, sent back for changes at 13:00, implementing 14:00 to 15:00, reviewing 16:00 to
//     17:00; its pull request enters the queue at 17:00 and merges at 17:30, and the queue built
//     its group twice.
//   - ACME-4, P2: todo at 11:00 and work the record never shows.
func scoredWindow(t *testing.T) window.Window {
	t.Helper()
	w := window.Window{
		Format:       window.Format,
		Project:      "ACME",
		From:         at(t, "08:00"),
		To:           at(t, "20:00"),
		Caps:         []window.CapAt{{At: at(t, "00:00"), Cap: 2}},
		TickInterval: window.Duration(2 * time.Hour),
		Issues:       map[string]*window.Issue{},
		Repositories: map[string]*window.Repository{
			"acme/repo-1": {
				BaseBranch: "main",
				QueueSettings: []window.QueueSettings{{
					From:   at(t, "08:00"),
					Source: "history",
					Params: &window.QueueParams{MergeMethod: "squash", MaxEntriesToBuild: 5, MaxEntriesToMerge: 5},
				}},
				MergeGroups: []window.MergeGroup{
					{PullRequest: 10, Start: at(t, "17:00"), End: at(t, "17:10"), Conclusion: "failure"},
					{PullRequest: 10, Start: at(t, "17:10"), End: at(t, "17:25"), Conclusion: "success"},
				},
				PullRequests: []window.PullRequest{
					{
						Number: 10, Issue: "ACME-3",
						QueueStays: []window.QueueStay{{
							Entered: at(t, "17:00"), Exited: at(t, "17:30"), Merged: true,
							ExitCause: "merged", ExitCauseSource: "github",
						}},
					},
					{
						Number: 11, OtherProject: true,
						QueueStays: []window.QueueStay{{
							Entered: at(t, "18:00"), Exited: at(t, "18:20"),
							ExitCause: "conflict", ExitCauseSource: "classifier",
						}},
					},
				},
			},
		},
	}
	one := scoredIssue(t, "ACME-1", "P0", "a", "09:00")
	one.Timeline = window.IssueTimeline{
		Entries:  []window.Entry{{At: at(t, "10:00"), Tree: "ACME-1", Generation: 1}},
		Slots:    []window.SlotSpan{{Start: at(t, "10:00"), End: at(t, "13:00")}},
		Turns:    turns(t, "planner", "10:00", "11:00", "implementer", "11:30", "12:30"),
		Segments: segments(t, phase.Planning, "10:00", "11:00", phase.Implementing, "11:30", "12:30"),
		Moves: []window.PhaseMove{
			{At: at(t, "11:00"), From: "planning", To: "implementing", Trigger: "planner_completed"},
			{At: at(t, "13:00"), From: "implementing", To: "done", Trigger: "pull_request_merged"},
		},
		Pods:   []window.PodSpan{{Start: at(t, "10:00"), End: at(t, "13:00")}},
		Leaves: []window.Leave{{At: at(t, "13:00"), Status: "done"}},
	}

	two := scoredIssue(t, "ACME-2", "P1", "b", "09:00")
	two.BlockedBy = []window.BlockLink{{Blocker: "ACME-1", From: at(t, "09:00"), To: at(t, "13:00")}}
	two.Timeline = window.IssueTimeline{
		Entries: []window.Entry{{At: at(t, "13:00"), Tree: "ACME-2", Generation: 1}},
		Slots:   []window.SlotSpan{{Start: at(t, "13:00"), End: at(t, "16:00")}},
		Turns:   turns(t, "planner", "13:00", "14:00", "implementer", "15:00", "16:00"),
		Waits: []window.Wait{{
			Kind: "link", Start: at(t, "09:00"), End: at(t, "13:00"),
			EndedBy: "blocker_done", On: []string{"ACME-1"},
		}},
		Segments: segments(t, phase.Planning, "13:00", "14:00", phase.Implementing, "15:00", "16:00"),
		Moves: []window.PhaseMove{
			{At: at(t, "14:00"), From: "planning", To: "implementing", Trigger: "planner_completed"},
			{At: at(t, "16:00"), From: "implementing", To: "testing", Trigger: "implementation_ready"},
		},
		Pods: []window.PodSpan{{Start: at(t, "13:00"), End: at(t, "17:00"), Released: true}},
	}

	three := scoredIssue(t, "ACME-3", "P1", "c", "10:00")
	three.Repo = "acme/repo-1"
	three.Timeline = window.IssueTimeline{
		Entries: []window.Entry{{At: at(t, "10:00"), Tree: "ACME-3", Generation: 1}},
		Slots:   []window.SlotSpan{{Start: at(t, "10:00"), End: at(t, "17:00")}},
		Turns: turns(t, "implementer", "10:00", "11:00", "reviewer", "12:00", "13:00",
			"implementer", "14:00", "15:00", "reviewer", "16:00", "17:00"),
		Segments: segments(t, phase.Implementing, "10:00", "11:00", phase.Reviewing, "12:00", "13:00",
			phase.Implementing, "14:00", "15:00", phase.Reviewing, "16:00", "17:00"),
		Moves: []window.PhaseMove{
			{At: at(t, "11:00"), From: "implementing", To: "reviewing", Trigger: "implementation_ready"},
			{At: at(t, "13:00"), From: "reviewing", To: "implementing", Trigger: "review_rejected", Cause: "review_changes"},
			{At: at(t, "15:00"), From: "implementing", To: "reviewing", Trigger: "implementation_ready"},
		},
		Pods: []window.PodSpan{{Start: at(t, "10:00"), End: at(t, "17:00"), Released: true}},
	}

	for _, issue := range []*window.Issue{one, two, three, scoredIssue(t, "ACME-4", "P2", "d", "11:00")} {
		w.Issues[issue.Key] = issue
	}
	return w
}

// scoredIssue is an issue of scoredWindow with no work of its own: its priority, its board rank
// and the moment it reached the line with the project's label.
func scoredIssue(t *testing.T, key, priority, rank, todo string) *window.Issue {
	t.Helper()
	return &window.Issue{
		Key:      key,
		Project:  "ACME",
		Priority: []window.PriorityAt{{At: at(t, "08:00"), Priority: priority}},
		Rank:     []window.RankAt{{At: at(t, "08:00"), Rank: rank}},
		Status:   []window.StatusAt{{At: at(t, todo), Status: "todo"}},
		Labels:   []window.LabelsAt{{At: at(t, todo), Labels: []string{"legion"}}},
	}
}

// turns is the recorded turns of an issue, each a role and the clock it ran between.
func turns(t *testing.T, each ...string) []window.Turn {
	t.Helper()
	var out []window.Turn
	for i := 0; i+2 < len(each)+1; i += 3 {
		out = append(out, window.Turn{
			Role: each[i], Generation: 1, Start: at(t, each[i+1]), End: at(t, each[i+2]), EndedBy: "ended",
		})
	}
	return out
}

// segments is the recorded work segments of an issue, each a phase and the clock it ran between.
func segments(t *testing.T, each ...any) []window.WorkSegment {
	t.Helper()
	var out []window.WorkSegment
	for i := 0; i+2 < len(each)+1; i += 3 {
		out = append(out, window.WorkSegment{
			Phase: string(each[i].(phase.Phase)), Start: at(t, each[i+1].(string)),
			End: at(t, each[i+2].(string)), EndedBy: "move",
		})
	}
	return out
}

// Each measure of the spec's R4, by the list of the plan, is in a run's output with its mean,
// its 95% interval and its standard error over the run's seeds, and in the scorecard a window's
// record gives with no simulation. The rows are that list; each names the measures its item of
// the list holds, which both readings must give.
func TestEveryMeasureOfR4IsInTheOutput(t *testing.T) {
	t.Parallel()
	w := scoredWindow(t)
	// This presence test supplies an independent ongoing-work witness through
	// the window's end. The original scoredWindow retains an ended review with
	// no following phase entry; its capacity-only tail is unknown.
	w.Issues["ACME-3"].Timeline.Segments[3].End = w.To
	w.Issues["ACME-3"].Timeline.Segments[3].EndedBy = "open"
	report, err := RunSeeds(w, Options{Admission: "main+cap=2", Merge: "recorded", Priority: "rank",
		Seeds: []uint64{1, 2, 3}})
	if err != nil {
		t.Fatalf("RunSeeds: %v", err)
	}
	card := Score(w)

	run := map[string]Summary{}
	for _, summary := range report.Measures {
		run[summary.Measure] = summary
	}
	record := map[string]bool{}
	for _, measured := range MeasuresOf(card) {
		record[measured.Name] = true
	}
	for _, row := range []struct {
		measure string
		holds   []string
	}{
		{"done", []string{"done", "doneWithoutWork", "workLeft", "neverStarted"}},
		{"waitOnlyForSlot", []string{"waitOnlyForSlot.average", "waitOnlyForSlot.max", "waitOnlyForSlot.hours"}},
		{"startedWithoutSlot", []string{"startedWithoutSlot.average", "startedWithoutSlot.max", "startedWithoutSlot.hours"}},
		{"pastReview", []string{"pastReview.holding.average", "pastReview.holding.max", "pastReview.holding.hours",
			"pastReview.notHolding.average", "pastReview.notHolding.max", "pastReview.notHolding.hours"}},
		{"lineWait", []string{"lineWait.firstStart.medianMinutes", "lineWait.firstStart.p90Minutes",
			"lineWait.return.medianMinutes", "lineWait.return.p90Minutes"}},
		{"priorityTaken", []string{"priorityTaken", "priorityTaken.rank", "priorityTaken.priorityFirst"}},
		{"loops", []string{"loops[review_changes].rounds", "loops[review_changes].hours", "loops[send_back].rounds",
			"loops[conflict].rounds", "loops[test_failed].rounds", "loops[queue_drop].rounds"}},
		{"waits", []string{"waits[blocker_done].count", "waits[blocker_done].hours", "waits[link_removed].count",
			"waits[children_closed].count", "waits[gate_closed].count", "waits[window_end].count"}},
		{"slotHours", []string{"slotHours.inTurn", "slotHours.noTurn", "inFlight.average", "inFlight.max", "inFlight.hours"}},
		{"urgent", []string{"urgent.P0.issues", "urgent.P0.firstSlot.medianMinutes", "urgent.P0.firstSlot.p90Minutes",
			"urgent.P0.done.medianMinutes", "urgent.P0.done.p90Minutes", "urgent.P1.issues"}},
		{"queue", []string{"queue[acme/repo-1].toMerge.medianMinutes", "queue[acme/repo-1].toMerge.p90Minutes",
			"queue[acme/repo-1].toRemoval.medianMinutes", "queue[acme/repo-1].rebuiltGroups",
			"queue[acme/repo-1].removals[conflict]"}},
		{"waitingPods", []string{"waitingPods.hours"}},
	} {
		t.Run(row.measure, func(t *testing.T) {
			if !slices.Contains(MeasureGroups, row.measure) {
				t.Errorf("MeasureGroups does not name the measure %s of R4", row.measure)
			}
			for _, name := range row.holds {
				if _, ok := run[name]; !ok {
					t.Errorf("a run's output holds no measure %s", name)
				}
				if !record[name] {
					t.Errorf("a record's scorecard holds no measure %s", name)
				}
				if got := GroupOf(name); got != row.measure {
					t.Errorf("the measure %s stands in the group %s; want %s", name, got, row.measure)
				}
			}
		})
	}
	// The first day of a window of twelve hours stands apart in no scorecard, and every measure
	// above is read over the whole window.
	if card.FirstDay != nil {
		t.Errorf("a window of twelve hours gives its first day apart")
	}
}

// A run's output over seeds gives each measure's mean, the 2.5th to the 97.5th percentile of the
// seeds' values and the standard error of the mean. The rule the run takes starts one issue at a
// time and the test rule draws which, so the seeds differ in what they measure.
func TestARunOverSeedsGivesEachMeasuresMeanIntervalAndStandardError(t *testing.T) {
	t.Parallel()
	w := scoredWindow(t)
	report, err := RunSeeds(w, Options{Admission: "test-draw+cap=1", Merge: "recorded", Priority: "rank",
		Seeds: []uint64{1, 2, 3, 4, 5}})
	if err != nil {
		t.Fatalf("RunSeeds: %v", err)
	}
	if len(report.Scorecards) != 5 {
		t.Fatalf("the run over five seeds holds %d scorecards; want 5", len(report.Scorecards))
	}
	values := map[string][]float64{}
	for _, card := range report.Scorecards {
		for _, measured := range MeasuresOf(card) {
			values[measured.Name] = append(values[measured.Name], measured.Value)
		}
	}
	for _, summary := range report.Measures {
		seeds := values[summary.Measure]
		if len(seeds) != 5 {
			t.Fatalf("the measure %s stands in %d of the five seeds' scorecards", summary.Measure, len(seeds))
		}
		sum := 0.0
		for _, value := range seeds {
			sum += value
		}
		if mean := sum / 5; math.Abs(summary.Mean-mean) > 1e-9 {
			t.Errorf("the mean of %s is %g; want %g", summary.Measure, summary.Mean, mean)
		}
		sorted := slices.Sorted(slices.Values(seeds))
		if summary.Low != sorted[0] || summary.High != sorted[4] {
			t.Errorf("the 95%% interval of %s is %g to %g; want %g to %g",
				summary.Measure, summary.Low, summary.High, sorted[0], sorted[4])
		}
		if summary.StandardError < 0 {
			t.Errorf("the standard error of %s is %g", summary.Measure, summary.StandardError)
		}
		if sorted[0] != sorted[4] && summary.StandardError == 0 {
			t.Errorf("the measure %s takes two values over the seeds and its standard error is 0", summary.Measure)
		}
	}
}

// A window's scorecard is read from its record alone, with no run: Score takes no rule, no seed
// and no scenario, and gives the measures the record's own slots, turns, waits, moves, pods and
// merge queue show. The values are worked out by hand from scoredWindow.
func TestTheRecordsScorecardNeedsNoSimulation(t *testing.T) {
	t.Parallel()
	card := Score(scoredWindow(t))
	if card.Source != "record" {
		t.Errorf("the scorecard's source is %q; want \"record\"", card.Source)
	}
	if !card.lacks("waitOnlyForSlot") || len(card.Incomplete) != 1 ||
		!card.Incomplete[0].From.Equal(at(t, "17:00")) || !card.Incomplete[0].To.Equal(at(t, "20:00")) ||
		card.Incomplete[0].Input.Subject != "ACME-3" ||
		!slices.Equal(card.Incomplete[0].Measures, []string{"waitOnlyForSlot"}) {
		t.Errorf("ended review without the next visit's evidence must withhold only capacity waiting: %+v", card.Incomplete)
	}
	for _, measured := range MeasuresOf(card) {
		if strings.HasPrefix(measured.Name, "waitOnlyForSlot.") {
			t.Errorf("unestablished reviewing tail emitted %s=%g", measured.Name, measured.Value)
		}
	}
	measured := map[string]float64{}
	for _, each := range MeasuresOf(card) {
		measured[each.Name] = each.Value
	}
	for _, row := range []struct {
		name string
		want float64
	}{
		{"done", 1},
		{"workLeft", 2},
		{"neverStarted", 1},
		{"inFlight.hours", 20},
		{"inFlight.max", 2},
		{"slotHours.inTurn", 8},
		{"slotHours.noTurn", 5},
		{"startedWithoutSlot.hours", 7},
		{"pastReview.holding.hours", 0},
		{"pastReview.notHolding.hours", 0},
		{"loops[review_changes].rounds", 1},
		{"loops[review_changes].hours", 2},
		{"loops[send_back].rounds", 0},
		{"waits[blocker_done].count", 1},
		{"waits[blocker_done].hours", 4},
		{"waits[window_end].count", 0},
		{"lineWait.firstStart.medianMinutes", 60},
		{"lineWait.firstStart.p90Minutes", 240},
		{"lineWait.return.medianMinutes", 60},
		{"urgent.P0.issues", 1},
		{"urgent.P0.firstSlot.medianMinutes", 60},
		{"urgent.P0.done.medianMinutes", 240},
		{"urgent.P1.issues", 2},
		{"urgent.P1.firstSlot.medianMinutes", 120},
		{"urgent.P1.done.medianMinutes", 630},
		{"queue[acme/repo-1].toMerge.medianMinutes", 30},
		{"queue[acme/repo-1].toRemoval.medianMinutes", 20},
		{"queue[acme/repo-1].rebuiltGroups", 1},
		{"queue[acme/repo-1].removals[conflict]", 1},
		{"waitingPods.hours", 1},
	} {
		if got, ok := measured[row.name]; !ok {
			t.Errorf("the record's scorecard holds no measure %s", row.name)
		} else if math.Abs(got-row.want) > 1e-9 {
			t.Errorf("the record's scorecard gives %s as %g; want %g", row.name, got, row.want)
		}
	}
}

// Reading (a) counts work past its review apart. ACME-1 stands in each past-review phase
// without a slot or a turn throughout 08:00 to 10:00, above the holder ACME-2 in every order.
// The record gives it a pod throughout; the run keeps its pod until 08:05, ten minutes after
// its last turn. Both timelines count its two hours in PastReviewNotHolding, not WaitOnlyForSlot.
func TestReadingACountsPastReviewWorkApart(t *testing.T) {
	t.Parallel()
	for _, in := range []phase.Phase{phase.Accepting, phase.Retro, phase.Merging} {
		t.Run(string(in), func(t *testing.T) {
			t.Parallel()
			reviewed := scoredIssue(t, "ACME-1", "P2", "a", "06:00")
			reviewed.Timeline = window.IssueTimeline{
				Segments: segments(t, in, "07:00", "11:00"),
				Turns:    turns(t, "worker", "07:50", "07:55"),
				Pods:     []window.PodSpan{{Start: at(t, "07:50"), End: at(t, "11:00"), Released: true}},
				Leaves:   []window.Leave{{At: at(t, "11:00"), Status: "done"}},
			}
			holder := scoredIssue(t, "ACME-2", "P2", "b", "06:00")
			holder.Timeline = window.IssueTimeline{
				Segments: segments(t, phase.Implementing, "07:00", "11:00"),
				Slots:    []window.SlotSpan{{Start: at(t, "07:00"), End: at(t, "11:00")}},
				Leaves:   []window.Leave{{At: at(t, "11:00"), Status: "done"}},
			}
			w := fixtureWindow(t, 1, reviewed, holder)
			w.To = at(t, "10:00")
			run := runTimeline(t, w, Options{
				Admission: "legion-v22.14.1", Merge: "recorded", Priority: "rank", Seed: 1,
			})
			for _, tl := range []Timeline{recordTimeline(w), run} {
				var stand Stand
				for _, stint := range tl.Issues[reviewed.Key].States {
					if stint.At.After(tl.From) {
						break
					}
					stand = stint.Stand
				}
				if !stand.InFlight || !stand.Waiting || !stand.PastReview || stand.Holds || !stand.Pod {
					t.Fatalf("the %s has no pod-bearing slotless past-review stand at its start: %+v", tl.Source, stand)
				}
				card := Measure(tl)
				if card.WaitOnlyForSlot != (Occupancy{}) || card.StartedWithoutSlot != (Occupancy{}) {
					t.Errorf("the %s counts past-review work in the slot-wait readings: %+v, %+v",
						tl.Source, card.WaitOnlyForSlot, card.StartedWithoutSlot)
				}
				if got := card.PastReviewNotHolding; got.Max != 1 || math.Abs(got.Average-1) > 1e-9 || math.Abs(got.Hours-2) > 1e-9 {
					t.Errorf("the %s gives past review without a slot %+v; want average 1, max 1 and hours 2", tl.Source, got)
				}
			}
		})
	}
}

// An issue that reopens is out of the workflow between its leave and its reopen, and in flight
// again from the reopen: the record's scorecard holds both of its stretches, and it is done
// when it finishes the second, as a run of the same work is (run.leaveIfOver). The issue here
// works an hour, leaves at 11:00, reopens at 12:00 and works half an hour more.
func TestTheRecordOfAReopenedIssueHoldsBothOfItsStretches(t *testing.T) {
	t.Parallel()
	issue := scoredIssue(t, "ACME-1", "P1", "a", "09:00")
	issue.Timeline = window.IssueTimeline{
		Entries: []window.Entry{
			{At: at(t, "10:00"), Tree: "ACME-1", Generation: 1},
			{At: at(t, "12:00"), Tree: "ACME-1", Generation: 2, Reopen: true},
		},
		Slots: []window.SlotSpan{
			{Start: at(t, "10:00"), End: at(t, "11:00")},
			{Start: at(t, "12:00"), End: at(t, "12:30")},
		},
		Turns:    turns(t, "implementer", "10:00", "11:00", "implementer", "12:00", "12:30"),
		Segments: segments(t, phase.Implementing, "10:00", "11:00", phase.Implementing, "12:00", "12:30"),
		Leaves: []window.Leave{
			{At: at(t, "11:00"), Status: "done"},
			{At: at(t, "12:30"), Status: "done"},
		},
	}
	w := window.Window{
		Format: window.Format, Project: "ACME",
		From: at(t, "08:00"), To: at(t, "20:00"),
		Caps:         []window.CapAt{{At: at(t, "00:00"), Cap: 2}},
		TickInterval: window.Duration(2 * time.Hour),
		Issues:       map[string]*window.Issue{"ACME-1": issue},
	}
	measured := map[string]float64{}
	for _, each := range MeasuresOf(Score(w)) {
		measured[each.Name] = each.Value
	}
	for _, row := range []struct {
		name string
		want float64
	}{
		// The two stretches run an hour and half an hour, and the hour between them counts
		// in neither.
		{"inFlight.hours", 1.5},
		{"inFlight.max", 1},
		{"slotHours.inTurn", 1.5},
		// The issue is done at 12:30, three and a half hours after it reached the line at
		// 09:00, and it is no work left at the window's end.
		{"done", 1},
		{"workLeft", 0},
		{"urgent.P1.issues", 1},
		{"urgent.P1.done.medianMinutes", 210},
		// Its work comes back to the line at the reopen and takes a slot there, so it waits
		// no time in the line for it: the hour it stood outside the workflow is no wait.
		{"lineWait.firstStart.medianMinutes", 60},
		{"lineWait.return.medianMinutes", 0},
	} {
		if got, ok := measured[row.name]; !ok {
			t.Errorf("the record's scorecard holds no measure %s", row.name)
		} else if math.Abs(got-row.want) > 1e-9 {
			t.Errorf("the record's scorecard gives %s as %g; want %g", row.name, got, row.want)
		}
	}
}

// Main gives the slot back for the link without stopping the implementing or its turn.
// Taking it again ends an hour in the line, not a new worker start.
func TestARecordedSlotReturnDuringContinuousWorkMatchesTheRun(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"returning", "waiting_on_issue", ""} {
		t.Run("slot kind "+kind, func(t *testing.T) {
			t.Parallel()
			issue := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Implementing, "10:00", "12:00"))
			issue.Timeline.Slots = []window.SlotSpan{
				{Start: at(t, "10:00"), End: at(t, "10:30"), ForWait: true},
				{Start: at(t, "11:30"), End: at(t, "12:00"), Kind: kind},
			}
			issue.Timeline.Turns = turns(t, "implementer", "10:00", "12:00")
			issue.BlockedBy = []window.BlockLink{{Blocker: "ACME-9", From: at(t, "10:30"), To: at(t, "11:30")}}
			issue.Timeline.Waits = []window.Wait{{
				Kind: WaitLink, Start: at(t, "10:30"), End: at(t, "11:30"),
				EndedBy: EndedByLinkRemoved, On: []string{"ACME-9"},
			}}
			w := recordedBy(fixtureWindow(t, 1, issue, fixtureIssue(t, "ACME-9", "09:00")), "main")
			want := []LineWaited{
				{At: at(t, "10:00"), First: true},
				{At: at(t, "11:30"), Waited: time.Hour},
			}
			for _, tl := range []Timeline{recordTimeline(w), runTimeline(t, w, startedRun)} {
				if got := tl.Issues[issue.Key].LineWaits; !slices.Equal(got, want) {
					t.Errorf("the %s gives line samples %+v; want %+v", tl.Source, got, want)
				}
				if got := Measure(tl).LineWait.Return; got.MedianMinutes != 60 || got.P90Minutes != 60 {
					t.Errorf("the %s gives return waits %+v; want median and p90 of 60 minutes", tl.Source, got)
				}
			}
		})
	}
}

// The 11:30 slot is also the testing start, so the return waits are 60 and 120 minutes.
// Its slot was released 75 minutes earlier; adding that sample would change the median to 75.
func TestARecordedReturningSlotAtAWorkerStartCountsOnce(t *testing.T) {
	t.Parallel()
	issue := fixtureIssue(t, "ACME-1", "10:00",
		work(t, phase.Implementing, "10:00", "10:30"),
		work(t, phase.Testing, "11:30", "12:00"),
		work(t, phase.Reviewing, "14:00", "15:00"))
	issue.Timeline.Slots = []window.SlotSpan{
		{Start: at(t, "10:00"), End: at(t, "10:15"), ForWait: true},
		{Start: at(t, "11:30"), End: at(t, "15:00"), Kind: "returning"},
	}
	issue.Timeline.Turns = turns(t, "implementer", "10:00", "10:30",
		"tester", "11:30", "12:00", "reviewer", "14:00", "15:00")
	issue.BlockedBy = []window.BlockLink{{Blocker: "ACME-9", From: at(t, "10:15"), To: at(t, "11:30")}}
	w := recordedBy(fixtureWindow(t, 1, issue, fixtureIssue(t, "ACME-9", "09:00")), "main")
	want := []LineWaited{
		{At: at(t, "10:00"), First: true},
		{At: at(t, "11:30"), Waited: time.Hour},
		{At: at(t, "14:00"), Waited: 2 * time.Hour},
	}
	for _, tl := range []Timeline{recordTimeline(w), runTimeline(t, w, startedRun)} {
		if got := tl.Issues[issue.Key].LineWaits; !slices.Equal(got, want) {
			t.Errorf("the %s gives line samples %+v; want %+v", tl.Source, got, want)
		}
		if got := Measure(tl).LineWait.Return; got.MedianMinutes != 90 || got.P90Minutes != 120 {
			t.Errorf("the %s gives return waits %+v; want median 90 and p90 120 minutes", tl.Source, got)
		}
	}
}

// Samples belong to their reacquisition instant, not their release or the window's start.
// The pre-window return and the return at To count nowhere; the return exactly one day
// after From counts in the whole window but not its first day.
func TestRecordedSlotReturnsKeepTheirMeasurementCohorts(t *testing.T) {
	t.Parallel()
	issue := fixtureIssue(t, "ACME-1", "06:00")
	end := onDay(t, 7, "12:00")
	issue.Timeline.Segments = []window.WorkSegment{{
		Phase: string(phase.Implementing), Start: at(t, "06:00"), End: end, EndedBy: "move",
	}}
	issue.Timeline.Turns = []window.Turn{{Role: "implementer", Start: at(t, "06:00"), End: end, EndedBy: "ended"}}
	issue.Timeline.Leaves = []window.Leave{{At: end, Status: "done"}}
	issue.Timeline.Slots = []window.SlotSpan{
		{Start: at(t, "06:00"), End: at(t, "06:15"), ForWait: true},
		{Start: at(t, "06:45"), End: at(t, "07:00"), Kind: "returning", ForWait: true},
		{Start: at(t, "08:00"), End: dayTwo(t, "06:00"), Kind: "returning", ForWait: true},
		{Start: dayTwo(t, "08:00"), End: onDay(t, 7, "05:00"), Kind: "returning", ForWait: true},
		{Start: onDay(t, 7, "08:00"), End: end, Kind: "returning"},
	}
	for _, span := range []window.Span{
		{From: at(t, "06:15"), To: at(t, "06:45")},
		{From: at(t, "07:00"), To: at(t, "08:00")},
		{From: dayTwo(t, "06:00"), To: dayTwo(t, "08:00")},
		{From: onDay(t, 7, "05:00"), To: onDay(t, 7, "08:00")},
	} {
		issue.BlockedBy = append(issue.BlockedBy, window.BlockLink{Blocker: "ACME-9", From: span.From, To: span.To})
	}
	w := fixtureWindow(t, 1, issue, fixtureIssue(t, "ACME-9", "05:00"))
	w.To, w.Before, w.After = onDay(t, 7, "08:00"), window.Duration(2*time.Hour), window.Duration(4*time.Hour)
	w = recordedBy(w, "main")
	want := []LineWaited{
		{At: at(t, "08:00"), Waited: time.Hour},
		{At: dayTwo(t, "08:00"), Waited: 2 * time.Hour},
	}
	for _, tl := range []Timeline{recordTimeline(w), runTimeline(t, w, startedRun)} {
		var samples []LineWaited
		for _, sample := range tl.Issues[issue.Key].LineWaits {
			if !sample.At.Before(w.From) && sample.At.Before(w.To) {
				samples = append(samples, sample)
			}
		}
		if !slices.Equal(samples, want) {
			t.Errorf("the %s gives window samples %+v; want %+v", tl.Source, samples, want)
		}
		card := Measure(tl)
		if got := card.LineWait.Return; got.MedianMinutes != 90 || got.P90Minutes != 120 {
			t.Errorf("the %s gives whole-window returns %+v; want median 90 and p90 120 minutes", tl.Source, got)
		}
		if card.FirstDay == nil {
			t.Fatalf("the %s gives no first day for a two-day window", tl.Source)
		}
		if got := card.FirstDay.LineWait.Return; got.MedianMinutes != 60 || got.P90Minutes != 60 {
			t.Errorf("the %s gives first-day returns %+v; want median and p90 of 60 minutes", tl.Source, got)
		}
	}
}

// An instantaneous first start still supplies its 60-minute wait to the cohort with a
// 120-minute first start. An instantaneous final phase at the flight's exit supplies a
// 30-minute return. Neither start needs a positive-duration flight of its own.
func TestRecordedLineWaitsKeepInstantaneousStarts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		segments    []window.WorkSegment
		want        []LineWaited
		returns     WaitMinutes
		flightHours float64
	}{
		{
			name:     "an instantaneous first phase",
			segments: []window.WorkSegment{work(t, phase.Implementing, "10:00", "10:00")},
			want: []LineWaited{
				{At: at(t, "10:00"), Waited: time.Hour, First: true},
			},
			flightHours: 1,
		},
		{
			name: "an instantaneous final phase at the flight exit",
			segments: []window.WorkSegment{
				work(t, phase.Implementing, "10:00", "10:30"),
				work(t, phase.Testing, "11:00", "11:00"),
			},
			want: []LineWaited{
				{At: at(t, "10:00"), Waited: time.Hour, First: true},
				{At: at(t, "11:00"), Waited: 30 * time.Minute},
			},
			returns:     WaitMinutes{MedianMinutes: 30, P90Minutes: 30},
			flightHours: 2,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			instant := fixtureIssue(t, "ACME-1", "09:00", row.segments...)
			later := fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Implementing, "12:00", "13:00"))
			tl := recordTimeline(fixtureWindow(t, 2, instant, later))
			if got := tl.Issues[instant.Key].LineWaits; !slices.Equal(got, row.want) {
				t.Errorf("the record gives instantaneous-start samples %+v; want %+v", got, row.want)
			}
			card := Measure(tl)
			if got, want := card.LineWait.FirstStart, (WaitMinutes{MedianMinutes: 90, P90Minutes: 120}); got != want {
				t.Errorf("the record gives first-start waits %+v; want %+v", got, want)
			}
			if got := card.LineWait.Return; got != row.returns {
				t.Errorf("the record gives return waits %+v; want %+v", got, row.returns)
			}
			if got := card.InFlight.Hours; got != row.flightHours {
				t.Errorf("the record gives flight hours %g; want %g", got, row.flightHours)
			}
		})
	}
}

// A late admitted segment cannot supply a worker start or slot return after an unreversed
// exit. A real entry starts a new generation; it cannot reuse the old generation's release.
func TestRecordedLineWaitsRespectGenerationExits(t *testing.T) {
	t.Parallel()
	first := LineWaited{At: at(t, "09:00"), Waited: time.Hour, First: true}
	for _, row := range []struct {
		name                  string
		active, leave, reopen bool
		want                  []LineWaited
	}{
		{name: "todo does not readmit", want: []LineWaited{first}},
		{
			name: "active work reverses a Dispatch-only park", active: true,
			want: []LineWaited{first,
				{At: at(t, "11:00"), Waited: 100 * time.Minute},
				{At: at(t, "11:30"), Waited: 140 * time.Minute},
				{At: at(t, "12:30"), Waited: 30 * time.Minute}},
		},
		{name: "a daemon leave remains authoritative", active: true, leave: true, want: []LineWaited{first}},
		{
			name: "a real reopen fences the release", reopen: true,
			want: []LineWaited{first,
				{At: at(t, "11:00"), Waited: 30 * time.Minute},
				{At: at(t, "12:30"), Waited: 30 * time.Minute}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			issue := fixtureIssue(t, "ACME-1", "08:00",
				work(t, phase.Admitted, "09:00", "09:20"),
				work(t, phase.Admitted, "11:00", "14:00"))
			issue.Timeline.Leaves = nil
			issue.Timeline.Entries = []window.Entry{{At: at(t, "08:00"), Tree: issue.Key, Generation: 1}}
			status := "todo"
			if row.active {
				status = "in_progress"
			}
			issue.Status = append(issue.Status,
				window.StatusAt{At: at(t, "10:00"), Status: "backlog"},
				window.StatusAt{At: at(t, "10:00:04"), Status: status})
			if row.leave {
				issue.Timeline.Leaves = []window.Leave{{At: at(t, "10:00"), Status: "backlog"}}
			}
			if row.reopen {
				issue.Timeline.Entries = append(issue.Timeline.Entries,
					window.Entry{At: at(t, "10:30"), Tree: issue.Key, Generation: 2, Reopen: true})
				issue.Status = append(issue.Status, window.StatusAt{At: at(t, "10:30"), Status: "todo"})
			}
			issue.Status = append(issue.Status, window.StatusAt{At: at(t, "14:00"), Status: "done"})
			issue.Timeline.Slots = []window.SlotSpan{
				{Start: at(t, "09:00"), End: at(t, "09:10"), ForWait: true},
				{Start: at(t, "11:30"), End: at(t, "12:00"), Kind: "returning", ForWait: true},
				{Start: at(t, "12:30"), End: at(t, "14:00"), Kind: "returning"},
			}
			tl := recordTimeline(fixtureWindow(t, 1, issue))
			if got := tl.Issues[issue.Key].LineWaits; !slices.Equal(got, row.want) {
				t.Errorf("the record gives line samples %+v; want %+v", got, row.want)
			}
		})
	}
}

// A returning label cannot supply missing release history. Only the immediately preceding
// slot's observed wait release supplies the duration; an earlier consumed release does not.
func TestARecordedSlotReturnNeedsAKnownWaitRelease(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		slots []window.SlotSpan
		want  []LineWaited
	}{
		{
			name:  "no recorded release",
			slots: []window.SlotSpan{{Start: at(t, "11:30"), End: at(t, "12:00"), Kind: "returning"}},
		},
		{
			name: "an inferred release",
			slots: []window.SlotSpan{
				{Start: at(t, "10:00"), End: at(t, "10:30"), ForWait: true, Inferred: true},
				{Start: at(t, "11:30"), End: at(t, "12:00"), Kind: "returning"},
			},
		},
		{
			name: "a release not for a wait",
			slots: []window.SlotSpan{
				{Start: at(t, "10:00"), End: at(t, "10:30")},
				{Start: at(t, "11:30"), End: at(t, "12:00"), Kind: "returning"},
			},
		},
		{
			name: "an inferred reacquisition",
			slots: []window.SlotSpan{
				{Start: at(t, "10:00"), End: at(t, "10:30"), ForWait: true},
				{Start: at(t, "11:30"), End: at(t, "12:00"), Kind: "returning", Inferred: true},
			},
		},
		{
			name: "the later slot consumed the wait release",
			slots: []window.SlotSpan{
				{Start: at(t, "10:00"), End: at(t, "10:30"), ForWait: true},
				{Start: at(t, "10:45"), End: at(t, "11:00"), Kind: "returning"},
				{Start: at(t, "11:30"), End: at(t, "12:00"), Kind: "returning"},
			},
			want: []LineWaited{{At: at(t, "10:45"), Waited: 15 * time.Minute}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			issue := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Implementing, "10:00", "12:00"))
			issue.Timeline.Slots = row.slots
			tl := recordTimeline(fixtureWindow(t, 1, issue))
			want := append([]LineWaited{{At: at(t, "10:00"), First: true}}, row.want...)
			if got := tl.Issues[issue.Key].LineWaits; !slices.Equal(got, want) {
				t.Errorf("the record gives line samples %+v; want %+v", got, want)
			}
		})
	}
}

// The record counts an issue in flight by the one definition a run counts by: from the start of
// the first phase of each stretch of its work to the moment it leaves the workflow, and never
// for its time in the line before that start or for an entry with no work after it. It counts
// an issue done only where its status reaches done, a leave at backlog, triage or icebox being
// none, whether a daemon line shows the close or Dispatch's status history alone does, and gives
// apart how many of the issues done did no work in the window. A wait in the line after a reopen
// runs from the reopen to the start of the work that comes back.
func TestTheRecordCountsAnIssueInFlightFromItsFirstPhaseAndDoneOnlyAtDone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		issue func(t *testing.T) *window.Issue
		want  map[string]float64
	}{
		{
			// The daemon entered the issue at 09:00 and took it out at backlog at 10:00, and
			// no phase of it ever started.
			name: "an issue entered with no work and taken out at backlog",
			issue: func(t *testing.T) *window.Issue {
				issue := scoredIssue(t, "ACME-1", "P2", "a", "09:00")
				issue.Status = append(issue.Status, window.StatusAt{At: at(t, "10:00"), Status: "backlog"})
				issue.Timeline = window.IssueTimeline{
					Entries: []window.Entry{{At: at(t, "09:00"), Tree: "ACME-1", Generation: 1}},
					Leaves:  []window.Leave{{At: at(t, "10:00"), Status: "backlog"}},
				}
				return issue
			},
			want: map[string]float64{
				"inFlight.hours": 0, "inFlight.max": 0, "workLeft": 0,
				"waitOnlyForSlot.hours": 0, "waitOnlyForSlot.max": 0,
				"startedWithoutSlot.hours": 0, "startedWithoutSlot.max": 0,
				"done": 0, "doneWithoutWork": 0,
			},
		},
		{
			// The daemon entered the issue at 08:00 and it waited in the line for two hours:
			// it is in flight from the start of its implementing at 10:00 to its leave at
			// 12:00, two hours, and it never stood started without a slot.
			name: "an issue entered at 08:00 whose first phase starts at 10:00",
			issue: func(t *testing.T) *window.Issue {
				issue := scoredIssue(t, "ACME-1", "P2", "a", "08:00")
				issue.Timeline = window.IssueTimeline{
					Entries:  []window.Entry{{At: at(t, "08:00"), Tree: "ACME-1", Generation: 1}},
					Slots:    []window.SlotSpan{{Start: at(t, "10:00"), End: at(t, "12:00")}},
					Turns:    turns(t, "implementer", "10:00", "12:00"),
					Segments: segments(t, phase.Implementing, "10:00", "12:00"),
					Leaves:   []window.Leave{{At: at(t, "12:00"), Status: "done"}},
				}
				return issue
			},
			want: map[string]float64{
				"inFlight.hours": 2, "inFlight.max": 1, "workLeft": 0,
				"waitOnlyForSlot.hours": 0, "startedWithoutSlot.hours": 0,
				"slotHours.inTurn":                  2,
				"lineWait.firstStart.medianMinutes": 120,
				"done":                              1, "doneWithoutWork": 0,
			},
		},
		{
			// The daemon entered the issue at 09:00 and it left the workflow at done at 11:00
			// with no phase started: one issue done, and that one did no work.
			name: "an issue that reaches done with no work",
			issue: func(t *testing.T) *window.Issue {
				issue := scoredIssue(t, "ACME-1", "P2", "a", "09:00")
				issue.Status = append(issue.Status, window.StatusAt{At: at(t, "11:00"), Status: "done"})
				issue.Timeline = window.IssueTimeline{
					Entries: []window.Entry{{At: at(t, "09:00"), Tree: "ACME-1", Generation: 1}},
					Leaves:  []window.Leave{{At: at(t, "11:00"), Status: "done"}},
				}
				return issue
			},
			want: map[string]float64{
				"done": 1, "doneWithoutWork": 1, "neverStarted": 1,
				"inFlight.hours": 0, "workLeft": 0, "waitOnlyForSlot.hours": 0,
			},
		},
		{
			// Dispatch moved the issue to backlog at 11:00 and no daemon line shows it: out of
			// the workflow, and no done.
			name: "an issue only Dispatch shows moving to backlog, with no work",
			issue: func(t *testing.T) *window.Issue {
				issue := scoredIssue(t, "ACME-1", "P2", "a", "09:00")
				issue.Status = append(issue.Status, window.StatusAt{At: at(t, "11:00"), Status: "backlog"})
				return issue
			},
			want: map[string]float64{"done": 0, "doneWithoutWork": 0, "neverStarted": 1},
		},
		{
			// The issue implements from 10:00 to 11:00 and Dispatch moves it to done at 12:00,
			// with no leave and no move to done in the daemon's lines: in flight from 10:00 to
			// that close, two hours, and one issue done that did work.
			name: "an issue with work whose close only Dispatch shows",
			issue: func(t *testing.T) *window.Issue {
				issue := scoredIssue(t, "ACME-1", "P2", "a", "09:00")
				issue.Status = append(issue.Status, window.StatusAt{At: at(t, "12:00"), Status: "done"})
				issue.Timeline = window.IssueTimeline{
					Entries:  []window.Entry{{At: at(t, "09:00"), Tree: "ACME-1", Generation: 1}},
					Slots:    []window.SlotSpan{{Start: at(t, "10:00"), End: at(t, "11:00")}},
					Turns:    turns(t, "implementer", "10:00", "11:00"),
					Segments: segments(t, phase.Implementing, "10:00", "11:00"),
				}
				return issue
			},
			want: map[string]float64{
				"inFlight.hours": 2, "inFlight.max": 1, "workLeft": 0,
				"done": 1, "doneWithoutWork": 0,
			},
		},
		{
			// The issue implements from 09:00 to 10:00 and leaves, is entered again at 12:00
			// and waits in the line half an hour before it implements from 12:30 to 13:00: in
			// flight for an hour and a half, and its return waited 30 minutes.
			name: "a reopened issue waits in the line after its reopen",
			issue: func(t *testing.T) *window.Issue {
				issue := scoredIssue(t, "ACME-1", "P2", "a", "09:00")
				issue.Status = append(issue.Status,
					window.StatusAt{At: at(t, "10:00"), Status: "done"},
					window.StatusAt{At: at(t, "12:00"), Status: "todo"},
					window.StatusAt{At: at(t, "13:00"), Status: "done"})
				issue.Timeline = window.IssueTimeline{
					Entries: []window.Entry{
						{At: at(t, "09:00"), Tree: "ACME-1", Generation: 1},
						{At: at(t, "12:00"), Tree: "ACME-1", Generation: 2, Reopen: true},
					},
					Slots: []window.SlotSpan{
						{Start: at(t, "09:00"), End: at(t, "10:00")},
						{Start: at(t, "12:30"), End: at(t, "13:00")},
					},
					Turns:    turns(t, "implementer", "09:00", "10:00", "implementer", "12:30", "13:00"),
					Segments: segments(t, phase.Implementing, "09:00", "10:00", phase.Implementing, "12:30", "13:00"),
					Leaves: []window.Leave{
						{At: at(t, "10:00"), Status: "done"},
						{At: at(t, "13:00"), Status: "done"},
					},
				}
				return issue
			},
			want: map[string]float64{
				"inFlight.hours": 1.5, "inFlight.max": 1, "waitOnlyForSlot.hours": 0,
				"lineWait.firstStart.medianMinutes": 0,
				"lineWait.return.medianMinutes":     30,
				"done":                              1, "doneWithoutWork": 0,
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := fixtureWindow(t, 2, row.issue(t))
			measured := map[string]float64{}
			for _, each := range MeasuresOf(Score(w)) {
				measured[each.Name] = each.Value
			}
			for _, name := range slices.Sorted(maps.Keys(row.want)) {
				if got, ok := measured[name]; !ok {
					t.Errorf("the record's scorecard holds no measure %s", name)
				} else if math.Abs(got-row.want[name]) > 1e-9 {
					t.Errorf("the record's scorecard gives %s as %g; want %g", name, got, row.want[name])
				}
			}
		})
	}
}

// A window of more than a day gives its first day apart, the work left at its end apart from the
// issues that reached done, and the pod-hours of issues that wait for a slot apart from the
// slot-hours: the three readings assumptions 6, 12 and 11 ask for. The window runs two days: its
// one issue works the first six hours of day one, holds its slot and its pod to the end of that
// day, and then waits for a slot with its pod to the window's end.
func TestTheFirstDayTheWorkLeftAndTheWaitingPodsAreApart(t *testing.T) {
	t.Parallel()
	issue := &window.Issue{
		Key:      "ACME-1",
		Project:  "ACME",
		Priority: []window.PriorityAt{{At: at(t, "08:00"), Priority: "P2"}},
		Rank:     []window.RankAt{{At: at(t, "08:00"), Rank: "a"}},
		Status:   []window.StatusAt{{At: at(t, "08:00"), Status: "todo"}},
		Labels:   []window.LabelsAt{{At: at(t, "08:00"), Labels: []string{"legion"}}},
		Timeline: window.IssueTimeline{
			Entries:  []window.Entry{{At: at(t, "08:00"), Tree: "ACME-1", Generation: 1}},
			Slots:    []window.SlotSpan{{Start: at(t, "08:00"), End: dayTwo(t, "08:00")}},
			Turns:    turns(t, "planner", "08:00", "14:00"),
			Segments: segments(t, phase.Planning, "08:00", "14:00"),
			Moves: []window.PhaseMove{
				{At: at(t, "14:00"), From: "planning", To: "implementing", Trigger: "planner_completed"},
			},
			Pods: []window.PodSpan{{Start: at(t, "08:00"), End: dayTwo(t, "20:00"), Released: true}},
		},
	}
	w := window.Window{
		Format: window.Format, Project: "ACME",
		From: at(t, "08:00"), To: onDay(t, 7, "08:00"),
		Caps:         []window.CapAt{{At: at(t, "00:00"), Cap: 2}},
		TickInterval: window.Duration(2 * time.Hour),
		Issues:       map[string]*window.Issue{"ACME-1": issue},
	}
	card := Score(w)
	if card.FirstDay == nil {
		t.Fatalf("a window of two days gives no first day apart")
	}
	if card.FirstDay.From != w.From || card.FirstDay.To != dayTwo(t, "08:00") {
		t.Errorf("the first day runs %s to %s; want %s to %s",
			card.FirstDay.From, card.FirstDay.To, w.From, dayTwo(t, "08:00"))
	}
	measured := map[string]float64{}
	for _, each := range MeasuresOf(card) {
		measured[each.Name] = each.Value
	}
	for _, row := range []struct {
		name string
		want float64
	}{
		// The issue is in flight for the whole window, 48 hours, and 24 of them in the first day.
		{"inFlight.hours", 48},
		{"firstDay.inFlight.hours", 24},
		// It holds its slot for the first day alone, six hours of it in a turn.
		{"slotHours.inTurn", 6},
		{"slotHours.noTurn", 18},
		{"firstDay.slotHours.noTurn", 18},
		// It reaches no done, so it is work left at the window's end and not an issue done.
		{"done", 0},
		{"workLeft", 1},
		// It waits for a slot with a pod from the second day's start to the pod's release, and
		// without one from there to the window's end: twelve pod-hours, none of them in the
		// first day.
		{"waitOnlyForSlot.hours", 24},
		{"waitingPods.hours", 12},
		{"firstDay.waitingPods.hours", 0},
	} {
		if got, ok := measured[row.name]; !ok {
			t.Errorf("the scorecard holds no measure %s", row.name)
		} else if math.Abs(got-row.want) > 1e-9 {
			t.Errorf("the scorecard gives %s as %g; want %g", row.name, got, row.want)
		}
	}
}

// A group a merge queue built again counts in the span its build started in, in a record's
// scorecard and in a run's alike: the window of two days here, with half a day of reach on each
// side, holds groups of one pull request that the queue built first at 06:00 of the window's
// first day and then built again at 07:00, before the window's start, at 12:00 of its first day,
// at 12:00 of its second, and at 10:00 of the day after it ends, in the reach past its end. The
// window counts its two, and its first day the one of 12:00.
func TestARebuiltGroupCountsInTheSpanItsBuildStartedIn(t *testing.T) {
	t.Parallel()
	group := func(day int, from, to string) window.MergeGroup {
		return window.MergeGroup{
			PullRequest: 10, Start: onDay(t, day, from), End: onDay(t, day, to), Conclusion: "failure",
		}
	}
	w := window.Window{
		Format: window.Format, Project: "ACME",
		From: at(t, "08:00"), To: onDay(t, 7, "08:00"),
		Before: window.Duration(12 * time.Hour), After: window.Duration(12 * time.Hour),
		Caps:         []window.CapAt{{At: at(t, "00:00"), Cap: 2}},
		TickInterval: window.Duration(2 * time.Hour),
		Issues:       map[string]*window.Issue{},
		Repositories: map[string]*window.Repository{
			"acme/repo-1": {
				BaseBranch: "main",
				MergeGroups: []window.MergeGroup{
					group(5, "06:00", "06:10"), group(5, "07:00", "07:10"), group(5, "12:00", "12:10"),
					group(6, "12:00", "12:10"), group(7, "10:00", "10:10"),
				},
			},
		},
	}
	run := runFixture(t, w, Options{Admission: "main+cap=2", Merge: "recorded", Priority: "rank", Seed: 1})
	for _, card := range []Scorecard{Score(w), run.Scorecard} {
		measured := map[string]float64{}
		for _, each := range MeasuresOf(card) {
			measured[each.Name] = each.Value
		}
		for _, row := range []struct {
			name string
			want float64
		}{
			{"queue[acme/repo-1].rebuiltGroups", 2},
			{"firstDay.queue[acme/repo-1].rebuiltGroups", 1},
		} {
			if got, ok := measured[row.name]; !ok {
				t.Errorf("the %s's scorecard holds no measure %s", card.Source, row.name)
			} else if got != row.want {
				t.Errorf("the %s's scorecard gives %s as %g; want %g", card.Source, row.name, got, row.want)
			}
		}
	}
}

// A work segment that starts with n issues in flight in the run and m in the record takes its
// recorded time times the slowdown factor f to the power (n − m) / 42 (spec R3). The rows are
// the factor at a difference of none, of the step of 42 the record's test measured, and of half
// that step the other way. The run then shows it: in a window of 43 issues that all start at
// once, the one whose work the record shows beginning with it alone in flight takes its two
// recorded hours times 1.6, and the same window whose other 42 issues the record shows in flight
// then leaves that work at its recorded two hours.
func TestASegmentTakesItsTimeTimesTheFactorToTheDifferenceInFlightOver42(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		inFlight int
		recorded int
		want     time.Duration
	}{
		{name: "the same number in flight", inFlight: 43, recorded: 43, want: 2 * time.Hour},
		{name: "42 more in flight", inFlight: 43, recorded: 1, want: 3*time.Hour + 12*time.Minute},
		{name: "21 fewer in flight", inFlight: 1, recorded: 22, want: 1*time.Hour + 34*time.Minute + 52*time.Second + 100*time.Millisecond},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := slowed(2*time.Hour, 1.6, row.inFlight, row.recorded)
			if (got - row.want).Abs() > time.Millisecond {
				t.Errorf("a segment of two hours with %d in flight against %d takes %s; want %s",
					row.inFlight, row.recorded, got, row.want)
			}
		})
	}
	for _, row := range []struct {
		name     string
		others   string
		slowdown float64
		want     string
	}{
		{name: "42 more in flight than the record", others: "14:00", slowdown: 1.6, want: "12:12"},
		{name: "the same number in flight", others: "09:00", slowdown: 1.6, want: "11:00"},
		{name: "no slowdown", others: "14:00", slowdown: 1, want: "11:00"},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := inFlightWindow(t, row.others)
			got := runFixture(t, w, Options{Admission: "main+cap=50", Merge: "recorded", Priority: "rank",
				Seed: 1, Slowdown: row.slowdown})
			if done := got.Issues["ACME-0"].Done; !done.Equal(at(t, row.want)) {
				t.Errorf("ACME-0 is done at %s; want %s", clock(done), row.want)
			}
		})
	}
}

// inFlightWindow is a window of 43 issues that all reach the line at 09:00: ACME-0, whose two
// recorded hours of work begin then and whose record closes it done as that work ends, and 42
// others, which rank above it and so start before it in the run, and whose own recorded work
// begins at others. A run of it starts all 43 at 09:00, so ACME-0's work begins with 43 in
// flight in the run and with as many in the record as the record shows working then.
func inFlightWindow(t *testing.T, others string) window.Window {
	t.Helper()
	w := window.Window{
		Format: window.Format, Project: "ACME",
		From: at(t, "08:00"), To: at(t, "20:00"),
		Caps:         []window.CapAt{{At: at(t, "00:00"), Cap: 50}},
		TickInterval: window.Duration(2 * time.Hour),
		Issues:       map[string]*window.Issue{},
	}
	measured := scoredIssue(t, "ACME-0", "P2", "z", "09:00")
	measured.Timeline = window.IssueTimeline{
		Segments: segments(t, phase.Planning, "09:00", "11:00"),
		Leaves:   []window.Leave{{At: at(t, "11:00"), Status: "done"}},
	}
	w.Issues[measured.Key] = measured
	end := onDay(t, 5, others).Add(time.Hour).UTC().Format("15:04")
	for i := 1; i <= 42; i++ {
		issue := scoredIssue(t, fmt.Sprintf("ACME-%d", i), "P2", "a", "09:00")
		issue.Timeline = window.IssueTimeline{Segments: segments(t, phase.Planning, others, end)}
		w.Issues[issue.Key] = issue
	}
	return w
}

// The due wake, not the eventual start, changes reading (a). The record's
// implementing start is 11:30; the cap remains full until the run starts it at noon.
func TestCapacityOnlyWaitingStartsAtDueWithoutMovingWork(t *testing.T) {
	t.Parallel()
	w, _, err := window.Read("testdata/windows/both-orders.json", "")
	if err != nil {
		t.Fatal(err)
	}
	w.TickInterval = 0 // No periodic pass can stand in for the 11:30 due wake.
	opts := Options{Admission: "legion-v20.42.5", Merge: "recorded", Priority: "rank", Seed: 1}
	r, err := prepare(w, opts)
	if err != nil {
		t.Fatal(err)
	}
	stage := r.issues["ACME-1"].stages[0]
	if stage.pieces[2].due != 90*time.Minute || !stage.pieces[2].recStart.Equal(at(t, "11:30")) {
		t.Fatalf("the implementing due offset moved: %+v", stage.pieces[2])
	}
	if err := r.loop(); err != nil {
		t.Fatal(err)
	}
	requireIssues(t, r.result(opts), map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-10:30", "12:00-12:30"}, "13:00"),
		"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
	})
	tl := r.timeline()
	for _, row := range []struct {
		name     string
		from, to time.Time
		hours    float64
	}{
		{"before due and due at exclusive To", at(t, "11:00"), at(t, "11:30"), 0},
		{"exactly due", at(t, "11:30"), at(t, "11:30").Add(time.Nanosecond), time.Nanosecond.Hours()},
		{"after due", at(t, "11:45"), at(t, "12:00"), 0.25},
		{"across due", at(t, "11:15"), at(t, "11:45"), 0.25},
		{"eventual start at exclusive To", at(t, "11:30"), at(t, "12:00"), 0.5},
	} {
		t.Run(row.name, func(t *testing.T) {
			span := tl
			span.From, span.To = row.from, row.to
			card := Measure(span)
			want := Occupancy{}
			if row.hours > 0 {
				want = Occupancy{Average: row.hours / row.to.Sub(row.from).Hours(), Max: 1, Hours: row.hours}
			}
			if card.WaitOnlyForSlot != want || card.lacks("waitOnlyForSlot") {
				t.Errorf("capacity-only occupancy = %+v; want %+v, complete", card.WaitOnlyForSlot, want)
			}
			if card.StartedWithoutSlot != (Occupancy{Average: 1, Max: 1, Hours: row.to.Sub(row.from).Hours()}) {
				t.Errorf("broad slotless residence changed: %+v", card.StartedWithoutSlot)
			}
			if card.PriorityTaken != (PriorityTaken{Rule: 1, Rank: 1}) {
				t.Errorf("pre-due residence left the broad priority pairs: %+v", card.PriorityTaken)
			}
		})
	}
	tl.From, tl.To = at(t, "11:00"), at(t, "12:00")
	card := Measure(tl)
	if card.WaitingPodHours == nil || math.Abs(*card.WaitingPodHours-10.0/60) > 1e-9 ||
		card.R3.UnknownBindingIssueHours != 0 {
		t.Errorf("broad pod or binding accounting changed: pods=%v R3=%+v", card.WaitingPodHours, card.R3)
	}
	starts := tl.Issues["ACME-1"].LineWaits
	wantStarts := []LineWaited{
		{At: at(t, "10:00"), First: true},
		{At: at(t, "10:30")},
		{At: at(t, "12:00"), Waited: time.Hour},
		{At: at(t, "12:30")},
	}
	if !slices.Equal(starts, wantStarts) || stage.pieces[2].due != 90*time.Minute {
		t.Errorf("due or line-wait samples changed: due=%s starts=%+v", stage.pieces[2].due, starts)
	}
}

func TestRecordedCapacityWaitingUsesPhaseEntryBeforeWorkerStart(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"both-orders", "scorecard-from-record"} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			w, _, err := window.Read("testdata/windows/"+file+".json", "")
			if err != nil {
				t.Fatal(err)
			}
			tl := recordTimeline(w)
			tl.From, tl.To = at(t, "11:00"), at(t, "11:30")
			card := Measure(tl)
			if card.WaitOnlyForSlot != (Occupancy{Average: 1, Max: 1, Hours: 0.5}) ||
				card.lacks("waitOnlyForSlot") {
				t.Errorf("phase-entry proof lost positive capacity waiting before the later slot/worker: %+v gaps=%+v",
					card.WaitOnlyForSlot, card.Incomplete)
			}
			if got := Score(w); got.WaitOnlyForSlot.Hours != 0.5 || got.lacks("waitOnlyForSlot") {
				t.Errorf("whole recorded window lost its independently evidenced half hour: %+v", got)
			}
		})
	}
}

// The phase continues between turns after its link clears, while another issue
// still owns the only slot. Running is not InTurn, nor a pending non-due start.
func TestCapacityOnlyWaitingKeepsRunningSlotlessWorkBetweenTurns(t *testing.T) {
	t.Parallel()
	w := linkWaitFixture(t)
	waiter := w.Issues["ACME-1"]
	waiter.BlockedBy[0].From, waiter.BlockedBy[0].To = at(t, "10:30"), at(t, "11:00")
	waiter.Timeline.Turns = turns(t, "planner", "10:00", "10:30")
	waiter.Timeline.Slots = []window.SlotSpan{
		{Start: at(t, "10:00"), End: at(t, "10:30"), ForWait: true},
		{Start: at(t, "12:00"), End: at(t, "14:00")},
	}
	waiter.Timeline.Waits = []window.Wait{{Kind: WaitLink, Start: at(t, "10:30"), End: at(t, "11:00")}}
	holder := w.Issues["ACME-3"]
	holder.Status[0].At, holder.Labels[0].At = at(t, "10:45"), at(t, "10:45")
	holder.Timeline.Segments[0].Start = at(t, "10:45")
	holder.Timeline.Slots = []window.SlotSpan{{Start: at(t, "10:45"), End: at(t, "12:00")}}
	opts := Options{Admission: "main+cap=1", Merge: "recorded", Priority: "rank", Seed: 1}
	run := runTimeline(t, w, opts)
	for _, tl := range []Timeline{run, recordTimeline(recordedBy(w, "main"))} {
		tl.From, tl.To = at(t, "11:00"), at(t, "12:00")
		card := Measure(tl)
		if card.WaitOnlyForSlot != (Occupancy{Average: 1, Max: 1, Hours: 1}) ||
			card.StartedWithoutSlot != (Occupancy{Average: 1, Max: 1, Hours: 1}) ||
			card.lacks("waitOnlyForSlot") {
			t.Errorf("%s excluded running work in a no-turn interval: %+v", tl.Source, card)
		}
		starts := tl.Issues[waiter.Key].LineWaits
		if len(starts) != 2 || !starts[1].At.Equal(at(t, "12:00")) || starts[1].Waited != 90*time.Minute {
			t.Errorf("%s changed the release-to-return sample: %+v", tl.Source, starts)
		}
	}
}

// Readiness uncertainty is not uncertainty about flight, ownership, demand,
// line residence or pods. Each card clips just the affected capacity-only gap.
func TestUnknownRecordedReadinessWithholdsOnlyOverlappingCapacityReadings(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                 string
		fromHour, toHour     int
		firstDayIsIncomplete bool
	}{
		{"crosses the first-day end", 20, 30, true},
		{"begins at the first-day end", 24, 26, false},
		{"only after the first day", 26, 28, false},
		{"ends at the first-day end", 22, 24, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := fixtureWindow(t, 1)
			w.To = w.From.Add(48 * time.Hour)
			start := w.From.Add(time.Duration(row.fromHour) * time.Hour)
			ready := w.From.Add(time.Duration(row.toHour) * time.Hour)
			worker, done := ready.Add(30*time.Minute), ready.Add(time.Hour)
			waiter := ranked(t, fixtureIssue(t, "ACME-1", "08:00"), "a")
			waiter.Timeline = window.IssueTimeline{
				Entries: []window.Entry{{At: start.Add(-time.Hour), Tree: waiter.Key, Generation: 1}},
				Segments: []window.WorkSegment{
					{Phase: "planning", Start: start.Add(-time.Hour), End: start, EndedBy: "turn"},
					{Phase: "testing", Start: worker, End: done, EndedBy: "move"},
				},
				// This is independent entry evidence, not the later worker/slot.
				Moves: []window.PhaseMove{{At: ready, From: "planning", To: "testing", Trigger: "planner_completed"}},
				Slots: []window.SlotSpan{
					{Start: start.Add(-time.Hour), End: start},
					{Start: worker, End: done},
				},
				Pods:   []window.PodSpan{{Start: start.Add(-time.Hour), End: done}},
				Leaves: []window.Leave{{At: done, Status: "done"}},
			}
			holder := ranked(t, fixtureIssue(t, "ACME-2", "08:00"), "z")
			holder.Timeline.Segments = []window.WorkSegment{{Phase: "implementing", Start: w.From, End: w.To, EndedBy: "open"}}
			holder.Timeline.Slots = []window.SlotSpan{{Start: w.From, End: w.To}}
			w.Issues[waiter.Key], w.Issues[holder.Key] = waiter, holder
			card := Score(w)
			if card.FirstDay == nil || len(card.Incomplete) != 1 {
				t.Fatalf("missing exact readiness gap or first-day card: %+v", card)
			}
			gap := card.Incomplete[0]
			if gap.Input.Kind != "slot-readiness" || gap.Input.Subject != waiter.Key ||
				!gap.From.Equal(start) || !gap.To.Equal(ready) ||
				!slices.Equal(gap.Measures, []string{"waitOnlyForSlot"}) {
				t.Errorf("readiness became broad lifecycle uncertainty or the wrong interval: %+v", gap)
			}
			if row.firstDayIsIncomplete {
				if len(card.FirstDay.Incomplete) != 1 ||
					!card.FirstDay.Incomplete[0].From.Equal(start) ||
					!card.FirstDay.Incomplete[0].To.Equal(minTime(ready, w.From.Add(firstDay))) {
					t.Errorf("wrong first-day overlap: %+v", card.FirstDay.Incomplete)
				}
			} else if len(card.FirstDay.Incomplete) != 0 {
				t.Errorf("day-two-only readiness withheld first-day readings: %+v", card.FirstDay.Incomplete)
			}
			for _, view := range []struct {
				card  Scorecard
				name  string
				lacks bool
			}{
				{card, "full", true},
				{*card.FirstDay, "direct first day", row.firstDayIsIncomplete},
			} {
				values := map[string]float64{}
				for _, measured := range MeasuresOf(view.card) {
					values[measured.Name] = measured.Value
				}
				for _, suffix := range []string{"average", "max", "hours"} {
					if _, present := values["waitOnlyForSlot."+suffix]; present == view.lacks {
						t.Errorf("%s capacity-only %s present=%v; want %v", view.name, suffix, present, !view.lacks)
					}
				}
				for _, name := range []string{"inFlight.hours", "startedWithoutSlot.hours", "workLeft",
					"neverStarted", "done", "slotHours.noTurn", "priorityTaken", "waitingPods.hours",
					"lineWait.return.p90Minutes"} {
					if _, present := values[name]; !present {
						t.Errorf("%s lost independently known %s", view.name, name)
					}
				}
				encoded, err := json.Marshal(view.card)
				if err != nil {
					t.Fatal(err)
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(encoded, &fields); err != nil {
					t.Fatal(err)
				}
				if (string(fields["waitOnlyForSlot"]) == "null") != view.lacks {
					t.Errorf("%s JSON has wrong capacity-only availability: %s", view.name, encoded)
				}
				for _, field := range []string{"inFlight", "startedWithoutSlot", "priorityTaken", "waitingPodHours", "lineWait"} {
					if len(fields[field]) == 0 || string(fields[field]) == "null" {
						t.Errorf("%s JSON lost independently known %s", view.name, field)
					}
				}
				summaries := map[string]Summary{}
				for _, summary := range summarise([]Scorecard{view.card, view.card}) {
					summaries[summary.Measure] = summary
					if view.lacks && strings.HasPrefix(summary.Measure, "waitOnlyForSlot.") {
						t.Errorf("%s summary fabricated numeric capacity waiting: %+v", view.name, summary)
					}
				}
				if summary, present := summaries["slotHours.noTurn"]; !present || summary.Mean != view.card.SlotHoursNoTurn {
					t.Errorf("%s summary lost independently known held slots: %+v", view.name, summaries)
				}
				if _, present := summaries["waitOnlyForSlot.hours"]; present == view.lacks {
					t.Errorf("%s summary has wrong capacity-only availability: %+v", view.name, summaries)
				}
			}
			for _, measured := range MeasuresOf(card) {
				if strings.HasPrefix(measured.Name, "firstDay.waitOnlyForSlot.") && row.firstDayIsIncomplete {
					t.Errorf("nested numeric first day fabricated %s=%g", measured.Name, measured.Value)
				}
			}
			encoded, err := json.Marshal(card)
			if err != nil {
				t.Fatal(err)
			}
			var nested struct {
				FirstDay struct {
					Capacity json.RawMessage `json:"waitOnlyForSlot"`
				} `json:"firstDay"`
			}
			if err := json.Unmarshal(encoded, &nested); err != nil {
				t.Fatal(err)
			}
			if (string(nested.FirstDay.Capacity) == "null") != row.firstDayIsIncomplete {
				t.Errorf("nested JSON first day has wrong availability: %s", encoded)
			}
			known := recordTimeline(w)
			known.From, known.To = ready, worker
			if got := Measure(known); got.WaitOnlyForSlot.Hours != 0.5 || got.lacks("waitOnlyForSlot") {
				t.Errorf("uncertainty erased the known wait before the later start: %+v", got)
			}
			before := recordTimeline(w)
			before.To = start // The unknown interval starts at this card's exclusive To.
			if got := Measure(before); got.lacks("waitOnlyForSlot") {
				t.Errorf("a gap at exclusive To withheld a known card: %+v", got.Incomplete)
			}
			broadHours := worker.Sub(start).Hours()
			if card.StartedWithoutSlot.Hours != broadHours || card.SlotHoursNoTurn != 49.5 ||
				card.WaitingPodHours == nil || *card.WaitingPodHours != broadHours ||
				card.R3.UnknownBindingIssueHours != 0 || card.LineWait.Return.P90Minutes != broadHours*60 {
				t.Errorf("readiness changed broad residence, actual slots, pods, binding or samples: %+v", card)
			}
			if math.Abs(card.PriorityTaken.Rank-broadHours/48) > 1e-9 {
				t.Errorf("readiness changed holder/waiter residence: %+v", card.PriorityTaken)
			}
		})
	}
}

func TestRecordedReadinessDoesNotBorrowEarlierVisitsOrGenerations(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		reopen bool
		fresh  bool
	}{
		{"ended work in the same phase visit", false, false},
		{"entry into the next visit", false, true},
		{"earlier generation", true, false},
		{"new generation's own entry proof", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			in := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Planning, "09:00", "10:00"))
			in.Timeline.Segments[0].EndedBy = "turn"
			in.Timeline.Leaves = nil
			in.Timeline.Entries = entered(t, in.Key, "09:00")
			// Earlier eligibility cannot establish the next start after this work ends.
			in.Timeline.Moves = []window.PhaseMove{{At: at(t, "09:00"), From: "admitted", To: "planning", Trigger: "gate_opened"}}
			from := at(t, "10:00")
			if row.reopen {
				in.Timeline.Entries = append(in.Timeline.Entries,
					window.Entry{At: at(t, "11:00"), Tree: in.Key, Generation: 2, Reopen: true})
				in.Timeline.Moves = append(in.Timeline.Moves,
					window.PhaseMove{At: at(t, "10:30"), From: "planning", To: "implementing", Trigger: "planner_completed"})
				from = at(t, "11:00")
			}
			if row.fresh {
				in.Timeline.Moves = append(in.Timeline.Moves,
					window.PhaseMove{At: at(t, "11:30"), From: "planning", To: "implementing", Trigger: "planner_completed"})
			}
			w := fixtureWindow(t, 1, in)
			w.From, w.To = from, at(t, "12:00")
			card := Score(w)
			until := w.To
			if row.fresh {
				until = at(t, "11:30")
			}
			if len(card.Incomplete) != 1 || !card.Incomplete[0].From.Equal(from) ||
				!card.Incomplete[0].To.Equal(until) || !card.lacks("waitOnlyForSlot") {
				t.Errorf("borrowed expired entry proof: %+v", card.Incomplete)
			}
			if row.fresh {
				w.From = until
				if got := Score(w); got.WaitOnlyForSlot.Hours != 0.5 || got.lacks("waitOnlyForSlot") {
					t.Errorf("fresh visit entry did not establish capacity waiting: %+v", got)
				}
			}
		})
	}
}

func TestRecordedReadinessGapsRespectIndependentExclusions(t *testing.T) {
	t.Parallel()
	for _, exclusion := range []string{"held slot", "blocked wait", "past review", "slot exemption"} {
		t.Run(exclusion, func(t *testing.T) {
			t.Parallel()
			in := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Planning, "09:00", "10:00"))
			in.Timeline.Segments[0].EndedBy = "turn"
			in.Timeline.Leaves = nil
			switch exclusion {
			case "held slot":
				in.Timeline.Slots = []window.SlotSpan{{Start: at(t, "09:00")}}
			case "blocked wait":
				in.Timeline.Waits = []window.Wait{{Kind: WaitLink, Start: at(t, "10:00")}}
			case "past review":
				in.Timeline.Segments[0].Phase = string(phase.Accepting)
			case "slot exemption":
				in.Timeline.Segments[0].Phase = string(phase.AwaitingChildren)
			}
			w := fixtureWindow(t, 1, in)
			w.From, w.To = at(t, "10:00"), at(t, "12:00")
			w = recordedBy(w, "legion-v20.42.5")
			card := Score(w)
			if card.WaitOnlyForSlot != (Occupancy{}) || card.lacks("waitOnlyForSlot") || len(card.Incomplete) != 0 {
				t.Errorf("an independent exclusion needs no readiness gap or capacity wait: %+v", card)
			}
		})
	}
}

func TestRecordedWorkerlessReadinessNeedsItsOwnPhysicalEvidence(t *testing.T) {
	t.Parallel()
	for _, carried := range []bool{false, true} {
		name := "workerless alone is not evidence"
		if carried {
			name = "carried physical phase establishes the current visit"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := fixtureIssue(t, "ACME-1", "08:00", work(t, phase.Planning, "08:00", "12:00"))
			in.Timeline.Segments[0].Workerless = true
			in.Timeline.Entries = entered(t, in.Key, "08:00")
			if carried {
				in.Timeline.Moves = []window.PhaseMove{{
					At: at(t, "07:00"), From: "admitted", To: "planning",
					RecordedFrom: "admitted", RecordedTo: "planning", Trigger: "gate_opened",
				}}
			}
			w := fixtureWindow(t, 1, in)
			w.From, w.To = at(t, "08:00"), at(t, "10:00")
			card := Score(w)
			if card.lacks("waitOnlyForSlot") == carried {
				t.Errorf("physical proof carried=%v has wrong availability: %+v", carried, card.Incomplete)
			}
			if carried && card.WaitOnlyForSlot != (Occupancy{Average: 1, Max: 1, Hours: 2}) {
				t.Errorf("carried visit lost its known capacity waiting: %+v", card.WaitOnlyForSlot)
			}
			if card.InFlight.Hours != 2 || card.StartedWithoutSlot.Hours != 2 {
				t.Errorf("readiness fabricated workflow-start uncertainty: %+v", card)
			}
		})
	}
}
