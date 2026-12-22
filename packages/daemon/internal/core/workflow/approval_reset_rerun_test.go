package workflow

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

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

// When a new head makes the tester stale while the reviewer reruns, the tester becomes first.
// The reviewer's earlier report is spent as not current and cannot finish either rerun.
func TestAResetWhileARerunRunsOwesTheNewHeadOfTheReruns(t *testing.T) {
	t.Parallel()
	s, effects := rrReviewerAfterHeadMove(t, abAtMerge(abYes("h2")))
	owe := rrOwed(effects, Reviewer, 4)
	if owe == 0 {
		t.Fatalf("the tester's rerun pass owed no reviewer's start at place 4: %v", effectKinds(effects))
	}
	s, _ = rrStep(t, s, NewDelivered(260, owe))
	s, _ = rrStep(t, s, abReview(s, abPerson(23, DecisionApproved, "h3")))
	if !s.PullRequest.Approval.Yes {
		t.Fatal("the person's approval did not decide the standing review rerun")
	}
	s, effects = rrStep(t, abAnswered(s, "h3", "h4", false), abChange(abGitHub("h4"), "synchronize"))
	if a := s.Tasks[0]; !slices.Equal(a.Reruns, []int64{3, 4}) || rrOwed(effects, Tester, 3) == 0 {
		t.Fatalf("after the reset the reruns are %v and the tester's start at place 3 owed %v; want reruns [3 4] and that start owed: %v",
			a.Reruns, rrOwed(effects, Tester, 3) != 0, effectKinds(effects))
	}
	old := reviewerReport()
	old.Key, old.Entry, old.Commit, old.Body = "reviewer-rerun-old", 2, "h3", `{"head":"h3"}`
	next, effects := Step(s, NewReport(400, old))
	a := next.Tasks[0]
	if refusalOf(effects) != "" || !rrSpent(next, old.Key) || rrEndsAt(effects, 4) || endsFailed(effects) ||
		!slices.Equal(a.Reruns, []int64{3, 4}) || a.At != 6 || next.PullRequest.Approval.Yes {
		t.Fatalf("the reviewer's report of its earlier run: refused %q, key spent %v, ended %v, reruns %v, task at %d, approval %v; want taken as not current: unrefused, spent, nothing ended, reruns [3 4], at its merge, approval no",
			refusalOf(effects), rrSpent(next, old.Key), rrEndsAt(effects, 4) || endsFailed(effects), a.Reruns, a.At, next.PullRequest.Approval.Yes)
	}
}

// A second head move supersedes a delivered tester rerun even though the approval is already no.
// Its old report must be refused and remain unspent.
func TestANewCommitDuringARerunSupersedesTheRunOfTheOldCommit(t *testing.T) {
	t.Parallel()
	start := abAnswered(abAtMerge(abYes("h2")), "h2", "h3", false)
	s, effects := rrStep(t, start, abChange(abGitHub("h3"), "synchronize"))
	owe := rrOwed(effects, Tester, 3)
	if owe == 0 {
		t.Fatalf("the first new commit owed no tester's start at place 3: %v", effectKinds(effects))
	}
	s, _ = rrStep(t, s, NewDelivered(260, owe))
	assertReviewChangesNothing(t, s, abPerson(23, DecisionApproved, "h3"))
	s, effects = rrStep(t, s, abChange(abGitHub("h4"), "synchronize"))
	if a := s.Tasks[0]; !slices.Equal(a.Reruns, []int64{3, 4}) || rrOwed(effects, Tester, 3) == 0 {
		t.Fatalf("after the second new commit the reruns are %v and the tester's start at place 3 owed again %v; want reruns [3 4] and that start owed: %v",
			a.Reruns, rrOwed(effects, Tester, 3) != 0, effectKinds(effects))
	}
	old := testerPass()
	old.Key, old.Entry, old.Commit, old.Body = "tester-rerun-h3", 2, "h3", `{"head":"h3","verdict":"pass"}`
	next, effects := Step(s, NewReport(400, old))
	if refusalOf(effects) == "" || rrSpent(next, old.Key) || rrEndsAt(effects, 3) || endsFailed(effects) {
		t.Fatalf("the report of the run that reviewed h3: refused %q, key spent %v, ended %v; want refused, unspent, nothing ended",
			refusalOf(effects), rrSpent(next, old.Key), rrEndsAt(effects, 3) || endsFailed(effects))
	}
}

