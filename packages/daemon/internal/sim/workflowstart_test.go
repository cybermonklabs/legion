package sim

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

func TestFilingsStayInsideTheirRecordedGenerationAndLifecycle(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		filing string
		reopen bool
	}{
		{name: "before first work", filing: "09:30"},
		{name: "after a closed lifecycle", filing: "11:30"},
		{name: "in a new generation with no work", filing: "12:30", reopen: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			parent := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Planning, "10:00", "11:00"))
			parent.Timeline.Entries = entered(t, parent.Key, "09:00")
			if row.reopen {
				parent.Timeline.Entries = append(parent.Timeline.Entries, window.Entry{At: at(t, "12:00"), Tree: parent.Key, Generation: 2, Reopen: true})
			}
			parent.Holds = []window.HoldSpan{{Start: at(t, "09:00"), End: at(t, "10:30")}}
			parent.Children = []window.ChildFiling{{Child: "ACME-2", At: at(t, row.filing)}}
			child := fixtureIssue(t, "ACME-2", row.filing, work(t, phase.Planning, row.filing, at(t, row.filing).Add(10*time.Minute).Format("15:04")))
			w := fixtureWindow(t, 2, parent, child)
			got := runFixture(t, w, Options{Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival"})
			if !got.Issues[child.Key].FirstStart.Equal(at(t, row.filing)) {
				t.Errorf("independent filing moved: %+v", got.Issues[child.Key])
			}
		})
	}
}

func TestAFilingUsesTheFirstStartOfItsRunNotALaterPiece(t *testing.T) {
	t.Parallel()
	parent := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "10:00", "10:30"), work(t, phase.Implementing, "11:00", "12:00"))
	parent.Timeline.Entries = entered(t, parent.Key, "10:00")
	parent.Holds = []window.HoldSpan{{Start: at(t, "10:00"), End: at(t, "10:30")}}
	parent.Children = []window.ChildFiling{{Child: "ACME-2", At: at(t, "11:15")}}
	child := fixtureIssue(t, "ACME-2", "11:20", work(t, phase.Planning, "11:20", "11:30"))
	got := runFixture(t, fixtureWindow(t, 2, parent, child), Options{Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival"})
	if !got.Issues[child.Key].FirstStart.Equal(at(t, "11:50")) {
		t.Errorf("filing lost its 75-minute run offset or child's five-minute arrival offset: %+v", got.Issues[child.Key])
	}
}

func TestUnknownWorkflowHistorySuppressesOnlyDependentReadings(t *testing.T) {
	t.Parallel()
	root := fixtureIssue(t, "ACME-1", "09:00")
	root.Timeline.Entries = entered(t, root.Key, "09:00")
	root.Timeline.Workflow = []window.WorkflowSpan{{From: at(t, "10:00"), To: at(t, "12:00"), Generation: 1, State: window.WorkflowUnknown, Field: "lifecycle.OpenUnderWorkflow", Phase: string(phase.Admitted)}}
	// A closed gate independently proves that this root is never slot-only.
	root.Gates = []window.GateEvent{{At: at(t, "09:00"), Kind: "registered", Step: "spec", Artifact: "design", Version: 1}}
	valid := fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "10:30"))
	// The record and the cap-rule run both hold ACME-2's slot while it plans.
	valid.Timeline.Slots = []window.SlotSpan{{Start: at(t, "10:00"), End: at(t, "10:30")}}
	w := fixtureWindow(t, 2, root, valid)
	w.To = at(t, "12:00")
	for _, card := range []Scorecard{Score(w), runFixture(t, w, Options{Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival"}).Scorecard} {
		if len(card.Incomplete) == 0 {
			t.Fatal("unknown lifecycle produced a complete scorecard")
		}
		for _, value := range MeasuresOf(card) {
			if strings.HasPrefix(value.Name, "startedWithoutSlot.") || strings.HasPrefix(value.Name, "inFlight.") || value.Name == "neverStarted" {
				t.Errorf("unknown startedness emitted numeric %s", value.Name)
			}
		}
		if !slices.ContainsFunc(MeasuresOf(card), func(value Measured) bool { return value.Name == "waitOnlyForSlot.hours" && value.Value == 0 }) || card.Done != 1 {
			t.Errorf("independently settled readings disappeared: %+v", card)
		}
		if !slices.ContainsFunc(MeasuresOf(card), func(value Measured) bool { return value.Name == "slotHours.noTurn" && value.Value == 0.5 }) {
			t.Errorf("%s lost the known issue's half-hour of held-slot accounting: %g", card.Source, card.SlotHoursNoTurn)
		}
		encoded, err := json.Marshal(card)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(encoded), `"startedWithoutSlot":null`) {
			t.Errorf("unknown numeric JSON is not null: %s", encoded)
		}
	}
}

