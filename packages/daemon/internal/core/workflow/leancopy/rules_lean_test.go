//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var r3AcceptanceSettleSettleGateFrame = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Settle.SettleGateFrame",
	"Workflow.Acceptance.Settle.SettleGateFrame.base_facts",
	"Workflow.Acceptance.Settle.SettleGateFrame.copy_facts",
	"Workflow.Acceptance.Settle.SettleGateFrame.movedOut_rejected",
	"Workflow.Acceptance.Settle.SettleGateFrame.planted_differ",
	"Workflow.Acceptance.Settle.SettleGateFrame.planted_moves_rejected",
	"Workflow.Acceptance.Settle.SettleGateFrame.planted_passes_rejected")

func TestLean_Acc_SettleGateFrame_base_facts(t *testing.T) {
	r3AcceptanceSettleSettleGateFrame.Check(t, "Workflow.Acceptance.Settle.SettleGateFrame.base_facts")
}

func TestLean_Acc_SettleGateFrame_copy_facts(t *testing.T) {
	r3AcceptanceSettleSettleGateFrame.Check(t, "Workflow.Acceptance.Settle.SettleGateFrame.copy_facts")
}

func TestLean_Acc_SettleGateFrame_movedOut_rejected(t *testing.T) {
	r3AcceptanceSettleSettleGateFrame.Check(t, "Workflow.Acceptance.Settle.SettleGateFrame.movedOut_rejected")
}

func TestLean_Acc_SettleGateFrame_planted_differ(t *testing.T) {
	r3AcceptanceSettleSettleGateFrame.Check(t, "Workflow.Acceptance.Settle.SettleGateFrame.planted_differ")
}

func TestLean_Acc_SettleGateFrame_planted_moves_rejected(t *testing.T) {
	r3AcceptanceSettleSettleGateFrame.Check(t, "Workflow.Acceptance.Settle.SettleGateFrame.planted_moves_rejected")
}

func TestLean_Acc_SettleGateFrame_planted_passes_rejected(t *testing.T) {
	r3AcceptanceSettleSettleGateFrame.Check(t, "Workflow.Acceptance.Settle.SettleGateFrame.planted_passes_rejected")
}

var r3AcceptanceSettleSettleRunEndNotOver = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Settle.SettleRunEndNotOver",
	"Workflow.Acceptance.Settle.SettleRunEndNotOver.facts",
	"Workflow.Acceptance.Settle.SettleRunEndNotOver.moot_only",
	"Workflow.Acceptance.Settle.SettleRunEndNotOver.nothing_owed",
	"Workflow.Acceptance.Settle.SettleRunEndNotOver.only_ends",
	"Workflow.Acceptance.Settle.SettleRunEndNotOver.run_end_owes",
	"Workflow.Acceptance.Settle.SettleRunEndNotOver.runs_end_rejects",
	"Workflow.Acceptance.Settle.SettleRunEndNotOver.settle_passes_rejects")

func TestLean_Acc_SettleRunEndNotOver_facts(t *testing.T) {
	r3AcceptanceSettleSettleRunEndNotOver.Check(t, "Workflow.Acceptance.Settle.SettleRunEndNotOver.facts")
}

func TestLean_Acc_SettleRunEndNotOver_moot_only(t *testing.T) {
	r3AcceptanceSettleSettleRunEndNotOver.Check(t, "Workflow.Acceptance.Settle.SettleRunEndNotOver.moot_only")
}

func TestLean_Acc_SettleRunEndNotOver_nothing_owed(t *testing.T) {
	r3AcceptanceSettleSettleRunEndNotOver.Check(t, "Workflow.Acceptance.Settle.SettleRunEndNotOver.nothing_owed")
}

func TestLean_Acc_SettleRunEndNotOver_only_ends(t *testing.T) {
	r3AcceptanceSettleSettleRunEndNotOver.Check(t, "Workflow.Acceptance.Settle.SettleRunEndNotOver.only_ends")
}

func TestLean_Acc_SettleRunEndNotOver_run_end_owes(t *testing.T) {
	r3AcceptanceSettleSettleRunEndNotOver.Check(t, "Workflow.Acceptance.Settle.SettleRunEndNotOver.run_end_owes")
}

