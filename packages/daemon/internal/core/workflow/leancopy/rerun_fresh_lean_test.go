package leancopy_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/core/workflow/leancopy"
)

// The fixtures of the copy's Rows/Rerun.lean (design row 4 of INFRA-3570) and of
// Faults/HeadFailedTwice.lean (design row 1's repeated settlement).

func rerunOutlinerStep() workflow.LineStep {
	return workflow.LineStep{Phase: workflow.StepPhase, Role: "outliner", Claim: "LEG-7/outliner", Type: workflow.TypePlanning}
}

func rerunImplementerStep() workflow.LineStep {
	return workflow.LineStep{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "LEG-7/implementer",
		Implements: true, Type: workflow.TypeImplementation}
}

// rerunPlanState is the copy's planState: task a at place 1 of line, n runs again counted, the
// limit h, and the outliner's run of entry 1 there.
func rerunPlanState(line []workflow.LineStep, n, h int64) workflow.State {
	return workflow.State{Issue: "LEG-7", Tree: "LEG-7", Generation: 3, Owner: "LEG-7/architect", RerunFreshAfter: h,
		Tasks: []workflow.Task{{ID: "a", Line: line, At: 1, State: workflow.TaskRunning, Reruns: n}},
		Runs: []workflow.Run{{Task: "a", Place: 1, Role: "outliner", Claim: "LEG-7/outliner", Entry: 1,
			Given: true}}}
}

func rerunOutlinerReport(key, verdict, summary string) workflow.Event {
	return workflow.NewReport(200, workflow.Report{Key: key, Claim: "LEG-7/outliner", Role: "outliner", Task: "a",
		Generation: 3, Serving: 3, Entry: 1, Commit: "h2", Verdict: verdict, Summary: summary})
}

// rerunBusyState is the copy's busy: task b holds the agent worker of a's step.
func rerunBusyState() workflow.State {
	work := rerunOutlinerStep()
	work.Agent = "worker"
	s := rerunPlanState([]workflow.LineStep{work, rerunImplementerStep()}, 1, 2)
	s.Tasks = append(s.Tasks, workflow.Task{ID: "b", Line: []workflow.LineStep{work}, At: 1, State: workflow.TaskRunning})
	s.RunningAgentsKnown = true
	s.RunningAgents = []workflow.AgentOccupant{{Task: "b", Agent: "worker", ClaimAgent: "LEG-7/outliner"}}
	return s
}

// rerunIgnored is a core that counts no run again and marks no start fresh: the copy's
// Faults/RerunIgnored read on the Go side, which disagrees wherever row 4 writes.
func rerunIgnored(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
	next, effects := workflow.Step(s, e)
	for i := range next.Tasks {
		next.Tasks[i].Reruns = 0
	}
	for i := range next.AgentWaiters {
		next.AgentWaiters[i].Start.Fresh = false
	}
	next.ChildrenWait.Fresh = false
	for i := range effects {
		effects[i].Owe.Fresh = false
	}
	return next, effects
}

// rerunNeverResets is a core whose count of runs again never falls: the copy's
// Faults/RerunNeverResets read on the Go side, which disagrees wherever row 4 sets it to 0.
func rerunNeverResets(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
	next, effects := workflow.Step(s, e)
	for i := range next.Tasks {
		for _, was := range s.Tasks {
			if was.ID == next.Tasks[i].ID && next.Tasks[i].Reruns < was.Reruns {
				next.Tasks[i].Reruns = was.Reruns
			}
		}
	}
	return next, effects
}

// lastReturnForgotten is a core that keeps no task's last return: a second settlement at the same
// head returns the task again, the double return of Faults/HeadFailedTwice.
func lastReturnForgotten(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
	next, effects := workflow.Step(s, e)
	for i := range next.Tasks {
		next.Tasks[i].LastReturn = workflow.HeadReturn{}
	}
	return next, effects
}

