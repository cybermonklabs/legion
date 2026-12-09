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

// A turn's generation is its claim's, the count of the claim's launches, and not the run's: a turn
// of the claim's seventh launch inside a generation-1 pre-workflow span is that span's observed
// activity, kept at its recorded length.
func TestPreWorkflowActivityKeepsATurnOfALaterLaunchOfItsClaim(t *testing.T) {
	t.Parallel()
	root := fixtureIssue(t, "ACME-1", "09:00")
	root.Timeline.Workflow = []window.WorkflowSpan{{From: at(t, "09:00"), State: window.WorkflowPreStart, Generation: 1}}
	root.Timeline.Turns = []window.Turn{{Role: "architect", Generation: 7, Start: at(t, "10:00"), End: at(t, "10:15")}}
	activity := Score(fixtureWindow(t, 1, root)).ObservedActivity
	if len(activity) != 1 || len(activity[0].Turns) != 1 || activity[0].Turns[0].End.Sub(activity[0].Turns[0].Start) != 15*time.Minute {
		t.Errorf("a turn of the claim's seventh launch lost its pre-workflow span: %+v", activity)
	}
}

// A turn belongs to the run that holds its start, the stretch from an entry that opens a
// generation to the next such entry, and is that run's observed activity alone, clipped to its
// pre-workflow or unknown history: a turn that crosses a reopen is kept once, up to the reopen, in
// the run it started in, and a turn that starts at the reopen is the reopened run's alone.
func TestObservedActivityKeepsATurnOnlyInTheRunItsStartFallsIn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                       string
		start, end, keptAt, keptTo string
	}{
		{name: "a turn that crosses the reopen", start: "09:55", end: "10:05", keptAt: "09:55", keptTo: "10:00"},
		{name: "a turn that starts at the reopen", start: "10:00", end: "10:05", keptAt: "10:00", keptTo: "10:05"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := fixtureIssue(t, "ACME-1", "09:00")
			root.Timeline.Entries = []window.Entry{
				{At: at(t, "09:00"), Tree: root.Key, Generation: 1},
				{At: at(t, "10:00"), Tree: root.Key, Generation: 2, Reopen: true},
			}
			root.Timeline.Workflow = []window.WorkflowSpan{
				{From: at(t, "09:00"), To: at(t, "10:00"), Generation: 1, State: window.WorkflowUnknown, Field: "workflow-run start"},
				{From: at(t, "10:00"), To: at(t, "11:00"), Generation: 2, State: window.WorkflowPreStart, Phase: string(phase.Admitted)},
			}
			root.Timeline.Turns = []window.Turn{{Role: "architect", Generation: 1, Start: at(t, row.start), End: at(t, row.end)}}
			activity := Score(fixtureWindow(t, 1, root)).ObservedActivity
			if len(activity) != 1 || len(activity[0].Turns) != 1 ||
				!activity[0].Turns[0].Start.Equal(at(t, row.keptAt)) || !activity[0].Turns[0].End.Equal(at(t, row.keptTo)) {
				t.Errorf("observed activity = %+v; want the turn %s-%s kept once, as %s-%s",
					activity, row.start, row.end, row.keptAt, row.keptTo)
			}
		})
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

