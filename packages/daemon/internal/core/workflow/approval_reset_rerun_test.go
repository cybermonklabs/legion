package workflow

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// A reset of the approval, or a new commit, while a step runs again in place at the merge (Main's
// rulings of 2026-12-20 06:16Z, 07:2xZ and 07:4xZ). The reset withdraws each owed or held start at
// a rerun place and owes the first of the joined reruns (joinReruns), whether or not that place
// moved. A run's report counts only for the commit that run reviewed: on a new commit, whatever
// brought it (an approval reset, or a new commit while the approval already reads no), a run in
// flight at the first rerun place reviewed the old commit, so a new start is owed there and its
// report is refused, unspent; with no new commit that run reviewed the commit that stands and is
// the place's one start. A report of a run in flight at a later place is taken as not current (rule
// 10, step.go), spent, moving no decision. Each case drives task a of the default steps' line
// (planner, implementer, tester 3, reviewer 4, retro, merge 6) at its merge through Step, event by
// event, from abAtMerge.

// rrStep applies e to s and fails the test where the step refused it.
func rrStep(t *testing.T, s State, e Event) (State, []Effect) {
	t.Helper()
	next, effects := Step(s, e)
	if refused := refusalOf(effects); refused != "" {
		t.Fatalf("event %s was refused: %s", e.Kind, refused)
	}
	return next, effects
}

// rrOwed is the id of the owe_task effect among effects of role at place, 0 where none.
func rrOwed(effects []Effect, role string, place int64) core.EffectID {
	for _, f := range effects {
		if f.Kind == EffectOweTask && f.Owe.Role == role && f.Owe.Place == place {
			return f.ID
		}
	}
	return 0
}

// rrOwedAt is each start s owes task a at place for role.
func rrOwedAt(s State, role string, place int64) []Owed {
	var owed []Owed
	for _, o := range s.Owed {
		if o.Task == "a" && o.Role == role && o.Place == place {
			owed = append(owed, o)
		}
	}
	return owed
}

// rrEndsAt says whether effects end the run at place passed.
func rrEndsAt(effects []Effect, place int64) bool {
	return slices.ContainsFunc(effects, func(f Effect) bool {
		return f.Kind == EffectEndStep && f.Step.Place == place && f.Step.Result == ResultPassed
	})
}

// rrSpent says whether s took or spent the report key.
func rrSpent(s State, key string) bool {
	return slices.ContainsFunc(s.Applied, func(a Applied) bool { return a.Key == key })
}

// The stall: the reviewer's step runs again in place (a dismissal), its run in flight, and a person
// approves the head meanwhile. A new commit that is no merge of main then resets the approval with
// the tester and the reviewer stale, so the tester's place comes first in the reruns. Before the
// fix the reset owed nothing, since the reruns were not empty, and the reviewer's report was not
// current at a place that is not the reruns' head: nothing could move the task. With the fix the
// tester's start at place 3 is owed; the reviewer's report of its earlier run is taken as not
// current, its key spent, and moves no decision (no run ends, the reruns and the approval stay).
func TestAResetWhileARerunRunsOwesTheNewHeadOfTheReruns(t *testing.T) {
	t.Parallel()
	s, effects := rrStep(t, abAtMerge(abYes("h2")), abReview(abAtMerge(abYes("h2")), abPerson(21, "dismissed", "h2")))
	owe := rrOwed(effects, Reviewer, 4)
	if owe == 0 {
		t.Fatalf("the dismissal owed no reviewer's start at place 4: %v", effectKinds(effects))
	}
	s, _ = rrStep(t, s, NewDelivered(260, owe))
	s, _ = rrStep(t, s, abReview(s, abPerson(23, DecisionApproved, "h2")))
	s, effects = rrStep(t, s, abChange(abGitHub("h3"), "synchronize", true))
	if a := s.Tasks[0]; !slices.Equal(a.Reruns, []int64{3, 4}) || rrOwed(effects, Tester, 3) == 0 {
		t.Fatalf("after the reset the reruns are %v and the tester's start at place 3 owed %v; want reruns [3 4] and that start owed: %v",
			a.Reruns, rrOwed(effects, Tester, 3) != 0, effectKinds(effects))
	}
	old := reviewerReport()
	old.Key, old.Entry = "reviewer-rerun-old", 2
	next, effects := Step(s, NewReport(400, old))
	a := next.Tasks[0]
	if refusalOf(effects) != "" || !rrSpent(next, old.Key) || rrEndsAt(effects, 4) || endsFailed(effects) ||
		!slices.Equal(a.Reruns, []int64{3, 4}) || a.At != 6 || next.PullRequest.Approval.Yes {
		t.Fatalf("the reviewer's report of its earlier run: refused %q, key spent %v, ended %v, reruns %v, task at %d, approval %v; want taken as not current: unrefused, spent, nothing ended, reruns [3 4], at its merge, approval no",
			refusalOf(effects), rrSpent(next, old.Key), rrEndsAt(effects, 4) || endsFailed(effects), a.Reruns, a.At, next.PullRequest.Approval.Yes)
	}
}

