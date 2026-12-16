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
	"AccCoreWf.PullRequestMootsOther.moot_refused",
	"AccCoreWf.PullRequestMootsOther.paired",
	"AccCoreWf.PullRequestMootsOther.refutes")

func TestLean_Acc_PullRequestMootsOther_differs(t *testing.T) {
	r3AcceptanceWorkflowPullRequestMootsOther.Check(t, "AccCoreWf.PullRequestMootsOther.differs")
}

func TestLean_Acc_PullRequestMootsOther_moot_refused(t *testing.T) {
	r3AcceptanceWorkflowPullRequestMootsOther.Check(t, "AccCoreWf.PullRequestMootsOther.moot_refused")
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
	"Workflow.Faults.FailReturns.return_facts",
	"Workflow.Faults.FailReturns.returns_here_refuted",
	"Workflow.Faults.FailReturns.no_inputs_facts",
	"Workflow.Faults.FailReturns.no_inputs_defect_refuted",
	"Workflow.Faults.FailReturns.no_inputs_defect_refuted_rule",
)

func TestLean_Faults_FailReturns_return_facts(t *testing.T) {
	r3WorkflowFaultsFailReturns.Check(t, "Workflow.Faults.FailReturns.return_facts")
}

func TestLean_Faults_FailReturns_returns_here_refuted(t *testing.T) {
	r3WorkflowFaultsFailReturns.Check(t, "Workflow.Faults.FailReturns.returns_here_refuted")
}

func TestLean_Faults_FailReturns_no_inputs_facts(t *testing.T) {
	r3WorkflowFaultsFailReturns.Check(t, "Workflow.Faults.FailReturns.no_inputs_facts")
}

func TestLean_Faults_FailReturns_no_inputs_defect_refuted(t *testing.T) {
	r3WorkflowFaultsFailReturns.Check(t, "Workflow.Faults.FailReturns.no_inputs_defect_refuted")
}

func TestLean_Faults_FailReturns_no_inputs_defect_refuted_rule(t *testing.T) {
	r3WorkflowFaultsFailReturns.Check(t, "Workflow.Faults.FailReturns.no_inputs_defect_refuted_rule")
}

var witnessesDoneInputs = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.DoneInputs",
	"Workflow.Witnesses.DoneInputs.w1_runs_its_step_again",
	"Workflow.Witnesses.DoneInputs.w2_runs_its_step_again",
	"Workflow.Witnesses.DoneInputs.passed_input_still_waits")

func TestLean_Witnesses_DoneInputs_w1_runs_its_step_again(t *testing.T) {
	witnessesDoneInputs.Check(t, "Workflow.Witnesses.DoneInputs.w1_runs_its_step_again")
}

func TestLean_Witnesses_DoneInputs_w2_runs_its_step_again(t *testing.T) {
	witnessesDoneInputs.Check(t, "Workflow.Witnesses.DoneInputs.w2_runs_its_step_again")
}

func TestLean_Witnesses_DoneInputs_passed_input_still_waits(t *testing.T) {
	witnessesDoneInputs.Check(t, "Workflow.Witnesses.DoneInputs.passed_input_still_waits")
}

var witnessesNoFailedInputs = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.NoFailedInputs",
	"Workflow.Witnesses.NoFailedInputs.own_step_runs_again",
	"Workflow.Witnesses.NoFailedInputs.named_step_entered",
	"Workflow.Witnesses.NoFailedInputs.no_implementation_before")

func TestLean_Witnesses_NoFailedInputs_own_step_runs_again(t *testing.T) {
	witnessesNoFailedInputs.Check(t, "Workflow.Witnesses.NoFailedInputs.own_step_runs_again")
}

func TestLean_Witnesses_NoFailedInputs_named_step_entered(t *testing.T) {
	witnessesNoFailedInputs.Check(t, "Workflow.Witnesses.NoFailedInputs.named_step_entered")
}

func TestLean_Witnesses_NoFailedInputs_no_implementation_before(t *testing.T) {
	witnessesNoFailedInputs.Check(t, "Workflow.Witnesses.NoFailedInputs.no_implementation_before")
}

var faultsEmptyFailedStays = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.EmptyFailedStays",
	"Workflow.Faults.EmptyFailedStays.stays_differs",
	"Workflow.Faults.EmptyFailedStays.refutes",
	"Workflow.Faults.EmptyFailedStays.refutes_rule")

func TestLean_Faults_EmptyFailedStays_stays_differs(t *testing.T) {
	faultsEmptyFailedStays.Check(t, "Workflow.Faults.EmptyFailedStays.stays_differs")
}

func TestLean_Faults_EmptyFailedStays_refutes(t *testing.T) {
	faultsEmptyFailedStays.Check(t, "Workflow.Faults.EmptyFailedStays.refutes")
}

func TestLean_Faults_EmptyFailedStays_refutes_rule(t *testing.T) {
	faultsEmptyFailedStays.Check(t, "Workflow.Faults.EmptyFailedStays.refutes_rule")
}

var faultsDoneInputsWait = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.DoneInputsWait",
	"Workflow.Faults.DoneInputsWait.waits_differs",
	"Workflow.Faults.DoneInputsWait.refutes",
	"Workflow.Faults.DoneInputsWait.refutes_rule")

func TestLean_Faults_DoneInputsWait_waits_differs(t *testing.T) {
	faultsDoneInputsWait.Check(t, "Workflow.Faults.DoneInputsWait.waits_differs")
}

func TestLean_Faults_DoneInputsWait_refutes(t *testing.T) {
	faultsDoneInputsWait.Check(t, "Workflow.Faults.DoneInputsWait.refutes")
}

