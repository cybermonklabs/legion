package sim

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file holds the scorecard of the spec's R4: the measures of one window, with the name
// each of them is read by. A scorecard is read from a run's own work and from a window's record
// with no run (Score), by one code over one timeline (Measure), so a gap between the two is a
// gap of the work and not of two readings.
//
// An average is the integral over the scorecard's span divided by that span, Hours is that
// integral in issue-hours, and Max is the largest count at any instant.

// Causes is every cause of a send-back loop a scorecard counts, in the order the output lists
// them: the five the spec's R4 names, then the two the reader writes for a window whose release
// told red checks and conflicts apart no better (raw.CauseRedChecksOrConflict) and for a
// backward move of another kind. A cause no loop of the window took stands at no rounds.
var Causes = []string{
	raw.CauseReviewChanges, raw.CauseSendBack, raw.CauseConflict, raw.CauseTestFailed, raw.CauseQueueDrop,
	raw.CauseRedChecksOrConflict, raw.CauseOtherBackward,
}

// The words a wait on another issue ends by, which the scorecard counts the waits of each by:
// the words the record itself holds (window's own).
const (
	// EndedByBlockerDone is a blocked_by link whose blocker finished.
	EndedByBlockerDone = window.EndedByBlockerDone
	// EndedByLinkRemoved is a link or a parent link that came off.
	EndedByLinkRemoved = window.EndedByLinkRemoved
	// EndedByChildrenClosed is the last open child of the issue closing.
	EndedByChildrenClosed = window.EndedByChildrenClosed
	// EndedByGateClosed is the design gate of the issue's tree closing.
	EndedByGateClosed = window.EndedByGateClosed
	// EndedByLeftWorkflow is an issue leaving flight or its admitted generation.
	EndedByLeftWorkflow = window.EndedByLeftWorkflow
	// EndedByMovedOn is a children wait whose phase visit advanced.
	EndedByMovedOn = window.EndedByMovedOn
	// EndedByWindowEnd is a wait still standing at the end of the scorecard's span.
	EndedByWindowEnd = window.EndedByWindowEnd
)

// WaitEnders is every word a wait on another issue ends by, in the order the output lists them.
// A word no wait of the window ended by stands at no waits.
var WaitEnders = []string{
	EndedByBlockerDone, EndedByLinkRemoved, EndedByChildrenClosed, EndedByGateClosed,
	EndedByLeftWorkflow, EndedByMovedOn, EndedByWindowEnd,
}

// RemovalCauses is every cause a pull request leaves a merge queue by other than its merge, in
// the order the output lists them: the classes the reader names a removal by (raw.RemovalClass).
var RemovalCauses = []string{
	string(raw.RemovalFailedChecks), string(raw.RemovalConflict), string(raw.RemovalHeadPushed),
	string(raw.RemovalDequeued), string(raw.RemovalUnknown),
}

// removalUnknown is the cause a scorecard counts a removal the record names none for under.
const removalUnknown = string(raw.RemovalUnknown)

// UrgentPriorities is the priorities the wait of urgent work is read for, each apart.
var UrgentPriorities = []string{"P0", "P1"}

// firstDay is the span of a window's first day, which a scorecard of a longer window gives
// apart (Scorecard.FirstDay, assumption 6), and firstDayPrefix what its measures are named by.
const (
	firstDay       = 24 * time.Hour
	firstDayPrefix = "firstDay."
)

// Occupancy is a count of issues over a span: its average over time, its largest value at any
// instant, and its integral in issue-hours.
type Occupancy struct {
	Average float64 `json:"average"`
	Max     int     `json:"max"`
	Hours   float64 `json:"hours"`
}

// LoopRounds is the send-back loops of one cause: how many rounds, and their hours.
type LoopRounds struct {
	Rounds int     `json:"rounds"`
	Hours  float64 `json:"hours"`
}

// WaitHours is the waits on another issue one word ended: how many, and their hours.
type WaitHours struct {
	Count int     `json:"count"`
	Hours float64 `json:"hours"`
}

// WaitMinutes is one wait over the work that made it: the median and the 90th percentile
// (nearest rank) of their minutes, and how many are cut, counted to the end of the run.
type WaitMinutes struct {
	MedianMinutes float64 `json:"medianMinutes"`
	P90Minutes    float64 `json:"p90Minutes"`
	Cut           int     `json:"cut"`
}

// LineWait is the time work waited in the admission line: before a first start and before a
// return of work that had already run (R5's "the waits in the admission line").
type LineWait struct {
	FirstStart WaitMinutes `json:"firstStart"`
	Return     WaitMinutes `json:"return"`
}

