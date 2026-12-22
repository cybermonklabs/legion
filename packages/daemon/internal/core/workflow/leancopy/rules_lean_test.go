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
	"Workflow.CaseRules.runsAt_before",
	"Workflow.CaseRules.placed_runs_its_step",
	"Workflow.CaseRules.reportPlaced_rule",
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

func TestLean_CaseRules_runsAt_before(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.runsAt_before")
}

func TestLean_CaseRules_placed_runs_its_step(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.placed_runs_its_step")
}

func TestLean_CaseRules_reportPlaced_rule(t *testing.T) {
	r3WorkflowCaseRules.Check(t, "Workflow.CaseRules.reportPlaced_rule")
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
	"Workflow.Witnesses.DoneInputs.w1_revokes_its_done_input",
	"Workflow.Witnesses.DoneInputs.w2_revokes_both_done_inputs",
	"Workflow.Witnesses.DoneInputs.passed_and_done_inputs_return")

func TestLean_Witnesses_DoneInputs_w1_revokes_its_done_input(t *testing.T) {
	witnessesDoneInputs.Check(t, "Workflow.Witnesses.DoneInputs.w1_revokes_its_done_input")
}

func TestLean_Witnesses_DoneInputs_w2_revokes_both_done_inputs(t *testing.T) {
	witnessesDoneInputs.Check(t, "Workflow.Witnesses.DoneInputs.w2_revokes_both_done_inputs")
}

func TestLean_Witnesses_DoneInputs_passed_and_done_inputs_return(t *testing.T) {
	witnessesDoneInputs.Check(t, "Workflow.Witnesses.DoneInputs.passed_and_done_inputs_return")
}

var revokeRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.RevokeRules",
	"Workflow.RevokeRules.revocable_iff",
	"Workflow.RevokeRules.returnAttested_claims",
	"Workflow.RevokeRules.no_rerun_at_failing_head",
	"Workflow.RevokeRules.onMain_refused",
	"Workflow.RevokeRules.doneState_passed",
	"Workflow.RevokeRules.returnedInput_running",
	"Workflow.RevokeRules.entry_keeps",
	"Workflow.RevokeRules.entry_others",
	"Workflow.RevokeRules.settle_keeps_pass",
	"Workflow.RevokeRules.Started.not_revocable",
	"Workflow.RevokeRules.Started.owed",
	"Workflow.RevokeRules.retroHold_held",
	"Workflow.RevokeRules.entry_owedAt_other",
	"Workflow.RevokeRules.entry_started",
	"Workflow.RevokeRules.waitAttestation_owed",
	"Workflow.RevokeRules.revokeInv_base",
	"Workflow.RevokeRules.revokeInv_step",
	"Workflow.RevokeRules.returnAttested_meets",
	"Workflow.RevokeRules.revoke_meets_wait",
	"Workflow.RevokeRules.contract_of_eq",
	"Workflow.RevokeRules.contract_of_set",
	"Workflow.RevokeRules.contract_failBase")

func TestLean_RevokeRules_revocable_iff(t *testing.T) {
	revokeRules.Check(t, "Workflow.RevokeRules.revocable_iff")
}

func TestLean_RevokeRules_returnAttested_claims(t *testing.T) {
	revokeRules.Check(t, "Workflow.RevokeRules.returnAttested_claims")
}

func TestLean_RevokeRules_no_rerun_at_failing_head(t *testing.T) {
	revokeRules.Check(t, "Workflow.RevokeRules.no_rerun_at_failing_head")
}

func TestLean_RevokeRules_onMain_refused(t *testing.T) {
	revokeRules.Check(t, "Workflow.RevokeRules.onMain_refused")
}

func TestLean_RevokeRules_doneState_passed(t *testing.T) {
	revokeRules.Check(t, "Workflow.RevokeRules.doneState_passed")
}

func TestLean_RevokeRules_returnedInput_running(t *testing.T) {
	revokeRules.Check(t, "Workflow.RevokeRules.returnedInput_running")
}

func TestLean_RevokeRules_entry_keeps(t *testing.T) {
	revokeRules.Check(t, "Workflow.RevokeRules.entry_keeps")
}

func TestLean_RevokeRules_entry_others(t *testing.T) {
	revokeRules.Check(t, "Workflow.RevokeRules.entry_others")
}

func TestLean_RevokeRules_settle_keeps_pass(t *testing.T) {
	revokeRules.Check(t, "Workflow.RevokeRules.settle_keeps_pass")
}

func TestLean_RevokeRules_Started_not_revocable(t *testing.T) {
	revokeRules.Check(t, "Workflow.RevokeRules.Started.not_revocable")
}

func TestLean_RevokeRules_Started_owed(t *testing.T) {
	revokeRules.Check(t, "Workflow.RevokeRules.Started.owed")
}

func TestLean_RevokeRules_retroHold_held(t *testing.T) {
	revokeRules.Check(t, "Workflow.RevokeRules.retroHold_held")
}

func TestLean_RevokeRules_entry_owedAt_other(t *testing.T) {
	revokeRules.Check(t, "Workflow.RevokeRules.entry_owedAt_other")
}

func TestLean_RevokeRules_entry_started(t *testing.T) {
	revokeRules.Check(t, "Workflow.RevokeRules.entry_started")
}

func TestLean_RevokeRules_waitAttestation_owed(t *testing.T) {
	revokeRules.Check(t, "Workflow.RevokeRules.waitAttestation_owed")
}

func TestLean_RevokeRules_revokeInv_base(t *testing.T) {
	revokeRules.Check(t, "Workflow.RevokeRules.revokeInv_base")
}

func TestLean_RevokeRules_revokeInv_step(t *testing.T) {
	revokeRules.Check(t, "Workflow.RevokeRules.revokeInv_step")
}

func TestLean_RevokeRules_returnAttested_meets(t *testing.T) {
	revokeRules.Check(t, "Workflow.RevokeRules.returnAttested_meets")
}

func TestLean_RevokeRules_revoke_meets_wait(t *testing.T) {
	revokeRules.Check(t, "Workflow.RevokeRules.revoke_meets_wait")
}

func TestLean_RevokeRules_contract_of_eq(t *testing.T) {
	revokeRules.Check(t, "Workflow.RevokeRules.contract_of_eq")
}

func TestLean_RevokeRules_contract_of_set(t *testing.T) {
	revokeRules.Check(t, "Workflow.RevokeRules.contract_of_set")
}

func TestLean_RevokeRules_contract_failBase(t *testing.T) {
	revokeRules.Check(t, "Workflow.RevokeRules.contract_failBase")
}

var faultsRevokeWaitKeepsOwed = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RevokeWaitKeepsOwed",
	"Workflow.Faults.RevokeWaitKeepsOwed.copy_withdraws",
	"Workflow.Faults.RevokeWaitKeepsOwed.base_facts",
	"Workflow.Faults.RevokeWaitKeepsOwed.fires",
	"Workflow.Faults.RevokeWaitKeepsOwed.refutes",
	"Workflow.Faults.RevokeWaitKeepsOwed.control",
	"Workflow.Faults.RevokeWaitKeepsOwed.control_here")

func TestLean_Faults_RevokeWaitKeepsOwed_copy_withdraws(t *testing.T) {
	faultsRevokeWaitKeepsOwed.Check(t, "Workflow.Faults.RevokeWaitKeepsOwed.copy_withdraws")
}

func TestLean_Faults_RevokeWaitKeepsOwed_base_facts(t *testing.T) {
	faultsRevokeWaitKeepsOwed.Check(t, "Workflow.Faults.RevokeWaitKeepsOwed.base_facts")
}

func TestLean_Faults_RevokeWaitKeepsOwed_fires(t *testing.T) {
	faultsRevokeWaitKeepsOwed.Check(t, "Workflow.Faults.RevokeWaitKeepsOwed.fires")
}

func TestLean_Faults_RevokeWaitKeepsOwed_refutes(t *testing.T) {
	faultsRevokeWaitKeepsOwed.Check(t, "Workflow.Faults.RevokeWaitKeepsOwed.refutes")
}

func TestLean_Faults_RevokeWaitKeepsOwed_control(t *testing.T) {
	faultsRevokeWaitKeepsOwed.Check(t, "Workflow.Faults.RevokeWaitKeepsOwed.control")
}

func TestLean_Faults_RevokeWaitKeepsOwed_control_here(t *testing.T) {
	faultsRevokeWaitKeepsOwed.Check(t, "Workflow.Faults.RevokeWaitKeepsOwed.control_here")
}

var witnessesRevokeInputs = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.RevokeInputs",
	"Workflow.Witnesses.RevokeInputs.done_input_revoked",
	"Workflow.Witnesses.RevokeInputs.verifying_input_held",
	"Workflow.Witnesses.RevokeInputs.on_main_input_skipped",
	"Workflow.Witnesses.RevokeInputs.all_on_main_refused",
	"Workflow.Witnesses.RevokeInputs.all_on_main_refused_rule",
	"Workflow.Witnesses.RevokeInputs.done_again_through_finishAttested")

func TestLean_Witnesses_RevokeInputs_done_input_revoked(t *testing.T) {
	witnessesRevokeInputs.Check(t, "Workflow.Witnesses.RevokeInputs.done_input_revoked")
}

func TestLean_Witnesses_RevokeInputs_verifying_input_held(t *testing.T) {
	witnessesRevokeInputs.Check(t, "Workflow.Witnesses.RevokeInputs.verifying_input_held")
}

func TestLean_Witnesses_RevokeInputs_on_main_input_skipped(t *testing.T) {
	witnessesRevokeInputs.Check(t, "Workflow.Witnesses.RevokeInputs.on_main_input_skipped")
}

func TestLean_Witnesses_RevokeInputs_all_on_main_refused(t *testing.T) {
	witnessesRevokeInputs.Check(t, "Workflow.Witnesses.RevokeInputs.all_on_main_refused")
}

func TestLean_Witnesses_RevokeInputs_all_on_main_refused_rule(t *testing.T) {
	witnessesRevokeInputs.Check(t, "Workflow.Witnesses.RevokeInputs.all_on_main_refused_rule")
}

func TestLean_Witnesses_RevokeInputs_done_again_through_finishAttested(t *testing.T) {
	witnessesRevokeInputs.Check(t, "Workflow.Witnesses.RevokeInputs.done_again_through_finishAttested")
}

var witnessesReviewHold = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.ReviewHold",
	"Workflow.Witnesses.ReviewHold.rejection_holds_passed_input",
	"Workflow.Witnesses.ReviewHold.rejection_returns_without_verifier",
	"Workflow.Witnesses.ReviewHold.held_reviewer_does_not_decide",
	"Workflow.Witnesses.ReviewHold.held_reviewer_does_not_settle",
	"Workflow.Witnesses.ReviewHold.unheld_reviewer_settles")

func TestLean_Witnesses_ReviewHold_rejection_holds_passed_input(t *testing.T) {
	witnessesReviewHold.Check(t, "Workflow.Witnesses.ReviewHold.rejection_holds_passed_input")
}

func TestLean_Witnesses_ReviewHold_rejection_returns_without_verifier(t *testing.T) {
	witnessesReviewHold.Check(t, "Workflow.Witnesses.ReviewHold.rejection_returns_without_verifier")
}

func TestLean_Witnesses_ReviewHold_held_reviewer_does_not_decide(t *testing.T) {
	witnessesReviewHold.Check(t, "Workflow.Witnesses.ReviewHold.held_reviewer_does_not_decide")
}

func TestLean_Witnesses_ReviewHold_held_reviewer_does_not_settle(t *testing.T) {
	witnessesReviewHold.Check(t, "Workflow.Witnesses.ReviewHold.held_reviewer_does_not_settle")
}

func TestLean_Witnesses_ReviewHold_unheld_reviewer_settles(t *testing.T) {
	witnessesReviewHold.Check(t, "Workflow.Witnesses.ReviewHold.unheld_reviewer_settles")
}

var faultsRevokeLoop = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RevokeLoop",
	"Workflow.Faults.RevokeLoop.loop_differs",
	"Workflow.Faults.RevokeLoop.refutes",
	"Workflow.Faults.RevokeLoop.refutes_rule")

func TestLean_Faults_RevokeLoop_loop_differs(t *testing.T) {
	faultsRevokeLoop.Check(t, "Workflow.Faults.RevokeLoop.loop_differs")
}

func TestLean_Faults_RevokeLoop_refutes(t *testing.T) {
	faultsRevokeLoop.Check(t, "Workflow.Faults.RevokeLoop.refutes")
}

func TestLean_Faults_RevokeLoop_refutes_rule(t *testing.T) {
	faultsRevokeLoop.Check(t, "Workflow.Faults.RevokeLoop.refutes_rule")
}

var faultsRevokeOnMain = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RevokeOnMain",
	"Workflow.Faults.RevokeOnMain.skip_differs",
	"Workflow.Faults.RevokeOnMain.refutes",
	"Workflow.Faults.RevokeOnMain.refutes_rule")

func TestLean_Faults_RevokeOnMain_skip_differs(t *testing.T) {
	faultsRevokeOnMain.Check(t, "Workflow.Faults.RevokeOnMain.skip_differs")
}

func TestLean_Faults_RevokeOnMain_refutes(t *testing.T) {
	faultsRevokeOnMain.Check(t, "Workflow.Faults.RevokeOnMain.refutes")
}

func TestLean_Faults_RevokeOnMain_refutes_rule(t *testing.T) {
	faultsRevokeOnMain.Check(t, "Workflow.Faults.RevokeOnMain.refutes_rule")
}

var faultsOnMainRefusalSpends = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.OnMainRefusalSpends",
	"Workflow.Faults.OnMainRefusalSpends.spend_differs",
	"Workflow.Faults.OnMainRefusalSpends.refutes",
	"Workflow.Faults.OnMainRefusalSpends.refutes_rule")

func TestLean_Faults_OnMainRefusalSpends_spend_differs(t *testing.T) {
	faultsOnMainRefusalSpends.Check(t, "Workflow.Faults.OnMainRefusalSpends.spend_differs")
}

func TestLean_Faults_OnMainRefusalSpends_refutes(t *testing.T) {
	faultsOnMainRefusalSpends.Check(t, "Workflow.Faults.OnMainRefusalSpends.refutes")
}

func TestLean_Faults_OnMainRefusalSpends_refutes_rule(t *testing.T) {
	faultsOnMainRefusalSpends.Check(t, "Workflow.Faults.OnMainRefusalSpends.refutes_rule")
}

var doneOnly = leanlink.NewTheorems("../../lean", "Cores.Workflow.DoneOnly",
	"Workflow.DoneOnly.attested_of_taskAttested",
	"Workflow.DoneOnly.attested_congr")

func TestLean_DoneOnly_attested_of_taskAttested(t *testing.T) {
	doneOnly.Check(t, "Workflow.DoneOnly.attested_of_taskAttested")
}

func TestLean_DoneOnly_attested_congr(t *testing.T) {
	doneOnly.Check(t, "Workflow.DoneOnly.attested_congr")
}

var doneOnlyWalk = leanlink.NewTheorems("../../lean", "Cores.Workflow.DoneOnlyWalk",
	"Workflow.KeepsDone.finishPass",
	"Workflow.KeepsDone.settleAttestations")

func TestLean_DoneOnlyWalk_KeepsDone_finishPass(t *testing.T) {
	doneOnlyWalk.Check(t, "Workflow.KeepsDone.finishPass")
}

func TestLean_DoneOnlyWalk_KeepsDone_settleAttestations(t *testing.T) {
	doneOnlyWalk.Check(t, "Workflow.KeepsDone.settleAttestations")
}

var doneOnlyStep = leanlink.NewTheorems("../../lean", "Cores.Workflow.DoneOnlyStep",
	"Workflow.done_only_through_attestation",
	"Workflow.done_only_through_attestation_coverage")

func TestLean_DoneOnlyStep_done_only_through_attestation(t *testing.T) {
	doneOnlyStep.Check(t, "Workflow.done_only_through_attestation")
}

func TestLean_DoneOnlyStep_done_only_through_attestation_coverage(t *testing.T) {
	doneOnlyStep.Check(t, "Workflow.done_only_through_attestation_coverage")
}

var faultsDoneByPass = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.DoneByPass",
	"Workflow.Faults.DoneByPass.marks_differs",
	"Workflow.Faults.DoneByPass.refutes")

func TestLean_Faults_DoneByPass_marks_differs(t *testing.T) {
	faultsDoneByPass.Check(t, "Workflow.Faults.DoneByPass.marks_differs")
}

func TestLean_Faults_DoneByPass_refutes(t *testing.T) {
	faultsDoneByPass.Check(t, "Workflow.Faults.DoneByPass.refutes")
}

var ownHeadRead = leanlink.NewTheorems("../../lean", "Cores.Workflow.OwnHeadRead",
	"Workflow.OwnHeadRead.readFound_of_complete",
	"Workflow.OwnHeadRead.finishAttested_reads_own_head",
	"Workflow.OwnHeadRead.gate_opens_on_own_head_read",
	"Workflow.OwnHeadRead.finishAttested_reads_own_head_coverage")

func TestLean_OwnHeadRead_readFound_of_complete(t *testing.T) {
	ownHeadRead.Check(t, "Workflow.OwnHeadRead.readFound_of_complete")
}

func TestLean_OwnHeadRead_finishAttested_reads_own_head(t *testing.T) {
	ownHeadRead.Check(t, "Workflow.OwnHeadRead.finishAttested_reads_own_head")
}

func TestLean_OwnHeadRead_gate_opens_on_own_head_read(t *testing.T) {
	ownHeadRead.Check(t, "Workflow.OwnHeadRead.gate_opens_on_own_head_read")
}

func TestLean_OwnHeadRead_finishAttested_reads_own_head_coverage(t *testing.T) {
	ownHeadRead.Check(t, "Workflow.OwnHeadRead.finishAttested_reads_own_head_coverage")
}

var witnessesOwnHeadRead = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.OwnHeadRead",
	"Workflow.Witnesses.OwnHeadRead.merged_head_is_read",
	"Workflow.Witnesses.OwnHeadRead.read_lacking_input_keeps_passed",
	"Workflow.Witnesses.OwnHeadRead.read_holding_input_finishes",
	"Workflow.Witnesses.OwnHeadRead.open_head_unread_is_read",
	"Workflow.Witnesses.OwnHeadRead.merge_gate_waits_for_read",
	"Workflow.Witnesses.OwnHeadRead.read_lacking_input_returns",
	"Workflow.Witnesses.OwnHeadRead.merged_outside_holds_no_dependent",
	"Workflow.Witnesses.OwnHeadRead.merge_gate_lacking_returns")

func TestLean_Witnesses_OwnHeadRead_merged_head_is_read(t *testing.T) {
	witnessesOwnHeadRead.Check(t, "Workflow.Witnesses.OwnHeadRead.merged_head_is_read")
}

func TestLean_Witnesses_OwnHeadRead_read_lacking_input_keeps_passed(t *testing.T) {
	witnessesOwnHeadRead.Check(t, "Workflow.Witnesses.OwnHeadRead.read_lacking_input_keeps_passed")
}

func TestLean_Witnesses_OwnHeadRead_read_holding_input_finishes(t *testing.T) {
	witnessesOwnHeadRead.Check(t, "Workflow.Witnesses.OwnHeadRead.read_holding_input_finishes")
}

func TestLean_Witnesses_OwnHeadRead_open_head_unread_is_read(t *testing.T) {
	witnessesOwnHeadRead.Check(t, "Workflow.Witnesses.OwnHeadRead.open_head_unread_is_read")
}

func TestLean_Witnesses_OwnHeadRead_merge_gate_waits_for_read(t *testing.T) {
	witnessesOwnHeadRead.Check(t, "Workflow.Witnesses.OwnHeadRead.merge_gate_waits_for_read")
}

func TestLean_Witnesses_OwnHeadRead_read_lacking_input_returns(t *testing.T) {
	witnessesOwnHeadRead.Check(t, "Workflow.Witnesses.OwnHeadRead.read_lacking_input_returns")
}

func TestLean_Witnesses_OwnHeadRead_merged_outside_holds_no_dependent(t *testing.T) {
	witnessesOwnHeadRead.Check(t, "Workflow.Witnesses.OwnHeadRead.merged_outside_holds_no_dependent")
}

func TestLean_Witnesses_OwnHeadRead_merge_gate_lacking_returns(t *testing.T) {
	witnessesOwnHeadRead.Check(t, "Workflow.Witnesses.OwnHeadRead.merge_gate_lacking_returns")
}

var faultsMergedHeadProves = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.MergedHeadProves",
	"Workflow.Faults.MergedHeadProves.control",
	"Workflow.Faults.MergedHeadProves.refutes")

func TestLean_Faults_MergedHeadProves_control(t *testing.T) {
	faultsMergedHeadProves.Check(t, "Workflow.Faults.MergedHeadProves.control")
}

func TestLean_Faults_MergedHeadProves_refutes(t *testing.T) {
	faultsMergedHeadProves.Check(t, "Workflow.Faults.MergedHeadProves.refutes")
}

var lackingRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.LackingRules",
	"Workflow.LackingRules.returnLacking_spec",
	"Workflow.LackingRules.returnLacking_returns",
	"Workflow.LackingRules.returnLacking_holds",
	"Workflow.LackingRules.rejoinAttester_records",
	"Workflow.LackingRules.gate_shut_on_lacking",
	"Workflow.LackingRules.inputsDone_holds_no_dependent",
	"Workflow.LackingRules.merged_outside_stands")

func TestLean_LackingRules_returnLacking_spec(t *testing.T) {
	lackingRules.Check(t, "Workflow.LackingRules.returnLacking_spec")
}

func TestLean_LackingRules_returnLacking_returns(t *testing.T) {
	lackingRules.Check(t, "Workflow.LackingRules.returnLacking_returns")
}

func TestLean_LackingRules_returnLacking_holds(t *testing.T) {
	lackingRules.Check(t, "Workflow.LackingRules.returnLacking_holds")
}

func TestLean_LackingRules_rejoinAttester_records(t *testing.T) {
	lackingRules.Check(t, "Workflow.LackingRules.rejoinAttester_records")
}

func TestLean_LackingRules_gate_shut_on_lacking(t *testing.T) {
	lackingRules.Check(t, "Workflow.LackingRules.gate_shut_on_lacking")
}

func TestLean_LackingRules_inputsDone_holds_no_dependent(t *testing.T) {
	lackingRules.Check(t, "Workflow.LackingRules.inputsDone_holds_no_dependent")
}

func TestLean_LackingRules_merged_outside_stands(t *testing.T) {
	lackingRules.Check(t, "Workflow.LackingRules.merged_outside_stands")
}

var faultsLackingWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.LackingWaits",
	"Workflow.Faults.LackingWaits.control",
	"Workflow.Faults.LackingWaits.refutes")

func TestLean_Faults_LackingWaits_control(t *testing.T) {
	faultsLackingWaits.Check(t, "Workflow.Faults.LackingWaits.control")
}

