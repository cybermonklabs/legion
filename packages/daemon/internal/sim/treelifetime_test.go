package sim

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// stoppedTreeFixture is a tree whose root ACME-1, its design gate open from 09:00, plans from
// 09:00 to 11:30 and leaves the workflow at 12:00 as how says (a park to backlog, or a close to
// done, after which the tree lingers), and whose child ACME-2, entered in ACME-1's tree at 10:00,
// implements from 10:00 to 15:00, a phase that keeps a slot under every recorded release. Where
// reopen says so, ACME-1 is admitted again at 13:00, its architect registers its gate open again
// then, and it plans from 13:00 to 14:00, and ACME-2 implements only to 12:30 and tests from
// 12:30 to 15:00.
func stoppedTreeFixture(t *testing.T, how string, reopen bool) window.Window {
	t.Helper()
	root := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Planning, "09:00", "11:30"))
	root.Timeline.Entries = entered(t, "ACME-1", "09:00")
	root.Gates = openedGate(t, "09:00")
	root.Timeline.Leaves = []window.Leave{{At: at(t, "12:00"), Status: how}}
	root.Status = append(root.Status, window.StatusAt{At: at(t, "12:00"), Status: how})
	if how == "done" {
		root.Timeline.Lingers = []window.Linger{{At: at(t, "12:00"), Until: at(t, "12:00").Add(72 * time.Hour)}}
	}
	child := fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Implementing, "10:00", "15:00"))
	if reopen {
		root.Timeline.Segments = append(root.Timeline.Segments, work(t, phase.Planning, "13:00", "14:00"))
		root.Timeline.Entries = append(root.Timeline.Entries,
			window.Entry{At: at(t, "13:00"), Tree: "ACME-1", Generation: 2, Reopen: true})
		root.Timeline.Leaves = append(root.Timeline.Leaves, window.Leave{At: at(t, "14:00"), Status: "done"})
		root.Status = append(root.Status, window.StatusAt{At: at(t, "13:00"), Status: "todo"})
		root.Gates = append(root.Gates,
			window.GateEvent{At: at(t, "13:00"), Kind: "registered", Artifact: "art-2", Step: "spec", Version: 1, Open: true})
		child = fixtureIssue(t, "ACME-2", "10:00",
			work(t, phase.Implementing, "10:00", "12:30"), work(t, phase.Testing, "12:30", "15:00"))
	}
	child.Parents = []window.ParentLink{{Parent: "ACME-1", From: at(t, "10:00")}}
	child.Timeline.Entries = entered(t, "ACME-1", "10:00")
	return fixtureWindow(t, 2, root, child)
}

// A member of a tree whose root has left the workflow, or lingers after its close, holds none of
// the cap's slots, whatever its own phase keeps (record.NeedsSlot at each recorded release: the
// tree must be live and its root must not linger): ACME-2's slot comes back at 12:00, the
// moment its root's work in the run ends and the record's half hour to the leave runs out. Its
// work stops there too, as the daemon suspends every role of the tree: two hours of its
// implementing ran, and where the tree never comes back it never ends. A tree that comes back
// takes its members back into the line at the root's return: ACME-2's implementing, with half an
// hour left, starts again at 13:00 on a slot of its own and ends at 13:30, its testing follows to
// 16:00, and ACME-1, standing at admitted again, waits for its open child until 16:00 before its
// planning.
func TestAStoppedTreeGivesBackTheSlotsOfItsMembers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		how    string
		reopen bool
		want   map[string]IssueResult
	}{
		{
			name: "the root parks",
			how:  "backlog",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "09:00", []string{"09:00-12:00"}, ""),
				"ACME-2": ran(t, "10:00", []string{"10:00-12:00"}, ""),
			},
		},
		{
			name: "the root closes and its tree lingers",
			how:  "done",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "09:00", []string{"09:00-12:00"}, "12:00"),
				"ACME-2": ran(t, "10:00", []string{"10:00-12:00"}, ""),
			},
		},
		{
			name:   "the root parks and comes back",
			how:    "backlog",
			reopen: true,
			want: map[string]IssueResult{
				"ACME-1": ran(t, "09:00", []string{"09:00-12:00", "16:00-17:00"}, "17:00"),
				"ACME-2": ran(t, "10:00", []string{"10:00-12:00", "13:00-16:00"}, "16:00"),
			},
		},
	} {
		for _, admission := range []string{"legion-v19.57.3", "legion-v20.42.5", "legion-v22.14.1"} {
			t.Run(row.name+" under "+admission, func(t *testing.T) {
				t.Parallel()
				got := runFixture(t, stoppedTreeFixture(t, row.how, row.reopen), Options{
					Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1,
				})
				requireIssues(t, got, row.want)
			})
		}
	}
}

