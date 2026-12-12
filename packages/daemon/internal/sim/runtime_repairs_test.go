package sim

import (
	"math"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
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

// The only admitted segment starts after the generation parked. Its architect's late
// housekeeping must not reopen a children wait or restore its member's admission demand.
func TestLateAdmittedHousekeepingDoesNotReviveAStoppedTree(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		active  bool
		leave   bool
		reopen  bool
		stopped bool
	}{
		{name: "todo is not a new entry", stopped: true},
		{name: "active status reverses a Dispatch-only park", active: true},
		{name: "an authoritative leave still wins", active: true, leave: true, stopped: true},
		{name: "a real unworked entry returns the tree", reopen: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := fixtureIssue(t, "ACME-1", "06:00",
				window.WorkSegment{Phase: string(phase.Admitted), Start: at(t, "08:00"), EndedBy: "open"})
			root.Timeline.Entries = entered(t, root.Key, "06:00")
			status := "todo"
			if row.active {
				status = "in_progress"
			}
			root.Status = append(root.Status,
				window.StatusAt{At: at(t, "07:00"), Status: "backlog"},
				window.StatusAt{At: at(t, "07:00:04"), Status: status})
			if row.leave {
				root.Timeline.Leaves = []window.Leave{{At: at(t, "07:30"), Status: "backlog"}}
			}
			root.Gates = openedGate(t, "06:00")
			if row.reopen {
				root.Timeline.Entries = append(root.Timeline.Entries,
					window.Entry{At: at(t, "09:00"), Tree: root.Key, Generation: 2, Reopen: true})
				root.Gates = append(root.Gates,
					window.GateEvent{At: at(t, "09:00"), Kind: "registered", Artifact: "art-1", Step: "spec", Version: 1, Open: true})
			}
			root.Gates = append(root.Gates,
				window.GateEvent{At: at(t, "11:00"), Kind: "closed", Artifact: "art-1", Version: 1})
			member := fixtureIssue(t, "ACME-2", "06:00", work(t, phase.Implementing, "06:30", "14:00"))
			member.Parents = []window.ParentLink{{Parent: root.Key, From: at(t, "06:00")}}
			member.Timeline.Entries = entered(t, root.Key, "06:30")
			w := recordedBy(fixtureWindow(t, 2, root, member), "legion-v20.42.5")
			w.From, w.To, w.Before = at(t, "10:00"), at(t, "12:00"), window.Duration(4*time.Hour)
			got := runFixture(t, w, Options{Admission: "legion-v20.42.5", Merge: "recorded", Priority: "rank", Seed: 1})
			var waits map[string]WaitHours
			if !row.stopped {
				waits = map[string]WaitHours{EndedByGateClosed: {Count: 1, Hours: 1}}
			}
			requireWaitHours(t, got.Scorecard, waits)
			for _, reading := range []struct {
				name string
				card Scorecard
			}{
				{name: "record", card: Score(w)},
				{name: "run", card: got.Scorecard},
			} {
				if row.stopped {
					if reading.card.WaitOnlyForSlot != (Occupancy{}) {
						t.Errorf("%s: stopped tree supplies admission demand: %+v", reading.name, reading.card.WaitOnlyForSlot)
					}
					if reading.card.InFlight.Hours != 2 || reading.card.StartedWithoutSlot.Hours != 2 {
						t.Errorf("%s: member flight and slotless work = %g and %g; want 2 each",
							reading.name, reading.card.InFlight.Hours, reading.card.StartedWithoutSlot.Hours)
					}
				} else if reading.card.WaitOnlyForSlot.Hours <= 0 {
					t.Errorf("%s: live tree supplies no admission demand", reading.name)
				}
			}
		})
	}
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