// A new commit during a rerun while the approval already reads no: the tester runs again in place
// after a first new commit (h3), its run in flight; a person's approval during the tester's rerun
// sets nothing (the approval stays no); a second new commit (h4) arrives. A run's report counts only
// for the commit that run reviewed (Main's ruling of 2026-12-20 07:4xZ): the tester's start at place
// 3 is owed again for h4, and the report of the run that reviewed h3 is refused, its key unspent,
// ending nothing. Before the change the second commit owed nothing (the approval read no, so no
// reset ran) and that report passed the step for h4.
func TestANewCommitDuringARerunSupersedesTheRunOfTheOldCommit(t *testing.T) {
	t.Parallel()
	start := abAtMerge(abYes("h2"))
	s, effects := rrStep(t, start, abChange(abGitHub("h3"), "synchronize", true))
	owe := rrOwed(effects, Tester, 3)
	if owe == 0 {
		t.Fatalf("the first new commit owed no tester's start at place 3: %v", effectKinds(effects))
	}
	s, _ = rrStep(t, s, NewDelivered(260, owe))
	s, _ = rrStep(t, s, abReview(s, abPerson(23, DecisionApproved, "h3")))
	if s.PullRequest.Approval.Yes {
		t.Fatalf("the person's approval during the tester's rerun set the approval to yes; this case is the path where it reads no")
	}
	s, effects = rrStep(t, s, abChange(abGitHub("h4"), "synchronize", true))
	if a := s.Tasks[0]; !slices.Equal(a.Reruns, []int64{3, 4}) || rrOwed(effects, Tester, 3) == 0 {
		t.Fatalf("after the second new commit the reruns are %v and the tester's start at place 3 owed again %v; want reruns [3 4] and that start owed: %v",
			a.Reruns, rrOwed(effects, Tester, 3) != 0, effectKinds(effects))
	}
	old := testerPass()
	old.Key, old.Entry, old.Commit = "tester-rerun-h3", 2, "h3"
	next, effects := Step(s, NewReport(400, old))
	if refusalOf(effects) == "" || rrSpent(next, old.Key) || rrEndsAt(effects, 3) || endsFailed(effects) {
		t.Fatalf("the report of the run that reviewed h3: refused %q, key spent %v, ended %v; want refused, unspent, nothing ended",
			refusalOf(effects), rrSpent(next, old.Key), rrEndsAt(effects, 3) || endsFailed(effects))
	}
}

// A reset with no new commit while the reruns' head runs: the reviewer runs again in place after a
// dismissal, its run in flight at h2; a person approves h2 during that rerun (yes); a second
// dismissal resets the approval. The run in flight reviewed the commit that stands, so it is the
// head's one start: the reset owes no second start and withdraws nothing, and that run's report is
// taken.
func TestAResetWithNoNewCommitKeepsTheRunInFlight(t *testing.T) {
	t.Parallel()
	start := abAtMerge(abYes("h2"))
	s, effects := rrStep(t, start, abReview(start, abPerson(21, "dismissed", "h2")))
	owe := rrOwed(effects, Reviewer, 4)
	if owe == 0 {
		t.Fatalf("the dismissal owed no reviewer's start at place 4: %v", effectKinds(effects))
	}
	s, _ = rrStep(t, s, NewDelivered(260, owe))
	s, _ = rrStep(t, s, abReview(s, abPerson(23, DecisionApproved, "h2")))
	if !s.PullRequest.Approval.Yes {
		t.Fatalf("the person's approval during the reviewer's rerun left the approval no; this case needs a reset")
	}
	s, effects = rrStep(t, s, abReview(s, abPerson(24, "dismissed", "h2")))
	mooted := slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectMoot })
	if a := s.Tasks[0]; !slices.Equal(a.Reruns, []int64{4}) || rrOwed(effects, Reviewer, 4) != 0 || mooted || s.PullRequest.Approval.Yes {
		t.Fatalf("after the second dismissal the reruns are %v, a second reviewer's start owed %v, a start withdrawn %v, approval %v; want reruns [4], no second start, nothing withdrawn, approval no: %v",
			a.Reruns, rrOwed(effects, Reviewer, 4) != 0, mooted, s.PullRequest.Approval.Yes, effectKinds(effects))
	}
	run := reviewerReport()
	run.Key, run.Entry = "reviewer-rerun", 2
	next, effects := Step(s, NewReport(400, run))
	if refusalOf(effects) != "" || !rrSpent(next, run.Key) {
		t.Fatalf("the reviewer's report of the run in flight: refused %q, taken %v; want it taken", refusalOf(effects), rrSpent(next, run.Key))
	}
}

