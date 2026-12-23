package daemon_test

import (
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

const wfSharedAgent = "shared-tester"

// wfSharedTesterIssue is issue key with task a at its implementing step and task b at a testing
// step whose tester runs as the agent wfSharedAgent, the agent a's own testing step runs as.
func wfSharedTesterIssue(key string) workflow.State {
	tester := workflow.LineStep{Phase: workflow.Testing, Role: workflow.Tester, Claim: wfClaim(workflow.Tester),
		ClaimAgent: wfSharedAgent}
	issue := wfAt(1, []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer,
		Claim: wfClaim(workflow.Implementer), Implements: true}, tester})
	issue.Issue = key
	issue.Tasks = append(issue.Tasks, workflow.Task{ID: "b", At: 1, State: workflow.TaskRunning,
		Line: []workflow.LineStep{tester}})
	issue.Runs = append(issue.Runs, workflow.Run{Task: "b", Place: 1, Role: workflow.Tester,
		Claim: wfClaim(workflow.Tester), Entry: 1, Given: true})
	issue.Owed = append(issue.Owed, workflow.Owed{Effect: 1, Claim: wfClaim(workflow.Tester), Task: "b", Place: 1,
		Role: workflow.Tester, Entry: 1})
	issue.RunningAgentsKnown = true
	issue.RunningAgents = []workflow.AgentOccupant{{Task: "a", ClaimAgent: wfClaim(workflow.Implementer)},
		{Task: "b", ClaimAgent: wfSharedAgent}}
	return issue
}

// wfStartPointRun reaches a start obligation through the core: task a's implementer report moves a
// into a testing step of wfSharedAgent, which task b holds, so the start waits for it and opens the
// start. With free, b's tester passes before the start's work point. The last event is the start's
// work point.
func wfStartPointRun(free bool) (daemon.Limits, daemon.WorkflowState, []daemon.WorkflowEvent) {
	l := daemon.DefaultLimits()
	start := wfOpened(l, wfSharedTesterIssue(wfIssue))

	events := wfStartWaitEvents(wfIssue, free)
	ref := wfStartRef(wfIssue)
	events = append(events, daemon.WorkflowTableEvent(daemon.PointEvent(5_000+l.WorkStart, ref, daemon.PointWork)))
	return l, start, events
}

// wfStartWaitEvents are the events of issue key that hold task a's testing start on wfSharedAgent:
// a's implementer report, then, with free, b's tester pass that frees the agent.
func wfStartWaitEvents(key string, free bool) []daemon.WorkflowEvent {
	events := []daemon.WorkflowEvent{daemon.WorkflowCoreEvent(key, workflow.NewReport(5_000,
		wfReport(workflow.Implementer, "", `{"head":"h2"}`)))}
	if free {
		pass := wfReport(workflow.Tester, workflow.VerdictPass, `{"verdict":"pass"}`)
		pass.Task = "b"
		events = append(events, daemon.WorkflowCoreEvent(key, workflow.NewReport(6_000, pass)))
	}
	return events
}

// wfStartRef is the start obligation task a's wait opens in issue key: the await_agent effect is the
// issue's fourth, after the close of the implementer's wait.
func wfStartRef(key string) daemon.ID {
	return daemon.ID{Kind: "start", Subject: fmt.Sprintf("%s/a/2/%s/agent-wait", key, workflow.Tester), Episode: 4}
}

