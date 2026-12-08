package sim

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// slotDemandWindow has one slotless issue above one holder throughout 08:00 to 10:00.
// The slotless issue has a pod throughout, but its last turn ended at 07:55, so a run keeps
// that pod only to 08:05. No turn runs inside the measured span.
func slotDemandWindow(t *testing.T, in phase.Phase) window.Window {
	t.Helper()
	waiter := ranked(t, fixtureIssue(t, "ACME-1", "06:00", work(t, in, "07:00", "11:00")), "a")
	waiter.Timeline.Turns = turns(t, "worker", "07:50", "07:55")
	waiter.Timeline.Pods = []window.PodSpan{{Start: at(t, "07:50"), End: at(t, "11:00"), Released: true}}
	holder := ranked(t, fixtureIssue(t, "ACME-2", "06:00", work(t, phase.Implementing, "07:00", "11:00")), "z")
	holder.Timeline.Slots = []window.SlotSpan{{Start: at(t, "07:00"), End: at(t, "11:00")}}
	w := fixtureWindow(t, 1, waiter, holder)
	w.To = at(t, "10:00")
	return w
}

// Waiting without a turn is not proof of admission demand. The oldest release keeps slots
// through every past-review phase; the later releases keep none. Opaque rules stay conservative.
// This regression uses only the scorecard behavior available before the demand repair.
func TestSlotlessPastReviewWorkDemandsOnlyTheSlotsItsRecordedRuleKeeps(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		rule  string
		hours float64
	}{
		{"legion-v19.57.3", 2},
		{"legion-v20.42.5", 0},
		{"legion-v22.14.1", 0},
		{"main", 2}, // The record cannot prove that a binding is absent.
		{"unknown-rule", 2},
		{"test-draw+cap=1", 2}, // Registered, but opaque to the simulator.
	} {
		for _, in := range []phase.Phase{phase.Accepting, phase.Retro, phase.Merging} {
			t.Run(row.rule+"/"+string(in), func(t *testing.T) {
				t.Parallel()
				w := recordedBy(slotDemandWindow(t, in), row.rule)
				requireSlotDemandCard(t, Score(w), row.hours/2, row.hours)
			})
		}
	}
}

// The ready mark exempts only the current merging visit, from the mark itself. Part changes
// also split a stint; a known rule must not supply an exemption inside an opaque rule's part.
func TestTheRecordsSlotDemandFollowsReadyMarksAndReleaseParts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(*testing.T, *window.Window)
		hours  float64
	}{
		{"a mark inside merging", func(t *testing.T, w *window.Window) {
			w.Issues["ACME-1"].Timeline.Ready = []time.Time{at(t, "09:00")}
		}, 1},
		{"a mark before the window", func(t *testing.T, w *window.Window) {
			w.Issues["ACME-1"].Timeline.Ready = []time.Time{at(t, "07:30")}
		}, 0},
		{"a mark at the exclusive window end", func(t *testing.T, w *window.Window) {
			w.Issues["ACME-1"].Timeline.Ready = []time.Time{at(t, "10:00")}
		}, 2},
		{"a mark before this merging visit", func(t *testing.T, w *window.Window) {
			w.Issues["ACME-1"].Timeline.Ready = []time.Time{at(t, "06:30")}
		}, 2},
		{"a mark of an earlier merging visit", func(t *testing.T, w *window.Window) {
			in := w.Issues["ACME-1"]
			in.Timeline.Ready = []time.Time{at(t, "08:00")}
			in.Timeline.Moves = []window.PhaseMove{
				{At: at(t, "08:30"), From: "merging", To: "accepting"},
				{At: at(t, "09:00"), From: "accepting", To: "merging"},
			}
		}, 1.5},
		{"a release that stops keeping past-review slots", func(t *testing.T, w *window.Window) {
			w.Parts[0].To = at(t, "09:00")
			w.Parts = append(w.Parts, window.Part{From: at(t, "09:00"), To: w.To, Rule: "legion-v22.14.1"})
		}, 1},
		{"an opaque part after a known exemption", func(t *testing.T, w *window.Window) {
			w.Parts[0].Rule, w.Parts[0].To = "legion-v22.14.1", at(t, "09:00")
			w.Parts = append(w.Parts, window.Part{From: at(t, "09:00"), To: w.To, Rule: "unknown-rule"})
		}, 1},
		{"one known part outside its recorded bounds", func(t *testing.T, w *window.Window) {
			w.Parts[0].Rule = "legion-v22.14.1"
			w.Parts[0].From, w.Parts[0].To = at(t, "12:00"), at(t, "13:00")
		}, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := recordedBy(slotDemandWindow(t, phase.Merging), "legion-v19.57.3")
			row.change(t, &w)
			requireSlotDemandCard(t, Score(w), row.hours/2, row.hours)
		})
	}
}