func TestAdmissionRefusesOnlyTheUnknownLifecycleItActuallyNeeds(t *testing.T) {
	t.Parallel()
	root := fixtureIssue(t, "ACME-1", "09:00")
	root.Timeline.Entries = entered(t, root.Key, "09:00")
	root.Timeline.Workflow = []window.WorkflowSpan{{From: at(t, "09:00"), Generation: 1, State: window.WorkflowUnknown, Field: "lifecycle.OpenUnderWorkflow"}}
	root.Gates = openedGate(t, "09:00")
	child := fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "10:30"))
	child.Timeline.Entries = []window.Entry{{At: at(t, "10:00"), Tree: root.Key, Generation: 1}}
	_, err := Run(fixtureWindow(t, 2, root, child), Options{Admission: "main+cap=2", Merge: "recorded", Priority: "rank"})
	if err == nil || !strings.Contains(err.Error(), "lifecycle.OpenUnderWorkflow") || !strings.Contains(err.Error(), root.Key) {
		t.Errorf("admission needing an unknown tree returned %v", err)
	}
}

func TestPreWorkflowActivityIsRetainedWithoutForecastLengthLeakage(t *testing.T) {
	t.Parallel()
	root := fixtureIssue(t, "ACME-1", "09:00")
	root.Timeline.Workflow = []window.WorkflowSpan{{From: at(t, "09:00"), State: window.WorkflowPreStart, Generation: 1}}
	root.Timeline.Turns = []window.Turn{{Role: "architect", Generation: 1, Start: at(t, "10:00"), End: at(t, "10:15")}}
	root.Timeline.Pods = []window.PodSpan{{Pod: "observed", Start: at(t, "10:00"), End: at(t, "10:30")}}
	w := fixtureWindow(t, 1, root)
	for _, card := range []Scorecard{Score(w), runFixture(t, w, Options{Admission: "main+cap=1", Merge: "recorded", Priority: "rank"}).Scorecard} {
		if len(card.ObservedActivity) != 1 || len(card.ObservedActivity[0].Turns) != 1 || len(card.ObservedActivity[0].Pods) != 1 {
			t.Errorf("observed pre-workflow costs lost their attributable source spans: %+v", card.ObservedActivity)
		}
		if len(card.ObservedActivity) == 1 && len(card.ObservedActivity[0].Turns) == 1 && len(card.ObservedActivity[0].Pods) == 1 {
			activity := card.ObservedActivity[0]
			if activity.Turns[0].End.Sub(activity.Turns[0].Start) != 15*time.Minute ||
				activity.Pods[0].End.Sub(activity.Pods[0].Start) != 30*time.Minute {
				t.Errorf("the reference lost observed turn or pod cost duration: %+v", activity)
			}
		}
		if card.InFlight.Hours != 0 || card.SlotHoursInTurn != 0 || card.SlotHoursNoTurn != 0 || card.WaitOnlyForSlot.Hours != 0 {
			t.Errorf("design activity became workflow or held-slot time: %+v", card)
		}
	}
	forecast := runFixture(t, w, Options{Admission: "main+cap=1", Merge: "recorded", Priority: "rank", Lengths: drawnLengths{}})
	if len(forecast.Scorecard.ObservedActivity) != 0 {
		t.Errorf("forecast imported held-out observed lengths: %+v", forecast.Scorecard.ObservedActivity)
	}
	root.Timeline.Turns[0].End = at(t, "11:00")
	root.Timeline.Pods[0].End = at(t, "11:30")
	changed := runFixture(t, w, Options{Admission: "main+cap=1", Merge: "recorded", Priority: "rank", Lengths: drawnLengths{}})
	if !slices.Equal(MeasuresOf(forecast.Scorecard), MeasuresOf(changed.Scorecard)) ||
		len(changed.Scorecard.ObservedActivity) != 0 || len(changed.Scorecard.Incomplete) != 0 {
		t.Error("held-out design lengths changed a forecast or made an independent required cost incomplete")
	}
}