// A tree root the run runs no work of leaves the workflow at the moment the record shows: ACME-1
// entered the workflow at 09:00 with no work of its own the window holds, and parks at 12:00, so
// its member ACME-2 gives its slot back then, and its implementing stops there with three hours
// left, which never run, as the tree never comes back.
func TestATreeRootWithNoWorkStopsItsTreeAtItsRecordedLeave(t *testing.T) {
	t.Parallel()
	root := &window.Issue{
		Key: "ACME-1", Project: "ACME",
		Status: []window.StatusAt{{At: at(t, "09:00"), Status: "todo"}, {At: at(t, "12:00"), Status: "backlog"}},
		Labels: []window.LabelsAt{{At: at(t, "09:00"), Labels: []string{"legion"}}},
		Timeline: window.IssueTimeline{
			Entries: entered(t, "ACME-1", "09:00"),
			Leaves:  []window.Leave{{At: at(t, "12:00"), Status: "backlog"}},
		},
		Gates: openedGate(t, "09:00"),
	}
	child := fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Implementing, "10:00", "15:00"))
	child.Parents = []window.ParentLink{{Parent: "ACME-1", From: at(t, "10:00")}}
	child.Timeline.Entries = entered(t, "ACME-1", "10:00")
	for _, admission := range []string{"legion-v19.57.3", "legion-v20.42.5", "legion-v22.14.1"} {
		t.Run(admission, func(t *testing.T) {
			t.Parallel()
			got := runFixture(t, fixtureWindow(t, 2, root, child), Options{
				Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1,
			})
			requireIssues(t, got, map[string]IssueResult{
				"ACME-1": ran(t, "", nil, ""),
				"ACME-2": ran(t, "10:00", []string{"10:00-12:00"}, ""),
			})
		})
	}
}

// dispatchExitFixture is a tree root ACME-1 with no work of its own the window holds, entered at
// 09:00, whose Dispatch status leaves the workflow at 12:00 as how says, and a member ACME-2,
// entered in ACME-1's tree at 10:00, that implements from 10:00 to 12:30 and tests from 12:30 to
// 15:00. leave is the moment a daemon line shows ACME-1 leaving, "" for none; reopen is the
// moment the daemon admits ACME-1 again, after its status returns to todo at 13:00, "" for never.
func dispatchExitFixture(t *testing.T, how, leave, reopen string) window.Window {
	t.Helper()
	root := &window.Issue{
		Key: "ACME-1", Project: "ACME",
		Status: []window.StatusAt{{At: at(t, "09:00"), Status: "todo"}, {At: at(t, "12:00"), Status: how}},
		Labels: []window.LabelsAt{{At: at(t, "09:00"), Labels: []string{"legion"}}},
		Timeline: window.IssueTimeline{
			Entries: entered(t, "ACME-1", "09:00"),
		},
		Gates: openedGate(t, "09:00"),
	}
	if leave != "" {
		root.Timeline.Leaves = []window.Leave{{At: at(t, leave), Status: how}}
	}
	if reopen != "" {
		root.Status = append(root.Status, window.StatusAt{At: at(t, "13:00"), Status: "todo"})
		root.Timeline.Entries = append(root.Timeline.Entries,
			window.Entry{At: at(t, reopen), Tree: "ACME-1", Generation: 2, Reopen: true})
	}
	member := fixtureIssue(t, "ACME-2", "10:00",
		work(t, phase.Implementing, "10:00", "12:30"), work(t, phase.Testing, "12:30", "15:00"))
	member.Parents = []window.ParentLink{{Parent: "ACME-1", From: at(t, "10:00")}}
	member.Timeline.Entries = entered(t, "ACME-1", "10:00")
	return fixtureWindow(t, 2, root, member)
}