func TestLean_Acc_SettleRunEndNotOver_runs_end_rejects(t *testing.T) {
	r3AcceptanceSettleSettleRunEndNotOver.Check(t, "Workflow.Acceptance.Settle.SettleRunEndNotOver.runs_end_rejects")
}

func TestLean_Acc_SettleRunEndNotOver_settle_passes_rejects(t *testing.T) {
	r3AcceptanceSettleSettleRunEndNotOver.Check(t, "Workflow.Acceptance.Settle.SettleRunEndNotOver.settle_passes_rejects")
}

var r3AcceptanceWorkflowPullRequestMootsOther = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Workflow.PullRequestMootsOther",
	"AccCoreWf.PullRequestMootsOther.differs",
	"AccCoreWf.PullRequestMootsOther.moot_ok",
	"AccCoreWf.PullRequestMootsOther.paired",
	"AccCoreWf.PullRequestMootsOther.refutes")

func TestLean_Acc_PullRequestMootsOther_differs(t *testing.T) {
	r3AcceptanceWorkflowPullRequestMootsOther.Check(t, "AccCoreWf.PullRequestMootsOther.differs")
}

func TestLean_Acc_PullRequestMootsOther_moot_ok(t *testing.T) {
	r3AcceptanceWorkflowPullRequestMootsOther.Check(t, "AccCoreWf.PullRequestMootsOther.moot_ok")
}

func TestLean_Acc_PullRequestMootsOther_paired(t *testing.T) {
	r3AcceptanceWorkflowPullRequestMootsOther.Check(t, "AccCoreWf.PullRequestMootsOther.paired")
}

func TestLean_Acc_PullRequestMootsOther_refutes(t *testing.T) {
	r3AcceptanceWorkflowPullRequestMootsOther.Check(t, "AccCoreWf.PullRequestMootsOther.refutes")
}

var r3AcceptanceWorkflowPullRequestSilent = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Workflow.PullRequestSilent",
	"AccCoreWf.PullRequestSilent.held_pass_never_moves",
	"AccCoreWf.PullRequestSilent.refutes",
	"AccCoreWf.PullRequestSilent.silent_differs")

func TestLean_Acc_PullRequestSilent_held_pass_never_moves(t *testing.T) {
	r3AcceptanceWorkflowPullRequestSilent.Check(t, "AccCoreWf.PullRequestSilent.held_pass_never_moves")
}

func TestLean_Acc_PullRequestSilent_refutes(t *testing.T) {
	r3AcceptanceWorkflowPullRequestSilent.Check(t, "AccCoreWf.PullRequestSilent.refutes")
}

func TestLean_Acc_PullRequestSilent_silent_differs(t *testing.T) {
	r3AcceptanceWorkflowPullRequestSilent.Check(t, "AccCoreWf.PullRequestSilent.silent_differs")
}

var r3WorkflowAgentWaitRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.AgentWaitRules",
	"Workflow.retro_place_waits_for_its_own_busy_agent")

func TestLean_AgentWaitRules_retro_place_waits_for_its_own_busy_agent(t *testing.T) {
	r3WorkflowAgentWaitRules.Check(t, "Workflow.retro_place_waits_for_its_own_busy_agent")
}

var r3WorkflowCaseRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.CaseRules",
	"Workflow.CaseRules.claimOf_rule",
	"Workflow.CaseRules.current_rule",
	"Workflow.CaseRules.entryRun_rule",
	"Workflow.CaseRules.entry_rule",
	"Workflow.CaseRules.isStepPlace_rule",
	"Workflow.CaseRules.lateReviewReport_rule",
	"Workflow.CaseRules.late_review_reads_own",
	"Workflow.CaseRules.leftItsPhase_rule",
	"Workflow.CaseRules.other_row_changes_nothing",
	"Workflow.CaseRules.other_task_never_late",
	"Workflow.CaseRules.ranUnreported_rule",
	"Workflow.CaseRules.reportedPhase_rule",
	"Workflow.CaseRules.reportedRun_rule",
	"Workflow.CaseRules.roleEntryRun_rule",
	"Workflow.CaseRules.rolePlace_rule",
	"Workflow.CaseRules.rowAt_rule",
	"Workflow.CaseRules.row_rule",
	"Workflow.CaseRules.runsAt_rule",
	"Workflow.CaseRules.scopeTask_rule",
	"Workflow.CaseRules.standing_rule",
	"Workflow.CaseRules.stepAt_rule",
	"Workflow.CaseRules.stepOfRole_rule",
	"Workflow.CaseRules.stoodAt_rule",
	"Workflow.CaseRules.taskIndex_rule",
	"Workflow.CaseRules.worker_rule")

