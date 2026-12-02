package sim

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// waitFixture is the window of the wait tests: an issue that plans for an hour and implements
// for an hour, which the record shows blocked by an issue of the window that never finishes
// from 10:30 until the link is taken off at 11:30.
func waitFixture(t *testing.T) window.Window {
	t.Helper()
	waiting := fixtureIssue(t, "ACME-1", "10:00",
		work(t, phase.Planning, "10:00", "11:00"), work(t, phase.Implementing, "11:00", "12:00"))
	waiting.BlockedBy = []window.BlockLink{{Blocker: "ACME-9", From: at(t, "10:30"), To: at(t, "11:30")}}
	return fixtureWindow(t, 2, waiting, fixtureIssue(t, "ACME-9", "10:00"))
}

// A phase under way goes on while its issue waits on a link, and only its next phase start
// waits: the planning the record shows ends at its own moment though the link stood over it,
// and the implementing that follows starts when the link is taken off.
func TestAPhaseGoesOnWhileItsIssueWaitsAndOnlyTheNextStartWaits(t *testing.T) {
	t.Parallel()
	got := runFixture(t, waitFixture(t), Options{
		Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival", Seed: 1,
	})
	// Planning runs 10:00 to 11:00 through the wait; implementing is due at 11:00 and waits for
	// the link, so it runs 11:30 to 12:30.
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-12:30"}, "12:30"),
		"ACME-9": ran(t, "", nil, ""),
	})
}

// Under a rule that stops the phase, the wait stops the work under way, and what is left of it
// starts again from where it stopped when the issue comes back.
func TestARuleThatStopsThePhaseStopsIt(t *testing.T) {
	t.Parallel()
	got := runFixture(t, waitFixture(t), Options{
		Admission: "test-cap+cap=2+stops=yes", Merge: "recorded", Priority: "test-arrival", Seed: 1,
	})
	// Planning stops at 10:30 with half an hour of its hour left; the link goes at 11:30, the
	// half hour runs to 12:00, and implementing follows it to 13:00.
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-13:00"}, "13:00"),
		"ACME-9": ran(t, "", nil, ""),
	})
}

// A child's filing is work of its parent, at its offset from the parent's start: a hold that
// moves the parent's start moves the filing, and the child arrives that much later.
func TestAChildsFilingMovesWithItsParentsStart(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		hold []window.HoldSpan
		want map[string]IssueResult
	}{
		{
			// The parent starts at its own arrival, files at 10:15 as the record shows, and
			// the child arrives then and starts at once.
			name: "the parent starts when the record started it",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-10:30"}, "10:30"),
				"ACME-2": ran(t, "10:15", []string{"10:15-11:15"}, "11:15"),
			},
		},
		{
			// A hold holds the parent's start to 11:00, an hour after the record's, so the
			// filing a quarter of an hour into its planning falls at 11:15 and the child
			// arrives and starts then.
			name: "a hold moves the parent's start by an hour",
			hold: []window.HoldSpan{{Start: at(t, "10:00"), End: at(t, "11:00"), EndedBy: "released"}},
			want: map[string]IssueResult{
				"ACME-1": ran(t, "11:00", []string{"11:00-11:30"}, "11:30"),
				"ACME-2": ran(t, "11:15", []string{"11:15-12:15"}, "12:15"),
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			parent := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "10:00", "10:30"))
			parent.Children = []window.ChildFiling{{Child: "ACME-2", At: at(t, "10:15")}}
			parent.Holds = row.hold
			child := fixtureIssue(t, "ACME-2", "10:15", work(t, phase.Planning, "10:15", "11:15"))
			child.Parents = []window.ParentLink{{Parent: "ACME-1", From: at(t, "10:15")}}
			got := runFixture(t, fixtureWindow(t, 2, parent, child), Options{
				Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival", Seed: 1,
			})
			requireIssues(t, got, row.want)
		})
	}
}

// An issue that reopens keeps the work the record shows after the reopen: it runs that work
// from the reopen on, takes a slot for it again, and is done when it ends.
func TestAReopenedIssueKeepsItsLaterWork(t *testing.T) {
	t.Parallel()
	reopened := fixtureIssue(t, "ACME-1", "10:00",
		work(t, phase.Planning, "10:00", "11:00"), work(t, phase.Implementing, "13:00", "14:00"))
	reopened.Status = append(reopened.Status, window.StatusAt{At: at(t, "11:00"), Status: "done"},
		window.StatusAt{At: at(t, "13:00"), Status: "todo"})
	reopened.Timeline.Entries = []window.Entry{
		{At: at(t, "10:00"), Tree: "ACME-1", Generation: 1},
		{At: at(t, "13:00"), Tree: "ACME-1", Generation: 2, Reopen: true},
	}
	reopened.Timeline.Leaves = []window.Leave{{At: at(t, "11:00"), Status: "done"}}
	got := runFixture(t, fixtureWindow(t, 1, reopened), Options{
		Admission: "test-cap+cap=1", Merge: "recorded", Priority: "test-arrival", Seed: 1,
	})
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-11:00", "13:00-14:00"}, "14:00"),
	})
}

