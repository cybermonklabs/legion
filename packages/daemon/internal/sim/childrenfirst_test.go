package sim

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// The tests of this file hold which parent an open child holds, rule by rule, to the daemon's
// own judgement of it. Every recorded release held only the first phase of a parent standing at
// admitted, while its tree's design gate stood open and its tree ran (record.ChildrenFirstCandidates
// at legion-v19.57.3, legion-v20.42.5 and legion-v22.14.1, and blockers.waitsOf, which reads only
// that judgement's waits); the daemon's own rule also holds each later start of a parent whose
// phases have started, whatever its gate reads, by moving it into awaiting_children
// (record.StartedParents, workflow's awaitChildren).

// childrenWaitsOf is the count and the hours of the waits on open children the run counted over
// its window, each ended by the last open child closing.
func childrenWaitsOf(got Result) WaitHours {
	return got.Scorecard.Waits[EndedByChildrenClosed]
}

// gateEvents is the design gate of a tree root as the record holds it: registered closed at
// registered, and opened at opened, or never where opened is "".
func gateEvents(t *testing.T, registered, opened string) []window.GateEvent {
	t.Helper()
	events := []window.GateEvent{{At: at(t, registered), Kind: "registered", Artifact: "art-1", Step: "spec", Version: 1}}
	if opened != "" {
		events = append(events, window.GateEvent{At: at(t, opened), Kind: "opened", Artifact: "art-1", Version: 1, Open: true})
	}
	return events
}

// openedGate is the design gate of a tree root whose architect registers its spec at registered
// standing approved, which opens it in the same act: the gate a tree's members need open before
// their first worker phase (record.TreeGate.Open).
func openedGate(t *testing.T, registered string) []window.GateEvent {
	t.Helper()
	return []window.GateEvent{{At: at(t, registered), Kind: "registered", Artifact: "art-1", Step: "spec", Version: 1, Open: true}}
}

// entered is the daemon's entry of an issue into the workflow at at, in the tree tree: the tree
// root its record names.
func entered(t *testing.T, tree, clock string) []window.Entry {
	t.Helper()
	return []window.Entry{{At: at(t, clock), Tree: tree, Generation: 1}}
}

// startedParentFixture is a parent, whose design gate stands open from 10:00, that plans from
// 10:00 to 11:00, implements to 13:00 and tests to 14:00, and a child filed under it at 11:30,
// while it implements, that plans to 13:30: the child stands open over the parent's implementing
// and over the start of its testing.
func startedParentFixture(t *testing.T) window.Window {
	t.Helper()
	parent := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "10:00", "11:00"),
		work(t, phase.Implementing, "11:00", "13:00"), work(t, phase.Testing, "13:00", "14:00"))
	parent.Gates = openedGate(t, "10:00")
	child := fixtureIssue(t, "ACME-2", "11:30", work(t, phase.Planning, "11:30", "13:30"))
	child.Parents = []window.ParentLink{{Parent: "ACME-1", From: at(t, "11:30")}}
	return fixtureWindow(t, 2, parent, child)
}

