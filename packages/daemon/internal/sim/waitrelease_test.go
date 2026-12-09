package sim

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// Slot retention does not erase the architect's measured link wait or admit its first worker
// through that link. The slot becomes available at the gate's first opening, not at the link.
func TestNativeDesignLinkWaitRetainsSlotWithoutChangingWaitsOrEligibility(t *testing.T) {
	t.Parallel()
	for _, admission := range []string{"legion-v20.42.5", "legion-v22.14.1", "main"} {
		t.Run(admission, func(t *testing.T) {
			t.Parallel()
			root := fixtureIssue(t, "ACME-1", "09:00",
				work(t, phase.Admitted, "09:00", "11:00"), work(t, phase.Planning, "11:00", "12:00"))
			root.Timeline.Entries = entered(t, root.Key, "09:00")
			root.Gates = gateEvents(t, "09:15", "12:00")
			root.BlockedBy = []window.BlockLink{{Blocker: "ACME-2", From: at(t, "10:00"), To: at(t, "13:00")}}
			next := fixtureIssue(t, "ACME-3", "10:30", work(t, phase.Planning, "10:30", "11:00"))
			got := runFixture(t, fixtureWindow(t, 1, root, waitFactIssue(t, "ACME-2", ""), next),
				Options{Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1})
			requireIssues(t, got, map[string]IssueResult{
				root.Key: ran(t, "09:00", []string{"09:00-12:00", "13:00-14:00"}, "14:00"),
				"ACME-2": ran(t, "", nil, ""),
				next.Key: ran(t, "12:00", []string{"12:00-12:30"}, "12:30"),
			})
			if waited := got.Scorecard.Waits[EndedByLinkRemoved]; waited != (WaitHours{Count: 1, Hours: 3}) {
				t.Errorf("measured link wait = %+v; want one three-hour wait", waited)
			}
		})
	}
}