func TestLean_Faults_DoneInputsWait_refutes_rule(t *testing.T) {
	faultsDoneInputsWait.Check(t, "Workflow.Faults.DoneInputsWait.refutes_rule")
}

var faultsReviewReportRefused = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewReportRefused",
	"Workflow.Faults.ReviewReportRefused.entry_task_kept",
	"Workflow.Faults.ReviewReportRefused.bad_input_facts",
	"Workflow.Faults.ReviewReportRefused.badInput_refuted",
	"Workflow.Faults.ReviewReportRefused.badInput_refuted_rule")

func TestLean_Faults_ReviewReportRefused_entry_task_kept(t *testing.T) {
	faultsReviewReportRefused.Check(t, "Workflow.Faults.ReviewReportRefused.entry_task_kept")
}

func TestLean_Faults_ReviewReportRefused_bad_input_facts(t *testing.T) {
	faultsReviewReportRefused.Check(t, "Workflow.Faults.ReviewReportRefused.bad_input_facts")
}

func TestLean_Faults_ReviewReportRefused_badInput_refuted(t *testing.T) {
	faultsReviewReportRefused.Check(t, "Workflow.Faults.ReviewReportRefused.badInput_refuted")
}

func TestLean_Faults_ReviewReportRefused_badInput_refuted_rule(t *testing.T) {
	faultsReviewReportRefused.Check(t, "Workflow.Faults.ReviewReportRefused.badInput_refuted_rule")
}

var witnessesMergedForwardReview = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.MergedForwardReview",
	"Workflow.Witnesses.MergedForwardReview.custom_review_role_gets_review_text",
	"Workflow.Witnesses.MergedForwardReview.custom_role_gets_generic_text")

func TestLean_Witnesses_MergedForwardReview_custom_review_role_gets_review_text(t *testing.T) {
	witnessesMergedForwardReview.Check(t, "Workflow.Witnesses.MergedForwardReview.custom_review_role_gets_review_text")
}

func TestLean_Witnesses_MergedForwardReview_custom_role_gets_generic_text(t *testing.T) {
	witnessesMergedForwardReview.Check(t, "Workflow.Witnesses.MergedForwardReview.custom_role_gets_generic_text")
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
	"Workflow.returnPlace_eq", "Workflow.no_inputs_runs_its_step_again")

func TestLean_Proofs_returnPlace_eq(t *testing.T) {
	r3WorkflowProofs.Check(t, "Workflow.returnPlace_eq")
}

func TestLean_Proofs_no_inputs_runs_its_step_again(t *testing.T) {
	r3WorkflowProofs.Check(t, "Workflow.no_inputs_runs_its_step_again")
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
	"Workflow.PullRequestRules.own_iff",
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

func TestLean_PullRequestRules_own_iff(t *testing.T) {
	r3WorkflowPullRequestRules.Check(t, "Workflow.PullRequestRules.own_iff")
}

var s1WorkflowPullRequestOwn = leanlink.NewTheorems("../../lean", "Cores.Workflow.PullRequestOwn",
	"Workflow.PullRequestOwn.own_only",
	"Workflow.PullRequestOwn.changes_only_own",
	"Workflow.PullRequestOwn.case_own",
	"Workflow.PullRequestOwn.case_foreign_number",
	"Workflow.PullRequestOwn.case_foreign_repo",
	"Workflow.PullRequestOwn.case_stale_head",
	"Workflow.PullRequestOwn.case_stale_head_untold",
	"Workflow.PullRequestOwn.case_closed",
	"Workflow.PullRequestOwn.case_none_recorded")

func TestLean_PullRequestOwn_own_only(t *testing.T) {
	s1WorkflowPullRequestOwn.Check(t, "Workflow.PullRequestOwn.own_only")
}

func TestLean_PullRequestOwn_changes_only_own(t *testing.T) {
	s1WorkflowPullRequestOwn.Check(t, "Workflow.PullRequestOwn.changes_only_own")
}

func TestLean_PullRequestOwn_case_own(t *testing.T) {
	s1WorkflowPullRequestOwn.Check(t, "Workflow.PullRequestOwn.case_own")
}

func TestLean_PullRequestOwn_case_foreign_number(t *testing.T) {
	s1WorkflowPullRequestOwn.Check(t, "Workflow.PullRequestOwn.case_foreign_number")
}

func TestLean_PullRequestOwn_case_foreign_repo(t *testing.T) {
	s1WorkflowPullRequestOwn.Check(t, "Workflow.PullRequestOwn.case_foreign_repo")
}

func TestLean_PullRequestOwn_case_stale_head(t *testing.T) {
	s1WorkflowPullRequestOwn.Check(t, "Workflow.PullRequestOwn.case_stale_head")
}

func TestLean_PullRequestOwn_case_stale_head_untold(t *testing.T) {
	s1WorkflowPullRequestOwn.Check(t, "Workflow.PullRequestOwn.case_stale_head_untold")
}

func TestLean_PullRequestOwn_case_closed(t *testing.T) {
	s1WorkflowPullRequestOwn.Check(t, "Workflow.PullRequestOwn.case_closed")
}

func TestLean_PullRequestOwn_case_none_recorded(t *testing.T) {
	s1WorkflowPullRequestOwn.Check(t, "Workflow.PullRequestOwn.case_none_recorded")
}

var s1WorkflowFaultsPullRequestTrustsOwn = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.PullRequestTrustsOwn",
	"Workflow.Faults.PullRequestTrustsOwn.trusting_other",
	"Workflow.Faults.PullRequestTrustsOwn.control",
	"Workflow.Faults.PullRequestTrustsOwn.refutes",
	"Workflow.Faults.PullRequestTrustsOwn.refutes_rule")