// In a standing review rerun a dismissal resets approval without changing the head.
// The delivered run already read this head and its report must still count.
func TestAResetWithNoNewCommitKeepsTheRunInFlight(t *testing.T) {
	t.Parallel()
	s, effects := rrReviewerAfterHeadMove(t, abAtMerge(abYes("h2")))
	owe := rrOwed(effects, Reviewer, 4)
	if owe == 0 {
		t.Fatalf("the tester's rerun pass owed no reviewer's start at place 4: %v", effectKinds(effects))
	}
	s, _ = rrStep(t, s, NewDelivered(260, owe))
	s, _ = rrStep(t, s, abReview(s, abPerson(23, DecisionApproved, "h3")))
	if !s.PullRequest.Approval.Yes {
		t.Fatalf("the person's approval during the reviewer's rerun left the approval no; this case needs a reset")
	}
	s, effects = rrStep(t, s, abReview(s, abPerson(23, ReviewDismissed, "h3")))
	mooted := slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectMoot })
	if a := s.Tasks[0]; !slices.Equal(a.Reruns, []int64{4}) || rrOwed(effects, Reviewer, 4) != 0 || mooted || s.PullRequest.Approval.Yes {
		t.Fatalf("after the dismissal the reruns are %v, a second reviewer's start owed %v, a start withdrawn %v, approval %v; want reruns [4], no second start, nothing withdrawn, approval no: %v",
			a.Reruns, rrOwed(effects, Reviewer, 4) != 0, mooted, s.PullRequest.Approval.Yes, effectKinds(effects))
	}
	run := reviewerReport()
	run.Key, run.Entry, run.Commit, run.Body = "reviewer-rerun", 2, "h3", `{"head":"h3"}`
	next, effects := Step(s, NewReport(400, run))
	if refusalOf(effects) != "" || !rrSpent(next, run.Key) {
		t.Fatalf("the reviewer's report of the run in flight: refused %q, taken %v; want it taken", refusalOf(effects), rrSpent(next, run.Key))
	}
}

// An owed start is not a delivered run. A dismissal during the review rerun
// replaces that start, leaving one start owed and ending no run.
func TestAResetWhileTheHeadIsOwedOwesItAgain(t *testing.T) {
	t.Parallel()
	s, effects := rrReviewerAfterHeadMove(t, abAtMerge(abYes("h2")))
	old := rrOwed(effects, Reviewer, 4)
	if old == 0 {
		t.Fatalf("the tester's rerun pass owed no reviewer's start at place 4: %v", effectKinds(effects))
	}
	s, _ = rrStep(t, s, abReview(s, abPerson(23, DecisionApproved, "h3")))
	if !s.PullRequest.Approval.Yes {
		t.Fatalf("the person's approval during the reviewer's rerun left the approval no; this control needs a reset")
	}
	s, effects = rrStep(t, s, abReview(s, abPerson(23, ReviewDismissed, "h3")))
	newStart := rrOwed(effects, Reviewer, 4)
	if a := s.Tasks[0]; !slices.Equal(a.Reruns, []int64{4}) || newStart == 0 || newStart == old ||
		len(rrOwedAt(s, Reviewer, 4)) != 1 || s.PullRequest.Approval.Yes || rrEndsAt(effects, 4) || endsFailed(effects) {
		t.Fatalf("after the dismissal: reruns %v, approval %+v, starts owed at place 4 %+v, effects %v; want reruns [4], approval no, one replacement start and nothing ended",
			a.Reruns, s.PullRequest.Approval, rrOwedAt(s, Reviewer, 4), effectKinds(effects))
	}
}