// Each decision reads a real carried holder from a fixture window, then offers the cap's only
// row to another candidate. The two wait kinds are supplied independently: waitsOf's exclusions
// precede gathering either list, even where start-eligibility precedence would report a gate.
func TestNativeWaitReleaseExclusionsKeepActualCapacity(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(*testing.T, *window.Issue, *window.Window)
		keep   bool
	}{
		{name: "no registered step", keep: true},
		{name: "registered closed", keep: true, change: func(t *testing.T, root *window.Issue, w *window.Window) {
			root.Gates = []window.GateEvent{{At: at(t, "09:15"), Kind: "registered", Artifact: "spec", Version: 1}}
		}},
		{name: "every required step opened", change: func(t *testing.T, root *window.Issue, w *window.Window) {
			root.Gates = openedGate(t, "09:15")
		}},
		{name: "opened then closed", change: func(t *testing.T, root *window.Issue, w *window.Window) {
			root.Gates = append(openedGate(t, "09:15"),
				window.GateEvent{At: at(t, "09:30"), Kind: "closed", Artifact: "art-1", Version: 2})
		}},
		{name: "a criteria row joining after release cannot undo it", change: func(t *testing.T, root *window.Issue, w *window.Window) {
			w.GateSteps = []string{"spec"}
			root.Gates = append(openedGate(t, "09:15"),
				window.GateEvent{At: at(t, "09:30"), Kind: "registered", Step: "criteria", Artifact: "criteria", Version: 1})
		}},
		{name: "reregistration cannot forget an opening", change: func(t *testing.T, root *window.Issue, w *window.Window) {
			root.Gates = append(openedGate(t, "09:15"),
				window.GateEvent{At: at(t, "09:30"), Kind: "registered", Step: "spec", Artifact: "replacement", Version: 1})
		}},
		{name: "an obsolete verdict never opened the step", keep: true, change: func(t *testing.T, root *window.Issue, w *window.Window) {
			root.Gates = []window.GateEvent{
				{At: at(t, "09:15"), Kind: "registered", Step: "spec", Artifact: "spec", Version: 2},
				{At: at(t, "09:30"), Kind: "approved", Artifact: "spec", Version: 1},
			}
		}},
		{name: "one of two required steps opened", keep: true, change: func(t *testing.T, root *window.Issue, w *window.Window) {
			w.GateSteps = []string{"spec", "plan"}
			root.Gates = []window.GateEvent{
				{At: at(t, "09:15"), Kind: "registered", Step: "spec", Artifact: "spec", Version: 1, Open: true},
				{At: at(t, "09:30"), Kind: "registered", Step: "plan", Artifact: "plan", Version: 1},
			}
		}},
		{name: "required steps opened at different times", change: func(t *testing.T, root *window.Issue, w *window.Window) {
			w.GateSteps = []string{"spec", "plan"}
			root.Gates = []window.GateEvent{
				{At: at(t, "09:15"), Kind: "registered", Step: "spec", Artifact: "spec", Version: 1, Open: true},
				{At: at(t, "09:20"), Kind: "closed", Artifact: "spec", Version: 2},
				{At: at(t, "09:30"), Kind: "registered", Step: "plan", Artifact: "plan", Version: 1, Open: true},
			}
		}},
		{name: "an admitted child is not the architect", change: func(t *testing.T, root *window.Issue, w *window.Window) {
			root.Timeline.Entries[0].Tree = "ACME-9"
			w.Issues["ACME-9"] = fixtureIssue(t, "ACME-9", "08:00")
		}},
		{name: "an external Dispatch parent does not change own-root identity", keep: true, change: func(t *testing.T, root *window.Issue, w *window.Window) {
			root.Parents = []window.ParentLink{{Parent: "ACME-9", From: at(t, "08:00")}}
			w.Issues["ACME-9"] = fixtureIssue(t, "ACME-9", "08:00")
		}},
		{name: "unanswered person", keep: true, change: func(t *testing.T, root *window.Issue, w *window.Window) {
			root.Gates = openedGate(t, "09:00")
			root.Timeline.Segments = []window.WorkSegment{
				work(t, phase.Admitted, "09:00", "09:15"),
				work(t, phase.AwaitingPerson, "09:15", "11:00"),
				work(t, phase.Admitted, "12:00", "18:00"),
			}
		}},
		{name: "answered person before resume", keep: true, change: func(t *testing.T, root *window.Issue, w *window.Window) {
			root.Gates = openedGate(t, "09:00")
			root.Timeline.Segments = []window.WorkSegment{
				work(t, phase.Admitted, "09:00", "09:15"),
				work(t, phase.AwaitingPerson, "09:15", "09:30"),
				work(t, phase.Admitted, "12:00", "18:00"),
			}
		}},
		{name: "a future person wait is not a resume", change: func(t *testing.T, root *window.Issue, w *window.Window) {
			root.Gates = openedGate(t, "09:00")
			root.Timeline.Segments = []window.WorkSegment{
				work(t, phase.Admitted, "09:00", "09:30"),
				work(t, phase.AwaitingPerson, "12:00", "18:00"),
			}
		}},
	} {
		for _, admission := range []string{"legion-v20.42.5", "legion-v22.14.1", "main", "legion-v19.57.3+waits=link,children"} {
			for _, wait := range []string{WaitLink, WaitChildren} {
				t.Run(row.name+"/"+admission+"/"+wait, func(t *testing.T) {
					t.Parallel()
					root := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Admitted, "09:00", "18:00"))
					root.Status = append(root.Status, window.StatusAt{At: at(t, "09:01"), Status: "in_progress"})
					root.Timeline.Entries = entered(t, root.Key, "09:00")
					root.Timeline.Slots = []window.SlotSpan{{Start: at(t, "09:00")}}
					w := fixtureWindow(t, 1, root)
					w.From, w.To = at(t, "10:00"), at(t, "11:00")
					if row.change != nil {
						row.change(t, root, &w)
					}
					r, err := prepare(w, Options{Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1})
					if err != nil {
						t.Fatal(err)
					}
					holder := r.issues[root.Key]
					if !holder.slot {
						t.Fatal("fixture did not carry its slot into the window")
					}
					state := r.stateOf(holder, wait)
					got := r.admission.Pass(Pass{At: w.From, Kind: PassLink, Cap: 1,
						Holding: []IssueState{state}, Line: []IssueState{{Key: "ACME-3", Phase: phase.Planning}}})
					keep := row.keep && admission != "legion-v19.57.3+waits=link,children"
					want := Decision{Release: []string{root.Key}, Start: []Start{{Key: "ACME-3", Slot: true}}}
					if keep {
						want = Decision{}
					}
					if !reflect.DeepEqual(got, want) {
						t.Errorf("slot decision = %+v; want %+v", got, want)
					}
					// Neither an exemption nor its cached reading can overrule a stopped tree
					// or a phase that keeps no slot.
					for _, stopped := range []bool{false, true} {
						precedence := state
						precedence.TreeStopped = stopped
						if !stopped {
							precedence.Phase = phase.Done
						}
						got := r.admission.Pass(Pass{At: w.From, Kind: PassTree, Cap: 1, Holding: []IssueState{precedence}})
						if !reflect.DeepEqual(got.Release, []string{root.Key}) {
							t.Errorf("release precedence (stopped=%v) = %+v; want %s released", stopped, got, root.Key)
						}
					}
				})
			}
		}
	}
}