// A hold on an ancestor holds a start at the hold's own recorded time: the child starts when
// the record released the hold, and the same window without the hold starts it at its arrival.
func TestAnAncestorsHoldHoldsAStartAtItsRecordedTime(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		hold []window.HoldSpan
		want map[string]IssueResult
	}{
		{
			name: "the ancestor is held from 10:00 to 11:00",
			hold: []window.HoldSpan{{Start: at(t, "10:00"), End: at(t, "11:00"), EndedBy: "released"}},
			want: map[string]IssueResult{
				"ACME-1": ran(t, "", nil, ""),
				"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
			},
		},
		{
			name: "the ancestor is held at no moment",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "", nil, ""),
				"ACME-2": ran(t, "10:00", []string{"10:00-11:00"}, "11:00"),
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ancestor := fixtureIssue(t, "ACME-1", "09:00")
			ancestor.Holds = row.hold
			child := fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "11:00"))
			child.Parents = []window.ParentLink{{Parent: "ACME-1", From: at(t, "09:00")}}
			got := runFixture(t, fixtureWindow(t, 2, ancestor, child), Options{
				Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival", Seed: 1,
			})
			requireIssues(t, got, row.want)
		})
	}
}

// A design gate that stands closed holds a member's start until the record opens it.
func TestADesignGateHoldsAStart(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		gates []window.GateEvent
		want  map[string]IssueResult
	}{
		{
			name: "the tree's gate is registered closed and opens at 11:00",
			gates: []window.GateEvent{
				{At: at(t, "09:30"), Kind: "registered", Artifact: "art-1", Step: "spec", Version: 1},
				{At: at(t, "11:00"), Kind: "opened", Artifact: "art-1", Version: 1, Open: true},
			},
			want: map[string]IssueResult{
				"ACME-1": ran(t, "", nil, ""),
				"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
			},
		},
		{
			name: "the tree's gate is registered open",
			gates: []window.GateEvent{
				{At: at(t, "09:30"), Kind: "registered", Artifact: "art-1", Step: "spec", Version: 1, Open: true},
			},
			want: map[string]IssueResult{
				"ACME-1": ran(t, "", nil, ""),
				"ACME-2": ran(t, "10:00", []string{"10:00-11:00"}, "11:00"),
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := fixtureIssue(t, "ACME-1", "09:00")
			root.Gates = row.gates
			member := fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "11:00"))
			member.Parents = []window.ParentLink{{Parent: "ACME-1", From: at(t, "09:30")}}
			w := fixtureWindow(t, 2, root, member)
			w.GateSteps = []string{"spec"}
			got := runFixture(t, w, Options{
				Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival", Seed: 1,
			})
			requireIssues(t, got, row.want)
		})
	}
}

// The daemon's down span holds every start at its recorded time: an issue that arrives while the
// daemon is down starts at the boot that ends the span, and so does a start that falls due
// inside it, while the work already under way runs through it.
func TestADownSpanHoldsEveryStart(t *testing.T) {
	t.Parallel()
	arrived := fixtureIssue(t, "ACME-1", "11:30", work(t, phase.Planning, "11:30", "12:30"))
	working := fixtureIssue(t, "ACME-2", "10:00",
		work(t, phase.Planning, "10:00", "10:30"), work(t, phase.Implementing, "11:15", "12:15"))
	w := fixtureWindow(t, 2, arrived, working)
	w.DownSpans = []window.Span{{From: at(t, "11:00"), To: at(t, "12:00")}}
	w.Boots = []window.Boot{{At: at(t, "12:00"), Started: at(t, "12:00")}}
	got := runFixture(t, w, Options{
		Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival", Seed: 1,
	})
	// ACME-1 arrives at 11:30, inside the span, and starts at the boot; ACME-2's planning runs
	// as the record shows it, and its implementing, due at 11:15, waits for the boot too.
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "12:00", []string{"12:00-13:00"}, "13:00"),
		"ACME-2": ran(t, "10:00", []string{"10:00-13:00"}, "13:00"),
	})
}

// A fact the record places between two pieces of an issue's work stands once the piece before
// it has ended: here the parent files its child at 10:45, after its planning ended at 10:30 and
// before its implementing starts at 11:00, and the child arrives then (and is done at 10:55, so
// the parent's next start waits for no open child). A later stop of the next
// piece cannot unmake work already done.
func TestAChildFiledBetweenTwoPiecesOfWorkArrives(t *testing.T) {
	t.Parallel()
	parent := fixtureIssue(t, "ACME-1", "10:00",
		work(t, phase.Planning, "10:00", "10:30"), work(t, phase.Implementing, "11:00", "11:30"))
	parent.Children = []window.ChildFiling{{Child: "ACME-2", At: at(t, "10:45")}}
	child := fixtureIssue(t, "ACME-2", "10:45", work(t, phase.Planning, "10:45", "10:55"))
	child.Parents = []window.ParentLink{{Parent: "ACME-1", From: at(t, "10:45")}}
	got := runFixture(t, fixtureWindow(t, 2, parent, child), Options{
		Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival", Seed: 1,
	})
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-11:30"}, "11:30"),
		"ACME-2": ran(t, "10:45", []string{"10:45-10:55"}, "10:55"),
	})
}