// Under each recorded release an open child holds no parent whose phases have started: the
// parent is no children-first candidate once it stands past admitted, so it keeps the slot its
// phase keeps and starts its testing at its own moment, while the child is still open. Under
// the daemon's own rule the same child moves the parent into awaiting_children: its implementing
// stops with its slot given back, and what is left of it starts again when the child closes.
func TestAnOpenChildHoldsAStartedParentOnlyUnderTheDaemonsOwnRule(t *testing.T) {
	t.Parallel()
	// Each recorded release: the parent keeps its slot from 10:00 to its done at 14:00 and
	// tests from 13:00, half an hour before its child closes, and no wait on children stands.
	released := map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-14:00"}, "14:00"),
		"ACME-2": ran(t, "11:30", []string{"11:30-13:30"}, "13:30"),
	}
	for _, row := range []struct {
		admission string
		want      map[string]IssueResult
		waits     WaitHours
	}{
		{admission: "legion-v19.57.3", want: released},
		{admission: "legion-v20.42.5", want: released},
		{admission: "legion-v22.14.1", want: released},
		{
			// The daemon's own rule: at 11:30 the implementing stops with an hour and a half
			// left and the slot comes back; the child closes at 13:30, the rest of the
			// implementing runs to 15:00 and the testing to 16:00. The parent waited on its
			// child for the two hours from 11:30.
			admission: "main",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-11:30", "13:30-16:00"}, "16:00"),
				"ACME-2": ran(t, "11:30", []string{"11:30-13:30"}, "13:30"),
			},
			waits: WaitHours{Count: 1, Hours: 2},
		},
	} {
		t.Run(row.admission, func(t *testing.T) {
			t.Parallel()
			got := runFixture(t, startedParentFixture(t), Options{
				Admission: row.admission, Merge: "recorded", Priority: "rank", Seed: 1,
			})
			requireIssues(t, got, row.want)
			if waits := childrenWaitsOf(got); waits != row.waits {
				t.Errorf("the run counted %+v of waits on children; want %+v", waits, row.waits)
			}
		})
	}
}

// admittedParentFixture is a tree root whose architect writes the design from 10:00 to 11:00
// under a gate registered closed at 10:15 that opens at 11:00, and whose planning the record
// shows from 11:00 to 12:00; and a child the architect files at 10:30, in backlog, released at
// 11:00 and planning to 12:30. The root's own first worker phase falls due at 11:00, while the
// child is open.
func admittedParentFixture(t *testing.T) window.Window {
	t.Helper()
	root := fixtureIssue(t, "ACME-1", "10:00",
		work(t, phase.Admitted, "10:00", "11:00"), work(t, phase.Planning, "11:00", "12:00"))
	root.Gates = gateEvents(t, "10:15", "11:00")
	child := fixtureIssue(t, "ACME-2", "11:00", work(t, phase.Planning, "11:00", "12:30"))
	child.Status = append([]window.StatusAt{{At: at(t, "10:30"), Status: "backlog"}}, child.Status...)
	child.Parents = []window.ParentLink{{Parent: "ACME-1", From: at(t, "10:30")}}
	w := fixtureWindow(t, 2, root, child)
	w.GateSteps = []string{"spec"}
	return w
}

// A parent standing at admitted waits for its open child before its own first worker phase,
// under every rule, from the moment its tree's gate opens: the root stands at admitted between
// its architect's work and its planning, which is work it has not started. Release 19.57.3 gave
// no slot back for the wait; the later releases and the daemon's own rule do. The wait begins at
// the gate's opening, not at the child's filing, which the closed gate held as no wait on
// children at all.
func TestAnAdmittedParentWaitsForItsChildFromItsGatesOpening(t *testing.T) {
	t.Parallel()
	child := ran(t, "11:00", []string{"11:00-12:30"}, "12:30")
	for _, row := range []struct {
		admission string
		root      IssueResult
	}{
		// The root holds its slot through the wait, and plans from 12:30 to 13:30.
		{admission: "legion-v19.57.3", root: ran(t, "10:00", []string{"10:00-13:30"}, "13:30")},
		// The root gives its slot back at 11:00 and takes one again for its planning at 12:30.
		{admission: "legion-v20.42.5", root: ran(t, "10:00", []string{"10:00-11:00", "12:30-13:30"}, "13:30")},
		{admission: "legion-v22.14.1", root: ran(t, "10:00", []string{"10:00-11:00", "12:30-13:30"}, "13:30")},
		{admission: "main", root: ran(t, "10:00", []string{"10:00-11:00", "12:30-13:30"}, "13:30")},
	} {
		t.Run(row.admission, func(t *testing.T) {
			t.Parallel()
			got := runFixture(t, admittedParentFixture(t), Options{
				Admission: row.admission, Merge: "recorded", Priority: "rank", Seed: 1,
			})
			requireIssues(t, got, map[string]IssueResult{"ACME-1": row.root, "ACME-2": child})
			// One wait on children, from the gate's opening at 11:00 to the child's close at
			// 12:30.
			if waits, want := childrenWaitsOf(got), (WaitHours{Count: 1, Hours: 1.5}); waits != want {
				t.Errorf("the run counted %+v of waits on children; want %+v", waits, want)
			}
		})
	}
}

