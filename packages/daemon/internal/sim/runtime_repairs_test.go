package sim

import (
	"math"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// Accepting cannot open a link course, but it keeps a course that planning opened
// before the window. Merely finding a standing link in accepting opens none.
func TestAnAcceptingIssueKeepsOnlyItsAlreadyOpenLinkCourseAtWindowStart(t *testing.T) {
	t.Parallel()
	for _, standingCourse := range []bool{true, false} {
		name := "a course opened before accepting"
		if !standingCourse {
			name = "a link first seen in accepting"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			iss := fixtureIssue(t, "ACME-1", "09:00",
				work(t, phase.Planning, "09:00", "09:30"),
				work(t, phase.Accepting, "09:30", "12:00"))
			iss.Timeline.Moves = []window.PhaseMove{{At: at(t, "09:30"), From: "planning", To: "accepting"}}
			linkStart := "09:45"
			if standingCourse {
				linkStart = "09:15"
				iss.Timeline.Waits = []window.Wait{{Kind: WaitLink, Start: at(t, linkStart),
					End: at(t, "11:00"), EndedBy: "link_removed", On: []string{"ACME-2"}}}
			}
			iss.BlockedBy = []window.BlockLink{{Blocker: "ACME-2", From: at(t, linkStart), To: at(t, "11:00")}}
			w := fixtureWindow(t, 2, iss, waitFactIssue(t, "ACME-2", ""))
			w.From, w.To, w.Before = at(t, "10:00"), at(t, "13:00"), window.Duration(2*time.Hour)
			got := runFixture(t, w, Options{Admission: "main", Merge: "recorded", Priority: "rank", Seed: 1})
			var want map[string]WaitHours
			if standingCourse {
				want = map[string]WaitHours{EndedByLinkRemoved: {Count: 1, Hours: 1}}
			}
			requireWaitHours(t, got.Scorecard, want)
		})
	}
}

// Reparenting happens during the live parent's work, but the P1 child already
// worked and parked before the window. Its later generation is not its birth.
func TestReparentingAHistoricalIssueKeepsItsArrivalAndUrgentCohort(t *testing.T) {
	t.Parallel()
	parent := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "10:00", "16:00"))
	parent.Gates = openedGate(t, "09:00")
	parent.Children = []window.ChildFiling{{Child: "ACME-2", At: at(t, "11:00"), Moved: true}}
	child := fixtureIssue(t, "ACME-2", "05:00",
		work(t, phase.Implementing, "06:00", "07:00"),
		work(t, phase.Implementing, "13:00", "14:00"))
	rank(t, child, "P1", "b")
	child.Status = append(child.Status,
		window.StatusAt{At: at(t, "07:00"), Status: "backlog"},
		window.StatusAt{At: at(t, "13:00"), Status: "todo"})
	child.Timeline.Entries = []window.Entry{
		{At: at(t, "05:00"), Tree: child.Key, Generation: 1},
		{At: at(t, "13:00"), Tree: parent.Key, Generation: 2, Reopen: true},
	}
	child.Timeline.Leaves = []window.Leave{
		{At: at(t, "07:00"), Status: "backlog"}, {At: at(t, "14:00"), Status: "done"},
	}
	child.Parents = []window.ParentLink{
		{Parent: "ACME-9", From: at(t, "05:00"), To: at(t, "11:00")},
		{Parent: parent.Key, From: at(t, "11:00")},
	}
	w := fixtureWindow(t, 3, parent, child, waitFactIssue(t, "ACME-9", ""))
	tl := runTimeline(t, w, Options{Admission: "legion-v20.42.5", Merge: "recorded", Priority: "rank", Seed: 1})
	if got := tl.Issues[child.Key].Todo; !got.Equal(at(t, "05:00")) {
		t.Errorf("historical arrival = %s; want 05:00", got)
	}
	if got := tl.Issues[child.Key].Done; !got.Equal(at(t, "14:00")) {
		t.Errorf("reopened work is done at %s; want 14:00", got)
	}
	if got := Measure(tl).Urgent["P1"]; got != (UrgentWait{}) {
		t.Errorf("a historical issue entered the window's P1 arrival cohort: %+v", got)
	}
}

