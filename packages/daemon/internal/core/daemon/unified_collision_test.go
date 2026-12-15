package daemon_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

func TestUnifiedNoticeProducersKeepDistinctObligations(t *testing.T) {
	const issue, owner = "LEG-7", "LEG-1/architect"
	line := []workflow.LineStep{
		{Phase: workflow.StepPhase, Role: "auditor", Claim: issue + "/auditor"},
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: issue + "/implementer", Implements: true},
	}
	initial := workflow.State{Issue: issue, Tree: "LEG-1", Generation: 3, Owner: owner,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2"},
		Tasks:       []workflow.Task{{ID: "a", Line: line, At: 1, State: workflow.TaskRunning}},
		Runs:        []workflow.Run{{Task: "a", Place: 1, Role: "auditor", Claim: issue + "/auditor", Entry: 1, Given: true}},
		Owed:        []workflow.Owed{{Effect: 2, Claim: issue + "/auditor", Task: "a", Place: 1, Role: "auditor", Entry: 1}},
		LastEffect:  2}
	report := workflow.Report{Key: "auditor-fail", Claim: issue + "/auditor", Role: "auditor", Task: "a",
		Generation: 3, Serving: 3, Entry: 1, Commit: "h2", Verdict: workflow.VerdictFail}
	_, workflowEffects := workflow.Step(initial, workflow.NewReport(5000, report))
	var workflowOpen core.Open
	for _, effect := range workflowEffects {
		if effect.Kind == workflow.EffectOpen && effect.Open.Kind == workflow.ObligationNotice {
			workflowOpen = effect.Open
		}
	}
	if workflowOpen.Kind == "" || workflowOpen.Subject == "" || workflowOpen.Episode <= 0 {
		t.Fatalf("workflow did not open the expected stop notice: %+v", workflowEffects)
	}
	_, deliveryEffects := delivery.Step(delivery.Defaults(), delivery.State{LastEpisode: workflowOpen.Episode - 1},
		delivery.NewNoticeReady(5001, delivery.NoticeReady{Notice: issue + "/a", To: owner}))
	var deliveryOpen core.Open
	for _, effect := range deliveryEffects {
		if effect.Kind == delivery.EffectOpen && effect.Open.Kind == delivery.KindNotice {
			deliveryOpen = effect.Open
		}
	}
	if deliveryOpen.Kind == "" {
		t.Fatalf("delivery did not open its notice: %+v", deliveryEffects)
	}
	limits := daemon.DefaultLimits()
	table, _ := daemon.StepTable(limits, daemon.Table{}, daemon.OpenEvent(5000, workflowOpen))
	table, _ = daemon.StepTable(limits, table, daemon.OpenEvent(5001, deliveryOpen))
	if len(table.Entries) != 2 {
		t.Fatalf("two independent producer opens became %d table entries: workflow=%+v delivery=%+v table=%+v",
			len(table.Entries), workflowOpen, deliveryOpen, table)
	}
}