func TestLean_Faults_LackingWaits_refutes(t *testing.T) {
	faultsLackingWaits.Check(t, "Workflow.Faults.LackingWaits.refutes")
}

var faultsGateWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.GateWaits",
	"Workflow.Faults.GateWaits.control",
	"Workflow.Faults.GateWaits.refutes")

func TestLean_Faults_GateWaits_control(t *testing.T) {
	faultsGateWaits.Check(t, "Workflow.Faults.GateWaits.control")
}

func TestLean_Faults_GateWaits_refutes(t *testing.T) {
	faultsGateWaits.Check(t, "Workflow.Faults.GateWaits.refutes")
}

var faultsHeldWithoutWait = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.HeldWithoutWait",
	"Workflow.Faults.HeldWithoutWait.control_pass",
	"Workflow.Faults.HeldWithoutWait.refutes_pass",
	"Workflow.Faults.HeldWithoutWait.control_rejoin",
	"Workflow.Faults.HeldWithoutWait.refutes_rejoin")

func TestLean_Faults_HeldWithoutWait_control_pass(t *testing.T) {
	faultsHeldWithoutWait.Check(t, "Workflow.Faults.HeldWithoutWait.control_pass")
}

func TestLean_Faults_HeldWithoutWait_refutes_pass(t *testing.T) {
	faultsHeldWithoutWait.Check(t, "Workflow.Faults.HeldWithoutWait.refutes_pass")
}

func TestLean_Faults_HeldWithoutWait_control_rejoin(t *testing.T) {
	faultsHeldWithoutWait.Check(t, "Workflow.Faults.HeldWithoutWait.control_rejoin")
}

func TestLean_Faults_HeldWithoutWait_refutes_rejoin(t *testing.T) {
	faultsHeldWithoutWait.Check(t, "Workflow.Faults.HeldWithoutWait.refutes_rejoin")
}

var faultsReleaseForgotten = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReleaseForgotten",
	"Workflow.Faults.ReleaseForgotten.control",
	"Workflow.Faults.ReleaseForgotten.refutes")

func TestLean_Faults_ReleaseForgotten_control(t *testing.T) {
	faultsReleaseForgotten.Check(t, "Workflow.Faults.ReleaseForgotten.control")
}

func TestLean_Faults_ReleaseForgotten_refutes(t *testing.T) {
	faultsReleaseForgotten.Check(t, "Workflow.Faults.ReleaseForgotten.refutes")
}

var faultsFinishDoneUnpassed = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.FinishDoneUnpassed",
	"Workflow.Faults.FinishDoneUnpassed.control",
	"Workflow.Faults.FinishDoneUnpassed.refutes")

func TestLean_Faults_FinishDoneUnpassed_control(t *testing.T) {
	faultsFinishDoneUnpassed.Check(t, "Workflow.Faults.FinishDoneUnpassed.control")
}

func TestLean_Faults_FinishDoneUnpassed_refutes(t *testing.T) {
	faultsFinishDoneUnpassed.Check(t, "Workflow.Faults.FinishDoneUnpassed.refutes")
}

var faultsPassLosesWitness = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.PassLosesWitness",
	"Workflow.Faults.PassLosesWitness.control",
	"Workflow.Faults.PassLosesWitness.refutes")

func TestLean_Faults_PassLosesWitness_control(t *testing.T) {
	faultsPassLosesWitness.Check(t, "Workflow.Faults.PassLosesWitness.control")
}

func TestLean_Faults_PassLosesWitness_refutes(t *testing.T) {
	faultsPassLosesWitness.Check(t, "Workflow.Faults.PassLosesWitness.refutes")
}

var faultsOnMainHolds = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.OnMainHolds",
	"Workflow.Faults.OnMainHolds.control",
	"Workflow.Faults.OnMainHolds.refutes")

func TestLean_Faults_OnMainHolds_control(t *testing.T) {
	faultsOnMainHolds.Check(t, "Workflow.Faults.OnMainHolds.control")
}

func TestLean_Faults_OnMainHolds_refutes(t *testing.T) {
	faultsOnMainHolds.Check(t, "Workflow.Faults.OnMainHolds.refutes")
}

var mergedGate = leanlink.NewTheorems("../../lean", "Cores.Workflow.MergedGate",
	"Workflow.MergedGate.mergeAttested_stands",
	"Workflow.MergedGate.gate_frame",
	"Workflow.MergedGate.merged_never_waits",
	"Workflow.MergedGate.merged_gate_takes_merge",
	"Workflow.MergedGate.revocable_false_of_standsOnMain",
	"Workflow.MergedGate.revoke_skips_merged")

func TestLean_MergedGate_mergeAttested_stands(t *testing.T) {
	mergedGate.Check(t, "Workflow.MergedGate.mergeAttested_stands")
}

func TestLean_MergedGate_gate_frame(t *testing.T) {
	mergedGate.Check(t, "Workflow.MergedGate.gate_frame")
}

func TestLean_MergedGate_merged_never_waits(t *testing.T) {
	mergedGate.Check(t, "Workflow.MergedGate.merged_never_waits")
}

func TestLean_MergedGate_merged_gate_takes_merge(t *testing.T) {
	mergedGate.Check(t, "Workflow.MergedGate.merged_gate_takes_merge")
}

func TestLean_MergedGate_revocable_false_of_standsOnMain(t *testing.T) {
	mergedGate.Check(t, "Workflow.MergedGate.revocable_false_of_standsOnMain")
}

func TestLean_MergedGate_revoke_skips_merged(t *testing.T) {
	mergedGate.Check(t, "Workflow.MergedGate.revoke_skips_merged")
}

var mergesOfMain = leanlink.NewTheorems("../../lean", "Cores.Workflow.MergesOfMain",
	"Workflow.MergesOfMain.carriedTo_iff",
	"Workflow.MergesOfMain.gate_reads_rule",
	"Workflow.MergesOfMain.gate_carries",
	"Workflow.MergesOfMain.moved_gate_shut",
	"Workflow.MergesOfMain.moved_returns",
	"Workflow.MergesOfMain.passed_carried_done",
	"Workflow.MergesOfMain.passed_moved_returns",
	"Workflow.MergesOfMain.passed_unanswered_asks",
	"Workflow.MergesOfMain.review_carried_moves",
	"Workflow.MergesOfMain.review_moved_rejoins",
	"Workflow.MergesOfMain.review_unanswered_asks")

func TestLean_MergesOfMain_carriedTo_iff(t *testing.T) {
	mergesOfMain.Check(t, "Workflow.MergesOfMain.carriedTo_iff")
}

func TestLean_MergesOfMain_gate_reads_rule(t *testing.T) {
	mergesOfMain.Check(t, "Workflow.MergesOfMain.gate_reads_rule")
}

func TestLean_MergesOfMain_gate_carries(t *testing.T) {
	mergesOfMain.Check(t, "Workflow.MergesOfMain.gate_carries")
}

func TestLean_MergesOfMain_moved_gate_shut(t *testing.T) {
	mergesOfMain.Check(t, "Workflow.MergesOfMain.moved_gate_shut")
}

func TestLean_MergesOfMain_moved_returns(t *testing.T) {
	mergesOfMain.Check(t, "Workflow.MergesOfMain.moved_returns")
}

func TestLean_MergesOfMain_passed_carried_done(t *testing.T) {
	mergesOfMain.Check(t, "Workflow.MergesOfMain.passed_carried_done")
}

func TestLean_MergesOfMain_passed_moved_returns(t *testing.T) {
	mergesOfMain.Check(t, "Workflow.MergesOfMain.passed_moved_returns")
}

func TestLean_MergesOfMain_passed_unanswered_asks(t *testing.T) {
	mergesOfMain.Check(t, "Workflow.MergesOfMain.passed_unanswered_asks")
}

func TestLean_MergesOfMain_review_carried_moves(t *testing.T) {
	mergesOfMain.Check(t, "Workflow.MergesOfMain.review_carried_moves")
}

func TestLean_MergesOfMain_review_moved_rejoins(t *testing.T) {
	mergesOfMain.Check(t, "Workflow.MergesOfMain.review_moved_rejoins")
}

func TestLean_MergesOfMain_review_unanswered_asks(t *testing.T) {
	mergesOfMain.Check(t, "Workflow.MergesOfMain.review_unanswered_asks")
}

var faultsMergeOfMainWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.MergeOfMainWaits",
	"Workflow.Faults.MergeOfMainWaits.control",
	"Workflow.Faults.MergeOfMainWaits.refutes")

func TestLean_Faults_MergeOfMainWaits_control(t *testing.T) {
	faultsMergeOfMainWaits.Check(t, "Workflow.Faults.MergeOfMainWaits.control")
}

func TestLean_Faults_MergeOfMainWaits_refutes(t *testing.T) {
	faultsMergeOfMainWaits.Check(t, "Workflow.Faults.MergeOfMainWaits.refutes")
}

var witnessesMergedGate = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.MergedGate",
	"Workflow.Witnesses.MergedGate.merged_lacking_moves",
	"Workflow.Witnesses.MergedGate.merged_holding_moves",
	"Workflow.Witnesses.MergedGate.open_lacking_returns",
	"Workflow.Witnesses.MergedGate.issue_base_lacking_returns",
	"Workflow.Witnesses.MergedGate.merged_unread_moves",
	"Workflow.Witnesses.MergedGate.issue_base_passed_returns")

func TestLean_Witnesses_MergedGate_merged_lacking_moves(t *testing.T) {
	witnessesMergedGate.Check(t, "Workflow.Witnesses.MergedGate.merged_lacking_moves")
}

func TestLean_Witnesses_MergedGate_merged_holding_moves(t *testing.T) {
	witnessesMergedGate.Check(t, "Workflow.Witnesses.MergedGate.merged_holding_moves")
}

func TestLean_Witnesses_MergedGate_open_lacking_returns(t *testing.T) {
	witnessesMergedGate.Check(t, "Workflow.Witnesses.MergedGate.open_lacking_returns")
}

func TestLean_Witnesses_MergedGate_issue_base_lacking_returns(t *testing.T) {
	witnessesMergedGate.Check(t, "Workflow.Witnesses.MergedGate.issue_base_lacking_returns")
}

func TestLean_Witnesses_MergedGate_merged_unread_moves(t *testing.T) {
	witnessesMergedGate.Check(t, "Workflow.Witnesses.MergedGate.merged_unread_moves")
}

func TestLean_Witnesses_MergedGate_issue_base_passed_returns(t *testing.T) {
	witnessesMergedGate.Check(t, "Workflow.Witnesses.MergedGate.issue_base_passed_returns")
}

var faultsMergedGateWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.MergedGateWaits",
	"Workflow.Faults.MergedGateWaits.control",
	"Workflow.Faults.MergedGateWaits.refutes")

func TestLean_Faults_MergedGateWaits_control(t *testing.T) {
	faultsMergedGateWaits.Check(t, "Workflow.Faults.MergedGateWaits.control")
}

func TestLean_Faults_MergedGateWaits_refutes(t *testing.T) {
	faultsMergedGateWaits.Check(t, "Workflow.Faults.MergedGateWaits.refutes")
}

var witnessesMergedGateUnloaded = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.MergedGateUnloaded",
	"Workflow.Witnesses.MergedGateUnloaded.unloaded_takes_merge",
	"Workflow.Witnesses.MergedGateUnloaded.control")

func TestLean_Witnesses_MergedGateUnloaded_unloaded_takes_merge(t *testing.T) {
	witnessesMergedGateUnloaded.Check(t, "Workflow.Witnesses.MergedGateUnloaded.unloaded_takes_merge")
}

func TestLean_Witnesses_MergedGateUnloaded_control(t *testing.T) {
	witnessesMergedGateUnloaded.Check(t, "Workflow.Witnesses.MergedGateUnloaded.control")
}

var unreadRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.UnreadRules",
	"Workflow.UnreadRules.unread_returns",
	"Workflow.UnreadRules.gate_unread_returns",
	"Workflow.UnreadRules.attester_unread_rejoins",
	"Workflow.UnreadRules.returnsLacking_iff",
	"Workflow.UnreadRules.cases_disjoint",
	"Workflow.UnreadRules.returnLacking_frame",
	"Workflow.UnreadRules.merged_unread_stands",
	"Workflow.UnreadRules.gate_attester_unread_rejoins")

func TestLean_UnreadRules_unread_returns(t *testing.T) {
	unreadRules.Check(t, "Workflow.UnreadRules.unread_returns")
}

func TestLean_UnreadRules_gate_unread_returns(t *testing.T) {
	unreadRules.Check(t, "Workflow.UnreadRules.gate_unread_returns")
}

func TestLean_UnreadRules_attester_unread_rejoins(t *testing.T) {
	unreadRules.Check(t, "Workflow.UnreadRules.attester_unread_rejoins")
}

func TestLean_UnreadRules_returnsLacking_iff(t *testing.T) {
	unreadRules.Check(t, "Workflow.UnreadRules.returnsLacking_iff")
}

func TestLean_UnreadRules_cases_disjoint(t *testing.T) {
	unreadRules.Check(t, "Workflow.UnreadRules.cases_disjoint")
}

func TestLean_UnreadRules_returnLacking_frame(t *testing.T) {
	unreadRules.Check(t, "Workflow.UnreadRules.returnLacking_frame")
}

func TestLean_UnreadRules_merged_unread_stands(t *testing.T) {
	unreadRules.Check(t, "Workflow.UnreadRules.merged_unread_stands")
}

func TestLean_UnreadRules_gate_attester_unread_rejoins(t *testing.T) {
	unreadRules.Check(t, "Workflow.UnreadRules.gate_attester_unread_rejoins")
}

var witnessesUnreadReturn = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.UnreadReturn",
	"Workflow.Witnesses.UnreadReturn.no_run_returns",
	"Workflow.Witnesses.UnreadReturn.run_complete_read_finishes",
	"Workflow.Witnesses.UnreadReturn.merged_no_run_stands",
	"Workflow.Witnesses.UnreadReturn.no_run_input_running_waits",
	"Workflow.Witnesses.UnreadReturn.gate_no_run_returns",
	"Workflow.Witnesses.UnreadReturn.gate_run_unread_is_read",
	"Workflow.Witnesses.UnreadReturn.attester_no_run_rejoins",
	"Workflow.Witnesses.UnreadReturn.attester_run_is_read")

func TestLean_Witnesses_UnreadReturn_no_run_returns(t *testing.T) {
	witnessesUnreadReturn.Check(t, "Workflow.Witnesses.UnreadReturn.no_run_returns")
}

func TestLean_Witnesses_UnreadReturn_run_complete_read_finishes(t *testing.T) {
	witnessesUnreadReturn.Check(t, "Workflow.Witnesses.UnreadReturn.run_complete_read_finishes")
}

func TestLean_Witnesses_UnreadReturn_merged_no_run_stands(t *testing.T) {
	witnessesUnreadReturn.Check(t, "Workflow.Witnesses.UnreadReturn.merged_no_run_stands")
}

func TestLean_Witnesses_UnreadReturn_no_run_input_running_waits(t *testing.T) {
	witnessesUnreadReturn.Check(t, "Workflow.Witnesses.UnreadReturn.no_run_input_running_waits")
}

func TestLean_Witnesses_UnreadReturn_gate_no_run_returns(t *testing.T) {
	witnessesUnreadReturn.Check(t, "Workflow.Witnesses.UnreadReturn.gate_no_run_returns")
}

func TestLean_Witnesses_UnreadReturn_gate_run_unread_is_read(t *testing.T) {
	witnessesUnreadReturn.Check(t, "Workflow.Witnesses.UnreadReturn.gate_run_unread_is_read")
}

func TestLean_Witnesses_UnreadReturn_attester_no_run_rejoins(t *testing.T) {
	witnessesUnreadReturn.Check(t, "Workflow.Witnesses.UnreadReturn.attester_no_run_rejoins")
}

func TestLean_Witnesses_UnreadReturn_attester_run_is_read(t *testing.T) {
	witnessesUnreadReturn.Check(t, "Workflow.Witnesses.UnreadReturn.attester_run_is_read")
}

var entryZeroRuns = leanlink.NewTheorems("../../lean", "Cores.Workflow.EntryZeroRuns",
	"Workflow.EntryZeroRuns.latestRunAt_ran",
	"Workflow.EntryZeroRuns.unreadable_of_run",
	"Workflow.EntryZeroRuns.entryRun_entry_zero",
	"Workflow.EntryZeroRuns.entryRun_later")

func TestLean_EntryZeroRuns_latestRunAt_ran(t *testing.T) {
	entryZeroRuns.Check(t, "Workflow.EntryZeroRuns.latestRunAt_ran")
}

func TestLean_EntryZeroRuns_unreadable_of_run(t *testing.T) {
	entryZeroRuns.Check(t, "Workflow.EntryZeroRuns.unreadable_of_run")
}

func TestLean_EntryZeroRuns_entryRun_entry_zero(t *testing.T) {
	entryZeroRuns.Check(t, "Workflow.EntryZeroRuns.entryRun_entry_zero")
}

func TestLean_EntryZeroRuns_entryRun_later(t *testing.T) {
	entryZeroRuns.Check(t, "Workflow.EntryZeroRuns.entryRun_later")
}

var witnessesEntryZeroRuns = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.EntryZeroRuns",
	"Workflow.Witnesses.EntryZeroRuns.entry_zero_only_run_is_read",
	"Workflow.Witnesses.EntryZeroRuns.entry_zero_later_run_is_current",
	"Workflow.Witnesses.EntryZeroRuns.two_entry_zero_runs_excluded",
	"Workflow.Witnesses.EntryZeroRuns.entry_zero_off_its_task_place",
	"Workflow.Witnesses.EntryZeroRuns.settle_start_entry_zero_withdraws_nothing",
	"Workflow.Witnesses.EntryZeroRuns.stale_entry_beside_entry_zero_taken")

func TestLean_Witnesses_EntryZeroRuns_entry_zero_only_run_is_read(t *testing.T) {
	witnessesEntryZeroRuns.Check(t, "Workflow.Witnesses.EntryZeroRuns.entry_zero_only_run_is_read")
}

func TestLean_Witnesses_EntryZeroRuns_entry_zero_later_run_is_current(t *testing.T) {
	witnessesEntryZeroRuns.Check(t, "Workflow.Witnesses.EntryZeroRuns.entry_zero_later_run_is_current")
}

func TestLean_Witnesses_EntryZeroRuns_two_entry_zero_runs_excluded(t *testing.T) {
	witnessesEntryZeroRuns.Check(t, "Workflow.Witnesses.EntryZeroRuns.two_entry_zero_runs_excluded")
}

func TestLean_Witnesses_EntryZeroRuns_entry_zero_off_its_task_place(t *testing.T) {
	witnessesEntryZeroRuns.Check(t, "Workflow.Witnesses.EntryZeroRuns.entry_zero_off_its_task_place")
}

func TestLean_Witnesses_EntryZeroRuns_settle_start_entry_zero_withdraws_nothing(t *testing.T) {
	witnessesEntryZeroRuns.Check(t, "Workflow.Witnesses.EntryZeroRuns.settle_start_entry_zero_withdraws_nothing")
}

func TestLean_Witnesses_EntryZeroRuns_stale_entry_beside_entry_zero_taken(t *testing.T) {
	witnessesEntryZeroRuns.Check(t, "Workflow.Witnesses.EntryZeroRuns.stale_entry_beside_entry_zero_taken")
}

var faultsUnreadWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.UnreadWaits",
	"Workflow.Faults.UnreadWaits.control",
	"Workflow.Faults.UnreadWaits.refutes")

func TestLean_Faults_UnreadWaits_control(t *testing.T) {
	faultsUnreadWaits.Check(t, "Workflow.Faults.UnreadWaits.control")
}

func TestLean_Faults_UnreadWaits_refutes(t *testing.T) {
	faultsUnreadWaits.Check(t, "Workflow.Faults.UnreadWaits.refutes")
}

var faultsGateUnreadWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.GateUnreadWaits",
	"Workflow.Faults.GateUnreadWaits.control",
	"Workflow.Faults.GateUnreadWaits.refutes")

func TestLean_Faults_GateUnreadWaits_control(t *testing.T) {
	faultsGateUnreadWaits.Check(t, "Workflow.Faults.GateUnreadWaits.control")
}

func TestLean_Faults_GateUnreadWaits_refutes(t *testing.T) {
	faultsGateUnreadWaits.Check(t, "Workflow.Faults.GateUnreadWaits.refutes")
}

var faultsAttesterUnreadWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.AttesterUnreadWaits",
	"Workflow.Faults.AttesterUnreadWaits.control",
	"Workflow.Faults.AttesterUnreadWaits.refutes")

func TestLean_Faults_AttesterUnreadWaits_control(t *testing.T) {
	faultsAttesterUnreadWaits.Check(t, "Workflow.Faults.AttesterUnreadWaits.control")
}

func TestLean_Faults_AttesterUnreadWaits_refutes(t *testing.T) {
	faultsAttesterUnreadWaits.Check(t, "Workflow.Faults.AttesterUnreadWaits.refutes")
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

var r3WorkflowFaultsPullRequestOwnRow = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.PullRequestOwnRow",
	"Workflow.Faults.PullRequestOwnRow.routes",
	"Workflow.Faults.PullRequestOwnRow.controls",
	"Workflow.Faults.PullRequestOwnRow.refutes_atCommit",
	"Workflow.Faults.PullRequestOwnRow.refutes_closed",
	"Workflow.Faults.PullRequestOwnRow.refutes_mergedElsewhere",
	"Workflow.Faults.PullRequestOwnRow.refusalRoute",
	"Workflow.Faults.PullRequestOwnRow.refutes_closedOff",
	"Workflow.Faults.PullRequestOwnRow.agrees_where_implementer_steps")

func TestLean_Faults_PullRequestOwnRow_refusalRoute(t *testing.T) {
	r3WorkflowFaultsPullRequestOwnRow.Check(t, "Workflow.Faults.PullRequestOwnRow.refusalRoute")
}

func TestLean_Faults_PullRequestOwnRow_refutes_closedOff(t *testing.T) {
	r3WorkflowFaultsPullRequestOwnRow.Check(t, "Workflow.Faults.PullRequestOwnRow.refutes_closedOff")
}

func TestLean_Faults_PullRequestOwnRow_routes(t *testing.T) {
	r3WorkflowFaultsPullRequestOwnRow.Check(t, "Workflow.Faults.PullRequestOwnRow.routes")
}

func TestLean_Faults_PullRequestOwnRow_controls(t *testing.T) {
	r3WorkflowFaultsPullRequestOwnRow.Check(t, "Workflow.Faults.PullRequestOwnRow.controls")
}

func TestLean_Faults_PullRequestOwnRow_refutes_atCommit(t *testing.T) {
	r3WorkflowFaultsPullRequestOwnRow.Check(t, "Workflow.Faults.PullRequestOwnRow.refutes_atCommit")
}

func TestLean_Faults_PullRequestOwnRow_refutes_closed(t *testing.T) {
	r3WorkflowFaultsPullRequestOwnRow.Check(t, "Workflow.Faults.PullRequestOwnRow.refutes_closed")
}