func TestMovingANewChildBeforeItsArrivalStillMovesItsFilingWithItsParent(t *testing.T) {
	t.Parallel()
	parent := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "12:00", "13:00"))
	parent.Gates = openedGate(t, "09:00")
	parent.Children = []window.ChildFiling{{Child: "ACME-2", At: at(t, "12:30"), Moved: true}}
	child := fixtureIssue(t, "ACME-2", "13:00", work(t, phase.Implementing, "13:00", "14:00"))
	child.Parents = []window.ParentLink{{Parent: parent.Key, From: at(t, "12:30")}}
	tl := runTimeline(t, fixtureWindow(t, 2, parent, child),
		Options{Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival", Seed: 1})
	if got := tl.Issues[child.Key].Todo; !got.Equal(at(t, "11:00")) {
		t.Errorf("new child's arrival = %s; want 11:00 at its offset from the moved filing", got)
	}
	if got := tl.Issues[child.Key].Done; !got.Equal(at(t, "12:00")) {
		t.Errorf("new child's work is done at %s; want 12:00", got)
	}
}

// No daemon leave or new entry accompanies the four-second Dispatch park. The
// later gate line belongs to the same live generation, whose work is unfinished.
func TestAReversedDispatchParkDoesNotEndARecordedStage(t *testing.T) {
	t.Parallel()
	iss := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Admitted, "09:00", "09:20"))
	iss.Timeline.Entries = entered(t, iss.Key, "09:00")
	iss.Timeline.Leaves = nil
	iss.Status = append(iss.Status,
		window.StatusAt{At: at(t, "09:30"), Status: "backlog"},
		window.StatusAt{At: at(t, "09:30:04"), Status: "in_progress"})
	iss.Gates = openedGate(t, "11:00")
	w := fixtureWindow(t, 1, iss)
	w.From, w.To, w.Before = at(t, "10:00"), at(t, "13:00"), window.Duration(2*time.Hour)
	for _, row := range []struct {
		name string
		card Scorecard
	}{
		{name: "record", card: Score(w)},
		{name: "run", card: runFixture(t, w, Options{Admission: "legion-v20.42.5", Merge: "recorded", Priority: "rank", Seed: 1}).Scorecard},
	} {
		if row.card.InFlight.Hours != 3 || row.card.WorkLeft != 1 {
			t.Errorf("%s: in-flight hours = %g, work left = %d; want 3 and 1", row.name, row.card.InFlight.Hours, row.card.WorkLeft)
		}
	}
}

// The tree root has no worker segment, so admission uses leftByRecord rather
// than a simulated stage. Its same-generation continuation must allow the member.
func TestAReversedDispatchParkDoesNotStopAnUnworkedRootsTree(t *testing.T) {
	t.Parallel()
	root := fixtureIssue(t, "ACME-1", "09:00")
	root.Timeline.Entries = entered(t, root.Key, "09:00")
	root.Status = append(root.Status,
		window.StatusAt{At: at(t, "09:30"), Status: "backlog"},
		window.StatusAt{At: at(t, "09:30:04"), Status: "in_progress"})
	root.Gates = openedGate(t, "11:00")
	member := fixtureIssue(t, "ACME-2", "12:00", work(t, phase.Planning, "12:00", "13:00"))
	member.Parents = []window.ParentLink{{Parent: root.Key, From: at(t, "12:00")}}
	member.Timeline.Entries = entered(t, root.Key, "12:00")
	got := runFixture(t, fixtureWindow(t, 2, root, member),
		Options{Admission: "legion-v20.42.5", Merge: "recorded", Priority: "rank", Seed: 1})
	requireIssues(t, got, map[string]IssueResult{
		root.Key: ran(t, "", nil, ""), member.Key: ran(t, "12:00", []string{"12:00-13:00"}, "13:00"),
	})
}

func TestReopenedAdmittedWorkDoesNotInheritAPastReviewPhase(t *testing.T) {
	t.Parallel()
	for _, prior := range []phase.Phase{phase.Accepting, phase.Retro, phase.Merging} {
		t.Run(string(prior), func(t *testing.T) {
			t.Parallel()
			iss := fixtureIssue(t, "ACME-1", "09:00",
				work(t, phase.Reviewing, "09:00", "10:00"),
				work(t, prior, "10:00", "11:00"),
				work(t, phase.Admitted, "12:00", "14:00"))
			iss.Timeline.Entries = []window.Entry{
				{At: at(t, "09:00"), Tree: iss.Key, Generation: 1},
				{At: at(t, "12:00"), Tree: iss.Key, Generation: 2, Reopen: true},
			}
			iss.Timeline.Moves = []window.PhaseMove{{At: at(t, "10:00"), From: "reviewing", To: string(prior)}}
			iss.Timeline.Leaves = []window.Leave{{At: at(t, "11:00"), Status: "backlog"}}
			iss.Timeline.Slots = []window.SlotSpan{{Start: at(t, "12:00"), End: at(t, "13:00")}}
			iss.Status = append(iss.Status, window.StatusAt{At: at(t, "11:00"), Status: "backlog"},
				window.StatusAt{At: at(t, "12:00"), Status: "todo"})
			w := fixtureWindow(t, 1, iss)
			w.From, w.To, w.Before = at(t, "12:00"), at(t, "14:00"), window.Duration(4*time.Hour)
			got := Score(w)
			if got.PastReviewHolding.Hours != 0 || got.PastReviewNotHolding.Hours != 0 {
				t.Errorf("reopened admitted work is past review: holding %+v, not holding %+v", got.PastReviewHolding, got.PastReviewNotHolding)
			}
			if got.SlotHoursNoTurn != 1 || got.InFlight.Hours != 2 || got.WorkLeft != 1 {
				t.Errorf("reopened occupancy: no-turn slots %g, flight %g, work left %d; want 1, 2, 1", got.SlotHoursNoTurn, got.InFlight.Hours, got.WorkLeft)
			}
		})
	}
}