// A start held for a busy reviewer must also be replaced, not mistaken for work already delivered.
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
	s, effects := rrReviewerAfterHeadMove(t, start)
	if heldAt(s) != 1 {
		t.Fatalf("the tester's rerun pass did not hold the reviewer's start at place 4 for its busy agent: %v", effectKinds(effects))
	}
	s, _ = rrStep(t, s, abReview(s, abPerson(23, DecisionApproved, "h3")))
	if !s.PullRequest.Approval.Yes {
		t.Fatalf("the person's approval during the reviewer's held rerun left the approval no; this case needs a reset")
	}
	s, effects = rrStep(t, s, abReview(s, abPerson(23, ReviewDismissed, "h3")))
	if a := s.Tasks[0]; !slices.Equal(a.Reruns, []int64{4}) || heldAt(s)+len(rrOwedAt(s, Reviewer, 4)) != 1 || s.PullRequest.Approval.Yes {
		t.Fatalf("after the dismissal: reruns %v, approval %+v, %d reviewer starts held and %d owed at place 4; want reruns [4], approval no and one start: %v",
			a.Reruns, s.PullRequest.Approval, heldAt(s), len(rrOwedAt(s, Reviewer, 4)), effectKinds(effects))
	}
}

// rrHoldAndRelease holds task a (the engine's holdTask), steps the settle and the agent_available
// of the generation that the hold's fact settles with, releases it (the engine's releaseTask) with
// free applied, and steps the settle and the agent_available of the release's fact. It answers the
// state and every effect of the four events.
func rrHoldAndRelease(t *testing.T, s State, free func(*State)) (State, []Effect) {
	t.Helper()
	var all []Effect
	apply := func(e Event) {
		var effects []Effect
		s, effects = rrStep(t, s, e)
		all = append(all, effects...)
	}
	s = with(s, func(s *State) { s.Tasks[0].State = TaskHeld })
	apply(NewSettle(300))
	apply(NewAgentAvailable(310, s.Generation))
	s = with(s, func(s *State) {
		s.Tasks[0].State = TaskRunning
		free(s)
	})
	apply(NewSettle(320))
	apply(NewAgentAvailable(330, s.Generation))
	return s, all
}