func TestLean_Faults_PullRequestOwnRow_refutes_mergedElsewhere(t *testing.T) {
	r3WorkflowFaultsPullRequestOwnRow.Check(t, "Workflow.Faults.PullRequestOwnRow.refutes_mergedElsewhere")
}

func TestLean_Faults_PullRequestOwnRow_agrees_where_implementer_steps(t *testing.T) {
	r3WorkflowFaultsPullRequestOwnRow.Check(t, "Workflow.Faults.PullRequestOwnRow.agrees_where_implementer_steps")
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
	"Workflow.PullRequestRules.covers_merged_other_head",
	"Workflow.PullRequestRules.covers_closed_after_hold",
	"Workflow.PullRequestRules.covers_no_task",
	"Workflow.PullRequestRules.covers_not_own",
	"Workflow.PullRequestRules.covers_unjudged",
	"Workflow.PullRequestRules.covers_untold",
	"Workflow.PullRequestRules.covers_off_implementing",
	"Workflow.PullRequestRules.covers_merge_of_main",
	"Workflow.PullRequestRules.covers_new_work_resets",
	"Workflow.PullRequestRules.covers_keeps_approval",
	"Workflow.PullRequestRules.recorded_eq",
	"Workflow.PullRequestRules.own_iff",
	"Workflow.PullRequestRules.stepRow_implementer",
	"Workflow.pull_request_event_rule",
	"Workflow.pull_request_moves_on_own_row",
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

func TestLean_PullRequestRules_covers_closed_after_hold(t *testing.T) {
	r3WorkflowPullRequestRules.Check(t, "Workflow.PullRequestRules.covers_closed_after_hold")
}

func TestLean_PullRequestRules_covers_merged_other_head(t *testing.T) {
	r3WorkflowPullRequestRules.Check(t, "Workflow.PullRequestRules.covers_merged_other_head")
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

func TestLean_PullRequestRules_covers_off_implementing(t *testing.T) {
	r3WorkflowPullRequestRules.Check(t, "Workflow.PullRequestRules.covers_off_implementing")
}

func TestLean_PullRequestRules_covers_merge_of_main(t *testing.T) {
	r3WorkflowPullRequestRules.Check(t, "Workflow.PullRequestRules.covers_merge_of_main")
}

func TestLean_PullRequestRules_covers_new_work_resets(t *testing.T) {
	r3WorkflowPullRequestRules.Check(t, "Workflow.PullRequestRules.covers_new_work_resets")
}

func TestLean_PullRequestRules_covers_keeps_approval(t *testing.T) {
	r3WorkflowPullRequestRules.Check(t, "Workflow.PullRequestRules.covers_keeps_approval")
}

func TestLean_PullRequestRules_recorded_eq(t *testing.T) {
	r3WorkflowPullRequestRules.Check(t, "Workflow.PullRequestRules.recorded_eq")
}

func TestLean_PullRequestRules_pull_request_event_rule(t *testing.T) {
	r3WorkflowPullRequestRules.Check(t, "Workflow.pull_request_event_rule")
}

func TestLean_PullRequestRules_pull_request_moves_on_own_row(t *testing.T) {
	r3WorkflowPullRequestRules.Check(t, "Workflow.pull_request_moves_on_own_row")
}

func TestLean_PullRequestRules_stepRow_implementer(t *testing.T) {
	r3WorkflowPullRequestRules.Check(t, "Workflow.PullRequestRules.stepRow_implementer")
}

func TestLean_PullRequestRules_rule_determines(t *testing.T) {
	r3WorkflowPullRequestRules.Check(t, "Workflow.rule_determines")
}

func TestLean_PullRequestRules_own_iff(t *testing.T) {
	r3WorkflowPullRequestRules.Check(t, "Workflow.PullRequestRules.own_iff")
}

var s1WorkflowPullRequestOwn = leanlink.NewTheorems("../../lean", "Cores.Workflow.PullRequestOwn",
	"Workflow.PullRequestOwn.changeOn_foreign",
	"Workflow.PullRequestOwn.own_only",
	"Workflow.PullRequestOwn.changes_only_own",
	"Workflow.PullRequestOwn.case_own",
	"Workflow.PullRequestOwn.case_foreign_number",
	"Workflow.PullRequestOwn.case_foreign_repo",
	"Workflow.PullRequestOwn.case_stale_head",
	"Workflow.PullRequestOwn.case_stale_head_untold",
	"Workflow.PullRequestOwn.case_closed",
	"Workflow.PullRequestOwn.case_none_recorded")

func TestLean_PullRequestOwn_changeOn_foreign(t *testing.T) {
	s1WorkflowPullRequestOwn.Check(t, "Workflow.PullRequestOwn.changeOn_foreign")
}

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
	"AccWf.AttestingStillDropsMergerOwed.settle_drops_mergerOwed_of_signedOff",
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

func TestLean_Acc_AttestingStillDropsMergerOwed_settle_drops_mergerOwed_of_signedOff(t *testing.T) {
	r3bAcceptanceWorkflowAttestingStillDropsMergerOwed.Check(t, "AccWf.AttestingStillDropsMergerOwed.settle_drops_mergerOwed_of_signedOff")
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
	"Workflow.settlesRule_iff",
	"Workflow.settleMovesTo_iff")

func TestLean_ReportRuleSettle_settlesRule_iff(t *testing.T) {
	r3cWorkflowReportRuleSettle.Check(t, "Workflow.settlesRule_iff")
}

func TestLean_ReportRuleSettle_settleMovesTo_iff(t *testing.T) {
	r3cWorkflowReportRuleSettle.Check(t, "Workflow.settleMovesTo_iff")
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
	"Workflow.SettleDetermined.repeated_unique",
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

func TestLean_SettleDetermined_repeated_unique(t *testing.T) {
	r3cWorkflowSettleDetermined.Check(t, "Workflow.SettleDetermined.repeated_unique")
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
	"Workflow.SignOffRules.signOffs_none", "Workflow.SignOffRules.signed_place_left",
	"Workflow.SignOffRules.signOffOne_held")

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

func TestLean_SignOffRules_signOffOne_held(t *testing.T) {
	s4SignOffRules.Check(t, "Workflow.SignOffRules.signOffOne_held")
}

var s4SignOffCases = leanlink.NewTheorems("../../lean", "Cores.Workflow.SignOffCases",
	"Workflow.SignOffCases.moves_on", "Workflow.SignOffCases.beneath_refuses", "Workflow.SignOffCases.resting_refuses",
	"Workflow.SignOffCases.open_child_refuses", "Workflow.SignOffCases.repeat_changes_nothing",
	"Workflow.SignOffCases.unsigned_stays", "Workflow.SignOffCases.lingering_stays",
	"Workflow.SignOffCases.last_step_done", "Workflow.SignOffCases.held_stays",
	"Workflow.SignOffCases.acceptance_first_moves", "Workflow.SignOffCases.join_waiting_refused",
	"Workflow.SignOffCases.attesting_held",
	"Workflow.SignOffCases.attesting_moves", "Workflow.SignOffCases.attesting_moves_silently")

func TestLean_SignOffCases_moves_on(t *testing.T) {
	s4SignOffCases.Check(t, "Workflow.SignOffCases.moves_on")
}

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

func TestLean_SignOffCases_held_stays(t *testing.T) {
	s4SignOffCases.Check(t, "Workflow.SignOffCases.held_stays")
}

func TestLean_SignOffCases_acceptance_first_moves(t *testing.T) {
	s4SignOffCases.Check(t, "Workflow.SignOffCases.acceptance_first_moves")
}

func TestLean_SignOffCases_join_waiting_refused(t *testing.T) {
	s4SignOffCases.Check(t, "Workflow.SignOffCases.join_waiting_refused")
}

func TestLean_SignOffCases_attesting_held(t *testing.T) {
	s4SignOffCases.Check(t, "Workflow.SignOffCases.attesting_held")
}

func TestLean_SignOffCases_attesting_moves(t *testing.T) {
	s4SignOffCases.Check(t, "Workflow.SignOffCases.attesting_moves")
}

func TestLean_SignOffCases_attesting_moves_silently(t *testing.T) {
	s4SignOffCases.Check(t, "Workflow.SignOffCases.attesting_moves_silently")
}

var s4C5SignOffs = leanlink.NewTheorems("../../lean", "Cores.Workflow.C5",
	"Workflow.Ok.settleAttestations", "Workflow.Ok.settleSignOffs", "Workflow.report_moves_signed_off",
	"Workflow.report_signed_off_unentered")

func TestLean_Ok_settleAttestations(t *testing.T) {
	s4C5SignOffs.Check(t, "Workflow.Ok.settleAttestations")
}

func TestLean_Ok_settleSignOffs(t *testing.T) {
	s4C5SignOffs.Check(t, "Workflow.Ok.settleSignOffs")
}

func TestLean_report_moves_signed_off(t *testing.T) {
	s4C5SignOffs.Check(t, "Workflow.report_moves_signed_off")
}

func TestLean_report_signed_off_unentered(t *testing.T) {
	s4C5SignOffs.Check(t, "Workflow.report_signed_off_unentered")
}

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
	"Workflow.Faults.SignOffMutants.refutes_acceptanceReport", "Workflow.Faults.SignOffMutants.refutes_tellsEnd",
	"Workflow.Faults.SignOffMutants.attestingLeft_differs", "Workflow.Faults.SignOffMutants.refutes_attestingLeft")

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

func TestLean_Faults_SignOffMutants_attestingLeft_differs(t *testing.T) {
	s4FaultsSignOffMutants.Check(t, "Workflow.Faults.SignOffMutants.attestingLeft_differs")
}

func TestLean_Faults_SignOffMutants_refutes_attestingLeft(t *testing.T) {
	s4FaultsSignOffMutants.Check(t, "Workflow.Faults.SignOffMutants.refutes_attestingLeft")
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
	"Workflow.SignOffEventCases.no_plan_refused", "Workflow.SignOffEventCases.first_step_moves",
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

func TestLean_SignOffEventCases_first_step_moves(t *testing.T) {
	s4SignOffEventCases.Check(t, "Workflow.SignOffEventCases.first_step_moves")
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

// INFRA-6532 S4: the start a sign-off's move enters names the place of the step the owner accepted (Owe.accepted).

var s4AcceptedPlace = leanlink.NewTheorems("../../lean", "Cores.Workflow.AcceptedPlace",
	"Workflow.AcceptedPlace.markAccepted_names", "Workflow.AcceptedPlace.signOffOne_names",
	"Workflow.AcceptedPlace.movedStep_names", "Workflow.AcceptedPlace.copy_signOffs_name",
	"Workflow.AcceptedPlace.copy_attestation_moves_name")

func TestLean_AcceptedPlace_markAccepted_names(t *testing.T) {
	s4AcceptedPlace.Check(t, "Workflow.AcceptedPlace.markAccepted_names")
}

func TestLean_AcceptedPlace_signOffOne_names(t *testing.T) {
	s4AcceptedPlace.Check(t, "Workflow.AcceptedPlace.signOffOne_names")
}

func TestLean_AcceptedPlace_movedStep_names(t *testing.T) {
	s4AcceptedPlace.Check(t, "Workflow.AcceptedPlace.movedStep_names")
}

func TestLean_AcceptedPlace_copy_signOffs_name(t *testing.T) {
	s4AcceptedPlace.Check(t, "Workflow.AcceptedPlace.copy_signOffs_name")
}

func TestLean_AcceptedPlace_copy_attestation_moves_name(t *testing.T) {
	s4AcceptedPlace.Check(t, "Workflow.AcceptedPlace.copy_attestation_moves_name")
}

var s4AcceptedOnly = leanlink.NewTheorems("../../lean", "Cores.Workflow.AcceptedOnly",
	"Workflow.AcceptedOnly.step_accOut", "Workflow.AcceptedOnly.only_signOffs_name")

func TestLean_AcceptedOnly_step_accOut(t *testing.T) {
	s4AcceptedOnly.Check(t, "Workflow.AcceptedOnly.step_accOut")
}

func TestLean_AcceptedOnly_only_signOffs_name(t *testing.T) {
	s4AcceptedOnly.Check(t, "Workflow.AcceptedOnly.only_signOffs_name")
}

var s4AcceptedPlaceCases = leanlink.NewTheorems("../../lean", "Cores.Workflow.AcceptedPlaceCases",
	"Workflow.AcceptedPlaceCases.signOff_settle", "Workflow.AcceptedPlaceCases.signOff_event",
	"Workflow.AcceptedPlaceCases.signOff_busy", "Workflow.AcceptedPlaceCases.attest_names",
	"Workflow.AcceptedPlaceCases.attest_first_place", "Workflow.AcceptedPlaceCases.awaitAgent_zero",
	"Workflow.AcceptedPlaceCases.agentAvailable_zero")

func TestLean_AcceptedPlaceCases_signOff_settle(t *testing.T) {
	s4AcceptedPlaceCases.Check(t, "Workflow.AcceptedPlaceCases.signOff_settle")
}

func TestLean_AcceptedPlaceCases_signOff_event(t *testing.T) {
	s4AcceptedPlaceCases.Check(t, "Workflow.AcceptedPlaceCases.signOff_event")
}

func TestLean_AcceptedPlaceCases_signOff_busy(t *testing.T) {
	s4AcceptedPlaceCases.Check(t, "Workflow.AcceptedPlaceCases.signOff_busy")
}

func TestLean_AcceptedPlaceCases_attest_names(t *testing.T) {
	s4AcceptedPlaceCases.Check(t, "Workflow.AcceptedPlaceCases.attest_names")
}

func TestLean_AcceptedPlaceCases_attest_first_place(t *testing.T) {
	s4AcceptedPlaceCases.Check(t, "Workflow.AcceptedPlaceCases.attest_first_place")
}

func TestLean_AcceptedPlaceCases_awaitAgent_zero(t *testing.T) {
	s4AcceptedPlaceCases.Check(t, "Workflow.AcceptedPlaceCases.awaitAgent_zero")
}

func TestLean_AcceptedPlaceCases_agentAvailable_zero(t *testing.T) {
	s4AcceptedPlaceCases.Check(t, "Workflow.AcceptedPlaceCases.agentAvailable_zero")
}

var s4FaultsAcceptedUnnamed = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.AcceptedUnnamed",
	"Workflow.Faults.AcceptedUnnamed.signOffs_differs", "Workflow.Faults.AcceptedUnnamed.signOffs_refutes",
	"Workflow.Faults.AcceptedUnnamed.signOffs_copy_meets", "Workflow.Faults.AcceptedUnnamed.attestations_differs",
	"Workflow.Faults.AcceptedUnnamed.attestations_refutes", "Workflow.Faults.AcceptedUnnamed.attestations_copy_meets",
	"Workflow.Faults.AcceptedUnnamed.handedKept_differs", "Workflow.Faults.AcceptedUnnamed.handedKept_refutes",
	"Workflow.Faults.AcceptedUnnamed.handedKept_copy_meets")

func TestLean_Faults_AcceptedUnnamed_signOffs_differs(t *testing.T) {
	s4FaultsAcceptedUnnamed.Check(t, "Workflow.Faults.AcceptedUnnamed.signOffs_differs")
}

func TestLean_Faults_AcceptedUnnamed_signOffs_refutes(t *testing.T) {
	s4FaultsAcceptedUnnamed.Check(t, "Workflow.Faults.AcceptedUnnamed.signOffs_refutes")
}

func TestLean_Faults_AcceptedUnnamed_signOffs_copy_meets(t *testing.T) {
	s4FaultsAcceptedUnnamed.Check(t, "Workflow.Faults.AcceptedUnnamed.signOffs_copy_meets")
}

func TestLean_Faults_AcceptedUnnamed_attestations_differs(t *testing.T) {
	s4FaultsAcceptedUnnamed.Check(t, "Workflow.Faults.AcceptedUnnamed.attestations_differs")
}

func TestLean_Faults_AcceptedUnnamed_attestations_refutes(t *testing.T) {
	s4FaultsAcceptedUnnamed.Check(t, "Workflow.Faults.AcceptedUnnamed.attestations_refutes")
}

func TestLean_Faults_AcceptedUnnamed_attestations_copy_meets(t *testing.T) {
	s4FaultsAcceptedUnnamed.Check(t, "Workflow.Faults.AcceptedUnnamed.attestations_copy_meets")
}

func TestLean_Faults_AcceptedUnnamed_handedKept_differs(t *testing.T) {
	s4FaultsAcceptedUnnamed.Check(t, "Workflow.Faults.AcceptedUnnamed.handedKept_differs")
}

func TestLean_Faults_AcceptedUnnamed_handedKept_refutes(t *testing.T) {
	s4FaultsAcceptedUnnamed.Check(t, "Workflow.Faults.AcceptedUnnamed.handedKept_refutes")
}

func TestLean_Faults_AcceptedUnnamed_handedKept_copy_meets(t *testing.T) {
	s4FaultsAcceptedUnnamed.Check(t, "Workflow.Faults.AcceptedUnnamed.handedKept_copy_meets")
}

var mergedRejectionRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.MergedRejectionRules",
	"Workflow.MergedRejectionRules.rejectedAttestation_rule",
	"Workflow.MergedRejectionRules.tellRejection_rule",
	"Workflow.MergedRejectionRules.settleRound_onMain_outside_stays",
	"Workflow.MergedRejectionRules.tellRejection_completion_asks_no_clarification")

func TestLean_MergedRejectionRules_rejectedAttestation_rule(t *testing.T) {
	mergedRejectionRules.Check(t, "Workflow.MergedRejectionRules.rejectedAttestation_rule")
}

func TestLean_MergedRejectionRules_tellRejection_rule(t *testing.T) {
	mergedRejectionRules.Check(t, "Workflow.MergedRejectionRules.tellRejection_rule")
}

func TestLean_MergedRejectionRules_settleRound_onMain_outside_stays(t *testing.T) {
	mergedRejectionRules.Check(t, "Workflow.MergedRejectionRules.settleRound_onMain_outside_stays")
}

func TestLean_MergedRejectionRules_tellRejection_completion_asks_no_clarification(t *testing.T) {
	mergedRejectionRules.Check(t, "Workflow.MergedRejectionRules.tellRejection_completion_asks_no_clarification")
}

var faultsMergedReturns = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.MergedReturns",
	"Workflow.Faults.MergedReturns.facts",
	"Workflow.Faults.MergedReturns.lengths",
	"Workflow.Faults.MergedReturns.controls",
	"Workflow.Faults.MergedReturns.refutes_ownTester",
	"Workflow.Faults.MergedReturns.refutes_ownReviewer",
	"Workflow.Faults.MergedReturns.refutes_plainTester",
	"Workflow.Faults.MergedReturns.refutes_attesterMerged",
	"Workflow.Faults.MergedReturns.refutes_inputsMerged",
	"Workflow.Faults.MergedReturns.refutes_closedPull",
	"Workflow.Faults.MergedReturns.refutes_rule")

func TestLean_Faults_MergedReturns_facts(t *testing.T) {
	faultsMergedReturns.Check(t, "Workflow.Faults.MergedReturns.facts")
}

func TestLean_Faults_MergedReturns_lengths(t *testing.T) {
	faultsMergedReturns.Check(t, "Workflow.Faults.MergedReturns.lengths")
}

func TestLean_Faults_MergedReturns_controls(t *testing.T) {
	faultsMergedReturns.Check(t, "Workflow.Faults.MergedReturns.controls")
}

func TestLean_Faults_MergedReturns_refutes_ownTester(t *testing.T) {
	faultsMergedReturns.Check(t, "Workflow.Faults.MergedReturns.refutes_ownTester")
}

func TestLean_Faults_MergedReturns_refutes_ownReviewer(t *testing.T) {
	faultsMergedReturns.Check(t, "Workflow.Faults.MergedReturns.refutes_ownReviewer")
}

func TestLean_Faults_MergedReturns_refutes_plainTester(t *testing.T) {
	faultsMergedReturns.Check(t, "Workflow.Faults.MergedReturns.refutes_plainTester")
}

func TestLean_Faults_MergedReturns_refutes_attesterMerged(t *testing.T) {
	faultsMergedReturns.Check(t, "Workflow.Faults.MergedReturns.refutes_attesterMerged")
}

func TestLean_Faults_MergedReturns_refutes_inputsMerged(t *testing.T) {
	faultsMergedReturns.Check(t, "Workflow.Faults.MergedReturns.refutes_inputsMerged")
}

func TestLean_Faults_MergedReturns_refutes_closedPull(t *testing.T) {
	faultsMergedReturns.Check(t, "Workflow.Faults.MergedReturns.refutes_closedPull")
}

func TestLean_Faults_MergedReturns_refutes_rule(t *testing.T) {
	faultsMergedReturns.Check(t, "Workflow.Faults.MergedReturns.refutes_rule")
}

var faultsMergedRejection = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.MergedRejection",
	"Workflow.Faults.MergedRejection.facts",
	"Workflow.Faults.MergedRejection.controls",
	"Workflow.Faults.MergedRejection.refutes_rejection",
	"Workflow.Faults.MergedRejection.refutes_site4",
	"Workflow.Faults.MergedRejection.refutes_tell",
	"Workflow.Faults.MergedRejection.refutes_tell_undecided",
	"Workflow.Faults.MergedRejection.copy_keeps")

func TestLean_Faults_MergedRejection_facts(t *testing.T) {
	faultsMergedRejection.Check(t, "Workflow.Faults.MergedRejection.facts")
}

func TestLean_Faults_MergedRejection_controls(t *testing.T) {
	faultsMergedRejection.Check(t, "Workflow.Faults.MergedRejection.controls")
}

func TestLean_Faults_MergedRejection_refutes_rejection(t *testing.T) {
	faultsMergedRejection.Check(t, "Workflow.Faults.MergedRejection.refutes_rejection")
}

func TestLean_Faults_MergedRejection_refutes_site4(t *testing.T) {
	faultsMergedRejection.Check(t, "Workflow.Faults.MergedRejection.refutes_site4")
}

func TestLean_Faults_MergedRejection_refutes_tell(t *testing.T) {
	faultsMergedRejection.Check(t, "Workflow.Faults.MergedRejection.refutes_tell")
}

func TestLean_Faults_MergedRejection_refutes_tell_undecided(t *testing.T) {
	faultsMergedRejection.Check(t, "Workflow.Faults.MergedRejection.refutes_tell_undecided")
}

func TestLean_Faults_MergedRejection_copy_keeps(t *testing.T) {
	faultsMergedRejection.Check(t, "Workflow.Faults.MergedRejection.copy_keeps")
}

// The engine's clarification of a rejection that names no failed input (clarifyAttestationFailure at 3e5132c7),
// told once per key; and its planted silence, refuted by TellRule, with the copy's control.