// A tree root the run runs no work of, whose leaving the daemon's lines do not show, leaves the
// workflow where Dispatch's status takes it out (stageExit's reading where the daemon shows no
// exit): its member gives its slot back at 12:00, and its implementing stops there with half an
// hour left, to wait for its tree's return. A daemon leave in the same stretch is the exit
// wherever Dispatch's status came first: the member implements to 12:30 and tests from then on
// its slot, and gives the slot back at that leave at 12:45, where its testing stops. The tree
// comes back at the daemon's re-admission and not at the status's return to todo: the member's
// implementing starts again at 13:30, ends at 14:00, and its testing runs from then to 16:30.
func TestATreeRootWithNoWorkStopsItsTreeAtItsDispatchExit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, how, leave, reopen string
		want                     IssueResult
	}{
		{name: "Dispatch parks the root", how: "backlog", want: ran(t, "10:00", []string{"10:00-12:00"}, "")},
		{name: "Dispatch closes the root", how: "done", want: ran(t, "10:00", []string{"10:00-12:00"}, "")},
		{
			name: "a daemon leave follows Dispatch's park", how: "backlog", leave: "12:45",
			want: ran(t, "10:00", []string{"10:00-12:45"}, ""),
		},
		{
			name: "the daemon admits the root again", how: "backlog", reopen: "13:30",
			want: ran(t, "10:00", []string{"10:00-12:00", "13:30-16:30"}, "16:30"),
		},
	} {
		for _, admission := range []string{"legion-v19.57.3", "legion-v20.42.5", "legion-v22.14.1", "main"} {
			t.Run(row.name+" under "+admission, func(t *testing.T) {
				t.Parallel()
				got := runFixture(t, dispatchExitFixture(t, row.how, row.leave, row.reopen), Options{
					Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1,
				})
				requireIssues(t, got, map[string]IssueResult{
					"ACME-1": ran(t, "", nil, ""),
					"ACME-2": row.want,
				})
			})
		}
	}
}

// unworkedReopenFixture is a tree whose root ACME-1, its design gate open from 09:00, plans from
// 09:00 to 09:45 and parks at 12:00, and is admitted again at 13:00, when its status returns to
// todo and its architect registers the new generation's gate open, with no work of its own the
// window holds after that; where parksAgain is not "", the record shows it parking again then.
// Its child ACME-2, entered in ACME-1's tree at 10:00, implements from 10:00 to 12:30 and tests
// from 12:30 to 15:00.
func unworkedReopenFixture(t *testing.T, parksAgain string) window.Window {
	t.Helper()
	root := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Planning, "09:00", "09:45"))
	root.Timeline.Entries = []window.Entry{
		{At: at(t, "09:00"), Tree: "ACME-1", Generation: 1},
		{At: at(t, "13:00"), Tree: "ACME-1", Generation: 2, Reopen: true},
	}
	root.Timeline.Leaves = []window.Leave{{At: at(t, "12:00"), Status: "backlog"}}
	root.Status = append(root.Status, window.StatusAt{At: at(t, "12:00"), Status: "backlog"},
		window.StatusAt{At: at(t, "13:00"), Status: "todo"})
	root.Gates = append(openedGate(t, "09:00"),
		window.GateEvent{At: at(t, "13:00"), Kind: "registered", Artifact: "art-2", Step: "spec", Version: 1, Open: true})
	if parksAgain != "" {
		root.Timeline.Leaves = append(root.Timeline.Leaves, window.Leave{At: at(t, parksAgain), Status: "backlog"})
		root.Status = append(root.Status, window.StatusAt{At: at(t, parksAgain), Status: "backlog"})
	}
	child := fixtureIssue(t, "ACME-2", "10:00",
		work(t, phase.Implementing, "10:00", "12:30"), work(t, phase.Testing, "12:30", "15:00"))
	child.Parents = []window.ParentLink{{Parent: "ACME-1", From: at(t, "10:00")}}
	child.Timeline.Entries = entered(t, "ACME-1", "10:00")
	return fixtureWindow(t, 2, root, child)
}

