package workflow

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func rrStep(t *testing.T, s State, e Event) (State, []Effect) {
	t.Helper()
	next, effects := Step(s, e)
	if refused := refusalOf(effects); refused != "" {
		t.Fatalf("event %s was refused: %s", e.Kind, refused)
	}
	return next, effects
}

func rrOwed(effects []Effect, role string, place int64) core.EffectID {
	for _, f := range effects {
		if f.Kind == EffectOweTask && f.Owe.Role == role && f.Owe.Place == place {
			return f.ID
		}
	}
	return 0
}

func rrOwedAt(s State, role string, place int64) []Owed {
	var owed []Owed
	for _, o := range s.Owed {
		if o.Task == "a" && o.Role == role && o.Place == place {
			owed = append(owed, o)
		}
	}
	return owed
}

func rrEndsAt(effects []Effect, place int64) bool {
	return slices.ContainsFunc(effects, func(f Effect) bool {
		return f.Kind == EffectEndStep && f.Step.Place == place && f.Step.Result == ResultPassed
	})
}

func rrSpent(s State, key string) bool {
	return slices.ContainsFunc(s.Applied, func(a Applied) bool { return a.Key == key })
}

func TestANewCommitWhileTheReviewerRerunsOwesTheTesterFirst(t *testing.T) {
	t.Parallel()
	s, effects := rrReviewerAfterHeadMove(t, abAtMerge(abYes("h2")))
	owe := rrOwed(effects, Reviewer, 4)
	if owe == 0 {
		t.Fatalf("the tester's rerun pass owed no reviewer's start at place 4: %v", effectKinds(effects))
	}
	s, _ = rrStep(t, s, NewDelivered(260, owe))
	assertReviewChangesNothing(t, s, abPerson(23, DecisionApproved, "h3"))
	s, effects = rrStep(t, s, abChange(abGitHub("h4"), "synchronize", true))
	if a := s.Tasks[0]; !slices.Equal(a.Reruns, []int64{3, 4}) || rrOwed(effects, Tester, 3) == 0 {
		t.Fatalf("after the reset the reruns are %v and the tester's start at place 3 owed %v; want reruns [3 4] and that start owed: %v",
			a.Reruns, rrOwed(effects, Tester, 3) != 0, effectKinds(effects))
	}
	old := reviewerCompletion(VerdictPass)
	old.Key, old.Entry, old.Commit, old.Body = "reviewer-rerun-old", 2, "h3", `{"head":"h3"}`
	next, effects := Step(s, NewReport(400, old))
	a := next.Tasks[0]
	if refusalOf(effects) != "" || !rrSpent(next, old.Key) || rrEndsAt(effects, 4) || endsFailed(effects) ||
		!slices.Equal(a.Reruns, []int64{3, 4}) || a.At != 6 || next.PullRequest.Approval != (Approval{}) {
		t.Fatalf("the earlier review report: refused %q, spent %v, effects %v, reruns %v, task at %d, approval %+v; want it recorded without deciding",
			refusalOf(effects), rrSpent(next, old.Key), effectKinds(effects), a.Reruns, a.At, next.PullRequest.Approval)
	}
}