// A run knows its binding. An approval before the window binds ACME-1, but no recorded slot
// or owed start restores one at entry, so the genuine bound waiter remains in the pairs.
// With no approval the same merging work is exempt. Reading (a) counts both cases apart.
func TestMainSlotDemandFollowsItsSimulatedBinding(t *testing.T) {
	t.Parallel()
	for _, bound := range []bool{false, true} {
		name := "unbound"
		if bound {
			name = "bound"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := recordedBy(slotDemandWindow(t, phase.Merging), "main")
			if bound {
				in := w.Issues["ACME-1"]
				in.Timeline.Segments = append([]window.WorkSegment{approvedReview(t, "06:00", "07:00")}, in.Timeline.Segments...)
				in.Timeline.Moves = []window.PhaseMove{{At: at(t, "07:00"), From: "reviewing", To: "merging", Trigger: "review_approved"}}
			}
			card := runFixture(t, w, Options{Admission: "main", Merge: "recorded", Priority: "rank", Seed: 1}).Scorecard
			share, podHours := 0.0, 0.0
			if bound {
				share, podHours = 1, 5.0/60
			}
			requireSlotDemandCard(t, card, share, podHours)
		})
	}
}

// The oldest rule's simulated ready state matters even though its phase still keeps a slot.
// A mark before entry exempts the whole window; a mark at 09:00 exempts the second hour.
func TestTheOldestRunsReadyMarkEndsSlotDemand(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		ready       string
		share, pods float64
	}{
		{"07:30", 0, 0},
		{"09:00", 0.5, 5.0 / 60},
	} {
		t.Run(row.ready, func(t *testing.T) {
			t.Parallel()
			w := recordedBy(slotDemandWindow(t, phase.Merging), "legion-v19.57.3")
			w.Issues["ACME-1"].Timeline.Ready = []time.Time{at(t, row.ready)}
			card := runFixture(t, w, Options{Admission: "legion-v19.57.3", Merge: "recorded", Priority: "rank", Seed: 1}).Scorecard
			requireSlotDemandCard(t, card, row.share, row.pods)
		})
	}
}

// A stopped tree suspends its members; its idle pod is not waiting for admission while no
// slot can be required. Reading (b) still counts its started slotless work without change.
func TestAStoppedTreesIdlePodIsNotWaitingForAdmission(t *testing.T) {
	t.Parallel()
	w := stoppedTreeFixture(t, "backlog", false)
	w.Issues["ACME-2"].Timeline.Turns = turns(t, "implementer", "10:00", "15:00")
	card := runFixture(t, w, Options{Admission: "legion-v22.14.1", Merge: "recorded", Priority: "rank", Seed: 1}).Scorecard
	if card.WaitOnlyForSlot != (Occupancy{}) {
		t.Errorf("stopped work waits only for admission: %+v", card.WaitOnlyForSlot)
	}
	if card.WaitingPodHours == nil || math.Abs(*card.WaitingPodHours) > 1e-9 {
		t.Errorf("a stopped tree's pod is charged as waiting for admission: %v", card.WaitingPodHours)
	}
	if math.Abs(card.StartedWithoutSlot.Hours-8) > 1e-9 {
		t.Errorf("reading (b) lost the child's 12:00 to 20:00: %+v", card.StartedWithoutSlot)
	}
}

// Opaque callers retain the conservative reading even where the built-in main would prove
// the same work unbound. The assumption must be named, not silently lost at the type boundary.
func TestAnOpaqueCallersSlotDemandStaysConservative(t *testing.T) {
	t.Parallel()
	w := slotDemandWindow(t, phase.Merging)
	report, err := RunSeeds(w, Options{Admission: "test-draw+cap=1", Merge: "recorded", Priority: "rank", Seeds: []uint64{1}})
	if err != nil {
		t.Fatal(err)
	}
	requireSlotDemandCard(t, report.Scorecard, 1, 5.0/60)
	if !slices.Contains(report.Assumptions, 34) {
		t.Errorf("opaque demand names no assumption 34: %v", report.Assumptions)
	}
}