func TestLean_Faults_PullRequestTrustsOwn_trusting_other(t *testing.T) {
	s1WorkflowFaultsPullRequestTrustsOwn.Check(t, "Workflow.Faults.PullRequestTrustsOwn.trusting_other")
}

func TestLean_Faults_PullRequestTrustsOwn_control(t *testing.T) {
	s1WorkflowFaultsPullRequestTrustsOwn.Check(t, "Workflow.Faults.PullRequestTrustsOwn.control")
}

func TestLean_Faults_PullRequestTrustsOwn_refutes(t *testing.T) {
	s1WorkflowFaultsPullRequestTrustsOwn.Check(t, "Workflow.Faults.PullRequestTrustsOwn.refutes")
}

func TestLean_Faults_PullRequestTrustsOwn_refutes_rule(t *testing.T) {
	s1WorkflowFaultsPullRequestTrustsOwn.Check(t, "Workflow.Faults.PullRequestTrustsOwn.refutes_rule")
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

var r3cWorkflowReportRuleSettle = leanlink.NewTheorems("../../lean", "Cores.Workflow.ReportRuleSettle",
	"Workflow.settleMovesTo_iff",
	"Workflow.settlesRule_iff")

func TestLean_ReportRuleSettle_settleMovesTo_iff(t *testing.T) {
	r3cWorkflowReportRuleSettle.Check(t, "Workflow.settleMovesTo_iff")
}

func TestLean_ReportRuleSettle_settlesRule_iff(t *testing.T) {
	r3cWorkflowReportRuleSettle.Check(t, "Workflow.settlesRule_iff")
}

var r3cWorkflowSettleDetermined = leanlink.NewTheorems("../../lean", "Cores.Workflow.SettleDetermined",
	"Workflow.SettleDetermined.free_agentWaiters",
	"Workflow.SettleDetermined.free_at",
	"Workflow.SettleDetermined.free_attests",
	"Workflow.SettleDetermined.free_beneath",
	"Workflow.SettleDetermined.free_childrenWait",
	"Workflow.SettleDetermined.free_childrenWaitedAt",
	"Workflow.SettleDetermined.free_closeHeld",
	"Workflow.SettleDetermined.free_effects",
	"Workflow.SettleDetermined.free_effects_read",
	"Workflow.SettleDetermined.free_entries",
	"Workflow.SettleDetermined.free_evidence",
	"Workflow.SettleDetermined.free_generation",
	"Workflow.SettleDetermined.free_implementer",
	"Workflow.SettleDetermined.free_issue",
	"Workflow.SettleDetermined.free_lastEffect",
	"Workflow.SettleDetermined.free_lingers",
	"Workflow.SettleDetermined.free_linked",
	"Workflow.SettleDetermined.free_mergeCannotLand",
	"Workflow.SettleDetermined.free_mergerOwed",
	"Workflow.SettleDetermined.free_openChildren",
	"Workflow.SettleDetermined.free_openRuns",
	"Workflow.SettleDetermined.free_outOfWorkflow",
	"Workflow.SettleDetermined.free_ownArchitect",
	"Workflow.SettleDetermined.free_owner",
	"Workflow.SettleDetermined.free_planRoles",
	"Workflow.SettleDetermined.free_pullRequest",
	"Workflow.SettleDetermined.free_receipts",
	"Workflow.SettleDetermined.free_resting",
	"Workflow.SettleDetermined.free_rows",
	"Workflow.SettleDetermined.free_runningAgents",
	"Workflow.SettleDetermined.free_runningAgentsKnown",
	"Workflow.SettleDetermined.free_runs_owed",
	"Workflow.SettleDetermined.free_tasks",
	"Workflow.SettleDetermined.free_told",
	"Workflow.SettleDetermined.free_tree",
	"Workflow.SettleDetermined.free_treeWaits",
	"Workflow.SettleDetermined.holdOut_writes",
	"Workflow.SettleDetermined.oldMovesBody_of",
	"Workflow.SettleDetermined.oldSettled_of",
	"Workflow.SettleDetermined.old_moves_not_determined",
	"Workflow.SettleDetermined.old_solo_copy",
	"Workflow.SettleDetermined.settle_moves_determines",
	"Workflow.SettleDetermined.settle_moves_iff",
	"Workflow.SettleDetermined.settle_moves_is_the_copy",
	"Workflow.SettleDetermined.settled_determines",
	"Workflow.SettleDetermined.settled_is_the_copy",
	"Workflow.SettleDetermined.soloOut_writes",
	"Workflow.SettleDetermined.solo_copy",
	"Workflow.SettleDetermined.solo_rejects",
	"Workflow.SettleDetermined.solo_shape_rejects")

func TestLean_SettleDetermined_free_agentWaiters(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_agentWaiters")
}

func TestLean_SettleDetermined_free_at(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_at")
}

func TestLean_SettleDetermined_free_attests(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_attests")
}

func TestLean_SettleDetermined_free_beneath(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_beneath")
}

func TestLean_SettleDetermined_free_childrenWait(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_childrenWait")
}

func TestLean_SettleDetermined_free_childrenWaitedAt(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_childrenWaitedAt")
}

func TestLean_SettleDetermined_free_closeHeld(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_closeHeld")
}

func TestLean_SettleDetermined_free_effects(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_effects")
}

func TestLean_SettleDetermined_free_effects_read(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_effects_read")
}

func TestLean_SettleDetermined_free_entries(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_entries")
}

func TestLean_SettleDetermined_free_evidence(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_evidence")
}

func TestLean_SettleDetermined_free_generation(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_generation")
}

func TestLean_SettleDetermined_free_implementer(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_implementer")
}

func TestLean_SettleDetermined_free_issue(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_issue")
}

func TestLean_SettleDetermined_free_lastEffect(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_lastEffect")
}

func TestLean_SettleDetermined_free_lingers(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_lingers")
}

func TestLean_SettleDetermined_free_linked(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_linked")
}

func TestLean_SettleDetermined_free_mergeCannotLand(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_mergeCannotLand")
}

func TestLean_SettleDetermined_free_mergerOwed(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_mergerOwed")
}

func TestLean_SettleDetermined_free_openChildren(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_openChildren")
}

func TestLean_SettleDetermined_free_openRuns(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_openRuns")
}

func TestLean_SettleDetermined_free_outOfWorkflow(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_outOfWorkflow")
}

func TestLean_SettleDetermined_free_ownArchitect(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_ownArchitect")
}

func TestLean_SettleDetermined_free_owner(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_owner")
}

func TestLean_SettleDetermined_free_planRoles(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_planRoles")
}

func TestLean_SettleDetermined_free_pullRequest(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_pullRequest")
}

func TestLean_SettleDetermined_free_receipts(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_receipts")
}

func TestLean_SettleDetermined_free_resting(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_resting")
}

func TestLean_SettleDetermined_free_rows(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_rows")
}

func TestLean_SettleDetermined_free_runningAgents(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_runningAgents")
}

func TestLean_SettleDetermined_free_runningAgentsKnown(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_runningAgentsKnown")
}

func TestLean_SettleDetermined_free_runs_owed(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_runs_owed")
}

func TestLean_SettleDetermined_free_tasks(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_tasks")
}

func TestLean_SettleDetermined_free_told(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_told")
}

func TestLean_SettleDetermined_free_tree(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_tree")
}

func TestLean_SettleDetermined_free_treeWaits(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.free_treeWaits")
}

func TestLean_SettleDetermined_holdOut_writes(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.holdOut_writes")
}

func TestLean_SettleDetermined_oldMovesBody_of(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.oldMovesBody_of")
}

func TestLean_SettleDetermined_oldSettled_of(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.oldSettled_of")
}

func TestLean_SettleDetermined_old_moves_not_determined(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.old_moves_not_determined")
}

func TestLean_SettleDetermined_old_solo_copy(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.old_solo_copy")
}

func TestLean_SettleDetermined_settle_moves_determines(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.settle_moves_determines")
}

func TestLean_SettleDetermined_settle_moves_iff(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.settle_moves_iff")
}

func TestLean_SettleDetermined_settle_moves_is_the_copy(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.settle_moves_is_the_copy")
}

func TestLean_SettleDetermined_settled_determines(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.settled_determines")
}

func TestLean_SettleDetermined_settled_is_the_copy(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.settled_is_the_copy")
}

func TestLean_SettleDetermined_soloOut_writes(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.soloOut_writes")
}

func TestLean_SettleDetermined_solo_copy(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.solo_copy")
}

func TestLean_SettleDetermined_solo_rejects(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.solo_rejects")
}

func TestLean_SettleDetermined_solo_shape_rejects(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.solo_shape_rejects")
}

var r3eAcceptanceWorkflowOtherEventOfKind = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Workflow.OtherEventOfKind",
	"AccWf.OtherEventOfKind.AtReport.case_facts",
	"AccWf.OtherEventOfKind.AtReport.copy_same",
	"AccWf.OtherEventOfKind.AtReport.old_holds",
	"AccWf.OtherEventOfKind.AtReport.old_holds_rule",
	"AccWf.OtherEventOfKind.AtReport.plant_other",
	"AccWf.OtherEventOfKind.AtReport.refutes",
	"AccWf.OtherEventOfKind.AtReport.refutes_rule",
	"AccWf.OtherEventOfKind.AtSettleStart.copy_same",
	"AccWf.OtherEventOfKind.AtSettleStart.old_holds",
	"AccWf.OtherEventOfKind.AtSettleStart.plant_other",
	"AccWf.OtherEventOfKind.AtSettleStart.refutes",
	"AccWf.OtherEventOfKind.AtSettle.copy_same",
	"AccWf.OtherEventOfKind.AtSettle.old_holds",
	"AccWf.OtherEventOfKind.AtSettle.plant_other",
	"AccWf.OtherEventOfKind.AtSettle.refutes")