// wfCheckStartRun runs events through step and checks what the composed step does with the start:
// the report opens it with the start bound and keeps the waiter; at its work point the core acts
// before the owner check. A busy agent leaves the start open and its architect told; a free one
// closes it as started, owes the step from the wait and opens the step's obligation, and tells
// nobody.
func wfCheckStartRun(step wfStepFunc, l daemon.Limits, start daemon.WorkflowState, events []daemon.WorkflowEvent, free bool) error {
	ref := wfStartRef(wfIssue)
	s, before := start, start
	var effects [][]daemon.WorkflowEffect
	for _, e := range events {
		var out []daemon.WorkflowEffect
		before = s
		s, out = step(l, s, e)
		effects = append(effects, out)
		if len(effects) == 1 {
			awaited := slices.IndexFunc(out, func(f daemon.WorkflowEffect) bool {
				return f.Part == daemon.PartWorkflow && f.Workflow.Kind == workflow.EffectAwaitAgent && f.Workflow.ID == core.EffectID(ref.Episode)
			})
			opened, held := wfFind(s.Table, ref)
			if awaited < 0 || !held || opened.Owner != wfOwner || opened.Created != 5_000 || opened.WorkPoint != 5_000+l.WorkStart {
				return fmt.Errorf("the report did not open the start %+v through the core: entry %+v (held %v), effects %v",
					ref, opened, held, wfKinds(out))
			}
			waiters := s.Issues[0].AgentWaiters
			if len(waiters) != 1 || waiters[0].Episode != core.EffectID(ref.Episode) || waiters[0].Generation != 3 ||
				waiters[0].Since != 5_000 || waiters[0].ClaimAgent != wfSharedAgent {
				return fmt.Errorf("the report kept the waiters %+v, want one of episode %d, generation 3, since 5000", waiters, ref.Episode)
			}
		}
	}
	point := effects[len(effects)-1]
	notified := slices.ContainsFunc(point, func(f daemon.WorkflowEffect) bool {
		return f.Part == daemon.PartTable && f.Table.Kind == daemon.OwnerNotice && f.Table.Ref == ref && f.Table.To == wfOwner
	})
	entry, held := wfFind(s.Table, ref)
	if !free {
		if !held || !entry.WorkDue || !entry.OwnerTold || !notified || len(s.Issues[0].AgentWaiters) != 1 ||
			slices.ContainsFunc(point, func(f daemon.WorkflowEffect) bool { return f.Part == daemon.PartWorkflow }) {
			return fmt.Errorf("the busy start's point: entry %+v (held %v), told %v, waiters %+v, effects %v",
				entry, held, notified, s.Issues[0].AgentWaiters, wfKinds(point))
		}
		return nil
	}
	// The core's own answer at the point: the route gives its close and its open to the table and
	// passes the owe.
	_, answers := workflow.Step(before.Issues[0], workflow.NewWorkPoint(5_000+l.WorkStart, ref.Kind, ref.Subject, ref.Episode))
	if len(answers) != 3 || answers[0].Kind != workflow.EffectClose || answers[0].Close.Kind != ref.Kind ||
		answers[0].Close.Subject != ref.Subject || answers[0].Close.Episode != ref.Episode || answers[0].Close.Outcome != core.Started ||
		answers[1].Kind != workflow.EffectOweTask || !answers[1].Owe.FromAgentWait || answers[1].Owe.Task != "a" ||
		answers[1].Owe.Place != 2 || answers[2].Kind != workflow.EffectOpen || answers[2].Open.Kind != workflow.ObligationStep {
		return fmt.Errorf("the free start's point: the core answered %+v, want the start closed as started, the step owed from the wait and opened", answers)
	}
	passed := slices.IndexFunc(point, func(f daemon.WorkflowEffect) bool {
		return f.Part == daemon.PartWorkflow && reflect.DeepEqual(f.Workflow, answers[1])
	})
	stepID := daemon.ID{Kind: workflow.ObligationStep, Subject: answers[2].Open.Subject, Episode: answers[2].Open.Episode}
	if _, opened := wfFind(s.Table, stepID); held || !opened || notified || passed < 0 || len(s.Issues[0].AgentWaiters) != 0 {
		return fmt.Errorf("the free start's point: start held %v, step %+v opened %v, told %v, owe passed at %d, waiters %+v, effects %v",
			held, stepID, opened, notified, passed, s.Issues[0].AgentWaiters, wfKinds(point))
	}
	return nil
}

func TestWorkflowStartWorkPoint(t *testing.T) {
	for _, free := range []bool{false, true} {
		t.Run(fmt.Sprintf("free %v", free), func(t *testing.T) {
			l, start, events := wfStartPointRun(free)
			if err := wfCheckStartRun(daemon.StepWorkflow, l, start, events, free); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// wfStartOwnerFirst is the composed step with the owner check of a start's work point before the
// core's.
func wfStartOwnerFirst(l daemon.Limits, s daemon.WorkflowState, e daemon.WorkflowEvent) (daemon.WorkflowState, []daemon.WorkflowEffect) {
	if e.Part != daemon.PartTable || e.Table.Kind != daemon.TablePoint || e.Table.Point != daemon.PointWork || e.Table.Ref.Kind != "start" {
		return daemon.StepWorkflow(l, s, e)
	}
	table, points := daemon.StepTable(l, s.Table, e.Table)
	s.Table = table
	var effects []daemon.WorkflowEffect
	for _, point := range points {
		if point.Kind != daemon.AtWorkPoint {
			effects = append(effects, daemon.WorkflowEffect{Part: daemon.PartTable, Table: point})
			continue
		}
		s.Table, points = daemon.StepTable(l, s.Table, daemon.OwnerCheckEvent(e.Table.At, point.Ref))
		for _, f := range points {
			effects = append(effects, daemon.WorkflowEffect{Part: daemon.PartTable, Table: f})
		}
		var more []daemon.WorkflowEffect
		s, more = daemon.StepWorkflow(l, s, daemon.WorkflowCoreEvent(wfIssue,
			workflow.NewWorkPoint(e.Table.At, point.Ref.Kind, point.Ref.Subject, point.Ref.Episode)))
		effects = append(effects, more...)
	}
	return s, effects
}

// wfStartDropOwe is the composed step that answers a start's close without the owe of its step.
func wfStartDropOwe(l daemon.Limits, s daemon.WorkflowState, e daemon.WorkflowEvent) (daemon.WorkflowState, []daemon.WorkflowEffect) {
	next, effects := daemon.StepWorkflow(l, s, e)
	if e.Part != daemon.PartTable {
		return next, effects
	}
	return next, slices.DeleteFunc(slices.Clone(effects), func(f daemon.WorkflowEffect) bool {
		return f.Part == daemon.PartWorkflow && f.Workflow.Kind == workflow.EffectOweTask
	})
}

func TestWorkflowStartWorkPointFaultControls(t *testing.T) {
	l, start, events := wfStartPointRun(true)
	for _, tc := range []struct {
		name string
		step wfStepFunc
	}{
		{"owner before core", wfStartOwnerFirst},
		{"close without owe", wfStartDropOwe},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := wfCheckStartRun(tc.step, l, start, events, true); err == nil {
				t.Fatal("the check passed the planted fault")
			} else {
				t.Logf("the check failed as planted: %v", err)
			}
		})
	}
}
