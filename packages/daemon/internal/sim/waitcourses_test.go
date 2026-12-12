package sim

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// waitFactIssue is a Dispatch issue that never reached Legion's line: a blocker or an
// unreleased child, whose status changes still end another issue's wait.
func waitFactIssue(t *testing.T, key, closed string) *window.Issue {
	t.Helper()
	in := &window.Issue{Key: key, Project: "ACME", Status: []window.StatusAt{{At: at(t, "09:00"), Status: "backlog"}}}
	if closed != "" {
		in.Status = append(in.Status, window.StatusAt{At: at(t, closed), Status: "done"})
	}
	return in
}

func requireWaitHours(t *testing.T, got Scorecard, want map[string]WaitHours) {
	t.Helper()
	for cause, waited := range got.Waits {
		if waited != want[cause] {
			t.Errorf("waits[%s] = %+v; want %+v", cause, waited, want[cause])
		}
	}
	for cause, waited := range want {
		if _, held := got.Waits[cause]; !held {
			t.Errorf("waits[%s] is absent; want %+v", cause, waited)
		}
	}
}

// The child is already in flight when its link starts at 10:00. Its architect's work
// continues through both the link wait and the tree gate's close from 11:00 to 11:30.
func TestATreeGateDoesNotSplitAStandingLinkWait(t *testing.T) {
	t.Parallel()
	root := waitFactIssue(t, "ACME-1", "")
	root.Gates = append(openedGate(t, "09:00"),
		window.GateEvent{At: at(t, "11:00"), Kind: "closed", Artifact: "art-1", Version: 1},
		window.GateEvent{At: at(t, "11:30"), Kind: "opened", Artifact: "art-1", Version: 1, Open: true})
	child := fixtureIssue(t, "ACME-2", "09:00", work(t, phase.Admitted, "09:00", "13:00"))
	child.Parents = []window.ParentLink{{Parent: root.Key, From: at(t, "09:00")}}
	child.BlockedBy = []window.BlockLink{{Blocker: "ACME-3", From: at(t, "10:00")}}
	got := runFixture(t, fixtureWindow(t, 2, root, child, waitFactIssue(t, "ACME-3", "12:00")),
		Options{Admission: "legion-v20.42.5", Merge: "recorded", Priority: "rank", Seed: 1})
	requireWaitHours(t, got.Scorecard, map[string]WaitHours{EndedByBlockerDone: {Count: 1, Hours: 2}})
}

func TestAHoldDoesNotSplitAStandingLinkWait(t *testing.T) {
	t.Parallel()
	in := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Admitted, "09:00", "13:00"))
	in.BlockedBy = []window.BlockLink{{Blocker: "ACME-2", From: at(t, "10:00")}}
	in.Holds = []window.HoldSpan{{Start: at(t, "11:00"), End: at(t, "11:30")}}
	got := runFixture(t, fixtureWindow(t, 2, in, waitFactIssue(t, "ACME-2", "12:00")),
		Options{Admission: "legion-v20.42.5", Merge: "recorded", Priority: "rank", Seed: 1})
	requireWaitHours(t, got.Scorecard, map[string]WaitHours{EndedByBlockerDone: {Count: 1, Hours: 2}})
}

func TestALinkAndAChildrenWaitEndFromTheirOwnFacts(t *testing.T) {
	t.Parallel()
	parent := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Admitted, "09:00", "14:00"))
	parent.Gates = openedGate(t, "09:00")
	parent.BlockedBy = []window.BlockLink{{Blocker: "ACME-3", From: at(t, "10:30")}}
	child := waitFactIssue(t, "ACME-2", "12:30")
	child.Parents = []window.ParentLink{{Parent: parent.Key, From: at(t, "10:00")}}
	got := runFixture(t, fixtureWindow(t, 2, parent, child, waitFactIssue(t, "ACME-3", "12:00")),
		Options{Admission: "legion-v20.42.5", Merge: "recorded", Priority: "rank", Seed: 1})
	requireWaitHours(t, got.Scorecard, map[string]WaitHours{
		EndedByBlockerDone: {Count: 1, Hours: 1.5}, EndedByChildrenClosed: {Count: 1, Hours: 2.5},
	})
}

