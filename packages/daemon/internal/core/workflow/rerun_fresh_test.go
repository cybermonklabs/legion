package workflow

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// The fixture of the Lean copy's Rows/Rerun.lean (design row 4 of INFRA-3570): issue LEG-7,
// generation 3, owned by LEG-7/architect, task a at place 1 of its line, the outliner's run of
// entry 1 there, n runs again counted and the limit h.
const cOutlinerRerun = "LEG-7/outliner"

func rerunOutliner() LineStep {
	return LineStep{Phase: StepPhase, Role: "outliner", Claim: cOutlinerRerun, Type: TypePlanning}
}

func rerunImplementer() LineStep {
	return LineStep{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true, Type: TypeImplementation}
}

func rerunPlan(line []LineStep, n, h int64) State {
	return State{Issue: issueKey, Tree: issueKey, Generation: 3, Owner: hfOwner, RerunFreshAfter: h,
		Tasks: []Task{{ID: "a", Line: line, At: 1, State: TaskRunning, Reruns: n}},
		Runs:  []Run{{Task: "a", Place: 1, Role: "outliner", Claim: cOutlinerRerun, Entry: 1, Given: true}}}
}

func rerunReport(key, verdict, summary string) Report {
	return Report{Key: key, Claim: cOutlinerRerun, Role: "outliner", Task: "a", Generation: 3, Serving: 3, Entry: 1,
		Commit: "h2", Verdict: verdict, Summary: summary}
}

func rerunFails() Event  { return NewReport(200, rerunReport("fail", VerdictFail, "retry")) }
func rerunPasses() Event { return NewReport(200, rerunReport("pass", VerdictPass, "done")) }

// startsFresh counts the starts of task id among effects that begin a new session, and those that
// do not.
func startsFresh(effects []Effect, id string) (fresh, stale int) {
	for _, o := range owesOf(effects, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren) {
		switch {
		case o.Task != id:
		case o.Fresh:
			fresh++
		default:
			stale++
		}
	}
	return fresh, stale
}

// noticesTold counts the notices of kind among effects, and those of kind addressed to to that name
// task a at place 1.
func noticesTold(effects []Effect, kind, to string) (all, mine int) {
	for _, e := range effects {
		if e.Kind != EffectNotice || e.Notice.Kind != kind {
			continue
		}
		all++
		if e.Notice.To == to && e.Notice.Task == "a" && e.Notice.Place == 1 {
			mine++
		}
	}
	return all, mine
}

const (
	rerunFreshAt2      = "step 1 (outliner) of task a of LEG-7 ran again 2 times in a row, so it starts a fresh agent."
	rerunControllerAt4 = "step 1 (outliner) of task a of LEG-7 ran again 4 times in a row and still fails."
)