// Unknown recorded binding is not an absent binding. Of 48 hours, three run turns and two
// hold a slot, with no overlap, leaving 43 exposed issue-hours. The first day holds one turn
// hour and both slot hours, leaving 21. The reach on each side must not enter either integral.
func TestUnknownRecordedBindingHasConservativeDemandAndClippedExposure(t *testing.T) {
	t.Parallel()
	w := slotDemandWindow(t, phase.Merging)
	w.To = onDay(t, 7, "08:00")
	in := w.Issues["ACME-1"]
	in.Timeline.Segments[0].End = onDay(t, 7, "09:00")
	in.Timeline.Leaves[0].At = onDay(t, 7, "09:00")
	in.Timeline.Turns = []window.Turn{
		{Start: at(t, "09:00"), End: at(t, "10:00")},
		{Start: dayTwo(t, "09:00"), End: dayTwo(t, "11:00")},
	}
	in.Timeline.Slots = []window.SlotSpan{{Start: at(t, "12:00"), End: at(t, "14:00")}}
	in.Timeline.Pods = []window.PodSpan{{Start: at(t, "07:00"), End: onDay(t, 7, "09:00"), Released: true}}
	holder := w.Issues["ACME-2"]
	holder.Timeline.Segments[0].End = onDay(t, 7, "09:00")
	holder.Timeline.Leaves[0].At = onDay(t, 7, "09:00")
	holder.Timeline.Slots[0].End = onDay(t, 7, "09:00")
	w = recordedBy(w, "main")
	card := Score(w)
	requireSlotDemandCard(t, card, 43.0/48, 43)
	if card.FirstDay == nil {
		t.Fatal("no first-day scorecard")
	}
	requireSlotDemandCard(t, *card.FirstDay, 21.0/24, 21)
	encoded, err := json.Marshal(card)
	if err != nil {
		t.Fatal(err)
	}
	var output struct {
		R3 struct {
			Hours   float64 `json:"unknownBindingIssueHours"`
			Warning string  `json:"warning"`
		} `json:"r3"`
		FirstDay struct {
			R3 struct {
				Hours float64 `json:"unknownBindingIssueHours"`
			} `json:"r3"`
		} `json:"firstDay"`
	}
	if err := json.Unmarshal(encoded, &output); err != nil {
		t.Fatal(err)
	}
	if math.Abs(output.R3.Hours-43) > 1e-9 || math.Abs(output.FirstDay.R3.Hours-21) > 1e-9 ||
		!strings.Contains(output.R3.Warning, "binding and owed-start") || !strings.Contains(output.R3.Warning, "conservatively") {
		t.Errorf("missing meaningful R3 exposure or conservative warning: %s", encoded)
	}
	for _, measure := range MeasuresOf(card) {
		if strings.Contains(measure.Name, "unknownBinding") || strings.Contains(measure.Name, "r3") {
			t.Errorf("R3 exposure became an R4 measurement: %+v", measure)
		}
	}
	if !slices.Contains(AssumptionsOf(w, false, false), 33) {
		t.Error("the recorded binding assumption was hidden when the simulated rule does not bind")
	}
}

// Each frozen recorded release has zero binding-state exposure, even though 19.57.3 still
// demands a slot in merging before a ready mark. Decode output instead of reading new fields.
func TestTheRecordedReleasesExposeNoUnknownBindingHours(t *testing.T) {
	t.Parallel()
	for _, rule := range []string{"legion-v19.57.3", "legion-v20.42.5", "legion-v22.14.1"} {
		t.Run(rule, func(t *testing.T) {
			t.Parallel()
			encoded, err := json.Marshal(Score(recordedBy(slotDemandWindow(t, phase.Merging), rule)))
			if err != nil {
				t.Fatal(err)
			}
			var output struct {
				R3 map[string]json.RawMessage `json:"r3"`
			}
			if err := json.Unmarshal(encoded, &output); err != nil {
				t.Fatal(err)
			}
			var hours float64
			if err := json.Unmarshal(output.R3["unknownBindingIssueHours"], &hours); err != nil || hours != 0 {
				t.Errorf("the non-binding release has no explicit measured zero: %s (%v)", encoded, err)
			}
		})
	}
}

// requireSlotDemandCard reads the existing public outcomes. It does not depend on the new
// stand enum, so each bug regression compiles on the preceding simulator head.
func requireSlotDemandCard(t *testing.T, card Scorecard, share, podHours float64) {
	t.Helper()
	for _, got := range []float64{card.PriorityTaken.Rule, card.PriorityTaken.Rank, card.PriorityTaken.PriorityFirst} {
		if math.Abs(got-share) > 1e-9 {
			t.Errorf("%s priority-taken share is %g; want %g", card.Source, got, share)
		}
	}
	if card.WaitingPodHours == nil || math.Abs(*card.WaitingPodHours-podHours) > 1e-9 {
		t.Errorf("%s waiting-pod hours are %v; want %g", card.Source, card.WaitingPodHours, podHours)
	}
	if card.WaitOnlyForSlot != (Occupancy{}) || card.StartedWithoutSlot != (Occupancy{}) {
		t.Errorf("past-review work entered reading (a) or (b): %+v, %+v", card.WaitOnlyForSlot, card.StartedWithoutSlot)
	}
}