func TestLean_CaseRules_claimOf_rule(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.claimOf_rule")
}

func TestLean_CaseRules_current_rule(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.current_rule")
}

func TestLean_CaseRules_entryRun_rule(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.entryRun_rule")
}

func TestLean_CaseRules_entry_rule(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.entry_rule")
}

func TestLean_CaseRules_isStepPlace_rule(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.isStepPlace_rule")
}

func TestLean_CaseRules_lateReviewReport_rule(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.lateReviewReport_rule")
}

func TestLean_CaseRules_late_review_reads_own(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.late_review_reads_own")
}

func TestLean_CaseRules_leftItsPhase_rule(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.leftItsPhase_rule")
}

func TestLean_CaseRules_other_row_changes_nothing(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.other_row_changes_nothing")
}

func TestLean_CaseRules_other_task_never_late(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.other_task_never_late")
}

func TestLean_CaseRules_ranUnreported_rule(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.ranUnreported_rule")
}

func TestLean_CaseRules_reportedPhase_rule(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.reportedPhase_rule")
}

func TestLean_CaseRules_reportedRun_rule(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.reportedRun_rule")
}

func TestLean_CaseRules_roleEntryRun_rule(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.roleEntryRun_rule")
}

func TestLean_CaseRules_rolePlace_rule(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.rolePlace_rule")
}

func TestLean_CaseRules_rowAt_rule(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.rowAt_rule")
}

func TestLean_CaseRules_row_rule(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.row_rule")
}

func TestLean_CaseRules_runsAt_rule(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.runsAt_rule")
}

func TestLean_CaseRules_scopeTask_rule(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.scopeTask_rule")
}

func TestLean_CaseRules_standing_rule(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.standing_rule")
}

func TestLean_CaseRules_stepAt_rule(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.stepAt_rule")
}

func TestLean_CaseRules_stepOfRole_rule(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.stepOfRole_rule")
}

func TestLean_CaseRules_stoodAt_rule(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.stoodAt_rule")
}

func TestLean_CaseRules_taskIndex_rule(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.taskIndex_rule")
}

func TestLean_CaseRules_worker_rule(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.worker_rule")
}

var r3WorkflowFaultsFailReturns = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.FailReturns",
	"Workflow.Faults.FailReturns.defect_facts",
	"Workflow.Faults.FailReturns.defect_stays_refuted",
	"Workflow.Faults.FailReturns.entry_task_rounds",
	"Workflow.Faults.FailReturns.return_facts",
	"Workflow.Faults.FailReturns.returns_here_refuted",
	"Workflow.Faults.FailReturns.self_facts",
	"Workflow.Faults.FailReturns.uncounted_refuted")

func TestLean_Faults_FailReturns_defect_facts(t *testing.T) {
	r3WorkflowFaultsFailReturns.Check(t, "Workflow.Faults.FailReturns.defect_facts")
}

func TestLean_Faults_FailReturns_defect_stays_refuted(t *testing.T) {
	r3WorkflowFaultsFailReturns.Check(t, "Workflow.Faults.FailReturns.defect_stays_refuted")
}

func TestLean_Faults_FailReturns_entry_task_rounds(t *testing.T) {
	r3WorkflowFaultsFailReturns.Check(t, "Workflow.Faults.FailReturns.entry_task_rounds")
}

func TestLean_Faults_FailReturns_return_facts(t *testing.T) {
	r3WorkflowFaultsFailReturns.Check(t, "Workflow.Faults.FailReturns.return_facts")
}

func TestLean_Faults_FailReturns_returns_here_refuted(t *testing.T) {
	r3WorkflowFaultsFailReturns.Check(t, "Workflow.Faults.FailReturns.returns_here_refuted")
}