// The sheet's cases 1 to 6 of design row 4, as the copy's Rows/Rerun.lean runs them on step
// (fresh_at_limit, controller_at_twice, never_at_zero, owner_worked, owner_worked_at_twice,
// implements_nothing, pass_resets).
func TestAStepThatRunsAgainAtTheLimitStartsAFreshAgent(t *testing.T) {
	t.Parallel()
	owned := func(l LineStep) LineStep { l.Owner = true; return l }
	for _, c := range []struct {
		name                        string
		start                       State
		event                       Event
		reruns                      int64
		fresh, stale                int
		rerunFresh, rerunController int
		why                         string
	}{
		{name: "at the limit the owner is told and the start is fresh", start: rerunPlan([]LineStep{rerunOutliner(), rerunImplementer()}, 1, 2),
			event: rerunFails(), reruns: 2, fresh: 1, rerunFresh: 1, why: rerunFreshAt2},
		{name: "below the limit nothing is told and the start is not fresh", start: rerunPlan([]LineStep{rerunOutliner(), rerunImplementer()}, 0, 2),
			event: rerunFails(), reruns: 1, stale: 1},
		{name: "at twice the limit the controller is told and the start is not fresh", start: rerunPlan([]LineStep{rerunOutliner(), rerunImplementer()}, 3, 2),
			event: rerunFails(), reruns: 4, stale: 1, rerunController: 1, why: rerunControllerAt4},
		{name: "the limit 0 never starts a fresh agent", start: rerunPlan([]LineStep{rerunOutliner(), rerunImplementer()}, 9, 0),
			event: rerunFails(), reruns: 10, stale: 1},
		{name: "an owner-worked step at the limit tells the controller the fresh-agent words", start: rerunPlan([]LineStep{owned(rerunOutliner()), rerunImplementer()}, 1, 2),
			event: rerunFails(), reruns: 2, fresh: 1, rerunController: 1, why: rerunFreshAt2},
		{name: "an owner-worked step at twice the limit tells no one", start: rerunPlan([]LineStep{owned(rerunOutliner()), rerunImplementer()}, 3, 2),
			event: rerunFails(), reruns: 4, stale: 1},
		{name: "a task that implements nothing counts its runs again too", start: rerunPlan([]LineStep{rerunOutliner()}, 1, 2),
			event: rerunFails(), reruns: 2, fresh: 1, rerunFresh: 1, why: rerunFreshAt2},
		{name: "a pass of the step sets the count to 0", start: rerunPlan([]LineStep{rerunOutliner()}, 4, 2), event: rerunPasses()},
		{name: "a pass that moves on owes a start that is not fresh", start: rerunPlan([]LineStep{rerunOutliner(), rerunImplementer()}, 4, 2),
			event: rerunPasses(), stale: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			next, effects := Step(c.start, c.event)
			if got := next.Tasks[0].Reruns; got != c.reruns {
				t.Fatalf("Reruns = %d, want %d; effects %v", got, c.reruns, kindsOf(effects))
			}
			fresh, stale := startsFresh(effects, "a")
			if fresh != c.fresh || stale != c.stale {
				t.Fatalf("starts of a: %d fresh, %d not; want %d and %d; effects %+v", fresh, stale, c.fresh, c.stale, effects)
			}
			all, mine := noticesTold(effects, NoticeRerunFresh, hfOwner)
			if all != c.rerunFresh || mine != c.rerunFresh {
				t.Fatalf("rerun-fresh notices: %d, %d to the owner of a at 1; want %d of each", all, mine, c.rerunFresh)
			}
			all, mine = noticesTold(effects, NoticeRerunController, "")
			if all != c.rerunController || mine != c.rerunController {
				t.Fatalf("rerun-controller notices: %d, %d to no one of a at 1; want %d of each", all, mine, c.rerunController)
			}
			if c.why == "" {
				return
			}
			for _, e := range effects {
				if e.Kind != EffectNotice || e.Notice.Kind != NoticeRerunFresh && e.Notice.Kind != NoticeRerunController {
					continue
				}
				if e.Notice.Why != c.why || e.Notice.Role != "outliner" {
					t.Fatalf("notice = %+v: want the role outliner and %q", e.Notice, c.why)
				}
			}
		})
	}
}

// The rerun notice is the effect added just before the end_step, after the owe with its open and the
// phase-finished notice (the copy's order of effects).
func TestTheRerunNoticeStandsJustBeforeTheEndOfTheRun(t *testing.T) {
	t.Parallel()
	_, effects := Step(rerunPlan([]LineStep{rerunOutliner(), rerunImplementer()}, 1, 2), rerunFails())
	want := []EffectKind{EffectOweTask, EffectOpen, EffectNotice, EffectNotice, EffectEndStep}
	if got := kindsOf(effects); !slices.Equal(got, want) {
		t.Fatalf("effects = %v, want %v", got, want)
	}
	if k := effects[2].Notice.Kind; k != NoticePhaseFinished {
		t.Fatalf("effects[2] = %+v, want the move's phase-finished notice", effects[2].Notice)
	}
	if k := effects[3].Notice.Kind; k != NoticeRerunFresh {
		t.Fatalf("effects[3] = %+v, want the rerun-fresh notice before the end_step", effects[3].Notice)
	}
	if o := effects[0].Owe; o.Entry != 2 || o.Place != 1 || !o.MovedBack || !o.Fresh {
		t.Fatalf("owe_task = %+v: want the outliner owed entry 2 at 1, moved back and fresh", o)
	}
}

// rerunBusy is the copy's busy: task a one run again below the limit 2, while task b holds the
// agent worker of a's step.
func rerunBusy() State {
	work := rerunOutliner()
	work.Agent = "worker"
	s := rerunPlan([]LineStep{work, rerunImplementer()}, 1, 2)
	s.Tasks = append(s.Tasks, Task{ID: "b", Line: []LineStep{work}, At: 1, State: TaskRunning})
	s.RunningAgentsKnown = true
	s.RunningAgents = []AgentOccupant{{Task: "b", Agent: "worker", ClaimAgent: cOutlinerRerun}}
	return s
}