func TestANewCommitDuringARerunSupersedesTheRunOfTheOldCommit(t *testing.T) {
	t.Parallel()
	start := abAtMerge(abYes("h2"))
	s, effects := rrStep(t, start, abChange(abGitHub("h3"), "synchronize", true))
	owe := rrOwed(effects, Tester, 3)
	if owe == 0 || s.PullRequest.Approval != (Approval{}) {
		t.Fatalf("the first new commit: approval %+v, effects %v; want approval reset and tester at place 3 owed", s.PullRequest.Approval, effectKinds(effects))
	}
	s, _ = rrStep(t, s, NewDelivered(260, owe))
	assertReviewChangesNothing(t, s, abPerson(23, DecisionApproved, "h3"))
	s, effects = rrStep(t, s, abChange(abGitHub("h4"), "synchronize", true))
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

func TestAMergeOfMainKeepsTheDeliveredReviewRerun(t *testing.T) {
	t.Parallel()
	s, effects := rrReviewerAfterHeadMove(t, abAtMerge(abYes("h2")))
	owe := rrOwed(effects, Reviewer, 4)
	if owe == 0 {
		t.Fatalf("the tester's rerun pass owed no reviewer's start at place 4: %v", effectKinds(effects))
	}
	s, _ = rrStep(t, s, NewDelivered(260, owe))
	assertReviewChangesNothing(t, s, abPerson(23, ReviewDismissed, "h3"))
	s, effects = rrStep(t, s, abChange(abGitHub("h4"), "synchronize", false))
	entry, ok := entryRun(s.Runs, "a", 4, Reviewer)
	if !ok || entry.Entry != 2 || !slices.Equal(s.Tasks[0].Reruns, []int64{4}) || rrOwed(effects, Reviewer, 4) != 0 ||
		slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectMoot }) {
		t.Fatalf("base merge replaced the delivered review rerun: entry=%+v, reruns=%v, effects=%v", entry, s.Tasks[0].Reruns, effectKinds(effects))
	}
	report := reviewerCompletion(VerdictPass)
	report.Key, report.Entry, report.Commit, report.Body = "reviewer-rerun", 2, "h4", `{"head":"h4"}`
	next, effects := rrStep(t, s, NewReport(400, report))
	if !rrSpent(next, report.Key) || !rrEndsAt(effects, 4) || len(next.Tasks[0].Reruns) != 0 || next.PullRequest.Approval != (Approval{Yes: true, Head: "h4"}) {
		t.Fatalf("the preserved rerun did not complete at h4: approval=%+v, reruns=%v, effects=%v", next.PullRequest.Approval, next.Tasks[0].Reruns, effectKinds(effects))
	}
}

func TestAGitHubDismissalDoesNotReplaceAnUndeliveredReviewRerun(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} {
		name := "start owed"
		if held {
			name = "start held for a busy reviewer"
		}
		t.Run(name, func(t *testing.T) {
			start := abAtMerge(abYes("h2"))
			if held {
				start.Tasks = append(start.Tasks, Task{ID: "m", At: 1, State: TaskRunning,
					Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: cReviewer}}})
			}
			s, effects := rrReviewerAfterHeadMove(t, start)
			if held {
				if len(s.AgentWaiters) != 1 || s.AgentWaiters[0].Task != "a" || s.AgentWaiters[0].Place != 4 || s.AgentWaiters[0].Role != Reviewer {
					t.Fatalf("the busy reviewer did not get a held start at place 4: %+v", s.AgentWaiters)
				}
			} else if rrOwed(effects, Reviewer, 4) == 0 || len(rrOwedAt(s, Reviewer, 4)) != 1 {
				t.Fatalf("the tester's rerun did not owe the reviewer one start at place 4: %v", effectKinds(effects))
			}
			assertReviewChangesNothing(t, s, abPerson(23, DecisionApproved, "h3"))
			assertReviewChangesNothing(t, s, abPerson(23, ReviewDismissed, "h3"))
		})
	}
}

func TestANewCommitReplacesTheOwedTestingRerun(t *testing.T) {
	t.Parallel()
	s, effects := rrStep(t, abAtMerge(abYes("h2")), abChange(abGitHub("h3"), "synchronize", true))
	old := rrOwed(effects, Tester, 3)
	if old == 0 {
		t.Fatalf("the first ordinary push owed no tester at place 3: %v", effectKinds(effects))
	}
	s, effects = rrStep(t, s, abChange(abGitHub("h4"), "synchronize", true))
	owes := rrOwedAt(s, Tester, 3)
	withdrawn := slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectMoot && e.Moot.Episode == int64(old) })
	if !withdrawn || !slices.Equal(s.Tasks[0].Reruns, []int64{3, 4}) || len(owes) != 1 || owes[0].Effect == old ||
		rrOwed(effects, Tester, 3) == 0 || rrEndsAt(effects, 3) || endsFailed(effects) {
		t.Fatalf("after the second ordinary push: reruns=%v, tester starts=%+v, effects=%v; want the old start withdrawn and one new start owed",
			s.Tasks[0].Reruns, owes, effectKinds(effects))
	}
}

func rrBusyTesterAtMerge() State {
	return with(abAtMerge(abYes("h2")), func(s *State) {
		s.Tasks = append(s.Tasks, Task{ID: "m", At: 1, State: TaskRunning, Line: []LineStep{{Phase: Testing, Role: Tester, Claim: cTester}}})
	})
}