// A root whose earlier generation the run runs and whose later one it runs no work of comes back
// at the re-admission the record shows, as a root with no work at all does. The run takes ACME-1
// out at the park at 12:00: its planning ends at 09:45 and the run keeps the record's gap of two
// hours and a quarter from there to the park. ACME-2's slot comes back then, and its
// implementing stops with half an hour left, to wait for its tree. The record's entry at 13:00
// brings the tree back, so ACME-2 implements from 13:00 to 13:30 on a slot of its own and tests
// from 13:30 to 16:00. The record's own control facts end that generation: a park at 14:00 stops
// the tree again, and ACME-2's slot comes back then and its testing stops there, never to end.
//
// ACME-1's slot is the one place the rules differ. Under each recorded release an open child
// holds nothing of a parent whose phases have started (record.ChildrenFirstCandidates at their
// tags), so ACME-1 keeps its slot from 09:00 to the park at 12:00. Under `main` ACME-1 stands in
// planning, a phase whose start an open child holds (record.OpenChildHolds), so from 10:00, when
// ACME-2 hangs under it, the daemon holds it for that child (record.StartedParents, admit's
// childrenWaits) and the slot comes back for the wait: ACME-1 holds it from 09:00 to 10:00. No
// work of it is left to stop, so it still leaves at 12:00.
//
// The planning ends before the child comes so that `main` tests the tree's return too. Were it
// to run past 10:00, as a planning to 11:30 would, `main` would stop it at 10:00 and run the rest
// only once ACME-2 is done at 15:00, to 16:30. ACME-1 would then leave at 17:00, after the
// re-admission, and ACME-2 would hold its slot from 10:00 to 15:00 with its tree never stopped.
func TestARootReadmittedWithNoWorkBringsItsTreeBackAtItsRecordedEntry(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, parksAgain string
		want             IssueResult
	}{
		{name: "the root stays", want: ran(t, "10:00", []string{"10:00-12:00", "13:00-16:00"}, "16:00")},
		{
			name: "the root parks again", parksAgain: "14:00",
			want: ran(t, "10:00", []string{"10:00-12:00", "13:00-14:00"}, ""),
		},
	} {
		for _, admission := range []string{"legion-v19.57.3", "legion-v20.42.5", "legion-v22.14.1", "main"} {
			t.Run(row.name+" under "+admission, func(t *testing.T) {
				t.Parallel()
				root := ran(t, "09:00", []string{"09:00-12:00"}, "")
				if admission == "main" {
					root = ran(t, "09:00", []string{"09:00-10:00"}, "")
				}
				got := runFixture(t, unworkedReopenFixture(t, row.parksAgain), Options{
					Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1,
				})
				requireIssues(t, got, map[string]IssueResult{"ACME-1": root, "ACME-2": row.want})
			})
		}
	}
}

// unworkedFirstGenerationFixture is a tree whose root ACME-1 enters the workflow at 09:00, its
// design gate open from then, with no work of its own the window holds in that generation, is
// parked at 12:00 and is admitted again at 13:00, where its architect works at admitted until
// 14:00 under a gate it has not registered again. Its child ACME-2, entered in ACME-1's tree at
// 10:00, implements from 10:00 to 12:30 and tests from 12:30 to 15:00.
func unworkedFirstGenerationFixture(t *testing.T) window.Window {
	t.Helper()
	root := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Admitted, "13:00", "14:00"))
	root.Timeline.Entries = []window.Entry{
		{At: at(t, "09:00"), Tree: "ACME-1", Generation: 1},
		{At: at(t, "13:00"), Tree: "ACME-1", Generation: 2, Reopen: true},
	}
	root.Timeline.Leaves = []window.Leave{{At: at(t, "12:00"), Status: "backlog"}}
	root.Status = append(root.Status, window.StatusAt{At: at(t, "12:00"), Status: "backlog"},
		window.StatusAt{At: at(t, "13:00"), Status: "todo"})
	root.Gates = openedGate(t, "09:00")
	child := fixtureIssue(t, "ACME-2", "10:00",
		work(t, phase.Implementing, "10:00", "12:30"), work(t, phase.Testing, "12:30", "15:00"))
	child.Parents = []window.ParentLink{{Parent: "ACME-1", From: at(t, "10:00")}}
	child.Timeline.Entries = entered(t, "ACME-1", "10:00")
	return fixtureWindow(t, 2, root, child)
}

// A root whose first generation the run runs no work of leaves the workflow where the record
// shows that generation leaving, though a later generation of it has work. ACME-1 is parked at
// 12:00, so ACME-2 gives its slot back then, and its implementing stops with half an hour left,
// to wait for its tree. The re-admission at 13:00 brings the tree back with the stage of work it
// brought: ACME-2 implements from 13:00 to 13:30 on a slot of its own and tests from 13:30 to
// 16:00. ACME-1's architect starts its admitted work at 13:00 on the other slot, and ACME-1 keeps
// that slot at admitted to the window's end: its new generation's gate has no row, and its stage
// shows no exit. Under `main` nothing differs: ACME-1 stands at admitted, where no open child
// stops a phase, and its closed gate holds no first worker phase that an open child could hold
// too.
func TestARootWithNoWorkInItsFirstGenerationStopsItsTreeUntilItsReadmission(t *testing.T) {
	t.Parallel()
	for _, admission := range []string{"legion-v19.57.3", "legion-v20.42.5", "legion-v22.14.1", "main"} {
		t.Run(admission, func(t *testing.T) {
			t.Parallel()
			got := runFixture(t, unworkedFirstGenerationFixture(t), Options{
				Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1,
			})
			requireIssues(t, got, map[string]IssueResult{
				"ACME-1": ran(t, "13:00", []string{"13:00-"}, ""),
				"ACME-2": ran(t, "10:00", []string{"10:00-12:00", "13:00-16:00"}, "16:00"),
			})
		})
	}
}