func TestAChildrenWaitReopensAtTheGatesNewOpening(t *testing.T) {
	t.Parallel()
	parent := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Admitted, "09:00", "14:00"))
	parent.Gates = append(openedGate(t, "09:00"),
		window.GateEvent{At: at(t, "11:00"), Kind: "closed", Artifact: "art-1", Version: 1},
		window.GateEvent{At: at(t, "11:30"), Kind: "opened", Artifact: "art-1", Version: 1, Open: true})
	child := waitFactIssue(t, "ACME-2", "13:00")
	child.Parents = []window.ParentLink{{Parent: parent.Key, From: at(t, "10:00")}}
	got := runFixture(t, fixtureWindow(t, 2, parent, child),
		Options{Admission: "legion-v20.42.5", Merge: "recorded", Priority: "rank", Seed: 1})
	requireWaitHours(t, got.Scorecard, map[string]WaitHours{
		EndedByGateClosed: {Count: 1, Hours: 1}, EndedByChildrenClosed: {Count: 1, Hours: 1.5},
	})
}

func TestAParkedStageEndsItsLinkWaitByLeavingTheWorkflow(t *testing.T) {
	t.Parallel()
	in := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Admitted, "09:00", "11:00"))
	in.Timeline.Leaves[0].Status = "backlog"
	in.BlockedBy = []window.BlockLink{{Blocker: "ACME-2", From: at(t, "10:00")}}
	got := runFixture(t, fixtureWindow(t, 2, in, waitFactIssue(t, "ACME-2", "")),
		Options{Admission: "legion-v20.42.5", Merge: "recorded", Priority: "rank", Seed: 1})
	requireWaitHours(t, got.Scorecard, map[string]WaitHours{EndedByLeftWorkflow: {Count: 1, Hours: 1}})
	if !got.Issues[in.Key].Done.IsZero() {
		t.Errorf("parked issue is done at %s", got.Issues[in.Key].Done)
	}
}

// An own hold leaves work under way running. The open child cannot stop that work
// through the prioritized hold, but its independent wait ends when planning advances.
func TestAPhaseAdvancementEndsAChildrenWaitAsMovedOn(t *testing.T) {
	t.Parallel()
	parent := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Planning, "09:00", "11:00"),
		work(t, phase.Implementing, "11:00", "13:00"))
	parent.Gates = openedGate(t, "09:00")
	parent.Holds = []window.HoldSpan{{Start: at(t, "09:30"), End: at(t, "12:00")}}
	child := waitFactIssue(t, "ACME-2", "14:00")
	child.Parents = []window.ParentLink{{Parent: parent.Key, From: at(t, "10:00")}}
	got := runFixture(t, fixtureWindow(t, 2, parent, child),
		Options{Admission: "main", Merge: "recorded", Priority: "rank", Seed: 1})
	requireWaitHours(t, got.Scorecard, map[string]WaitHours{
		EndedByMovedOn: {Count: 1, Hours: 1}, EndedByChildrenClosed: {Count: 1, Hours: 3},
	})
}

// Closing the gate cannot end a stopped parent's wait, even when its unrun held start
// keeps the implementing visit's identity through the release of its own hold.
func TestAGateCloseDoesNotEndAHeldStartChildrenWait(t *testing.T) {
	t.Parallel()
	parent := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Planning, "09:00", "11:00"),
		work(t, phase.Implementing, "11:00", "13:00"))
	parent.Gates = append(openedGate(t, "09:00"),
		window.GateEvent{At: at(t, "13:00"), Kind: "closed", Artifact: "art-1", Version: 1})
	parent.Holds = []window.HoldSpan{{Start: at(t, "09:30"), End: at(t, "12:00")}}
	child := waitFactIssue(t, "ACME-2", "14:00")
	child.Parents = []window.ParentLink{{Parent: parent.Key, From: at(t, "10:00")}}
	got := runFixture(t, fixtureWindow(t, 2, parent, child),
		Options{Admission: "main", Merge: "recorded", Priority: "rank", Seed: 1})
	requireWaitHours(t, got.Scorecard, map[string]WaitHours{
		EndedByMovedOn: {Count: 1, Hours: 1}, EndedByChildrenClosed: {Count: 1, Hours: 3},
	})
}