func TestLean_Acc_OtherEventOfKind_AtReport_case_facts(t *testing.T) {
	r3eAcceptanceWorkflowOtherEventOfKind.Check(t, "AccWf.OtherEventOfKind.AtReport.case_facts")
}

func TestLean_Acc_OtherEventOfKind_AtReport_copy_same(t *testing.T) {
	r3eAcceptanceWorkflowOtherEventOfKind.Check(t, "AccWf.OtherEventOfKind.AtReport.copy_same")
}

func TestLean_Acc_OtherEventOfKind_AtReport_old_holds(t *testing.T) {
	r3eAcceptanceWorkflowOtherEventOfKind.Check(t, "AccWf.OtherEventOfKind.AtReport.old_holds")
}

func TestLean_Acc_OtherEventOfKind_AtReport_old_holds_rule(t *testing.T) {
	r3eAcceptanceWorkflowOtherEventOfKind.Check(t, "AccWf.OtherEventOfKind.AtReport.old_holds_rule")
}

func TestLean_Acc_OtherEventOfKind_AtReport_plant_other(t *testing.T) {
	r3eAcceptanceWorkflowOtherEventOfKind.Check(t, "AccWf.OtherEventOfKind.AtReport.plant_other")
}

func TestLean_Acc_OtherEventOfKind_AtReport_refutes(t *testing.T) {
	r3eAcceptanceWorkflowOtherEventOfKind.Check(t, "AccWf.OtherEventOfKind.AtReport.refutes")
}