func TestUnknownWorkflowWaitsAreUnavailableAcrossNumericConsumers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		children bool
	}{
		{name: "link wait"},
		{name: "children wait", children: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := fixtureIssue(t, "ACME-1", "09:00")
			root.Timeline.Entries = entered(t, root.Key, "09:00")
			root.Timeline.Workflow = []window.WorkflowSpan{{
				From: at(t, "10:00"), To: at(t, "12:00"), Generation: 1,
				State: window.WorkflowUnknown, Field: "lifecycle.OpenUnderWorkflow", Phase: string(phase.Admitted),
			}}
			// A closed gate settles capacity-only waiting while waits remain unestablished.
			root.Gates = []window.GateEvent{{At: at(t, "09:00"), Kind: "registered", Step: "spec", Artifact: "design", Version: 1}}
			peer := waitFactIssue(t, "ACME-3", "11:00")
			if row.children {
				peer.Parents = []window.ParentLink{{Parent: root.Key, From: at(t, "10:00")}}
				root.Children = []window.ChildFiling{{Child: peer.Key, At: at(t, "10:00")}}
				root.Timeline.Waits = []window.Wait{{
					Kind: WaitChildren, Start: at(t, "10:00"), End: at(t, "11:00"),
					EndedBy: EndedByChildrenClosed, On: []string{peer.Key},
				}}
			} else {
				root.BlockedBy = []window.BlockLink{{Blocker: peer.Key, From: at(t, "10:00")}}
				root.Timeline.Waits = []window.Wait{{
					Kind: WaitLink, Start: at(t, "10:00"), End: at(t, "11:00"),
					EndedBy: EndedByBlockerDone, On: []string{peer.Key},
				}}
			}
			valid := fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "10:30"))
			valid.Timeline.Slots = []window.SlotSpan{{Start: at(t, "10:00"), End: at(t, "10:30")}}
			w := fixtureWindow(t, 2, root, valid, peer)
			w.To = at(t, "12:00")

			report, err := RunSeeds(w, Options{
				Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival", Seeds: []uint64{1, 2},
			})
			if err != nil {
				t.Fatalf("RunSeeds: %v", err)
			}
			for _, card := range []Scorecard{Score(w), report.Scorecard} {
				if len(card.Incomplete) == 0 {
					t.Fatalf("%s produced a complete scorecard for unknown waits", card.Source)
				}
				encoded, err := json.Marshal(card)
				if err != nil {
					t.Fatal(err)
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(encoded, &fields); err != nil {
					t.Fatal(err)
				}
				if string(fields["waits"]) != "null" || string(fields["done"]) != "1" {
					t.Errorf("%s JSON waits=%s done=%s; want waits=null done=1", card.Source, fields["waits"], fields["done"])
				}
				measured := map[string]float64{}
				for _, value := range MeasuresOf(card) {
					if strings.HasPrefix(value.Name, "waits[") {
						t.Errorf("%s emitted numeric wait measure %s=%g", card.Source, value.Name, value.Value)
					}
					measured[value.Name] = value.Value
				}
				for _, want := range []Measured{
					{Name: "done", Value: 1},
					{Name: "slotHours.noTurn", Value: 0.5},
					{Name: "waitOnlyForSlot.hours", Value: 0},
				} {
					if got, ok := measured[want.Name]; !ok || got != want.Value {
						t.Errorf("%s lost independently established %s: ok=%v got=%g want=%g", card.Source, want.Name, ok, got, want.Value)
					}
				}
			}

			complete := Scorecard{
				From: w.From, To: w.To, Done: 1, SlotHoursNoTurn: 0.5,
				Waits: map[string]WaitHours{EndedByBlockerDone: {Count: 1, Hours: 1}},
			}
			for _, summaries := range []struct {
				label string
				list  []Summary
			}{
				{label: "run report", list: report.Measures},
				{label: "mixed seeds", list: summarise([]Scorecard{complete, report.Scorecard})},
			} {
				byName := map[string]Summary{}
				for _, summary := range summaries.list {
					if strings.HasPrefix(summary.Measure, "waits[") {
						t.Errorf("%s emitted unavailable wait summary %+v", summaries.label, summary)
					}
					byName[summary.Measure] = summary
				}
				if got, ok := byName["done"]; !ok || got.Mean != 1 {
					t.Errorf("%s lost settled done summary: ok=%v got=%+v", summaries.label, ok, got)
				}
				if got, ok := byName["slotHours.noTurn"]; !ok || got.Mean != 0.5 {
					t.Errorf("%s lost settled slotHours.noTurn summary: ok=%v got=%+v", summaries.label, ok, got)
				}
			}
		})
	}
}