// Releasing the own hold stops the held start for children, reopening its gate-ended
// wait without a gate opening or a change of the implementing visit's identity.
func TestAGateEndedWaitReopensWhenAHeldStartStopsForChildren(t *testing.T) {
	t.Parallel()
	parent := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Planning, "09:00", "11:00"),
		work(t, phase.Implementing, "11:00", "13:00"))
	parent.Gates = append(openedGate(t, "09:00"),
		window.GateEvent{At: at(t, "11:30"), Kind: "closed", Artifact: "art-1", Version: 1})
	parent.Holds = []window.HoldSpan{{Start: at(t, "09:30"), End: at(t, "12:00")}}
	child := waitFactIssue(t, "ACME-2", "14:00")
	child.Parents = []window.ParentLink{{Parent: parent.Key, From: at(t, "10:00")}}
	got := runFixture(t, fixtureWindow(t, 2, parent, child),
		Options{Admission: "main", Merge: "recorded", Priority: "rank", Seed: 1})
	requireWaitHours(t, got.Scorecard, map[string]WaitHours{
		EndedByMovedOn: {Count: 1, Hours: 1}, EndedByGateClosed: {Count: 1, Hours: 0.5},
		EndedByChildrenClosed: {Count: 1, Hours: 2},
	})
}

func TestAnAdmittedIssueCountsItsChildrenWaitBeforeAnyWorkerStarts(t *testing.T) {
	t.Parallel()
	for _, noWork := range []bool{false, true} {
		name := "work waiting for capacity"
		if noWork {
			name = "no work yet"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			parent := fixtureIssue(t, "ACME-1", "10:00")
			parent.Timeline.Entries = entered(t, parent.Key, "10:00")
			parent.Gates = openedGate(t, "10:00")
			if !noWork {
				parent.Timeline.Segments = []window.WorkSegment{work(t, phase.Planning, "10:00", "11:00")}
				parent.Timeline.Leaves = []window.Leave{{At: at(t, "11:00"), Status: "done"}}
			}
			child := waitFactIssue(t, "ACME-2", "12:00")
			child.Parents = []window.ParentLink{{Parent: parent.Key, From: at(t, "09:30")}}
			busy := fixtureIssue(t, "ACME-3", "09:00", work(t, phase.Planning, "09:00", "13:00"))
			unarrived := waitFactIssue(t, "ACME-4", "")
			unarrived.Gates = openedGate(t, "09:00")
			otherChild := waitFactIssue(t, "ACME-5", "12:00")
			otherChild.Parents = []window.ParentLink{{Parent: unarrived.Key, From: at(t, "09:30")}}
			got := runFixture(t, fixtureWindow(t, 1, parent, child, busy, unarrived, otherChild),
				Options{Admission: "legion-v20.42.5", Merge: "recorded", Priority: "rank", Seed: 1})
			requireWaitHours(t, got.Scorecard, map[string]WaitHours{EndedByChildrenClosed: {Count: 1, Hours: 2}})
			if noWork && !got.Issues[parent.Key].FirstStart.IsZero() {
				t.Errorf("issue with no work started at %s", got.Issues[parent.Key].FirstStart)
			} else if !noWork && !got.Issues[parent.Key].FirstStart.Equal(at(t, "13:00")) {
				t.Errorf("first worker started at %s; want 13:00", got.Issues[parent.Key].FirstStart)
			}
		})
	}
}

// Main ignores a link for admission past review, and the record opens no link wait
// there. The standing link becomes measurable only at the next day's return to planning.
func TestAWaitOpenedOnALaterDayAddsNoHoursToTheFirstDay(t *testing.T) {
	t.Parallel()
	in := fixtureIssue(t, "ACME-1", "09:00")
	next := at(t, "10:00").Add(24 * time.Hour)
	in.Timeline.Segments = []window.WorkSegment{
		{Phase: string(phase.Accepting), Start: at(t, "09:00"), End: next, EndedBy: "move"},
		{Phase: string(phase.Planning), Start: next, End: next.Add(time.Hour), EndedBy: "move"},
	}
	in.Timeline.Leaves = []window.Leave{{At: next.Add(time.Hour), Status: "done"}}
	in.BlockedBy = []window.BlockLink{{Blocker: "ACME-2", From: at(t, "10:00")}}
	blocker := waitFactIssue(t, "ACME-2", "")
	blocker.Status = append(blocker.Status, window.StatusAt{At: next.Add(2 * time.Hour), Status: "done"})
	w := fixtureWindow(t, 2, in, blocker)
	w.To = w.To.Add(24 * time.Hour)
	got := runFixture(t, w, Options{Admission: "main", Merge: "recorded", Priority: "rank", Seed: 1})
	requireWaitHours(t, got.Scorecard, map[string]WaitHours{EndedByBlockerDone: {Count: 1, Hours: 2}})
	if got.Scorecard.FirstDay == nil {
		t.Fatal("first-day scorecard is absent")
	}
	requireWaitHours(t, *got.Scorecard.FirstDay, nil)
}