// A reset with no new commit while the reruns' head is owed and not yet delivered (CHECK's trace
// from S3OnMain, 2026-12-20 07:46Z: rerunDelivered read after supersedeReruns mooted the owe took
// the owed start for a delivered one): a second dismissal after a person approved during the
// reviewer's rerun. The reset withdraws the owed start and owes the head again: one start owed at 4,
// the reruns stay, nothing ends. At 9dc5c44d nothing was owed at 4 and nothing ran there.
func TestAResetWhileTheHeadIsOwedOwesItAgain(t *testing.T) {
	t.Parallel()
	start := abAtMerge(abYes("h2"))
	s, effects := rrStep(t, start, abReview(start, abPerson(21, "dismissed", "h2")))
	if rrOwed(effects, Reviewer, 4) == 0 {
		t.Fatalf("the dismissal owed no reviewer's start at place 4: %v", effectKinds(effects))
	}
	s, _ = rrStep(t, s, abReview(s, abPerson(23, DecisionApproved, "h2")))
	if !s.PullRequest.Approval.Yes {
		t.Fatalf("the person's approval during the reviewer's rerun left the approval no; this control needs a reset")
	}
	s, effects = rrStep(t, s, abReview(s, abPerson(24, "dismissed", "h2")))
	if a := s.Tasks[0]; !slices.Equal(a.Reruns, []int64{4}) || len(rrOwedAt(s, Reviewer, 4)) != 1 || rrEndsAt(effects, 4) || endsFailed(effects) {
		t.Fatalf("after the second dismissal the reruns are %v, the reviewer's starts owed at place 4 are %+v, and the effects are %v; want reruns [4], one start owed, nothing ended",
			a.Reruns, rrOwedAt(s, Reviewer, 4), effectKinds(effects))
	}
}

// The same trace with the reruns' head held for its busy agent (its start an await_agent, no owe):
// the reviewer's claim is busy on task m when the dismissal runs the reviewer again in place, so its
// start is held; a person approves during that rerun; a second dismissal resets. The reset withdraws
// the held start and holds the head again: a start of the reviewer waits for its agent at place 4.
// At 9dc5c44d the held start was withdrawn and nothing waited or ran at 4.
func TestAResetWhileTheHeadIsHeldHoldsItAgain(t *testing.T) {
	t.Parallel()
	start := with(abAtMerge(abYes("h2")), func(s *State) {
		s.Tasks = append(s.Tasks, Task{ID: "m", At: 1, State: TaskRunning, Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: cReviewer}}})
	})
	heldAt := func(s State) int {
		n := 0
		for _, w := range s.AgentWaiters {
			if w.Task == "a" && w.Place == 4 && w.Role == Reviewer {
				n++
			}
		}
		return n
	}
	s, effects := rrStep(t, start, abReview(start, abPerson(21, "dismissed", "h2")))
	if heldAt(s) != 1 {
		t.Fatalf("the dismissal held no reviewer's start at place 4 for its busy agent: %v", effectKinds(effects))
	}
	s, _ = rrStep(t, s, abReview(s, abPerson(23, DecisionApproved, "h2")))
	if !s.PullRequest.Approval.Yes {
		t.Fatalf("the person's approval during the reviewer's held rerun left the approval no; this case needs a reset")
	}
	s, effects = rrStep(t, s, abReview(s, abPerson(24, "dismissed", "h2")))
	if a := s.Tasks[0]; !slices.Equal(a.Reruns, []int64{4}) || heldAt(s)+len(rrOwedAt(s, Reviewer, 4)) != 1 {
		t.Fatalf("after the second dismissal the reruns are %v, %d reviewer's starts held and %d owed at place 4; want reruns [4] and one start: %v",
			a.Reruns, heldAt(s), len(rrOwedAt(s, Reviewer, 4)), effectKinds(effects))
	}
}