var clarifyFailure = leanlink.NewTheorems("../../lean", "Cores.Workflow.ClarifyFailure",
	"Workflow.ClarifyFailure.clarification_only",
	"Workflow.ClarifyFailure.clarification_when",
	"Workflow.ClarifyFailure.tellClarification_once",
	"Workflow.ClarifyFailure.clarification_twice",
	"Workflow.ClarifyFailure.clarify_words",
	"Workflow.ClarifyFailure.clarify_asked",
	"Workflow.ClarifyFailure.clarify_at_completion",
	"Workflow.ClarifyFailure.clarify_at_review",
	"Workflow.ClarifyFailure.clarify_again_silent",
	"Workflow.ClarifyFailure.named_failure_asks_nothing")

func TestLean_ClarifyFailure_clarification_only(t *testing.T) {
	clarifyFailure.Check(t, "Workflow.ClarifyFailure.clarification_only")
}

func TestLean_ClarifyFailure_clarification_when(t *testing.T) {
	clarifyFailure.Check(t, "Workflow.ClarifyFailure.clarification_when")
}

func TestLean_ClarifyFailure_tellClarification_once(t *testing.T) {
	clarifyFailure.Check(t, "Workflow.ClarifyFailure.tellClarification_once")
}

func TestLean_ClarifyFailure_clarification_twice(t *testing.T) {
	clarifyFailure.Check(t, "Workflow.ClarifyFailure.clarification_twice")
}

func TestLean_ClarifyFailure_clarify_words(t *testing.T) {
	clarifyFailure.Check(t, "Workflow.ClarifyFailure.clarify_words")
}

func TestLean_ClarifyFailure_clarify_asked(t *testing.T) {
	clarifyFailure.Check(t, "Workflow.ClarifyFailure.clarify_asked")
}

func TestLean_ClarifyFailure_clarify_at_completion(t *testing.T) {
	clarifyFailure.Check(t, "Workflow.ClarifyFailure.clarify_at_completion")
}

func TestLean_ClarifyFailure_clarify_at_review(t *testing.T) {
	clarifyFailure.Check(t, "Workflow.ClarifyFailure.clarify_at_review")
}

func TestLean_ClarifyFailure_clarify_again_silent(t *testing.T) {
	clarifyFailure.Check(t, "Workflow.ClarifyFailure.clarify_again_silent")
}

func TestLean_ClarifyFailure_named_failure_asks_nothing(t *testing.T) {
	clarifyFailure.Check(t, "Workflow.ClarifyFailure.named_failure_asks_nothing")
}

var faultsClarifySilent = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ClarifySilent",
	"Workflow.Faults.ClarifySilent.silent",
	"Workflow.Faults.ClarifySilent.fires",
	"Workflow.Faults.ClarifySilent.refutes",
	"Workflow.Faults.ClarifySilent.control",
	"Workflow.Faults.ClarifySilent.control_here")

func TestLean_Faults_ClarifySilent_silent(t *testing.T) {
	faultsClarifySilent.Check(t, "Workflow.Faults.ClarifySilent.silent")
}

func TestLean_Faults_ClarifySilent_fires(t *testing.T) {
	faultsClarifySilent.Check(t, "Workflow.Faults.ClarifySilent.fires")
}

func TestLean_Faults_ClarifySilent_refutes(t *testing.T) {
	faultsClarifySilent.Check(t, "Workflow.Faults.ClarifySilent.refutes")
}

func TestLean_Faults_ClarifySilent_control(t *testing.T) {
	faultsClarifySilent.Check(t, "Workflow.Faults.ClarifySilent.control")
}

func TestLean_Faults_ClarifySilent_control_here(t *testing.T) {
	faultsClarifySilent.Check(t, "Workflow.Faults.ClarifySilent.control_here")
}

// 8594292a: the old settle and tell before it, a rejection of work on main that moves the task on at any fact and a
// clarification asked at the reviewer's completion, each refuted by its rule, with the copy's controls.

var faultsOnMainOutsideMoves = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.OnMainOutsideMoves",
	"Workflow.Faults.OnMainOutsideMoves.fires_moves",
	"Workflow.Faults.OnMainOutsideMoves.refutes_moves",
	"Workflow.Faults.OnMainOutsideMoves.control_moves",
	"Workflow.Faults.OnMainOutsideMoves.control_moves_here",
	"Workflow.Faults.OnMainOutsideMoves.fires_clarify",
	"Workflow.Faults.OnMainOutsideMoves.refutes_clarify",
	"Workflow.Faults.OnMainOutsideMoves.control_clarify",
	"Workflow.Faults.OnMainOutsideMoves.control_clarify_here")

func TestLean_Faults_OnMainOutsideMoves_fires_moves(t *testing.T) {
	faultsOnMainOutsideMoves.Check(t, "Workflow.Faults.OnMainOutsideMoves.fires_moves")
}

func TestLean_Faults_OnMainOutsideMoves_refutes_moves(t *testing.T) {
	faultsOnMainOutsideMoves.Check(t, "Workflow.Faults.OnMainOutsideMoves.refutes_moves")
}

func TestLean_Faults_OnMainOutsideMoves_control_moves(t *testing.T) {
	faultsOnMainOutsideMoves.Check(t, "Workflow.Faults.OnMainOutsideMoves.control_moves")
}

func TestLean_Faults_OnMainOutsideMoves_control_moves_here(t *testing.T) {
	faultsOnMainOutsideMoves.Check(t, "Workflow.Faults.OnMainOutsideMoves.control_moves_here")
}

func TestLean_Faults_OnMainOutsideMoves_fires_clarify(t *testing.T) {
	faultsOnMainOutsideMoves.Check(t, "Workflow.Faults.OnMainOutsideMoves.fires_clarify")
}

func TestLean_Faults_OnMainOutsideMoves_refutes_clarify(t *testing.T) {
	faultsOnMainOutsideMoves.Check(t, "Workflow.Faults.OnMainOutsideMoves.refutes_clarify")
}

func TestLean_Faults_OnMainOutsideMoves_control_clarify(t *testing.T) {
	faultsOnMainOutsideMoves.Check(t, "Workflow.Faults.OnMainOutsideMoves.control_clarify")
}

func TestLean_Faults_OnMainOutsideMoves_control_clarify_here(t *testing.T) {
	faultsOnMainOutsideMoves.Check(t, "Workflow.Faults.OnMainOutsideMoves.control_clarify_here")
}

// bc1627a4 (kept at 1d26d7c0): the old pass of a stale step at the merge, which leaves a merge already made untaken
// after the last rerun passed, refuted by LastRerunTakes, with the copy's controls on the take test's three cases.

var faultsLastRerunIdles = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.LastRerunIdles",
	"Workflow.Faults.LastRerunIdles.rerunPassed_last_takes",
	"Workflow.Faults.LastRerunIdles.fires",
	"Workflow.Faults.LastRerunIdles.refutes",
	"Workflow.Faults.LastRerunIdles.control",
	"Workflow.Faults.LastRerunIdles.control_here",
	"Workflow.Faults.LastRerunIdles.control_open",
	"Workflow.Faults.LastRerunIdles.control_stale")

func TestLean_Faults_LastRerunIdles_rerunPassed_last_takes(t *testing.T) {
	faultsLastRerunIdles.Check(t, "Workflow.Faults.LastRerunIdles.rerunPassed_last_takes")
}

func TestLean_Faults_LastRerunIdles_fires(t *testing.T) {
	faultsLastRerunIdles.Check(t, "Workflow.Faults.LastRerunIdles.fires")
}

func TestLean_Faults_LastRerunIdles_refutes(t *testing.T) {
	faultsLastRerunIdles.Check(t, "Workflow.Faults.LastRerunIdles.refutes")
}

func TestLean_Faults_LastRerunIdles_control(t *testing.T) {
	faultsLastRerunIdles.Check(t, "Workflow.Faults.LastRerunIdles.control")
}

func TestLean_Faults_LastRerunIdles_control_here(t *testing.T) {
	faultsLastRerunIdles.Check(t, "Workflow.Faults.LastRerunIdles.control_here")
}

func TestLean_Faults_LastRerunIdles_control_open(t *testing.T) {
	faultsLastRerunIdles.Check(t, "Workflow.Faults.LastRerunIdles.control_open")
}

func TestLean_Faults_LastRerunIdles_control_stale(t *testing.T) {
	faultsLastRerunIdles.Check(t, "Workflow.Faults.LastRerunIdles.control_stale")
}

// ee7c1f79: the old settle, which starts no stale step a re-admission carried, refuted by CarriedStarts over the
// settle's pass, with the copy's controls: the start owed or held, and an owed start not owed twice.

var faultsCarriedRerunsIdle = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.CarriedRerunsIdle",
	"Workflow.Faults.CarriedRerunsIdle.oweCarriedReruns_starts",
	"Workflow.Faults.CarriedRerunsIdle.fires",
	"Workflow.Faults.CarriedRerunsIdle.refutes",
	"Workflow.Faults.CarriedRerunsIdle.control",
	"Workflow.Faults.CarriedRerunsIdle.control_here",
	"Workflow.Faults.CarriedRerunsIdle.control_owed")

func TestLean_Faults_CarriedRerunsIdle_oweCarriedReruns_starts(t *testing.T) {
	faultsCarriedRerunsIdle.Check(t, "Workflow.Faults.CarriedRerunsIdle.oweCarriedReruns_starts")
}

func TestLean_Faults_CarriedRerunsIdle_fires(t *testing.T) {
	faultsCarriedRerunsIdle.Check(t, "Workflow.Faults.CarriedRerunsIdle.fires")
}

func TestLean_Faults_CarriedRerunsIdle_refutes(t *testing.T) {
	faultsCarriedRerunsIdle.Check(t, "Workflow.Faults.CarriedRerunsIdle.refutes")
}

func TestLean_Faults_CarriedRerunsIdle_control(t *testing.T) {
	faultsCarriedRerunsIdle.Check(t, "Workflow.Faults.CarriedRerunsIdle.control")
}

func TestLean_Faults_CarriedRerunsIdle_control_here(t *testing.T) {
	faultsCarriedRerunsIdle.Check(t, "Workflow.Faults.CarriedRerunsIdle.control_here")
}

func TestLean_Faults_CarriedRerunsIdle_control_owed(t *testing.T) {
	faultsCarriedRerunsIdle.Check(t, "Workflow.Faults.CarriedRerunsIdle.control_owed")
}

// W2: a review decides the members of the round alone, and only members wait on GitHub (CoreDeletions' gap 8); the
// table on the step, and the old readings planted, each refuted by its rule, with the copy's controls.

var roundMembers = leanlink.NewTheorems("../../lean", "Cores.Workflow.RoundMembers",
	"Workflow.RoundMembers.decideEach_outsider",
	"Workflow.RoundMembers.decideEach_no_outsider",
	"Workflow.RoundMembers.reviewOn_draft_approves_nothing",
	"Workflow.RoundMembers.roundWaits_drafts")

func TestLean_RoundMembers_decideEach_outsider(t *testing.T) {
	roundMembers.Check(t, "Workflow.RoundMembers.decideEach_outsider")
}

func TestLean_RoundMembers_decideEach_no_outsider(t *testing.T) {
	roundMembers.Check(t, "Workflow.RoundMembers.decideEach_no_outsider")
}

func TestLean_RoundMembers_reviewOn_draft_approves_nothing(t *testing.T) {
	roundMembers.Check(t, "Workflow.RoundMembers.reviewOn_draft_approves_nothing")
}

func TestLean_RoundMembers_roundWaits_drafts(t *testing.T) {
	roundMembers.Check(t, "Workflow.RoundMembers.roundWaits_drafts")
}

var witnessesRoundMembers = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.RoundMembers",
	"Workflow.Witnesses.RoundMembers.draft_review_decides_itself",
	"Workflow.Witnesses.RoundMembers.member_review_shares",
	"Workflow.Witnesses.RoundMembers.own_review_skips_draft",
	"Workflow.Witnesses.RoundMembers.draft_approval_waits_nothing",
	"Workflow.Witnesses.RoundMembers.member_approval_waits")

func TestLean_Witnesses_RoundMembers_draft_review_decides_itself(t *testing.T) {
	witnessesRoundMembers.Check(t, "Workflow.Witnesses.RoundMembers.draft_review_decides_itself")
}

func TestLean_Witnesses_RoundMembers_member_review_shares(t *testing.T) {
	witnessesRoundMembers.Check(t, "Workflow.Witnesses.RoundMembers.member_review_shares")
}

func TestLean_Witnesses_RoundMembers_own_review_skips_draft(t *testing.T) {
	witnessesRoundMembers.Check(t, "Workflow.Witnesses.RoundMembers.own_review_skips_draft")
}

func TestLean_Witnesses_RoundMembers_draft_approval_waits_nothing(t *testing.T) {
	witnessesRoundMembers.Check(t, "Workflow.Witnesses.RoundMembers.draft_approval_waits_nothing")
}

func TestLean_Witnesses_RoundMembers_member_approval_waits(t *testing.T) {
	witnessesRoundMembers.Check(t, "Workflow.Witnesses.RoundMembers.member_approval_waits")
}

var faultsSharesOutsideRound = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.SharesOutsideRound",
	"Workflow.Faults.SharesOutsideRound.facts",
	"Workflow.Faults.SharesOutsideRound.fires",
	"Workflow.Faults.SharesOutsideRound.refutes_outsider",
	"Workflow.Faults.SharesOutsideRound.refutes_into_draft",
	"Workflow.Faults.SharesOutsideRound.refutes_approves",
	"Workflow.Faults.SharesOutsideRound.control_outsider",
	"Workflow.Faults.SharesOutsideRound.control_into_draft",
	"Workflow.Faults.SharesOutsideRound.control_approves",
	"Workflow.Faults.SharesOutsideRound.control_here")

func TestLean_Faults_SharesOutsideRound_facts(t *testing.T) {
	faultsSharesOutsideRound.Check(t, "Workflow.Faults.SharesOutsideRound.facts")
}

func TestLean_Faults_SharesOutsideRound_fires(t *testing.T) {
	faultsSharesOutsideRound.Check(t, "Workflow.Faults.SharesOutsideRound.fires")
}

func TestLean_Faults_SharesOutsideRound_refutes_outsider(t *testing.T) {
	faultsSharesOutsideRound.Check(t, "Workflow.Faults.SharesOutsideRound.refutes_outsider")
}

func TestLean_Faults_SharesOutsideRound_refutes_into_draft(t *testing.T) {
	faultsSharesOutsideRound.Check(t, "Workflow.Faults.SharesOutsideRound.refutes_into_draft")
}

func TestLean_Faults_SharesOutsideRound_refutes_approves(t *testing.T) {
	faultsSharesOutsideRound.Check(t, "Workflow.Faults.SharesOutsideRound.refutes_approves")
}

func TestLean_Faults_SharesOutsideRound_control_outsider(t *testing.T) {
	faultsSharesOutsideRound.Check(t, "Workflow.Faults.SharesOutsideRound.control_outsider")
}

func TestLean_Faults_SharesOutsideRound_control_into_draft(t *testing.T) {
	faultsSharesOutsideRound.Check(t, "Workflow.Faults.SharesOutsideRound.control_into_draft")
}

func TestLean_Faults_SharesOutsideRound_control_approves(t *testing.T) {
	faultsSharesOutsideRound.Check(t, "Workflow.Faults.SharesOutsideRound.control_approves")
}

func TestLean_Faults_SharesOutsideRound_control_here(t *testing.T) {
	faultsSharesOutsideRound.Check(t, "Workflow.Faults.SharesOutsideRound.control_here")
}

var faultsWaitsOutsideRound = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.WaitsOutsideRound",
	"Workflow.Faults.WaitsOutsideRound.fires",
	"Workflow.Faults.WaitsOutsideRound.refutes",
	"Workflow.Faults.WaitsOutsideRound.control",
	"Workflow.Faults.WaitsOutsideRound.control_here")

func TestLean_Faults_WaitsOutsideRound_fires(t *testing.T) {
	faultsWaitsOutsideRound.Check(t, "Workflow.Faults.WaitsOutsideRound.fires")
}

func TestLean_Faults_WaitsOutsideRound_refutes(t *testing.T) {
	faultsWaitsOutsideRound.Check(t, "Workflow.Faults.WaitsOutsideRound.refutes")
}

func TestLean_Faults_WaitsOutsideRound_control(t *testing.T) {
	faultsWaitsOutsideRound.Check(t, "Workflow.Faults.WaitsOutsideRound.control")
}

func TestLean_Faults_WaitsOutsideRound_control_here(t *testing.T) {
	faultsWaitsOutsideRound.Check(t, "Workflow.Faults.WaitsOutsideRound.control_here")
}

var faultsMergedStands = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.MergedStands",
	"Workflow.Faults.MergedStands.controls",
	"Workflow.Faults.MergedStands.site1_control",
	"Workflow.Faults.MergedStands.site5_facts",
	"Workflow.Faults.MergedStands.refutes_pull_request",
	"Workflow.Faults.MergedStands.refutes_open",
	"Workflow.Faults.MergedStands.refutes_told",
	"Workflow.Faults.MergedStands.refutes_merged_into_issue")

func TestLean_Faults_MergedStands_controls(t *testing.T) {
	faultsMergedStands.Check(t, "Workflow.Faults.MergedStands.controls")
}

func TestLean_Faults_MergedStands_site1_control(t *testing.T) {
	faultsMergedStands.Check(t, "Workflow.Faults.MergedStands.site1_control")
}

func TestLean_Faults_MergedStands_site5_facts(t *testing.T) {
	faultsMergedStands.Check(t, "Workflow.Faults.MergedStands.site5_facts")
}

func TestLean_Faults_MergedStands_refutes_pull_request(t *testing.T) {
	faultsMergedStands.Check(t, "Workflow.Faults.MergedStands.refutes_pull_request")
}

func TestLean_Faults_MergedStands_refutes_open(t *testing.T) {
	faultsMergedStands.Check(t, "Workflow.Faults.MergedStands.refutes_open")
}

func TestLean_Faults_MergedStands_refutes_told(t *testing.T) {
	faultsMergedStands.Check(t, "Workflow.Faults.MergedStands.refutes_told")
}

func TestLean_Faults_MergedStands_refutes_merged_into_issue(t *testing.T) {
	faultsMergedStands.Check(t, "Workflow.Faults.MergedStands.refutes_merged_into_issue")
}

var faultsSilentRound = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.SilentRound",
	"Workflow.Faults.SilentRound.openRoundRule",
	"Workflow.Faults.SilentRound.facts",
	"Workflow.Faults.SilentRound.controls",
	"Workflow.Faults.SilentRound.refutes_open")

func TestLean_Faults_SilentRound_openRoundRule(t *testing.T) {
	faultsSilentRound.Check(t, "Workflow.Faults.SilentRound.openRoundRule")
}

func TestLean_Faults_SilentRound_facts(t *testing.T) {
	faultsSilentRound.Check(t, "Workflow.Faults.SilentRound.facts")
}

func TestLean_Faults_SilentRound_controls(t *testing.T) {
	faultsSilentRound.Check(t, "Workflow.Faults.SilentRound.controls")
}

func TestLean_Faults_SilentRound_refutes_open(t *testing.T) {
	faultsSilentRound.Check(t, "Workflow.Faults.SilentRound.refutes_open")
}

var faultsOnMainOutside = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.OnMainOutside",
	"Workflow.Faults.OnMainOutside.revocable_rule",
	"Workflow.Faults.OnMainOutside.facts",
	"Workflow.Faults.OnMainOutside.controls",
	"Workflow.Faults.OnMainOutside.refutes")

func TestLean_Faults_OnMainOutside_revocable_rule(t *testing.T) {
	faultsOnMainOutside.Check(t, "Workflow.Faults.OnMainOutside.revocable_rule")
}

func TestLean_Faults_OnMainOutside_facts(t *testing.T) {
	faultsOnMainOutside.Check(t, "Workflow.Faults.OnMainOutside.facts")
}

func TestLean_Faults_OnMainOutside_controls(t *testing.T) {
	faultsOnMainOutside.Check(t, "Workflow.Faults.OnMainOutside.controls")
}

func TestLean_Faults_OnMainOutside_refutes(t *testing.T) {
	faultsOnMainOutside.Check(t, "Workflow.Faults.OnMainOutside.refutes")
}

var main9982Rules = leanlink.NewTheorems("../../lean", "Cores.Workflow.Main9982Rules",
	"Workflow.Main9982Rules.answers_only_compared",
	"Workflow.Main9982Rules.uncompared_read_due",
	"Workflow.Main9982Rules.completion_reads_no_digest",
	"Workflow.Main9982Rules.unread_waits_for_join",
	"Workflow.Main9982Rules.lackingInputs_mem",
	"Workflow.Main9982Rules.start_names_lacking",
	"Workflow.Main9982Rules.merged_gate_asks_no_read",
	"Workflow.Main9982Rules.revoke_tells_off_main",
	"Workflow.Main9982Rules.revoke_tells_name_off_main")

func TestLean_Main9982Rules_answers_only_compared(t *testing.T) {
	main9982Rules.Check(t, "Workflow.Main9982Rules.answers_only_compared")
}

func TestLean_Main9982Rules_uncompared_read_due(t *testing.T) {
	main9982Rules.Check(t, "Workflow.Main9982Rules.uncompared_read_due")
}

func TestLean_Main9982Rules_completion_reads_no_digest(t *testing.T) {
	main9982Rules.Check(t, "Workflow.Main9982Rules.completion_reads_no_digest")
}

func TestLean_Main9982Rules_unread_waits_for_join(t *testing.T) {
	main9982Rules.Check(t, "Workflow.Main9982Rules.unread_waits_for_join")
}

func TestLean_Main9982Rules_lackingInputs_mem(t *testing.T) {
	main9982Rules.Check(t, "Workflow.Main9982Rules.lackingInputs_mem")
}

func TestLean_Main9982Rules_start_names_lacking(t *testing.T) {
	main9982Rules.Check(t, "Workflow.Main9982Rules.start_names_lacking")
}

func TestLean_Main9982Rules_merged_gate_asks_no_read(t *testing.T) {
	main9982Rules.Check(t, "Workflow.Main9982Rules.merged_gate_asks_no_read")
}

func TestLean_Main9982Rules_revoke_tells_off_main(t *testing.T) {
	main9982Rules.Check(t, "Workflow.Main9982Rules.revoke_tells_off_main")
}

func TestLean_Main9982Rules_revoke_tells_name_off_main(t *testing.T) {
	main9982Rules.Check(t, "Workflow.Main9982Rules.revoke_tells_name_off_main")
}

var witnessesMain9982 = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.Main9982",
	"Workflow.Witnesses.Main9982.inputs_changed_is_read_again",
	"Workflow.Witnesses.Main9982.attestation_added_is_read_again",
	"Workflow.Witnesses.Main9982.inputs_unchanged_read_stands",
	"Workflow.Witnesses.Main9982.read_digest_is_no_input",
	"Workflow.Witnesses.Main9982.gate_attester_no_run_rejoins",
	"Workflow.Witnesses.Main9982.gate_attester_run_waits",
	"Workflow.Witnesses.Main9982.no_run_transitive_input_running_waits",
	"Workflow.Witnesses.Main9982.no_run_transitive_input_done_returns",
	"Workflow.Witnesses.Main9982.lacking_start_names_inputs",
	"Workflow.Witnesses.Main9982.unread_start_says_no_run",
	"Workflow.Witnesses.Main9982.merged_gate_asks_no_read",
	"Workflow.Witnesses.Main9982.open_gate_asks_read",
	"Workflow.Witnesses.Main9982.merged_input_told_to_nobody",
	"Workflow.Witnesses.Main9982.unmerged_input_told")