// UrgentWait is the wait of the urgent work of one priority: how many issues count in it, and
// their waits from the moment each reached the line to its first slot and to its done.
type UrgentWait struct {
	Issues    int         `json:"issues"`
	FirstSlot WaitMinutes `json:"firstSlot"`
	Done      WaitMinutes `json:"done"`
}

// PriorityTaken is the share of the pairs of a holder and an issue that waits for a slot in
// which the holder ranks below the waiting issue, as an average over time, read in each order of
// the line: Rule in the order of the run's own priority rule, which a record's scorecard reads
// as the recorded releases' line; Rank in the recorded releases' line, which bands no priority;
// and PriorityFirst in today's line, banded by the priority admission reads. The last two stand
// side by side so that a window recorded before priority banding is read in both (R4).
type PriorityTaken struct {
	Rule          float64 `json:"rule"`
	Rank          float64 `json:"rank"`
	PriorityFirst float64 `json:"priorityFirst"`
}

// QueueMeasure is one repository's merge queue over a span: the wait from a pull request's entry
// into the queue to its merge and to its removal, the groups the queue built again, and the
// removals by cause.
type QueueMeasure struct {
	ToMerge       WaitMinutes    `json:"toMerge"`
	ToRemoval     WaitMinutes    `json:"toRemoval"`
	RebuiltGroups int            `json:"rebuiltGroups"`
	Removals      map[string]int `json:"removals"`
}

// Scorecard is the measures of the spec's R4 over one window: what a run answers of its own work
// and what a window's record answers with no run.
type Scorecard struct {
	// Source is "run" or "record".
	Source string `json:"source"`
	// R3 is assumption-exposure metadata, not a measure of R4 (MeasuresOf).
	R3 DemandDiagnostic `json:"r3"`
	// Incomplete lists only projections that need unavailable source state. They
	// have no numeric MeasuresOf entry and marshal as null, never a passing zero.
	Incomplete []ProjectionGap `json:"incomplete,omitempty"`
	// ObservedActivity preserves attributable pre-workflow source spans in record
	// and recorded-length output. It is evidence metadata, not a runtime KPI.
	ObservedActivity []ObservedActivity `json:"observedActivity,omitempty"`
	// From and To are the span the measures are read over.
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	// FirstDay is the same measures over the window's first day alone, the day its start state
	// weighs on most (assumption 6); nil for a window of a day or less.
	FirstDay *Scorecard `json:"firstDay,omitempty"`
	// Done is how many issues of the window's project that stood in Legion's line
	// (stoodInLine) reach done in the span, a leave at backlog, triage or icebox being none: at
	// the moment the record shows the issue done (recordedDone), or, in a run that runs its
	// work, at the run's own leave of it. DoneWithoutWork is how many of them stood in flight at
	// no moment of the span: issues no rule moves, whose share of Done a reader sees apart.
	// WorkLeft is how many issues are in flight at the span's end, which assumption 12 asks to
	// be given apart, and NeverStarted how many issues of the window the record never started,
	// which R2's scenario gives its work (assumption 8).
	Done            int `json:"done"`
	DoneWithoutWork int `json:"doneWithoutWork"`
	WorkLeft        int `json:"workLeft"`
	NeverStarted    int `json:"neverStarted"`
	// WaitOnlyForSlot is the started work not past its review whose wait has ended and that
	// waits only for a slot, and StartedWithoutSlot every started issue before its review that
	// holds no slot, its waits on other issues included: R4's two readings, given side by side.
	WaitOnlyForSlot    Occupancy `json:"waitOnlyForSlot"`
	StartedWithoutSlot Occupancy `json:"startedWithoutSlot"`
	// PastReviewHolding and PastReviewNotHolding are the issues past their review that hold a
	// slot and that hold none.
	PastReviewHolding    Occupancy `json:"pastReviewHolding"`
	PastReviewNotHolding Occupancy `json:"pastReviewNotHolding"`
	// InFlight is the issues that have started and are not done.
	InFlight Occupancy `json:"inFlight"`
	// SlotHoursInTurn and SlotHoursNoTurn are the slot-hours held while a worker of the holder
	// is in a turn, and while none is.
	SlotHoursInTurn float64 `json:"slotHoursInTurn"`
	SlotHoursNoTurn float64 `json:"slotHoursNoTurn"`
	// WaitingPodHours is the pod-hours of the issues that wait for a slot with a pod, which
	// assumption 11 asks to be given apart from the slots; nil, null in the JSON, where the
	// span's source cannot give it: a record in which an issue waits for a slot over the span and
	// that observed no pod before the span's end (Timeline.PodsFrom). A zero is a measured zero.
	WaitingPodHours *float64      `json:"waitingPodHours"`
	PriorityTaken   PriorityTaken `json:"priorityTaken"`
	LineWait        LineWait      `json:"lineWait"`
	// Loops is the rounds and hours of the send-back loops by the word of their cause, Waits
	// the count and hours of the waits on another issue by what ended each, Urgent the wait of
	// urgent work by priority, and Queues each repository's merge queue by "owner/repo".
	Loops  map[string]LoopRounds   `json:"loops"`
	Waits  map[string]WaitHours    `json:"waits"`
	Urgent map[string]UrgentWait   `json:"urgent"`
	Queues map[string]QueueMeasure `json:"queues"`
}