func TestFirstDayWorkLeftUsesItsOwnEndpointAvailability(t *testing.T) {
	t.Parallel()
	from := at(t, "08:00")
	cut := from.Add(24 * time.Hour)
	end := from.Add(48 * time.Hour)

	for _, row := range []struct {
		name         string
		from, to     time.Time
		wantFull     bool
		wantFirstDay bool
	}{
		{
			name:         "spans first-day endpoint only",
			from:         from.Add(20 * time.Hour),
			to:           from.Add(30 * time.Hour),
			wantFull:     true,
			wantFirstDay: false,
		},
		{
			name:         "ends at first-day endpoint",
			from:         from.Add(20 * time.Hour),
			to:           cut,
			wantFull:     true,
			wantFirstDay: false,
		},
		{
			name:         "starts at first-day endpoint",
			from:         cut,
			to:           from.Add(30 * time.Hour),
			wantFull:     true,
			wantFirstDay: true,
		},
		{
			name:         "ends strictly before first-day endpoint",
			from:         from.Add(20 * time.Hour),
			to:           from.Add(23 * time.Hour),
			wantFull:     true,
			wantFirstDay: true,
		},
		{
			name:         "reaches whole-window end only",
			from:         from.Add(30 * time.Hour),
			to:           end,
			wantFull:     false,
			wantFirstDay: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := fixtureIssue(t, "ACME-1", "09:00")
			root.Timeline.Entries = entered(t, root.Key, "09:00")
			root.Gates = []window.GateEvent{{At: from.Add(time.Hour), Kind: "registered", Step: "spec", Artifact: "design", Version: 1}}
			root.Timeline.Workflow = []window.WorkflowSpan{{
				From: row.from, To: row.to, Generation: 1,
				State: window.WorkflowUnknown, Field: "lifecycle.OpenUnderWorkflow", Phase: string(phase.Admitted),
			}}
			valid := &window.Issue{
				Key:     "ACME-2",
				Project: "ACME",
				Status:  []window.StatusAt{{At: from.Add(2 * time.Hour), Status: "todo"}},
				Labels:  []window.LabelsAt{{At: from.Add(2 * time.Hour), Labels: []string{"legion"}}},
				Timeline: window.IssueTimeline{
					Segments: []window.WorkSegment{{
						Phase: string(phase.Planning), Start: from.Add(2 * time.Hour), End: from.Add(50 * time.Hour), EndedBy: "open",
					}},
					Slots: []window.SlotSpan{{Start: from.Add(2 * time.Hour), End: from.Add(50 * time.Hour)}},
				},
			}
			w := fixtureWindow(t, 2, root, valid)
			w.From, w.To = from, end

			report, err := RunSeeds(w, Options{
				Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival", Seeds: []uint64{1, 2},
			})
			if err != nil {
				t.Fatalf("RunSeeds: %v", err)
			}
			wantJSON := func(known bool) string {
				if known {
					return "1"
				}
				return "null"
			}
			for _, card := range []Scorecard{Score(w), report.Scorecard} {
				if card.FirstDay == nil {
					t.Fatalf("%s has no first-day scorecard", card.Source)
				}
				parentMeasured := map[string]float64{}
				for _, value := range MeasuresOf(card) {
					parentMeasured[value.Name] = value.Value
				}
				if got, ok := parentMeasured["workLeft"]; ok != row.wantFull || (ok && got != 1) {
					t.Errorf("%s parent workLeft: ok=%v got=%g; want ok=%v value=1", card.Source, ok, got, row.wantFull)
				}
				if got, ok := parentMeasured["firstDay.workLeft"]; ok != row.wantFirstDay || (ok && got != 1) {
					t.Errorf("%s parent firstDay.workLeft: ok=%v got=%g; want ok=%v value=1", card.Source, ok, got, row.wantFirstDay)
				}
				nestedMeasured := map[string]float64{}
				for _, value := range MeasuresOf(*card.FirstDay) {
					nestedMeasured[value.Name] = value.Value
				}
				if got, ok := nestedMeasured["workLeft"]; ok != row.wantFirstDay || (ok && got != 1) {
					t.Errorf("%s direct firstDay workLeft: ok=%v got=%g; want ok=%v value=1", card.Source, ok, got, row.wantFirstDay)
				}

				parentBytes, err := json.Marshal(card)
				if err != nil {
					t.Fatal(err)
				}
				var parentJSON struct {
					WorkLeft json.RawMessage `json:"workLeft"`
					FirstDay struct {
						WorkLeft json.RawMessage `json:"workLeft"`
					} `json:"firstDay"`
				}
				if err := json.Unmarshal(parentBytes, &parentJSON); err != nil {
					t.Fatal(err)
				}
				if string(parentJSON.WorkLeft) != wantJSON(row.wantFull) {
					t.Errorf("%s parent JSON workLeft=%s; want %s", card.Source, parentJSON.WorkLeft, wantJSON(row.wantFull))
				}
				if string(parentJSON.FirstDay.WorkLeft) != wantJSON(row.wantFirstDay) {
					t.Errorf("%s parent JSON firstDay.workLeft=%s; want %s", card.Source, parentJSON.FirstDay.WorkLeft, wantJSON(row.wantFirstDay))
				}

				nestedBytes, err := json.Marshal(*card.FirstDay)
				if err != nil {
					t.Fatal(err)
				}
				var nestedJSON map[string]json.RawMessage
				if err := json.Unmarshal(nestedBytes, &nestedJSON); err != nil {
					t.Fatal(err)
				}
				if string(nestedJSON["workLeft"]) != wantJSON(row.wantFirstDay) {
					t.Errorf("%s direct firstDay JSON workLeft=%s; want %s", card.Source, nestedJSON["workLeft"], wantJSON(row.wantFirstDay))
				}
			}

			summaries := map[string]Summary{}
			for _, summary := range report.Measures {
				summaries[summary.Measure] = summary
			}
			if got, ok := summaries["workLeft"]; ok != row.wantFull || (ok && got.Mean != 1) {
				t.Errorf("summary workLeft: ok=%v got=%+v; want ok=%v mean=1", ok, got, row.wantFull)
			}
			if got, ok := summaries["firstDay.workLeft"]; ok != row.wantFirstDay || (ok && got.Mean != 1) {
				t.Errorf("summary firstDay.workLeft: ok=%v got=%+v; want ok=%v mean=1", ok, got, row.wantFirstDay)
			}
		})
	}
}