// A reset withdraws a held start at a rerun place as mootAgentTask withdraws a task's held starts
// (CHECK's finding of 2026-12-20 09:01Z): a held start loaded with no episode (an earlier release's
// wait) is removed with no moot, since it names no open start, and one of an earlier generation is
// mooted as its run's end (core.RunEnd), not as superseded. Each case holds the reviewer's start at
// place 4 for its busy agent, as TestAResetWhileTheHeadIsHeldHoldsItAgain does, then changes that
// held start before the second dismissal resets the approval.
func TestAResetWithdrawsAHeldRerunStartAsTheTaskWithdrawsIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		change func(w *AgentWaiter, s State)
		want   []core.Withdrawal
	}{
		{"a held start loaded with no episode is removed with no moot", func(w *AgentWaiter, _ State) { w.Episode = 0 }, nil},
		{"a held start of an earlier generation is mooted as its run's end", func(w *AgentWaiter, s State) { w.Generation = s.Generation - 1 },
			[]core.Withdrawal{core.RunEnd}},
	} {
		start := with(abAtMerge(abYes("h2")), func(s *State) {
			s.Tasks = append(s.Tasks, Task{ID: "m", At: 1, State: TaskRunning, Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: cReviewer}}})
		})
		s, effects := rrStep(t, start, abReview(start, abPerson(21, "dismissed", "h2")))
		held := slices.IndexFunc(s.AgentWaiters, func(w AgentWaiter) bool { return w.Task == "a" && w.Place == 4 && w.Role == Reviewer })
		if held < 0 {
			t.Fatalf("%s: the dismissal held no reviewer's start at place 4 for its busy agent: %v", c.name, effectKinds(effects))
		}
		s, _ = rrStep(t, s, abReview(s, abPerson(23, DecisionApproved, "h2")))
		if !s.PullRequest.Approval.Yes {
			t.Fatalf("%s: the person's approval during the reviewer's held rerun left the approval no; this case needs a reset", c.name)
		}
		s.AgentWaiters = slices.Clone(s.AgentWaiters)
		c.change(&s.AgentWaiters[held], s)
		subject := agentWaitSubject(s.Issue, s.AgentWaiters[held])
		_, effects = rrStep(t, s, abReview(s, abPerson(24, "dismissed", "h2")))
		var got []core.Withdrawal
		for _, f := range effects {
			if f.Kind == EffectMoot && f.Moot.Kind == "start" && f.Moot.Subject == subject {
				got = append(got, f.Moot.By)
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: the reset withdrew the held start with moots %v; want %v (as mootAgentTask withdraws it)", c.name, got, c.want)
		}
	}
}

// A reset joins the merge's reruns only to a task standing at its merge (CHECK's S3OnMain finding
// of 2026-12-20 17:21Z, kernel-checked as joining_gains_reruns; its ruling: as resetOn's branch for
// an approval that already reads no requires). A task that left its merge to wait for its join (the
// rejoin of an attester, which clears its reruns and keeps the approval yes) and then takes a new
// commit on its own pull request has its approval reset to no, but no reruns joined: the rejoin
// already runs its steps again from its first attesting place, so reruns joined there would run the
// same steps a second time once it is back at its merge. The control: the same new commit to the
// task standing at its merge joins the reruns and owes the first.
func TestAResetJoinsNoRerunsToATaskWaitingForItsJoin(t *testing.T) {
	t.Parallel()
	waiting := with(abAtMerge(abYes("h2")), func(s *State) {
		s.Tasks[0].At, s.Tasks[0].Wait, s.Tasks[0].Reruns = 3, WaitJoin, nil
	})
	s, effects := rrStep(t, waiting, abChange(abGitHub("h3"), "synchronize", true))
	if s.PullRequest.Approval.Yes {
		t.Fatalf("a new commit to a task waiting for its join left the approval yes; want it reset to no")
	}
	if a := s.Tasks[0]; len(a.Reruns) != 0 || rrOwed(effects, Tester, 3) != 0 {
		t.Fatalf("a new commit to a task waiting for its join at place 3 joined the reruns %v (start owed at 3: %v); want none: the rejoin runs its steps again, so these would run a second time at its merge: %v",
			a.Reruns, rrOwed(effects, Tester, 3) != 0, effectKinds(effects))
	}
	atMerge, effects := rrStep(t, abAtMerge(abYes("h2")), abChange(abGitHub("h3"), "synchronize", true))
	if a := atMerge.Tasks[0]; len(a.Reruns) == 0 || rrOwed(effects, Tester, 3) == 0 || atMerge.PullRequest.Approval.Yes {
		t.Fatalf("the control: a new commit to the task at its merge joined the reruns %v, owed the tester at 3 %v and left the approval %v; want reruns joined, that start owed and the approval no",
			a.Reruns, rrOwed(effects, Tester, 3) != 0, atMerge.PullRequest.Approval.Yes)
	}
}