// A root's design gate registered closed holds no children-first wait: before the gate opens,
// an open child under the root is no wait of it, whether the child was filed before the root's
// architect started or while it works. The root is admitted and its architect writes the design
// from 10:00 to 12:00 on the slot it takes; the child, in backlog and never worked, closes at
// 12:30; the gate opens at 13:00, where the root's planning starts and runs to 14:00, waiting on
// no child.
func TestAClosedGateMakesNoChildrenWaitWhileTheArchitectWorks(t *testing.T) {
	t.Parallel()
	for _, filed := range []string{"09:30", "10:30"} {
		for _, admission := range recordedReleases {
			t.Run(admission+" with the child filed at "+filed, func(t *testing.T) {
				t.Parallel()
				root := fixtureIssue(t, "ACME-1", "10:00",
					work(t, phase.Admitted, "10:00", "12:00"), work(t, phase.Planning, "13:00", "14:00"))
				root.Gates = gateEvents(t, "09:00", "13:00")
				child := &window.Issue{
					Key: "ACME-3", Project: "ACME",
					Status:  []window.StatusAt{{At: at(t, filed), Status: "backlog"}, {At: at(t, "12:30"), Status: "done"}},
					Parents: []window.ParentLink{{Parent: "ACME-1", From: at(t, filed)}},
				}
				w := fixtureWindow(t, 2, root, child)
				w.GateSteps = []string{"spec"}
				got := runFixture(t, w, Options{Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1})
				requireIssues(t, got, map[string]IssueResult{
					"ACME-1": ran(t, "10:00", []string{"10:00-14:00"}, "14:00"),
					"ACME-3": ran(t, "", nil, ""),
				})
				if waits := childrenWaitsOf(got); waits != (WaitHours{}) {
					t.Errorf("the run counted %+v of waits on children; want none", waits)
				}
			})
		}
	}
}

// ownTreeFixture is an issue that the daemon's entry names its own tree root while Dispatch
// links it under ACME-1, the root of another tree, from 09:00: ACME-2's architect writes its
// design from 10:00 to 11:00 and its planning falls due at 11:00; ACME-3 is filed under ACME-2
// at 09:45, in backlog, enters ACME-2's tree when it is released at 11:00 and plans to 12:30.
// otherGate is ACME-1's gate and ownGate ACME-2's.
func ownTreeFixture(t *testing.T, otherGate, ownGate []window.GateEvent) window.Window {
	t.Helper()
	other := &window.Issue{
		Key: "ACME-1", Project: "ACME",
		Status:   []window.StatusAt{{At: at(t, "09:00"), Status: "todo"}},
		Labels:   []window.LabelsAt{{At: at(t, "09:00"), Labels: []string{"legion"}}},
		Gates:    otherGate,
		Timeline: window.IssueTimeline{Entries: entered(t, "ACME-1", "09:00")},
	}
	own := fixtureIssue(t, "ACME-2", "10:00",
		work(t, phase.Admitted, "10:00", "11:00"), work(t, phase.Planning, "11:00", "12:00"))
	own.Parents = []window.ParentLink{{Parent: "ACME-1", From: at(t, "09:00")}}
	own.Gates = ownGate
	own.Timeline.Entries = entered(t, "ACME-2", "10:00")
	child := fixtureIssue(t, "ACME-3", "11:00", work(t, phase.Planning, "11:00", "12:30"))
	child.Status = append([]window.StatusAt{{At: at(t, "09:45"), Status: "backlog"}}, child.Status...)
	child.Parents = []window.ParentLink{{Parent: "ACME-2", From: at(t, "09:45")}}
	child.Timeline.Entries = entered(t, "ACME-2", "11:00")
	w := fixtureWindow(t, 2, other, own, child)
	w.GateSteps = []string{"spec"}
	return w
}