// The fresh mark survives every form the start takes: the await_agent of a busy agent, the agent
// wait's stored start, and the owe_task the agent's freedom makes of it.
func TestAFreshStartSurvivesTheWaitForItsAgent(t *testing.T) {
	t.Parallel()
	waiting, effects := Step(rerunBusy(), rerunFails())
	if got := waiting.Tasks[0].Reruns; got != 2 {
		t.Fatalf("Reruns = %d, want 2", got)
	}
	awaits := effectsOf(effects, EffectAwaitAgent)
	if len(awaits) != 1 || !awaits[0].Owe.Fresh || awaits[0].Owe.Task != "a" {
		t.Fatalf("await_agent = %+v: want a's start alone, fresh", awaits)
	}
	if _, stale := startsFresh(effects, "a"); stale != 0 {
		t.Fatalf("effects = %+v: want no start of a that is not fresh", effects)
	}
	if len(waiting.AgentWaiters) != 1 || waiting.AgentWaiters[0].Task != "a" || !waiting.AgentWaiters[0].Start.Fresh ||
		waiting.AgentWaiters[0].Episode != awaits[0].ID {
		t.Fatalf("agent waiters = %+v: want a's wait of the await_agent's episode, its start fresh", waiting.AgentWaiters)
	}
	if _, mine := noticesTold(effects, NoticeRerunFresh, hfOwner); mine != 1 {
		t.Fatalf("effects = %+v: want one rerun-fresh notice to the owner", effects)
	}
	free := with(waiting, func(s *State) { s.RunningAgents = nil })
	next, effects := Step(free, NewAgentAvailable(201, 3))
	owed := owesOf(effects, EffectOweTask)
	if len(owed) != 1 || owed[0].Task != "a" || !owed[0].Fresh {
		t.Fatalf("owe_task = %+v: want a's start alone, fresh, once its agent is free", owed)
	}
	if next.Tasks[0].Reruns != 2 {
		t.Fatalf("Reruns = %d after agent_available, want 2 kept", next.Tasks[0].Reruns)
	}
}

// Another task's stored agent wait is untouched by this task's rerun: its start stays not fresh.
func TestAFreshStartLeavesAnotherTasksStoredWaitAlone(t *testing.T) {
	t.Parallel()
	work := rerunOutliner()
	work.Agent = "worker"
	bStart := Owe{Claim: cOutlinerRerun, Role: "outliner", Task: "b", Place: 1, Phase: StepPhase}
	start := with(rerunBusy(), func(s *State) {
		s.RunningAgents = nil
		s.Tasks[1].Wait = WaitAgent
		s.LastEffect = 5
		s.AgentWaiters = []AgentWaiter{{Generation: 3, Task: "b", Place: 1, Role: "outliner", Claim: cOutlinerRerun,
			Agent: "worker", ClaimAgent: cOutlinerRerun, Since: 100, Episode: 1, Start: bStart}}
	})
	next, effects := Step(start, rerunFails())
	if awaits := effectsOf(effects, EffectAwaitAgent); len(awaits) != 1 || !awaits[0].Owe.Fresh || awaits[0].Owe.Task != "a" {
		t.Fatalf("await_agent = %+v: want a's start alone, fresh", awaits)
	}
	for _, w := range next.AgentWaiters {
		if w.Task == "b" && w.Start.Fresh {
			t.Fatalf("b's stored wait = %+v: want its start not fresh", w)
		}
		if w.Task == "a" && !w.Start.Fresh {
			t.Fatalf("a's stored wait = %+v: want its start fresh", w)
		}
	}
	if len(next.AgentWaiters) != 2 {
		t.Fatalf("agent waiters = %+v: want b's kept beside a's", next.AgentWaiters)
	}
}