func TestRerunFreshAgreesWithLean(t *testing.T) {
	t.Parallel()
	requireLean(t)
	owned := func(l workflow.LineStep) workflow.LineStep { l.Owner = true; return l }
	line := []workflow.LineStep{rerunOutlinerStep(), rerunImplementerStep()}
	ownerLine := []workflow.LineStep{owned(rerunOutlinerStep()), rerunImplementerStep()}
	fails := []workflow.Event{rerunOutlinerReport("fail", workflow.VerdictFail, "retry")}
	headFailedAtTheLimit := func() workflow.State {
		s := hfImplementing(1)
		s.RerunFreshAfter, s.Tasks[0].Reruns = 2, 1
		s.OpenRuns = []workflow.OpenRun{{Generation: 3, Task: "a", Place: 1, Role: workflow.Implementer,
			Claim: "LEG-7/implementer", Entry: 1}}
		return s
	}
	for _, c := range []struct {
		name    string
		start   workflow.State
		events  []workflow.Event
		control func(workflow.State, workflow.Event) (workflow.State, []workflow.Effect)
	}{
		{name: "at the limit", start: rerunPlanState(line, 1, 2), events: fails},
		{name: "below the limit", start: rerunPlanState(line, 0, 2), events: fails},
		{name: "at twice the limit", start: rerunPlanState(line, 3, 2), events: fails},
		{name: "the limit 0", start: rerunPlanState(line, 9, 0), events: fails},
		{name: "an owner-worked step at the limit", start: rerunPlanState(ownerLine, 1, 2), events: fails},
		{name: "an owner-worked step at twice the limit", start: rerunPlanState(ownerLine, 3, 2), events: fails},
		{name: "a task that implements nothing", start: rerunPlanState([]workflow.LineStep{rerunOutlinerStep()}, 1, 2), events: fails},
		{name: "a pass of the step", start: rerunPlanState([]workflow.LineStep{rerunOutlinerStep()}, 4, 2),
			events:  []workflow.Event{rerunOutlinerReport("pass", workflow.VerdictPass, "done")},
			control: rerunNeverResets},
		{name: "fresh through the wait for a busy agent", start: rerunBusyState(),
			events: append(append([]workflow.Event{}, fails...), workflow.NewAgentAvailable(201, 3))},
		{name: "a head_failed that runs the task's own place again at the limit", start: headFailedAtTheLimit(),
			events: hfAt("a", "a1", workflow.HeadFailedCI)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if d, err := compareWithLean(leancopy.Copy, goWorkflow, c.start, c.events, nil); err != nil || d != nil {
				t.Fatalf("Go and the copy disagree: %v %v", d, err)
			}
			// The planted control: a core that ignores the runs again, or one whose count never
			// falls, disagrees with the copy on this case, so the comparison sees row 4.
			fault := c.control
			if fault == nil {
				fault = rerunIgnored
			}
			d, err := compareWithLean(leancopy.Copy, goCore{fault, workflow.Recorded}, c.start, c.events, nil)
			if err != nil {
				t.Fatal(err)
			}
			if d == nil {
				t.Fatal("the planted control agrees with the copy")
			}
		})
	}
}

// rerunReleaseState is rerunBusyState with b working the agent under a claim of its own, its run of
// entry 1 under way: b's pass ends that run and frees the agent a's start waits for.
func rerunReleaseState() workflow.State {
	s := rerunBusyState()
	drafter := workflow.LineStep{Phase: workflow.StepPhase, Role: "drafter", Claim: "LEG-7/drafter", Agent: "worker",
		Type: workflow.TypePlanning}
	s.Tasks[1].Line = []workflow.LineStep{drafter}
	s.Runs = append(s.Runs, workflow.Run{Task: "b", Place: 1, Role: "drafter", Claim: "LEG-7/drafter", Entry: 1, Given: true})
	s.RunningAgents = []workflow.AgentOccupant{{Task: "b", Agent: "worker", ClaimAgent: "LEG-7/drafter"}}
	return s
}