// Children-first reads the gate of the tree the daemon's entry names, not of the tree at the
// top of the Dispatch links: ACME-2 is its own tree's root, so ACME-1's gate holds neither it
// nor the child of its own tree, and its own gate alone decides when its child holds its first
// worker phase. In both rows ACME-2's architect starts at 10:00 on its own gate, which holds no
// root that has never run; its gate opens at 11:00, its planning waits from then on ACME-3,
// which plans from 11:00 to 12:30, and runs from 12:30 to 13:30.
func TestChildrenFirstReadsTheGateOfTheTreeTheEntryNames(t *testing.T) {
	t.Parallel()
	for _, gates := range []struct {
		name             string
		other, ownGateOf func(t *testing.T) []window.GateEvent
		waits            WaitHours
	}{
		{
			// ACME-1's gate never opens; ACME-2's, registered closed by its architect at 10:15,
			// opens at 11:00.
			name:      "the other tree's gate stands closed",
			other:     func(t *testing.T) []window.GateEvent { return gateEvents(t, "09:00", "") },
			ownGateOf: func(t *testing.T) []window.GateEvent { return gateEvents(t, "10:15", "11:00") },
			waits:     WaitHours{Count: 1, Hours: 1.5},
		},
		{
			// ACME-1's gate is open throughout; ACME-2's holds no row from its entry at 10:00
			// until its architect registers it closed at 10:15, and opens at 11:00, so the child
			// filed at 09:45 holds nothing of ACME-2 before then.
			name: "the other tree's gate stands open",
			other: func(t *testing.T) []window.GateEvent {
				return []window.GateEvent{{At: at(t, "09:00"), Kind: "registered", Artifact: "art-0", Step: "spec", Version: 1, Open: true}}
			},
			ownGateOf: func(t *testing.T) []window.GateEvent { return gateEvents(t, "10:15", "11:00") },
			// ACME-1 is admitted at 09:00 with no work of its own yet. Its open
			// gate makes it wait on ACME-2 until that issue closes at 13:30:
			// another 4.5 hours, beside ACME-2's 1.5-hour wait on ACME-3.
			waits: WaitHours{Count: 2, Hours: 6},
		},
	} {
		for _, row := range []struct {
			admission string
			own       IssueResult
		}{
			{admission: "legion-v19.57.3", own: ran(t, "10:00", []string{"10:00-13:30"}, "13:30")},
			{admission: "legion-v20.42.5", own: ran(t, "10:00", []string{"10:00-11:00", "12:30-13:30"}, "13:30")},
			{admission: "legion-v22.14.1", own: ran(t, "10:00", []string{"10:00-11:00", "12:30-13:30"}, "13:30")},
		} {
			t.Run(gates.name+" under "+row.admission, func(t *testing.T) {
				t.Parallel()
				got := runFixture(t, ownTreeFixture(t, gates.other(t), gates.ownGateOf(t)), Options{
					Admission: row.admission, Merge: "recorded", Priority: "rank", Seed: 1,
				})
				requireIssues(t, got, map[string]IssueResult{
					"ACME-1": ran(t, "", nil, ""),
					"ACME-2": row.own,
					"ACME-3": ran(t, "11:00", []string{"11:00-12:30"}, "12:30"),
				})
				if waits, want := childrenWaitsOf(got), gates.waits; waits != want {
					t.Errorf("the run counted %+v of waits on children; want %+v", waits, want)
				}
			})
		}
	}
}