// A hold of a task at its merge keeps its first rerun's start held for a busy agent, as it keeps a
// step's (final review of #11469 at 08819779, M4): task a at its merge owes the tester's step again
// after a new commit, and the tester's start waits for its agent, busy with task m. The hold's settle
// hands on the agents (agent_available with no work point), which withdrew that held start as
// superseded (rerunWaits read only a running task), and after the release nothing started the tester
// again: the release restarts the merge's role alone, and the settle read the tester's run before
// the merge as one that starts the rerun (rerunStarted), so the merger held for good. Now the held
// start outlives the hold, starts nothing while the task is held (agentWaitReady), and starts the
// tester at place 3 once the task runs again and its agent is free.
//
// The controls: a step's own held start (task a at its review step waiting for the reviewer's agent)
// through the same hold and release, which starts it; and a rerun whose start was delivered and
// whose run is open: the hold ends no run of a stale step that runs again at the merge (runOver),
// so the release owes no second start, and the run carries on.
func TestARerunsHeldStartOutlivesAHoldOfItsTaskAtItsMerge(t *testing.T) {
	t.Parallel()
	freeM := func(s *State) { s.Tasks[1].State = TaskDone }
	headMove := abChange(abGitHub("h3"), "synchronize")
	headMove.At = 200
	t.Run("the first rerun's start held for its busy agent", func(t *testing.T) {
		t.Parallel()
		start := abAnswered(with(abAtMerge(abYes("h2")), func(s *State) {
			s.Tasks = append(s.Tasks, Task{ID: "m", At: 1, State: TaskRunning, Line: []LineStep{{Phase: Testing, Role: Tester, Claim: cTester}}})
		}), "h2", "h3", false)
		s, effects := rrStep(t, start, headMove)
		if !slices.ContainsFunc(s.AgentWaiters, func(w AgentWaiter) bool { return w.Task == "a" && w.Place == 3 }) || !slices.Equal(s.Tasks[0].Reruns, []int64{3, 4}) {
			t.Fatalf("the head move did not hold the tester's start at place 3 for its busy agent (reruns %v): %v", s.Tasks[0].Reruns, effectKinds(effects))
		}
		s, effects = rrHoldAndRelease(t, s, freeM)
		if rrOwed(effects, Tester, 3) == 0 || !slices.Equal(s.Tasks[0].Reruns, []int64{3, 4}) {
			t.Fatalf("after the hold and the release the tester's start at place 3 owed %v, reruns %v; want it started with reruns [3 4]: %v",
				rrOwed(effects, Tester, 3) != 0, s.Tasks[0].Reruns, effectKinds(effects))
		}
	})
	t.Run("control: a step's own held start", func(t *testing.T) {
		t.Parallel()
		_, effects := rrHoldAndRelease(t, waitsForReviewer(busyReviewer("")), freeM)
		if rrOwed(effects, Reviewer, 4) == 0 {
			t.Fatalf("after the hold and the release the reviewer's held start at place 4 was not started: %v", effectKinds(effects))
		}
	})
	t.Run("control: a delivered rerun's open run", func(t *testing.T) {
		t.Parallel()
		s, effects := rrStep(t, abAnswered(abAtMerge(abYes("h2")), "h2", "h3", false), headMove)
		owe := rrOwed(effects, Tester, 3)
		if owe == 0 {
			t.Fatalf("the head move owed no tester's start at place 3: %v", effectKinds(effects))
		}
		s, _ = rrStep(t, s, NewDelivered(210, owe))
		s.OpenRuns = []OpenRun{{Generation: s.Generation, Task: "a", Place: 3, Role: Tester, Claim: cTester, Entry: 2}}
		s, effects = rrHoldAndRelease(t, s, func(*State) {})
		ended := slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectEndStep && f.Step.Place == 3 })
		if ended || rrOwed(effects, Tester, 3) != 0 || len(s.OpenRuns) != 1 {
			t.Fatalf("through the hold and the release the tester's run at place 3 ended %v, a second start owed %v, open runs %+v; want the run kept and no second start: %v",
				ended, rrOwed(effects, Tester, 3) != 0, s.OpenRuns, effectKinds(effects))
		}
	})
}

// A lingering tree starts no rerun (oweCarriedReruns, the final review of 812105851f9e): where its
// merge cannot land, the settle ends the run of task a's first rerun (runOver) and owes no new start
// of it, at that settle or the next one. Where the merge can land, the run is kept and nothing is
// owed either.
func TestALingeringTreeStartsNoRerunItsRunEndEnded(t *testing.T) {
	t.Parallel()
	headMove := abChange(abGitHub("h3"), "synchronize")
	headMove.At = 200
	s, effects := rrStep(t, abAnswered(abAtMerge(abYes("h2")), "h2", "h3", false), headMove)
	owe := rrOwed(effects, Tester, 3)
	if owe == 0 {
		t.Fatalf("the head move owed no tester's start at place 3: %v", effectKinds(effects))
	}
	s, _ = rrStep(t, s, NewDelivered(210, owe))
	s.OpenRuns = []OpenRun{{Generation: s.Generation, Task: "a", Place: 3, Role: Tester, Claim: cTester, Entry: 2}}
	for _, c := range []struct {
		name       string
		cannotLand bool
		open       int
	}{
		{name: "the merge cannot land: the run ends", cannotLand: true},
		{name: "control: the merge can land: the run is kept", open: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := with(s, func(s *State) { s.Lingers, s.MergeCannotLand = true, c.cannotLand })
			for _, at := range []core.Time{300, 310} {
				var effects []Effect
				s, effects = rrStep(t, s, NewSettle(at))
				ended := slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectEndStep && f.Step.Place == 3 })
				wantEnded := c.cannotLand && at == 300
				if ended != wantEnded || rrOwed(effects, Tester, 3) != 0 || len(s.OpenRuns) != c.open {
					t.Fatalf("the settle at %d ended the tester's run at place 3 %v (want %v), owed a new start %v, left open runs %+v; want no start owed: %v",
						at, ended, wantEnded, rrOwed(effects, Tester, 3) != 0, s.OpenRuns, effectKinds(effects))
				}
			}
		})
	}
}