func TestLean_Faults_FailReturns_self_facts(t *testing.T) {
	r3WorkflowFaultsFailReturns.Check(t, "Workflow.Faults.FailReturns.self_facts")
}

func TestLean_Faults_FailReturns_uncounted_refuted(t *testing.T) {
	r3WorkflowFaultsFailReturns.Check(t, "Workflow.Faults.FailReturns.uncounted_refuted")
}

var r3WorkflowFaultsLateReviewAnyTask = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.LateReviewAnyTask",
	"Workflow.Faults.LateReviewAnyTask.control",
	"Workflow.Faults.LateReviewAnyTask.refutes",
	"Workflow.Faults.LateReviewAnyTask.refutes_rule")

func TestLean_Faults_LateReviewAnyTask_control(t *testing.T) {
	r3WorkflowFaultsLateReviewAnyTask.Check(t, "Workflow.Faults.LateReviewAnyTask.control")
}

func TestLean_Faults_LateReviewAnyTask_refutes(t *testing.T) {
	r3WorkflowFaultsLateReviewAnyTask.Check(t, "Workflow.Faults.LateReviewAnyTask.refutes")
}

func TestLean_Faults_LateReviewAnyTask_refutes_rule(t *testing.T) {
	r3WorkflowFaultsLateReviewAnyTask.Check(t, "Workflow.Faults.LateReviewAnyTask.refutes_rule")
}

var r3WorkflowFaultsPullRequestIgnored = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.PullRequestIgnored",
	"Workflow.Faults.PullRequestIgnored.control",
	"Workflow.Faults.PullRequestIgnored.refutes")

func TestLean_Faults_PullRequestIgnored_control(t *testing.T) {
	r3WorkflowFaultsPullRequestIgnored.Check(t, "Workflow.Faults.PullRequestIgnored.control")
}

func TestLean_Faults_PullRequestIgnored_refutes(t *testing.T) {
	r3WorkflowFaultsPullRequestIgnored.Check(t, "Workflow.Faults.PullRequestIgnored.refutes")
}

var r3WorkflowProofs = leanlink.NewTheorems("../../lean", "Cores.Workflow.Proofs",
	"Workflow.defectOf_spec",
	"Workflow.defect_records_and_moves_on",
	"Workflow.returnPlace_eq")

func TestLean_Proofs_defectOf_spec(t *testing.T) {
	r3WorkflowProofs.Check(t, "Workflow.defectOf_spec")
}

func TestLean_Proofs_defect_records_and_moves_on(t *testing.T) {
	r3WorkflowProofs.Check(t, "Workflow.defect_records_and_moves_on")
}

func TestLean_Proofs_returnPlace_eq(t *testing.T) {
	r3WorkflowProofs.Check(t, "Workflow.returnPlace_eq")
}

var r3WorkflowPullRequestRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.PullRequestRules",
	"Workflow.PullRequestRules.covers_held_pass",
	"Workflow.PullRequestRules.covers_held_pass_moves",
	"Workflow.PullRequestRules.covers_lingers",
	"Workflow.PullRequestRules.covers_missing",
	"Workflow.PullRequestRules.covers_no_task",
	"Workflow.PullRequestRules.covers_not_own",
	"Workflow.PullRequestRules.covers_unjudged",
	"Workflow.PullRequestRules.covers_untold",
	"Workflow.pull_request_event_rule",
	"Workflow.rule_determines")

func TestLean_PullRequestRules_covers_held_pass(t *testing.T) {
	r3WorkflowPullRequestRules.Check(t, "Workflow.PullRequestRules.covers_held_pass")
}

func TestLean_PullRequestRules_covers_held_pass_moves(t *testing.T) {
	r3WorkflowPullRequestRules.Check(t, "Workflow.PullRequestRules.covers_held_pass_moves")
}

func TestLean_PullRequestRules_covers_lingers(t *testing.T) {
	r3WorkflowPullRequestRules.Check(t, "Workflow.PullRequestRules.covers_lingers")
}

func TestLean_PullRequestRules_covers_missing(t *testing.T) {
	r3WorkflowPullRequestRules.Check(t, "Workflow.PullRequestRules.covers_missing")
}