// Testing ends before a reviewing visit with no worker sends the issue back. Its
// return in reviewing ends before another no-worker visit, in accepting, sends it
// back again. Dropping the first loop must move the second visit's read with its
// send-back, without changing that read's recorded question or reusing the first.
func TestConsecutiveNoWorkerSendBacksKeepTheirOwnReadsWhenALoopDisappears(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, secondAt, decided, answer, done string
		conflict, repeatFirst                 bool
		loop                                  LoopRounds
	}{
		{
			name: "two clean answers remove both loops", secondAt: "13:00:02",
			decided: "11:30:03", answer: "clean", done: "11:30:03",
		},
		{
			name: "equal offsets keep the second head's conflicting answer", secondAt: "13:00:01",
			decided: "11:30:02", answer: "conflict", done: "15:00:00", conflict: true,
			loop: LoopRounds{Rounds: 1, Hours: (3*time.Hour - 2*time.Second).Hours()},
		},
		{
			name: "another read of the first visit cannot decide the second", secondAt: "13:00:01",
			decided: "11:30:02", answer: "conflict", done: "15:00:00", conflict: true, repeatFirst: true,
			loop: LoopRounds{Rounds: 1, Hours: (3*time.Hour - 2*time.Second).Hours()},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			iss := fixtureIssue(t, "ACME-1", "10:00",
				work(t, phase.Testing, "10:00", "11:30"),
				work(t, phase.Implementing, "12:00", "12:30"),
				work(t, phase.Reviewing, "12:30", "13:00"),
				work(t, phase.Implementing, "14:00", "14:30"),
				work(t, phase.Accepting, "14:30", "15:00"))
			iss.Repo = conflictRepo
			iss.Timeline.Moves = []window.PhaseMove{
				{At: at(t, "11:30"), From: "testing", To: "reviewing", Trigger: string(raw.TriggerTesterPassed)},
				sentBack(t, "11:30:01", phase.Reviewing, "conflict", "conflict"),
				{At: at(t, "13:00"), From: "reviewing", To: "accepting", Trigger: string(raw.TriggerReviewApproved)},
				sentBack(t, row.secondAt, phase.Accepting, "conflict", "conflict"),
			}
			first := stateRead(t, "11:30:01", firstPull, "h1", "c0", true)
			questions := []window.MergeStateRead{first}
			phases := []phase.Phase{phase.Reviewing}
			wantDecisions := []string{"11:30:01 #10 base c1 clean git-with-the-base"}
			if row.repeatFirst {
				questions = append(questions, first)
				phases = append(phases, phase.Reviewing)
				wantDecisions = append(wantDecisions, wantDecisions[0])
			}
			questions = append(questions, stateRead(t, row.secondAt, firstPull, "h2", "c2", true))
			phases = append(phases, phase.Accepting)
			wantDecisions = append(wantDecisions, row.decided+" #10 base c1 "+row.answer+" git-with-the-base")
			reads(iss, questions...)
			w := withPulls(recordedBy(conflictWindow(t, 2, iss), recordedRule),
				pull(firstPull, iss.Key, []window.PRHead{
					readHead(t, "h1", verdict(1, false)),
					readHead(t, "h2", verdict(1, row.conflict)),
				}))
			got := runFixture(t, w, Options{Admission: recordedRule, Merge: "recorded", Priority: "rank", Seed: 1})
			requireDecisions(t, got, wantDecisions)
			if decisions := got.Conflicts.Decisions; len(decisions) == len(questions) {
				for place, question := range questions {
					decision := decisions[place]
					if decision.Head != question.HeadSHA || decision.Phase != phases[place] || !decision.Recorded.Equal(question.At) {
						t.Errorf("decision %d = %+v; want head %s, phase %s and original read moment %s",
							place, decision, question.HeadSHA, phases[place], clock(question.At))
					}
					after := iss.Timeline.MergeStateReads[place]
					if !after.At.Equal(question.At) || after.HeadSHA != question.HeadSHA || after.Base != question.Base || after.BaseSHA != question.BaseSHA {
						t.Errorf("read %d = %+v; want original question %+v", place, after, question)
					}
				}
			}
			requireDone(t, got, iss.Key, row.done)
			if loop := got.Scorecard.Loops["conflict"]; loop.Rounds != row.loop.Rounds || math.Abs(loop.Hours-row.loop.Hours) > 1e-12 {
				t.Errorf("conflict loop = %+v; want %+v", loop, row.loop)
			}
			if got.Scorecard.WorkLeft != 0 {
				t.Errorf("work left = %d; want none", got.Scorecard.WorkLeft)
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

// ACME-1's architect works at admitted from 09:00 to 11:30 under its tree's gate, open from
// 08:30, and its planning follows at 11:30. Its child ACME-2 hangs under it from 10:00, so the
// children-first wait gives the slot back at 10:00 while the architect works on. The gate closes
// at 10:30, which ends that wait, and opens again at 12:00; the child closes at 11:00. A gate holds
// the first worker phase alone, so the line hands the running issue its slot back once nothing
// else holds it: at 10:30, or at 11:15 where an unfinished link or a hold stands until then. The
// gate still holds the planning due at 11:30 until it opens at 12:00, so ACME-1 is done at 13:00
// in every row.
func TestAReleasedSlotComesBackWhenItsWaitEndsUnderAClosedGate(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		link, hold bool
		returned   string
	}{
		{name: "nothing else holds it", returned: "10:30"},
		{name: "an unfinished link holds it", link: true, returned: "11:15"},
		{name: "a hold holds it", hold: true, returned: "11:15"},
	} {
		for _, admission := range []string{"legion-v20.42.5", "legion-v22.14.1", "main"} {
			t.Run(row.name+" under "+admission, func(t *testing.T) {
				t.Parallel()
				root := fixtureIssue(t, "ACME-1", "09:00",
					work(t, phase.Admitted, "09:00", "11:30"), work(t, phase.Planning, "11:30", "12:30"))
				root.Gates = append(openedGate(t, "08:30"),
					window.GateEvent{At: at(t, "10:30"), Kind: "closed", Artifact: "art-1", Version: 1},
					window.GateEvent{At: at(t, "12:00"), Kind: "opened", Artifact: "art-1", Version: 1, Open: true})
				child := waitFactIssue(t, "ACME-2", "11:00")
				child.Parents = []window.ParentLink{{Parent: root.Key, From: at(t, "10:00")}}
				issues := []*window.Issue{root, child}
				want := map[string]IssueResult{
					root.Key:  ran(t, "09:00", []string{"09:00-10:00", row.returned + "-13:00"}, "13:00"),
					child.Key: ran(t, "", nil, ""),
				}
				if row.link {
					root.BlockedBy = []window.BlockLink{{Blocker: "ACME-3", From: at(t, "10:15"), To: at(t, "11:15")}}
					issues = append(issues, waitFactIssue(t, "ACME-3", ""))
					want["ACME-3"] = ran(t, "", nil, "")
				}
				if row.hold {
					root.Holds = []window.HoldSpan{{Start: at(t, "10:15"), End: at(t, "11:15")}}
				}
				got := runFixture(t, fixtureWindow(t, 2, issues...), Options{
					Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1,
				})
				requireIssues(t, got, want)
			})
		}
	}
}

// ACME-1 roots a tree it entered at 09:00 with no work of its own the window holds; it parks at
// 10:30 and is admitted again at 11:00. Its member ACME-2 works a two-hour phase from 10:00, and
// ACME-3, of no tree, reaches the line at 10:15 for an hour of planning, with one slot in the
// window. The tree's stop at 10:30 stops ACME-2's work with an hour and a half left, as the daemon
// suspends the roles of the tree, and what is left comes back through the line once the tree is
// back at 11:00. Implementing keeps a slot: ACME-2 gives its slot back at 10:30, ACME-3 takes it
// then, and ACME-2 starts again when ACME-3 is done at 11:30, to 13:00. Accepting keeps none:
// ACME-3 takes the free slot at 10:15, and ACME-2 starts again at 11:00 without one, the slot
// still held, to 12:30.
func TestAStoppedTreeStopsItsMembersWorkUntilItComesBack(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		phase  phase.Phase
		member IssueResult
		other  IssueResult
	}{
		{
			name: "a phase that keeps a slot takes one first", phase: phase.Implementing,
			member: ran(t, "10:00", []string{"10:00-10:30", "11:30-13:00"}, "13:00"),
			other:  ran(t, "10:30", []string{"10:30-11:30"}, "11:30"),
		},
		{
			name: "a phase that keeps none starts again without one", phase: phase.Accepting,
			member: ran(t, "10:00", nil, "12:30"),
			other:  ran(t, "10:15", []string{"10:15-11:15"}, "11:15"),
		},
	} {
		for _, admission := range []string{"legion-v20.42.5", "main"} {
			t.Run(row.name+" under "+admission, func(t *testing.T) {
				t.Parallel()
				root := fixtureIssue(t, "ACME-1", "09:00")
				root.Timeline.Entries = []window.Entry{
					{At: at(t, "09:00"), Tree: "ACME-1", Generation: 1},
					{At: at(t, "11:00"), Tree: "ACME-1", Generation: 2, Reopen: true},
				}
				root.Timeline.Leaves = []window.Leave{{At: at(t, "10:30"), Status: "backlog"}}
				root.Status = append(root.Status, window.StatusAt{At: at(t, "10:30"), Status: "backlog"},
					window.StatusAt{At: at(t, "11:00"), Status: "todo"})
				root.Gates = openedGate(t, "09:00")
				member := fixtureIssue(t, "ACME-2", "10:00", work(t, row.phase, "10:00", "12:00"))
				member.Parents = []window.ParentLink{{Parent: root.Key, From: at(t, "10:00")}}
				member.Timeline.Entries = entered(t, root.Key, "10:00")
				other := fixtureIssue(t, "ACME-3", "10:15", work(t, phase.Planning, "10:15", "11:15"))
				got := runFixture(t, fixtureWindow(t, 1, root, member, other), Options{
					Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1,
				})
				requireIssues(t, got, map[string]IssueResult{
					root.Key: ran(t, "", nil, ""), member.Key: row.member, other.Key: row.other,
				})
			})
		}
	}
}

// The daemon is down from 09:30 and a process of it starts at 10:00, which decides nothing until
// its first decision: the reconcile's holding line where the record has one, the readiness line
// where it has only that, and nothing where it has neither. ACME-1 plans on the window's one slot
// to 10:10 and ACME-2 reaches the line at 10:05, both inside that span: ACME-1 is done at 10:10,
// but its slot comes back, and ACME-2 starts, only at the first decision. A window that starts
// at 10:05, inside the span, enters ACME-1 holding its recorded slot and holds that slot to the
// first decision too.
func TestNoPassRunsBeforeABootsFirstDecision(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, from   string
		boot         window.Boot
		acme1, acme2 IssueResult
	}{
		{
			name:  "the reconcile's holding line",
			boot:  window.Boot{At: at(t, "10:00"), Holding: at(t, "10:20"), Started: at(t, "10:25")},
			acme1: ran(t, "09:00", []string{"09:00-10:20"}, "10:10"),
			acme2: ran(t, "10:20", []string{"10:20-11:20"}, "11:20"),
		},
		{
			name:  "the readiness line alone",
			boot:  window.Boot{At: at(t, "10:00"), Started: at(t, "10:25")},
			acme1: ran(t, "09:00", []string{"09:00-10:25"}, "10:10"),
			acme2: ran(t, "10:25", []string{"10:25-11:25"}, "11:25"),
		},
		{
			name:  "the process start alone",
			boot:  window.Boot{At: at(t, "10:00")},
			acme1: ran(t, "09:00", []string{"09:00-10:10"}, "10:10"),
			acme2: ran(t, "10:10", []string{"10:10-11:10"}, "11:10"),
		},
		{
			name: "a window that starts inside the span", from: "10:05",
			boot:  window.Boot{At: at(t, "10:00"), Holding: at(t, "10:20"), Started: at(t, "10:25")},
			acme1: ran(t, "", []string{"10:05-10:20"}, "10:10"),
			acme2: ran(t, "10:20", []string{"10:20-11:20"}, "11:20"),
		},
	} {
		for _, admission := range []string{"test-cap+cap=1", "legion-v20.42.5+cap=1", "main+cap=1"} {
			t.Run(row.name+" under "+admission, func(t *testing.T) {
				t.Parallel()
				working := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Planning, "09:00", "10:10"))
				working.Timeline.Slots = []window.SlotSpan{{Start: at(t, "09:00"), End: at(t, "10:20")}}
				w := fixtureWindow(t, 1, working,
					fixtureIssue(t, "ACME-2", "10:05", work(t, phase.Planning, "10:05", "11:05")))
				w.DownSpans = []window.Span{{From: at(t, "09:30"), To: at(t, "10:00")}}
				w.Boots = []window.Boot{row.boot}
				if row.from != "" {
					w.From, w.Before = at(t, row.from), window.Duration(2*time.Hour)
				}
				got := runFixture(t, w, Options{Admission: admission, Merge: "recorded", Priority: "test-arrival", Seed: 1})
				requireIssues(t, got, map[string]IssueResult{"ACME-1": row.acme1, "ACME-2": row.acme2})
			})
		}
	}
}

