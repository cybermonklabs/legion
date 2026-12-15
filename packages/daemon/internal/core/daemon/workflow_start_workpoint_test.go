package daemon_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

func wfStartPointRun(busy bool) (daemon.Limits, daemon.WorkflowState, []daemon.WorkflowEvent) {
	l := daemon.DefaultLimits()
	claim := wfClaim(workflow.Reviewer)
	step := workflow.LineStep{Phase: workflow.Reviewing, Role: workflow.Reviewer, Claim: claim}
	start := workflow.Owe{Claim: claim, Role: workflow.Reviewer, Task: "a", Place: 1, Phase: workflow.Reviewing}
	issue := workflow.State{Issue: wfIssue, Generation: 3, Owner: wfOwner, LastEffect: 2,
		Tasks: []workflow.Task{{ID: "a", At: 1, State: workflow.TaskRunning, Wait: workflow.WaitAgent, Line: []workflow.LineStep{step}}},
		AgentWaiters: []workflow.AgentWaiter{{Generation: 3, Task: "a", Place: 1, Role: workflow.Reviewer,
			Claim: claim, ClaimAgent: claim, Since: 100, Episode: 1, Start: start}},
		RunningAgentsKnown: true}
	if busy {
		issue.RunningAgents = []workflow.AgentOccupant{{Task: "b", ClaimAgent: claim}}
	}
	ref := daemon.ID{Kind: "start", Subject: "LEG-7/a/1/reviewer/agent-wait", Episode: 1}
	table, _ := daemon.StepTable(l, daemon.Table{}, daemon.OpenEvent(100, core.Open{
		Kind: ref.Kind, Subject: ref.Subject, Episode: ref.Episode, Owner: wfOwner, WorkLimit: core.StartBound,
	}))
	return l, daemon.WorkflowState{Table: table, Issues: []workflow.State{issue}},
		[]daemon.WorkflowEvent{daemon.WorkflowTableEvent(daemon.PointEvent(100+l.WorkStart, ref, daemon.PointWork))}
}

func TestWorkflowStartWorkPoint(t *testing.T) {
	for _, tc := range []struct {
		name string
		busy bool
	}{
		{"still busy", true},
		{"free", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, start, events := wfStartPointRun(tc.busy)
			ref := events[0].Table.Ref
			_, coreEffects := workflow.Step(start.Issues[0], workflow.NewWorkPoint(events[0].Table.At, ref.Kind, ref.Subject, ref.Episode))
			next, effects := daemon.StepWorkflow(l, start, events[0])
			entry, held := wfFind(next.Table, ref)
			var notices, owes int
			for _, f := range effects {
				if f.Part == daemon.PartTable && f.Table.Kind == daemon.OwnerNotice && f.Table.Ref == ref && f.Table.To == wfOwner {
					notices++
				}
				if f.Part == daemon.PartWorkflow && f.Workflow.Kind == workflow.EffectOweTask && f.Workflow.Owe.FromAgentWait && f.Workflow.Owe.Task == "a" {
					owes++
				}
			}
			if tc.busy {
				if !held || !entry.WorkDue || !entry.OwnerTold || notices != 1 || owes != 0 || len(next.Issues[0].AgentWaiters) != 1 {
					t.Fatalf("busy point: entry=%+v held=%v notices=%d owes=%d state=%+v effects=%+v", entry, held, notices, owes, next.Issues[0], effects)
				}
				return
			}
			if len(coreEffects) != 3 || coreEffects[0].Kind != workflow.EffectClose || coreEffects[0].Close.Outcome != core.Started ||
				coreEffects[0].Close.Kind != ref.Kind || coreEffects[0].Close.Subject != ref.Subject || coreEffects[0].Close.Episode != ref.Episode ||
				coreEffects[1].Kind != workflow.EffectOweTask || !coreEffects[1].Owe.FromAgentWait ||
				coreEffects[2].Kind != workflow.EffectOpen {
				t.Fatalf("core did not close as started, owe and open in order: %+v", coreEffects)
			}
			if held || notices != 0 || owes != 1 || len(next.Issues[0].AgentWaiters) != 0 || len(next.Issues[0].Owed) != 1 {
				t.Fatalf("free point: held=%v notices=%d owes=%d state=%+v effects=%+v", held, notices, owes, next.Issues[0], effects)
			}
			owed := next.Issues[0].Owed[0]
			stepID := daemon.ID{Kind: workflow.ObligationStep, Subject: "LEG-7/a/1/reviewer/1", Episode: int64(owed.Effect)}
			if _, ok := wfFind(next.Table, stepID); !ok {
				t.Fatalf("missing step obligation %v: %+v", stepID, next.Table)
			}
		})
	}
}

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

func wfStartDropOwe(l daemon.Limits, s daemon.WorkflowState, e daemon.WorkflowEvent) (daemon.WorkflowState, []daemon.WorkflowEffect) {
	next, effects := daemon.StepWorkflow(l, s, e)
	out := make([]daemon.WorkflowEffect, 0, len(effects))
	for _, f := range effects {
		if f.Part != daemon.PartWorkflow || f.Workflow.Kind != workflow.EffectOweTask {
			out = append(out, f)
		}
	}
	return next, out
}

func TestWorkflowStartWorkPointFaultControls(t *testing.T) {
	l, start, events := wfStartPointRun(false)
	for _, tc := range []struct {
		name       string
		step       func(daemon.Limits, daemon.WorkflowState, daemon.WorkflowEvent) (daemon.WorkflowState, []daemon.WorkflowEffect)
		wantNotice bool
		wantOwe    bool
	}{
		{"unchanged route", daemon.StepWorkflow, false, true},
		{"owner before core", wfStartOwnerFirst, true, true},
		{"close without owe", wfStartDropOwe, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next, effects := tc.step(l, start, events[0])
			if _, held := wfFind(next.Table, events[0].Table.Ref); held {
				t.Fatal("start obligation still open")
			}
			notice, owe := false, false
			for _, f := range effects {
				notice = notice || f.Part == daemon.PartTable && f.Table.Kind == daemon.OwnerNotice && f.Table.Ref == events[0].Table.Ref
				owe = owe || f.Part == daemon.PartWorkflow && f.Workflow.Kind == workflow.EffectOweTask && f.Workflow.Owe.FromAgentWait
			}
			if notice != tc.wantNotice || owe != tc.wantOwe {
				t.Fatalf("notice=%v owe=%v; want notice=%v owe=%v", notice, owe, tc.wantNotice, tc.wantOwe)
			}
		})
	}
}