// freshReleaseDropped is a core whose agent_available makes the start of a fresh agent wait not
// fresh: the start loses the mark where Go's agentAvailable marks it (oweFresh) and the copy's
// marks it (oweFreshFrom).
func freshReleaseDropped(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
	next, effects := workflow.Step(s, e)
	if e.Kind != workflow.EventAgentAvailable {
		return next, effects
	}
	effects = slices.Clone(effects)
	for i := range effects {
		if effects[i].Kind == workflow.EffectOweTask && effects[i].Owe.FromAgentWait {
			effects[i].Owe.Fresh = false
		}
	}
	return next, effects
}

// childrenWaitFreshDropped is a core whose wait on open children forgets that the start it holds is
// fresh, though its await_children says so.
func childrenWaitFreshDropped(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
	next, effects := workflow.Step(s, e)
	next.ChildrenWait.Fresh = false
	return next, effects
}

// A fresh start past the step that marks it (design row 4 of INFRA-3570): its wait for a busy agent,
// released once the other task's run ends, where agent_available makes the owe_task (Go's oweFresh,
// the copy's oweFreshFrom, the one place the two could mark the start differently); and its hold on
// the issue's open children. Each case checks that Go's answer takes the path it names, compares it
// with the copy, and plants a control on that path alone, which the comparison must catch there.
func TestAFreshStartPastItsWaitAgreesWithLean(t *testing.T) {
	t.Parallel()
	requireLean(t)
	fails := rerunOutlinerReport("fail", workflow.VerdictFail, "retry")
	bPasses := workflow.NewReport(201, workflow.Report{Key: "b-pass", Claim: "LEG-7/drafter", Role: "drafter", Task: "b",
		Generation: 3, Serving: 3, Entry: 1, Commit: "h2", Verdict: workflow.VerdictPass, Summary: "done"})
	children := rerunPlanState([]workflow.LineStep{rerunOutlinerStep(), rerunImplementerStep()}, 1, 2)
	children.OpenChildren = []workflow.OpenChild{{Key: "LEG-8", Status: "todo"}}
	freshAtTheLimit := func(t *testing.T, s workflow.State, effects []workflow.Effect, kind workflow.EffectKind) {
		t.Helper()
		a, _ := genTask(s.Tasks, "a")
		fresh, stale := genStarts(effects, "a")
		i := slices.IndexFunc(effects, func(f workflow.Effect) bool { return f.Kind == kind && f.Owe.Task == "a" })
		if a.Reruns != 2 || fresh != 1 || stale != 0 || i < 0 || !effects[i].Owe.Fresh ||
			genNoticesOf(effects, "a", workflow.NoticeRerunFresh, "LEG-7/architect") != 1 {
			t.Fatalf("a's fail: Reruns %d, starts %d fresh and %d not, effects %v: want Reruns 2, one fresh %s and the owner told",
				a.Reruns, fresh, stale, kinds(effects), kind)
		}
	}
	for _, c := range []struct {
		name    string
		start   workflow.State
		events  []workflow.Event
		check   func(t *testing.T, states []workflow.State, effects [][]workflow.Effect)
		control func(workflow.State, workflow.Event) (workflow.State, []workflow.Effect)
		event   int
		field   string
	}{
		{name: "a fresh agent wait released once the other task's run ends", start: rerunReleaseState(),
			events: []workflow.Event{fails, bPasses, workflow.NewAgentAvailable(202, 3)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				freshAtTheLimit(t, states[0], effects[0], workflow.EffectAwaitAgent)
				if w := states[0].AgentWaiters; len(w) != 1 || w[0].Task != "a" || !w[0].Start.Fresh {
					t.Fatalf("agent waiters after a's fail = %+v: want a's alone, its start fresh", w)
				}
				if b, _ := genTask(states[1].Tasks, "b"); b.State != workflow.TaskDone || len(states[1].RunningAgents) != 0 {
					t.Fatalf("b's pass: b %s, running agents %+v: want b done and the agent free", b.State, states[1].RunningAgents)
				}
				wantKinds(t, "agent_available", effects[2], workflow.EffectClose, workflow.EffectOweTask, workflow.EffectOpen)
				o := effects[2][1].Owe
				if !isStartedClose(effects[2][0]) || o.Task != "a" || !o.FromAgentWait || !o.Fresh || len(states[2].AgentWaiters) != 0 {
					t.Fatalf("agent_available: %+v, waiters %+v: want a's wait started, its owe_task from it and fresh",
						effects[2], states[2].AgentWaiters)
				}
			},
			control: freshReleaseDropped, event: 2, field: "effects[1].Owe.Fresh"},
		{name: "a fresh start held on open children", start: children, events: []workflow.Event{fails},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				freshAtTheLimit(t, states[0], effects[0], workflow.EffectAwaitChildren)
				if a, _ := genTask(states[0].Tasks, "a"); a.State != workflow.TaskAwaitingChildren ||
					states[0].ChildrenWait.Owner != "a" || !states[0].ChildrenWait.Fresh {
					t.Fatalf("a %s, children wait %+v: want a awaiting its children, the wait a's and fresh", a.State,
						states[0].ChildrenWait)
				}
			},
			control: childrenWaitFreshDropped, event: 0, field: "State.ChildrenWait.Fresh"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			states, effects := goAnswers(c.start, c.events)
			c.check(t, states, effects)
			if d, err := compareWithLean(leancopy.Copy, goWorkflow, c.start, c.events, nil); err != nil || d != nil {
				t.Fatalf("Go and the copy disagree: %v %v", d, err)
			}
			d, err := compareWithLean(leancopy.Copy, goCore{c.control, workflow.Recorded}, c.start, c.events, nil)
			if err != nil {
				t.Fatal(err)
			}
			if d == nil || d.event != c.event || d.field != c.field {
				t.Fatalf("the planted control: %v; want it to disagree at events[%d] on %s", d, c.event, c.field)
			}
		})
	}
}

