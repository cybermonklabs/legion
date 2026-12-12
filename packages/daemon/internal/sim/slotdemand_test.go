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
// The rows read only the public scorecard.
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

// A started parent stopped for children needs no slot while its child works, whether the
// child stops a piece midway or holds the next piece after a worker piece ends. Its idle pod
// remains present for ten minutes, and reading (b) and flight retain the whole half-hour.
func TestAStartedParentStoppedForChildrenDemandsNoSlot(t *testing.T) {
	t.Parallel()
	for _, boundary := range []bool{false, true} {
		name := "mid-piece"
		if boundary {
			name = "completed-piece"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := startedParentFixture(t)
			parent := ranked(t, w.Issues["ACME-1"], "a")
			if boundary {
				next := parent.Timeline.Segments[1]
				next.Start = at(t, "11:30")
				parent.Timeline.Segments[1].End = next.Start
				parent.Timeline.Segments = slices.Insert(parent.Timeline.Segments, 2, next)
			}
			parent.Timeline.Turns = turns(t, "implementer", "11:00", "11:30")
			ranked(t, w.Issues["ACME-2"], "z")
			tl := runTimeline(t, w, Options{Admission: "main", Merge: "recorded", Priority: "rank", Seed: 1})
			tl.From, tl.To = at(t, "11:30"), at(t, "12:00")
			card := Measure(tl)
			if card.PriorityTaken != (PriorityTaken{}) {
				t.Errorf("a parent stopped for children enters the priority pairs: %+v", card.PriorityTaken)
			}
			if card.WaitingPodHours == nil || math.Abs(*card.WaitingPodHours) > 1e-9 {
				t.Errorf("a parent stopped for children has waiting-pod hours: %v", card.WaitingPodHours)
			}
			if card.WaitOnlyForSlot != (Occupancy{}) ||
				card.StartedWithoutSlot != (Occupancy{Average: 1, Max: 1, Hours: 0.5}) ||
				card.InFlight != (Occupancy{Average: 2, Max: 2, Hours: 1}) {
				t.Errorf("readings (a), (b) and flight = %+v, %+v, %+v; want no slot-only wait, 0.5 and 1 issue-hours",
					card.WaitOnlyForSlot, card.StartedWithoutSlot, card.InFlight)
			}
		})
	}
}

// Neither an admitted parent's children wait nor a link wait after a worker phase ends proves
// awaiting_children. Both keep their admission demand, but blocked work stays out of reading (a).
func TestAdmittedParentsAndLinkWaitersStillDemandSlots(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		fixture func(*testing.T) window.Window
		from    string
	}{
		{"admitted parent", admittedParentFixture, "11:00"},
		{"link waiter", linkWaitFixture, "11:30"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := row.fixture(t)
			parent := ranked(t, w.Issues["ACME-1"], "a")
			parent.Timeline.Turns = turns(t, "worker", "10:00", row.from)
			if row.name == "link waiter" {
				parent.Timeline.Segments = []window.WorkSegment{
					work(t, phase.Planning, "10:00", "11:30"),
					work(t, phase.Implementing, "11:30", "12:30"),
				}
				parent.Timeline.Leaves[0].At = at(t, "12:30")
				ranked(t, w.Issues["ACME-3"], "z")
			} else {
				ranked(t, w.Issues["ACME-2"], "z")
			}
			tl := runTimeline(t, w, Options{Admission: "main", Merge: "recorded", Priority: "rank", Seed: 1})
			tl.From = at(t, row.from)
			tl.To = tl.From.Add(30 * time.Minute)
			card := Measure(tl)
			if card.PriorityTaken != (PriorityTaken{Rule: 1, Rank: 1, PriorityFirst: 1}) ||
				card.WaitingPodHours == nil || math.Abs(*card.WaitingPodHours-10.0/60) > 1e-9 {
				t.Errorf("a demanded wait lost its priority pairs or idle pod: %+v, %v", card.PriorityTaken, card.WaitingPodHours)
			}
			if card.WaitOnlyForSlot != (Occupancy{}) ||
				card.StartedWithoutSlot != (Occupancy{Average: 1, Max: 1, Hours: 0.5}) ||
				card.InFlight != (Occupancy{Average: 2, Max: 2, Hours: 1}) {
				t.Errorf("a blocked wait changed readings (a), (b) or flight: %+v, %+v, %+v",
					card.WaitOnlyForSlot, card.StartedWithoutSlot, card.InFlight)
			}
		})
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
	if !slices.Contains(AssumptionsOf(w, AssumptionContext{}), 33) {
		t.Error("the recorded binding assumption was hidden when the simulated rule does not bind")
	}
}