func TestLean_PullRequestRules_covers_no_task(t *testing.T) {
	r3WorkflowPullRequestRules.Check(t, "Workflow.PullRequestRules.covers_no_task")
}

func TestLean_PullRequestRules_covers_not_own(t *testing.T) {
	r3WorkflowPullRequestRules.Check(t, "Workflow.PullRequestRules.covers_not_own")
}

func TestLean_PullRequestRules_covers_unjudged(t *testing.T) {
	r3WorkflowPullRequestRules.Check(t, "Workflow.PullRequestRules.covers_unjudged")
}

func TestLean_PullRequestRules_covers_untold(t *testing.T) {
	r3WorkflowPullRequestRules.Check(t, "Workflow.PullRequestRules.covers_untold")
}

func TestLean_PullRequestRules_pull_request_event_rule(t *testing.T) {
	r3WorkflowPullRequestRules.Check(t, "Workflow.pull_request_event_rule")
}

func TestLean_PullRequestRules_rule_determines(t *testing.T) {
	r3WorkflowPullRequestRules.Check(t, "Workflow.rule_determines")
}

var r3WorkflowSettlePasses = leanlink.NewTheorems("../../lean", "Cores.Workflow.SettlePasses",
	"Workflow.settle_passes_step")

func TestLean_SettlePasses_settle_passes_step(t *testing.T) {
	r3WorkflowSettlePasses.Check(t, "Workflow.settle_passes_step")
}

var r3WorkflowSettleRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.SettleRules",
	"Workflow.settle_start_runs_end_step")

func TestLean_SettleRules_settle_start_runs_end_step(t *testing.T) {
	r3WorkflowSettleRules.Check(t, "Workflow.settle_start_runs_end_step")
}

var r3bAcceptanceWorkflowAttestingStillDropsMergerOwed = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Workflow.AttestingStillDropsMergerOwed",
	"AccWf.AttestingStillDropsMergerOwed.case_facts",
	"AccWf.AttestingStillDropsMergerOwed.merger_completion_lost",
	"AccWf.AttestingStillDropsMergerOwed.pre_settles",
	"AccWf.AttestingStillDropsMergerOwed.refutes_rule",
	"AccWf.AttestingStillDropsMergerOwed.satisfies_c5",
	"AccWf.AttestingStillDropsMergerOwed.settle_keeps_mergerOwed",
	"AccWf.AttestingStillDropsMergerOwed.stays_refuted")

func TestLean_Acc_AttestingStillDropsMergerOwed_case_facts(t *testing.T) {
	r3bAcceptanceWorkflowAttestingStillDropsMergerOwed.Check(t, "AccWf.AttestingStillDropsMergerOwed.case_facts")
}

func TestLean_Acc_AttestingStillDropsMergerOwed_merger_completion_lost(t *testing.T) {
	r3bAcceptanceWorkflowAttestingStillDropsMergerOwed.Check(t, "AccWf.AttestingStillDropsMergerOwed.merger_completion_lost")
}

func TestLean_Acc_AttestingStillDropsMergerOwed_pre_settles(t *testing.T) {
	r3bAcceptanceWorkflowAttestingStillDropsMergerOwed.Check(t, "AccWf.AttestingStillDropsMergerOwed.pre_settles")
}

func TestLean_Acc_AttestingStillDropsMergerOwed_refutes_rule(t *testing.T) {
	r3bAcceptanceWorkflowAttestingStillDropsMergerOwed.Check(t, "AccWf.AttestingStillDropsMergerOwed.refutes_rule")
}

func TestLean_Acc_AttestingStillDropsMergerOwed_satisfies_c5(t *testing.T) {
	r3bAcceptanceWorkflowAttestingStillDropsMergerOwed.Check(t, "AccWf.AttestingStillDropsMergerOwed.satisfies_c5")
}

func TestLean_Acc_AttestingStillDropsMergerOwed_settle_keeps_mergerOwed(t *testing.T) {
	r3bAcceptanceWorkflowAttestingStillDropsMergerOwed.Check(t, "AccWf.AttestingStillDropsMergerOwed.settle_keeps_mergerOwed")
}