func TestLean_Witnesses_Main9982_inputs_changed_is_read_again(t *testing.T) {
	witnessesMain9982.Check(t, "Workflow.Witnesses.Main9982.inputs_changed_is_read_again")
}

func TestLean_Witnesses_Main9982_attestation_added_is_read_again(t *testing.T) {
	witnessesMain9982.Check(t, "Workflow.Witnesses.Main9982.attestation_added_is_read_again")
}

func TestLean_Witnesses_Main9982_inputs_unchanged_read_stands(t *testing.T) {
	witnessesMain9982.Check(t, "Workflow.Witnesses.Main9982.inputs_unchanged_read_stands")
}

func TestLean_Witnesses_Main9982_read_digest_is_no_input(t *testing.T) {
	witnessesMain9982.Check(t, "Workflow.Witnesses.Main9982.read_digest_is_no_input")
}

func TestLean_Witnesses_Main9982_gate_attester_no_run_rejoins(t *testing.T) {
	witnessesMain9982.Check(t, "Workflow.Witnesses.Main9982.gate_attester_no_run_rejoins")
}

func TestLean_Witnesses_Main9982_gate_attester_run_waits(t *testing.T) {
	witnessesMain9982.Check(t, "Workflow.Witnesses.Main9982.gate_attester_run_waits")
}

func TestLean_Witnesses_Main9982_no_run_transitive_input_running_waits(t *testing.T) {
	witnessesMain9982.Check(t, "Workflow.Witnesses.Main9982.no_run_transitive_input_running_waits")
}

func TestLean_Witnesses_Main9982_no_run_transitive_input_done_returns(t *testing.T) {
	witnessesMain9982.Check(t, "Workflow.Witnesses.Main9982.no_run_transitive_input_done_returns")
}

func TestLean_Witnesses_Main9982_lacking_start_names_inputs(t *testing.T) {
	witnessesMain9982.Check(t, "Workflow.Witnesses.Main9982.lacking_start_names_inputs")
}

func TestLean_Witnesses_Main9982_unread_start_says_no_run(t *testing.T) {
	witnessesMain9982.Check(t, "Workflow.Witnesses.Main9982.unread_start_says_no_run")
}

func TestLean_Witnesses_Main9982_merged_gate_asks_no_read(t *testing.T) {
	witnessesMain9982.Check(t, "Workflow.Witnesses.Main9982.merged_gate_asks_no_read")
}

func TestLean_Witnesses_Main9982_open_gate_asks_read(t *testing.T) {
	witnessesMain9982.Check(t, "Workflow.Witnesses.Main9982.open_gate_asks_read")
}

func TestLean_Witnesses_Main9982_merged_input_told_to_nobody(t *testing.T) {
	witnessesMain9982.Check(t, "Workflow.Witnesses.Main9982.merged_input_told_to_nobody")
}

func TestLean_Witnesses_Main9982_unmerged_input_told(t *testing.T) {
	witnessesMain9982.Check(t, "Workflow.Witnesses.Main9982.unmerged_input_told")
}

var faultsReadAnswersUncompared = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReadAnswersUncompared",
	"Workflow.Faults.ReadAnswersUncompared.control",
	"Workflow.Faults.ReadAnswersUncompared.refutes")

func TestLean_Faults_ReadAnswersUncompared_control(t *testing.T) {
	faultsReadAnswersUncompared.Check(t, "Workflow.Faults.ReadAnswersUncompared.control")
}

func TestLean_Faults_ReadAnswersUncompared_refutes(t *testing.T) {
	faultsReadAnswersUncompared.Check(t, "Workflow.Faults.ReadAnswersUncompared.refutes")
}

var faultsReadDigestStale = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReadDigestStale",
	"Workflow.Faults.ReadDigestStale.control",
	"Workflow.Faults.ReadDigestStale.refutes")

func TestLean_Faults_ReadDigestStale_control(t *testing.T) {
	faultsReadDigestStale.Check(t, "Workflow.Faults.ReadDigestStale.control")
}

func TestLean_Faults_ReadDigestStale_refutes(t *testing.T) {
	faultsReadDigestStale.Check(t, "Workflow.Faults.ReadDigestStale.refutes")
}

var faultsGateAttesterUnreadWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.GateAttesterUnreadWaits",
	"Workflow.Faults.GateAttesterUnreadWaits.control",
	"Workflow.Faults.GateAttesterUnreadWaits.refutes")

func TestLean_Faults_GateAttesterUnreadWaits_control(t *testing.T) {
	faultsGateAttesterUnreadWaits.Check(t, "Workflow.Faults.GateAttesterUnreadWaits.control")
}

func TestLean_Faults_GateAttesterUnreadWaits_refutes(t *testing.T) {
	faultsGateAttesterUnreadWaits.Check(t, "Workflow.Faults.GateAttesterUnreadWaits.refutes")
}

var faultsUnreadJoinUnready = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.UnreadJoinUnready",
	"Workflow.Faults.UnreadJoinUnready.control",
	"Workflow.Faults.UnreadJoinUnready.refutes")

func TestLean_Faults_UnreadJoinUnready_control(t *testing.T) {
	faultsUnreadJoinUnready.Check(t, "Workflow.Faults.UnreadJoinUnready.control")
}

func TestLean_Faults_UnreadJoinUnready_refutes(t *testing.T) {
	faultsUnreadJoinUnready.Check(t, "Workflow.Faults.UnreadJoinUnready.refutes")
}

var faultsLackingNamesNothing = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.LackingNamesNothing",
	"Workflow.Faults.LackingNamesNothing.control",
	"Workflow.Faults.LackingNamesNothing.refutes")

func TestLean_Faults_LackingNamesNothing_control(t *testing.T) {
	faultsLackingNamesNothing.Check(t, "Workflow.Faults.LackingNamesNothing.control")
}

func TestLean_Faults_LackingNamesNothing_refutes(t *testing.T) {
	faultsLackingNamesNothing.Check(t, "Workflow.Faults.LackingNamesNothing.refutes")
}

var faultsMergedGateReads = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.MergedGateReads",
	"Workflow.Faults.MergedGateReads.control",
	"Workflow.Faults.MergedGateReads.refutes")

func TestLean_Faults_MergedGateReads_control(t *testing.T) {
	faultsMergedGateReads.Check(t, "Workflow.Faults.MergedGateReads.control")
}

func TestLean_Faults_MergedGateReads_refutes(t *testing.T) {
	faultsMergedGateReads.Check(t, "Workflow.Faults.MergedGateReads.refutes")
}

var faultsMergedInputTold = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.MergedInputTold",
	"Workflow.Faults.MergedInputTold.control",
	"Workflow.Faults.MergedInputTold.refutes")

func TestLean_Faults_MergedInputTold_control(t *testing.T) {
	faultsMergedInputTold.Check(t, "Workflow.Faults.MergedInputTold.control")
}

func TestLean_Faults_MergedInputTold_refutes(t *testing.T) {
	faultsMergedInputTold.Check(t, "Workflow.Faults.MergedInputTold.refutes")
}

var heldCompletion = leanlink.NewTheorems("../../lean", "Cores.Workflow.HeldCompletion",
	"Workflow.HeldCompletion.attestationOf_rule",
	"Workflow.HeldCompletion.held_valid",
	"Workflow.HeldCompletion.held_rule",
	"Workflow.HeldCompletion.merged_head_passing",
	"Workflow.HeldCompletion.applies_at_own_head",
	"Workflow.HeldCompletion.settled_refused_rule",
	"Workflow.HeldCompletion.Cases.held_then_applied",
	"Workflow.HeldCompletion.Cases.another_head_held_and_told",
	"Workflow.HeldCompletion.Cases.closed_refused",
	"Workflow.HeldCompletion.Cases.merged_own_head_applies",
	"Workflow.HeldCompletion.Cases.merged_other_head_refused",
	"Workflow.HeldCompletion.hold_ends_rule",
	"Workflow.HeldCompletion.passed_holds",
	"Workflow.HeldCompletion.tellMerger_told",
	"Workflow.HeldCompletion.passed_off_implementing",
	"Workflow.HeldCompletion.change_off_implementing",
	"Workflow.HeldCompletion.passed_review_on_main",
	"Workflow.HeldCompletion.passed_review_off_main",
	"Workflow.HeldCompletion.enter_nextMove",
	"Workflow.HeldCompletion.refused_entry",
	"Workflow.HeldCompletion.refused_next_move",
	"Workflow.HeldCompletion.ended_hold_next_move",
	"Workflow.HeldCompletion.Cases.merged_other_head_ends_hold",
	"Workflow.HeldCompletion.Cases.closed_after_hold_ends_hold",
	"Workflow.HeldCompletion.Cases.merged_to_main_applies",
	"Workflow.HeldCompletion.Cases.closed_on_main_applies",
	"Workflow.HeldCompletion.onMainApplied_passedHead",
	"Workflow.HeldCompletion.review_at_implementing_keeps",
	"Workflow.HeldCompletion.round_only_keeps",
	"Workflow.HeldCompletion.round_only_at_implementing")

func TestLean_HeldCompletion_attestationOf_rule(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.attestationOf_rule")
}

func TestLean_HeldCompletion_held_valid(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.held_valid")
}

func TestLean_HeldCompletion_held_rule(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.held_rule")
}

func TestLean_HeldCompletion_merged_head_passing(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.merged_head_passing")
}

func TestLean_HeldCompletion_applies_at_own_head(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.applies_at_own_head")
}

func TestLean_HeldCompletion_settled_refused_rule(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.settled_refused_rule")
}

func TestLean_HeldCompletion_Cases_held_then_applied(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.Cases.held_then_applied")
}

func TestLean_HeldCompletion_Cases_another_head_held_and_told(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.Cases.another_head_held_and_told")
}

func TestLean_HeldCompletion_Cases_closed_refused(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.Cases.closed_refused")
}

func TestLean_HeldCompletion_Cases_merged_own_head_applies(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.Cases.merged_own_head_applies")
}

func TestLean_HeldCompletion_Cases_merged_other_head_refused(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.Cases.merged_other_head_refused")
}

func TestLean_HeldCompletion_hold_ends_rule(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.hold_ends_rule")
}

func TestLean_HeldCompletion_passed_holds(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.passed_holds")
}

func TestLean_HeldCompletion_tellMerger_told(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.tellMerger_told")
}

func TestLean_HeldCompletion_passed_off_implementing(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.passed_off_implementing")
}

func TestLean_HeldCompletion_change_off_implementing(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.change_off_implementing")
}

func TestLean_HeldCompletion_passed_review_on_main(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.passed_review_on_main")
}

func TestLean_HeldCompletion_passed_review_off_main(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.passed_review_off_main")
}

func TestLean_HeldCompletion_enter_nextMove(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.enter_nextMove")
}

func TestLean_HeldCompletion_refused_entry(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.refused_entry")
}

func TestLean_HeldCompletion_refused_next_move(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.refused_next_move")
}

func TestLean_HeldCompletion_ended_hold_next_move(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.ended_hold_next_move")
}

func TestLean_HeldCompletion_Cases_merged_other_head_ends_hold(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.Cases.merged_other_head_ends_hold")
}

func TestLean_HeldCompletion_Cases_closed_after_hold_ends_hold(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.Cases.closed_after_hold_ends_hold")
}

func TestLean_HeldCompletion_Cases_merged_to_main_applies(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.Cases.merged_to_main_applies")
}

func TestLean_HeldCompletion_Cases_closed_on_main_applies(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.Cases.closed_on_main_applies")
}

func TestLean_HeldCompletion_onMainApplied_passedHead(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.onMainApplied_passedHead")
}

func TestLean_HeldCompletion_review_at_implementing_keeps(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.review_at_implementing_keeps")
}

func TestLean_HeldCompletion_round_only_keeps(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.round_only_keeps")
}

func TestLean_HeldCompletion_round_only_at_implementing(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.round_only_at_implementing")
}

var faultsRoundOnlyGate = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RoundOnlyGate",
	"Workflow.Faults.RoundOnlyGate.fires",
	"Workflow.Faults.RoundOnlyGate.refutes",
	"Workflow.Faults.RoundOnlyGate.refutes_push",
	"Workflow.Faults.RoundOnlyGate.refutes_merging",
	"Workflow.Faults.RoundOnlyGate.control",
	"Workflow.Faults.RoundOnlyGate.control_here")

func TestLean_Faults_RoundOnlyGate_fires(t *testing.T) {
	faultsRoundOnlyGate.Check(t, "Workflow.Faults.RoundOnlyGate.fires")
}

func TestLean_Faults_RoundOnlyGate_refutes(t *testing.T) {
	faultsRoundOnlyGate.Check(t, "Workflow.Faults.RoundOnlyGate.refutes")
}

func TestLean_Faults_RoundOnlyGate_refutes_push(t *testing.T) {
	faultsRoundOnlyGate.Check(t, "Workflow.Faults.RoundOnlyGate.refutes_push")
}

func TestLean_Faults_RoundOnlyGate_refutes_merging(t *testing.T) {
	faultsRoundOnlyGate.Check(t, "Workflow.Faults.RoundOnlyGate.refutes_merging")
}

func TestLean_Faults_RoundOnlyGate_control(t *testing.T) {
	faultsRoundOnlyGate.Check(t, "Workflow.Faults.RoundOnlyGate.control")
}

func TestLean_Faults_RoundOnlyGate_control_here(t *testing.T) {
	faultsRoundOnlyGate.Check(t, "Workflow.Faults.RoundOnlyGate.control_here")
}

var faultsReturnKeepsState = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReturnKeepsState",
	"Workflow.Faults.ReturnKeepsState.fires",
	"Workflow.Faults.ReturnKeepsState.refutes",
	"Workflow.Faults.ReturnKeepsState.control",
	"Workflow.Faults.ReturnKeepsState.control_here")

func TestLean_Faults_ReturnKeepsState_fires(t *testing.T) {
	faultsReturnKeepsState.Check(t, "Workflow.Faults.ReturnKeepsState.fires")
}

func TestLean_Faults_ReturnKeepsState_refutes(t *testing.T) {
	faultsReturnKeepsState.Check(t, "Workflow.Faults.ReturnKeepsState.refutes")
}

func TestLean_Faults_ReturnKeepsState_control(t *testing.T) {
	faultsReturnKeepsState.Check(t, "Workflow.Faults.ReturnKeepsState.control")
}

func TestLean_Faults_ReturnKeepsState_control_here(t *testing.T) {
	faultsReturnKeepsState.Check(t, "Workflow.Faults.ReturnKeepsState.control_here")
}

var faultsHoldReasonDropped = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.HoldReasonDropped",
	"Workflow.Faults.HoldReasonDropped.fires",
	"Workflow.Faults.HoldReasonDropped.refutes",
	"Workflow.Faults.HoldReasonDropped.control",
	"Workflow.Faults.HoldReasonDropped.control_here")

func TestLean_Faults_HoldReasonDropped_fires(t *testing.T) {
	faultsHoldReasonDropped.Check(t, "Workflow.Faults.HoldReasonDropped.fires")
}

func TestLean_Faults_HoldReasonDropped_refutes(t *testing.T) {
	faultsHoldReasonDropped.Check(t, "Workflow.Faults.HoldReasonDropped.refutes")
}

func TestLean_Faults_HoldReasonDropped_control(t *testing.T) {
	faultsHoldReasonDropped.Check(t, "Workflow.Faults.HoldReasonDropped.control")
}

func TestLean_Faults_HoldReasonDropped_control_here(t *testing.T) {
	faultsHoldReasonDropped.Check(t, "Workflow.Faults.HoldReasonDropped.control_here")
}

var faultsCommentAppDecides = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.CommentAppDecides",
	"Workflow.Faults.CommentAppDecides.fires",
	"Workflow.Faults.CommentAppDecides.refutes",
	"Workflow.Faults.CommentAppDecides.control",
	"Workflow.Faults.CommentAppDecides.control_here")

func TestLean_Faults_CommentAppDecides_fires(t *testing.T) {
	faultsCommentAppDecides.Check(t, "Workflow.Faults.CommentAppDecides.fires")
}

func TestLean_Faults_CommentAppDecides_refutes(t *testing.T) {
	faultsCommentAppDecides.Check(t, "Workflow.Faults.CommentAppDecides.refutes")
}

func TestLean_Faults_CommentAppDecides_control(t *testing.T) {
	faultsCommentAppDecides.Check(t, "Workflow.Faults.CommentAppDecides.control")
}

func TestLean_Faults_CommentAppDecides_control_here(t *testing.T) {
	faultsCommentAppDecides.Check(t, "Workflow.Faults.CommentAppDecides.control_here")
}

var faultsWaitingRerunUnlisted = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.WaitingRerunUnlisted",
	"Workflow.Faults.WaitingRerunUnlisted.fires",
	"Workflow.Faults.WaitingRerunUnlisted.refutes",
	"Workflow.Faults.WaitingRerunUnlisted.control",
	"Workflow.Faults.WaitingRerunUnlisted.control_here")

func TestLean_Faults_WaitingRerunUnlisted_fires(t *testing.T) {
	faultsWaitingRerunUnlisted.Check(t, "Workflow.Faults.WaitingRerunUnlisted.fires")
}

func TestLean_Faults_WaitingRerunUnlisted_refutes(t *testing.T) {
	faultsWaitingRerunUnlisted.Check(t, "Workflow.Faults.WaitingRerunUnlisted.refutes")
}

func TestLean_Faults_WaitingRerunUnlisted_control(t *testing.T) {
	faultsWaitingRerunUnlisted.Check(t, "Workflow.Faults.WaitingRerunUnlisted.control")
}

func TestLean_Faults_WaitingRerunUnlisted_control_here(t *testing.T) {
	faultsWaitingRerunUnlisted.Check(t, "Workflow.Faults.WaitingRerunUnlisted.control_here")
}

var faultsReadEntryOfClaim = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReadEntryOfClaim",
	"Workflow.Faults.ReadEntryOfClaim.fires",
	"Workflow.Faults.ReadEntryOfClaim.refutes",
	"Workflow.Faults.ReadEntryOfClaim.control",
	"Workflow.Faults.ReadEntryOfClaim.control_here")

func TestLean_Faults_ReadEntryOfClaim_fires(t *testing.T) {
	faultsReadEntryOfClaim.Check(t, "Workflow.Faults.ReadEntryOfClaim.fires")
}

func TestLean_Faults_ReadEntryOfClaim_refutes(t *testing.T) {
	faultsReadEntryOfClaim.Check(t, "Workflow.Faults.ReadEntryOfClaim.refutes")
}

func TestLean_Faults_ReadEntryOfClaim_control(t *testing.T) {
	faultsReadEntryOfClaim.Check(t, "Workflow.Faults.ReadEntryOfClaim.control")
}

func TestLean_Faults_ReadEntryOfClaim_control_here(t *testing.T) {
	faultsReadEntryOfClaim.Check(t, "Workflow.Faults.ReadEntryOfClaim.control_here")
}

var faultsNoPullRefused = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.NoPullRefused",
	"Workflow.Faults.NoPullRefused.facts",
	"Workflow.Faults.NoPullRefused.controls",
	"Workflow.Faults.NoPullRefused.refutes_attestation",
	"Workflow.Faults.NoPullRefused.refutes_held",
	"Workflow.Faults.NoPullRefused.refutes_report")

func TestLean_Faults_NoPullRefused_facts(t *testing.T) {
	faultsNoPullRefused.Check(t, "Workflow.Faults.NoPullRefused.facts")
}

func TestLean_Faults_NoPullRefused_controls(t *testing.T) {
	faultsNoPullRefused.Check(t, "Workflow.Faults.NoPullRefused.controls")
}

func TestLean_Faults_NoPullRefused_refutes_attestation(t *testing.T) {
	faultsNoPullRefused.Check(t, "Workflow.Faults.NoPullRefused.refutes_attestation")
}

func TestLean_Faults_NoPullRefused_refutes_held(t *testing.T) {
	faultsNoPullRefused.Check(t, "Workflow.Faults.NoPullRefused.refutes_held")
}

func TestLean_Faults_NoPullRefused_refutes_report(t *testing.T) {
	faultsNoPullRefused.Check(t, "Workflow.Faults.NoPullRefused.refutes_report")
}

var faultsMergedHeld = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.MergedHeld",
	"Workflow.Faults.MergedHeld.facts",
	"Workflow.Faults.MergedHeld.controls",
	"Workflow.Faults.MergedHeld.refutes_attestation",
	"Workflow.Faults.MergedHeld.refutes_settled",
	"Workflow.Faults.MergedHeld.refutes_report")

func TestLean_Faults_MergedHeld_facts(t *testing.T) {
	faultsMergedHeld.Check(t, "Workflow.Faults.MergedHeld.facts")
}

func TestLean_Faults_MergedHeld_controls(t *testing.T) {
	faultsMergedHeld.Check(t, "Workflow.Faults.MergedHeld.controls")
}

func TestLean_Faults_MergedHeld_refutes_attestation(t *testing.T) {
	faultsMergedHeld.Check(t, "Workflow.Faults.MergedHeld.refutes_attestation")
}

func TestLean_Faults_MergedHeld_refutes_settled(t *testing.T) {
	faultsMergedHeld.Check(t, "Workflow.Faults.MergedHeld.refutes_settled")
}

func TestLean_Faults_MergedHeld_refutes_report(t *testing.T) {
	faultsMergedHeld.Check(t, "Workflow.Faults.MergedHeld.refutes_report")
}

var legacyWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.LegacyWaits",
	"Workflow.LegacyWaits.migratedWait_hold",
	"Workflow.LegacyWaits.migrated_backed",
	"Workflow.LegacyWaits.migrated_no_loop",
	"Workflow.LegacyWaits.migrated_released",
	"Workflow.LegacyWaits.migrate_keeps",
	"Workflow.LegacyWaits.migrate_refuses")

func TestLean_LegacyWaits_migratedWait_hold(t *testing.T) {
	legacyWaits.Check(t, "Workflow.LegacyWaits.migratedWait_hold")
}

func TestLean_LegacyWaits_migrated_backed(t *testing.T) {
	legacyWaits.Check(t, "Workflow.LegacyWaits.migrated_backed")
}

func TestLean_LegacyWaits_migrated_no_loop(t *testing.T) {
	legacyWaits.Check(t, "Workflow.LegacyWaits.migrated_no_loop")
}

func TestLean_LegacyWaits_migrated_released(t *testing.T) {
	legacyWaits.Check(t, "Workflow.LegacyWaits.migrated_released")
}