// Each frozen recorded release has zero binding-state exposure, even though 19.57.3 still
// demands a slot in merging before a ready mark. The encoded scorecard carries that zero explicitly.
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

// requireSlotDemandCard reads only public scorecard outcomes, never a stand's demand value.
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

// recordedTreeDemandWindow adds an unworked root to slotDemandWindow. Only the member and
// holder are in flight, so a root's lifecycle changes admission demand without ending flight.
func recordedTreeDemandWindow(t *testing.T, in phase.Phase) (window.Window, *window.Issue) {
	t.Helper()
	w := recordedBy(slotDemandWindow(t, in), "main")
	root := ranked(t, fixtureIssue(t, "ACME-3", "06:00"), "a")
	root.Timeline.Entries = entered(t, root.Key, "06:00")
	inTree(t, w.Issues["ACME-1"], root.Key, "06:00")
	w.Issues[root.Key] = root
	return w, root
}

// Each row measures 08:00 to 10:00. The member is past review with an unknown binding:
// every hour in a live tree contributes one pod-hour, one exposed binding issue-hour and
// half the window's priority-taken share. A stopped tree contributes none of those.
func TestRecordedSlotDemandFollowsItsTreesRecordedLifecycle(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		rule   string
		change func(*testing.T, *window.Window, *window.Issue)
		hours  float64
	}{
		{name: "a daemon leave before the window", change: func(t *testing.T, _ *window.Window, root *window.Issue) {
			root.Timeline.Leaves = []window.Leave{{At: at(t, "07:30"), Status: "backlog"}}
		}, hours: 0},
		{name: "a stop at the inclusive window start", change: func(t *testing.T, _ *window.Window, root *window.Issue) {
			root.Timeline.Leaves = []window.Leave{{At: at(t, "08:00"), Status: "backlog"}}
		}, hours: 0},
		{name: "a stop inside the span", change: func(t *testing.T, _ *window.Window, root *window.Issue) {
			root.Timeline.Leaves = []window.Leave{{At: at(t, "09:00"), Status: "backlog"}}
		}, hours: 1},
		{name: "a stop at the exclusive window end", change: func(t *testing.T, _ *window.Window, root *window.Issue) {
			root.Timeline.Leaves = []window.Leave{{At: at(t, "10:00"), Status: "backlog"}}
		}, hours: 2},
		{name: "only a real entry returns the tree", change: func(t *testing.T, _ *window.Window, root *window.Issue) {
			root.Timeline.Leaves = []window.Leave{{At: at(t, "08:30"), Status: "backlog"}}
			root.Status = append(root.Status, window.StatusAt{At: at(t, "09:00"), Status: "todo"})
			root.Timeline.Entries = append(root.Timeline.Entries,
				window.Entry{At: at(t, "09:30"), Tree: root.Key, Generation: 2, Reopen: true})
		}, hours: 1},
		{name: "Dispatch active writes do not undo a daemon leave", change: func(t *testing.T, _ *window.Window, root *window.Issue) {
			root.Timeline.Leaves = []window.Leave{{At: at(t, "07:30"), Status: "backlog"}}
			root.Status = append(root.Status,
				window.StatusAt{At: at(t, "08:30"), Status: "todo"},
				window.StatusAt{At: at(t, "09:00"), Status: "in_progress"})
		}, hours: 0},
		{name: "the daemon exit overrules an earlier Dispatch park", change: func(t *testing.T, _ *window.Window, root *window.Issue) {
			root.Timeline.Leaves = []window.Leave{{At: at(t, "09:00"), Status: "backlog"}}
			root.Status = append(root.Status,
				window.StatusAt{At: at(t, "08:15"), Status: "backlog"},
				window.StatusAt{At: at(t, "09:30"), Status: "in_progress"})
		}, hours: 1},
		{name: "a reversed Dispatch-only park is no exit", change: func(t *testing.T, _ *window.Window, root *window.Issue) {
			root.Status = append(root.Status,
				window.StatusAt{At: at(t, "08:30"), Status: "backlog"},
				window.StatusAt{At: at(t, "09:00"), Status: "in_progress"})
		}, hours: 2},
		{name: "Dispatch todo alone does not reverse a park", change: func(t *testing.T, _ *window.Window, root *window.Issue) {
			root.Status = append(root.Status,
				window.StatusAt{At: at(t, "08:30"), Status: "backlog"},
				window.StatusAt{At: at(t, "09:00"), Status: "todo"})
		}, hours: 0.5},
		{name: "linger expiry and closure do not readmit", change: func(t *testing.T, _ *window.Window, root *window.Issue) {
			root.Timeline.Lingers = []window.Linger{{
				At: at(t, "08:30"), Until: at(t, "09:00"), Closed: at(t, "09:30"),
			}}
		}, hours: 0.5},
		{name: "a daemon done move stops the tree", change: func(t *testing.T, _ *window.Window, root *window.Issue) {
			root.Timeline.Moves = []window.PhaseMove{{At: at(t, "08:30"), From: "planning", To: "done"}}
			root.Status = append(root.Status, window.StatusAt{At: at(t, "09:00"), Status: "in_progress"})
		}, hours: 0.5},
		{name: "an exit at the entry instant stops no generation", change: func(t *testing.T, _ *window.Window, root *window.Issue) {
			root.Timeline.Leaves = []window.Leave{{At: at(t, "06:00"), Status: "backlog"}}
		}, hours: 2},
		{name: "the return fences out old and same-instant exits", change: func(t *testing.T, _ *window.Window, root *window.Issue) {
			root.Timeline.Leaves = []window.Leave{
				{At: at(t, "07:30"), Status: "backlog"},
				{At: at(t, "08:30"), Status: "backlog"},
			}
			root.Timeline.Entries = append(root.Timeline.Entries,
				window.Entry{At: at(t, "08:30"), Tree: root.Key, Generation: 2, Reopen: true})
		}, hours: 1.5},
		{name: "a missing root proves no stop", change: func(_ *testing.T, w *window.Window, root *window.Issue) {
			delete(w.Issues, root.Key)
		}, hours: 2},
		{name: "a root with no arrival proves no stop", change: func(t *testing.T, _ *window.Window, root *window.Issue) {
			root.Status, root.Labels, root.Timeline.Entries = nil, nil, nil
			root.Timeline.Leaves = []window.Leave{{At: at(t, "07:30"), Status: "backlog"}}
		}, hours: 2},
		{name: "a future root entry proves no earlier stop", change: func(t *testing.T, _ *window.Window, root *window.Issue) {
			root.Status, root.Labels = nil, nil
			root.Timeline.Entries = entered(t, root.Key, "11:00")
			root.Timeline.Leaves = []window.Leave{{At: at(t, "08:30"), Status: "backlog"}}
		}, hours: 2},
		{name: "a live root proves no exemption", hours: 2},
		{name: "an unknown rule stays conservative even in a stopped tree", rule: "unknown-rule",
			change: func(t *testing.T, _ *window.Window, root *window.Issue) {
				root.Timeline.Leaves = []window.Leave{{At: at(t, "07:30"), Status: "backlog"}}
			}, hours: 2},
		{name: "an opaque rule stays conservative even in a stopped tree", rule: "test-draw+cap=1",
			change: func(t *testing.T, _ *window.Window, root *window.Issue) {
				root.Timeline.Leaves = []window.Leave{{At: at(t, "07:30"), Status: "backlog"}}
			}, hours: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w, root := recordedTreeDemandWindow(t, phase.Merging)
			if row.rule != "" {
				w = recordedBy(w, row.rule)
			}
			if row.change != nil {
				row.change(t, &w, root)
			}
			card := Score(w)
			requireSlotDemandCard(t, card, row.hours/2, row.hours)
			exposure := row.hours
			if row.rule != "" {
				exposure = 0
			}
			if math.Abs(card.R3.UnknownBindingIssueHours-exposure) > 1e-9 {
				t.Errorf("unknown-binding exposure = %g; want %g", card.R3.UnknownBindingIssueHours, exposure)
			}
			if card.InFlight != (Occupancy{Average: 2, Max: 2, Hours: 4}) ||
				card.PastReviewNotHolding != (Occupancy{Average: 1, Max: 1, Hours: 2}) ||
				card.PastReviewHolding != (Occupancy{}) {
				t.Errorf("tree demand changed flight or past-review occupancy: %+v, %+v, %+v",
					card.InFlight, card.PastReviewNotHolding, card.PastReviewHolding)
			}
		})
	}
}