func TestFirstDayNeverStartedKeepsWholeWindowCountAvailability(t *testing.T) {
	t.Parallel()
	from := at(t, "08:00")
	end := from.Add(48 * time.Hour)

	t.Run("uncertainty only after day 1 keeps first-day neverStarted unavailable", func(t *testing.T) {
		t.Parallel()
		dayTwoStart := from.Add(30 * time.Hour)
		dayTwoEnd := from.Add(36 * time.Hour)
		unknown := &window.Issue{
			Key:     "ACME-1",
			Project: "ACME",
			Status:  []window.StatusAt{{At: dayTwoStart, Status: "todo"}},
			Labels:  []window.LabelsAt{{At: dayTwoStart, Labels: []string{"legion"}}},
			Timeline: window.IssueTimeline{
				Entries: []window.Entry{{At: dayTwoStart, Tree: "ACME-1", Generation: 1}},
				Workflow: []window.WorkflowSpan{{
					From: dayTwoStart, To: dayTwoEnd, Generation: 1,
					State: window.WorkflowUnknown, Field: "lifecycle.OpenUnderWorkflow", Phase: string(phase.Admitted),
				}},
			},
		}
		valid := fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "12:00"))
		valid.Timeline.Slots = []window.SlotSpan{{Start: at(t, "10:00"), End: at(t, "12:00")}}
		w := fixtureWindow(t, 2, unknown, valid)
		w.From, w.To = from, end

		report, err := RunSeeds(w, Options{
			Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival", Seeds: []uint64{1, 2},
		})
		if err != nil {
			t.Fatalf("RunSeeds: %v", err)
		}
		for _, card := range []Scorecard{Score(w), report.Scorecard} {
			if card.FirstDay == nil {
				t.Fatalf("%s has no first-day scorecard", card.Source)
			}
			if card.NeverStarted != 1 || card.FirstDay.NeverStarted != 1 {
				t.Fatalf("%s changed whole-window NeverStarted count: full=%d firstDay=%d",
					card.Source, card.NeverStarted, card.FirstDay.NeverStarted)
			}

			nestedMeasured := map[string]float64{}
			for _, value := range MeasuresOf(*card.FirstDay) {
				nestedMeasured[value.Name] = value.Value
			}
			if _, ok := nestedMeasured["neverStarted"]; ok {
				t.Errorf("%s direct firstDay emitted unavailable neverStarted", card.Source)
			}
			for _, want := range []Measured{
				{Name: "done", Value: 1},
				{Name: "workLeft", Value: 0},
				{Name: "inFlight.hours", Value: 2},
				{Name: "slotHours.noTurn", Value: 2},
			} {
				if got, ok := nestedMeasured[want.Name]; !ok || got != want.Value {
					t.Errorf("%s direct firstDay lost settled %s: ok=%v got=%g want=%g", card.Source, want.Name, ok, got, want.Value)
				}
			}

			parentMeasured := map[string]float64{}
			for _, value := range MeasuresOf(card) {
				parentMeasured[value.Name] = value.Value
			}
			if _, ok := parentMeasured["neverStarted"]; ok {
				t.Errorf("%s parent emitted unavailable neverStarted", card.Source)
			}
			if _, ok := parentMeasured["firstDay.neverStarted"]; ok {
				t.Errorf("%s parent emitted unavailable firstDay.neverStarted", card.Source)
			}
			for _, want := range []Measured{
				{Name: "done", Value: 1},
				{Name: "workLeft", Value: 0},
				{Name: "firstDay.done", Value: 1},
				{Name: "firstDay.workLeft", Value: 0},
				{Name: "firstDay.inFlight.hours", Value: 2},
			} {
				if got, ok := parentMeasured[want.Name]; !ok || got != want.Value {
					t.Errorf("%s parent lost settled %s: ok=%v got=%g want=%g", card.Source, want.Name, ok, got, want.Value)
				}
			}

			nestedBytes, err := json.Marshal(*card.FirstDay)
			if err != nil {
				t.Fatal(err)
			}
			var nestedJSON map[string]json.RawMessage
			if err := json.Unmarshal(nestedBytes, &nestedJSON); err != nil {
				t.Fatal(err)
			}
			if string(nestedJSON["neverStarted"]) != "null" || string(nestedJSON["workLeft"]) != "0" || string(nestedJSON["inFlight"]) == "null" {
				t.Errorf("%s direct firstDay JSON neverStarted=%s workLeft=%s inFlight=%s",
					card.Source, nestedJSON["neverStarted"], nestedJSON["workLeft"], nestedJSON["inFlight"])
			}

			parentBytes, err := json.Marshal(card)
			if err != nil {
				t.Fatal(err)
			}
			var parentJSON struct {
				NeverStarted json.RawMessage `json:"neverStarted"`
				WorkLeft     json.RawMessage `json:"workLeft"`
				FirstDay     struct {
					NeverStarted json.RawMessage `json:"neverStarted"`
					WorkLeft     json.RawMessage `json:"workLeft"`
				} `json:"firstDay"`
			}
			if err := json.Unmarshal(parentBytes, &parentJSON); err != nil {
				t.Fatal(err)
			}
			if string(parentJSON.NeverStarted) != "null" || string(parentJSON.FirstDay.NeverStarted) != "null" ||
				string(parentJSON.WorkLeft) != "0" || string(parentJSON.FirstDay.WorkLeft) != "0" {
				t.Errorf("%s parent JSON neverStarted=%s firstDay.neverStarted=%s workLeft=%s firstDay.workLeft=%s",
					card.Source, parentJSON.NeverStarted, parentJSON.FirstDay.NeverStarted,
					parentJSON.WorkLeft, parentJSON.FirstDay.WorkLeft)
			}
		}

		summaries := map[string]Summary{}
		for _, summary := range report.Measures {
			summaries[summary.Measure] = summary
		}
		if _, ok := summaries["neverStarted"]; ok {
			t.Error("summary emitted unavailable neverStarted")
		}
		if _, ok := summaries["firstDay.neverStarted"]; ok {
			t.Error("summary emitted unavailable firstDay.neverStarted")
		}
		if got, ok := summaries["firstDay.inFlight.hours"]; !ok || got.Mean != 2 {
			t.Errorf("summary lost settled firstDay.inFlight.hours: ok=%v got=%+v", ok, got)
		}
	})

	t.Run("known never-started issue after day 1 keeps whole-window count in firstDay", func(t *testing.T) {
		t.Parallel()
		dayTwoStart := from.Add(30 * time.Hour)
		unstarted := &window.Issue{
			Key:     "ACME-1",
			Project: "ACME",
			Status:  []window.StatusAt{{At: dayTwoStart, Status: "todo"}},
			Labels:  []window.LabelsAt{{At: dayTwoStart, Labels: []string{"legion"}}},
		}
		valid := fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "12:00"))
		valid.Timeline.Slots = []window.SlotSpan{{Start: at(t, "10:00"), End: at(t, "12:00")}}
		w := fixtureWindow(t, 2, unstarted, valid)
		w.From, w.To = from, end

		for _, card := range []Scorecard{
			Score(w),
			runFixture(t, w, Options{Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival"}).Scorecard,
		} {
			if card.FirstDay == nil {
				t.Fatalf("%s has no first-day scorecard", card.Source)
			}
			if !slices.ContainsFunc(MeasuresOf(*card.FirstDay), func(value Measured) bool {
				return value.Name == "neverStarted" && value.Value == 1
			}) {
				t.Errorf("%s direct firstDay lost known whole-window neverStarted count", card.Source)
			}
			parentMeasured := map[string]float64{}
			for _, value := range MeasuresOf(card) {
				parentMeasured[value.Name] = value.Value
			}
			if parentMeasured["neverStarted"] != 1 || parentMeasured["firstDay.neverStarted"] != 1 {
				t.Errorf("%s parent neverStarted=%g firstDay.neverStarted=%g; want 1 and 1",
					card.Source, parentMeasured["neverStarted"], parentMeasured["firstDay.neverStarted"])
			}
			parentBytes, err := json.Marshal(card)
			if err != nil {
				t.Fatal(err)
			}
			var parentJSON struct {
				NeverStarted json.RawMessage `json:"neverStarted"`
				FirstDay     struct {
					NeverStarted json.RawMessage `json:"neverStarted"`
				} `json:"firstDay"`
			}
			if err := json.Unmarshal(parentBytes, &parentJSON); err != nil {
				t.Fatal(err)
			}
			if string(parentJSON.NeverStarted) != "1" || string(parentJSON.FirstDay.NeverStarted) != "1" {
				t.Errorf("%s JSON neverStarted=%s firstDay.neverStarted=%s; want 1 and 1",
					card.Source, parentJSON.NeverStarted, parentJSON.FirstDay.NeverStarted)
			}
		}
	})
}