// The last rerun passes while the task's own pull request is already merged to main: the merge is
// taken then (CHECK's S3OnMain stall of 2026-12-20 22:09Z, Main's ruling). A task idle at its merge
// whose pull request a person merged by hand while its stale step ran again takes that merge where
// the move into the merge would have (takesMergeNow), since that move ran before the merge: the
// pass ends the run, drops the rerun and emits take_merge, with the task in verifying. Before the
// fix nothing moved it: the pass dropped the rerun, oweRerun owed nothing on empty reruns, and
// tellMerger tells nothing of a pull request no longer open.
//
// Its controls: with the pull request still open the same pass tells the merger it may merge and
// takes nothing, and with the reviewer's step still stale it owes that rerun's start and takes
// nothing.
func TestTheLastRerunsPassTakesAMergeAlreadyMade(t *testing.T) {
	t.Parallel()
	// tmAtMerge is task a idle at its merge (place 6) with the tester's step at place 3 stale and
	// its run in flight on entry 2, the approval reset by a new commit, the merger told to hold.
	tmAtMerge := func(change func(*State)) State {
		return with(abAtMerge(abYes("h2")), func(s *State) {
			s.PullRequest.Approval.Yes = false
			s.PullRequest.ResetWhy, s.PullRequest.MergerTold = abWhyNewWork, "hold@h2"
			s.Tasks[0].Reruns = []int64{3}
			s.Runs = append(s.Runs, run(3, Tester, cTester, 2))
			s.LastEffect = 3
			change(s)
		})
	}
	byHand := func(s *State) {
		s.PullRequest.State, s.PullRequest.Repo, s.PullRequest.Number = PullRequestMerged, "o/r", 7
		s.Tasks[0].PullState, s.Tasks[0].PullRepo, s.Tasks[0].PullNumber = PullRequestMerged, "o/r", 7
	}
	report := testerPass()
	report.Key, report.Entry = "tester-rerun", 2
	for _, c := range []struct {
		name       string
		start      State
		takes      bool
		toldMerger bool
		owes       int64
	}{
		{name: "the pull request merged by hand while the rerun ran", start: tmAtMerge(byHand), takes: true},
		{name: "control: the pull request still open", start: tmAtMerge(func(s *State) { s.PullRequest.Approval.Yes = true }), toldMerger: true},
		{name: "control: the reviewer's step still stale", start: tmAtMerge(func(s *State) {
			byHand(s)
			s.Tasks[0].Reruns = []int64{3, 4}
		}), owes: 4},
	} {
		got, effects := rrStep(t, c.start, NewReport(400, report))
		takes := slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectTakeMerge })
		told := slices.ContainsFunc(effects, func(f Effect) bool {
			return f.Kind == EffectRoleMessage && f.Message.Role == Merger && strings.HasPrefix(f.Message.Body, abMergeWords)
		})
		owed := c.owes != 0 && rrOwed(effects, Reviewer, c.owes) != 0
		want := TaskRunning
		if c.takes {
			want = TaskVerifying
		}
		a := got.Tasks[0]
		if takes != c.takes || told != c.toldMerger || owed != (c.owes != 0) || !rrEndsAt(effects, 3) || a.State != want {
			t.Errorf("%s: took the merge %v, told the merger it may merge %v, owed place %d %v, ended the rerun %v, task %s; want taken %v, told %v, owed %v, ended, task %s: %v",
				c.name, takes, told, c.owes, owed, rrEndsAt(effects, 3), a.State, c.takes, c.toldMerger, c.owes != 0, want,
				effectKinds(effects))
		}
	}
}
