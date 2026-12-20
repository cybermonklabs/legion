package workflow

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// A reset of the approval while a step runs again in place at the merge (Main's rulings of
// 2026-12-20 06:16Z and 07:2xZ on the stall CHECK's S3OnMain found). The reset withdraws each owed
// or held start at a rerun place and owes the first of the joined reruns (joinReruns), whether or
// not that place moved; a run already in flight at that first place is its one start, so nothing new
// is owed there. A report of a run in flight at a later place is judged by the existing rules: taken
// as not current (rule 10, step.go), spent, moving no decision. Each case drives task a of the
// default steps' line (planner, implementer, tester 3, reviewer 4, retro, merge 6) at its merge
// through Step, event by event, from abAtMerge.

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

// A reset while the reruns' head runs, that head unchanged by the reset: the tester runs again in
// place after a new commit, its run in flight, a person approves meanwhile, and a second new commit
// resets again. The run in flight at the head is the head's one start, so the reset owes no second
// start there and withdraws nothing, and that run stays current: its report passes the step.
func TestAResetWhileTheRerunsHeadRunsKeepsThatRun(t *testing.T) {
	t.Parallel()
	start := abAtMerge(abYes("h2"))
	s, effects := rrStep(t, start, abChange(abGitHub("h3"), "synchronize", true))
	owe := rrOwed(effects, Tester, 3)
	if owe == 0 {
		t.Fatalf("the first reset owed no tester's start at place 3: %v", effectKinds(effects))
	}
	s, _ = rrStep(t, s, NewDelivered(260, owe))
	s, _ = rrStep(t, s, abReview(s, abPerson(23, DecisionApproved, "h3")))
	s, effects = rrStep(t, s, abChange(abGitHub("h4"), "synchronize", true))
	mooted := slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectMoot })
	if a := s.Tasks[0]; !slices.Equal(a.Reruns, []int64{3, 4}) || rrOwed(effects, Tester, 3) != 0 || mooted {
		t.Fatalf("after the second reset the reruns are %v, a second tester's start owed %v, a start withdrawn %v; want reruns [3 4], no second start, nothing withdrawn: %v",
			a.Reruns, rrOwed(effects, Tester, 3) != 0, mooted, effectKinds(effects))
	}
	run := testerPass()
	run.Key, run.Entry, run.Commit = "tester-rerun", 2, "h3"
	_, effects = Step(s, NewReport(400, run))
	if refusalOf(effects) != "" || !rrEndsAt(effects, 3) {
		t.Fatalf("the tester's report of the run in flight: refused %q, ended passed %v; want it current: taken, its run ended passed",
			refusalOf(effects), rrEndsAt(effects, 3))
	}
}

// The control: a reset while the reruns' head is owed and not yet delivered, that head unchanged by
// the reset (a dismissal after a person approved during the tester's rerun). The head is owed once,
// the reruns stay, and nothing ends. It passes before the fix and after it.
func TestAResetWithNoRerunInFlightOwesTheHeadOnce(t *testing.T) {
	t.Parallel()
	start := abAtMerge(abYes("h2"))
	s, effects := rrStep(t, start, abChange(abGitHub("h3"), "synchronize", true))
	if rrOwed(effects, Tester, 3) == 0 {
		t.Fatalf("the first reset owed no tester's start at place 3: %v", effectKinds(effects))
	}
	s, _ = rrStep(t, s, abReview(s, abPerson(23, DecisionApproved, "h3")))
	s, effects = rrStep(t, s, abReview(s, abPerson(24, "dismissed", "h3")))
	if a := s.Tasks[0]; !slices.Equal(a.Reruns, []int64{3, 4}) || len(rrOwedAt(s, Tester, 3)) != 1 || rrEndsAt(effects, 3) || rrEndsAt(effects, 4) {
		t.Fatalf("after the dismissal the reruns are %v, the tester's starts owed at place 3 are %+v, and the effects are %v; want reruns [3 4], one start owed, nothing ended",
			a.Reruns, rrOwedAt(s, Tester, 3), effectKinds(effects))
	}
}