// A stage belongs to the tree the daemon's entry that brought it names, wherever the run places
// its arrival: a child its parent's work files earlier than the record did stands in the tree its
// recorded entry names from its simulated arrival on, and not in no tree until that entry's
// recorded moment; and it stands in a tree the daemon's lines moved it into only from that move's
// recorded moment.
func TestAStageKeepsTheTreeItsEntryNamesWhereAFilingMovesItsArrival(t *testing.T) {
	t.Parallel()
	in := fixtureIssue(t, "ACME-2", "11:00", work(t, phase.Planning, "11:00", "14:00"))
	in.Timeline.Entries = []window.Entry{{At: at(t, "11:00"), Tree: "ACME-1", Generation: 1,
		Trees: []window.TreeAt{{At: at(t, "12:30"), Tree: "ACME-2"}}}}
	child := newIssueRun(in, at(t, "20:00"), nil)
	// The filing a parent's work places at 10:00 brings the stage in then (run.fileChild).
	child.stages[0].arrive = at(t, "10:00")
	for _, row := range []struct{ clock, want string }{{"10:30", "ACME-1"}, {"12:00", "ACME-1"}, {"13:00", "ACME-2"}} {
		if tree := child.tree(at(t, row.clock)); tree != row.want {
			t.Errorf("the child stands in tree %q at %s; want %s", tree, row.clock, row.want)
		}
	}
}

// handedOverFixture is a tree root ACME-1, its design gate open from 09:00, that plans from
// 09:00 to 10:30 and is parked at 11:00, and ACME-2, which enters ACME-1's tree at 10:00, plans
// from 10:00 to 11:30 and implements from 11:30 to 14:00, and which the daemon's lines move into
// a tree of its own at 12:00.
func handedOverFixture(t *testing.T) window.Window {
	t.Helper()
	root := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Planning, "09:00", "10:30"))
	root.Timeline.Entries = entered(t, "ACME-1", "09:00")
	root.Gates = openedGate(t, "09:00")
	root.Timeline.Leaves = []window.Leave{{At: at(t, "11:00"), Status: "backlog"}}
	root.Status = append(root.Status, window.StatusAt{At: at(t, "11:00"), Status: "backlog"})
	member := fixtureIssue(t, "ACME-2", "10:00",
		work(t, phase.Planning, "10:00", "11:30"), work(t, phase.Implementing, "11:30", "14:00"))
	member.Timeline.Entries = []window.Entry{{At: at(t, "10:00"), Tree: "ACME-1", Generation: 1,
		Trees: []window.TreeAt{{At: at(t, "12:00"), Tree: "ACME-2"}}}}
	member.Timeline.Handovers = []window.RootHandover{{At: at(t, "12:00"), From: root.Key}}
	return fixtureWindow(t, 2, root, member)
}

// A handover in the middle of an entry moves none of the work before it into the tree it hands
// the issue to, and all of the work after it: ACME-2 stands in ACME-1's tree until 12:00, so its
// slot comes back when ACME-1 is parked at 11:00, and its planning stops there with half an hour
// left; from 12:00 it stands in a tree of its own, which runs, so its planning starts again then
// on a slot of its own and runs to 12:30, and its implementing, due already, runs from then to
// 15:00.
func TestAHandoverMovesNoEarlierWorkIntoTheTreeItHandsTheIssueTo(t *testing.T) {
	t.Parallel()
	for _, admission := range []string{"legion-v19.57.3", "legion-v20.42.5", "legion-v22.14.1"} {
		t.Run(admission, func(t *testing.T) {
			t.Parallel()
			got := runFixture(t, handedOverFixture(t), Options{
				Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1,
			})
			requireIssues(t, got, map[string]IssueResult{
				"ACME-1": ran(t, "09:00", []string{"09:00-11:00"}, ""),
				"ACME-2": ran(t, "10:00", []string{"10:00-11:00", "12:00-15:00"}, "15:00"),
			})
		})
	}
}