// A start held on the issue's open children keeps the mark: ChildrenWait carries it, so the start
// the runner makes when the children close is fresh.
func TestAFreshStartHeldOnOpenChildrenKeepsTheMark(t *testing.T) {
	t.Parallel()
	start := with(rerunPlan([]LineStep{rerunOutliner(), rerunImplementer()}, 1, 2), func(s *State) {
		s.OpenChildren = []OpenChild{{Key: "LEG-8", Status: "todo"}}
	})
	next, effects := Step(start, rerunFails())
	held := effectsOf(effects, EffectAwaitChildren)
	if len(held) != 1 || !held[0].Owe.Fresh || held[0].Owe.Task != "a" {
		t.Fatalf("await_children = %+v: want a's start alone, fresh", held)
	}
	if next.ChildrenWait.Owner != "a" || !next.ChildrenWait.Fresh {
		t.Fatalf("children wait = %+v: want a's, fresh", next.ChildrenWait)
	}
	if next.Tasks[0].Reruns != 2 {
		t.Fatalf("Reruns = %d, want 2", next.Tasks[0].Reruns)
	}
}

// A return to another place sets the count to 0, and so does the return of an input; the settle's
// rejoin keeps the count where the task stays at its place and sets 0 where it moves.
func TestTheCountOfRunsAgainResetsWhereTheTaskLeavesItsPlace(t *testing.T) {
	t.Parallel()
	t.Run("a return to another place", func(t *testing.T) {
		t.Parallel()
		line := []LineStep{rerunImplementer(), {Phase: Testing, Role: Tester, Claim: cTester, Type: TypeTesting}}
		start := State{Issue: issueKey, Tree: issueKey, Generation: 3, Owner: hfOwner, RerunFreshAfter: 2,
			Tasks: []Task{{ID: "a", Line: line, At: 2, State: TaskRunning, Reruns: 1}},
			Runs:  []Run{{Task: "a", Place: 2, Role: Tester, Claim: cTester, Entry: 1, Given: true}}}
		fail := Report{Key: "t-fail", Claim: cTester, Role: Tester, Task: "a", Generation: 3, Serving: 3, Entry: 1,
			Commit: "h2", Verdict: VerdictFail, Summary: "tests fail", Body: failBody, Write: WriteWritten,
			Record: "rec-test", Version: 1, Session: "s-tester"}
		next, effects := Step(start, NewReport(200, fail))
		if a := next.Tasks[0]; a.At != 1 || a.Reruns != 0 {
			t.Fatalf("a = %+v: want it back at 1 with its count 0", a)
		}
		if fresh, _ := startsFresh(effects, "a"); fresh != 0 {
			t.Fatalf("effects = %+v: want no fresh start", effects)
		}
	})
	t.Run("the return of an input", func(t *testing.T) {
		t.Parallel()
		start := with(integration(aThroughF()), func(s *State) { s.Tasks[0].Reruns = 1 })
		next, _ := Step(start, failedAt("f", "f1", HeadFailedCI))
		if a := next.Tasks[0]; a.At != 1 || a.Reruns != 0 {
			t.Fatalf("a = %+v: want it returned to 1 with its count 0", a)
		}
	})
}

// head_failed's implementing arm counts the run again of a task whose only implementation step is
// its own place, so the return at the limit starts a fresh agent and the owner is told; a return to
// another place sets the count to 0.
func TestAFailedHeadCountsItsRunAgain(t *testing.T) {
	t.Parallel()
	t.Run("a return to the task's own place at the limit", func(t *testing.T) {
		t.Parallel()
		start := with(withOpenRun(hfImplementing(1), 1, Implementer, cImplementer), func(s *State) {
			s.RerunFreshAfter, s.Tasks[0].Reruns = 2, 1
		})
		next, effects := Step(start, failedAt("a", "a1", HeadFailedCI))
		if a := next.Tasks[0]; a.At != 1 || a.Reruns != 2 {
			t.Fatalf("a = %+v: want it at 1 again with its count 2", a)
		}
		fresh, stale := startsFresh(effects, "a")
		if fresh != 1 || stale != 0 {
			t.Fatalf("starts of a: %d fresh, %d not; want 1 and 0; effects %+v", fresh, stale, effects)
		}
		want := "step 1 (implementer) of task a of LEG-7 ran again 2 times in a row, so it starts a fresh agent."
		told := effectsOf(effects, EffectNotice)
		if len(told) != 1 || told[0].Notice.Kind != NoticeRerunFresh || told[0].Notice.To != hfOwner || told[0].Notice.Why != want {
			t.Fatalf("notices = %+v: want one rerun-fresh to the owner, %q", told, want)
		}
		if last := effects[len(effects)-1]; last.Kind != EffectEndStep {
			t.Fatalf("effects = %v: want the rerun notice before the end_step", kindsOf(effects))
		}
	})
	t.Run("a return to another place", func(t *testing.T) {
		t.Parallel()
		start := with(withOpenRun(hfImplementing(2), 2, Tester, cTester), func(s *State) {
			s.RerunFreshAfter, s.Tasks[0].Reruns = 2, 1
		})
		next, effects := Step(start, failedAt("a", "a1", HeadFailedCI))
		if a := next.Tasks[0]; a.At != 1 || a.Reruns != 0 {
			t.Fatalf("a = %+v: want it at 1 with its count 0", a)
		}
		if fresh, _ := startsFresh(effects, "a"); fresh != 0 {
			t.Fatalf("effects = %+v: want no fresh start", effects)
		}
	})
	t.Run("a repeat at the head of the last return leaves the count", func(t *testing.T) {
		t.Parallel()
		start := with(withOpenRun(hfImplementing(1), 1, Implementer, cImplementer), func(s *State) {
			s.RerunFreshAfter, s.Tasks[0].Reruns = 2, 1
		})
		once, _ := Step(start, ciFailing(200, "a", "a1", "lint"))
		next, effects := Step(once, ciFailing(201, "a", "a1", "lint", "unit"))
		if a := next.Tasks[0]; a.Reruns != once.Tasks[0].Reruns {
			t.Fatalf("a = %+v: want its count %d kept", a, once.Tasks[0].Reruns)
		}
		if fresh, stale := startsFresh(effects, "a"); fresh != 0 || stale != 0 {
			t.Fatalf("effects = %+v: want no start at all", effects)
		}
		for _, e := range effects {
			if e.Kind == EffectNotice {
				t.Fatalf("effects = %+v: want no rerun notice", effects)
			}
		}
	})
}