func TestANewCommitReplacesTheHeldTestingRerun(t *testing.T) {
	t.Parallel()
	s, effects := rrStep(t, rrBusyTesterAtMerge(), abChange(abGitHub("h3"), "synchronize", true))
	if len(s.AgentWaiters) != 1 || s.AgentWaiters[0].Task != "a" || s.AgentWaiters[0].Place != 3 {
		t.Fatalf("the first ordinary push did not hold the tester's busy claim: waits=%+v, effects=%v", s.AgentWaiters, effectKinds(effects))
	}
	old := s.AgentWaiters[0].Episode
	s, effects = rrStep(t, s, abChange(abGitHub("h4"), "synchronize", true))
	if !slices.Equal(s.Tasks[0].Reruns, []int64{3, 4}) || len(s.AgentWaiters) != 1 || s.AgentWaiters[0].Task != "a" ||
		s.AgentWaiters[0].Place != 3 || s.AgentWaiters[0].Episode == old || len(rrOwedAt(s, Tester, 3)) != 0 {
		t.Fatalf("after the second ordinary push: reruns=%v, waits=%+v, effects=%v; want exactly one new held tester start",
			s.Tasks[0].Reruns, s.AgentWaiters, effectKinds(effects))
	}
}

// Starts loaded without an episode have nothing to withdraw; an older episode belongs to that run's end.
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
		s, effects := rrStep(t, rrBusyTesterAtMerge(), abChange(abGitHub("h3"), "synchronize", true))
		held := slices.IndexFunc(s.AgentWaiters, func(w AgentWaiter) bool { return w.Task == "a" && w.Place == 3 && w.Role == Tester })
		if held < 0 {
			t.Fatalf("%s: the first ordinary push did not hold the tester's busy claim: %v", c.name, effectKinds(effects))
		}
		s.AgentWaiters = slices.Clone(s.AgentWaiters)
		c.change(&s.AgentWaiters[held], s)
		subject := agentWaitSubject(s.Issue, s.AgentWaiters[held])
		_, effects = rrStep(t, s, abChange(abGitHub("h4"), "synchronize", true))
		var got []core.Withdrawal
		for _, f := range effects {
			if f.Kind == EffectMoot && f.Moot.Kind == "start" && f.Moot.Subject == subject {
				got = append(got, f.Moot.By)
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: the reset withdrew the held start with moots %v; want %v", c.name, got, c.want)
		}
	}
}

func rrReviewerAfterHeadMove(t *testing.T, start State) (State, []Effect) {
	t.Helper()
	move := abChange(abGitHub("h3"), "synchronize", true)
	move.At = 200
	s, effects := rrStep(t, start, move)
	owe := rrOwed(effects, Tester, 3)
	if owe == 0 {
		t.Fatalf("the head move owed no tester's start at place 3: %v", effectKinds(effects))
	}
	s, _ = rrStep(t, s, NewDelivered(210, owe))
	pass := testerPass()
	pass.Key, pass.Entry, pass.Commit, pass.Body = "tester-rerun-h3", 2, "h3", `{"head":"h3","verdict":"pass"}`
	return rrStep(t, s, NewReport(220, pass))
}

// A task waiting to rejoin repeats the attesting steps without also saving reruns at its merge.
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
		t.Fatalf("a new commit to a task waiting for its join at place 3 joined the reruns %v (start owed at 3: %v); want none: %v",
			a.Reruns, rrOwed(effects, Tester, 3) != 0, effectKinds(effects))
	}
	atMerge, effects := rrStep(t, abAtMerge(abYes("h2")), abChange(abGitHub("h3"), "synchronize", true))
	if a := atMerge.Tasks[0]; len(a.Reruns) == 0 || rrOwed(effects, Tester, 3) == 0 || atMerge.PullRequest.Approval.Yes {
		t.Fatalf("the control: a new commit to the task at its merge joined the reruns %v, owed the tester at 3 %v and left the approval %v; want reruns joined, that start owed and the approval no",
			a.Reruns, rrOwed(effects, Tester, 3) != 0, atMerge.PullRequest.Approval.Yes)
	}
}

// A merge made while a stale step reruns must still be taken when the last rerun clears the gate.
func TestTheLastRerunsPassTakesAMergeAlreadyMade(t *testing.T) {
	t.Parallel()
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