func TestLean_Acc_OtherEventOfKind_AtReport_refutes_rule(t *testing.T) {
	r3eAcceptanceWorkflowOtherEventOfKind.Check(t, "AccWf.OtherEventOfKind.AtReport.refutes_rule")
}

func TestLean_Acc_OtherEventOfKind_AtSettleStart_copy_same(t *testing.T) {
	r3eAcceptanceWorkflowOtherEventOfKind.Check(t, "AccWf.OtherEventOfKind.AtSettleStart.copy_same")
}

func TestLean_Acc_OtherEventOfKind_AtSettleStart_old_holds(t *testing.T) {
	r3eAcceptanceWorkflowOtherEventOfKind.Check(t, "AccWf.OtherEventOfKind.AtSettleStart.old_holds")
}

func TestLean_Acc_OtherEventOfKind_AtSettleStart_plant_other(t *testing.T) {
	r3eAcceptanceWorkflowOtherEventOfKind.Check(t, "AccWf.OtherEventOfKind.AtSettleStart.plant_other")
}

func TestLean_Acc_OtherEventOfKind_AtSettleStart_refutes(t *testing.T) {
	r3eAcceptanceWorkflowOtherEventOfKind.Check(t, "AccWf.OtherEventOfKind.AtSettleStart.refutes")
}

func TestLean_Acc_OtherEventOfKind_AtSettle_copy_same(t *testing.T) {
	r3eAcceptanceWorkflowOtherEventOfKind.Check(t, "AccWf.OtherEventOfKind.AtSettle.copy_same")
}

func TestLean_Acc_OtherEventOfKind_AtSettle_old_holds(t *testing.T) {
	r3eAcceptanceWorkflowOtherEventOfKind.Check(t, "AccWf.OtherEventOfKind.AtSettle.old_holds")
}

func TestLean_Acc_OtherEventOfKind_AtSettle_plant_other(t *testing.T) {
	r3eAcceptanceWorkflowOtherEventOfKind.Check(t, "AccWf.OtherEventOfKind.AtSettle.plant_other")
}

func TestLean_Acc_OtherEventOfKind_AtSettle_refutes(t *testing.T) {
	r3eAcceptanceWorkflowOtherEventOfKind.Check(t, "AccWf.OtherEventOfKind.AtSettle.refutes")
}

var r3eWorkflowProofs = leanlink.NewTheorems("../../lean", "Cores.Workflow.Proofs",
	"Workflow.ValidReportAdvances.at",
	"Workflow.ValidReportAdvancesRule.at",
	"Workflow.validReportAdvancesRuleOn_iff")

func TestLean_Proofs_ValidReportAdvances_at(t *testing.T) {
	r3eWorkflowProofs.Check(t, "Workflow.ValidReportAdvances.at")
}

func TestLean_Proofs_ValidReportAdvancesRule_at(t *testing.T) {
	r3eWorkflowProofs.Check(t, "Workflow.ValidReportAdvancesRule.at")
}

func TestLean_Proofs_validReportAdvancesRuleOn_iff(t *testing.T) {
	r3eWorkflowProofs.Check(t, "Workflow.validReportAdvancesRuleOn_iff")
}

var r3eWorkflowReportRuleSettle = leanlink.NewTheorems("../../lean", "Cores.Workflow.ReportRuleSettle",
	"Workflow.ValidReportAdvancesRuleSettle.at")

func TestLean_ReportRuleSettle_ValidReportAdvancesRuleSettle_at(t *testing.T) {
	r3eWorkflowReportRuleSettle.Check(t, "Workflow.ValidReportAdvancesRuleSettle.at")
}

var r3eWorkflowSettlePasses = leanlink.NewTheorems("../../lean", "Cores.Workflow.SettlePasses",
	"Workflow.SettlePassesAt.at_newSettle",
	"Workflow.step_settle_kind")

func TestLean_SettlePasses_SettlePassesAt_at_newSettle(t *testing.T) {
	r3eWorkflowSettlePasses.Check(t, "Workflow.SettlePassesAt.at_newSettle")
}

func TestLean_SettlePasses_step_settle_kind(t *testing.T) {
	r3eWorkflowSettlePasses.Check(t, "Workflow.step_settle_kind")
}

var r3eWorkflowSettleRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.SettleRules",
	"Workflow.SettleStartRunsEnd.at_newSettleStart",
	"Workflow.step_settleStart_kind")

func TestLean_SettleRules_SettleStartRunsEnd_at_newSettleStart(t *testing.T) {
	r3eWorkflowSettleRules.Check(t, "Workflow.SettleStartRunsEnd.at_newSettleStart")
}

func TestLean_SettleRules_step_settleStart_kind(t *testing.T) {
	r3eWorkflowSettleRules.Check(t, "Workflow.step_settleStart_kind")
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

// INFRA-6532 S4: the owner's sign-off on a plan that does not attest, decided by the core's settle.

var s4SignOffRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.SignOffRules",
	"Workflow.SignOffRules.signOffs_settled", "Workflow.SignOffRules.signOffsFor_copy",
	"Workflow.SignOffRules.signOffs_unique", "Workflow.SignOffRules.signOffs_is_the_copy",
	"Workflow.SignOffRules.refutes_of_differs", "Workflow.SignOffRules.signOffs_frame",
	"Workflow.SignOffRules.signOffs_none", "Workflow.SignOffRules.signed_place_left")

func TestLean_SignOffRules_signOffs_settled(t *testing.T) {
	s4SignOffRules.Check(t, "Workflow.SignOffRules.signOffs_settled")
}

func TestLean_SignOffRules_signOffsFor_copy(t *testing.T) {
	s4SignOffRules.Check(t, "Workflow.SignOffRules.signOffsFor_copy")
}

func TestLean_SignOffRules_signOffs_unique(t *testing.T) {
	s4SignOffRules.Check(t, "Workflow.SignOffRules.signOffs_unique")
}