func TestLean_LegacyWaits_migrate_keeps(t *testing.T) {
	legacyWaits.Check(t, "Workflow.LegacyWaits.migrate_keeps")
}

func TestLean_LegacyWaits_migrate_refuses(t *testing.T) {
	legacyWaits.Check(t, "Workflow.LegacyWaits.migrate_refuses")
}

var legacyWaitsTable = leanlink.NewTheorems("../../lean", "Cores.Workflow.LegacyWaitsTable",
	"Workflow.LegacyWaitsTable.free_case",
	"Workflow.LegacyWaitsTable.busy_case",
	"Workflow.LegacyWaitsTable.two_case",
	"Workflow.LegacyWaitsTable.kept_case",
	"Workflow.LegacyWaitsTable.retro_case",
	"Workflow.LegacyWaitsTable.retro_held_released")

func TestLean_LegacyWaitsTable_free_case(t *testing.T) {
	legacyWaitsTable.Check(t, "Workflow.LegacyWaitsTable.free_case")
}

func TestLean_LegacyWaitsTable_busy_case(t *testing.T) {
	legacyWaitsTable.Check(t, "Workflow.LegacyWaitsTable.busy_case")
}

func TestLean_LegacyWaitsTable_two_case(t *testing.T) {
	legacyWaitsTable.Check(t, "Workflow.LegacyWaitsTable.two_case")
}

func TestLean_LegacyWaitsTable_kept_case(t *testing.T) {
	legacyWaitsTable.Check(t, "Workflow.LegacyWaitsTable.kept_case")
}

func TestLean_LegacyWaitsTable_retro_case(t *testing.T) {
	legacyWaitsTable.Check(t, "Workflow.LegacyWaitsTable.retro_case")
}

func TestLean_LegacyWaitsTable_retro_held_released(t *testing.T) {
	legacyWaitsTable.Check(t, "Workflow.LegacyWaitsTable.retro_held_released")
}

var faultsLegacyWaitUnconverted = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.LegacyWaitUnconverted",
	"Workflow.Faults.LegacyWaitUnconverted.copy_backs",
	"Workflow.Faults.LegacyWaitUnconverted.copy_keeps",
	"Workflow.Faults.LegacyWaitUnconverted.retro_cleared_stuck",
	"Workflow.Faults.LegacyWaitUnconverted.copy_refuses",
	"Workflow.Faults.LegacyWaitUnconverted.place0_cleared_stuck",
	"Workflow.Faults.LegacyWaitUnconverted.never_released",
	"Workflow.Faults.LegacyWaitUnconverted.facts",
	"Workflow.Faults.LegacyWaitUnconverted.controls",
	"Workflow.Faults.LegacyWaitUnconverted.refutes_unconverted",
	"Workflow.Faults.LegacyWaitUnconverted.refutes_held_no_step",
	"Workflow.Faults.LegacyWaitUnconverted.refutes_retro_cleared",
	"Workflow.Faults.LegacyWaitUnconverted.refutes_place0_unrefused",
	"Workflow.Faults.LegacyWaitUnconverted.refutes_place0_cleared")

func TestLean_Faults_LegacyWaitUnconverted_copy_backs(t *testing.T) {
	faultsLegacyWaitUnconverted.Check(t, "Workflow.Faults.LegacyWaitUnconverted.copy_backs")
}

func TestLean_Faults_LegacyWaitUnconverted_copy_keeps(t *testing.T) {
	faultsLegacyWaitUnconverted.Check(t, "Workflow.Faults.LegacyWaitUnconverted.copy_keeps")
}

func TestLean_Faults_LegacyWaitUnconverted_retro_cleared_stuck(t *testing.T) {
	faultsLegacyWaitUnconverted.Check(t, "Workflow.Faults.LegacyWaitUnconverted.retro_cleared_stuck")
}

func TestLean_Faults_LegacyWaitUnconverted_copy_refuses(t *testing.T) {
	faultsLegacyWaitUnconverted.Check(t, "Workflow.Faults.LegacyWaitUnconverted.copy_refuses")
}

func TestLean_Faults_LegacyWaitUnconverted_place0_cleared_stuck(t *testing.T) {
	faultsLegacyWaitUnconverted.Check(t, "Workflow.Faults.LegacyWaitUnconverted.place0_cleared_stuck")
}

func TestLean_Faults_LegacyWaitUnconverted_never_released(t *testing.T) {
	faultsLegacyWaitUnconverted.Check(t, "Workflow.Faults.LegacyWaitUnconverted.never_released")
}

func TestLean_Faults_LegacyWaitUnconverted_facts(t *testing.T) {
	faultsLegacyWaitUnconverted.Check(t, "Workflow.Faults.LegacyWaitUnconverted.facts")
}

func TestLean_Faults_LegacyWaitUnconverted_controls(t *testing.T) {
	faultsLegacyWaitUnconverted.Check(t, "Workflow.Faults.LegacyWaitUnconverted.controls")
}

func TestLean_Faults_LegacyWaitUnconverted_refutes_unconverted(t *testing.T) {
	faultsLegacyWaitUnconverted.Check(t, "Workflow.Faults.LegacyWaitUnconverted.refutes_unconverted")
}

func TestLean_Faults_LegacyWaitUnconverted_refutes_held_no_step(t *testing.T) {
	faultsLegacyWaitUnconverted.Check(t, "Workflow.Faults.LegacyWaitUnconverted.refutes_held_no_step")
}

func TestLean_Faults_LegacyWaitUnconverted_refutes_retro_cleared(t *testing.T) {
	faultsLegacyWaitUnconverted.Check(t, "Workflow.Faults.LegacyWaitUnconverted.refutes_retro_cleared")
}

func TestLean_Faults_LegacyWaitUnconverted_refutes_place0_unrefused(t *testing.T) {
	faultsLegacyWaitUnconverted.Check(t, "Workflow.Faults.LegacyWaitUnconverted.refutes_place0_unrefused")
}

func TestLean_Faults_LegacyWaitUnconverted_refutes_place0_cleared(t *testing.T) {
	faultsLegacyWaitUnconverted.Check(t, "Workflow.Faults.LegacyWaitUnconverted.refutes_place0_cleared")
}

var gateUnreadRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.GateUnreadRules",
	"Workflow.GateUnreadRules.gate_attester_unread_rejoins",
	"Workflow.GateUnreadRules.gate_attester_unread_joins",
	"Workflow.GateUnreadRules.rejoinsUnread_iff",
	"Workflow.GateUnreadRules.rejoin_cases_disjoint",
	"Workflow.GateUnreadRules.returnLacking_gate_frame",
	"Workflow.GateUnreadRules.merged_stays")

func TestLean_GateUnreadRules_gate_attester_unread_rejoins(t *testing.T) {
	gateUnreadRules.Check(t, "Workflow.GateUnreadRules.gate_attester_unread_rejoins")
}

func TestLean_GateUnreadRules_gate_attester_unread_joins(t *testing.T) {
	gateUnreadRules.Check(t, "Workflow.GateUnreadRules.gate_attester_unread_joins")
}

func TestLean_GateUnreadRules_rejoinsUnread_iff(t *testing.T) {
	gateUnreadRules.Check(t, "Workflow.GateUnreadRules.rejoinsUnread_iff")
}

func TestLean_GateUnreadRules_rejoin_cases_disjoint(t *testing.T) {
	gateUnreadRules.Check(t, "Workflow.GateUnreadRules.rejoin_cases_disjoint")
}

func TestLean_GateUnreadRules_returnLacking_gate_frame(t *testing.T) {
	gateUnreadRules.Check(t, "Workflow.GateUnreadRules.returnLacking_gate_frame")
}

func TestLean_GateUnreadRules_merged_stays(t *testing.T) {
	gateUnreadRules.Check(t, "Workflow.GateUnreadRules.merged_stays")
}

var witnessesGateUnreadable = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.GateUnreadable",
	"Workflow.Witnesses.GateUnreadable.close_rejoins",
	"Workflow.Witnesses.GateUnreadable.readable_close_reads")

func TestLean_Witnesses_GateUnreadable_close_rejoins(t *testing.T) {
	witnessesGateUnreadable.Check(t, "Workflow.Witnesses.GateUnreadable.close_rejoins")
}

func TestLean_Witnesses_GateUnreadable_readable_close_reads(t *testing.T) {
	witnessesGateUnreadable.Check(t, "Workflow.Witnesses.GateUnreadable.readable_close_reads")
}

var faultsGateUnreadableWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.GateUnreadableWaits",
	"Workflow.Faults.GateUnreadableWaits.control",
	"Workflow.Faults.GateUnreadableWaits.refutes")

func TestLean_Faults_GateUnreadableWaits_control(t *testing.T) {
	faultsGateUnreadableWaits.Check(t, "Workflow.Faults.GateUnreadableWaits.control")
}

func TestLean_Faults_GateUnreadableWaits_refutes(t *testing.T) {
	faultsGateUnreadableWaits.Check(t, "Workflow.Faults.GateUnreadableWaits.refutes")
}

var faultsHeldForever = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.HeldForever",
	"Workflow.Faults.HeldForever.facts",
	"Workflow.Faults.HeldForever.controls",
	"Workflow.Faults.HeldForever.refutes_ends_merged",
	"Workflow.Faults.HeldForever.refutes_ends_closed",
	"Workflow.Faults.HeldForever.refutes_rule_merged",
	"Workflow.Faults.HeldForever.refutes_rule_closed",
	"Workflow.Faults.HeldForever.refutes_next_move_merged",
	"Workflow.Faults.HeldForever.refutes_next_move_closed")

func TestLean_Faults_HeldForever_facts(t *testing.T) {
	faultsHeldForever.Check(t, "Workflow.Faults.HeldForever.facts")
}

func TestLean_Faults_HeldForever_controls(t *testing.T) {
	faultsHeldForever.Check(t, "Workflow.Faults.HeldForever.controls")
}

func TestLean_Faults_HeldForever_refutes_ends_merged(t *testing.T) {
	faultsHeldForever.Check(t, "Workflow.Faults.HeldForever.refutes_ends_merged")
}

func TestLean_Faults_HeldForever_refutes_ends_closed(t *testing.T) {
	faultsHeldForever.Check(t, "Workflow.Faults.HeldForever.refutes_ends_closed")
}

func TestLean_Faults_HeldForever_refutes_rule_merged(t *testing.T) {
	faultsHeldForever.Check(t, "Workflow.Faults.HeldForever.refutes_rule_merged")
}

func TestLean_Faults_HeldForever_refutes_rule_closed(t *testing.T) {
	faultsHeldForever.Check(t, "Workflow.Faults.HeldForever.refutes_rule_closed")
}

func TestLean_Faults_HeldForever_refutes_next_move_merged(t *testing.T) {
	faultsHeldForever.Check(t, "Workflow.Faults.HeldForever.refutes_next_move_merged")
}

func TestLean_Faults_HeldForever_refutes_next_move_closed(t *testing.T) {
	faultsHeldForever.Check(t, "Workflow.Faults.HeldForever.refutes_next_move_closed")
}

var faultsOnMainHeldForever = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.OnMainHeldForever",
	"Workflow.Faults.OnMainHeldForever.facts",
	"Workflow.Faults.OnMainHeldForever.controls",
	"Workflow.Faults.OnMainHeldForever.refutes_ends",
	"Workflow.Faults.OnMainHeldForever.refutes_rule")

func TestLean_Faults_OnMainHeldForever_facts(t *testing.T) {
	faultsOnMainHeldForever.Check(t, "Workflow.Faults.OnMainHeldForever.facts")
}

func TestLean_Faults_OnMainHeldForever_controls(t *testing.T) {
	faultsOnMainHeldForever.Check(t, "Workflow.Faults.OnMainHeldForever.controls")
}

func TestLean_Faults_OnMainHeldForever_refutes_ends(t *testing.T) {
	faultsOnMainHeldForever.Check(t, "Workflow.Faults.OnMainHeldForever.refutes_ends")
}

func TestLean_Faults_OnMainHeldForever_refutes_rule(t *testing.T) {
	faultsOnMainHeldForever.Check(t, "Workflow.Faults.OnMainHeldForever.refutes_rule")
}

var faultsPassedHoldEnd = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.PassedHoldEnd",
	"Workflow.Faults.PassedHoldEnd.facts",
	"Workflow.Faults.PassedHoldEnd.controls",
	"Workflow.Faults.PassedHoldEnd.refutes_passed_holds",
	"Workflow.Faults.PassedHoldEnd.refutes_rule")

func TestLean_Faults_PassedHoldEnd_facts(t *testing.T) {
	faultsPassedHoldEnd.Check(t, "Workflow.Faults.PassedHoldEnd.facts")
}

func TestLean_Faults_PassedHoldEnd_controls(t *testing.T) {
	faultsPassedHoldEnd.Check(t, "Workflow.Faults.PassedHoldEnd.controls")
}

func TestLean_Faults_PassedHoldEnd_refutes_passed_holds(t *testing.T) {
	faultsPassedHoldEnd.Check(t, "Workflow.Faults.PassedHoldEnd.refutes_passed_holds")
}

func TestLean_Faults_PassedHoldEnd_refutes_rule(t *testing.T) {
	faultsPassedHoldEnd.Check(t, "Workflow.Faults.PassedHoldEnd.refutes_rule")
}

var faultsEndHoldOnMain = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.EndHoldOnMain",
	"Workflow.Faults.EndHoldOnMain.facts",
	"Workflow.Faults.EndHoldOnMain.controls",
	"Workflow.Faults.EndHoldOnMain.excepting_admits",
	"Workflow.Faults.EndHoldOnMain.refutes")

func TestLean_Faults_EndHoldOnMain_facts(t *testing.T) {
	faultsEndHoldOnMain.Check(t, "Workflow.Faults.EndHoldOnMain.facts")
}

func TestLean_Faults_EndHoldOnMain_controls(t *testing.T) {
	faultsEndHoldOnMain.Check(t, "Workflow.Faults.EndHoldOnMain.controls")
}

func TestLean_Faults_EndHoldOnMain_excepting_admits(t *testing.T) {
	faultsEndHoldOnMain.Check(t, "Workflow.Faults.EndHoldOnMain.excepting_admits")
}

func TestLean_Faults_EndHoldOnMain_refutes(t *testing.T) {
	faultsEndHoldOnMain.Check(t, "Workflow.Faults.EndHoldOnMain.refutes")
}

var unmergedHeads = leanlink.NewTheorems("../../lean", "Cores.Workflow.UnmergedHeads",
	"Workflow.UnmergedHeads.unmergedHeads_lists_held",
	"Workflow.UnmergedHeads.passed_only_agrees",
	"Workflow.UnmergedHeads.refutes_passed_only",
	"Workflow.UnmergedHeads.Witness.held_merged_carried",
	"Workflow.UnmergedHeads.Witness.controls")

func TestLean_UnmergedHeads_unmergedHeads_lists_held(t *testing.T) {
	unmergedHeads.Check(t, "Workflow.UnmergedHeads.unmergedHeads_lists_held")
}

func TestLean_UnmergedHeads_passed_only_agrees(t *testing.T) {
	unmergedHeads.Check(t, "Workflow.UnmergedHeads.passed_only_agrees")
}

func TestLean_UnmergedHeads_refutes_passed_only(t *testing.T) {
	unmergedHeads.Check(t, "Workflow.UnmergedHeads.refutes_passed_only")
}

func TestLean_UnmergedHeads_Witness_held_merged_carried(t *testing.T) {
	unmergedHeads.Check(t, "Workflow.UnmergedHeads.Witness.held_merged_carried")
}

func TestLean_UnmergedHeads_Witness_controls(t *testing.T) {
	unmergedHeads.Check(t, "Workflow.UnmergedHeads.Witness.controls")
}

var ownPullChange = leanlink.NewTheorems("../../lean", "Cores.Workflow.OwnPullChange",
	"Workflow.OwnPullChange.earlier_never_own_at_merge",
	"Workflow.OwnPullChange.handle_whatever_its_date",
	"Workflow.OwnPullChange.own_row_kept",
	"Workflow.OwnPullChange.close_rule",
	"Workflow.OwnPullChange.read_tells",
	"Workflow.OwnPullChange.close_tells_or_owes_read",
	"Workflow.OwnPullChange.merge_rule",
	"Workflow.OwnPullChange.take_names",
	"Workflow.OwnPullChange.own_merge_counted",
	"Workflow.OwnPullChange.late_own_merge_opens_each_check",
	"Workflow.OwnPullChange.merged_clears_conflict")

func TestLean_OwnPullChange_earlier_never_own_at_merge(t *testing.T) {
	ownPullChange.Check(t, "Workflow.OwnPullChange.earlier_never_own_at_merge")
}

func TestLean_OwnPullChange_handle_whatever_its_date(t *testing.T) {
	ownPullChange.Check(t, "Workflow.OwnPullChange.handle_whatever_its_date")
}

func TestLean_OwnPullChange_own_row_kept(t *testing.T) {
	ownPullChange.Check(t, "Workflow.OwnPullChange.own_row_kept")
}

func TestLean_OwnPullChange_close_rule(t *testing.T) {
	ownPullChange.Check(t, "Workflow.OwnPullChange.close_rule")
}

func TestLean_OwnPullChange_read_tells(t *testing.T) {
	ownPullChange.Check(t, "Workflow.OwnPullChange.read_tells")
}

func TestLean_OwnPullChange_close_tells_or_owes_read(t *testing.T) {
	ownPullChange.Check(t, "Workflow.OwnPullChange.close_tells_or_owes_read")
}

func TestLean_OwnPullChange_merge_rule(t *testing.T) {
	ownPullChange.Check(t, "Workflow.OwnPullChange.merge_rule")
}

func TestLean_OwnPullChange_take_names(t *testing.T) {
	ownPullChange.Check(t, "Workflow.OwnPullChange.take_names")
}

func TestLean_OwnPullChange_own_merge_counted(t *testing.T) {
	ownPullChange.Check(t, "Workflow.OwnPullChange.own_merge_counted")
}

func TestLean_OwnPullChange_late_own_merge_opens_each_check(t *testing.T) {
	ownPullChange.Check(t, "Workflow.OwnPullChange.late_own_merge_opens_each_check")
}

func TestLean_OwnPullChange_merged_clears_conflict(t *testing.T) {
	ownPullChange.Check(t, "Workflow.OwnPullChange.merged_clears_conflict")
}

var faultsLateOwnMergeDropped = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.LateOwnMergeDropped",
	"Workflow.Faults.LateOwnMergeDropped.old_drops_own",
	"Workflow.Faults.LateOwnMergeDropped.fix_opens_both",
	"Workflow.Faults.LateOwnMergeDropped.control_own_in_run",
	"Workflow.Faults.LateOwnMergeDropped.refutes")

func TestLean_Faults_LateOwnMergeDropped_old_drops_own(t *testing.T) {
	faultsLateOwnMergeDropped.Check(t, "Workflow.Faults.LateOwnMergeDropped.old_drops_own")
}

func TestLean_Faults_LateOwnMergeDropped_fix_opens_both(t *testing.T) {
	faultsLateOwnMergeDropped.Check(t, "Workflow.Faults.LateOwnMergeDropped.fix_opens_both")
}

func TestLean_Faults_LateOwnMergeDropped_control_own_in_run(t *testing.T) {
	faultsLateOwnMergeDropped.Check(t, "Workflow.Faults.LateOwnMergeDropped.control_own_in_run")
}

func TestLean_Faults_LateOwnMergeDropped_refutes(t *testing.T) {
	faultsLateOwnMergeDropped.Check(t, "Workflow.Faults.LateOwnMergeDropped.refutes")
}

var faultsLateCloseCleared = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.LateCloseCleared",
	"Workflow.Faults.LateCloseCleared.case_holds",
	"Workflow.Faults.LateCloseCleared.route_today",
	"Workflow.Faults.LateCloseCleared.route",
	"Workflow.Faults.LateCloseCleared.route_unmerged",
	"Workflow.Faults.LateCloseCleared.route_read",
	"Workflow.Faults.LateCloseCleared.control_not_own",
	"Workflow.Faults.LateCloseCleared.control_not_at_merge",
	"Workflow.Faults.LateCloseCleared.control_timely",
	"Workflow.Faults.LateCloseCleared.control",
	"Workflow.Faults.LateCloseCleared.refutes",
	"Workflow.Faults.LateCloseCleared.refutes_kept")

func TestLean_Faults_LateCloseCleared_case_holds(t *testing.T) {
	faultsLateCloseCleared.Check(t, "Workflow.Faults.LateCloseCleared.case_holds")
}

func TestLean_Faults_LateCloseCleared_route_today(t *testing.T) {
	faultsLateCloseCleared.Check(t, "Workflow.Faults.LateCloseCleared.route_today")
}

func TestLean_Faults_LateCloseCleared_route(t *testing.T) {
	faultsLateCloseCleared.Check(t, "Workflow.Faults.LateCloseCleared.route")
}

func TestLean_Faults_LateCloseCleared_route_unmerged(t *testing.T) {
	faultsLateCloseCleared.Check(t, "Workflow.Faults.LateCloseCleared.route_unmerged")
}

func TestLean_Faults_LateCloseCleared_route_read(t *testing.T) {
	faultsLateCloseCleared.Check(t, "Workflow.Faults.LateCloseCleared.route_read")
}

func TestLean_Faults_LateCloseCleared_control_not_own(t *testing.T) {
	faultsLateCloseCleared.Check(t, "Workflow.Faults.LateCloseCleared.control_not_own")
}

func TestLean_Faults_LateCloseCleared_control_not_at_merge(t *testing.T) {
	faultsLateCloseCleared.Check(t, "Workflow.Faults.LateCloseCleared.control_not_at_merge")
}

func TestLean_Faults_LateCloseCleared_control_timely(t *testing.T) {
	faultsLateCloseCleared.Check(t, "Workflow.Faults.LateCloseCleared.control_timely")
}

func TestLean_Faults_LateCloseCleared_control(t *testing.T) {
	faultsLateCloseCleared.Check(t, "Workflow.Faults.LateCloseCleared.control")
}

func TestLean_Faults_LateCloseCleared_refutes(t *testing.T) {
	faultsLateCloseCleared.Check(t, "Workflow.Faults.LateCloseCleared.refutes")
}

func TestLean_Faults_LateCloseCleared_refutes_kept(t *testing.T) {
	faultsLateCloseCleared.Check(t, "Workflow.Faults.LateCloseCleared.refutes_kept")
}

var faultsLateMergeCleared = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.LateMergeCleared",
	"Workflow.Faults.LateMergeCleared.case_holds",
	"Workflow.Faults.LateMergeCleared.route_today",
	"Workflow.Faults.LateMergeCleared.route",
	"Workflow.Faults.LateMergeCleared.control_not_own",
	"Workflow.Faults.LateMergeCleared.control_not_at_merge",
	"Workflow.Faults.LateMergeCleared.control_timely",
	"Workflow.Faults.LateMergeCleared.control",
	"Workflow.Faults.LateMergeCleared.refutes",
	"Workflow.Faults.LateMergeCleared.refutes_kept")