// The member stays in flight after its root stops. Reading (b) keeps both hours,
// while reading (a), the priority pairs and the pod charge keep only the live-tree hours.
func TestRecordedStoppedTreeKeepsFlightAndStartedWithoutSlot(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		stop  string
		hours float64
	}{
		{"07:30", 0},
		{"09:00", 1},
	} {
		t.Run(row.stop, func(t *testing.T) {
			t.Parallel()
			w, root := recordedTreeDemandWindow(t, phase.Implementing)
			root.Timeline.Leaves = []window.Leave{{At: at(t, row.stop), Status: "backlog"}}
			card := Score(w)
			wantWait := Occupancy{}
			if row.hours > 0 {
				wantWait = Occupancy{Average: row.hours / 2, Max: 1, Hours: row.hours}
			}
			if card.WaitOnlyForSlot != wantWait ||
				card.StartedWithoutSlot != (Occupancy{Average: 1, Max: 1, Hours: 2}) ||
				card.InFlight != (Occupancy{Average: 2, Max: 2, Hours: 4}) {
				t.Errorf("readings (a), (b) and flight = %+v, %+v, %+v; want %+v, 2 issue-hours and 4 issue-hours",
					card.WaitOnlyForSlot, card.StartedWithoutSlot, card.InFlight, wantWait)
			}
			share := row.hours / 2
			if card.PriorityTaken != (PriorityTaken{Rule: share, Rank: share, PriorityFirst: share}) ||
				card.WaitingPodHours == nil || math.Abs(*card.WaitingPodHours-row.hours) > 1e-9 {
				t.Errorf("priority pairs and pods disagree with live-tree demand: %+v, %v", card.PriorityTaken, card.WaitingPodHours)
			}
			if card.SlotHoursNoTurn != 2 || card.SlotHoursInTurn != 0 ||
				card.PastReviewHolding != (Occupancy{}) || card.PastReviewNotHolding != (Occupancy{}) {
				t.Errorf("tree demand changed slot or past-review occupancy: %+v", card)
			}
		})
	}
}