// A reset before a task stands at its merge leaves its approval no with the reset's reason, and no
// round stands at the merge to set it yes again (final review of #11469 at 08819779, M1): the
// merger was told to hold at the first fact at the merge (tellMerger) and nothing could lift it. The
// stale steps now run again in place when the task enters its merge, or, for a task held at its
// merge, once it is released:
//   - (a) a new commit that is no merge of main while task a stands at its retro; the retro's
//     completion moves it into its merge;
//   - (c) a dismissal of another review (99) on the task's own pull request while the reviewer's
//     approval (review 21) of the head stands: the round still passes on that approval, so the
//     task moves on with its approval no;
//   - (b) a new commit while the task is held at its merge: the hold keeps its place, so the reset
//     binds the reruns, and the settle after the release starts the first.
//
// Each owes the tester's step at place 3 first, then the reviewer's (the core keeps no cause of an
// earlier reset, so a new commit's stale steps), and the merger holds told why. The control: a merge
// of main at the retro keeps the approval yes, so the entry owes nothing again and tells no hold.
func TestAResetBeforeTheMergeRunsItsStaleStepsAgainThere(t *testing.T) {
	t.Parallel()
	atRetroApproved := with(atRetro(), func(s *State) {
		s.PullRequest = abYes("h2")
		s.PullRequest.MergerTold = ""
	})
	retroAt := func(commit string) Event {
		r := retroReport(4, "fit")
		r.Commit = commit
		return NewReport(320, r)
	}
	push := func() Event {
		e := abChange(abGitHub("h3"), "synchronize")
		e.At = 250
		return e
	}
	stale := func(t *testing.T, s State, effects []Effect, why, head string) {
		t.Helper()
		a := s.Tasks[0]
		if a.At != 6 || !slices.Equal(a.Reruns, []int64{3, 4}) || a.RerunWhy != why || rrOwed(effects, Tester, 3) == 0 ||
			s.PullRequest.Approval.Yes || s.PullRequest.MergerTold != "hold@"+head {
			t.Fatalf("task a at %d owes reruns %v for %q (tester's start at place 3 owed %v), the approval yes %v, the merger's mark %q; want it at its merge 6 owing [3 4] for %q, the tester's start owed, the approval no and hold@%s: %v",
				a.At, a.Reruns, a.RerunWhy, rrOwed(effects, Tester, 3) != 0, s.PullRequest.Approval.Yes, s.PullRequest.MergerTold, why, head,
				effectKinds(effects))
		}
	}
	t.Run("(a) a new commit at the retro", func(t *testing.T) {
		t.Parallel()
		s, _ := rrStep(t, abAnswered(atRetroApproved, "h2", "h3", false), push())
		if s.PullRequest.Approval.Yes || s.PullRequest.ResetWhy != abWhyNewWork || len(s.Tasks[0].Reruns) != 0 {
			t.Fatalf("the new commit at the retro left the approval yes %v for %q, reruns %v; want no for %q and none bound before the merge",
				s.PullRequest.Approval.Yes, s.PullRequest.ResetWhy, s.Tasks[0].Reruns, abWhyNewWork)
		}
		s, effects := rrStep(t, s, retroAt("h3"))
		stale(t, s, effects, abWhyNewWork, "h3")
		if told := rpMerger(effects); !slices.Equal(told, []string{abReadsNo(abWhyNewWork)}) {
			t.Fatalf("the entry told the merger %q, want once to hold: %q", told, abReadsNo(abWhyNewWork))
		}
	})
	t.Run("(c) a dismissal of another review at the review step", func(t *testing.T) {
		t.Parallel()
		start := reviewing(ReviewDecision{State: DecisionApproved, Head: "h2", Review: 21}, abGitHub("h2"))
		start.PullRequest.Approval = Approval{Yes: true, Head: "h2"}
		s, effects := rrStep(t, start, abReview(start, abPerson(99, ReviewDismissed, "h2")))
		if s.Tasks[0].At != 5 || s.PullRequest.Approval.Yes || s.PullRequest.ResetWhy != abWhyDismissed {
			t.Fatalf("the dismissal left task a at %d, the approval yes %v for %q; want it moved on to its retro on the standing approval of review 21, the approval no for %q: %v",
				s.Tasks[0].At, s.PullRequest.Approval.Yes, s.PullRequest.ResetWhy, abWhyDismissed, effectKinds(effects))
		}
		s, effects = rrStep(t, s, retroAt("h2"))
		stale(t, s, effects, abWhyDismissed, "h2")
	})
	t.Run("(b) a new commit while the task is held at its merge", func(t *testing.T) {
		t.Parallel()
		start := abAnswered(with(abAtMerge(abYes("h2")), func(s *State) { s.Tasks[0].State = TaskHeld }), "h2", "h3", false)
		s, effects := rrStep(t, start, push())
		if a := s.Tasks[0]; !slices.Equal(a.Reruns, []int64{3, 4}) || a.RerunWhy != abWhyNewWork || rrOwed(effects, Tester, 3) != 0 || s.PullRequest.Approval.Yes {
			t.Fatalf("the new commit to the held task bound reruns %v for %q (tester's start owed %v), the approval yes %v; want [3 4] bound for %q, no start while held, the approval no: %v",
				a.Reruns, a.RerunWhy, rrOwed(effects, Tester, 3) != 0, s.PullRequest.Approval.Yes, abWhyNewWork, effectKinds(effects))
		}
		s = with(s, func(s *State) { s.Tasks[0].State = TaskRunning })
		s, effects = rrStep(t, s, NewSettle(300))
		if a := s.Tasks[0]; rrOwed(effects, Tester, 3) == 0 || !slices.Equal(a.Reruns, []int64{3, 4}) {
			t.Fatalf("the settle after the release owed the tester's start at place 3 %v with reruns %v; want it owed with [3 4]: %v",
				rrOwed(effects, Tester, 3) != 0, a.Reruns, effectKinds(effects))
		}
	})
	t.Run("control: a merge of main at the retro", func(t *testing.T) {
		t.Parallel()
		s, _ := rrStep(t, abAnswered(atRetroApproved, "h2", "h3", true), push())
		s, effects := rrStep(t, s, retroAt("h3"))
		if a := s.Tasks[0]; a.At != 6 || len(a.Reruns) != 0 || rrOwed(effects, Tester, 3) != 0 || !s.PullRequest.Approval.Yes || len(rpMerger(effects)) != 0 {
			t.Fatalf("task a at %d owes reruns %v (tester owed %v), the approval yes %v, the merger told %q; want it at its merge 6 owing nothing, the approval yes, no hold: %v",
				a.At, a.Reruns, rrOwed(effects, Tester, 3) != 0, s.PullRequest.Approval.Yes, rpMerger(effects), effectKinds(effects))
		}
	})
}