// Under the daemon's own rule an open child holds a started parent only in the phases whose start
// it holds (record.OpenChildHolds: planning to accepting), and before its merge and its retro
// only where it stood open when the parent's last step passed: a parent in merging, or whose
// next start is merging and under which the child came after that pass, is neither stopped nor
// held, as the daemon's StopForChildren leaves a parent in retro or merging alone and the pass of
// its last step held nothing. ACME-1 plans from 10:00 to 11:00 and merges, which keeps it no slot
// under the daemon's own rule with no approval bound to its head; ACME-2, a child the run runs no
// work of, hangs under it for the span the row names.
func TestAnOpenChildHoldsNoStartedParentInAPhaseTheDaemonHoldsNone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		merges, ends  string
		linked, until string
		parent        IssueResult
	}{
		{
			// The child comes at 11:30, while the merging recorded from 11:00 to 13:00 runs,
			// and the merging runs on to its end at 13:00.
			name: "a child comes while the parent merges", merges: "11:00", ends: "13:00",
			linked: "11:30", until: "12:30",
			parent: ran(t, "10:00", []string{"10:00-11:00"}, "13:00"),
		},
		{
			// The child hangs from 11:10 to 12:00, and the merging recorded from 11:30 to 12:30
			// starts when it falls due at 11:30.
			name: "a child stands open when the parent's merging falls due", merges: "11:30", ends: "12:30",
			linked: "11:10", until: "12:00",
			parent: ran(t, "10:00", []string{"10:00-11:00"}, "12:30"),
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			parent := fixtureIssue(t, "ACME-1", "10:00",
				work(t, phase.Planning, "10:00", "11:00"), work(t, phase.Merging, row.merges, row.ends))
			child := &window.Issue{
				Key: "ACME-2", Project: "ACME",
				Status:  []window.StatusAt{{At: at(t, row.linked), Status: "todo"}},
				Parents: []window.ParentLink{{Parent: "ACME-1", From: at(t, row.linked), To: at(t, row.until)}},
			}
			got := runFixture(t, fixtureWindow(t, 2, parent, child), Options{
				Admission: "main", Merge: "recorded", Priority: "rank", Seed: 1,
			})
			requireIssues(t, got, map[string]IssueResult{"ACME-1": row.parent, "ACME-2": ran(t, "", nil, "")})
		})
	}
}

// startedUnderClosedGateFixture is a tree root that enters at 09:00, writes its design to
// 10:00 under a gate its architect registers open at 09:30, plans from 10:00 to 12:00 and
// implements from 12:00 to 13:00, while a new version of its design closes the gate at 10:30
// and nothing opens it again; ACME-2, a child the run runs no work of, hangs under it from 11:00
// to 11:30.
func startedUnderClosedGateFixture(t *testing.T) window.Window {
	t.Helper()
	root := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Admitted, "09:00", "10:00"),
		work(t, phase.Planning, "10:00", "12:00"), work(t, phase.Implementing, "12:00", "13:00"))
	root.Timeline.Entries = entered(t, "ACME-1", "09:00")
	root.Gates = []window.GateEvent{
		{At: at(t, "09:30"), Kind: "registered", Artifact: "art-1", Step: "spec", Version: 1, Open: true},
		{At: at(t, "10:30"), Kind: "closed", Artifact: "art-1", Version: 2},
	}
	child := &window.Issue{
		Key: "ACME-2", Project: "ACME",
		Status:  []window.StatusAt{{At: at(t, "11:00"), Status: "todo"}},
		Parents: []window.ParentLink{{Parent: "ACME-1", From: at(t, "11:00"), To: at(t, "11:30")}},
	}
	w := fixtureWindow(t, 2, root, child)
	w.GateSteps = []string{"spec"}
	return w
}