func TestWaitEndCausesFollowTheRecordsTieOrder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, kind, cause        string
		remove, closeGate, leave bool
	}{
		{name: "link removal beats blocker completion", kind: WaitLink, remove: true, cause: EndedByLinkRemoved},
		{name: "leaving flight beats link removal and completion", kind: WaitLink, remove: true, leave: true, cause: EndedByLeftWorkflow},
		{name: "last child beats gate closure and leaving", kind: WaitChildren, closeGate: true, leave: true, cause: EndedByChildrenClosed},
		{name: "leaving beats gate closure", kind: WaitChildren, closeGate: true, leave: true, cause: EndedByLeftWorkflow},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			end := "13:00"
			if row.leave {
				end = "12:00"
			}
			in := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Admitted, "09:00", end))
			in.Gates = openedGate(t, "09:00")
			closed := "12:00"
			if row.kind == WaitChildren && row.cause != EndedByChildrenClosed {
				closed = ""
			}
			other := waitFactIssue(t, "ACME-2", closed)
			if row.kind == WaitLink {
				in.BlockedBy = []window.BlockLink{{Blocker: other.Key, From: at(t, "10:00")}}
				if row.remove {
					in.BlockedBy[0].To = at(t, "12:00")
				}
			} else {
				other.Parents = []window.ParentLink{{Parent: in.Key, From: at(t, "10:00")}}
			}
			if row.closeGate {
				in.Gates = append(in.Gates, window.GateEvent{
					At: at(t, "12:00"), Kind: "closed", Artifact: "art-1", Version: 1,
				})
			}
			got := runFixture(t, fixtureWindow(t, 2, in, other),
				Options{Admission: "legion-v20.42.5", Merge: "recorded", Priority: "rank", Seed: 1})
			requireWaitHours(t, got.Scorecard, map[string]WaitHours{row.cause: {Count: 1, Hours: 2}})
		})
	}
}

func TestAMovedOutChildClosesTheChildrenWait(t *testing.T) {
	t.Parallel()
	in := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Admitted, "09:00", "13:00"))
	in.Gates = openedGate(t, "09:00")
	child := waitFactIssue(t, "ACME-2", "")
	child.Parents = []window.ParentLink{{Parent: in.Key, From: at(t, "10:00"), To: at(t, "12:00")}}
	got := runFixture(t, fixtureWindow(t, 2, in, child),
		Options{Admission: "legion-v20.42.5", Merge: "recorded", Priority: "rank", Seed: 1})
	requireWaitHours(t, got.Scorecard, map[string]WaitHours{EndedByChildrenClosed: {Count: 1, Hours: 2}})
}

// memberWaitingOnAChild is the member of these windows: ACME-2, entered in ACME-1's tree at 10:00,
// stands at admitted with its child ACME-3 open from 10:00 to 15:00, and plans from 15:00 to
// 16:00, so it waits on its children from 10:00 under its tree's open gate.
func memberWaitingOnAChild(t *testing.T) (*window.Issue, *window.Issue) {
	t.Helper()
	member := fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "15:00", "16:00"))
	member.Timeline.Entries = entered(t, "ACME-1", "10:00")
	child := waitFactIssue(t, "ACME-3", "15:00")
	child.Parents = []window.ParentLink{{Parent: member.Key, From: at(t, "10:00")}}
	return member, child
}