func TestLean_Faults_LateMergeCleared_case_holds(t *testing.T) {
	faultsLateMergeCleared.Check(t, "Workflow.Faults.LateMergeCleared.case_holds")
}

func TestLean_Faults_LateMergeCleared_route_today(t *testing.T) {
	faultsLateMergeCleared.Check(t, "Workflow.Faults.LateMergeCleared.route_today")
}

func TestLean_Faults_LateMergeCleared_route(t *testing.T) {
	faultsLateMergeCleared.Check(t, "Workflow.Faults.LateMergeCleared.route")
}

func TestLean_Faults_LateMergeCleared_control_not_own(t *testing.T) {
	faultsLateMergeCleared.Check(t, "Workflow.Faults.LateMergeCleared.control_not_own")
}

func TestLean_Faults_LateMergeCleared_control_not_at_merge(t *testing.T) {
	faultsLateMergeCleared.Check(t, "Workflow.Faults.LateMergeCleared.control_not_at_merge")
}

func TestLean_Faults_LateMergeCleared_control_timely(t *testing.T) {
	faultsLateMergeCleared.Check(t, "Workflow.Faults.LateMergeCleared.control_timely")
}

func TestLean_Faults_LateMergeCleared_control(t *testing.T) {
	faultsLateMergeCleared.Check(t, "Workflow.Faults.LateMergeCleared.control")
}

func TestLean_Faults_LateMergeCleared_refutes(t *testing.T) {
	faultsLateMergeCleared.Check(t, "Workflow.Faults.LateMergeCleared.refutes")
}

func TestLean_Faults_LateMergeCleared_refutes_kept(t *testing.T) {
	faultsLateMergeCleared.Check(t, "Workflow.Faults.LateMergeCleared.refutes_kept")
}

var signOffJoined = leanlink.NewTheorems("../../lean", "Cores.Workflow.SignOffJoined",
	"Workflow.SignOffJoined.passHead_signOff",
	"Workflow.SignOffJoined.passHead_named",
	"Workflow.SignOffJoined.passHead_implements",
	"Workflow.SignOffJoined.passHead_other",
	"Workflow.SignOffJoined.pass_records_passHead",
	"Workflow.SignOffJoined.signOff_records",
	"Workflow.SignOffJoined.sign_off_moves",
	"Workflow.SignOffJoined.record_before_implements")

func TestLean_SignOffJoined_passHead_signOff(t *testing.T) {
	signOffJoined.Check(t, "Workflow.SignOffJoined.passHead_signOff")
}

func TestLean_SignOffJoined_passHead_named(t *testing.T) {
	signOffJoined.Check(t, "Workflow.SignOffJoined.passHead_named")
}

func TestLean_SignOffJoined_passHead_implements(t *testing.T) {
	signOffJoined.Check(t, "Workflow.SignOffJoined.passHead_implements")
}

func TestLean_SignOffJoined_passHead_other(t *testing.T) {
	signOffJoined.Check(t, "Workflow.SignOffJoined.passHead_other")
}

func TestLean_SignOffJoined_pass_records_passHead(t *testing.T) {
	signOffJoined.Check(t, "Workflow.SignOffJoined.pass_records_passHead")
}

func TestLean_SignOffJoined_signOff_records(t *testing.T) {
	signOffJoined.Check(t, "Workflow.SignOffJoined.signOff_records")
}

func TestLean_SignOffJoined_sign_off_moves(t *testing.T) {
	signOffJoined.Check(t, "Workflow.SignOffJoined.sign_off_moves")
}

func TestLean_SignOffJoined_record_before_implements(t *testing.T) {
	signOffJoined.Check(t, "Workflow.SignOffJoined.record_before_implements")
}

var faultsSignOffRefused = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.SignOffRefused",
	"Workflow.Faults.SignOffRefused.copy_planner_line",
	"Workflow.Faults.SignOffRefused.copy_acceptance_alone",
	"Workflow.Faults.SignOffRefused.plant_planner_line",
	"Workflow.Faults.SignOffRefused.plant_acceptance_alone",
	"Workflow.Faults.SignOffRefused.refutes",
	"Workflow.Faults.SignOffRefused.refutes_alone",
	"Workflow.Faults.SignOffRefused.control")

func TestLean_Faults_SignOffRefused_copy_planner_line(t *testing.T) {
	faultsSignOffRefused.Check(t, "Workflow.Faults.SignOffRefused.copy_planner_line")
}

func TestLean_Faults_SignOffRefused_copy_acceptance_alone(t *testing.T) {
	faultsSignOffRefused.Check(t, "Workflow.Faults.SignOffRefused.copy_acceptance_alone")
}

func TestLean_Faults_SignOffRefused_plant_planner_line(t *testing.T) {
	faultsSignOffRefused.Check(t, "Workflow.Faults.SignOffRefused.plant_planner_line")
}

func TestLean_Faults_SignOffRefused_plant_acceptance_alone(t *testing.T) {
	faultsSignOffRefused.Check(t, "Workflow.Faults.SignOffRefused.plant_acceptance_alone")
}

func TestLean_Faults_SignOffRefused_refutes(t *testing.T) {
	faultsSignOffRefused.Check(t, "Workflow.Faults.SignOffRefused.refutes")
}

func TestLean_Faults_SignOffRefused_refutes_alone(t *testing.T) {
	faultsSignOffRefused.Check(t, "Workflow.Faults.SignOffRefused.refutes_alone")
}

func TestLean_Faults_SignOffRefused_control(t *testing.T) {
	faultsSignOffRefused.Check(t, "Workflow.Faults.SignOffRefused.control")
}

var signOffJoinWait = leanlink.NewTheorems("../../lean", "Cores.Workflow.SignOffJoined",
	"Workflow.SignOffJoined.signsOff_not_joining",
	"Workflow.SignOffJoined.join_wait_refused",
	"Workflow.SignOffJoined.sign_off_rule")

func TestLean_SignOffJoined_signsOff_not_joining(t *testing.T) {
	signOffJoinWait.Check(t, "Workflow.SignOffJoined.signsOff_not_joining")
}

func TestLean_SignOffJoined_join_wait_refused(t *testing.T) {
	signOffJoinWait.Check(t, "Workflow.SignOffJoined.join_wait_refused")
}

func TestLean_SignOffJoined_sign_off_rule(t *testing.T) {
	signOffJoinWait.Check(t, "Workflow.SignOffJoined.sign_off_rule")
}

var faultsSignOffBeforeJoin = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.SignOffBeforeJoin",
	"Workflow.Faults.SignOffBeforeJoin.plant_takes",
	"Workflow.Faults.SignOffBeforeJoin.copy_refuses",
	"Workflow.Faults.SignOffBeforeJoin.refutes",
	"Workflow.Faults.SignOffBeforeJoin.control")

func TestLean_Faults_SignOffBeforeJoin_plant_takes(t *testing.T) {
	faultsSignOffBeforeJoin.Check(t, "Workflow.Faults.SignOffBeforeJoin.plant_takes")
}

func TestLean_Faults_SignOffBeforeJoin_copy_refuses(t *testing.T) {
	faultsSignOffBeforeJoin.Check(t, "Workflow.Faults.SignOffBeforeJoin.copy_refuses")
}

func TestLean_Faults_SignOffBeforeJoin_refutes(t *testing.T) {
	faultsSignOffBeforeJoin.Check(t, "Workflow.Faults.SignOffBeforeJoin.refutes")
}

func TestLean_Faults_SignOffBeforeJoin_control(t *testing.T) {
	faultsSignOffBeforeJoin.Check(t, "Workflow.Faults.SignOffBeforeJoin.control")
}

var faultsSignOffJoinedReplaces = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.SignOffJoinedReplaces",
	"Workflow.Faults.SignOffJoinedReplaces.copy_forward",
	"Workflow.Faults.SignOffJoinedReplaces.plant_forward",
	"Workflow.Faults.SignOffJoinedReplaces.copy_approved_over_pull",
	"Workflow.Faults.SignOffJoinedReplaces.refutes",
	"Workflow.Faults.SignOffJoinedReplaces.control")

func TestLean_Faults_SignOffJoinedReplaces_copy_forward(t *testing.T) {
	faultsSignOffJoinedReplaces.Check(t, "Workflow.Faults.SignOffJoinedReplaces.copy_forward")
}

func TestLean_Faults_SignOffJoinedReplaces_plant_forward(t *testing.T) {
	faultsSignOffJoinedReplaces.Check(t, "Workflow.Faults.SignOffJoinedReplaces.plant_forward")
}

func TestLean_Faults_SignOffJoinedReplaces_copy_approved_over_pull(t *testing.T) {
	faultsSignOffJoinedReplaces.Check(t, "Workflow.Faults.SignOffJoinedReplaces.copy_approved_over_pull")
}

func TestLean_Faults_SignOffJoinedReplaces_refutes(t *testing.T) {
	faultsSignOffJoinedReplaces.Check(t, "Workflow.Faults.SignOffJoinedReplaces.refutes")
}

func TestLean_Faults_SignOffJoinedReplaces_control(t *testing.T) {
	faultsSignOffJoinedReplaces.Check(t, "Workflow.Faults.SignOffJoinedReplaces.control")
}

var settleRepeat = leanlink.NewTheorems("../../lean", "Cores.Workflow.SettleRepeat",
	"Workflow.SettleRepeat.settleRounds_stop",
	"Workflow.SettleRepeat.settle_of_round_eq")

func TestLean_SettleRepeat_settleRounds_stop(t *testing.T) {
	settleRepeat.Check(t, "Workflow.SettleRepeat.settleRounds_stop")
}

func TestLean_SettleRepeat_settle_of_round_eq(t *testing.T) {
	settleRepeat.Check(t, "Workflow.SettleRepeat.settle_of_round_eq")
}

var settleWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.SettleWaits",
	"Workflow.SettleWaits.waits_pass")

func TestLean_SettleWaits_waits_pass(t *testing.T) {
	settleWaits.Check(t, "Workflow.SettleWaits.waits_pass")
}

var rejoinMono = leanlink.NewTheorems("../../lean", "Cores.Workflow.RejoinMono",
	"Workflow.RejoinMono.joinInputs_rej",
	"Workflow.RejoinMono.complete_rej",
	"Workflow.RejoinMono.gateOpen_rej")

func TestLean_RejoinMono_joinInputs_rej(t *testing.T) {
	rejoinMono.Check(t, "Workflow.RejoinMono.joinInputs_rej")
}

func TestLean_RejoinMono_complete_rej(t *testing.T) {
	rejoinMono.Check(t, "Workflow.RejoinMono.complete_rej")
}

func TestLean_RejoinMono_gateOpen_rej(t *testing.T) {
	rejoinMono.Check(t, "Workflow.RejoinMono.gateOpen_rej")
}

var settleFinished = leanlink.NewTheorems("../../lean", "Cores.Workflow.SettleFinished",
	"Workflow.SettleStill.finished_finish",
	"Workflow.SettleStill.rounds_finished")

func TestLean_SettleStill_finished_finish(t *testing.T) {
	settleFinished.Check(t, "Workflow.SettleStill.finished_finish")
}

func TestLean_SettleStill_rounds_finished(t *testing.T) {
	settleFinished.Check(t, "Workflow.SettleStill.rounds_finished")
}

var settleStill = leanlink.NewTheorems("../../lean", "Cores.Workflow.SettleStill",
	"Workflow.SettleStill.pass_after_still")

func TestLean_SettleStill_pass_after_still(t *testing.T) {
	settleStill.Check(t, "Workflow.SettleStill.pass_after_still")
}

var settleFixpoint = leanlink.NewTheorems("../../lean", "Cores.Workflow.SettleFixpoint",
	"Workflow.SettleFixpoint.settle_pass_quiet",
	"Workflow.SettleFixpoint.round_quiet",
	"Workflow.SettleFixpoint.rounds_passes",
	"Workflow.SettleFixpoint.moves_lower_waits",
	"Workflow.SettleFixpoint.settle_bound",
	"Workflow.SettleFixpoint.settle_bound_rounds",
	"Workflow.SettleFixpoint.settle_round_fixpoint",
	"Workflow.SettleFixpoint.settle_fixpoint",
	"Workflow.SettleFixpoint.settle_signOffs_fixpoint",
	"Workflow.SettleFixpoint.settle_again",
	"Workflow.SettleFixpoint.settle_repeats",
	"Workflow.SettleFixpoint.settle_again_still",
	"Workflow.SettleFixpoint.waits_settle")

func TestLean_SettleFixpoint_settle_pass_quiet(t *testing.T) {
	settleFixpoint.Check(t, "Workflow.SettleFixpoint.settle_pass_quiet")
}

func TestLean_SettleFixpoint_round_quiet(t *testing.T) {
	settleFixpoint.Check(t, "Workflow.SettleFixpoint.round_quiet")
}

func TestLean_SettleFixpoint_rounds_passes(t *testing.T) {
	settleFixpoint.Check(t, "Workflow.SettleFixpoint.rounds_passes")
}

func TestLean_SettleFixpoint_moves_lower_waits(t *testing.T) {
	settleFixpoint.Check(t, "Workflow.SettleFixpoint.moves_lower_waits")
}

func TestLean_SettleFixpoint_settle_bound(t *testing.T) {
	settleFixpoint.Check(t, "Workflow.SettleFixpoint.settle_bound")
}

func TestLean_SettleFixpoint_settle_bound_rounds(t *testing.T) {
	settleFixpoint.Check(t, "Workflow.SettleFixpoint.settle_bound_rounds")
}

func TestLean_SettleFixpoint_settle_round_fixpoint(t *testing.T) {
	settleFixpoint.Check(t, "Workflow.SettleFixpoint.settle_round_fixpoint")
}

func TestLean_SettleFixpoint_settle_fixpoint(t *testing.T) {
	settleFixpoint.Check(t, "Workflow.SettleFixpoint.settle_fixpoint")
}

func TestLean_SettleFixpoint_settle_signOffs_fixpoint(t *testing.T) {
	settleFixpoint.Check(t, "Workflow.SettleFixpoint.settle_signOffs_fixpoint")
}

func TestLean_SettleFixpoint_settle_again(t *testing.T) {
	settleFixpoint.Check(t, "Workflow.SettleFixpoint.settle_again")
}

func TestLean_SettleFixpoint_settle_repeats(t *testing.T) {
	settleFixpoint.Check(t, "Workflow.SettleFixpoint.settle_repeats")
}

func TestLean_SettleFixpoint_settle_again_still(t *testing.T) {
	settleFixpoint.Check(t, "Workflow.SettleFixpoint.settle_again_still")
}

func TestLean_SettleFixpoint_waits_settle(t *testing.T) {
	settleFixpoint.Check(t, "Workflow.SettleFixpoint.waits_settle")
}

var proofsSettle = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProofsSettle",
	"Workflow.SettleFrame.settled_pass",
	"Workflow.SettleFrame.settled_settle",
	"Workflow.pass_moves_frame")

func TestLean_SettleFrame_settled_pass(t *testing.T) {
	proofsSettle.Check(t, "Workflow.SettleFrame.settled_pass")
}

func TestLean_SettleFrame_settled_settle(t *testing.T) {
	proofsSettle.Check(t, "Workflow.SettleFrame.settled_settle")
}

func TestLean_pass_moves_frame(t *testing.T) {
	proofsSettle.Check(t, "Workflow.pass_moves_frame")
}

var settlePassesRepeated = leanlink.NewTheorems("../../lean", "Cores.Workflow.SettlePasses",
	"Workflow.SettlePasses.pass_settled",
	"Workflow.SettlePasses.copy_repeated",
	"Workflow.SettlePasses.settled_eq_pass",
	"Workflow.SettlePasses.AttestationsRepeated.is_the_copy",
	"Workflow.SettlePasses.round_settled",
	"Workflow.SettlePasses.round_eq")

func TestLean_SettlePasses_pass_settled(t *testing.T) {
	settlePassesRepeated.Check(t, "Workflow.SettlePasses.pass_settled")
}

func TestLean_SettlePasses_copy_repeated(t *testing.T) {
	settlePassesRepeated.Check(t, "Workflow.SettlePasses.copy_repeated")
}

func TestLean_SettlePasses_settled_eq_pass(t *testing.T) {
	settlePassesRepeated.Check(t, "Workflow.SettlePasses.settled_eq_pass")
}

func TestLean_SettlePasses_AttestationsRepeated_is_the_copy(t *testing.T) {
	settlePassesRepeated.Check(t, "Workflow.SettlePasses.AttestationsRepeated.is_the_copy")
}

func TestLean_SettlePasses_round_settled(t *testing.T) {
	settlePassesRepeated.Check(t, "Workflow.SettlePasses.round_settled")
}

func TestLean_SettlePasses_round_eq(t *testing.T) {
	settlePassesRepeated.Check(t, "Workflow.SettlePasses.round_eq")
}

var witnessesSettleAgain = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.SettleAgain",
	"Workflow.Witnesses.SettleAgain.one_pass_leaves",
	"Workflow.Witnesses.SettleAgain.settle_leaves_nothing",
	"Workflow.Witnesses.SettleAgain.ids_distinct")

func TestLean_Witnesses_SettleAgain_one_pass_leaves(t *testing.T) {
	witnessesSettleAgain.Check(t, "Workflow.Witnesses.SettleAgain.one_pass_leaves")
}

func TestLean_Witnesses_SettleAgain_settle_leaves_nothing(t *testing.T) {
	witnessesSettleAgain.Check(t, "Workflow.Witnesses.SettleAgain.settle_leaves_nothing")
}

func TestLean_Witnesses_SettleAgain_ids_distinct(t *testing.T) {
	witnessesSettleAgain.Check(t, "Workflow.Witnesses.SettleAgain.ids_distinct")
}

var faultsFinishOwed = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.FinishOwed",
	"Workflow.Faults.FinishOwed.facts",
	"Workflow.Faults.FinishOwed.owed_differs",
	"Workflow.Faults.FinishOwed.refutes")

func TestLean_Faults_FinishOwed_facts(t *testing.T) {
	faultsFinishOwed.Check(t, "Workflow.Faults.FinishOwed.facts")
}

func TestLean_Faults_FinishOwed_owed_differs(t *testing.T) {
	faultsFinishOwed.Check(t, "Workflow.Faults.FinishOwed.owed_differs")
}

func TestLean_Faults_FinishOwed_refutes(t *testing.T) {
	faultsFinishOwed.Check(t, "Workflow.Faults.FinishOwed.refutes")
}

var faultsStaleJoinUnrejoined = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.StaleJoinUnrejoined",
	"Workflow.Faults.StaleJoinUnrejoined.facts",
	"Workflow.Faults.StaleJoinUnrejoined.stale_differs",
	"Workflow.Faults.StaleJoinUnrejoined.refutes")

func TestLean_Faults_StaleJoinUnrejoined_facts(t *testing.T) {
	faultsStaleJoinUnrejoined.Check(t, "Workflow.Faults.StaleJoinUnrejoined.facts")
}

func TestLean_Faults_StaleJoinUnrejoined_stale_differs(t *testing.T) {
	faultsStaleJoinUnrejoined.Check(t, "Workflow.Faults.StaleJoinUnrejoined.stale_differs")
}

func TestLean_Faults_StaleJoinUnrejoined_refutes(t *testing.T) {
	faultsStaleJoinUnrejoined.Check(t, "Workflow.Faults.StaleJoinUnrejoined.refutes")
}

var faultsAttestationReleasable = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.AttestationReleasable",
	"Workflow.Faults.AttestationReleasable.facts",
	"Workflow.Faults.AttestationReleasable.releasable_differs",
	"Workflow.Faults.AttestationReleasable.refutes")

func TestLean_Faults_AttestationReleasable_facts(t *testing.T) {
	faultsAttestationReleasable.Check(t, "Workflow.Faults.AttestationReleasable.facts")
}

func TestLean_Faults_AttestationReleasable_releasable_differs(t *testing.T) {
	faultsAttestationReleasable.Check(t, "Workflow.Faults.AttestationReleasable.releasable_differs")
}

func TestLean_Faults_AttestationReleasable_refutes(t *testing.T) {
	faultsAttestationReleasable.Check(t, "Workflow.Faults.AttestationReleasable.refutes")
}

var lackingOnce = leanlink.NewTheorems("../../lean", "Cores.Workflow.LackingOnce",
	"Workflow.LackingOnce.RunsAt.returnLacking",
	"Workflow.LackingOnce.lacking_low",
	"Workflow.LackingOnce.returnLacking_no_new_case",
	"Workflow.LackingOnce.returnLacking_again")

func TestLean_LackingOnce_RunsAt_returnLacking(t *testing.T) {
	lackingOnce.Check(t, "Workflow.LackingOnce.RunsAt.returnLacking")
}

func TestLean_LackingOnce_lacking_low(t *testing.T) {
	lackingOnce.Check(t, "Workflow.LackingOnce.lacking_low")
}

func TestLean_LackingOnce_returnLacking_no_new_case(t *testing.T) {
	lackingOnce.Check(t, "Workflow.LackingOnce.returnLacking_no_new_case")
}

func TestLean_LackingOnce_returnLacking_again(t *testing.T) {
	lackingOnce.Check(t, "Workflow.LackingOnce.returnLacking_again")
}

var versionRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.VersionRules",
	"Workflow.VersionRules.identical_writes_nothing",
	"Workflow.VersionRules.out_of_workflow_starts_nothing",
	"Workflow.VersionRules.opens_one_change",
	"Workflow.VersionRules.at_work_as_unguarded",
	"Workflow.VersionRules.kept_starts_as_change",
	"Workflow.VersionRules.starts_one_change",
	"Workflow.VersionRules.judge_as_no_carry",
	"Workflow.VersionRules.later_over_kept_starts_nothing",
	"Workflow.VersionRules.as_unheld_but_kept",
	"Workflow.VersionRules.written_keeps_verifying",
	"Workflow.VersionRules.one_verifying",
	"Workflow.VersionRules.gap_text_only_starts_nothing",
	"Workflow.VersionRules.in_change_join",
	"Workflow.VersionRules.openChange_marks",
	"Workflow.VersionRules.kept_joined_merged",
	"Workflow.VersionRules.carried_unmerged_base",
	"Workflow.VersionRules.attested_not_carried",
	"Workflow.VersionRules.attested_agrees_join",
	"Workflow.VersionRules.probe_case",
	"Workflow.VersionRules.gap_case",
	"Workflow.VersionRules.unmerged_control",
	"Workflow.VersionRules.merged_control",
	"Workflow.VersionRules.in_change_control",
	"Workflow.VersionRules.startReady_holds",
	"Workflow.VersionRules.returnInput_unmarks",
	"Workflow.VersionRules.rejoinAttester_unmarks",
	"Workflow.VersionRules.returned_pass_read",
	"Workflow.VersionRules.rework_case")

func TestLean_VersionRules_identical_writes_nothing(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.identical_writes_nothing")
}

func TestLean_VersionRules_out_of_workflow_starts_nothing(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.out_of_workflow_starts_nothing")
}