func TestLean_SignOffRules_signOffs_is_the_copy(t *testing.T) {
	s4SignOffRules.Check(t, "Workflow.SignOffRules.signOffs_is_the_copy")
}

func TestLean_SignOffRules_refutes_of_differs(t *testing.T) {
	s4SignOffRules.Check(t, "Workflow.SignOffRules.refutes_of_differs")
}

func TestLean_SignOffRules_signOffs_frame(t *testing.T) {
	s4SignOffRules.Check(t, "Workflow.SignOffRules.signOffs_frame")
}

func TestLean_SignOffRules_signOffs_none(t *testing.T) {
	s4SignOffRules.Check(t, "Workflow.SignOffRules.signOffs_none")
}

func TestLean_SignOffRules_signed_place_left(t *testing.T) {
	s4SignOffRules.Check(t, "Workflow.SignOffRules.signed_place_left")
}

var s4SignOffCases = leanlink.NewTheorems("../../lean", "Cores.Workflow.SignOffCases",
	"Workflow.SignOffCases.moves_on", "Workflow.SignOffCases.beneath_refuses", "Workflow.SignOffCases.resting_refuses",
	"Workflow.SignOffCases.open_child_refuses", "Workflow.SignOffCases.repeat_changes_nothing",
	"Workflow.SignOffCases.unsigned_stays", "Workflow.SignOffCases.lingering_stays",
	"Workflow.SignOffCases.last_step_done", "Workflow.SignOffCases.held_stays",
	"Workflow.SignOffCases.no_step_before_stays", "Workflow.SignOffCases.attesting_left",
	"Workflow.SignOffCases.attesting_moves_silently")

func TestLean_SignOffCases_moves_on(t *testing.T) { s4SignOffCases.Check(t, "Workflow.SignOffCases.moves_on") }

func TestLean_SignOffCases_beneath_refuses(t *testing.T) {
	s4SignOffCases.Check(t, "Workflow.SignOffCases.beneath_refuses")
}

func TestLean_SignOffCases_resting_refuses(t *testing.T) {
	s4SignOffCases.Check(t, "Workflow.SignOffCases.resting_refuses")
}

func TestLean_SignOffCases_open_child_refuses(t *testing.T) {
	s4SignOffCases.Check(t, "Workflow.SignOffCases.open_child_refuses")
}

func TestLean_SignOffCases_repeat_changes_nothing(t *testing.T) {
	s4SignOffCases.Check(t, "Workflow.SignOffCases.repeat_changes_nothing")
}

func TestLean_SignOffCases_unsigned_stays(t *testing.T) {
	s4SignOffCases.Check(t, "Workflow.SignOffCases.unsigned_stays")
}

func TestLean_SignOffCases_lingering_stays(t *testing.T) {
	s4SignOffCases.Check(t, "Workflow.SignOffCases.lingering_stays")
}

func TestLean_SignOffCases_last_step_done(t *testing.T) {
	s4SignOffCases.Check(t, "Workflow.SignOffCases.last_step_done")
}

func TestLean_SignOffCases_held_stays(t *testing.T) { s4SignOffCases.Check(t, "Workflow.SignOffCases.held_stays") }

func TestLean_SignOffCases_no_step_before_stays(t *testing.T) {
	s4SignOffCases.Check(t, "Workflow.SignOffCases.no_step_before_stays")
}

func TestLean_SignOffCases_attesting_left(t *testing.T) {
	s4SignOffCases.Check(t, "Workflow.SignOffCases.attesting_left")
}

func TestLean_SignOffCases_attesting_moves_silently(t *testing.T) {
	s4SignOffCases.Check(t, "Workflow.SignOffCases.attesting_moves_silently")
}

var s4C5SignOffs = leanlink.NewTheorems("../../lean", "Cores.Workflow.C5", "Workflow.Ok.settleSignOffs")

func TestLean_Ok_settleSignOffs(t *testing.T) { s4C5SignOffs.Check(t, "Workflow.Ok.settleSignOffs") }

var s4C5SettleSignOffs = leanlink.NewTheorems("../../lean", "Cores.Workflow.C5Settle", "Workflow.AddsOwes.settleSignOffs")

func TestLean_AddsOwes_settleSignOffs(t *testing.T) {
	s4C5SettleSignOffs.Check(t, "Workflow.AddsOwes.settleSignOffs")
}

var s4FaultsSignOffIgnored = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.SignOffIgnored",
	"Workflow.Faults.SignOffIgnored.differs", "Workflow.Faults.SignOffIgnored.refutes",
	"Workflow.Faults.SignOffIgnored.copy_meets")

func TestLean_Faults_SignOffIgnored_differs(t *testing.T) {
	s4FaultsSignOffIgnored.Check(t, "Workflow.Faults.SignOffIgnored.differs")
}

func TestLean_Faults_SignOffIgnored_refutes(t *testing.T) {
	s4FaultsSignOffIgnored.Check(t, "Workflow.Faults.SignOffIgnored.refutes")
}

func TestLean_Faults_SignOffIgnored_copy_meets(t *testing.T) {
	s4FaultsSignOffIgnored.Check(t, "Workflow.Faults.SignOffIgnored.copy_meets")
}

var s4FaultsSignOffMutants = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.SignOffMutants",
	"Workflow.Faults.SignOffMutants.pastHold_differs", "Workflow.Faults.SignOffMutants.acceptanceReport_differs",
	"Workflow.Faults.SignOffMutants.tellsEnd_differs", "Workflow.Faults.SignOffMutants.refutes_pastHold",
	"Workflow.Faults.SignOffMutants.refutes_acceptanceReport", "Workflow.Faults.SignOffMutants.refutes_tellsEnd")