// ACME-1's record plans for three hours from 12:00 and creates ACME-2 under it at 12:30, at P1
// and rank b; a person raises ACME-2 to P0 at 12:45, and it reaches the line at 13:00 for an hour
// of implementing. The run starts ACME-1 at its arrival at 10:00, so its filing falls at 10:30,
// and ACME-2 comes into being then and reaches the line half an hour later, at 11:00. Until 12:30
// ACME-2 stands as the record created it, and its raise to P0 keeps its own moment, after its
// first slot: it reaches the line at P1, neither at no priority nor at the P0 its recorded
// arrival shows. It hangs under ACME-1 from its filing on, so under the daemon's own rule
// ACME-1's planning stops at 10:30 with two and a half hours left, and runs them once ACME-2 is
// done at 12:00.
func TestAChildFiledBeforeItsCreationStandsAsItWasCreated(t *testing.T) {
	t.Parallel()
	fixture := func(t *testing.T) window.Window {
		t.Helper()
		parent := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "12:00", "15:00"))
		parent.Children = []window.ChildFiling{{Child: "ACME-2", At: at(t, "12:30")}}
		parent.Gates = openedGate(t, "09:00")
		child := fixtureIssue(t, "ACME-2", "13:00", work(t, phase.Implementing, "13:00", "14:00"))
		child.Status = append([]window.StatusAt{{At: at(t, "12:30"), Status: "backlog"}}, child.Status...)
		child.Priority = []window.PriorityAt{{At: at(t, "12:30"), Priority: "P1"}, {At: at(t, "12:45"), Priority: "P0"}}
		child.Rank = []window.RankAt{{At: at(t, "12:30"), Rank: "b"}}
		child.Parents = []window.ParentLink{{Parent: parent.Key, From: at(t, "12:30")}}
		return fixtureWindow(t, 2, parent, child)
	}
	t.Run("the priority it was created with", func(t *testing.T) {
		t.Parallel()
		got := runFixture(t, fixture(t), Options{Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival", Seed: 1})
		urgent := got.Scorecard.Urgent
		if p1 := urgent["P1"]; p1.Issues != 1 || math.Abs(p1.FirstSlot.MedianMinutes) > 1e-9 || math.Abs(p1.Done.MedianMinutes-60) > 1e-9 {
			t.Errorf("the run's wait of P1 work is %+v; want ACME-2 alone, its first slot at once and its done an hour on", p1)
		}
		if p0 := urgent["P0"]; p0.Issues != 0 {
			t.Errorf("the run's wait of P0 work is %+v; want none, the raise to P0 coming after ACME-2's first slot", p0)
		}
	})
	t.Run("the parent it was created under", func(t *testing.T) {
		t.Parallel()
		got := runFixture(t, fixture(t), Options{Admission: "main+cap=2", Merge: "recorded", Priority: "rank", Seed: 1})
		requireIssues(t, got, map[string]IssueResult{
			"ACME-1": ran(t, "10:00", []string{"10:00-10:30", "12:00-14:30"}, "14:30"),
			"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
		})
	})
}

// The parent's three recorded hours of planning start two hours early, so its
// 12:30 filing creates the unworked child at 10:30. A child created in icebox or
// done must not stop that work. A later reopening keeps its recorded moment.
func TestAnEarlyFiledChildKeepsItsCreationStatusUntilARecordedChange(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, status string
		reopen       bool
		parent       IssueResult
		wait         WaitHours
	}{
		{
			name: "an icebox child holds nothing", status: "icebox",
			parent: ran(t, "10:00", []string{"10:00-13:00"}, "13:00"),
		},
		{
			name: "a done child holds nothing", status: "done",
			parent: ran(t, "10:00", []string{"10:00-13:00"}, "13:00"),
		},
		{
			name: "a later reopening keeps its own moment", status: "icebox", reopen: true,
			parent: ran(t, "10:00", []string{"10:00-12:45", "13:15-13:30"}, "13:30"),
			wait:   WaitHours{Count: 1, Hours: 0.5},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			parent := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "12:00", "15:00"))
			parent.Children = []window.ChildFiling{{Child: "ACME-2", At: at(t, "12:30")}}
			parent.Gates = openedGate(t, "09:00")
			child := &window.Issue{
				Key: "ACME-2", Project: "ACME",
				Status:  []window.StatusAt{{At: at(t, "12:30"), Status: row.status}},
				Parents: []window.ParentLink{{Parent: parent.Key, From: at(t, "12:30")}},
			}
			w := fixtureWindow(t, 2, parent, child)
			if row.reopen {
				child.Status = append(child.Status,
					window.StatusAt{At: at(t, "12:45"), Status: "backlog"},
					window.StatusAt{At: at(t, "13:15"), Status: "done"})
				// Ordinary passes at both later changes observe them without
				// turning a status observation into a new kind of admission pass.
				w.TickInterval = window.Duration(15 * time.Minute)
			}
			got := runFixture(t, w, Options{Admission: "main+cap=2", Merge: "recorded", Priority: "rank", Seed: 1})
			requireIssues(t, got, map[string]IssueResult{
				parent.Key: row.parent,
				child.Key:  ran(t, "", nil, ""),
			})
			requireWaitHours(t, got.Scorecard, map[string]WaitHours{EndedByChildrenClosed: row.wait})
		})
	}
}