// A children wait ends when the tree the issue waits in stops, by left_workflow, as the record
// reader ends it at a root that has left the workflow or lingers after its close, and a new wait
// opens when the tree comes back. ACME-1, its tree's gate open from 09:00, closes at done at 12:00,
// its tree lingering after the close, and is admitted again at 13:00, where its gate is registered
// open again; in the second row the run runs its planning from 09:00 to 11:30 and from 13:00 to
// 16:00. Its member ACME-2 waits on its child from 10:00 to the stop at 12:00, and again from the
// tree's return at 13:00 to the child's close at 15:00: two waits, as the record counts them.
func TestAChildrenWaitEndsWhenItsTreeStopsAndOpensWhenItComesBack(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		worked bool
	}{
		{name: "a root the run runs no work of"},
		{name: "a root whose work the run runs", worked: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := fixtureIssue(t, "ACME-1", "09:00")
			if row.worked {
				root = fixtureIssue(t, "ACME-1", "09:00",
					work(t, phase.Planning, "09:00", "11:30"), work(t, phase.Planning, "13:00", "16:00"))
			}
			root.Status = append(root.Status,
				window.StatusAt{At: at(t, "12:00"), Status: "done"}, window.StatusAt{At: at(t, "13:00"), Status: "todo"})
			root.Timeline.Entries = append(entered(t, "ACME-1", "09:00"),
				window.Entry{At: at(t, "13:00"), Tree: "ACME-1", Generation: 2, Reopen: true})
			root.Timeline.Leaves = []window.Leave{{At: at(t, "12:00"), Status: "done"}}
			if row.worked {
				root.Timeline.Leaves = append(root.Timeline.Leaves, window.Leave{At: at(t, "16:00"), Status: "done"})
			}
			root.Timeline.Lingers = []window.Linger{{At: at(t, "12:00"), Until: at(t, "12:00").Add(72 * time.Hour)}}
			root.Gates = append(openedGate(t, "09:00"),
				window.GateEvent{At: at(t, "13:00"), Kind: "registered", Artifact: "art-2", Step: "spec", Version: 1, Open: true})
			member, child := memberWaitingOnAChild(t)
			got := runFixture(t, fixtureWindow(t, 2, root, member, child),
				Options{Admission: "legion-v20.42.5", Merge: "recorded", Priority: "rank", Seed: 1})
			requireWaitHours(t, got.Scorecard, map[string]WaitHours{
				EndedByLeftWorkflow: {Count: 1, Hours: 2}, EndedByChildrenClosed: {Count: 1, Hours: 2},
			})
		})
	}
}

// A children wait ends when its tree's design gate closes by a registration of the gate closed,
// as by a close of it: the wait reads the gate's state as admission does (gateAt). ACME-1's
// architect registers its tree's gate open at 09:00 and registers it again closed at 12:00, while
// its member ACME-2 waits on its child from 10:00: the wait ends then, by gate_closed, and none
// opens under the gate that stays closed.
func TestAChildrenWaitEndsWhenItsTreesGateIsRegisteredClosed(t *testing.T) {
	t.Parallel()
	root := fixtureIssue(t, "ACME-1", "09:00")
	root.Timeline.Entries = entered(t, "ACME-1", "09:00")
	root.Gates = append(openedGate(t, "09:00"),
		window.GateEvent{At: at(t, "12:00"), Kind: "registered", Artifact: "art-1", Step: "spec", Version: 2})
	member, child := memberWaitingOnAChild(t)
	got := runFixture(t, fixtureWindow(t, 2, root, member, child),
		Options{Admission: "legion-v20.42.5", Merge: "recorded", Priority: "rank", Seed: 1})
	requireWaitHours(t, got.Scorecard, map[string]WaitHours{EndedByGateClosed: {Count: 1, Hours: 2}})
}

func TestAnInitialLinkWaitAndItsLaterReopenCountOnlyTheirOwnHours(t *testing.T) {
	t.Parallel()
	in := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Admitted, "09:00", "17:00"))
	in.Gates = openedGate(t, "09:00")
	in.Holds = []window.HoldSpan{{Start: at(t, "11:00"), End: at(t, "11:30")}}
	in.BlockedBy = []window.BlockLink{
		{Blocker: "ACME-2", From: at(t, "09:30"), To: at(t, "12:00")},
		{Blocker: "ACME-2", From: at(t, "14:00"), To: at(t, "16:00")},
	}
	w := fixtureWindow(t, 2, in, waitFactIssue(t, "ACME-2", ""))
	w.From, w.Before = at(t, "10:00"), window.Duration(2*time.Hour)
	got := runFixture(t, w, Options{Admission: "legion-v20.42.5", Merge: "recorded", Priority: "rank", Seed: 1})
	requireWaitHours(t, got.Scorecard, map[string]WaitHours{EndedByLinkRemoved: {Count: 2, Hours: 4}})
}

func TestAMissingOrParkedBlockerDoesNotCountAsCompleted(t *testing.T) {
	t.Parallel()
	for _, missing := range []bool{false, true} {
		name := "parked"
		if missing {
			name = "missing"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Admitted, "09:00", "14:00"))
			in.Gates = openedGate(t, "09:00")
			in.BlockedBy = []window.BlockLink{{Blocker: "ACME-2", From: at(t, "10:00")}}
			w := fixtureWindow(t, 2, in)
			w.To = at(t, "13:00")
			if !missing {
				blocker := fixtureIssue(t, "ACME-2", "09:00", work(t, phase.Planning, "09:00", "12:00"))
				blocker.Timeline.Leaves[0].Status = "backlog"
				w.Issues[blocker.Key] = blocker
			}
			got := runFixture(t, w, Options{Admission: "legion-v20.42.5", Merge: "recorded", Priority: "rank", Seed: 1})
			requireWaitHours(t, got.Scorecard, map[string]WaitHours{EndedByWindowEnd: {Count: 1, Hours: 3}})
		})
	}
}