// ProjectionGap is the existing unreadable-input condition with its affected
// interval and numeric projections. A settled independent measure remains usable.
type ProjectionGap struct {
	Input    window.UnreadableInput `json:"input"`
	From     time.Time              `json:"from"`
	To       time.Time              `json:"to"`
	Measures []string               `json:"measures"`
}

// ObservedActivity is retained design activity, not executable workflow work.
// Forecasts do not copy these held-out turn or pod lengths.
type ObservedActivity struct {
	Issue string           `json:"issue"`
	Turns []window.Turn    `json:"turns,omitempty"`
	Pods  []window.PodSpan `json:"pods,omitempty"`
}

func (card Scorecard) lacks(name string) bool {
	if strings.HasPrefix(name, firstDayPrefix) {
		return card.FirstDay != nil && card.FirstDay.lacks(strings.TrimPrefix(name, firstDayPrefix))
	}
	for _, gap := range card.Incomplete {
		for _, affected := range gap.Measures {
			if name == affected || strings.HasPrefix(name, affected+".") || strings.HasPrefix(name, affected+"[") {
				return true
			}
		}
	}
	return false
}

// MarshalJSON makes unavailable numeric fields null without changing the Go
// representation of complete scorecards or any measurement definition.
func (card Scorecard) MarshalJSON() ([]byte, error) {
	type plain Scorecard
	if len(card.Incomplete) == 0 {
		return json.Marshal(plain(card))
	}
	data, err := json.Marshal(plain(card))
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	for name, field := range map[string]string{
		"inFlight": "inFlight", "startedWithoutSlot": "startedWithoutSlot",
		"pastReview":      "pastReviewHolding",
		"waitOnlyForSlot": "waitOnlyForSlot", "workLeft": "workLeft",
		"neverStarted": "neverStarted", "doneWithoutWork": "doneWithoutWork",
		"waits":    "waits",
		"lineWait": "lineWait", "priorityTaken": "priorityTaken", "waitingPods": "waitingPodHours",
		"slotHours.inTurn": "slotHoursInTurn", "slotHours.noTurn": "slotHoursNoTurn",
	} {
		if card.lacks(name) {
			fields[field] = json.RawMessage("null")
		}
	}
	if card.lacks("pastReview") {
		fields["pastReviewNotHolding"] = json.RawMessage("null")
	}
	return json.Marshal(fields)
}

// Measured is one number of a scorecard by its name, which is the path of its value in the
// scorecard: inFlight.hours, loops[send_back].rounds, queue[acme/repo-1].rebuiltGroups, and the
// first day's under firstDay.
type Measured struct {
	Name  string  `json:"measure"`
	Value float64 `json:"value"`
}

// MeasureGroups is every measure of the spec's R4 by the name of its group, in the order R4
// names them: the name GroupOf gives each number of a scorecard, and the name an assumption
// gives a direction for (Direction.Measure).
var MeasureGroups = []string{
	"done", "waitOnlyForSlot", "startedWithoutSlot", "pastReview", "lineWait", "priorityTaken",
	"loops", "waits", "slotHours", "urgent", "queue", "firstDay", "waitingPods",
}

// GroupOf is the measure of R4 that the number named name is one of (MeasureGroups): the first
// part of its name, but for the numbers that stand with another measure — the issues done with
// no work, the work left and the issues the record never started, which stand with the issues
// done, and the issues in flight, which stand with the slots — and the first day's own, which
// are the first day's.
func GroupOf(name string) string {
	if strings.HasPrefix(name, firstDayPrefix) {
		return "firstDay"
	}
	group := name
	if at := strings.IndexAny(group, ".["); at >= 0 {
		group = group[:at]
	}
	switch group {
	case "doneWithoutWork", "workLeft", "neverStarted":
		return "done"
	case "inFlight":
		return "slotHours"
	}
	return group
}