// A design gate holds the first worker phase of an issue standing at admitted and no later start
// (record's firstPhaseStartsNow): the root's implementing starts at 12:00 though its gate stands
// closed from 10:30. Under the daemon's own rule an open child stops a started parent whatever
// its gate reads (record.StartedParents reads no gate): at 11:00 the planning stops with an hour
// left and the slot comes back, and when the child is gone at 11:30 the planning's last hour runs
// to 12:30 and the implementing to 13:30. Under each recorded release the child holds nothing of
// the parent, which plans and implements as the record shows.
func TestAnOpenChildStopsAStartedParentWhateverItsGateReads(t *testing.T) {
	t.Parallel()
	released := ran(t, "09:00", []string{"09:00-13:00"}, "13:00")
	for _, row := range []struct {
		admission string
		root      IssueResult
	}{
		{admission: "legion-v19.57.3", root: released},
		{admission: "legion-v20.42.5", root: released},
		{admission: "legion-v22.14.1", root: released},
		{admission: "main", root: ran(t, "09:00", []string{"09:00-11:00", "11:30-13:30"}, "13:30")},
	} {
		t.Run(row.admission, func(t *testing.T) {
			t.Parallel()
			got := runFixture(t, startedUnderClosedGateFixture(t), Options{
				Admission: row.admission, Merge: "recorded", Priority: "rank", Seed: 1,
			})
			requireIssues(t, got, map[string]IssueResult{"ACME-1": row.root, "ACME-2": ran(t, "", nil, "")})
		})
	}
}

// An open child is read as the daemon reads it (record.ChildOpen, the same table at
// legion-v19.57.3, legion-v20.42.5, legion-v22.14.1 and today): a child done or in icebox holds
// nothing; a child in backlog or triage holds its parent only while the daemon holds no record of
// it or its record stands in the workflow; a child at any other status holds it. ACME-1 reaches
// the line at a moment the row names under its tree's gate, open from 08:00, and its planning,
// an hour long, waits for its child ACME-2 under every rule; the child's record decides when.
//
//   - ACME-2 is never worked: the daemon enters it in ACME-1's tree at 09:00, released at todo,
//     and it leaves the workflow back to backlog at 11:00. A child the daemon recorded and parked
//     holds nothing, so ACME-1, at the line from 09:00, plans from 11:00 to 12:00 after a two-hour
//     wait on it.
//   - ACME-2 implemented from 06:00 to 07:00 and left the workflow at done then, before the
//     window's start at 08:00; a person sets it back to todo at 09:00 with no new work, and closes
//     it again at 12:00. Its record left the workflow, but at todo it holds its parent, as any child
//     that is no tree of its own does, so ACME-1, at the line from 09:30, plans from 12:00 to 13:00
//     after a wait of two and a half hours.
func TestAChildHoldsItsParentAsTheDaemonReadsItsStatusAndItsRecord(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		window func(t *testing.T) window.Window
		want   map[string]IssueResult
		waits  WaitHours
	}{
		{
			name: "a child the daemon parked",
			window: func(t *testing.T) window.Window {
				t.Helper()
				parent := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Planning, "10:00", "11:00"))
				parent.Gates = openedGate(t, "08:00")
				child := &window.Issue{
					Key: "ACME-2", Project: "ACME",
					Status:   []window.StatusAt{{At: at(t, "09:00"), Status: "todo"}, {At: at(t, "11:00"), Status: "backlog"}},
					Parents:  []window.ParentLink{{Parent: "ACME-1", From: at(t, "09:00")}},
					Timeline: window.IssueTimeline{Entries: entered(t, "ACME-1", "09:00")},
				}
				child.Timeline.Leaves = []window.Leave{{At: at(t, "11:00"), Status: "backlog"}}
				return fixtureWindow(t, 2, parent, child)
			},
			want: map[string]IssueResult{
				"ACME-1": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
				"ACME-2": ran(t, "", nil, ""),
			},
			waits: WaitHours{Count: 1, Hours: 2},
		},
		{
			name: "a child done before the window and set back to todo with no work",
			window: func(t *testing.T) window.Window {
				t.Helper()
				parent := fixtureIssue(t, "ACME-1", "09:30", work(t, phase.Planning, "10:00", "11:00"))
				parent.Gates = openedGate(t, "08:00")
				child := fixtureIssue(t, "ACME-2", "06:00", work(t, phase.Implementing, "06:00", "07:00"))
				child.Status = append(child.Status,
					window.StatusAt{At: at(t, "07:00"), Status: "done"},
					window.StatusAt{At: at(t, "09:00"), Status: "todo"},
					window.StatusAt{At: at(t, "12:00"), Status: "done"})
				child.Parents = []window.ParentLink{{Parent: "ACME-1", From: at(t, "05:00")}}
				return fixtureWindow(t, 2, parent, child)
			},
			want: map[string]IssueResult{
				"ACME-1": ran(t, "12:00", []string{"12:00-13:00"}, "13:00"),
				// IssueResult reports no completion before the run's start.
				"ACME-2": ran(t, "", nil, ""),
			},
			waits: WaitHours{Count: 1, Hours: 2.5},
		},
	} {
		for _, admission := range recordedReleases {
			t.Run(row.name+" under "+admission, func(t *testing.T) {
				t.Parallel()
				got := runFixture(t, row.window(t), Options{Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1})
				requireIssues(t, got, row.want)
				if waits := childrenWaitsOf(got); waits != row.waits {
					t.Errorf("the run counted %+v of waits on children; want %+v", waits, row.waits)
				}
			})
		}
	}
}