func TestUnknownHistoryDoneWithoutWorkUsesCardSpan(t *testing.T) {
	t.Parallel()
	from := at(t, "08:00")
	cut := from.Add(24 * time.Hour)
	end := from.Add(48 * time.Hour)

	for _, row := range []struct {
		name           string
		doneAt         time.Time
		wantFirstDay   bool
		wantDayOneDone int
	}{
		{
			name:           "done on day 2 keeps first-day doneWithoutWork available",
			doneAt:         from.Add(30 * time.Hour),
			wantFirstDay:   true,
			wantDayOneDone: 1,
		},
		{
			name:           "done on day 1 without established flight withholds first-day doneWithoutWork",
			doneAt:         from.Add(6 * time.Hour),
			wantFirstDay:   false,
			wantDayOneDone: 2,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			unknown := fixtureIssue(t, "ACME-1", "09:00")
			unknown.Status = append(unknown.Status, window.StatusAt{At: row.doneAt, Status: "done"})
			unknown.Timeline.Entries = entered(t, unknown.Key, "09:00")
			unknown.Timeline.Workflow = []window.WorkflowSpan{{
				From: from.Add(2 * time.Hour), To: from.Add(4 * time.Hour), Generation: 1,
				State: window.WorkflowUnknown, Field: "lifecycle.OpenUnderWorkflow", Phase: string(phase.Admitted),
			}}
			// A valid peer settles independent done, workLeft and slot-hour readings on both spans.
			valid := fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "12:00"))
			valid.Timeline.Slots = []window.SlotSpan{{Start: at(t, "10:00"), End: at(t, "12:00")}}
			w := fixtureWindow(t, 2, unknown, valid)
			w.From, w.To = from, end

			report, err := RunSeeds(w, Options{
				Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival", Seeds: []uint64{1, 2},
			})
			if err != nil {
				t.Fatalf("RunSeeds: %v", err)
			}
			if len(report.Scorecards) != 2 {
				t.Fatalf("RunSeeds returned %d scorecards; want 2", len(report.Scorecards))
			}
			wantFirstDayJSON := "null"
			if row.wantFirstDay {
				wantFirstDayJSON = "0"
			}
			wantDayOneDoneJSON := fmt.Sprintf("%d", row.wantDayOneDone)

			cards := append([]Scorecard{Score(w)}, report.Scorecards...)
			for _, card := range cards {
				if card.FirstDay == nil {
					t.Fatalf("%s has no first-day scorecard", card.Source)
				}
				if len(card.Incomplete) == 0 || len(card.FirstDay.Incomplete) == 0 {
					t.Fatalf("%s produced a complete scorecard for unknown workflow history: full=%+v firstDay=%+v",
						card.Source, card.Incomplete, card.FirstDay.Incomplete)
				}

				parentMeasured := map[string]float64{}
				for _, value := range MeasuresOf(card) {
					parentMeasured[value.Name] = value.Value
				}
				if got, ok := parentMeasured["doneWithoutWork"]; ok {
					t.Errorf("%s parent emitted unavailable doneWithoutWork=%g", card.Source, got)
				}
				if got, ok := parentMeasured["firstDay.doneWithoutWork"]; ok != row.wantFirstDay || (ok && got != 0) {
					t.Errorf("%s parent firstDay.doneWithoutWork: ok=%v got=%g; want ok=%v value=0",
						card.Source, ok, got, row.wantFirstDay)
				}
				for _, want := range []Measured{
					{Name: "done", Value: 2},
					{Name: "workLeft", Value: 0},
					{Name: "slotHours.noTurn", Value: 2},
					{Name: "firstDay.done", Value: float64(row.wantDayOneDone)},
					{Name: "firstDay.workLeft", Value: 0},
					{Name: "firstDay.slotHours.noTurn", Value: 2},
				} {
					if got, ok := parentMeasured[want.Name]; !ok || got != want.Value {
						t.Errorf("%s parent lost settled %s: ok=%v got=%g want=%g",
							card.Source, want.Name, ok, got, want.Value)
					}
				}

				nestedMeasured := map[string]float64{}
				for _, value := range MeasuresOf(*card.FirstDay) {
					nestedMeasured[value.Name] = value.Value
				}
				if got, ok := nestedMeasured["doneWithoutWork"]; ok != row.wantFirstDay || (ok && got != 0) {
					t.Errorf("%s direct firstDay doneWithoutWork: ok=%v got=%g; want ok=%v value=0",
						card.Source, ok, got, row.wantFirstDay)
				}
				for _, want := range []Measured{
					{Name: "done", Value: float64(row.wantDayOneDone)},
					{Name: "workLeft", Value: 0},
					{Name: "slotHours.noTurn", Value: 2},
				} {
					if got, ok := nestedMeasured[want.Name]; !ok || got != want.Value {
						t.Errorf("%s direct firstDay lost settled %s: ok=%v got=%g want=%g",
							card.Source, want.Name, ok, got, want.Value)
					}
				}

				parentBytes, err := json.Marshal(card)
				if err != nil {
					t.Fatal(err)
				}
				var parentJSON struct {
					Done            json.RawMessage `json:"done"`
					DoneWithoutWork json.RawMessage `json:"doneWithoutWork"`
					WorkLeft        json.RawMessage `json:"workLeft"`
					SlotHoursNoTurn json.RawMessage `json:"slotHoursNoTurn"`
					FirstDay        struct {
						Done            json.RawMessage `json:"done"`
						DoneWithoutWork json.RawMessage `json:"doneWithoutWork"`
						WorkLeft        json.RawMessage `json:"workLeft"`
						SlotHoursNoTurn json.RawMessage `json:"slotHoursNoTurn"`
					} `json:"firstDay"`
				}
				if err := json.Unmarshal(parentBytes, &parentJSON); err != nil {
					t.Fatal(err)
				}
				if string(parentJSON.DoneWithoutWork) != "null" ||
					string(parentJSON.Done) != "2" ||
					string(parentJSON.WorkLeft) != "0" ||
					string(parentJSON.SlotHoursNoTurn) != "2" {
					t.Errorf("%s parent JSON doneWithoutWork=%s done=%s workLeft=%s slotHoursNoTurn=%s; want null, 2, 0, 2",
						card.Source, parentJSON.DoneWithoutWork, parentJSON.Done, parentJSON.WorkLeft, parentJSON.SlotHoursNoTurn)
				}
				if string(parentJSON.FirstDay.DoneWithoutWork) != wantFirstDayJSON ||
					string(parentJSON.FirstDay.Done) != wantDayOneDoneJSON ||
					string(parentJSON.FirstDay.WorkLeft) != "0" ||
					string(parentJSON.FirstDay.SlotHoursNoTurn) != "2" {
					t.Errorf("%s parent JSON firstDay doneWithoutWork=%s done=%s workLeft=%s slotHoursNoTurn=%s; want %s, %s, 0, 2",
						card.Source, parentJSON.FirstDay.DoneWithoutWork, parentJSON.FirstDay.Done,
						parentJSON.FirstDay.WorkLeft, parentJSON.FirstDay.SlotHoursNoTurn,
						wantFirstDayJSON, wantDayOneDoneJSON)
				}

				nestedBytes, err := json.Marshal(*card.FirstDay)
				if err != nil {
					t.Fatal(err)
				}
				var nestedJSON map[string]json.RawMessage
				if err := json.Unmarshal(nestedBytes, &nestedJSON); err != nil {
					t.Fatal(err)
				}
				if string(nestedJSON["doneWithoutWork"]) != wantFirstDayJSON ||
					string(nestedJSON["done"]) != wantDayOneDoneJSON ||
					string(nestedJSON["workLeft"]) != "0" ||
					string(nestedJSON["slotHoursNoTurn"]) != "2" {
					t.Errorf("%s direct firstDay JSON doneWithoutWork=%s done=%s workLeft=%s slotHoursNoTurn=%s; want %s, %s, 0, 2",
						card.Source, nestedJSON["doneWithoutWork"], nestedJSON["done"],
						nestedJSON["workLeft"], nestedJSON["slotHoursNoTurn"],
						wantFirstDayJSON, wantDayOneDoneJSON)
				}
			}

			completeDay := Scorecard{
				From: from, To: cut, Done: row.wantDayOneDone, DoneWithoutWork: 1, SlotHoursNoTurn: 2,
			}
			complete := Scorecard{
				From: from, To: end, FirstDay: &completeDay,
				Done: 2, DoneWithoutWork: 1, SlotHoursNoTurn: 2,
			}
			for _, summaries := range []struct {
				label            string
				list             []Summary
				wantFirstDayMean float64
			}{
				{label: "run report", list: report.Measures, wantFirstDayMean: 0},
				{label: "mixed seeds", list: summarise([]Scorecard{complete, report.Scorecard}), wantFirstDayMean: 0.5},
			} {
				byName := map[string]Summary{}
				for _, summary := range summaries.list {
					byName[summary.Measure] = summary
				}
				if got, ok := byName["doneWithoutWork"]; ok {
					t.Errorf("%s emitted unavailable doneWithoutWork summary %+v", summaries.label, got)
				}
				if got, ok := byName["firstDay.doneWithoutWork"]; ok != row.wantFirstDay || (ok && got.Mean != summaries.wantFirstDayMean) {
					t.Errorf("%s firstDay.doneWithoutWork summary: ok=%v got=%+v; want ok=%v mean=%g",
						summaries.label, ok, got, row.wantFirstDay, summaries.wantFirstDayMean)
				}
				for _, want := range []struct {
					name string
					mean float64
				}{
					{name: "done", mean: 2},
					{name: "workLeft", mean: 0},
					{name: "slotHours.noTurn", mean: 2},
					{name: "firstDay.done", mean: float64(row.wantDayOneDone)},
					{name: "firstDay.workLeft", mean: 0},
					{name: "firstDay.slotHours.noTurn", mean: 2},
				} {
					if got, ok := byName[want.name]; !ok || got.Mean != want.mean {
						t.Errorf("%s lost settled %s summary: ok=%v got=%+v; want mean=%g",
							summaries.label, want.name, ok, got, want.mean)
					}
				}
			}
		})
	}
}