func TestLean_Acc_AttestingStillDropsMergerOwed_stays_refuted(t *testing.T) {
	r3bAcceptanceWorkflowAttestingStillDropsMergerOwed.Check(t, "AccWf.AttestingStillDropsMergerOwed.stays_refuted")
}

var r3bAcceptanceWorkflowInvalidSpendsKey = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Workflow.InvalidSpendsKey",
	"AccWf.InvalidSpendsKey.case_facts",
	"AccWf.InvalidSpendsKey.correction_refused",
	"AccWf.InvalidSpendsKey.refutes_rule",
	"AccWf.InvalidSpendsKey.rule15_case",
	"AccWf.InvalidSpendsKey.satisfies_c5")

func TestLean_Acc_InvalidSpendsKey_case_facts(t *testing.T) {
	r3bAcceptanceWorkflowInvalidSpendsKey.Check(t, "AccWf.InvalidSpendsKey.case_facts")
}

func TestLean_Acc_InvalidSpendsKey_correction_refused(t *testing.T) {
	r3bAcceptanceWorkflowInvalidSpendsKey.Check(t, "AccWf.InvalidSpendsKey.correction_refused")
}

func TestLean_Acc_InvalidSpendsKey_refutes_rule(t *testing.T) {
	r3bAcceptanceWorkflowInvalidSpendsKey.Check(t, "AccWf.InvalidSpendsKey.refutes_rule")
}

func TestLean_Acc_InvalidSpendsKey_rule15_case(t *testing.T) {
	r3bAcceptanceWorkflowInvalidSpendsKey.Check(t, "AccWf.InvalidSpendsKey.rule15_case")
}

func TestLean_Acc_InvalidSpendsKey_satisfies_c5(t *testing.T) {
	r3bAcceptanceWorkflowInvalidSpendsKey.Check(t, "AccWf.InvalidSpendsKey.satisfies_c5")
}

var r3bAcceptanceWorkflowLeftForgetsHeldStart = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Workflow.LeftForgetsHeldStart",
	"AccWf.LeftForgetsHeldStart.broken_other",
	"AccWf.LeftForgetsHeldStart.case_facts",
	"AccWf.LeftForgetsHeldStart.differs",
	"AccWf.LeftForgetsHeldStart.held_starts_refutes",
	"AccWf.LeftForgetsHeldStart.pre_settles",
	"AccWf.LeftForgetsHeldStart.refutes_rule",
	"AccWf.LeftForgetsHeldStart.start_lost")

func TestLean_Acc_LeftForgetsHeldStart_broken_other(t *testing.T) {
	r3bAcceptanceWorkflowLeftForgetsHeldStart.Check(t, "AccWf.LeftForgetsHeldStart.broken_other")
}

func TestLean_Acc_LeftForgetsHeldStart_case_facts(t *testing.T) {
	r3bAcceptanceWorkflowLeftForgetsHeldStart.Check(t, "AccWf.LeftForgetsHeldStart.case_facts")
}

func TestLean_Acc_LeftForgetsHeldStart_differs(t *testing.T) {
	r3bAcceptanceWorkflowLeftForgetsHeldStart.Check(t, "AccWf.LeftForgetsHeldStart.differs")
}

func TestLean_Acc_LeftForgetsHeldStart_held_starts_refutes(t *testing.T) {
	r3bAcceptanceWorkflowLeftForgetsHeldStart.Check(t, "AccWf.LeftForgetsHeldStart.held_starts_refutes")
}

func TestLean_Acc_LeftForgetsHeldStart_pre_settles(t *testing.T) {
	r3bAcceptanceWorkflowLeftForgetsHeldStart.Check(t, "AccWf.LeftForgetsHeldStart.pre_settles")
}

func TestLean_Acc_LeftForgetsHeldStart_refutes_rule(t *testing.T) {
	r3bAcceptanceWorkflowLeftForgetsHeldStart.Check(t, "AccWf.LeftForgetsHeldStart.refutes_rule")
}

func TestLean_Acc_LeftForgetsHeldStart_start_lost(t *testing.T) {
	r3bAcceptanceWorkflowLeftForgetsHeldStart.Check(t, "AccWf.LeftForgetsHeldStart.start_lost")
}