func TestAParkedBlockersLaterDispatchCloseEndsItsLinkWait(t *testing.T) {
	t.Parallel()
	in := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Admitted, "09:00", "15:00"))
	in.Gates = openedGate(t, "09:00")
	in.BlockedBy = []window.BlockLink{{Blocker: "ACME-2", From: at(t, "10:00")}}
	blocker := fixtureIssue(t, "ACME-2", "09:00", work(t, phase.Planning, "09:00", "12:00"))
	blocker.Timeline.Leaves[0].Status = "backlog"
	blocker.Status = append(blocker.Status,
		window.StatusAt{At: at(t, "12:00"), Status: "backlog"},
		window.StatusAt{At: at(t, "12:30"), Status: "done"})
	got := runFixture(t, fixtureWindow(t, 2, in, blocker),
		Options{Admission: "legion-v20.42.5", Merge: "recorded", Priority: "rank", Seed: 1})
	requireWaitHours(t, got.Scorecard, map[string]WaitHours{EndedByBlockerDone: {Count: 1, Hours: 2.5}})
}

// A blocker the record shows done before the window's start is done from the start on in the
// run, as in the record, so a link on it holds no wait. ACME-2 implements from 06:00 to 07:00
// and leaves the workflow at done then, an hour before the window opens at 08:00; ACME-1, linked
// blocked by it since 05:00, works its admitted stretch from 09:00 to 14:00 and counts no wait on
// it, where a run that read the blocker as never done would count one from 09:00 to ACME-1's
// leave at 14:00, ended by left_workflow.
func TestABlockerDoneBeforeTheWindowHoldsNoLinkWait(t *testing.T) {
	t.Parallel()
	in := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Admitted, "09:00", "14:00"))
	in.Gates = openedGate(t, "09:00")
	in.BlockedBy = []window.BlockLink{{Blocker: "ACME-2", From: at(t, "05:00")}}
	blocker := fixtureIssue(t, "ACME-2", "06:00", work(t, phase.Implementing, "06:00", "07:00"))
	w := fixtureWindow(t, 2, in, blocker)
	for _, admission := range recordedReleases {
		t.Run(admission, func(t *testing.T) {
			t.Parallel()
			got := runFixture(t, w, Options{Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1})
			requireWaitHours(t, got.Scorecard, nil)
			requireWaitHours(t, Score(w), nil)
		})
	}
}

// The wait on two blockers ends when the last unfinished blocker closes. ACME-2 closed at
// 07:00, before the 08:00 window start; ACME-3 works from 09:00 to 10:00. ACME-1 is already
// working at the start, so it waits only from 08:00 to 10:00, ended by blocker_done. The run's
// timeline retains ACME-2's recorded close, but IssueResult reports no pre-window completion.
func TestAPreWindowCloseDoesNotDelayTheLastBlockersCompletion(t *testing.T) {
	t.Parallel()
	waiter := fixtureIssue(t, "ACME-1", "06:00", work(t, phase.Admitted, "06:00", "14:00"))
	waiter.BlockedBy = []window.BlockLink{
		{Blocker: "ACME-2", From: at(t, "05:00")},
		{Blocker: "ACME-3", From: at(t, "05:00")},
	}
	past := fixtureIssue(t, "ACME-2", "06:00", work(t, phase.Implementing, "06:00", "07:00"))
	last := fixtureIssue(t, "ACME-3", "09:00", work(t, phase.Implementing, "09:00", "10:00"))
	w := fixtureWindow(t, 3, waiter, past, last)
	opts := Options{Admission: "legion-v22.14.1", Merge: "recorded", Priority: "rank", Seed: 1}
	got := runFixture(t, w, opts)
	requireWaitHours(t, got.Scorecard, map[string]WaitHours{EndedByBlockerDone: {Count: 1, Hours: 2}})
	if done := got.Issues[past.Key].Done; !done.IsZero() {
		t.Errorf("the result reports a pre-window completion at %s; want none", clock(done))
	}
	if done := runTimeline(t, w, opts).Issues[past.Key].Done; !done.Equal(at(t, "07:00")) {
		t.Errorf("the timeline closed the past blocker at %s; want 07:00", clock(done))
	}
}