// The old root is stopped throughout. Ownership moves at 08:30 to a root that stops at
// 09:15 and really returns at 09:45, leaving 45 + 15 = 60 minutes of demand. Its lifecycle
// must be collected even though it owns no work at the window's start.
func TestRecordedSlotDemandFollowsRecordedTreeOwnership(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(*testing.T, *window.Window, *window.Issue)
		hours  float64
	}{
		{name: "an entry moves to another tree", change: func(t *testing.T, w *window.Window, _ *window.Issue) {
			w.Issues["ACME-1"].Timeline.Entries[0].Trees = []window.TreeAt{{At: at(t, "08:30"), Tree: "ACME-4"}}
		}, hours: 1},
		{name: "a later entry names another tree", change: func(t *testing.T, w *window.Window, _ *window.Issue) {
			member := w.Issues["ACME-1"]
			member.Timeline.Entries = append(member.Timeline.Entries,
				window.Entry{At: at(t, "08:30"), Tree: "ACME-4", Generation: 2, Reopen: true})
			member.Timeline.Segments = []window.WorkSegment{
				work(t, phase.Merging, "07:00", "08:30"), work(t, phase.Merging, "08:30", "11:00"),
			}
		}, hours: 1},
		{name: "an entry still overrules a different Dispatch parent", change: func(t *testing.T, w *window.Window, _ *window.Issue) {
			w.Issues["ACME-1"].Parents = []window.ParentLink{{Parent: "ACME-4", From: at(t, "06:00")}}
		}, hours: 0},
		{name: "the fallback parent changes", change: func(t *testing.T, w *window.Window, _ *window.Issue) {
			member := w.Issues["ACME-1"]
			member.Timeline.Entries = nil
			member.Parents = []window.ParentLink{
				{Parent: "ACME-3", From: at(t, "06:00"), To: at(t, "08:30")},
				{Parent: "ACME-4", From: at(t, "08:30")},
			}
		}, hours: 1},
		{name: "a fallback ancestors parent changes", change: func(t *testing.T, w *window.Window, middle *window.Issue) {
			w.Issues["ACME-1"].Timeline.Entries = nil
			w.Issues["ACME-1"].Parents = []window.ParentLink{{Parent: middle.Key, From: at(t, "06:00")}}
			middle.Parents = []window.ParentLink{
				{Parent: "ACME-3", From: at(t, "06:00"), To: at(t, "08:30")},
				{Parent: "ACME-4", From: at(t, "08:30")},
			}
		}, hours: 1},
		{name: "a fallback ancestors entry changes tree", change: func(t *testing.T, w *window.Window, middle *window.Issue) {
			w.Issues["ACME-1"].Timeline.Entries = nil
			w.Issues["ACME-1"].Parents = []window.ParentLink{{Parent: middle.Key, From: at(t, "06:00")}}
			inTree(t, middle, "ACME-3", "06:00")
			middle.Timeline.Entries[0].Trees = []window.TreeAt{{At: at(t, "08:30"), Tree: "ACME-4"}}
		}, hours: 1},
		{name: "a fallback ancestors later entry changes tree", change: func(t *testing.T, w *window.Window, middle *window.Issue) {
			w.Issues["ACME-1"].Timeline.Entries = nil
			w.Issues["ACME-1"].Parents = []window.ParentLink{{Parent: middle.Key, From: at(t, "06:00")}}
			inTree(t, middle, "ACME-3", "06:00")
			middle.Timeline.Entries = append(middle.Timeline.Entries,
				window.Entry{At: at(t, "08:30"), Tree: "ACME-4", Generation: 2, Reopen: true})
		}, hours: 1},
		{name: "a fallback link ends without a replacement", change: func(t *testing.T, w *window.Window, middle *window.Issue) {
			w.Issues["ACME-1"].Timeline.Entries = nil
			w.Issues["ACME-1"].Parents = []window.ParentLink{{Parent: middle.Key, From: at(t, "06:00")}}
			middle.Parents = []window.ParentLink{{Parent: "ACME-3", From: at(t, "06:00"), To: at(t, "08:30")}}
			middle.Timeline.Leaves = []window.Leave{{At: at(t, "09:15"), Status: "backlog"}}
			middle.Timeline.Entries = []window.Entry{{At: at(t, "09:45"), Tree: middle.Key, Generation: 2, Reopen: true}}
		}, hours: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w, old := recordedTreeDemandWindow(t, phase.Merging)
			old.Timeline.Leaves = []window.Leave{{At: at(t, "07:30"), Status: "backlog"}}
			next := ranked(t, fixtureIssue(t, "ACME-4", "06:00"), "a")
			next.Timeline.Entries = append(entered(t, next.Key, "06:00"),
				window.Entry{At: at(t, "09:45"), Tree: next.Key, Generation: 2, Reopen: true})
			next.Timeline.Leaves = []window.Leave{{At: at(t, "09:15"), Status: "backlog"}}
			w.Issues[next.Key] = next
			middle := ranked(t, fixtureIssue(t, "ACME-5", "06:00"), "a")
			w.Issues[middle.Key] = middle
			row.change(t, &w, middle)
			card := Score(w)
			requireSlotDemandCard(t, card, row.hours/2, row.hours)
			if math.Abs(card.R3.UnknownBindingIssueHours-row.hours) > 1e-9 {
				t.Errorf("unknown-binding exposure = %g; want %g", card.R3.UnknownBindingIssueHours, row.hours)
			}
		})
	}
}

// Neither course has a member event at 09:00. Changing only a root's rank reverses the
// one pair then, so it is priority-taken for one of the two hours, not both.
func TestRecordedPriorityTakenFollowsRootRankChanges(t *testing.T) {
	t.Parallel()
	for _, holder := range []bool{false, true} {
		name := "the waiters root"
		if holder {
			name = "the holders root"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, root := recordedTreeDemandWindow(t, phase.Merging)
			rank := "zz"
			if holder {
				root = ranked(t, fixtureIssue(t, "ACME-4", "06:00"), "z")
				root.Timeline.Entries = entered(t, root.Key, "06:00")
				w.Issues[root.Key] = root
				inTree(t, w.Issues["ACME-2"], root.Key, "06:00")
				rank = "0"
			}
			root.Rank = append(root.Rank, window.RankAt{At: at(t, "09:00"), Rank: rank})
			requireSlotDemandCard(t, Score(w), 0.5, 2)
		})
	}
}