// Today's daemon reads a child whose own close waits in verifying as holding nothing: its work has
// merged and is on the base already (record.ChildOpen at main). No recorded release read it so.
// ACME-2 merges from 07:00 to 07:30, where its pull request merges and its close waits until it
// leaves the workflow at done at 12:00; ACME-1, its parent, reaches the line at 09:00 under its
// tree's gate, open from 08:00, with an hour of planning. Under the daemon's own rule ACME-1 plans
// from 09:00 to 10:00, unless the queue still holds the merge until 11:00, when it can start.
// Under each recorded release ACME-2 holds it until 12:00, and it plans from 12:00 to 13:00.
func TestAChildWhoseCloseWaitsAfterItsMergeHoldsNothingUnderTheDaemonsOwnRule(t *testing.T) {
	t.Parallel()
	held := ran(t, "12:00", []string{"12:00-13:00"}, "13:00")
	for _, row := range []struct {
		admission string
		parent    IssueResult
		queued    bool
		unworked  bool
	}{
		{admission: "legion-v19.57.3", parent: held},
		{admission: "legion-v20.42.5", parent: held},
		{admission: "legion-v22.14.1", parent: held},
		{admission: "main", parent: ran(t, "09:00", []string{"09:00-10:00"}, "10:00")},
		{admission: "main", queued: true, parent: ran(t, "11:00", []string{"11:00-12:00"}, "12:00")},
		{admission: "legion-v22.14.1", queued: true, parent: held},
		{admission: "main", unworked: true, parent: ran(t, "11:00", []string{"11:00-12:00"}, "12:00")},
		{admission: "legion-v22.14.1", unworked: true, parent: held},
	} {
		t.Run(fmt.Sprintf("%s/queued=%t/unworked=%t", row.admission, row.queued, row.unworked), func(t *testing.T) {
			t.Parallel()
			parent := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Planning, "12:00", "13:00"))
			parent.Gates = openedGate(t, "08:00")
			merged := work(t, phase.Merging, "07:00", "07:30")
			merged.EndedBy, merged.Outcome = "held_merge", "pull_request_merged"
			child := fixtureIssue(t, "ACME-2", "06:30", merged)
			child.Timeline.Leaves = []window.Leave{{At: at(t, "12:00"), Status: "done"}}
			child.Status = append(child.Status, window.StatusAt{At: at(t, "12:00"), Status: "done"})
			child.Parents = []window.ParentLink{{Parent: "ACME-1", From: at(t, "06:00")}}
			childDone := "12:00"
			if row.unworked {
				// The record has no worker segment of this generation, but its own tree
				// enters verifying at 11:00 and leaves at 12:00.
				child.Timeline.Segments = nil
				child.Timeline.Entries = entered(t, child.Key, "06:30")
				child.Timeline.Moves = []window.PhaseMove{{
					At: at(t, "11:00"), From: string(phase.Merging), To: string(phase.Verifying),
				}}
				childDone = ""
			}
			w := fixtureWindow(t, 2, parent, child)
			if row.queued {
				w = queuedPull(t, child, queueStay(t, "07:10", "11:00", "merged"))
				w.Issues[parent.Key] = parent
			}
			got := runFixture(t, w, Options{Admission: row.admission, Merge: "recorded", Priority: "rank", Seed: 1})
			requireIssues(t, got, map[string]IssueResult{"ACME-1": row.parent, "ACME-2": ran(t, "", nil, childDone)})
		})
	}
}