func TestLean_Faults_SignOffMutants_pastHold_differs(t *testing.T) {
	s4FaultsSignOffMutants.Check(t, "Workflow.Faults.SignOffMutants.pastHold_differs")
}

func TestLean_Faults_SignOffMutants_acceptanceReport_differs(t *testing.T) {
	s4FaultsSignOffMutants.Check(t, "Workflow.Faults.SignOffMutants.acceptanceReport_differs")
}

func TestLean_Faults_SignOffMutants_tellsEnd_differs(t *testing.T) {
	s4FaultsSignOffMutants.Check(t, "Workflow.Faults.SignOffMutants.tellsEnd_differs")
}

func TestLean_Faults_SignOffMutants_refutes_pastHold(t *testing.T) {
	s4FaultsSignOffMutants.Check(t, "Workflow.Faults.SignOffMutants.refutes_pastHold")
}

func TestLean_Faults_SignOffMutants_refutes_acceptanceReport(t *testing.T) {
	s4FaultsSignOffMutants.Check(t, "Workflow.Faults.SignOffMutants.refutes_acceptanceReport")
}

func TestLean_Faults_SignOffMutants_refutes_tellsEnd(t *testing.T) {
	s4FaultsSignOffMutants.Check(t, "Workflow.Faults.SignOffMutants.refutes_tellsEnd")
}

// INFRA-6532 S4, LEGION 2026-12-16: the attestation settle tells no phase-finished notice of a sign-off.

var s4FaultsAttestSignOffTold = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.AttestSignOffTold",
	"Workflow.Faults.AttestSignOffTold.differs", "Workflow.Faults.AttestSignOffTold.refutes",
	"Workflow.Faults.AttestSignOffTold.copy_meets")

func TestLean_Faults_AttestSignOffTold_differs(t *testing.T) {
	s4FaultsAttestSignOffTold.Check(t, "Workflow.Faults.AttestSignOffTold.differs")
}

func TestLean_Faults_AttestSignOffTold_refutes(t *testing.T) {
	s4FaultsAttestSignOffTold.Check(t, "Workflow.Faults.AttestSignOffTold.refutes")
}

func TestLean_Faults_AttestSignOffTold_copy_meets(t *testing.T) {
	s4FaultsAttestSignOffTold.Check(t, "Workflow.Faults.AttestSignOffTold.copy_meets")
}

// INFRA-6532 S4: the owner's sign-off as an event of the core (sign_off), its refusal and its move.

var s4SignOffEvent = leanlink.NewTheorems("../../lean", "Cores.Workflow.SignOffEvent",
	"Workflow.SignOffEvent.judged_of_refused", "Workflow.SignOffEvent.judged_of_accepted",
	"Workflow.SignOffEvent.refused_of_judged", "Workflow.SignOffEvent.accepted_of_judged",
	"Workflow.SignOffEvent.refused_unique", "Workflow.SignOffEvent.refused_not_accepted",
	"Workflow.SignOffEvent.refused_or_accepted", "Workflow.SignOffEvent.signOff_refusal",
	"Workflow.SignOffEvent.signOff_applied")

func TestLean_SignOffEvent_judged_of_refused(t *testing.T) {
	s4SignOffEvent.Check(t, "Workflow.SignOffEvent.judged_of_refused")
}

func TestLean_SignOffEvent_judged_of_accepted(t *testing.T) {
	s4SignOffEvent.Check(t, "Workflow.SignOffEvent.judged_of_accepted")
}

func TestLean_SignOffEvent_refused_of_judged(t *testing.T) {
	s4SignOffEvent.Check(t, "Workflow.SignOffEvent.refused_of_judged")
}

func TestLean_SignOffEvent_accepted_of_judged(t *testing.T) {
	s4SignOffEvent.Check(t, "Workflow.SignOffEvent.accepted_of_judged")
}

func TestLean_SignOffEvent_refused_unique(t *testing.T) {
	s4SignOffEvent.Check(t, "Workflow.SignOffEvent.refused_unique")
}

func TestLean_SignOffEvent_refused_not_accepted(t *testing.T) {
	s4SignOffEvent.Check(t, "Workflow.SignOffEvent.refused_not_accepted")
}

func TestLean_SignOffEvent_refused_or_accepted(t *testing.T) {
	s4SignOffEvent.Check(t, "Workflow.SignOffEvent.refused_or_accepted")
}

func TestLean_SignOffEvent_signOff_refusal(t *testing.T) {
	s4SignOffEvent.Check(t, "Workflow.SignOffEvent.signOff_refusal")
}

func TestLean_SignOffEvent_signOff_applied(t *testing.T) {
	s4SignOffEvent.Check(t, "Workflow.SignOffEvent.signOff_applied")
}

var s4SignOffEventCases = leanlink.NewTheorems("../../lean", "Cores.Workflow.SignOffEventCases",
	"Workflow.SignOffEventCases.moves_to_retro", "Workflow.SignOffEventCases.named_moves_to_retro",
	"Workflow.SignOffEventCases.repeat_refused", "Workflow.SignOffEventCases.outside_refused",
	"Workflow.SignOffEventCases.back_reviewing",
	"Workflow.SignOffEventCases.beneath_refused", "Workflow.SignOffEventCases.resting_refused",
	"Workflow.SignOffEventCases.open_child_refused", "Workflow.SignOffEventCases.open_child_back_none",
	"Workflow.SignOffEventCases.waiting_refused", "Workflow.SignOffEventCases.two_at_acceptance",
	"Workflow.SignOffEventCases.one_of_two", "Workflow.SignOffEventCases.before_reviewer",
	"Workflow.SignOffEventCases.no_plan_refused", "Workflow.SignOffEventCases.first_step_writes_nothing",
	"Workflow.SignOffEventCases.lingering_writes_row", "Workflow.SignOffEventCases.attesting_writes_row",
	"Workflow.SignOffEventCases.attesting_settle_silent")