// ACME-1's three hours of planning start at 10:00 instead of the record's 12:00, so its
// 12:30 filing creates ACME-2 at 10:30 and brings it to the line at 11:00 instead of 13:00.
// ACME-3's 75 minutes of planning start at 11:30 instead of 13:30 and finish at 12:45,
// not the record's 14:45. A link ACME-2 was created with must hold it until that finish,
// or the link's own removal. A link added at 12:40, after creation but before recorded todo,
// must not hold it earlier. Main stops ACME-1 for its child from 10:30 until the child closes.
func TestAChildFiledBeforeItsCreationWaitsOnItsInitialBlockers(t *testing.T) {
	t.Parallel()
	fixture := func(t *testing.T, linkFrom, linkTo string) window.Window {
		t.Helper()
		parent := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "12:00", "15:00"))
		parent.Children = []window.ChildFiling{{Child: "ACME-2", At: at(t, "12:30")}}
		parent.Gates = openedGate(t, "09:00")
		child := fixtureIssue(t, "ACME-2", "13:00", work(t, phase.Implementing, "15:00", "16:00"))
		child.Status = append([]window.StatusAt{{At: at(t, "12:30"), Status: "backlog"}}, child.Status...)
		child.Priority = []window.PriorityAt{{At: at(t, "12:30"), Priority: "P1"}}
		child.Rank = []window.RankAt{{At: at(t, "12:30"), Rank: "b"}}
		child.Parents = []window.ParentLink{{Parent: parent.Key, From: at(t, "12:30")}}
		child.BlockedBy = []window.BlockLink{{Blocker: "ACME-3", From: at(t, linkFrom), To: moment(t, linkTo)}}
		blocker := fixtureIssue(t, "ACME-3", "11:30", work(t, phase.Planning, "13:30", "14:45"))
		return fixtureWindow(t, 2, parent, child, blocker)
	}
	for _, row := range []struct {
		name, from, to     string
		child, parent      IssueResult
		waitMinutes, hours float64
	}{
		{
			name: "an initial link waits for the run's blocker", from: "12:30",
			child:       ran(t, "12:45", []string{"12:45-13:45"}, "13:45"),
			parent:      ran(t, "10:00", []string{"10:00-10:30", "13:45-16:15"}, "16:15"),
			waitMinutes: 105, hours: 3.25,
		},
		{
			name: "an initial link ends at its recorded removal", from: "12:30", to: "12:40",
			child:       ran(t, "12:40", []string{"12:40-13:40"}, "13:40"),
			parent:      ran(t, "10:00", []string{"10:00-10:30", "13:40-16:10"}, "16:10"),
			waitMinutes: 100, hours: 19.0 / 6,
		},
		{
			name: "a link added before recorded todo keeps its own moment", from: "12:40",
			child:  ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
			parent: ran(t, "10:00", []string{"10:00-10:30", "12:00-14:30"}, "14:30"),
			hours:  1.5,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := runFixture(t, fixture(t, row.from, row.to),
				Options{Admission: "main+cap=2", Merge: "recorded", Priority: "rank", Seed: 1})
			requireIssues(t, got, map[string]IssueResult{
				"ACME-1": row.parent,
				"ACME-2": row.child,
				"ACME-3": ran(t, "11:30", []string{"11:30-12:45"}, "12:45"),
			})
			urgent := got.Scorecard.Urgent["P1"]
			if urgent.Issues != 1 || urgent.FirstSlot.Cut != 0 || urgent.Done.Cut != 0 ||
				math.Abs(urgent.FirstSlot.MedianMinutes-row.waitMinutes) > 1e-9 ||
				math.Abs(urgent.FirstSlot.P90Minutes-row.waitMinutes) > 1e-9 ||
				math.Abs(urgent.Done.MedianMinutes-row.waitMinutes-60) > 1e-9 ||
				math.Abs(urgent.Done.P90Minutes-row.waitMinutes-60) > 1e-9 {
				t.Errorf("P1 wait = %+v; want one child, %.0f minutes to its slot and %.0f to done",
					urgent, row.waitMinutes, row.waitMinutes+60)
			}
			line := got.Scorecard.LineWait
			if math.Abs(line.FirstStart.P90Minutes-row.waitMinutes) > 1e-9 ||
				math.Abs(line.Return.MedianMinutes-row.waitMinutes-90) > 1e-9 ||
				math.Abs(line.Return.P90Minutes-row.waitMinutes-90) > 1e-9 {
				t.Errorf("line waits = %+v; want first-start p90 %.0f and parent return %.0f minutes",
					line, row.waitMinutes, row.waitMinutes+90)
			}
			wait := got.Scorecard.Waits[EndedByChildrenClosed]
			if wait.Count != 1 || math.Abs(wait.Hours-row.hours) > 1e-9 {
				t.Errorf("children-closed wait = %+v; want one wait of %.9g hours from 10:30 to the child's close",
					wait, row.hours)
			}
			for cause, wait := range got.Scorecard.Waits {
				if cause != EndedByChildrenClosed && (wait.Count != 0 || math.Abs(wait.Hours) > 1e-9) {
					t.Errorf("waits[%s] = %+v; want none: the child waits before entering flight", cause, wait)
				}
			}
		})
	}
	t.Run("the hold and prerequisite rank read the same initial link", func(t *testing.T) {
		t.Parallel()
		w := fixture(t, "12:30", "")
		w.To = at(t, "11:15")
		r, err := prepare(w, Options{Admission: "main+cap=2", Merge: "recorded", Priority: "rank", Seed: 1})
		if err != nil {
			t.Fatalf("prepare: %v", err)
		}
		r.loop()
		kind, since := r.heldOf(r.issues["ACME-2"])
		if kind != WaitLink || !since.Equal(at(t, "10:30")) || since.After(r.now) {
			t.Errorf("child held by %q since %s at %s; want a link since the run's filing at 10:30",
				kind, clock(since), clock(r.now))
		}
		state := r.stateOf(r.issues["ACME-3"], "")
		if len(state.Blocking) != 1 {
			t.Fatalf("blocker reads %d waiters; want the child alone", len(state.Blocking))
		}
		waiter := state.Blocking[0]
		if waiter.Key != "ACME-2" || waiter.WaitKind != WaitLink || waiter.Priority != "P1" ||
			waiter.Rank != "b" || waiter.Root != "ACME-1" {
			t.Errorf("blocker's waiter = %+v; want ACME-2 held by its initial link at its creation-time priority, rank and parent",
				waiter)
		}
	})
	t.Run("a blocker's status keeps its own moment before recorded creation", func(t *testing.T) {
		t.Parallel()
		w := fixture(t, "12:30", "")
		blocker := waitFactIssue(t, "ACME-3", "10:45")
		blocker.Status = append(blocker.Status, window.StatusAt{At: at(t, "11:15"), Status: "backlog"},
			window.StatusAt{At: at(t, "11:45"), Status: "done"})
		w.Issues[blocker.Key] = blocker
		tl := runTimeline(t, w, Options{Admission: "main+cap=2", Merge: "recorded", Priority: "rank", Seed: 1})
		child := tl.Issues["ACME-2"]
		// Under main a link wait gives the running child's slot back (record.MainRule's
		// LinkWaitGivesBack) and stops no phase: the slot returns when the blocker closes at 11:45,
		// and the hour of implementing still ends at 12:00.
		if len(child.Slots) != 2 || !child.Slots[0].Equal(at(t, "11:00")) || !child.Slots[1].Equal(at(t, "11:45")) ||
			!child.Done.Equal(at(t, "12:00")) {
			t.Errorf("child slots %v, done %s; want slots taken at 11:00 and again at 11:45, done at 12:00",
				child.Slots, clock(child.Done))
		}
		if len(child.Waits) != 1 {
			t.Fatalf("child waits = %+v; want one wait from 11:15 to 11:45", child.Waits)
		}
		wait := child.Waits[0]
		if !wait.Start.Equal(at(t, "11:15")) || !wait.End.Equal(at(t, "11:45")) || wait.EndedBy != EndedByBlockerDone {
			t.Errorf("child wait = %+v; want 11:15-11:45 ended by blocker_done, not link_removed", wait)
		}
		requireWaitHours(t, Measure(tl), map[string]WaitHours{
			EndedByBlockerDone: {Count: 1, Hours: 0.5}, EndedByChildrenClosed: {Count: 1, Hours: 1.5},
		})
	})
}