// A reset withdraws a held rerun start using the same rule as a task start: a wait with no
// episode emits no moot; a wait from an earlier generation ends with the run.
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
		s, effects := rrReviewerAfterHeadMove(t, start)
		held := slices.IndexFunc(s.AgentWaiters, func(w AgentWaiter) bool { return w.Task == "a" && w.Place == 4 && w.Role == Reviewer })
		if held < 0 {
			t.Fatalf("%s: the tester's rerun pass did not hold the reviewer's start at place 4 for its busy agent: %v", c.name, effectKinds(effects))
		}
		s, _ = rrStep(t, s, abReview(s, abPerson(23, DecisionApproved, "h3")))
		if !s.PullRequest.Approval.Yes {
			t.Fatalf("%s: the person's approval during the reviewer's held rerun left the approval no; this case needs a reset", c.name)
		}
		s.AgentWaiters = slices.Clone(s.AgentWaiters)
		c.change(&s.AgentWaiters[held], s)
		subject := agentWaitSubject(s.Issue, s.AgentWaiters[held])
		_, effects = rrStep(t, s, abReview(s, abPerson(23, ReviewDismissed, "h3")))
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

// rrReviewerAfterHeadMove starts stale steps through a real head move, which Dispatch answers holds
// a commit that is no merge of main. The tester passes first so the review rerun becomes the
// standing round.
func rrReviewerAfterHeadMove(t *testing.T, start State) (State, []Effect) {
	t.Helper()
	move := abChange(abGitHub("h3"), "synchronize")
	move.At = 200
	s, effects := rrStep(t, abAnswered(start, "h2", "h3", false), move)
	owe := rrOwed(effects, Tester, 3)
	if owe == 0 {
		t.Fatalf("the head move owed no tester's start at place 3: %v", effectKinds(effects))
	}
	s, _ = rrStep(t, s, NewDelivered(210, owe))
	pass := testerPass()
	pass.Key, pass.Entry, pass.Commit, pass.Body = "tester-rerun-h3", 2, "h3", `{"head":"h3","verdict":"pass"}`
	return rrStep(t, s, NewReport(220, pass))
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
	s, effects := rrStep(t, abAnswered(waiting, "h2", "h3", false), abChange(abGitHub("h3"), "synchronize"))
	if s.PullRequest.Approval.Yes {
		t.Fatalf("a new commit to a task waiting for its join left the approval yes; want it reset to no")
	}
	if a := s.Tasks[0]; len(a.Reruns) != 0 || rrOwed(effects, Tester, 3) != 0 {
		t.Fatalf("a new commit to a task waiting for its join at place 3 joined the reruns %v (start owed at 3: %v); want none: the rejoin runs its steps again, so these would run a second time at its merge: %v",
			a.Reruns, rrOwed(effects, Tester, 3) != 0, effectKinds(effects))
	}
	atMerge, effects := rrStep(t, abAnswered(abAtMerge(abYes("h2")), "h2", "h3", false), abChange(abGitHub("h3"), "synchronize"))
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
// nothing. The merge taken is the one the task's merge is bound to (Task.MergePull; finding 1 of the
// reviews of #11469 at be92baa2): bound to the merged pull request the pass takes it, and a merged
// replacement the merge is not bound to yet (ReplacedAtMerge) is taken by nothing until its reset.
func TestTheLastRerunsPassTakesAMergeAlreadyMade(t *testing.T) {
	t.Parallel()
	// tmAtMerge is task a idle at its merge (place 6) with the tester's step at place 3 stale and
	// its run in flight on entry 2, the approval reset by a new commit, the merger told to hold.
	tmAtMerge := func(change func(*State)) State {
		return with(abAtMerge(abYes("h2")), func(s *State) {
			s.PullRequest.Approval = Approval{}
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
		{name: "the merge bound to the pull request merged by hand", start: tmAtMerge(func(s *State) {
			byHand(s)
			s.Tasks[0].MergePull = 7
		}), takes: true},
		{name: "control: a merged replacement the merge is not bound to", start: tmAtMerge(func(s *State) {
			byHand(s)
			s.Tasks[0].MergePull = 6
		})},
		{name: "control: the pull request still open", start: tmAtMerge(func(s *State) { s.PullRequest.Approval = Approval{Yes: true, Head: "h2"} }), toldMerger: true},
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