func TestUnknownHistoryParentLinksAloneWithholdWaits(t *testing.T) {
	t.Parallel()
	root := fixtureIssue(t, "ACME-1", "09:00")
	root.Timeline.Entries = entered(t, root.Key, "09:00")
	root.Timeline.Workflow = []window.WorkflowSpan{{
		From: at(t, "10:00"), To: at(t, "12:00"), Generation: 1,
		State: window.WorkflowUnknown, Field: "lifecycle.OpenUnderWorkflow", Phase: string(phase.Admitted),
	}}
	// A closed gate settles capacity-only waiting while parent-link waits remain unestablished.
	root.Gates = []window.GateEvent{{At: at(t, "09:00"), Kind: "registered", Step: "spec", Artifact: "design", Version: 1}}

	// ACME-3 names ACME-1 only through Parents; ACME-1 holds no Children filing, BlockedBy link, or Timeline.Waits.
	child := waitFactIssue(t, "ACME-3", "11:00")
	child.Parents = []window.ParentLink{{Parent: root.Key, From: at(t, "10:00")}}

	valid := fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "10:30"))
	valid.Timeline.Slots = []window.SlotSpan{{Start: at(t, "10:00"), End: at(t, "10:30")}}
	w := fixtureWindow(t, 2, root, valid, child)
	w.To = at(t, "12:00")

	if len(root.Children) != 0 || len(root.BlockedBy) != 0 || len(root.Timeline.Waits) != 0 {
		t.Fatalf("fixture must lack old wait triggers: children=%+v blockedBy=%+v waits=%+v",
			root.Children, root.BlockedBy, root.Timeline.Waits)
	}

	report, err := RunSeeds(w, Options{
		Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival", Seeds: []uint64{1, 2},
	})
	if err != nil {
		t.Fatalf("RunSeeds: %v", err)
	}
	if len(report.Scorecards) != 2 {
		t.Fatalf("RunSeeds returned %d scorecards; want 2", len(report.Scorecards))
	}

	cards := append([]Scorecard{Score(w)}, report.Scorecards...)
	for _, card := range cards {
		if len(card.Incomplete) == 0 {
			t.Fatalf("%s produced a complete scorecard for parent-link unknown waits", card.Source)
		}
		encoded, err := json.Marshal(card)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &fields); err != nil {
			t.Fatal(err)
		}
		if string(fields["waits"]) != "null" || string(fields["done"]) != "1" || string(fields["slotHoursNoTurn"]) != "0.5" {
			t.Errorf("%s JSON waits=%s done=%s slotHoursNoTurn=%s; want null, 1, 0.5",
				card.Source, fields["waits"], fields["done"], fields["slotHoursNoTurn"])
		}
		measured := map[string]float64{}
		for _, value := range MeasuresOf(card) {
			if strings.HasPrefix(value.Name, "waits[") {
				t.Errorf("%s emitted numeric wait measure %s=%g", card.Source, value.Name, value.Value)
			}
			measured[value.Name] = value.Value
		}
		for _, want := range []Measured{
			{Name: "done", Value: 1},
			{Name: "slotHours.noTurn", Value: 0.5},
			{Name: "waitOnlyForSlot.hours", Value: 0},
		} {
			if got, ok := measured[want.Name]; !ok || got != want.Value {
				t.Errorf("%s lost independently established %s: ok=%v got=%g want=%g",
					card.Source, want.Name, ok, got, want.Value)
			}
		}
	}

	complete := Scorecard{
		From: w.From, To: w.To, Done: 1, SlotHoursNoTurn: 0.5,
		Waits: map[string]WaitHours{EndedByChildrenClosed: {Count: 1, Hours: 1}},
	}
	for _, summaries := range []struct {
		label string
		list  []Summary
	}{
		{label: "run report", list: report.Measures},
		{label: "mixed seeds", list: summarise([]Scorecard{complete, report.Scorecard})},
	} {
		byName := map[string]Summary{}
		for _, summary := range summaries.list {
			if strings.HasPrefix(summary.Measure, "waits[") {
				t.Errorf("%s emitted unavailable wait summary %+v", summaries.label, summary)
			}
			byName[summary.Measure] = summary
		}
		for _, want := range []struct {
			name string
			mean float64
		}{
			{name: "done", mean: 1},
			{name: "slotHours.noTurn", mean: 0.5},
			{name: "waitOnlyForSlot.hours", mean: 0},
		} {
			if got, ok := byName[want.name]; !ok || got.Mean != want.mean {
				t.Errorf("%s lost settled %s summary: ok=%v got=%+v; want mean=%g",
					summaries.label, want.name, ok, got, want.mean)
			}
		}
	}
}