// The move and read follow retro by one second, but merging has no worker
// segment. Both answers belong to that merging visit at 11:30:01, not retro's end.
func TestASendBackReadDecidesANoWorkerPhaseVisitAtItsOwnMoment(t *testing.T) {
	t.Parallel()
	for _, conflict := range []bool{false, true} {
		name, answer, done := "clean removes rework", "clean", "11:30:01"
		var loop LoopRounds
		if conflict {
			name, answer, done = "conflict retains rework", "conflict", "13:00:00"
			loop = LoopRounds{Rounds: 1, Hours: (time.Hour - time.Second).Hours()}
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			iss := fixtureIssue(t, "ACME-1", "10:00",
				work(t, phase.Implementing, "10:00", "11:00"),
				work(t, phase.Retro, "11:00", "11:30"),
				work(t, phase.Implementing, "12:00", "12:30"),
				work(t, phase.Merging, "12:30", "13:00"))
			iss.Repo = conflictRepo
			iss.Timeline.Moves = []window.PhaseMove{
				{At: at(t, "11:30"), From: "retro", To: "merging", Trigger: "retro_completed"},
				sentBack(t, "11:30:01", phase.Merging, "conflict", "conflict"),
			}
			reads(iss, stateRead(t, "11:30:01", firstPull, "h1", "c0", true))
			w := withPulls(recordedBy(conflictWindow(t, 2, iss), recordedRule),
				pull(firstPull, iss.Key, []window.PRHead{readHead(t, "h1", verdict(1, conflict))}))
			got := runFixture(t, w, Options{Admission: recordedRule, Merge: "recorded", Priority: "rank", Seed: 1})
			requireDecisions(t, got, []string{"11:30:01 #10 base c1 " + answer + " git-with-the-base"})
			requireDone(t, got, iss.Key, done)
			if gotLoop := got.Scorecard.Loops["conflict"]; gotLoop.Rounds != loop.Rounds || math.Abs(gotLoop.Hours-loop.Hours) > 1e-12 {
				t.Errorf("conflict loop = %+v; want %+v", gotLoop, loop)
			}
			if decisions := got.Conflicts.Decisions; len(decisions) == 1 && decisions[0].Phase != phase.Merging {
				t.Errorf("send-back read decided in %s; want merging", decisions[0].Phase)
			}
		})
	}
}

func TestACleanGapReadDoesNotUndoAnEarlierSendBack(t *testing.T) {
	t.Parallel()
	iss := fixtureIssue(t, "ACME-1", "10:00",
		work(t, phase.Merging, "10:00", "11:30"),
		work(t, phase.Implementing, "12:00", "12:30"),
		work(t, phase.Merging, "12:30", "13:00"))
	iss.Repo = conflictRepo
	iss.Timeline.Moves = []window.PhaseMove{sentBack(t, "11:30", phase.Merging, "conflict", "conflict")}
	reads(iss, stateRead(t, "11:30:01", firstPull, "h1", "c0", true))
	w := withPulls(recordedBy(conflictWindow(t, 2, iss), recordedRule),
		pull(firstPull, iss.Key, []window.PRHead{readHead(t, "h1", verdict(1, false))}))
	got := runFixture(t, w, Options{Admission: recordedRule, Merge: "recorded", Priority: "rank", Seed: 1})
	requireDecisions(t, got, []string{"11:30:01 #10 base c1 clean git-with-the-base"})
	requireDone(t, got, iss.Key, "13:00:00")
	requireLoop(t, got, "conflict", LoopRounds{Rounds: 1, Hours: 1})
}