// MeasuresOf is every number of card by its name, in a fixed order: what a run's output and a
// record's scorecard are read measure by measure through, and what a run over seeds takes the
// mean, the 95% interval and the standard error of (Summary). A number the card cannot give
// (Scorecard.WaitingPodHours) is not among them.
func MeasuresOf(card Scorecard) []Measured {
	measured := measuresOf(card, "")
	if card.FirstDay != nil {
		measured = append(measured, measuresOf(*card.FirstDay, firstDayPrefix)...)
	}
	return measured
}

// measuresOf is MeasuresOf over card's own numbers, each name under prefix.
func measuresOf(card Scorecard, prefix string) []Measured {
	measured := make([]Measured, 0, 64)
	add := func(name string, value float64) {
		if card.lacks(name) {
			return
		}
		measured = append(measured, Measured{Name: prefix + name, Value: value})
	}
	occupancy := func(name string, o Occupancy) {
		add(name+".average", o.Average)
		add(name+".max", float64(o.Max))
		add(name+".hours", o.Hours)
	}
	minutes := func(name string, w WaitMinutes) {
		add(name+".medianMinutes", w.MedianMinutes)
		add(name+".p90Minutes", w.P90Minutes)
		add(name+".cut", float64(w.Cut))
	}
	add("done", float64(card.Done))
	add("doneWithoutWork", float64(card.DoneWithoutWork))
	add("workLeft", float64(card.WorkLeft))
	add("neverStarted", float64(card.NeverStarted))
	occupancy("waitOnlyForSlot", card.WaitOnlyForSlot)
	occupancy("startedWithoutSlot", card.StartedWithoutSlot)
	occupancy("pastReview.holding", card.PastReviewHolding)
	occupancy("pastReview.notHolding", card.PastReviewNotHolding)
	minutes("lineWait.firstStart", card.LineWait.FirstStart)
	minutes("lineWait.return", card.LineWait.Return)
	add("priorityTaken", card.PriorityTaken.Rule)
	add("priorityTaken.rank", card.PriorityTaken.Rank)
	add("priorityTaken.priorityFirst", card.PriorityTaken.PriorityFirst)
	for _, cause := range namesOf(card.Loops, Causes) {
		add(fmt.Sprintf("loops[%s].rounds", cause), float64(card.Loops[cause].Rounds))
		add(fmt.Sprintf("loops[%s].hours", cause), card.Loops[cause].Hours)
	}
	for _, word := range namesOf(card.Waits, WaitEnders) {
		add(fmt.Sprintf("waits[%s].count", word), float64(card.Waits[word].Count))
		add(fmt.Sprintf("waits[%s].hours", word), card.Waits[word].Hours)
	}
	add("slotHours.inTurn", card.SlotHoursInTurn)
	add("slotHours.noTurn", card.SlotHoursNoTurn)
	occupancy("inFlight", card.InFlight)
	for _, priority := range namesOf(card.Urgent, UrgentPriorities) {
		urgent := card.Urgent[priority]
		add(fmt.Sprintf("urgent.%s.issues", priority), float64(urgent.Issues))
		minutes(fmt.Sprintf("urgent.%s.firstSlot", priority), urgent.FirstSlot)
		minutes(fmt.Sprintf("urgent.%s.done", priority), urgent.Done)
	}
	for _, repo := range slices.Sorted(maps.Keys(card.Queues)) {
		queue := card.Queues[repo]
		minutes(fmt.Sprintf("queue[%s].toMerge", repo), queue.ToMerge)
		minutes(fmt.Sprintf("queue[%s].toRemoval", repo), queue.ToRemoval)
		add(fmt.Sprintf("queue[%s].rebuiltGroups", repo), float64(queue.RebuiltGroups))
		for _, cause := range namesOf(queue.Removals, RemovalCauses) {
			add(fmt.Sprintf("queue[%s].removals[%s]", repo, cause), float64(queue.Removals[cause]))
		}
	}
	if card.WaitingPodHours != nil {
		add("waitingPods.hours", *card.WaitingPodHours)
	}
	return measured
}

// namesOf is the keys a map of measures is read in: the vocabulary first, in its own order,
// whether the map holds each of them or not, and then every other key of the map in order, so
// that a scorecard names each kind of the vocabulary even where the window holds none of it.
func namesOf[V any](held map[string]V, vocabulary []string) []string {
	names := slices.Clone(vocabulary)
	for _, name := range slices.Sorted(maps.Keys(held)) {
		if !slices.Contains(vocabulary, name) {
			names = append(names, name)
		}
	}
	return names
}