func TestUnknownStartednessCannotSupplyASlowdownBaseline(t *testing.T) {
	t.Parallel()
	root := fixtureIssue(t, "ACME-1", "09:00")
	root.Timeline.Entries = entered(t, root.Key, "09:00")
	root.Timeline.Workflow = []window.WorkflowSpan{{From: at(t, "09:00"), Generation: 1, State: window.WorkflowUnknown, Field: "workflow-run start"}}
	valid := fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "10:30"))
	_, err := Run(fixtureWindow(t, 2, root, valid), Options{Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival", Slowdown: 2})
	if err == nil || !strings.Contains(err.Error(), "workflow-run start") {
		t.Errorf("a slowdown used an unknown flight count as zero: %v", err)
	}
}

func TestAnIncompleteSeedIsNotAZeroValuedSeedInTheSummary(t *testing.T) {
	t.Parallel()
	complete := Scorecard{From: at(t, "08:00"), To: at(t, "12:00"), InFlight: Occupancy{Hours: 4}}
	incomplete := complete
	incomplete.Incomplete = []ProjectionGap{{Input: window.UnreadableInput{Kind: "workflow-start", Subject: "ACME-1"}, From: at(t, "09:00"), To: at(t, "12:00"), Measures: []string{"inFlight"}}}
	for _, summary := range summarise([]Scorecard{complete, incomplete}) {
		if strings.HasPrefix(summary.Measure, "inFlight.") {
			t.Errorf("a summary treated an incomplete seed as a numeric sample: %+v", summary)
		}
	}
}

func TestACarriedRunKeepsItsFilingAnchorAcrossRules(t *testing.T) {
	t.Parallel()
	for _, admission := range []string{"test-cap+cap=2", "legion-v20.42.5+cap=2", "main+cap=2"} {
		t.Run(admission, func(t *testing.T) {
			t.Parallel()
			parent := fixtureIssue(t, "ACME-1", "07:00", work(t, phase.Planning, "07:00", "07:30"), work(t, phase.Implementing, "10:00", "11:00"))
			parent.Timeline.Entries = entered(t, parent.Key, "07:00")
			parent.Timeline.Slots = []window.SlotSpan{{Start: at(t, "07:00")}}
			parent.Gates = openedGate(t, "06:00")
			parent.Children = []window.ChildFiling{{Child: "ACME-2", At: at(t, "08:30")}}
			child := fixtureIssue(t, "ACME-2", "08:35", work(t, phase.Planning, "08:35", "08:45"))
			got := runFixture(t, fixtureWindow(t, 2, parent, child), Options{Admission: admission, Merge: "recorded", Priority: "rank"})
			if !got.Issues[parent.Key].FirstStart.IsZero() || !got.Issues[child.Key].FirstStart.Equal(at(t, "08:35")) {
				t.Errorf("a carried start or its filing anchor moved: parent=%+v child=%+v", got.Issues[parent.Key], got.Issues[child.Key])
			}
		})
	}
}

func TestANoWorkGenerationKeepsEveryFilingIndependentAcrossGateChanges(t *testing.T) {
	t.Parallel()
	parent := fixtureIssue(t, "ACME-1", "08:00", work(t, phase.Planning, "08:00", "09:00"))
	parent.Timeline.Entries = []window.Entry{
		{At: at(t, "08:00"), Tree: parent.Key, Generation: 3},
		{At: at(t, "10:00"), Tree: parent.Key, Generation: 4, Reopen: true},
	}
	parent.Timeline.Slots = []window.SlotSpan{{Start: at(t, "08:00"), End: at(t, "09:00")}}
	parent.Holds = []window.HoldSpan{{Start: at(t, "08:00"), End: at(t, "09:00")}}
	parent.Status = append(parent.Status, window.StatusAt{At: at(t, "09:00"), Status: "done"}, window.StatusAt{At: at(t, "10:00"), Status: "todo"})
	parent.Timeline.Workflow = []window.WorkflowSpan{
		{From: at(t, "10:00"), To: at(t, "11:00"), Generation: 4, State: window.WorkflowPreStart, Phase: string(phase.Admitted)},
		{From: at(t, "11:00"), Generation: 4, State: window.WorkflowUnknown, Phase: string(phase.Admitted), Field: "lifecycle.OpenUnderWorkflow"},
	}
	parent.Gates = append(openedGate(t, "08:00"),
		window.GateEvent{At: at(t, "10:00"), Kind: "registered", Step: "spec", Artifact: "new-design", Version: 1},
		window.GateEvent{At: at(t, "11:00"), Kind: "opened", Artifact: "new-design", Version: 1},
		window.GateEvent{At: at(t, "12:00"), Kind: "closed", Artifact: "new-design", Version: 2},
		window.GateEvent{At: at(t, "13:00"), Kind: "opened", Artifact: "new-design", Version: 3},
		window.GateEvent{At: at(t, "14:00"), Kind: "closed", Artifact: "new-design", Version: 4})
	parent.Timeline.Waits = []window.Wait{
		{Kind: WaitChildren, Start: at(t, "11:00"), End: at(t, "12:00"), Told: true},
		{Kind: WaitChildren, Start: at(t, "13:00"), End: at(t, "14:00")},
	}
	// Nine filings precede the ran transition; five follow it. The old stage's
	// simulated start moves by an hour, but none of this generation's filings may.
	clocks := []string{"10:01", "10:03", "10:05", "10:07", "10:09", "10:11", "10:13", "10:15", "10:17", "11:10", "11:20", "12:10", "13:10", "14:10"}
	issues := []*window.Issue{parent}
	blocker := fixtureIssue(t, "ACME-99", "10:00")
	blocker.Parents = []window.ParentLink{{Parent: parent.Key, From: at(t, "10:00")}}
	blocker.Timeline.Entries = []window.Entry{{At: at(t, "10:00"), Tree: parent.Key, Generation: 4}}
	issues = append(issues, blocker)
	for place, clock := range clocks {
		key := fmt.Sprintf("ACME-%d", place+2)
		ends := at(t, clock).Add(time.Minute).Format("15:04")
		child := fixtureIssue(t, key, clock, work(t, phase.Planning, clock, ends))
		child.Timeline.Entries = entered(t, key, clock)
		child.Timeline.Slots = []window.SlotSpan{{Start: at(t, clock), End: at(t, ends)}}
		child.Parents = []window.ParentLink{{Parent: parent.Key, From: at(t, clock)}}
		parent.Children = append(parent.Children, window.ChildFiling{Child: key, At: at(t, clock)})
		issues = append(issues, child)
	}
	w := fixtureWindow(t, 32, issues...)
	got := runFixture(t, w, Options{Admission: "main+cap=32", Merge: "recorded", Priority: "rank"})
	for place, clock := range clocks {
		key := fmt.Sprintf("ACME-%d", place+2)
		if !got.Issues[key].FirstStart.Equal(at(t, clock)) {
			t.Errorf("%s borrowed the closed generation's moving anchor: %+v", key, got.Issues[key])
		}
	}
	for _, card := range []Scorecard{Score(w), got.Scorecard} {
		values := MeasuresOf(card)
		if !slices.ContainsFunc(values, func(value Measured) bool { return value.Name == "waitOnlyForSlot.hours" && value.Value == 0 }) {
			t.Error("per-instant gate/children blockers did not preserve the settled capacity-only zero")
		}
		if slices.ContainsFunc(values, func(value Measured) bool { return strings.HasPrefix(value.Name, "startedWithoutSlot.") }) {
			t.Error("unknown lifecycle produced a numeric broader startedness reading")
		}
	}
}

func TestAFilingCannotUseALaterPieceWhenTheFirstRunStartIsUnestablished(t *testing.T) {
	t.Parallel()
	parent := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Planning, "10:00", "10:30"))
	parent.Timeline.Entries = entered(t, parent.Key, "09:00")
	parent.Timeline.Workflow = []window.WorkflowSpan{
		{From: at(t, "09:00"), To: at(t, "10:00"), Generation: 1, State: window.WorkflowUnknown, Field: "workflow-run start"},
		{From: at(t, "10:00"), To: at(t, "10:30"), Generation: 1, State: window.WorkflowAnchorUnknown, Field: "first workflow-run start anchor"},
	}
	parent.Children = []window.ChildFiling{{Child: "ACME-2", At: at(t, "10:15")}}
	parent.Holds = []window.HoldSpan{{Start: at(t, "09:00"), End: at(t, "11:00")}}
	child := fixtureIssue(t, "ACME-2", "10:15", work(t, phase.Planning, "10:15", "10:25"))
	_, err := Run(fixtureWindow(t, 2, parent, child), Options{Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival"})
	if err == nil || !strings.Contains(err.Error(), "filing-anchor") || !strings.Contains(err.Error(), "first workflow-run start") {
		t.Errorf("a later retained phase supplied a convenient first-run anchor: %v", err)
	}
}

func TestAnUnestablishedRunAnchorCannotBecomeAFreshAdmission(t *testing.T) {
	t.Parallel()
	in := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Planning, "10:00", "10:30"))
	in.Timeline.Entries = entered(t, in.Key, "09:00")
	in.Timeline.Workflow = []window.WorkflowSpan{{From: at(t, "10:00"), To: at(t, "10:30"), Generation: 1,
		State: window.WorkflowAnchorUnknown, Field: "first workflow-run start anchor"}}
	in.Holds = []window.HoldSpan{{Start: at(t, "09:00"), End: at(t, "11:00")}}
	_, err := Run(fixtureWindow(t, 2, in), Options{Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival"})
	if err == nil || !strings.Contains(err.Error(), "first workflow-run start anchor") {
		t.Errorf("an unestablished earlier run was treated as a fresh numeric admission: %v", err)
	}
}

func TestUnmappedGateHistoryCannotProveACapacityOnlyZero(t *testing.T) {
	t.Parallel()
	root := fixtureIssue(t, "ACME-1", "09:00")
	root.Timeline.Entries = entered(t, root.Key, "09:00")
	root.Timeline.Workflow = []window.WorkflowSpan{{From: at(t, "10:00"), Generation: 1,
		State: window.WorkflowUnknown, Phase: string(phase.Admitted), Field: "lifecycle.OpenUnderWorkflow"}}
	root.Gates = []window.GateEvent{{At: at(t, "10:00"), Kind: "opened", Artifact: "missing-registration", Version: 1}}
	child := fixtureIssue(t, "ACME-2", "10:15", work(t, phase.Planning, "10:15", "10:30"))
	child.Timeline.Entries = []window.Entry{{At: at(t, "10:15"), Tree: root.Key, Generation: 1}}
	w := fixtureWindow(t, 2, root, child)
	for _, value := range MeasuresOf(Score(w)) {
		if strings.HasPrefix(value.Name, "waitOnlyForSlot.") {
			t.Errorf("an unestablished gate was used as a positive closed-gate proof: %+v", value)
		}
	}
	_, err := Run(w, Options{Admission: "main+cap=2", Merge: "recorded", Priority: "rank"})
	if err == nil || !strings.Contains(err.Error(), "lifecycle.OpenUnderWorkflow") {
		t.Errorf("an unestablished gate suppressed the admission's missing lifecycle state: %v", err)
	}
}

func TestObservedActivityIsClippedToEachScorecardSpan(t *testing.T) {
	t.Parallel()
	root := fixtureIssue(t, "ACME-1", "08:00")
	later := fixtureIssue(t, "ACME-2", "08:00")
	w := fixtureWindow(t, 1, root, later)
	w.To = w.From.Add(48 * time.Hour)
	cut := w.From.Add(24 * time.Hour)
	root.Timeline.Workflow = []window.WorkflowSpan{{From: w.From, Generation: 1, State: window.WorkflowPreStart}}
	root.Timeline.Turns = []window.Turn{
		{Role: "architect", Generation: 1, Start: w.From.Add(23 * time.Hour), End: w.From.Add(25 * time.Hour)},
		{Role: "architect", Generation: 1, Start: w.From.Add(27 * time.Hour), End: w.From.Add(28 * time.Hour)},
	}
	root.Timeline.Pods = []window.PodSpan{
		{Pod: "crossing", Start: w.From.Add(22 * time.Hour), End: w.From.Add(26 * time.Hour)},
		{Pod: "later", Start: w.From.Add(27 * time.Hour), End: w.From.Add(30 * time.Hour)},
	}
	later.Timeline.Workflow = []window.WorkflowSpan{{From: w.From, Generation: 1, State: window.WorkflowPreStart}}
	later.Timeline.Turns = []window.Turn{{Role: "architect", Generation: 1, Start: w.From.Add(26 * time.Hour), End: w.From.Add(27 * time.Hour)}}
	later.Timeline.Pods = []window.PodSpan{{Pod: "second-day-only", Start: w.From.Add(26 * time.Hour), End: w.From.Add(28 * time.Hour)}}
	for _, card := range []Scorecard{Score(w), runFixture(t, w, Options{Admission: "main+cap=1", Merge: "recorded", Priority: "rank"}).Scorecard} {
		if card.FirstDay == nil {
			t.Fatalf("%s has no first-day scorecard", card.Source)
		}
		if len(card.ObservedActivity) != 2 || card.ObservedActivity[0].Issue != root.Key {
			t.Fatalf("%s lost full-window activity: %+v", card.Source, card.ObservedActivity)
		}
		full := card.ObservedActivity[0]
		if len(full.Turns) != 2 || len(full.Pods) != 2 {
			t.Fatalf("%s lost activity from either day: %+v", card.Source, full)
		}
		if !full.Turns[0].End.Equal(w.From.Add(25*time.Hour)) || !full.Turns[1].End.Equal(w.From.Add(28*time.Hour)) ||
			!full.Pods[0].End.Equal(w.From.Add(26*time.Hour)) || !full.Pods[1].End.Equal(w.From.Add(30*time.Hour)) {
			t.Errorf("%s clipped the full-window activity to the first day: %+v", card.Source, full)
		}
		day := card.FirstDay.ObservedActivity
		if len(day) != 1 || day[0].Issue != root.Key || len(day[0].Turns) != 1 || len(day[0].Pods) != 1 {
			t.Fatalf("%s retained second-day-only activity in the first day: %+v", card.Source, day)
		}
		if !day[0].Turns[0].Start.Equal(w.From.Add(23*time.Hour)) || !day[0].Turns[0].End.Equal(cut) ||
			!day[0].Pods[0].Start.Equal(w.From.Add(22*time.Hour)) || !day[0].Pods[0].End.Equal(cut) {
			t.Errorf("%s did not clip the crossing activity at the first-day boundary: %+v", card.Source, day)
		}
	}
}

func TestALaterMappedClosureSettlesAnUnmappedOpening(t *testing.T) {
	t.Parallel()
	opening := window.GateEvent{At: at(t, "10:00"), Kind: "opened", Artifact: "missing-registration", Version: 1}
	earlier := window.GateEvent{At: at(t, "09:00"), Kind: "registered", Step: "spec", Artifact: "earlier", Version: 1}
	earlierOpened := window.GateEvent{At: at(t, "09:30"), Kind: "opened", Artifact: "earlier", Version: 1}
	closedBefore := window.GateEvent{At: at(t, "09:45"), Kind: "closed", Artifact: "earlier", Version: 1}
	closedAfter := closedBefore
	closedAfter.At = at(t, "10:30")
	later := window.GateEvent{At: at(t, "10:15"), Kind: "registered", Step: "spec", Artifact: "later", Version: 1}
	sameInstant := later
	sameInstant.At = opening.At
	criteria := later
	criteria.Step = "criteria"
	for _, row := range []struct {
		name     string
		gates    []window.GateEvent
		steps    []string
		unmapped bool
	}{
		{name: "an earlier registration proves nothing after the opening", gates: []window.GateEvent{earlier, opening}, unmapped: true},
		{name: "a mapped closing before the opening proves nothing after it", gates: []window.GateEvent{earlier, earlierOpened, closedBefore, opening}, unmapped: true},
		{name: "a later mapped closing of an earlier row proves closure", gates: []window.GateEvent{earlier, earlierOpened, opening, closedAfter}},
		{name: "a later required registration proves closure", gates: []window.GateEvent{opening, later}},
		{name: "a required registration at the opening instant proves closure", gates: []window.GateEvent{opening, sameInstant}},
		{name: "an unrequired registration proves nothing", gates: []window.GateEvent{opening, criteria}, steps: []string{"spec"}, unmapped: true},
		{name: "one closed required step holds a conjunctive gate", gates: []window.GateEvent{opening, criteria}, steps: []string{"spec", "criteria"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := fixtureIssue(t, "ACME-1", "09:00")
			root.Timeline.Entries = entered(t, root.Key, "09:00")
			root.Timeline.Workflow = []window.WorkflowSpan{{From: opening.At, Generation: 1,
				State: window.WorkflowUnknown, Phase: string(phase.Admitted), Field: "lifecycle.OpenUnderWorkflow"}}
			root.Gates = row.gates
			w := fixtureWindow(t, 1, root)
			w.From, w.To, w.GateSteps = at(t, "11:00"), at(t, "12:00"), row.steps
			gate := gateAt(root, w.GateSteps, false, w.From)
			if gate.open || gate.unmapped != row.unmapped {
				t.Errorf("gate = %+v; want closed with unmapped=%v", gate, row.unmapped)
			}
			settled := slices.ContainsFunc(MeasuresOf(Score(w)), func(value Measured) bool {
				return value.Name == "waitOnlyForSlot.hours" && value.Value == 0
			})
			if settled == row.unmapped {
				t.Errorf("capacity-only zero settled=%v; want %v", settled, !row.unmapped)
			}
		})
	}
}

func TestRecordedTurnsOutsideFlightDoNotCountAsSlotHoursInTurn(t *testing.T) {
	t.Parallel()
	in := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Planning, "10:00", "10:30"))
	in.Timeline.Slots = []window.SlotSpan{{Start: at(t, "10:00"), End: at(t, "11:00")}}
	in.Timeline.Turns = []window.Turn{{Role: "planner", Start: at(t, "10:30"), End: at(t, "11:00")}}
	w := fixtureWindow(t, 1, in)
	w.From, w.To = at(t, "09:00"), at(t, "12:00")
	card := Score(w)
	if card.InFlight.Hours != 0.5 || card.SlotHoursInTurn != 0 || card.SlotHoursNoTurn != 1 {
		t.Errorf("a turn outside flight changed held-slot accounting: %+v", card)
	}
}