var r3bAcceptanceWorkflowStartOutputCorrupted = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Workflow.StartOutputCorrupted",
	"AccWf.StartOutputCorrupted.corruptAux_is_wrong",
	"AccWf.StartOutputCorrupted.refutes")

func TestLean_Acc_StartOutputCorrupted_corruptAux_is_wrong(t *testing.T) {
	r3bAcceptanceWorkflowStartOutputCorrupted.Check(t, "AccWf.StartOutputCorrupted.corruptAux_is_wrong")
}

func TestLean_Acc_StartOutputCorrupted_refutes(t *testing.T) {
	r3bAcceptanceWorkflowStartOutputCorrupted.Check(t, "AccWf.StartOutputCorrupted.refutes")
}

var r3bWorkflowProofs = leanlink.NewTheorems("../../lean", "Cores.Workflow.Proofs",
	"Workflow.gateHolds_copy",
	"Workflow.gateLets_copy",
	"Workflow.gateShut_iff",
	"Workflow.validReportAdvancesRule_iff",
	"Workflow.valid_report_advances_rule")

func TestLean_Proofs_gateHolds_copy(t *testing.T) {
	r3bWorkflowProofs.Check(t, "Workflow.gateHolds_copy")
}

func TestLean_Proofs_gateLets_copy(t *testing.T) {
	r3bWorkflowProofs.Check(t, "Workflow.gateLets_copy")
}

func TestLean_Proofs_gateShut_iff(t *testing.T) {
	r3bWorkflowProofs.Check(t, "Workflow.gateShut_iff")
}

func TestLean_Proofs_validReportAdvancesRule_iff(t *testing.T) {
	r3bWorkflowProofs.Check(t, "Workflow.validReportAdvancesRule_iff")
}

func TestLean_Proofs_valid_report_advances_rule(t *testing.T) {
	r3bWorkflowProofs.Check(t, "Workflow.valid_report_advances_rule")
}

var r3bWorkflowReportRuleSettle = leanlink.NewTheorems("../../lean", "Cores.Workflow.ReportRuleSettle",
	"Workflow.settlesRule_of",
	"Workflow.validReportAdvancesRuleSettle_of",
	"Workflow.valid_report_advances_rule_settle")

func TestLean_ReportRuleSettle_settlesRule_of(t *testing.T) {
	r3bWorkflowReportRuleSettle.Check(t, "Workflow.settlesRule_of")
}

func TestLean_ReportRuleSettle_validReportAdvancesRuleSettle_of(t *testing.T) {
	r3bWorkflowReportRuleSettle.Check(t, "Workflow.validReportAdvancesRuleSettle_of")
}

func TestLean_ReportRuleSettle_valid_report_advances_rule_settle(t *testing.T) {
	r3bWorkflowReportRuleSettle.Check(t, "Workflow.valid_report_advances_rule_settle")
}

var r3gWorkflowFaultsGateReadAfterOthers = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.GateReadAfterOthers",
	"Workflow.Faults.GateReadAfterOthers.case_facts",
	"Workflow.Faults.GateReadAfterOthers.control",
	"Workflow.Faults.GateReadAfterOthers.refutes")

func TestLean_Faults_GateReadAfterOthers_case_facts(t *testing.T) {
	r3gWorkflowFaultsGateReadAfterOthers.Check(t, "Workflow.Faults.GateReadAfterOthers.case_facts")
}

func TestLean_Faults_GateReadAfterOthers_control(t *testing.T) {
	r3gWorkflowFaultsGateReadAfterOthers.Check(t, "Workflow.Faults.GateReadAfterOthers.control")
}

func TestLean_Faults_GateReadAfterOthers_refutes(t *testing.T) {
	r3gWorkflowFaultsGateReadAfterOthers.Check(t, "Workflow.Faults.GateReadAfterOthers.refutes")
}

var r3gWorkflowGateRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.GateRules",
	"Workflow.SettleAttest.mergeAttested_reads")

func TestLean_GateRules_mergeAttested_reads(t *testing.T) {
	r3gWorkflowGateRules.Check(t, "Workflow.SettleAttest.mergeAttested_reads")
}