func TestLean_VersionRules_opens_one_change(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.opens_one_change")
}

func TestLean_VersionRules_at_work_as_unguarded(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.at_work_as_unguarded")
}

func TestLean_VersionRules_kept_starts_as_change(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.kept_starts_as_change")
}

func TestLean_VersionRules_starts_one_change(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.starts_one_change")
}

func TestLean_VersionRules_judge_as_no_carry(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.judge_as_no_carry")
}

func TestLean_VersionRules_later_over_kept_starts_nothing(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.later_over_kept_starts_nothing")
}

func TestLean_VersionRules_as_unheld_but_kept(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.as_unheld_but_kept")
}

func TestLean_VersionRules_written_keeps_verifying(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.written_keeps_verifying")
}

func TestLean_VersionRules_one_verifying(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.one_verifying")
}

func TestLean_VersionRules_gap_text_only_starts_nothing(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.gap_text_only_starts_nothing")
}

func TestLean_VersionRules_in_change_join(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.in_change_join")
}

func TestLean_VersionRules_openChange_marks(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.openChange_marks")
}

func TestLean_VersionRules_kept_joined_merged(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.kept_joined_merged")
}

func TestLean_VersionRules_carried_unmerged_base(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.carried_unmerged_base")
}

func TestLean_VersionRules_attested_not_carried(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.attested_not_carried")
}

func TestLean_VersionRules_attested_agrees_join(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.attested_agrees_join")
}

func TestLean_VersionRules_probe_case(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.probe_case")
}

func TestLean_VersionRules_gap_case(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.gap_case")
}

func TestLean_VersionRules_unmerged_control(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.unmerged_control")
}

func TestLean_VersionRules_merged_control(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.merged_control")
}

func TestLean_VersionRules_in_change_control(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.in_change_control")
}

func TestLean_VersionRules_startReady_holds(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.startReady_holds")
}

func TestLean_VersionRules_returnInput_unmarks(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.returnInput_unmarks")
}

func TestLean_VersionRules_rejoinAttester_unmarks(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.rejoinAttester_unmarks")
}

func TestLean_VersionRules_returned_pass_read(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.returned_pass_read")
}

func TestLean_VersionRules_rework_case(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.rework_case")
}

var faultsVersionStartsEnded = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.VersionStartsEnded",
	"Workflow.Faults.VersionStartsEnded.version_rule",
	"Workflow.Faults.VersionStartsEnded.plant_starts_old",
	"Workflow.Faults.VersionStartsEnded.plant_starts_out",
	"Workflow.Faults.VersionStartsEnded.refutes",
	"Workflow.Faults.VersionStartsEnded.control")

func TestLean_Faults_VersionStartsEnded_version_rule(t *testing.T) {
	faultsVersionStartsEnded.Check(t, "Workflow.Faults.VersionStartsEnded.version_rule")
}

func TestLean_Faults_VersionStartsEnded_plant_starts_old(t *testing.T) {
	faultsVersionStartsEnded.Check(t, "Workflow.Faults.VersionStartsEnded.plant_starts_old")
}

func TestLean_Faults_VersionStartsEnded_plant_starts_out(t *testing.T) {
	faultsVersionStartsEnded.Check(t, "Workflow.Faults.VersionStartsEnded.plant_starts_out")
}

func TestLean_Faults_VersionStartsEnded_refutes(t *testing.T) {
	faultsVersionStartsEnded.Check(t, "Workflow.Faults.VersionStartsEnded.refutes")
}

func TestLean_Faults_VersionStartsEnded_control(t *testing.T) {
	faultsVersionStartsEnded.Check(t, "Workflow.Faults.VersionStartsEnded.control")
}

var faultsCarriedJoinReadsHead = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.CarriedJoinReadsHead",
	"Workflow.Faults.CarriedJoinReadsHead.carried_join_rule",
	"Workflow.Faults.CarriedJoinReadsHead.probe_red",
	"Workflow.Faults.CarriedJoinReadsHead.unmerged_red",
	"Workflow.Faults.CarriedJoinReadsHead.refutes",
	"Workflow.Faults.CarriedJoinReadsHead.control")

func TestLean_Faults_CarriedJoinReadsHead_carried_join_rule(t *testing.T) {
	faultsCarriedJoinReadsHead.Check(t, "Workflow.Faults.CarriedJoinReadsHead.carried_join_rule")
}

func TestLean_Faults_CarriedJoinReadsHead_probe_red(t *testing.T) {
	faultsCarriedJoinReadsHead.Check(t, "Workflow.Faults.CarriedJoinReadsHead.probe_red")
}

func TestLean_Faults_CarriedJoinReadsHead_unmerged_red(t *testing.T) {
	faultsCarriedJoinReadsHead.Check(t, "Workflow.Faults.CarriedJoinReadsHead.unmerged_red")
}

func TestLean_Faults_CarriedJoinReadsHead_refutes(t *testing.T) {
	faultsCarriedJoinReadsHead.Check(t, "Workflow.Faults.CarriedJoinReadsHead.refutes")
}

func TestLean_Faults_CarriedJoinReadsHead_control(t *testing.T) {
	faultsCarriedJoinReadsHead.Check(t, "Workflow.Faults.CarriedJoinReadsHead.control")
}

var faultsKeptStartsBare = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.KeptStartsBare",
	"Workflow.Faults.KeptStartsBare.kept_rule",
	"Workflow.Faults.KeptStartsBare.plant_bare",
	"Workflow.Faults.KeptStartsBare.probe_green",
	"Workflow.Faults.KeptStartsBare.refutes",
	"Workflow.Faults.KeptStartsBare.control")

func TestLean_Faults_KeptStartsBare_kept_rule(t *testing.T) {
	faultsKeptStartsBare.Check(t, "Workflow.Faults.KeptStartsBare.kept_rule")
}

func TestLean_Faults_KeptStartsBare_plant_bare(t *testing.T) {
	faultsKeptStartsBare.Check(t, "Workflow.Faults.KeptStartsBare.plant_bare")
}

func TestLean_Faults_KeptStartsBare_probe_green(t *testing.T) {
	faultsKeptStartsBare.Check(t, "Workflow.Faults.KeptStartsBare.probe_green")
}

func TestLean_Faults_KeptStartsBare_refutes(t *testing.T) {
	faultsKeptStartsBare.Check(t, "Workflow.Faults.KeptStartsBare.refutes")
}

func TestLean_Faults_KeptStartsBare_control(t *testing.T) {
	faultsKeptStartsBare.Check(t, "Workflow.Faults.KeptStartsBare.control")
}

var faultsCarriedAttestListed = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.CarriedAttestListed",
	"Workflow.Faults.CarriedAttestListed.attest_rule",
	"Workflow.Faults.CarriedAttestListed.plant_listed",
	"Workflow.Faults.CarriedAttestListed.probe_green",
	"Workflow.Faults.CarriedAttestListed.refutes",
	"Workflow.Faults.CarriedAttestListed.control")

func TestLean_Faults_CarriedAttestListed_attest_rule(t *testing.T) {
	faultsCarriedAttestListed.Check(t, "Workflow.Faults.CarriedAttestListed.attest_rule")
}

func TestLean_Faults_CarriedAttestListed_plant_listed(t *testing.T) {
	faultsCarriedAttestListed.Check(t, "Workflow.Faults.CarriedAttestListed.plant_listed")
}

func TestLean_Faults_CarriedAttestListed_probe_green(t *testing.T) {
	faultsCarriedAttestListed.Check(t, "Workflow.Faults.CarriedAttestListed.probe_green")
}

func TestLean_Faults_CarriedAttestListed_refutes(t *testing.T) {
	faultsCarriedAttestListed.Check(t, "Workflow.Faults.CarriedAttestListed.refutes")
}

func TestLean_Faults_CarriedAttestListed_control(t *testing.T) {
	faultsCarriedAttestListed.Check(t, "Workflow.Faults.CarriedAttestListed.control")
}

var faultsLaterStartsKept = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.LaterStartsKept",
	"Workflow.Faults.LaterStartsKept.later_rule",
	"Workflow.Faults.LaterStartsKept.plant_starts_x",
	"Workflow.Faults.LaterStartsKept.probe_green",
	"Workflow.Faults.LaterStartsKept.refutes",
	"Workflow.Faults.LaterStartsKept.control")

func TestLean_Faults_LaterStartsKept_later_rule(t *testing.T) {
	faultsLaterStartsKept.Check(t, "Workflow.Faults.LaterStartsKept.later_rule")
}

func TestLean_Faults_LaterStartsKept_plant_starts_x(t *testing.T) {
	faultsLaterStartsKept.Check(t, "Workflow.Faults.LaterStartsKept.plant_starts_x")
}

func TestLean_Faults_LaterStartsKept_probe_green(t *testing.T) {
	faultsLaterStartsKept.Check(t, "Workflow.Faults.LaterStartsKept.probe_green")
}

func TestLean_Faults_LaterStartsKept_refutes(t *testing.T) {
	faultsLaterStartsKept.Check(t, "Workflow.Faults.LaterStartsKept.refutes")
}

func TestLean_Faults_LaterStartsKept_control(t *testing.T) {
	faultsLaterStartsKept.Check(t, "Workflow.Faults.LaterStartsKept.control")
}

var faultsEndedMarksNothing = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.EndedMarksNothing",
	"Workflow.Faults.EndedMarksNothing.route_rule",
	"Workflow.Faults.EndedMarksNothing.plant_unmarked",
	"Workflow.Faults.EndedMarksNothing.refutes",
	"Workflow.Faults.EndedMarksNothing.control")

func TestLean_Faults_EndedMarksNothing_route_rule(t *testing.T) {
	faultsEndedMarksNothing.Check(t, "Workflow.Faults.EndedMarksNothing.route_rule")
}

func TestLean_Faults_EndedMarksNothing_plant_unmarked(t *testing.T) {
	faultsEndedMarksNothing.Check(t, "Workflow.Faults.EndedMarksNothing.plant_unmarked")
}

func TestLean_Faults_EndedMarksNothing_refutes(t *testing.T) {
	faultsEndedMarksNothing.Check(t, "Workflow.Faults.EndedMarksNothing.refutes")
}

func TestLean_Faults_EndedMarksNothing_control(t *testing.T) {
	faultsEndedMarksNothing.Check(t, "Workflow.Faults.EndedMarksNothing.control")
}

var faultsSinkMovedReadsDone = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.SinkMovedReadsDone",
	"Workflow.Faults.SinkMovedReadsDone.written_rule",
	"Workflow.Faults.SinkMovedReadsDone.plant_reads_done",
	"Workflow.Faults.SinkMovedReadsDone.refutes",
	"Workflow.Faults.SinkMovedReadsDone.control")

func TestLean_Faults_SinkMovedReadsDone_written_rule(t *testing.T) {
	faultsSinkMovedReadsDone.Check(t, "Workflow.Faults.SinkMovedReadsDone.written_rule")
}

func TestLean_Faults_SinkMovedReadsDone_plant_reads_done(t *testing.T) {
	faultsSinkMovedReadsDone.Check(t, "Workflow.Faults.SinkMovedReadsDone.plant_reads_done")
}

func TestLean_Faults_SinkMovedReadsDone_refutes(t *testing.T) {
	faultsSinkMovedReadsDone.Check(t, "Workflow.Faults.SinkMovedReadsDone.refutes")
}

func TestLean_Faults_SinkMovedReadsDone_control(t *testing.T) {
	faultsSinkMovedReadsDone.Check(t, "Workflow.Faults.SinkMovedReadsDone.control")
}

var faultsUnmarkedEndStarts = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.UnmarkedEndStarts",
	"Workflow.Faults.UnmarkedEndStarts.gap_rule",
	"Workflow.Faults.UnmarkedEndStarts.plant_starts_x",
	"Workflow.Faults.UnmarkedEndStarts.probe_green",
	"Workflow.Faults.UnmarkedEndStarts.refutes",
	"Workflow.Faults.UnmarkedEndStarts.control")

func TestLean_Faults_UnmarkedEndStarts_gap_rule(t *testing.T) {
	faultsUnmarkedEndStarts.Check(t, "Workflow.Faults.UnmarkedEndStarts.gap_rule")
}

func TestLean_Faults_UnmarkedEndStarts_plant_starts_x(t *testing.T) {
	faultsUnmarkedEndStarts.Check(t, "Workflow.Faults.UnmarkedEndStarts.plant_starts_x")
}

func TestLean_Faults_UnmarkedEndStarts_probe_green(t *testing.T) {
	faultsUnmarkedEndStarts.Check(t, "Workflow.Faults.UnmarkedEndStarts.probe_green")
}

func TestLean_Faults_UnmarkedEndStarts_refutes(t *testing.T) {
	faultsUnmarkedEndStarts.Check(t, "Workflow.Faults.UnmarkedEndStarts.refutes")
}

func TestLean_Faults_UnmarkedEndStarts_control(t *testing.T) {
	faultsUnmarkedEndStarts.Check(t, "Workflow.Faults.UnmarkedEndStarts.control")
}

var faultsStartReadyUnguarded = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.StartReadyUnguarded",
	"Workflow.Faults.StartReadyUnguarded.start_rule",
	"Workflow.Faults.StartReadyUnguarded.plant_starts",
	"Workflow.Faults.StartReadyUnguarded.refutes",
	"Workflow.Faults.StartReadyUnguarded.control")

func TestLean_Faults_StartReadyUnguarded_start_rule(t *testing.T) {
	faultsStartReadyUnguarded.Check(t, "Workflow.Faults.StartReadyUnguarded.start_rule")
}

func TestLean_Faults_StartReadyUnguarded_plant_starts(t *testing.T) {
	faultsStartReadyUnguarded.Check(t, "Workflow.Faults.StartReadyUnguarded.plant_starts")
}

func TestLean_Faults_StartReadyUnguarded_refutes(t *testing.T) {
	faultsStartReadyUnguarded.Check(t, "Workflow.Faults.StartReadyUnguarded.refutes")
}

func TestLean_Faults_StartReadyUnguarded_control(t *testing.T) {
	faultsStartReadyUnguarded.Check(t, "Workflow.Faults.StartReadyUnguarded.control")
}

var faultsReturnKeepsMark = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReturnKeepsMark",
	"Workflow.Faults.ReturnKeepsMark.return_rule",
	"Workflow.Faults.ReturnKeepsMark.plant_omits",
	"Workflow.Faults.ReturnKeepsMark.refutes",
	"Workflow.Faults.ReturnKeepsMark.control")

func TestLean_Faults_ReturnKeepsMark_return_rule(t *testing.T) {
	faultsReturnKeepsMark.Check(t, "Workflow.Faults.ReturnKeepsMark.return_rule")
}

func TestLean_Faults_ReturnKeepsMark_plant_omits(t *testing.T) {
	faultsReturnKeepsMark.Check(t, "Workflow.Faults.ReturnKeepsMark.plant_omits")
}

func TestLean_Faults_ReturnKeepsMark_refutes(t *testing.T) {
	faultsReturnKeepsMark.Check(t, "Workflow.Faults.ReturnKeepsMark.refutes")
}

func TestLean_Faults_ReturnKeepsMark_control(t *testing.T) {
	faultsReturnKeepsMark.Check(t, "Workflow.Faults.ReturnKeepsMark.control")
}

var witnessesMarkReadByAttester = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.MarkReadByAttester",
	"Workflow.Witnesses.MarkReadByAttester.congr_needs_mark",
	"Workflow.Witnesses.MarkReadByAttester.same_mark_control",
	"Workflow.Witnesses.MarkReadByAttester.agree_needs_mark",
	"Workflow.Witnesses.MarkReadByAttester.return_control",
	"Workflow.Witnesses.MarkReadByAttester.rej_needs_mark",
	"Workflow.Witnesses.MarkReadByAttester.rejoin_control")

func TestLean_Witnesses_MarkReadByAttester_congr_needs_mark(t *testing.T) {
	witnessesMarkReadByAttester.Check(t, "Workflow.Witnesses.MarkReadByAttester.congr_needs_mark")
}

func TestLean_Witnesses_MarkReadByAttester_same_mark_control(t *testing.T) {
	witnessesMarkReadByAttester.Check(t, "Workflow.Witnesses.MarkReadByAttester.same_mark_control")
}

func TestLean_Witnesses_MarkReadByAttester_agree_needs_mark(t *testing.T) {
	witnessesMarkReadByAttester.Check(t, "Workflow.Witnesses.MarkReadByAttester.agree_needs_mark")
}

func TestLean_Witnesses_MarkReadByAttester_return_control(t *testing.T) {
	witnessesMarkReadByAttester.Check(t, "Workflow.Witnesses.MarkReadByAttester.return_control")
}

func TestLean_Witnesses_MarkReadByAttester_rej_needs_mark(t *testing.T) {
	witnessesMarkReadByAttester.Check(t, "Workflow.Witnesses.MarkReadByAttester.rej_needs_mark")
}

func TestLean_Witnesses_MarkReadByAttester_rejoin_control(t *testing.T) {
	witnessesMarkReadByAttester.Check(t, "Workflow.Witnesses.MarkReadByAttester.rejoin_control")
}

// INFRA-6532 S4, the visit guard: a sign-off is of one visit. The plant without the guard moves a task returned or
// rejoined into an acceptance its owner signed off on an earlier visit.
var faultsSignOffStaleVisit = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.SignOffStaleVisit",
	"Workflow.Faults.SignOffStaleVisit.copy_meets",
	"Workflow.Faults.SignOffStaleVisit.refutes",
	"Workflow.Faults.SignOffStaleVisit.differs",
	"Workflow.Faults.SignOffStaleVisit.control",
	"Workflow.Faults.SignOffStaleVisit.copy_meets_rejoin",
	"Workflow.Faults.SignOffStaleVisit.refutes_rejoin",
	"Workflow.Faults.SignOffStaleVisit.differs_rejoin",
	"Workflow.Faults.SignOffStaleVisit.control_rejoin")

func TestLean_Faults_SignOffStaleVisit_copy_meets(t *testing.T) {
	faultsSignOffStaleVisit.Check(t, "Workflow.Faults.SignOffStaleVisit.copy_meets")
}

func TestLean_Faults_SignOffStaleVisit_refutes(t *testing.T) {
	faultsSignOffStaleVisit.Check(t, "Workflow.Faults.SignOffStaleVisit.refutes")
}

func TestLean_Faults_SignOffStaleVisit_differs(t *testing.T) {
	faultsSignOffStaleVisit.Check(t, "Workflow.Faults.SignOffStaleVisit.differs")
}

func TestLean_Faults_SignOffStaleVisit_control(t *testing.T) {
	faultsSignOffStaleVisit.Check(t, "Workflow.Faults.SignOffStaleVisit.control")
}

func TestLean_Faults_SignOffStaleVisit_copy_meets_rejoin(t *testing.T) {
	faultsSignOffStaleVisit.Check(t, "Workflow.Faults.SignOffStaleVisit.copy_meets_rejoin")
}

func TestLean_Faults_SignOffStaleVisit_refutes_rejoin(t *testing.T) {
	faultsSignOffStaleVisit.Check(t, "Workflow.Faults.SignOffStaleVisit.refutes_rejoin")
}

func TestLean_Faults_SignOffStaleVisit_differs_rejoin(t *testing.T) {
	faultsSignOffStaleVisit.Check(t, "Workflow.Faults.SignOffStaleVisit.differs_rejoin")
}

func TestLean_Faults_SignOffStaleVisit_control_rejoin(t *testing.T) {
	faultsSignOffStaleVisit.Check(t, "Workflow.Faults.SignOffStaleVisit.control_rejoin")
}

// INFRA-3570 S4, the acceptance report guard: a worker's report never completes an acceptance's row. Plant A refuses
// the architect's role only; plant B reads the reporting task's own place, not the row the report resolved; plant C
// reads the reported phase, which on the fallback is the run's recorded phase.
var faultsAcceptanceReport = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.AcceptanceReport",
	"Workflow.Faults.AcceptanceReport.copy_meets_A",
	"Workflow.Faults.AcceptanceReport.refutes_A",
	"Workflow.Faults.AcceptanceReport.copy_meets_B",
	"Workflow.Faults.AcceptanceReport.refutes_B",
	"Workflow.Faults.AcceptanceReport.differs",
	"Workflow.Faults.AcceptanceReport.control_late",
	"Workflow.Faults.AcceptanceReport.control_signOff",
	"Workflow.Faults.AcceptanceReport.copy_meets_C",
	"Workflow.Faults.AcceptanceReport.refutes_C",
	"Workflow.Faults.AcceptanceReport.differs_C",
	"Workflow.Faults.AcceptanceReport.control_C",
	"Workflow.Faults.AcceptanceReport.copy_is_real_guard")

func TestLean_Faults_AcceptanceReport_copy_meets_A(t *testing.T) {
	faultsAcceptanceReport.Check(t, "Workflow.Faults.AcceptanceReport.copy_meets_A")
}

func TestLean_Faults_AcceptanceReport_refutes_A(t *testing.T) {
	faultsAcceptanceReport.Check(t, "Workflow.Faults.AcceptanceReport.refutes_A")
}

func TestLean_Faults_AcceptanceReport_copy_meets_B(t *testing.T) {
	faultsAcceptanceReport.Check(t, "Workflow.Faults.AcceptanceReport.copy_meets_B")
}

func TestLean_Faults_AcceptanceReport_refutes_B(t *testing.T) {
	faultsAcceptanceReport.Check(t, "Workflow.Faults.AcceptanceReport.refutes_B")
}

func TestLean_Faults_AcceptanceReport_differs(t *testing.T) {
	faultsAcceptanceReport.Check(t, "Workflow.Faults.AcceptanceReport.differs")
}

func TestLean_Faults_AcceptanceReport_control_late(t *testing.T) {
	faultsAcceptanceReport.Check(t, "Workflow.Faults.AcceptanceReport.control_late")
}

func TestLean_Faults_AcceptanceReport_control_signOff(t *testing.T) {
	faultsAcceptanceReport.Check(t, "Workflow.Faults.AcceptanceReport.control_signOff")
}

func TestLean_Faults_AcceptanceReport_copy_meets_C(t *testing.T) {
	faultsAcceptanceReport.Check(t, "Workflow.Faults.AcceptanceReport.copy_meets_C")
}

func TestLean_Faults_AcceptanceReport_refutes_C(t *testing.T) {
	faultsAcceptanceReport.Check(t, "Workflow.Faults.AcceptanceReport.refutes_C")
}

func TestLean_Faults_AcceptanceReport_differs_C(t *testing.T) {
	faultsAcceptanceReport.Check(t, "Workflow.Faults.AcceptanceReport.differs_C")
}

func TestLean_Faults_AcceptanceReport_control_C(t *testing.T) {
	faultsAcceptanceReport.Check(t, "Workflow.Faults.AcceptanceReport.control_C")
}

func TestLean_Faults_AcceptanceReport_copy_is_real_guard(t *testing.T) {
	faultsAcceptanceReport.Check(t, "Workflow.Faults.AcceptanceReport.copy_is_real_guard")
}
