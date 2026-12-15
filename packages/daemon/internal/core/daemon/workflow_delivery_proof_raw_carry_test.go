package daemon_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

func TestWorkflowDeliveryRawTableCarryCannotDischargeStop(t *testing.T) {
	const issue, owner, claim = "LEG-7", "LEG-1/architect", "LEG-7/auditor"
	l, dl := daemon.DefaultLimits(), delivery.Defaults()
	line := []workflow.LineStep{
		{Phase: workflow.StepPhase, Role: "auditor", Claim: claim},
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "LEG-7/implementer", Implements: true},
	}
	state := workflow.State{Issue: issue, Tree: "LEG-1", Generation: 3, Owner: owner,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2"},
		Tasks:       []workflow.Task{{ID: "a", Line: line, At: 1, State: workflow.TaskRunning}},
		Runs:        []workflow.Run{{Task: "a", Place: 1, Role: "auditor", Claim: claim, Entry: 1, Given: true}},
		Owed:        []workflow.Owed{{Effect: 2, Claim: claim, Task: "a", Place: 1, Role: "auditor", Entry: 1}},
		LastEffect:  2}
	table, _ := daemon.StepTable(l, daemon.Table{}, daemon.OpenEvent(900, core.Open{
		Kind: workflow.ObligationStep, Subject: "LEG-7/a/1/auditor/1", Episode: 2,
		Owner: owner, WorkLimit: core.DeliverBound,
	}))
	s := daemon.WorkflowDeliveryState{
		Workflow: daemon.WorkflowState{Table: table, Issues: []workflow.State{state}},
		Delivery: delivery.State{Sessions: []delivery.Session{{Agent: owner, Known: true, Up: true, Launch: 1,
			Facts: delivery.Facts{Launch: 1, Ready: true, Recipient: true}}}},
	}
	report := workflow.Report{Key: "auditor-fail", Claim: claim, Role: "auditor", Task: "a", Generation: 3,
		Serving: 3, Entry: 1, Commit: "h2", Verdict: workflow.VerdictFail}
	s, _ = daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryWorkflowEvent(
		daemon.WorkflowCoreEvent(issue, workflow.NewReport(5000, report))))
	if len(s.Notices) != 1 {
		t.Fatalf("expected one stop notice binding, got %+v", s.Notices)
	}
	ref := s.Notices[0].Ref
	holds := func(entries []daemon.Entry) bool {
		return slices.ContainsFunc(entries, func(entry daemon.Entry) bool { return entry.ID == ref })
	}
	if !holds(s.Workflow.Table.Entries) {
		t.Fatalf("stop notice obligation %+v was not opened", ref)
	}
	s, effects := daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryWorkflowEvent(
		daemon.WorkflowTableEvent(daemon.NoticeCarriedEvent(5001, ref))))
	for _, effect := range effects {
		if effect.Part == daemon.PartDelivery && effect.Delivery.Kind == delivery.EffectNoticeCarried {
			t.Fatalf("unexpected delivery carry: %+v", effect)
		}
	}
	if !holds(s.Workflow.Table.Entries) {
		t.Fatalf("raw table carry discharged %+v without its delivery notice being carried", ref)
	}
}