func TestLean_SignOffEventCases_moves_to_retro(t *testing.T) {
	s4SignOffEventCases.Check(t, "Workflow.SignOffEventCases.moves_to_retro")
}

func TestLean_SignOffEventCases_named_moves_to_retro(t *testing.T) {
	s4SignOffEventCases.Check(t, "Workflow.SignOffEventCases.named_moves_to_retro")
}

func TestLean_SignOffEventCases_repeat_refused(t *testing.T) {
	s4SignOffEventCases.Check(t, "Workflow.SignOffEventCases.repeat_refused")
}

func TestLean_SignOffEventCases_outside_refused(t *testing.T) {
	s4SignOffEventCases.Check(t, "Workflow.SignOffEventCases.outside_refused")
}

func TestLean_SignOffEventCases_back_reviewing(t *testing.T) {
	s4SignOffEventCases.Check(t, "Workflow.SignOffEventCases.back_reviewing")
}

func TestLean_SignOffEventCases_beneath_refused(t *testing.T) {
	s4SignOffEventCases.Check(t, "Workflow.SignOffEventCases.beneath_refused")
}

func TestLean_SignOffEventCases_resting_refused(t *testing.T) {
	s4SignOffEventCases.Check(t, "Workflow.SignOffEventCases.resting_refused")
}

func TestLean_SignOffEventCases_open_child_refused(t *testing.T) {
	s4SignOffEventCases.Check(t, "Workflow.SignOffEventCases.open_child_refused")
}

func TestLean_SignOffEventCases_open_child_back_none(t *testing.T) {
	s4SignOffEventCases.Check(t, "Workflow.SignOffEventCases.open_child_back_none")
}

func TestLean_SignOffEventCases_waiting_refused(t *testing.T) {
	s4SignOffEventCases.Check(t, "Workflow.SignOffEventCases.waiting_refused")
}

func TestLean_SignOffEventCases_two_at_acceptance(t *testing.T) {
	s4SignOffEventCases.Check(t, "Workflow.SignOffEventCases.two_at_acceptance")
}

func TestLean_SignOffEventCases_one_of_two(t *testing.T) {
	s4SignOffEventCases.Check(t, "Workflow.SignOffEventCases.one_of_two")
}

func TestLean_SignOffEventCases_before_reviewer(t *testing.T) {
	s4SignOffEventCases.Check(t, "Workflow.SignOffEventCases.before_reviewer")
}

func TestLean_SignOffEventCases_no_plan_refused(t *testing.T) {
	s4SignOffEventCases.Check(t, "Workflow.SignOffEventCases.no_plan_refused")
}

func TestLean_SignOffEventCases_first_step_writes_nothing(t *testing.T) {
	s4SignOffEventCases.Check(t, "Workflow.SignOffEventCases.first_step_writes_nothing")
}

func TestLean_SignOffEventCases_lingering_writes_row(t *testing.T) {
	s4SignOffEventCases.Check(t, "Workflow.SignOffEventCases.lingering_writes_row")
}

func TestLean_SignOffEventCases_attesting_writes_row(t *testing.T) {
	s4SignOffEventCases.Check(t, "Workflow.SignOffEventCases.attesting_writes_row")
}

func TestLean_SignOffEventCases_attesting_settle_silent(t *testing.T) {
	s4SignOffEventCases.Check(t, "Workflow.SignOffEventCases.attesting_settle_silent")
}

var s4C5SignOffEvent = leanlink.NewTheorems("../../lean", "Cores.Workflow.C5", "Workflow.good_signOff")

func TestLean_good_signOff(t *testing.T) { s4C5SignOffEvent.Check(t, "Workflow.good_signOff") }

var s4FaultsSignOffHoldFirst = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.SignOffHoldFirst",
	"Workflow.Faults.SignOffHoldFirst.differs", "Workflow.Faults.SignOffHoldFirst.refutes",
	"Workflow.Faults.SignOffHoldFirst.copy_meets")

func TestLean_Faults_SignOffHoldFirst_differs(t *testing.T) {
	s4FaultsSignOffHoldFirst.Check(t, "Workflow.Faults.SignOffHoldFirst.differs")
}

func TestLean_Faults_SignOffHoldFirst_refutes(t *testing.T) {
	s4FaultsSignOffHoldFirst.Check(t, "Workflow.Faults.SignOffHoldFirst.refutes")
}

func TestLean_Faults_SignOffHoldFirst_copy_meets(t *testing.T) {
	s4FaultsSignOffHoldFirst.Check(t, "Workflow.Faults.SignOffHoldFirst.copy_meets")
}

var s4FaultsSignOffMovesHeld = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.SignOffMovesHeld",
	"Workflow.Faults.SignOffMovesHeld.differs", "Workflow.Faults.SignOffMovesHeld.refutes",
	"Workflow.Faults.SignOffMovesHeld.copy_meets")

func TestLean_Faults_SignOffMovesHeld_differs(t *testing.T) {
	s4FaultsSignOffMovesHeld.Check(t, "Workflow.Faults.SignOffMovesHeld.differs")
}

func TestLean_Faults_SignOffMovesHeld_refutes(t *testing.T) {
	s4FaultsSignOffMovesHeld.Check(t, "Workflow.Faults.SignOffMovesHeld.refutes")
}

func TestLean_Faults_SignOffMovesHeld_copy_meets(t *testing.T) {
	s4FaultsSignOffMovesHeld.Check(t, "Workflow.Faults.SignOffMovesHeld.copy_meets")
}