// An unworked child's Dispatch status and daemon record decide when its parent's hour of
// planning can start. Both exist at 09:00 under an open gate; a recorded child leaves at 11:00
// where parked is true, and Dispatch closes every child at 12:00. A missing entry does not
// erase a daemon leave that proves a child was recorded.
func TestChildStatusAndWorkflowRecordDecideWhenTheParentStarts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, status, tree, start, done string
		parked                          bool
	}{
		{name: "done", status: "done", start: "09:00", done: "10:00"},
		{name: "icebox", status: "icebox", start: "09:00", done: "10:00"},
		{name: "unrecorded backlog", status: "backlog", start: "12:00", done: "13:00"},
		{name: "unrecorded triage", status: "triage", start: "12:00", done: "13:00"},
		{name: "recorded live backlog", status: "backlog", tree: "ACME-1", start: "12:00", done: "13:00"},
		{name: "recorded live triage", status: "triage", tree: "ACME-1", start: "12:00", done: "13:00"},
		{name: "recorded parked backlog", status: "backlog", tree: "ACME-1", parked: true, start: "11:00", done: "12:00"},
		{name: "recorded parked triage", status: "triage", tree: "ACME-1", parked: true, start: "11:00", done: "12:00"},
		{name: "parked member at todo", status: "todo", tree: "ACME-1", parked: true, start: "12:00", done: "13:00"},
		{name: "parked member at an unknown status", status: "custom", tree: "ACME-1", parked: true, start: "12:00", done: "13:00"},
		{name: "parked tree root at todo", status: "todo", tree: "ACME-2", parked: true, start: "11:00", done: "12:00"},
		{name: "parked backlog with a missing entry", status: "backlog", parked: true, start: "11:00", done: "12:00"},
	} {
		for _, admission := range recordedReleases {
			t.Run(row.name+"/"+admission, func(t *testing.T) {
				t.Parallel()
				parent := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Planning, "09:00", "10:00"))
				parent.Gates = openedGate(t, "08:00")
				child := &window.Issue{
					Key: "ACME-2", Project: "ACME",
					Status: []window.StatusAt{
						{At: at(t, "09:00"), Status: row.status},
						{At: at(t, "12:00"), Status: "done"},
					},
					Parents: []window.ParentLink{{Parent: parent.Key, From: at(t, "09:00")}},
				}
				if row.tree != "" {
					child.Timeline.Entries = entered(t, row.tree, "09:00")
				}
				if row.parked {
					child.Timeline.Leaves = []window.Leave{{At: at(t, "11:00"), Status: "backlog"}}
				}
				got := runFixture(t, fixtureWindow(t, 2, parent, child), Options{
					Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1,
				})
				requireIssues(t, got, map[string]IssueResult{
					parent.Key: ran(t, row.start, []string{row.start + "-" + row.done}, row.done),
					child.Key:  ran(t, "", nil, ""),
				})
			})
		}
	}
}