// The settle's rejoin keeps the count where it leaves the task at its place and sets 0 where it
// moves the task to another (the copy's rejoin_rule).
func TestTheRejoinKeepsTheCountAtTheSamePlace(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		at     int64
		reruns int64
	}{
		{name: "the rejoin moves the task back to its first attesting place", at: 2, reruns: 0},
		{name: "the rejoin leaves the task at its place", at: 1, reruns: 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			line := []LineStep{hfTester(), {Phase: Reviewing, Role: Reviewer, Claim: cReviewer, Attests: true, Type: TypeReview}}
			start := State{Issue: issueKey, Tree: issueKey, Generation: 3, Owner: hfOwner, Attests: true,
				Tasks: []Task{{ID: "a", Line: []LineStep{hfImplementer()}, At: 1, State: TaskPassed, PassedHead: "a1"},
					{ID: "f", Line: line, At: c.at, State: TaskPassed, Needs: []string{"a"}, Reruns: 3,
						PullState: PullRequestOpen, PullHead: "f1", PassedHead: "f1", JoinAttempt: 1}}}
			next, _ := Step(start, NewSettle(300))
			f := next.Tasks[1]
			if f.At != 1 || f.Wait != WaitJoin {
				t.Fatalf("f = %+v: want it rejoined at its first attesting place, waiting for its join", f)
			}
			if f.Reruns != c.reruns {
				t.Fatalf("f's count of runs again = %d, want %d", f.Reruns, c.reruns)
			}
		})
	}
}

// An agent_available leaves every task's count of runs again as it was.
func TestAnAgentAvailableLeavesTheCountOfRunsAgain(t *testing.T) {
	t.Parallel()
	start := with(rerunBusy(), func(s *State) {
		s.RunningAgents = nil
		s.Tasks[0].Wait, s.Tasks[0].Reruns = WaitAgent, 4
		s.LastEffect = 5
		s.AgentWaiters = []AgentWaiter{{Generation: 3, Task: "a", Place: 1, Role: "outliner", Claim: cOutlinerRerun,
			Agent: "worker", ClaimAgent: cOutlinerRerun, Since: 100, Episode: core.EffectID(1),
			Start: Owe{Claim: cOutlinerRerun, Role: "outliner", Task: "a", Place: 1, Phase: StepPhase}}}
	})
	next, effects := Step(start, NewAgentAvailable(201, 3))
	if owed := owesOf(effects, EffectOweTask); len(owed) != 1 || owed[0].Fresh {
		t.Fatalf("owe_task = %+v: want a's start alone, not fresh", owed)
	}
	if next.Tasks[0].Reruns != 4 {
		t.Fatalf("Reruns = %d, want 4 kept", next.Tasks[0].Reruns)
	}
}