// Two red settlements of one head: the second makes no second return, and where the start of the
// first is delivered it tells the claim of the step the newly failing checks (design row 1's
// repeated settlement, the copy's Faults/HeadFailedTwice).
func TestARepeatedSettlementAgreesWithLean(t *testing.T) {
	t.Parallel()
	requireLean(t)
	at := func(when core.Time, failing ...string) workflow.Event {
		return workflow.NewHeadFailed(when, workflow.HeadFailed{Task: "a", Head: "a1",
			Kind: workflow.HeadFailedCI, Failing: failing})
	}
	start := hfImplementing(2)
	start.OpenRuns = []workflow.OpenRun{{Generation: 3, Task: "a", Place: 2, Role: workflow.Tester,
		Claim: "LEG-7/tester", Entry: 1}}
	delivered, _ := workflow.Step(start, at(200, "lint"))
	delivered.Owed = nil
	for _, c := range []struct {
		name   string
		start  workflow.State
		events []workflow.Event
	}{
		{name: "the same checks again, the start still owed", start: start,
			events: []workflow.Event{at(200, "lint"), at(201, "lint")}},
		{name: "a newly failing check, the start still owed", start: start,
			events: []workflow.Event{at(200, "lint"), at(201, "lint", "unit")}},
		{name: "a newly failing check once the start is delivered", start: delivered,
			events: []workflow.Event{at(201, "lint", "unit")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if d, err := compareWithLean(leancopy.Copy, goWorkflow, c.start, c.events, nil); err != nil || d != nil {
				t.Fatalf("Go and the copy disagree: %v %v", d, err)
			}
			// The planted control: a core that keeps no last return makes a second return, which
			// the copy refuses.
			d, err := compareWithLean(leancopy.Copy, goCore{lastReturnForgotten, workflow.Recorded}, c.start, c.events, nil)
			if err != nil {
				t.Fatal(err)
			}
			if d == nil {
				t.Fatal("a core that forgets the last return agrees with the copy")
			}
		})
	}
}