func TestNativeDesignWaitReleaseResetsAtReadmission(t *testing.T) {
	t.Parallel()
	for _, admission := range []string{"legion-v20.42.5", "legion-v22.14.1", "main"} {
		t.Run(admission, func(t *testing.T) {
			t.Parallel()
			w := readmittedFixture(t, "14:00")
			root := w.Issues["ACME-1"]
			root.Timeline.Segments = append(root.Timeline.Segments[:2], work(t, phase.Admitted, "12:00", "17:00"))
			root.Timeline.Leaves = root.Timeline.Leaves[:1]
			root.BlockedBy = []window.BlockLink{{Blocker: "ACME-2", From: at(t, "12:15")}}
			w.Issues["ACME-2"] = waitFactIssue(t, "ACME-2", "")
			next := fixtureIssue(t, "ACME-3", "12:30", work(t, phase.Planning, "12:30", "13:00"))
			w.Issues[next.Key] = next
			w.Caps[0].Cap, w.To = 1, at(t, "16:00")
			got := runFixture(t, w, Options{Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1})
			want := []SlotSpan{{Taken: at(t, "09:00"), Given: at(t, "10:30")}, {Taken: at(t, "12:00"), Given: at(t, "14:00")}}
			if !reflect.DeepEqual(got.Issues[root.Key].Slots, want) {
				t.Errorf("root slots = %+v; want %+v", got.Issues[root.Key].Slots, want)
			}
			if start := got.Issues[next.Key].FirstStart; !start.Equal(at(t, "14:00")) {
				t.Errorf("next start = %s; want 14:00", start)
			}
		})
	}
}

// The answered wait still owns its row while the unchanged link eligibility holds its resume.
// Once the architect actually resumes, a new link gives that row back normally.
func TestNativePersonWaitKeepsSlotThroughAnswerUntilResume(t *testing.T) {
	t.Parallel()
	for _, admission := range []string{"legion-v20.42.5", "legion-v22.14.1", "main"} {
		t.Run(admission, func(t *testing.T) {
			t.Parallel()
			root := fixtureIssue(t, "ACME-1", "09:00",
				work(t, phase.Admitted, "09:00", "10:00"), work(t, phase.AwaitingPerson, "10:00", "11:00"),
				work(t, phase.Admitted, "12:00", "13:00"), work(t, phase.Planning, "13:00", "14:00"))
			root.Timeline.Entries = entered(t, root.Key, "09:00")
			root.Gates = openedGate(t, "09:00")
			root.BlockedBy = []window.BlockLink{
				{Blocker: "ACME-2", From: at(t, "10:15"), To: at(t, "12:15")},
				{Blocker: "ACME-2", From: at(t, "12:30"), To: at(t, "13:30")},
			}
			next := fixtureIssue(t, "ACME-3", "10:30", work(t, phase.Planning, "10:30", "11:30"))
			got := runFixture(t, fixtureWindow(t, 1, root, waitFactIssue(t, "ACME-2", ""), next),
				Options{Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1})
			requireIssues(t, got, map[string]IssueResult{
				root.Key: ran(t, "09:00", []string{"09:00-12:30", "13:30-14:30"}, "14:30"),
				"ACME-2": ran(t, "", nil, ""),
				next.Key: ran(t, "12:30", []string{"12:30-13:30"}, "13:30"),
			})
		})
	}
}

// A pre-window admitted visit is the shape of a carried design slot. No first start or flight
// is invented at the window boundary, and a tick before the gate's opening cannot release it.
func TestNativePreWindowDesignWaitKeepsItsCarriedSlot(t *testing.T) {
	t.Parallel()
	root := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Admitted, "09:00", "18:00"))
	root.Timeline.Entries = entered(t, root.Key, "09:00")
	root.Timeline.Slots = []window.SlotSpan{{Start: at(t, "09:00")}}
	root.Gates = gateEvents(t, "09:15", "12:00")
	root.BlockedBy = []window.BlockLink{{Blocker: "ACME-2", From: at(t, "09:30")}}
	next := fixtureIssue(t, "ACME-3", "10:30", work(t, phase.Planning, "10:30", "11:30"))
	w := fixtureWindow(t, 1, root, waitFactIssue(t, "ACME-2", ""), next)
	w.From, w.To = at(t, "10:00"), at(t, "14:00")
	w.TickInterval = window.Duration(15 * time.Minute)
	got := runFixture(t, w, Options{Admission: "legion-v22.14.1", Merge: "recorded", Priority: "rank", Seed: 1})
	want := []SlotSpan{{Taken: w.From, Given: at(t, "12:00")}}
	if actual := got.Issues[root.Key]; !reflect.DeepEqual(actual.Slots, want) || !actual.FirstStart.IsZero() {
		t.Errorf("carried root = %+v; want slots %+v and no new first start", actual, want)
	}
	if start := got.Issues[next.Key].FirstStart; !start.Equal(at(t, "12:00")) {
		t.Errorf("next start = %s; want 12:00", start)
	}
}
