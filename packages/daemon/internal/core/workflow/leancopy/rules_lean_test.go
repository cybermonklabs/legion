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
	"Workflow.Witnesses.RevokeInputs.verifying_input_revoked",
	"Workflow.Witnesses.RevokeInputs.on_main_input_skipped",
	"Workflow.Witnesses.RevokeInputs.all_on_main_refused",
	"Workflow.Witnesses.RevokeInputs.all_on_main_refused_rule",
	"Workflow.Witnesses.RevokeInputs.done_again_through_finishAttested")

func TestLean_Witnesses_RevokeInputs_done_input_revoked(t *testing.T) {
	witnessesRevokeInputs.Check(t, "Workflow.Witnesses.RevokeInputs.done_input_revoked")
}

func TestLean_Witnesses_RevokeInputs_verifying_input_revoked(t *testing.T) {
	witnessesRevokeInputs.Check(t, "Workflow.Witnesses.RevokeInputs.verifying_input_revoked")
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
	"Workflow.LackingRules.gate_shut_on_lacking",
	"Workflow.LackingRules.inputsDone_holds_no_dependent",
	"Workflow.LackingRules.merged_outside_stands")

func TestLean_LackingRules_returnLacking_spec(t *testing.T) {
	lackingRules.Check(t, "Workflow.LackingRules.returnLacking_spec")
}

func TestLean_LackingRules_returnLacking_returns(t *testing.T) {
	lackingRules.Check(t, "Workflow.LackingRules.returnLacking_returns")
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

var faultsMergedGateUnloaded = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.MergedGateUnloaded",
	"Workflow.Faults.MergedGateUnloaded.unloaded_owes_merger",
	"Workflow.Faults.MergedGateUnloaded.control",
	"Workflow.Faults.MergedGateUnloaded.refutes")

func TestLean_Faults_MergedGateUnloaded_unloaded_owes_merger(t *testing.T) {
	faultsMergedGateUnloaded.Check(t, "Workflow.Faults.MergedGateUnloaded.unloaded_owes_merger")
}

func TestLean_Faults_MergedGateUnloaded_control(t *testing.T) {
	faultsMergedGateUnloaded.Check(t, "Workflow.Faults.MergedGateUnloaded.control")
}

func TestLean_Faults_MergedGateUnloaded_refutes(t *testing.T) {
	faultsMergedGateUnloaded.Check(t, "Workflow.Faults.MergedGateUnloaded.refutes")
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

var mergedRejectionRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.MergedRejectionRules",
	"Workflow.MergedRejectionRules.rejectedAttestation_rule",
	"Workflow.MergedRejectionRules.tellRejection_rule")

func TestLean_MergedRejectionRules_rejectedAttestation_rule(t *testing.T) {
	mergedRejectionRules.Check(t, "Workflow.MergedRejectionRules.rejectedAttestation_rule")
}

func TestLean_MergedRejectionRules_tellRejection_rule(t *testing.T) {
	mergedRejectionRules.Check(t, "Workflow.MergedRejectionRules.tellRejection_rule")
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

var faultsMergedStands = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.MergedStands",
	"Workflow.Faults.MergedStands.controls",
	"Workflow.Faults.MergedStands.site1_control",
	"Workflow.Faults.MergedStands.refutes_pull_request")

func TestLean_Faults_MergedStands_controls(t *testing.T) {
	faultsMergedStands.Check(t, "Workflow.Faults.MergedStands.controls")
}

func TestLean_Faults_MergedStands_site1_control(t *testing.T) {
	faultsMergedStands.Check(t, "Workflow.Faults.MergedStands.site1_control")
}

func TestLean_Faults_MergedStands_refutes_pull_request(t *testing.T) {
	faultsMergedStands.Check(t, "Workflow.Faults.MergedStands.refutes_pull_request")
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

var settleRepeat = leanlink.NewTheorems("../../lean", "Cores.Workflow.SettleRepeat",
	"Workflow.SettleRepeat.settleRounds_stop",
	"Workflow.SettleRepeat.settle_of_pass_eq")

func TestLean_SettleRepeat_settleRounds_stop(t *testing.T) {
	settleRepeat.Check(t, "Workflow.SettleRepeat.settleRounds_stop")
}

func TestLean_SettleRepeat_settle_of_pass_eq(t *testing.T) {
	settleRepeat.Check(t, "Workflow.SettleRepeat.settle_of_pass_eq")
}

var settleWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.SettleWaits",
	"Workflow.SettleWaits.waits_pass",
	"Workflow.SettleWaits.waits_settle")

func TestLean_SettleWaits_waits_pass(t *testing.T) {
	settleWaits.Check(t, "Workflow.SettleWaits.waits_pass")
}

func TestLean_SettleWaits_waits_settle(t *testing.T) {
	settleWaits.Check(t, "Workflow.SettleWaits.waits_settle")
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

var settleStill = leanlink.NewTheorems("../../lean", "Cores.Workflow.SettleStill",
	"Workflow.SettleStill.finished_finish",
	"Workflow.SettleStill.rounds_finished",
	"Workflow.SettleStill.pass_after_still")

func TestLean_SettleStill_finished_finish(t *testing.T) {
	settleStill.Check(t, "Workflow.SettleStill.finished_finish")
}

func TestLean_SettleStill_rounds_finished(t *testing.T) {
	settleStill.Check(t, "Workflow.SettleStill.rounds_finished")
}

func TestLean_SettleStill_pass_after_still(t *testing.T) {
	settleStill.Check(t, "Workflow.SettleStill.pass_after_still")
}

var settleFixpoint = leanlink.NewTheorems("../../lean", "Cores.Workflow.SettleFixpoint",
	"Workflow.SettleFixpoint.settle_pass_quiet",
	"Workflow.SettleFixpoint.moves_lower_waits",
	"Workflow.SettleFixpoint.reenters_lower_waits",
	"Workflow.SettleFixpoint.settle_bound",
	"Workflow.SettleFixpoint.settle_fixpoint",
	"Workflow.SettleFixpoint.settle_again",
	"Workflow.SettleFixpoint.settle_repeats",
	"Workflow.SettleFixpoint.settle_again_still",
	"Workflow.SettleFixpoint.settle_fixpoint_parts")

func TestLean_SettleFixpoint_settle_pass_quiet(t *testing.T) {
	settleFixpoint.Check(t, "Workflow.SettleFixpoint.settle_pass_quiet")
}

func TestLean_SettleFixpoint_moves_lower_waits(t *testing.T) {
	settleFixpoint.Check(t, "Workflow.SettleFixpoint.moves_lower_waits")
}

func TestLean_SettleFixpoint_reenters_lower_waits(t *testing.T) {
	settleFixpoint.Check(t, "Workflow.SettleFixpoint.reenters_lower_waits")
}

func TestLean_SettleFixpoint_settle_bound(t *testing.T) {
	settleFixpoint.Check(t, "Workflow.SettleFixpoint.settle_bound")
}

func TestLean_SettleFixpoint_settle_fixpoint(t *testing.T) {
	settleFixpoint.Check(t, "Workflow.SettleFixpoint.settle_fixpoint")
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

var reportRuleSettle = leanlink.NewTheorems("../../lean", "Cores.Workflow.ReportRuleSettle",
	"Workflow.settle_repeats_to",
	"Workflow.settleRepeatsTo_iff")

func TestLean_settle_repeats_to(t *testing.T) {
	reportRuleSettle.Check(t, "Workflow.settle_repeats_to")
}

func TestLean_settleRepeatsTo_iff(t *testing.T) {
	reportRuleSettle.Check(t, "Workflow.settleRepeatsTo_iff")
}

var settlePassesRepeated = leanlink.NewTheorems("../../lean", "Cores.Workflow.SettlePasses",
	"Workflow.SettlePasses.pass_settled",
	"Workflow.SettlePasses.copy_repeated",
	"Workflow.SettlePasses.settled_eq_pass",
	"Workflow.SettlePasses.AttestationsRepeated.is_the_copy")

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

var coverSpec = leanlink.NewTheorems("../../lean", "Cores.Workflow.CoverSpec",
	"Workflow.DoneOnly.stale_not_covered")

func TestLean_CoverSpec_stale_not_covered(t *testing.T) {
	coverSpec.Check(t, "Workflow.DoneOnly.stale_not_covered")
}

var staleEvidenceRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.StaleEvidenceRules",
	"Workflow.StaleEvidence.ownEvidenceStale_iff",
	"Workflow.StaleEvidence.pass_rejoins_stale",
	"Workflow.StaleEvidence.settle_rejoins_stale",
	"Workflow.StaleEvidence.settle_leaves_no_stale",
	"Workflow.StaleEvidence.stale_once",
	"Workflow.StaleEvidence.rerun_rejoins_done",
	"Workflow.StaleEvidence.settle_waits_on_rerun_need",
	"Workflow.StaleEvidence.settle_leaves_no_stale_done",
	"Workflow.StaleEvidence.gate_shut_on_rerun")

func TestLean_StaleEvidenceRules_ownEvidenceStale_iff(t *testing.T) {
	staleEvidenceRules.Check(t, "Workflow.StaleEvidence.ownEvidenceStale_iff")
}

func TestLean_StaleEvidenceRules_pass_rejoins_stale(t *testing.T) {
	staleEvidenceRules.Check(t, "Workflow.StaleEvidence.pass_rejoins_stale")
}

func TestLean_StaleEvidenceRules_settle_rejoins_stale(t *testing.T) {
	staleEvidenceRules.Check(t, "Workflow.StaleEvidence.settle_rejoins_stale")
}

func TestLean_StaleEvidenceRules_settle_leaves_no_stale(t *testing.T) {
	staleEvidenceRules.Check(t, "Workflow.StaleEvidence.settle_leaves_no_stale")
}

func TestLean_StaleEvidenceRules_stale_once(t *testing.T) {
	staleEvidenceRules.Check(t, "Workflow.StaleEvidence.stale_once")
}

var faultsStaleEvidenceStalls = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.StaleEvidenceStalls",
	"Workflow.Faults.StaleEvidenceStalls.rejoin_rule",
	"Workflow.Faults.StaleEvidenceStalls.route_open",
	"Workflow.Faults.StaleEvidenceStalls.route_finished",
	"Workflow.Faults.StaleEvidenceStalls.facts",
	"Workflow.Faults.StaleEvidenceStalls.controls",
	"Workflow.Faults.StaleEvidenceStalls.refutes_open",
	"Workflow.Faults.StaleEvidenceStalls.refutes_finished",
	"Workflow.Faults.StaleEvidenceStalls.second_rerun_same_head")

func TestLean_Faults_StaleEvidenceStalls_rejoin_rule(t *testing.T) {
	faultsStaleEvidenceStalls.Check(t, "Workflow.Faults.StaleEvidenceStalls.rejoin_rule")
}

func TestLean_Faults_StaleEvidenceStalls_route_open(t *testing.T) {
	faultsStaleEvidenceStalls.Check(t, "Workflow.Faults.StaleEvidenceStalls.route_open")
}

func TestLean_Faults_StaleEvidenceStalls_route_finished(t *testing.T) {
	faultsStaleEvidenceStalls.Check(t, "Workflow.Faults.StaleEvidenceStalls.route_finished")
}

func TestLean_Faults_StaleEvidenceStalls_facts(t *testing.T) {
	faultsStaleEvidenceStalls.Check(t, "Workflow.Faults.StaleEvidenceStalls.facts")
}

func TestLean_Faults_StaleEvidenceStalls_controls(t *testing.T) {
	faultsStaleEvidenceStalls.Check(t, "Workflow.Faults.StaleEvidenceStalls.controls")
}

func TestLean_Faults_StaleEvidenceStalls_refutes_open(t *testing.T) {
	faultsStaleEvidenceStalls.Check(t, "Workflow.Faults.StaleEvidenceStalls.refutes_open")
}

func TestLean_Faults_StaleEvidenceStalls_refutes_finished(t *testing.T) {
	faultsStaleEvidenceStalls.Check(t, "Workflow.Faults.StaleEvidenceStalls.refutes_finished")
}

func TestLean_Faults_StaleEvidenceStalls_second_rerun_same_head(t *testing.T) {
	faultsStaleEvidenceStalls.Check(t, "Workflow.Faults.StaleEvidenceStalls.second_rerun_same_head")
}

var faultsFinishedAttesterUncovered = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.FinishedAttesterUncovered",
	"Workflow.Faults.FinishedAttesterUncovered.facts",
	"Workflow.Faults.FinishedAttesterUncovered.controls",
	"Workflow.Faults.FinishedAttesterUncovered.refutes")

func TestLean_Faults_FinishedAttesterUncovered_facts(t *testing.T) {
	faultsFinishedAttesterUncovered.Check(t, "Workflow.Faults.FinishedAttesterUncovered.facts")
}

func TestLean_Faults_FinishedAttesterUncovered_controls(t *testing.T) {
	faultsFinishedAttesterUncovered.Check(t, "Workflow.Faults.FinishedAttesterUncovered.controls")
}

func TestLean_Faults_FinishedAttesterUncovered_refutes(t *testing.T) {
	faultsFinishedAttesterUncovered.Check(t, "Workflow.Faults.FinishedAttesterUncovered.refutes")
}

var handOffEndsWait = leanlink.NewTheorems("../../lean", "Cores.Workflow.HandOffEndsWait",
	"Workflow.HandOffEndsWait.mem_set_id",
	"Workflow.HandOffEndsWait.handOff_ends_wait",
	"Workflow.HandOffEndsWait.handOff_backed",
	"Workflow.HandOffEndsWait.stale_moves",
	"Workflow.HandOffEndsWait.owed_moves")

func TestLean_HandOffEndsWait_mem_set_id(t *testing.T) {
	handOffEndsWait.Check(t, "Workflow.HandOffEndsWait.mem_set_id")
}

func TestLean_HandOffEndsWait_handOff_ends_wait(t *testing.T) {
	handOffEndsWait.Check(t, "Workflow.HandOffEndsWait.handOff_ends_wait")
}

func TestLean_HandOffEndsWait_handOff_backed(t *testing.T) {
	handOffEndsWait.Check(t, "Workflow.HandOffEndsWait.handOff_backed")
}

func TestLean_HandOffEndsWait_stale_moves(t *testing.T) {
	handOffEndsWait.Check(t, "Workflow.HandOffEndsWait.stale_moves")
}

func TestLean_HandOffEndsWait_owed_moves(t *testing.T) {
	handOffEndsWait.Check(t, "Workflow.HandOffEndsWait.owed_moves")
}

var faultsHandOffKeepsWait = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.HandOffKeepsWait",
	"Workflow.Faults.HandOffKeepsWait.keeps_differs",
	"Workflow.Faults.HandOffKeepsWait.facts",
	"Workflow.Faults.HandOffKeepsWait.stall",
	"Workflow.Faults.HandOffKeepsWait.refutes",
	"Workflow.Faults.HandOffKeepsWait.refutes_rule")

func TestLean_Faults_HandOffKeepsWait_keeps_differs(t *testing.T) {
	faultsHandOffKeepsWait.Check(t, "Workflow.Faults.HandOffKeepsWait.keeps_differs")
}

func TestLean_Faults_HandOffKeepsWait_facts(t *testing.T) {
	faultsHandOffKeepsWait.Check(t, "Workflow.Faults.HandOffKeepsWait.facts")
}

func TestLean_Faults_HandOffKeepsWait_stall(t *testing.T) {
	faultsHandOffKeepsWait.Check(t, "Workflow.Faults.HandOffKeepsWait.stall")
}

func TestLean_Faults_HandOffKeepsWait_refutes(t *testing.T) {
	faultsHandOffKeepsWait.Check(t, "Workflow.Faults.HandOffKeepsWait.refutes")
}

func TestLean_Faults_HandOffKeepsWait_refutes_rule(t *testing.T) {
	faultsHandOffKeepsWait.Check(t, "Workflow.Faults.HandOffKeepsWait.refutes_rule")
}

var faultsOwedKeepsWait = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.OwedKeepsWait",
	"Workflow.Faults.OwedKeepsWait.owed_differs",
	"Workflow.Faults.OwedKeepsWait.facts",
	"Workflow.Faults.OwedKeepsWait.stall",
	"Workflow.Faults.OwedKeepsWait.refutes",
	"Workflow.Faults.OwedKeepsWait.refutes_rule")

func TestLean_Faults_OwedKeepsWait_owed_differs(t *testing.T) {
	faultsOwedKeepsWait.Check(t, "Workflow.Faults.OwedKeepsWait.owed_differs")
}

func TestLean_Faults_OwedKeepsWait_facts(t *testing.T) {
	faultsOwedKeepsWait.Check(t, "Workflow.Faults.OwedKeepsWait.facts")
}

func TestLean_Faults_OwedKeepsWait_stall(t *testing.T) {
	faultsOwedKeepsWait.Check(t, "Workflow.Faults.OwedKeepsWait.stall")
}

func TestLean_Faults_OwedKeepsWait_refutes(t *testing.T) {
	faultsOwedKeepsWait.Check(t, "Workflow.Faults.OwedKeepsWait.refutes")
}

func TestLean_Faults_OwedKeepsWait_refutes_rule(t *testing.T) {
	faultsOwedKeepsWait.Check(t, "Workflow.Faults.OwedKeepsWait.refutes_rule")
}

var witnessesHandOffLegacy = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.HandOffLegacy",
	"Workflow.Witnesses.HandOffLegacy.stale_is_legacy",
	"Workflow.Witnesses.HandOffLegacy.boot_then_handoff",
	"Workflow.Witnesses.HandOffLegacy.handoff_then_boot")

func TestLean_Witnesses_HandOffLegacy_stale_is_legacy(t *testing.T) {
	witnessesHandOffLegacy.Check(t, "Workflow.Witnesses.HandOffLegacy.stale_is_legacy")
}

func TestLean_Witnesses_HandOffLegacy_boot_then_handoff(t *testing.T) {
	witnessesHandOffLegacy.Check(t, "Workflow.Witnesses.HandOffLegacy.boot_then_handoff")
}

func TestLean_Witnesses_HandOffLegacy_handoff_then_boot(t *testing.T) {
	witnessesHandOffLegacy.Check(t, "Workflow.Witnesses.HandOffLegacy.handoff_then_boot")
}

var witnessesSiblingTesters = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.SiblingTesters",
	"Workflow.Witnesses.SiblingTesters.route_finishes",
	"Workflow.Witnesses.SiblingTesters.sD_finishes")

func TestLean_Witnesses_SiblingTesters_route_finishes(t *testing.T) {
	witnessesSiblingTesters.Check(t, "Workflow.Witnesses.SiblingTesters.route_finishes")
}

func TestLean_Witnesses_SiblingTesters_sD_finishes(t *testing.T) {
	witnessesSiblingTesters.Check(t, "Workflow.Witnesses.SiblingTesters.sD_finishes")
}

var attestHeadScope = leanlink.NewTheorems("../../lean", "Cores.Workflow.AttestHeadScope",
	"Workflow.AttestHeadScope.fence_scope",
	"Workflow.AttestHeadScope.fence_kept",
	"Workflow.AttestHeadScope.complete_iff_of_scope",
	"Workflow.AttestHeadScope.tester_finishes",
	"Workflow.AttestHeadScope.readFound_scope")

func TestLean_AttestHeadScope_fence_scope(t *testing.T) {
	attestHeadScope.Check(t, "Workflow.AttestHeadScope.fence_scope")
}

func TestLean_AttestHeadScope_fence_kept(t *testing.T) {
	attestHeadScope.Check(t, "Workflow.AttestHeadScope.fence_kept")
}

func TestLean_AttestHeadScope_complete_iff_of_scope(t *testing.T) {
	attestHeadScope.Check(t, "Workflow.AttestHeadScope.complete_iff_of_scope")
}

func TestLean_AttestHeadScope_tester_finishes(t *testing.T) {
	attestHeadScope.Check(t, "Workflow.AttestHeadScope.tester_finishes")
}

func TestLean_AttestHeadScope_readFound_scope(t *testing.T) {
	attestHeadScope.Check(t, "Workflow.AttestHeadScope.readFound_scope")
}

var faultsSiblingHeadsWait = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.SiblingHeadsWait",
	"Workflow.Faults.SiblingHeadsWait.control",
	"Workflow.Faults.SiblingHeadsWait.refutes")

func TestLean_Faults_SiblingHeadsWait_control(t *testing.T) {
	faultsSiblingHeadsWait.Check(t, "Workflow.Faults.SiblingHeadsWait.control")
}

func TestLean_Faults_SiblingHeadsWait_refutes(t *testing.T) {
	faultsSiblingHeadsWait.Check(t, "Workflow.Faults.SiblingHeadsWait.refutes")
}

func TestLean_SettleFixpoint_settle_fixpoint_parts(t *testing.T) {
	settleFixpoint.Check(t, "Workflow.SettleFixpoint.settle_fixpoint_parts")
}

var rerunDone = leanlink.NewTheorems("../../lean", "Cores.Workflow.RerunDone",
	"Workflow.RerunDone.rerunDone_tasks",
	"Workflow.RerunDone.rerunsDone_guard",
	"Workflow.RerunDone.rerunDone_keeps_done",
	"Workflow.RerunDone.rerunDone_clear",
	"Workflow.RerunDone.rerunDone_idem",
	"Workflow.RerunDone.rerun_stays",
	"Workflow.RerunDone.still_clear",
	"Workflow.RerunDone.joins_settleAt")

func TestLean_RerunDone_rerunDone_tasks(t *testing.T) {
	rerunDone.Check(t, "Workflow.RerunDone.rerunDone_tasks")
}

func TestLean_RerunDone_rerunsDone_guard(t *testing.T) {
	rerunDone.Check(t, "Workflow.RerunDone.rerunsDone_guard")
}

func TestLean_RerunDone_rerunDone_keeps_done(t *testing.T) {
	rerunDone.Check(t, "Workflow.RerunDone.rerunDone_keeps_done")
}

func TestLean_RerunDone_rerunDone_clear(t *testing.T) {
	rerunDone.Check(t, "Workflow.RerunDone.rerunDone_clear")
}

func TestLean_RerunDone_rerunDone_idem(t *testing.T) {
	rerunDone.Check(t, "Workflow.RerunDone.rerunDone_idem")
}

func TestLean_RerunDone_rerun_stays(t *testing.T) {
	rerunDone.Check(t, "Workflow.RerunDone.rerun_stays")
}

func TestLean_RerunDone_still_clear(t *testing.T) {
	rerunDone.Check(t, "Workflow.RerunDone.still_clear")
}

func TestLean_RerunDone_joins_settleAt(t *testing.T) {
	rerunDone.Check(t, "Workflow.RerunDone.joins_settleAt")
}

func TestLean_StaleEvidenceRules_rerun_rejoins_done(t *testing.T) {
	staleEvidenceRules.Check(t, "Workflow.StaleEvidence.rerun_rejoins_done")
}

func TestLean_StaleEvidenceRules_settle_waits_on_rerun_need(t *testing.T) {
	staleEvidenceRules.Check(t, "Workflow.StaleEvidence.settle_waits_on_rerun_need")
}

func TestLean_StaleEvidenceRules_settle_leaves_no_stale_done(t *testing.T) {
	staleEvidenceRules.Check(t, "Workflow.StaleEvidence.settle_leaves_no_stale_done")
}

func TestLean_StaleEvidenceRules_gate_shut_on_rerun(t *testing.T) {
	staleEvidenceRules.Check(t, "Workflow.StaleEvidence.gate_shut_on_rerun")
}

var staleInputOnMain = leanlink.NewTheorems("../../lean", "Cores.Workflow.StaleInputOnMain",
	"Workflow.StaleInputOnMain.stale_input_on_main",
	"Workflow.StaleInputOnMain.stale_input_not_revocable",
	"Workflow.StaleInputOnMain.finishAttested_doneCovered",
	"Workflow.StaleInputOnMain.rerunDone_doneCovered")

func TestLean_StaleInputOnMain_stale_input_on_main(t *testing.T) {
	staleInputOnMain.Check(t, "Workflow.StaleInputOnMain.stale_input_on_main")
}

func TestLean_StaleInputOnMain_stale_input_not_revocable(t *testing.T) {
	staleInputOnMain.Check(t, "Workflow.StaleInputOnMain.stale_input_not_revocable")
}

func TestLean_StaleInputOnMain_finishAttested_doneCovered(t *testing.T) {
	staleInputOnMain.Check(t, "Workflow.StaleInputOnMain.finishAttested_doneCovered")
}

func TestLean_StaleInputOnMain_rerunDone_doneCovered(t *testing.T) {
	staleInputOnMain.Check(t, "Workflow.StaleInputOnMain.rerunDone_doneCovered")
}

var faultsRerunGuard = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RerunGuard",
	"Workflow.Faults.RerunGuard.guard_rule",
	"Workflow.Faults.RerunGuard.order_rule",
	"Workflow.Faults.RerunGuard.facts",
	"Workflow.Faults.RerunGuard.facts_order",
	"Workflow.Faults.RerunGuard.controls",
	"Workflow.Faults.RerunGuard.controls_order",
	"Workflow.Faults.RerunGuard.refutes_outOfFlow",
	"Workflow.Faults.RerunGuard.refutes_verifying",
	"Workflow.Faults.RerunGuard.refutes_order")

func TestLean_Faults_RerunGuard_guard_rule(t *testing.T) {
	faultsRerunGuard.Check(t, "Workflow.Faults.RerunGuard.guard_rule")
}

func TestLean_Faults_RerunGuard_order_rule(t *testing.T) {
	faultsRerunGuard.Check(t, "Workflow.Faults.RerunGuard.order_rule")
}

func TestLean_Faults_RerunGuard_facts(t *testing.T) {
	faultsRerunGuard.Check(t, "Workflow.Faults.RerunGuard.facts")
}

func TestLean_Faults_RerunGuard_facts_order(t *testing.T) {
	faultsRerunGuard.Check(t, "Workflow.Faults.RerunGuard.facts_order")
}

func TestLean_Faults_RerunGuard_controls(t *testing.T) {
	faultsRerunGuard.Check(t, "Workflow.Faults.RerunGuard.controls")
}

func TestLean_Faults_RerunGuard_controls_order(t *testing.T) {
	faultsRerunGuard.Check(t, "Workflow.Faults.RerunGuard.controls_order")
}

func TestLean_Faults_RerunGuard_refutes_outOfFlow(t *testing.T) {
	faultsRerunGuard.Check(t, "Workflow.Faults.RerunGuard.refutes_outOfFlow")
}

func TestLean_Faults_RerunGuard_refutes_verifying(t *testing.T) {
	faultsRerunGuard.Check(t, "Workflow.Faults.RerunGuard.refutes_verifying")
}

func TestLean_Faults_RerunGuard_refutes_order(t *testing.T) {
	faultsRerunGuard.Check(t, "Workflow.Faults.RerunGuard.refutes_order")
}

var faultsRerunLater = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RerunLater",
	"Workflow.Faults.RerunLater.later_pass",
	"Workflow.Faults.RerunLater.rerun_once",
	"Workflow.Faults.RerunLater.gate_before_later_rerun")

func TestLean_Faults_RerunLater_later_pass(t *testing.T) {
	faultsRerunLater.Check(t, "Workflow.Faults.RerunLater.later_pass")
}

func TestLean_Faults_RerunLater_rerun_once(t *testing.T) {
	faultsRerunLater.Check(t, "Workflow.Faults.RerunLater.rerun_once")
}

func TestLean_Faults_RerunLater_gate_before_later_rerun(t *testing.T) {
	faultsRerunLater.Check(t, "Workflow.Faults.RerunLater.gate_before_later_rerun")
}

var gateUnreadRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.GateUnreadRules",
	"Workflow.GateUnreadRules.gate_attester_unread_joins",
	"Workflow.GateUnreadRules.rejoinsUnread_iff",
	"Workflow.GateUnreadRules.rejoin_cases_disjoint",
	"Workflow.GateUnreadRules.returnLacking_gate_frame",
	"Workflow.GateUnreadRules.merged_stays")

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

var pullHeadRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.PullHeadRules",
	"Workflow.PullHeadRules.moved_returns",
	"Workflow.PullHeadRules.moved_attester_rejoins",
	"Workflow.PullHeadRules.movedCase_iff",
	"Workflow.PullHeadRules.movedRejoins_iff",
	"Workflow.PullHeadRules.moved_read_cases",
	"Workflow.PullHeadRules.stale_review_reenters",
	"Workflow.PullHeadRules.stale_review_leaves_wait",
	"Workflow.PullHeadRules.readAnswer_not_moved")

func TestLean_PullHeadRules_moved_returns(t *testing.T) {
	pullHeadRules.Check(t, "Workflow.PullHeadRules.moved_returns")
}

func TestLean_PullHeadRules_moved_attester_rejoins(t *testing.T) {
	pullHeadRules.Check(t, "Workflow.PullHeadRules.moved_attester_rejoins")
}

func TestLean_PullHeadRules_movedCase_iff(t *testing.T) {
	pullHeadRules.Check(t, "Workflow.PullHeadRules.movedCase_iff")
}

func TestLean_PullHeadRules_movedRejoins_iff(t *testing.T) {
	pullHeadRules.Check(t, "Workflow.PullHeadRules.movedRejoins_iff")
}

func TestLean_PullHeadRules_moved_read_cases(t *testing.T) {
	pullHeadRules.Check(t, "Workflow.PullHeadRules.moved_read_cases")
}

func TestLean_PullHeadRules_stale_review_reenters(t *testing.T) {
	pullHeadRules.Check(t, "Workflow.PullHeadRules.stale_review_reenters")
}

func TestLean_PullHeadRules_stale_review_leaves_wait(t *testing.T) {
	pullHeadRules.Check(t, "Workflow.PullHeadRules.stale_review_leaves_wait")
}

func TestLean_PullHeadRules_readAnswer_not_moved(t *testing.T) {
	pullHeadRules.Check(t, "Workflow.PullHeadRules.readAnswer_not_moved")
}

var witnessesPullHead = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.PullHead",
	"Workflow.Witnesses.PullHead.pullMoved_moves",
	"Workflow.Witnesses.PullHead.approvalBehind_moves",
	"Workflow.Witnesses.PullHead.attesterMoved_rejoins",
	"Workflow.Witnesses.PullHead.gate_moved_rejoins",
	"Workflow.Witnesses.PullHead.gate_atHead_moves",
	"Workflow.Witnesses.PullHead.readAnswer_guard")

func TestLean_Witnesses_PullHead_pullMoved_moves(t *testing.T) {
	witnessesPullHead.Check(t, "Workflow.Witnesses.PullHead.pullMoved_moves")
}

func TestLean_Witnesses_PullHead_approvalBehind_moves(t *testing.T) {
	witnessesPullHead.Check(t, "Workflow.Witnesses.PullHead.approvalBehind_moves")
}

func TestLean_Witnesses_PullHead_attesterMoved_rejoins(t *testing.T) {
	witnessesPullHead.Check(t, "Workflow.Witnesses.PullHead.attesterMoved_rejoins")
}

func TestLean_Witnesses_PullHead_gate_moved_rejoins(t *testing.T) {
	witnessesPullHead.Check(t, "Workflow.Witnesses.PullHead.gate_moved_rejoins")
}

func TestLean_Witnesses_PullHead_gate_atHead_moves(t *testing.T) {
	witnessesPullHead.Check(t, "Workflow.Witnesses.PullHead.gate_atHead_moves")
}

func TestLean_Witnesses_PullHead_readAnswer_guard(t *testing.T) {
	witnessesPullHead.Check(t, "Workflow.Witnesses.PullHead.readAnswer_guard")
}

var faultsPullMovedStays = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.PullMovedStays",
	"Workflow.Faults.PullMovedStays.control",
	"Workflow.Faults.PullMovedStays.refutes",
	"Workflow.Faults.PullMovedStays.refutes_attester",
	"Workflow.Faults.PullMovedStays.control_gate",
	"Workflow.Faults.PullMovedStays.refutes_gate")

func TestLean_Faults_PullMovedStays_control(t *testing.T) {
	faultsPullMovedStays.Check(t, "Workflow.Faults.PullMovedStays.control")
}

func TestLean_Faults_PullMovedStays_refutes(t *testing.T) {
	faultsPullMovedStays.Check(t, "Workflow.Faults.PullMovedStays.refutes")
}

func TestLean_Faults_PullMovedStays_refutes_attester(t *testing.T) {
	faultsPullMovedStays.Check(t, "Workflow.Faults.PullMovedStays.refutes_attester")
}

func TestLean_Faults_PullMovedStays_control_gate(t *testing.T) {
	faultsPullMovedStays.Check(t, "Workflow.Faults.PullMovedStays.control_gate")
}

func TestLean_Faults_PullMovedStays_refutes_gate(t *testing.T) {
	faultsPullMovedStays.Check(t, "Workflow.Faults.PullMovedStays.refutes_gate")
}

var faultsApprovalBehindWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ApprovalBehindWaits",
	"Workflow.Faults.ApprovalBehindWaits.control",
	"Workflow.Faults.ApprovalBehindWaits.refutes")

func TestLean_Faults_ApprovalBehindWaits_control(t *testing.T) {
	faultsApprovalBehindWaits.Check(t, "Workflow.Faults.ApprovalBehindWaits.control")
}

func TestLean_Faults_ApprovalBehindWaits_refutes(t *testing.T) {
	faultsApprovalBehindWaits.Check(t, "Workflow.Faults.ApprovalBehindWaits.refutes")
}

var faultsHeadsUnrecorded = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.HeadsUnrecorded",
	"Workflow.Faults.HeadsUnrecorded.rule",
	"Workflow.Faults.HeadsUnrecorded.join_waiting_refused_case",
	"Workflow.Faults.HeadsUnrecorded.old_rule_refuted",
	"Workflow.Faults.HeadsUnrecorded.facts",
	"Workflow.Faults.HeadsUnrecorded.controls",
	"Workflow.Faults.HeadsUnrecorded.refutes")

func TestLean_Faults_HeadsUnrecorded_rule(t *testing.T) {
	faultsHeadsUnrecorded.Check(t, "Workflow.Faults.HeadsUnrecorded.rule")
}

func TestLean_Faults_HeadsUnrecorded_join_waiting_refused_case(t *testing.T) {
	faultsHeadsUnrecorded.Check(t, "Workflow.Faults.HeadsUnrecorded.join_waiting_refused_case")
}

func TestLean_Faults_HeadsUnrecorded_old_rule_refuted(t *testing.T) {
	faultsHeadsUnrecorded.Check(t, "Workflow.Faults.HeadsUnrecorded.old_rule_refuted")
}

func TestLean_Faults_HeadsUnrecorded_facts(t *testing.T) {
	faultsHeadsUnrecorded.Check(t, "Workflow.Faults.HeadsUnrecorded.facts")
}

func TestLean_Faults_HeadsUnrecorded_controls(t *testing.T) {
	faultsHeadsUnrecorded.Check(t, "Workflow.Faults.HeadsUnrecorded.controls")
}

func TestLean_Faults_HeadsUnrecorded_refutes(t *testing.T) {
	faultsHeadsUnrecorded.Check(t, "Workflow.Faults.HeadsUnrecorded.refutes")
}

var reviewHandler = leanlink.NewTheorems("../../lean", "Cores.Workflow.ReviewHandler",
	"Workflow.ReviewHandler.handler_leaves_unstood",
	"Workflow.ReviewHandler.route_rejoins",
	"Workflow.ReviewHandler.sheet_state_moves",
	"Workflow.ReviewHandler.handler_cases")

func TestLean_ReviewHandler_handler_leaves_unstood(t *testing.T) {
	reviewHandler.Check(t, "Workflow.ReviewHandler.handler_leaves_unstood")
}

func TestLean_ReviewHandler_route_rejoins(t *testing.T) {
	reviewHandler.Check(t, "Workflow.ReviewHandler.route_rejoins")
}

func TestLean_ReviewHandler_sheet_state_moves(t *testing.T) {
	reviewHandler.Check(t, "Workflow.ReviewHandler.sheet_state_moves")
}

func TestLean_ReviewHandler_handler_cases(t *testing.T) {
	reviewHandler.Check(t, "Workflow.ReviewHandler.handler_cases")
}

var workUnstoodRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.WorkUnstoodRules",
	"Workflow.WorkUnstood.pass_rejoins_unstood",
	"Workflow.WorkUnstood.settle_rejoins_unstood",
	"Workflow.WorkUnstood.settle_leaves_no_unstood")

func TestLean_WorkUnstoodRules_pass_rejoins_unstood(t *testing.T) {
	workUnstoodRules.Check(t, "Workflow.WorkUnstood.pass_rejoins_unstood")
}

func TestLean_WorkUnstoodRules_settle_rejoins_unstood(t *testing.T) {
	workUnstoodRules.Check(t, "Workflow.WorkUnstood.settle_rejoins_unstood")
}

func TestLean_WorkUnstoodRules_settle_leaves_no_unstood(t *testing.T) {
	workUnstoodRules.Check(t, "Workflow.WorkUnstood.settle_leaves_no_unstood")
}

var faultsWorkUnstoodWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.WorkUnstoodWaits",
	"Workflow.Faults.WorkUnstoodWaits.rule",
	"Workflow.Faults.WorkUnstoodWaits.report_stands",
	"Workflow.Faults.WorkUnstoodWaits.facts",
	"Workflow.Faults.WorkUnstoodWaits.controls",
	"Workflow.Faults.WorkUnstoodWaits.refutes",
	"Workflow.Faults.WorkUnstoodWaits.refutes_time")

func TestLean_Faults_WorkUnstoodWaits_rule(t *testing.T) {
	faultsWorkUnstoodWaits.Check(t, "Workflow.Faults.WorkUnstoodWaits.rule")
}

func TestLean_Faults_WorkUnstoodWaits_report_stands(t *testing.T) {
	faultsWorkUnstoodWaits.Check(t, "Workflow.Faults.WorkUnstoodWaits.report_stands")
}

func TestLean_Faults_WorkUnstoodWaits_facts(t *testing.T) {
	faultsWorkUnstoodWaits.Check(t, "Workflow.Faults.WorkUnstoodWaits.facts")
}

func TestLean_Faults_WorkUnstoodWaits_controls(t *testing.T) {
	faultsWorkUnstoodWaits.Check(t, "Workflow.Faults.WorkUnstoodWaits.controls")
}

func TestLean_Faults_WorkUnstoodWaits_refutes(t *testing.T) {
	faultsWorkUnstoodWaits.Check(t, "Workflow.Faults.WorkUnstoodWaits.refutes")
}

func TestLean_Faults_WorkUnstoodWaits_refutes_time(t *testing.T) {
	faultsWorkUnstoodWaits.Check(t, "Workflow.Faults.WorkUnstoodWaits.refutes_time")
}

var witnessesRerunUnmerged = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.RerunUnmerged",
	"Workflow.Witnesses.RerunUnmerged.rerun_returns_input",
	"Workflow.Witnesses.RerunUnmerged.fact4_refused",
	"Workflow.Witnesses.RerunUnmerged.rerun_ends_unmerged",
	"Workflow.Witnesses.RerunUnmerged.rerun_ends_unmerged_old_false",
	"Workflow.Witnesses.RerunUnmerged.control_no_rerun",
	"Workflow.Witnesses.RerunUnmerged.control_rerun_passes",
	"Workflow.Witnesses.RerunUnmerged.control_rerun_passes_old_false",
	"Workflow.Witnesses.RerunUnmerged.control_no_merge",
	"Workflow.Witnesses.RerunUnmerged.unmerged_after_second_pull_route",
	"Workflow.Witnesses.RerunUnmerged.unmerged_after_second_pull_route_old_false")

func TestLean_Witnesses_RerunUnmerged_rerun_returns_input(t *testing.T) {
	witnessesRerunUnmerged.Check(t, "Workflow.Witnesses.RerunUnmerged.rerun_returns_input")
}

func TestLean_Witnesses_RerunUnmerged_fact4_refused(t *testing.T) {
	witnessesRerunUnmerged.Check(t, "Workflow.Witnesses.RerunUnmerged.fact4_refused")
}

func TestLean_Witnesses_RerunUnmerged_rerun_ends_unmerged(t *testing.T) {
	witnessesRerunUnmerged.Check(t, "Workflow.Witnesses.RerunUnmerged.rerun_ends_unmerged")
}

func TestLean_Witnesses_RerunUnmerged_rerun_ends_unmerged_old_false(t *testing.T) {
	witnessesRerunUnmerged.Check(t, "Workflow.Witnesses.RerunUnmerged.rerun_ends_unmerged_old_false")
}

func TestLean_Witnesses_RerunUnmerged_control_no_rerun(t *testing.T) {
	witnessesRerunUnmerged.Check(t, "Workflow.Witnesses.RerunUnmerged.control_no_rerun")
}

func TestLean_Witnesses_RerunUnmerged_control_rerun_passes(t *testing.T) {
	witnessesRerunUnmerged.Check(t, "Workflow.Witnesses.RerunUnmerged.control_rerun_passes")
}

func TestLean_Witnesses_RerunUnmerged_control_rerun_passes_old_false(t *testing.T) {
	witnessesRerunUnmerged.Check(t, "Workflow.Witnesses.RerunUnmerged.control_rerun_passes_old_false")
}

func TestLean_Witnesses_RerunUnmerged_control_no_merge(t *testing.T) {
	witnessesRerunUnmerged.Check(t, "Workflow.Witnesses.RerunUnmerged.control_no_merge")
}

func TestLean_Witnesses_RerunUnmerged_unmerged_after_second_pull_route(t *testing.T) {
	witnessesRerunUnmerged.Check(t, "Workflow.Witnesses.RerunUnmerged.unmerged_after_second_pull_route")
}

func TestLean_Witnesses_RerunUnmerged_unmerged_after_second_pull_route_old_false(t *testing.T) {
	witnessesRerunUnmerged.Check(t, "Workflow.Witnesses.RerunUnmerged.unmerged_after_second_pull_route_old_false")
}

var witnessesHeadsRoutes = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.HeadsRoutes",
	"Workflow.Witnesses.HeadsRoutes.r1",
	"Workflow.Witnesses.HeadsRoutes.r2",
	"Workflow.Witnesses.HeadsRoutes.r3",
	"Workflow.Witnesses.HeadsRoutes.r4",
	"Workflow.Witnesses.HeadsRoutes.endedRerun_route",
	"Workflow.Witnesses.HeadsRoutes.endChangeNoMerge_route",
	"Workflow.Witnesses.HeadsRoutes.keptRequest_stalls",
	"Workflow.Witnesses.HeadsRoutes.keptChange_moves")

func TestLean_Witnesses_HeadsRoutes_r1(t *testing.T) {
	witnessesHeadsRoutes.Check(t, "Workflow.Witnesses.HeadsRoutes.r1")
}

func TestLean_Witnesses_HeadsRoutes_r2(t *testing.T) {
	witnessesHeadsRoutes.Check(t, "Workflow.Witnesses.HeadsRoutes.r2")
}

func TestLean_Witnesses_HeadsRoutes_r3(t *testing.T) {
	witnessesHeadsRoutes.Check(t, "Workflow.Witnesses.HeadsRoutes.r3")
}

func TestLean_Witnesses_HeadsRoutes_r4(t *testing.T) {
	witnessesHeadsRoutes.Check(t, "Workflow.Witnesses.HeadsRoutes.r4")
}

func TestLean_Witnesses_HeadsRoutes_endedRerun_route(t *testing.T) {
	witnessesHeadsRoutes.Check(t, "Workflow.Witnesses.HeadsRoutes.endedRerun_route")
}

func TestLean_Witnesses_HeadsRoutes_endChangeNoMerge_route(t *testing.T) {
	witnessesHeadsRoutes.Check(t, "Workflow.Witnesses.HeadsRoutes.endChangeNoMerge_route")
}

func TestLean_Witnesses_HeadsRoutes_keptRequest_stalls(t *testing.T) {
	witnessesHeadsRoutes.Check(t, "Workflow.Witnesses.HeadsRoutes.keptRequest_stalls")
}

func TestLean_Witnesses_HeadsRoutes_keptChange_moves(t *testing.T) {
	witnessesHeadsRoutes.Check(t, "Workflow.Witnesses.HeadsRoutes.keptChange_moves")
}

var progressHeads = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressHeads",
	"Workflow.Progress.Heads.factOf_headsKept",
	"Workflow.Progress.Heads.runFacts_headsKept",
	"Workflow.Progress.Heads.acts_headsKept",
	"Workflow.Progress.Heads.close_headsKept",
	"Workflow.Progress.Heads.step_headsKept",
	"Workflow.Progress.Heads.step_endedK",
	"Workflow.Progress.Heads.write_headsKept",
	"Workflow.Progress.Heads.write_startsKept",
	"Workflow.Progress.Heads.write_ended",
	"Workflow.Progress.Heads.write_keptOrEnded",
	"Workflow.Progress.Heads.replan_failHeld",
	"Workflow.Progress.Heads.headsRecorded_of_inv",
	"Workflow.Progress.Heads.headsRecorded_of_keptOrEnded",
	"Workflow.Progress.Heads.reviewOnMain_refuses",
	"Workflow.Progress.Heads.ownMergeOnMain_rejoins",
	"Workflow.Progress.Heads.cx_engineMoveInPlace",
	"Workflow.Progress.Heads.cx_waitAttestHeadless",
	"Workflow.Progress.Heads.cx_foreignRoleReport",
	"Workflow.Progress.Heads.cx_foreignRoleReport_controls",
	"Workflow.Progress.Heads.control_emptyHead",
	"Workflow.Progress.Heads.headless_route")

func TestLean_Progress_Heads_factOf_headsKept(t *testing.T) {
	progressHeads.Check(t, "Workflow.Progress.Heads.factOf_headsKept")
}

func TestLean_Progress_Heads_runFacts_headsKept(t *testing.T) {
	progressHeads.Check(t, "Workflow.Progress.Heads.runFacts_headsKept")
}

func TestLean_Progress_Heads_acts_headsKept(t *testing.T) {
	progressHeads.Check(t, "Workflow.Progress.Heads.acts_headsKept")
}

func TestLean_Progress_Heads_close_headsKept(t *testing.T) {
	progressHeads.Check(t, "Workflow.Progress.Heads.close_headsKept")
}

func TestLean_Progress_Heads_step_headsKept(t *testing.T) {
	progressHeads.Check(t, "Workflow.Progress.Heads.step_headsKept")
}

func TestLean_Progress_Heads_step_endedK(t *testing.T) {
	progressHeads.Check(t, "Workflow.Progress.Heads.step_endedK")
}

func TestLean_Progress_Heads_write_headsKept(t *testing.T) {
	progressHeads.Check(t, "Workflow.Progress.Heads.write_headsKept")
}

func TestLean_Progress_Heads_write_startsKept(t *testing.T) {
	progressHeads.Check(t, "Workflow.Progress.Heads.write_startsKept")
}

func TestLean_Progress_Heads_write_ended(t *testing.T) {
	progressHeads.Check(t, "Workflow.Progress.Heads.write_ended")
}

func TestLean_Progress_Heads_write_keptOrEnded(t *testing.T) {
	progressHeads.Check(t, "Workflow.Progress.Heads.write_keptOrEnded")
}

func TestLean_Progress_Heads_replan_failHeld(t *testing.T) {
	progressHeads.Check(t, "Workflow.Progress.Heads.replan_failHeld")
}

func TestLean_Progress_Heads_headsRecorded_of_inv(t *testing.T) {
	progressHeads.Check(t, "Workflow.Progress.Heads.headsRecorded_of_inv")
}

func TestLean_Progress_Heads_headsRecorded_of_keptOrEnded(t *testing.T) {
	progressHeads.Check(t, "Workflow.Progress.Heads.headsRecorded_of_keptOrEnded")
}

func TestLean_Progress_Heads_reviewOnMain_refuses(t *testing.T) {
	progressHeads.Check(t, "Workflow.Progress.Heads.reviewOnMain_refuses")
}

func TestLean_Progress_Heads_ownMergeOnMain_rejoins(t *testing.T) {
	progressHeads.Check(t, "Workflow.Progress.Heads.ownMergeOnMain_rejoins")
}

func TestLean_Progress_Heads_cx_engineMoveInPlace(t *testing.T) {
	progressHeads.Check(t, "Workflow.Progress.Heads.cx_engineMoveInPlace")
}

func TestLean_Progress_Heads_cx_waitAttestHeadless(t *testing.T) {
	progressHeads.Check(t, "Workflow.Progress.Heads.cx_waitAttestHeadless")
}

func TestLean_Progress_Heads_cx_foreignRoleReport(t *testing.T) {
	progressHeads.Check(t, "Workflow.Progress.Heads.cx_foreignRoleReport")
}

func TestLean_Progress_Heads_cx_foreignRoleReport_controls(t *testing.T) {
	progressHeads.Check(t, "Workflow.Progress.Heads.cx_foreignRoleReport_controls")
}

func TestLean_Progress_Heads_control_emptyHead(t *testing.T) {
	progressHeads.Check(t, "Workflow.Progress.Heads.control_emptyHead")
}

func TestLean_Progress_Heads_headless_route(t *testing.T) {
	progressHeads.Check(t, "Workflow.Progress.Heads.headless_route")
}

var witnessesReachMergeMissing = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.ReachMergeMissing",
	"Workflow.Witnesses.ReachMergeMissing.r2_moves",
	"Workflow.Witnesses.ReachMergeMissing.acts1_ok",
	"Workflow.Witnesses.ReachMergeMissing.acts2_ok",
	"Workflow.Witnesses.ReachMergeMissing.control_full",
	"Workflow.Witnesses.ReachMergeMissing.guard_takes",
	"Workflow.Witnesses.ReachMergeMissing.answer_closes")

func TestLean_Witnesses_ReachMergeMissing_r2_moves(t *testing.T) {
	witnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.r2_moves")
}

func TestLean_Witnesses_ReachMergeMissing_acts1_ok(t *testing.T) {
	witnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.acts1_ok")
}

func TestLean_Witnesses_ReachMergeMissing_acts2_ok(t *testing.T) {
	witnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.acts2_ok")
}

func TestLean_Witnesses_ReachMergeMissing_control_full(t *testing.T) {
	witnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.control_full")
}

func TestLean_Witnesses_ReachMergeMissing_guard_takes(t *testing.T) {
	witnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.guard_takes")
}

func TestLean_Witnesses_ReachMergeMissing_answer_closes(t *testing.T) {
	witnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.answer_closes")
}

var witnessesReachFinishedOnMain = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.ReachFinishedOnMain",
	"Workflow.Witnesses.ReachFinishedOnMain.witness_rerun",
	"Workflow.Witnesses.ReachFinishedOnMain.witness_off_main",
	"Workflow.Witnesses.ReachFinishedOnMain.r5_moves",
	"Workflow.Witnesses.ReachFinishedOnMain.acts2_ok",
	"Workflow.Witnesses.ReachFinishedOnMain.acts3_ok",
	"Workflow.Witnesses.ReachFinishedOnMain.acts5_ok",
	"Workflow.Witnesses.ReachFinishedOnMain.control_not_on_main",
	"Workflow.Witnesses.ReachFinishedOnMain.control_flag_cleared")

func TestLean_Witnesses_ReachFinishedOnMain_witness_rerun(t *testing.T) {
	witnessesReachFinishedOnMain.Check(t, "Workflow.Witnesses.ReachFinishedOnMain.witness_rerun")
}

func TestLean_Witnesses_ReachFinishedOnMain_witness_off_main(t *testing.T) {
	witnessesReachFinishedOnMain.Check(t, "Workflow.Witnesses.ReachFinishedOnMain.witness_off_main")
}

func TestLean_Witnesses_ReachFinishedOnMain_r5_moves(t *testing.T) {
	witnessesReachFinishedOnMain.Check(t, "Workflow.Witnesses.ReachFinishedOnMain.r5_moves")
}

func TestLean_Witnesses_ReachFinishedOnMain_acts2_ok(t *testing.T) {
	witnessesReachFinishedOnMain.Check(t, "Workflow.Witnesses.ReachFinishedOnMain.acts2_ok")
}

func TestLean_Witnesses_ReachFinishedOnMain_acts3_ok(t *testing.T) {
	witnessesReachFinishedOnMain.Check(t, "Workflow.Witnesses.ReachFinishedOnMain.acts3_ok")
}

func TestLean_Witnesses_ReachFinishedOnMain_acts5_ok(t *testing.T) {
	witnessesReachFinishedOnMain.Check(t, "Workflow.Witnesses.ReachFinishedOnMain.acts5_ok")
}

func TestLean_Witnesses_ReachFinishedOnMain_control_not_on_main(t *testing.T) {
	witnessesReachFinishedOnMain.Check(t, "Workflow.Witnesses.ReachFinishedOnMain.control_not_on_main")
}

func TestLean_Witnesses_ReachFinishedOnMain_control_flag_cleared(t *testing.T) {
	witnessesReachFinishedOnMain.Check(t, "Workflow.Witnesses.ReachFinishedOnMain.control_flag_cleared")
}

var evidenceSorted = leanlink.NewTheorems("../../lean", "Cores.Workflow.EvidenceSorted",
	"Workflow.EvidenceSorted.putAttestation_sorted",
	"Workflow.EvidenceSorted.evidenceOf_putAttestation_self",
	"Workflow.EvidenceSorted.evidenceOf_putAttestation_other")

func TestLean_EvidenceSorted_putAttestation_sorted(t *testing.T) {
	evidenceSorted.Check(t, "Workflow.EvidenceSorted.putAttestation_sorted")
}

func TestLean_EvidenceSorted_evidenceOf_putAttestation_self(t *testing.T) {
	evidenceSorted.Check(t, "Workflow.EvidenceSorted.evidenceOf_putAttestation_self")
}

func TestLean_EvidenceSorted_evidenceOf_putAttestation_other(t *testing.T) {
	evidenceSorted.Check(t, "Workflow.EvidenceSorted.evidenceOf_putAttestation_other")
}

var evidenceSortedStep = leanlink.NewTheorems("../../lean", "Cores.Workflow.EvidenceSortedStep",
	"Workflow.EvidenceSortedStep.step_sorted",
	"Workflow.EvidenceSortedStep.unsorted_shadows")

func TestLean_EvidenceSortedStep_step_sorted(t *testing.T) {
	evidenceSortedStep.Check(t, "Workflow.EvidenceSortedStep.step_sorted")
}

func TestLean_EvidenceSortedStep_unsorted_shadows(t *testing.T) {
	evidenceSortedStep.Check(t, "Workflow.EvidenceSortedStep.unsorted_shadows")
}

var headsWalk = leanlink.NewTheorems("../../lean", "Cores.Workflow.HeadsWalk",
	"Workflow.settle_keeps_heads",
	"Workflow.core_event_keeps",
	"Workflow.core_events_keep",
	"Workflow.KeepsHeadsBut.moveOn")

func TestLean_settle_keeps_heads(t *testing.T) {
	headsWalk.Check(t, "Workflow.settle_keeps_heads")
}

func TestLean_core_event_keeps(t *testing.T) {
	headsWalk.Check(t, "Workflow.core_event_keeps")
}

func TestLean_core_events_keep(t *testing.T) {
	headsWalk.Check(t, "Workflow.core_events_keep")
}

func TestLean_KeepsHeadsBut_moveOn(t *testing.T) {
	headsWalk.Check(t, "Workflow.KeepsHeadsBut.moveOn")
}

var staleEvidenceOnce = leanlink.NewTheorems("../../lean", "Cores.Workflow.StaleEvidenceOnce",
	"Workflow.StaleEvidenceOnce.rerun_once",
	"Workflow.StaleEvidenceOnce.pass_writes_current",
	"Workflow.StaleEvidenceOnce.approve_writes_current",
	"Workflow.StaleEvidenceOnce.report_refused_records_nothing",
	"Workflow.StaleEvidenceOnce.onMain_failure_refused",
	"Workflow.StaleEvidenceOnce.fail_outcome",
	"Workflow.StaleEvidenceOnce.afterKeep_frame",
	"Workflow.StaleEvidenceOnce.report_pass_after")

func TestLean_StaleEvidenceOnce_rerun_once(t *testing.T) {
	staleEvidenceOnce.Check(t, "Workflow.StaleEvidenceOnce.rerun_once")
}

func TestLean_StaleEvidenceOnce_pass_writes_current(t *testing.T) {
	staleEvidenceOnce.Check(t, "Workflow.StaleEvidenceOnce.pass_writes_current")
}

func TestLean_StaleEvidenceOnce_approve_writes_current(t *testing.T) {
	staleEvidenceOnce.Check(t, "Workflow.StaleEvidenceOnce.approve_writes_current")
}

func TestLean_StaleEvidenceOnce_report_refused_records_nothing(t *testing.T) {
	staleEvidenceOnce.Check(t, "Workflow.StaleEvidenceOnce.report_refused_records_nothing")
}

func TestLean_StaleEvidenceOnce_onMain_failure_refused(t *testing.T) {
	staleEvidenceOnce.Check(t, "Workflow.StaleEvidenceOnce.onMain_failure_refused")
}

func TestLean_StaleEvidenceOnce_fail_outcome(t *testing.T) {
	staleEvidenceOnce.Check(t, "Workflow.StaleEvidenceOnce.fail_outcome")
}

func TestLean_StaleEvidenceOnce_afterKeep_frame(t *testing.T) {
	staleEvidenceOnce.Check(t, "Workflow.StaleEvidenceOnce.afterKeep_frame")
}

func TestLean_StaleEvidenceOnce_report_pass_after(t *testing.T) {
	staleEvidenceOnce.Check(t, "Workflow.StaleEvidenceOnce.report_pass_after")
}

var witnessesRerunOnce = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.RerunOnce",
	"Workflow.Witnesses.RerunOnce.bound_instance",
	"Workflow.Witnesses.RerunOnce.bound_control",
	"Workflow.Witnesses.RerunOnce.nolater_control")

func TestLean_Witnesses_RerunOnce_bound_instance(t *testing.T) {
	witnessesRerunOnce.Check(t, "Workflow.Witnesses.RerunOnce.bound_instance")
}

func TestLean_Witnesses_RerunOnce_bound_control(t *testing.T) {
	witnessesRerunOnce.Check(t, "Workflow.Witnesses.RerunOnce.bound_control")
}

func TestLean_Witnesses_RerunOnce_nolater_control(t *testing.T) {
	witnessesRerunOnce.Check(t, "Workflow.Witnesses.RerunOnce.nolater_control")
}

var gateLackRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.GateLackRules",
	"Workflow.GateLackRules.gate_lacking_rejoins",
	"Workflow.GateLackRules.gate_lacking_joins",
	"Workflow.GateLackRules.gateReadLacksHead_iff",
	"Workflow.GateLackRules.lackRejoins_iff",
	"Workflow.GateLackRules.rejoinsUnread_split",
	"Workflow.GateLackRules.returnLacking_lack_frame")

func TestLean_GateLackRules_gate_lacking_rejoins(t *testing.T) {
	gateLackRules.Check(t, "Workflow.GateLackRules.gate_lacking_rejoins")
}

func TestLean_GateLackRules_gate_lacking_joins(t *testing.T) {
	gateLackRules.Check(t, "Workflow.GateLackRules.gate_lacking_joins")
}

func TestLean_GateLackRules_gateReadLacksHead_iff(t *testing.T) {
	gateLackRules.Check(t, "Workflow.GateLackRules.gateReadLacksHead_iff")
}

func TestLean_GateLackRules_lackRejoins_iff(t *testing.T) {
	gateLackRules.Check(t, "Workflow.GateLackRules.lackRejoins_iff")
}

func TestLean_GateLackRules_rejoinsUnread_split(t *testing.T) {
	gateLackRules.Check(t, "Workflow.GateLackRules.rejoinsUnread_split")
}

func TestLean_GateLackRules_returnLacking_lack_frame(t *testing.T) {
	gateLackRules.Check(t, "Workflow.GateLackRules.returnLacking_lack_frame")
}

var faultsMergeMissingWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.MergeMissingWaits",
	"Workflow.Faults.MergeMissingWaits.fact1_route",
	"Workflow.Faults.MergeMissingWaits.guard_takes",
	"Workflow.Faults.MergeMissingWaits.route_before",
	"Workflow.Faults.MergeMissingWaits.route",
	"Workflow.Faults.MergeMissingWaits.control_full",
	"Workflow.Faults.MergeMissingWaits.control",
	"Workflow.Faults.MergeMissingWaits.refutes")

func TestLean_Faults_MergeMissingWaits_fact1_route(t *testing.T) {
	faultsMergeMissingWaits.Check(t, "Workflow.Faults.MergeMissingWaits.fact1_route")
}

func TestLean_Faults_MergeMissingWaits_guard_takes(t *testing.T) {
	faultsMergeMissingWaits.Check(t, "Workflow.Faults.MergeMissingWaits.guard_takes")
}

func TestLean_Faults_MergeMissingWaits_route_before(t *testing.T) {
	faultsMergeMissingWaits.Check(t, "Workflow.Faults.MergeMissingWaits.route_before")
}

func TestLean_Faults_MergeMissingWaits_route(t *testing.T) {
	faultsMergeMissingWaits.Check(t, "Workflow.Faults.MergeMissingWaits.route")
}

func TestLean_Faults_MergeMissingWaits_control_full(t *testing.T) {
	faultsMergeMissingWaits.Check(t, "Workflow.Faults.MergeMissingWaits.control_full")
}

func TestLean_Faults_MergeMissingWaits_control(t *testing.T) {
	faultsMergeMissingWaits.Check(t, "Workflow.Faults.MergeMissingWaits.control")
}

func TestLean_Faults_MergeMissingWaits_refutes(t *testing.T) {
	faultsMergeMissingWaits.Check(t, "Workflow.Faults.MergeMissingWaits.refutes")
}

var onMainRerun = leanlink.NewTheorems("../../lean", "Cores.Workflow.OnMainRerun",
	"Workflow.OnMainRerun.rerun_on_main",
	"Workflow.OnMainRerun.rerunsDone_not_at_gate")

func TestLean_OnMainRerun_rerun_on_main(t *testing.T) {
	onMainRerun.Check(t, "Workflow.OnMainRerun.rerun_on_main")
}

func TestLean_OnMainRerun_rerunsDone_not_at_gate(t *testing.T) {
	onMainRerun.Check(t, "Workflow.OnMainRerun.rerunsDone_not_at_gate")
}

var faultsFinishedOnMainRerun = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.FinishedOnMainRerun",
	"Workflow.Faults.FinishedOnMainRerun.finish_rule",
	"Workflow.Faults.FinishedOnMainRerun.facts",
	"Workflow.Faults.FinishedOnMainRerun.stall_b",
	"Workflow.Faults.FinishedOnMainRerun.controls",
	"Workflow.Faults.FinishedOnMainRerun.refutes_rerun_skip",
	"Workflow.Faults.FinishedOnMainRerun.refutes_settle_skip",
	"Workflow.Faults.FinishedOnMainRerun.refutes_finish_skip")

func TestLean_Faults_FinishedOnMainRerun_finish_rule(t *testing.T) {
	faultsFinishedOnMainRerun.Check(t, "Workflow.Faults.FinishedOnMainRerun.finish_rule")
}

func TestLean_Faults_FinishedOnMainRerun_facts(t *testing.T) {
	faultsFinishedOnMainRerun.Check(t, "Workflow.Faults.FinishedOnMainRerun.facts")
}

func TestLean_Faults_FinishedOnMainRerun_stall_b(t *testing.T) {
	faultsFinishedOnMainRerun.Check(t, "Workflow.Faults.FinishedOnMainRerun.stall_b")
}

func TestLean_Faults_FinishedOnMainRerun_controls(t *testing.T) {
	faultsFinishedOnMainRerun.Check(t, "Workflow.Faults.FinishedOnMainRerun.controls")
}

func TestLean_Faults_FinishedOnMainRerun_refutes_rerun_skip(t *testing.T) {
	faultsFinishedOnMainRerun.Check(t, "Workflow.Faults.FinishedOnMainRerun.refutes_rerun_skip")
}

func TestLean_Faults_FinishedOnMainRerun_refutes_settle_skip(t *testing.T) {
	faultsFinishedOnMainRerun.Check(t, "Workflow.Faults.FinishedOnMainRerun.refutes_settle_skip")
}

func TestLean_Faults_FinishedOnMainRerun_refutes_finish_skip(t *testing.T) {
	faultsFinishedOnMainRerun.Check(t, "Workflow.Faults.FinishedOnMainRerun.refutes_finish_skip")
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
	"Workflow.Witnesses.Main9982.merged_gate_moves_false",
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

func TestLean_Witnesses_Main9982_merged_gate_moves_false(t *testing.T) {
	witnessesMain9982.Check(t, "Workflow.Witnesses.Main9982.merged_gate_moves_false")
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
	"Workflow.HeldCompletion.Cases.held_valid_cx",
	"Workflow.HeldCompletion.Cases.settled_refused_cx")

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

func TestLean_HeldCompletion_Cases_held_valid_cx(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.Cases.held_valid_cx")
}

func TestLean_HeldCompletion_Cases_settled_refused_cx(t *testing.T) {
	heldCompletion.Check(t, "Workflow.HeldCompletion.Cases.settled_refused_cx")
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

var faultsReviewOnMainWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewOnMainWaits",
	"Workflow.Faults.ReviewOnMainWaits.rule",
	"Workflow.Faults.ReviewOnMainWaits.refutes",
	"Workflow.Faults.ReviewOnMainWaits.controls")

func TestLean_Faults_ReviewOnMainWaits_rule(t *testing.T) {
	faultsReviewOnMainWaits.Check(t, "Workflow.Faults.ReviewOnMainWaits.rule")
}

func TestLean_Faults_ReviewOnMainWaits_refutes(t *testing.T) {
	faultsReviewOnMainWaits.Check(t, "Workflow.Faults.ReviewOnMainWaits.refutes")
}

func TestLean_Faults_ReviewOnMainWaits_controls(t *testing.T) {
	faultsReviewOnMainWaits.Check(t, "Workflow.Faults.ReviewOnMainWaits.controls")
}

var mergerNoPullRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.MergerNoPullRules",
	"Workflow.MergerNoPullRules.merger_no_pull_refused",
	"Workflow.MergerNoPullRules.merger_report_stays_owed",
	"Workflow.MergerNoPullRules.merger_no_pull_refused_step")

func TestLean_MergerNoPullRules_merger_no_pull_refused(t *testing.T) {
	mergerNoPullRules.Check(t, "Workflow.MergerNoPullRules.merger_no_pull_refused")
}

func TestLean_MergerNoPullRules_merger_report_stays_owed(t *testing.T) {
	mergerNoPullRules.Check(t, "Workflow.MergerNoPullRules.merger_report_stays_owed")
}

func TestLean_MergerNoPullRules_merger_no_pull_refused_step(t *testing.T) {
	mergerNoPullRules.Check(t, "Workflow.MergerNoPullRules.merger_no_pull_refused_step")
}

var faultsMergeAtClosedPull = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.MergeAtClosedPull",
	"Workflow.Faults.MergeAtClosedPull.case_holds",
	"Workflow.Faults.MergeAtClosedPull.route_today",
	"Workflow.Faults.MergeAtClosedPull.route",
	"Workflow.Faults.MergeAtClosedPull.control",
	"Workflow.Faults.MergeAtClosedPull.control_again",
	"Workflow.Faults.MergeAtClosedPull.refutes")

func TestLean_Faults_MergeAtClosedPull_case_holds(t *testing.T) {
	faultsMergeAtClosedPull.Check(t, "Workflow.Faults.MergeAtClosedPull.case_holds")
}

func TestLean_Faults_MergeAtClosedPull_route_today(t *testing.T) {
	faultsMergeAtClosedPull.Check(t, "Workflow.Faults.MergeAtClosedPull.route_today")
}

func TestLean_Faults_MergeAtClosedPull_route(t *testing.T) {
	faultsMergeAtClosedPull.Check(t, "Workflow.Faults.MergeAtClosedPull.route")
}

func TestLean_Faults_MergeAtClosedPull_control(t *testing.T) {
	faultsMergeAtClosedPull.Check(t, "Workflow.Faults.MergeAtClosedPull.control")
}

func TestLean_Faults_MergeAtClosedPull_control_again(t *testing.T) {
	faultsMergeAtClosedPull.Check(t, "Workflow.Faults.MergeAtClosedPull.control_again")
}

func TestLean_Faults_MergeAtClosedPull_refutes(t *testing.T) {
	faultsMergeAtClosedPull.Check(t, "Workflow.Faults.MergeAtClosedPull.refutes")
}

var mergeOnMainRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.MergeOnMainRules",
	"Workflow.MergeOnMainRules.takes_of_onMain",
	"Workflow.MergeOnMainRules.merge_on_main_takes",
	"Workflow.MergeOnMainRules.route_on_main")

func TestLean_MergeOnMainRules_takes_of_onMain(t *testing.T) {
	mergeOnMainRules.Check(t, "Workflow.MergeOnMainRules.takes_of_onMain")
}

func TestLean_MergeOnMainRules_merge_on_main_takes(t *testing.T) {
	mergeOnMainRules.Check(t, "Workflow.MergeOnMainRules.merge_on_main_takes")
}

func TestLean_MergeOnMainRules_route_on_main(t *testing.T) {
	mergeOnMainRules.Check(t, "Workflow.MergeOnMainRules.route_on_main")
}

var faultsMergeOnMainOwesMerger = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.MergeOnMainOwesMerger",
	"Workflow.Faults.MergeOnMainOwesMerger.takes_on_main",
	"Workflow.Faults.MergeOnMainOwesMerger.plant_owes",
	"Workflow.Faults.MergeOnMainOwesMerger.refutes",
	"Workflow.Faults.MergeOnMainOwesMerger.control")

func TestLean_Faults_MergeOnMainOwesMerger_takes_on_main(t *testing.T) {
	faultsMergeOnMainOwesMerger.Check(t, "Workflow.Faults.MergeOnMainOwesMerger.takes_on_main")
}

func TestLean_Faults_MergeOnMainOwesMerger_plant_owes(t *testing.T) {
	faultsMergeOnMainOwesMerger.Check(t, "Workflow.Faults.MergeOnMainOwesMerger.plant_owes")
}

func TestLean_Faults_MergeOnMainOwesMerger_refutes(t *testing.T) {
	faultsMergeOnMainOwesMerger.Check(t, "Workflow.Faults.MergeOnMainOwesMerger.refutes")
}

func TestLean_Faults_MergeOnMainOwesMerger_control(t *testing.T) {
	faultsMergeOnMainOwesMerger.Check(t, "Workflow.Faults.MergeOnMainOwesMerger.control")
}

var mergePullRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.MergePullRules",
	"Workflow.MergePullRules.pullRequestEvent_atMerge",
	"Workflow.MergePullRules.told_not_started",
	"Workflow.MergePullRules.starts_merger",
	"Workflow.MergePullRules.run_ends",
	"Workflow.MergePullRules.no_run_after_end")

func TestLean_MergePullRules_pullRequestEvent_atMerge(t *testing.T) {
	mergePullRules.Check(t, "Workflow.MergePullRules.pullRequestEvent_atMerge")
}

func TestLean_MergePullRules_told_not_started(t *testing.T) {
	mergePullRules.Check(t, "Workflow.MergePullRules.told_not_started")
}

func TestLean_MergePullRules_starts_merger(t *testing.T) {
	mergePullRules.Check(t, "Workflow.MergePullRules.starts_merger")
}

func TestLean_MergePullRules_run_ends(t *testing.T) {
	mergePullRules.Check(t, "Workflow.MergePullRules.run_ends")
}

func TestLean_MergePullRules_no_run_after_end(t *testing.T) {
	mergePullRules.Check(t, "Workflow.MergePullRules.no_run_after_end")
}

var faultsMergePullIgnored = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.MergePullIgnored",
	"Workflow.Faults.MergePullIgnored.merge_pull_rule_step",
	"Workflow.Faults.MergePullIgnored.told",
	"Workflow.Faults.MergePullIgnored.ended",
	"Workflow.Faults.MergePullIgnored.started",
	"Workflow.Faults.MergePullIgnored.after_end_open_starts",
	"Workflow.Faults.MergePullIgnored.refutes",
	"Workflow.Faults.MergePullIgnored.control")

func TestLean_Faults_MergePullIgnored_merge_pull_rule_step(t *testing.T) {
	faultsMergePullIgnored.Check(t, "Workflow.Faults.MergePullIgnored.merge_pull_rule_step")
}

func TestLean_Faults_MergePullIgnored_told(t *testing.T) {
	faultsMergePullIgnored.Check(t, "Workflow.Faults.MergePullIgnored.told")
}

func TestLean_Faults_MergePullIgnored_ended(t *testing.T) {
	faultsMergePullIgnored.Check(t, "Workflow.Faults.MergePullIgnored.ended")
}

func TestLean_Faults_MergePullIgnored_started(t *testing.T) {
	faultsMergePullIgnored.Check(t, "Workflow.Faults.MergePullIgnored.started")
}

func TestLean_Faults_MergePullIgnored_after_end_open_starts(t *testing.T) {
	faultsMergePullIgnored.Check(t, "Workflow.Faults.MergePullIgnored.after_end_open_starts")
}

func TestLean_Faults_MergePullIgnored_refutes(t *testing.T) {
	faultsMergePullIgnored.Check(t, "Workflow.Faults.MergePullIgnored.refutes")
}

func TestLean_Faults_MergePullIgnored_control(t *testing.T) {
	faultsMergePullIgnored.Check(t, "Workflow.Faults.MergePullIgnored.control")
}

var ownPullChange = leanlink.NewTheorems("../../lean", "Cores.Workflow.OwnPullChange",
	"Workflow.OwnPullChange.earlier_never_own_at_merge",
	"Workflow.OwnPullChange.handle_whatever_its_date",
	"Workflow.OwnPullChange.own_row_kept",
	"Workflow.OwnPullChange.close_rule",
	"Workflow.OwnPullChange.read_tells",
	"Workflow.OwnPullChange.close_tells_or_owes_read",
	"Workflow.OwnPullChange.merge_rule",
	"Workflow.OwnPullChange.take_names")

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

var versionRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.VersionRules",
	"Workflow.VersionRules.identical_writes_nothing",
	"Workflow.VersionRules.out_of_workflow_starts_nothing",
	"Workflow.VersionRules.opens_one_change",
	"Workflow.VersionRules.at_work_as_today",
	"Workflow.VersionRules.in_change_join",
	"Workflow.VersionRules.openChange_marks",
	"Workflow.VersionRules.kept_joined_merged",
	"Workflow.VersionRules.carried_unmerged_base",
	"Workflow.VersionRules.probe_case",
	"Workflow.VersionRules.unmerged_control",
	"Workflow.VersionRules.merged_control",
	"Workflow.VersionRules.in_change_control",
	"Workflow.VersionRules.kept_starts_as_change",
	"Workflow.VersionRules.starts_one_change",
	"Workflow.VersionRules.judge_as_today",
	"Workflow.VersionRules.attested_not_carried",
	"Workflow.VersionRules.attested_agrees_join",
	"Workflow.VersionRules.later_over_kept_starts_nothing",
	"Workflow.VersionRules.as_before_but_kept")

func TestLean_VersionRules_identical_writes_nothing(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.identical_writes_nothing")
}

func TestLean_VersionRules_out_of_workflow_starts_nothing(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.out_of_workflow_starts_nothing")
}

func TestLean_VersionRules_opens_one_change(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.opens_one_change")
}

func TestLean_VersionRules_at_work_as_today(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.at_work_as_today")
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

func TestLean_VersionRules_probe_case(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.probe_case")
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

func TestLean_VersionRules_kept_starts_as_change(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.kept_starts_as_change")
}

func TestLean_VersionRules_starts_one_change(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.starts_one_change")
}

func TestLean_VersionRules_judge_as_today(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.judge_as_today")
}

func TestLean_VersionRules_attested_not_carried(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.attested_not_carried")
}

func TestLean_VersionRules_attested_agrees_join(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.attested_agrees_join")
}

func TestLean_VersionRules_later_over_kept_starts_nothing(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.later_over_kept_starts_nothing")
}

func TestLean_VersionRules_as_before_but_kept(t *testing.T) {
	versionRules.Check(t, "Workflow.VersionRules.as_before_but_kept")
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

var signOffRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.SignOffRules",
	"Workflow.SignOffRules.passHead_signOff",
	"Workflow.SignOffRules.passHead_implements",
	"Workflow.SignOffRules.passHead_other",
	"Workflow.SignOffRules.pass_records_passHead",
	"Workflow.SignOffRules.signOff_records",
	"Workflow.SignOffRules.sign_off_moves",
	"Workflow.SignOffRules.record_before_implements")

func TestLean_SignOffRules_passHead_signOff(t *testing.T) {
	signOffRules.Check(t, "Workflow.SignOffRules.passHead_signOff")
}

func TestLean_SignOffRules_passHead_implements(t *testing.T) {
	signOffRules.Check(t, "Workflow.SignOffRules.passHead_implements")
}

func TestLean_SignOffRules_passHead_other(t *testing.T) {
	signOffRules.Check(t, "Workflow.SignOffRules.passHead_other")
}

func TestLean_SignOffRules_pass_records_passHead(t *testing.T) {
	signOffRules.Check(t, "Workflow.SignOffRules.pass_records_passHead")
}

func TestLean_SignOffRules_signOff_records(t *testing.T) {
	signOffRules.Check(t, "Workflow.SignOffRules.signOff_records")
}

func TestLean_SignOffRules_sign_off_moves(t *testing.T) {
	signOffRules.Check(t, "Workflow.SignOffRules.sign_off_moves")
}

func TestLean_SignOffRules_record_before_implements(t *testing.T) {
	signOffRules.Check(t, "Workflow.SignOffRules.record_before_implements")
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

var signOffJoinWaitRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.SignOffRules",
	"Workflow.SignOffRules.signsOff_not_joining",
	"Workflow.SignOffRules.join_wait_refused",
	"Workflow.SignOffRules.sign_off_rule")

func TestLean_SignOffRules_signsOff_not_joining(t *testing.T) {
	signOffJoinWaitRules.Check(t, "Workflow.SignOffRules.signsOff_not_joining")
}

func TestLean_SignOffRules_join_wait_refused(t *testing.T) {
	signOffJoinWaitRules.Check(t, "Workflow.SignOffRules.join_wait_refused")
}

func TestLean_SignOffRules_sign_off_rule(t *testing.T) {
	signOffJoinWaitRules.Check(t, "Workflow.SignOffRules.sign_off_rule")
}

var faultsSignOffBeforeJoin = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.SignOffBeforeJoin",
	"Workflow.Faults.SignOffBeforeJoin.plant_moves",
	"Workflow.Faults.SignOffBeforeJoin.copy_refuses",
	"Workflow.Faults.SignOffBeforeJoin.refutes",
	"Workflow.Faults.SignOffBeforeJoin.control")

func TestLean_Faults_SignOffBeforeJoin_plant_moves(t *testing.T) {
	faultsSignOffBeforeJoin.Check(t, "Workflow.Faults.SignOffBeforeJoin.plant_moves")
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

var firstJoinRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.FirstJoinRules",
	"Workflow.FirstJoinRules.unjoined_in",
	"Workflow.FirstJoinRules.fj_rejoins",
	"Workflow.FirstJoinRules.fj_settle_rejoins",
	"Workflow.FirstJoinRules.joined_rejoins",
	"Workflow.FirstJoinRules.joined_waits_old_false",
	"Workflow.FirstJoinRules.not_ready_waits")

func TestLean_FirstJoinRules_unjoined_in(t *testing.T) {
	firstJoinRules.Check(t, "Workflow.FirstJoinRules.unjoined_in")
}

func TestLean_FirstJoinRules_fj_rejoins(t *testing.T) {
	firstJoinRules.Check(t, "Workflow.FirstJoinRules.fj_rejoins")
}

func TestLean_FirstJoinRules_fj_settle_rejoins(t *testing.T) {
	firstJoinRules.Check(t, "Workflow.FirstJoinRules.fj_settle_rejoins")
}

func TestLean_FirstJoinRules_joined_rejoins(t *testing.T) {
	firstJoinRules.Check(t, "Workflow.FirstJoinRules.joined_rejoins")
}

func TestLean_FirstJoinRules_joined_waits_old_false(t *testing.T) {
	firstJoinRules.Check(t, "Workflow.FirstJoinRules.joined_waits_old_false")
}

func TestLean_FirstJoinRules_not_ready_waits(t *testing.T) {
	firstJoinRules.Check(t, "Workflow.FirstJoinRules.not_ready_waits")
}

var faultsFirstJoinStalls = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.FirstJoinStalls",
	"Workflow.Faults.FirstJoinStalls.plant_fixed",
	"Workflow.Faults.FirstJoinStalls.never_rejoined",
	"Workflow.Faults.FirstJoinStalls.refutes",
	"Workflow.Faults.FirstJoinStalls.control")

func TestLean_Faults_FirstJoinStalls_plant_fixed(t *testing.T) {
	faultsFirstJoinStalls.Check(t, "Workflow.Faults.FirstJoinStalls.plant_fixed")
}

func TestLean_Faults_FirstJoinStalls_never_rejoined(t *testing.T) {
	faultsFirstJoinStalls.Check(t, "Workflow.Faults.FirstJoinStalls.never_rejoined")
}

func TestLean_Faults_FirstJoinStalls_refutes(t *testing.T) {
	faultsFirstJoinStalls.Check(t, "Workflow.Faults.FirstJoinStalls.refutes")
}

func TestLean_Faults_FirstJoinStalls_control(t *testing.T) {
	faultsFirstJoinStalls.Check(t, "Workflow.Faults.FirstJoinStalls.control")
}

var joinWaitingRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.JoinWaitingRules",
	"Workflow.JoinWaitingRules.join_waiting_refused",
	"Workflow.JoinWaitingRules.join_wait_kept",
	"Workflow.JoinWaitingRules.join_waiting_refused_step",
	"Workflow.JoinWaitingRules.not_current_not_join_waiting")

func TestLean_JoinWaitingRules_join_waiting_refused(t *testing.T) {
	joinWaitingRules.Check(t, "Workflow.JoinWaitingRules.join_waiting_refused")
}

func TestLean_JoinWaitingRules_join_wait_kept(t *testing.T) {
	joinWaitingRules.Check(t, "Workflow.JoinWaitingRules.join_wait_kept")
}

func TestLean_JoinWaitingRules_join_waiting_refused_step(t *testing.T) {
	joinWaitingRules.Check(t, "Workflow.JoinWaitingRules.join_waiting_refused_step")
}

func TestLean_JoinWaitingRules_not_current_not_join_waiting(t *testing.T) {
	joinWaitingRules.Check(t, "Workflow.JoinWaitingRules.not_current_not_join_waiting")
}

var faultsLateReportJoinWait = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.LateReportJoinWait",
	"Workflow.Faults.LateReportJoinWait.case_holds",
	"Workflow.Faults.LateReportJoinWait.route_today",
	"Workflow.Faults.LateReportJoinWait.route",
	"Workflow.Faults.LateReportJoinWait.route_attests",
	"Workflow.Faults.LateReportJoinWait.control_open",
	"Workflow.Faults.LateReportJoinWait.control_stopped",
	"Workflow.Faults.LateReportJoinWait.refutes",
	"Workflow.Faults.LateReportJoinWait.head_required_cx")

func TestLean_Faults_LateReportJoinWait_case_holds(t *testing.T) {
	faultsLateReportJoinWait.Check(t, "Workflow.Faults.LateReportJoinWait.case_holds")
}

func TestLean_Faults_LateReportJoinWait_route_today(t *testing.T) {
	faultsLateReportJoinWait.Check(t, "Workflow.Faults.LateReportJoinWait.route_today")
}

func TestLean_Faults_LateReportJoinWait_route(t *testing.T) {
	faultsLateReportJoinWait.Check(t, "Workflow.Faults.LateReportJoinWait.route")
}

func TestLean_Faults_LateReportJoinWait_route_attests(t *testing.T) {
	faultsLateReportJoinWait.Check(t, "Workflow.Faults.LateReportJoinWait.route_attests")
}

func TestLean_Faults_LateReportJoinWait_control_open(t *testing.T) {
	faultsLateReportJoinWait.Check(t, "Workflow.Faults.LateReportJoinWait.control_open")
}

func TestLean_Faults_LateReportJoinWait_control_stopped(t *testing.T) {
	faultsLateReportJoinWait.Check(t, "Workflow.Faults.LateReportJoinWait.control_stopped")
}

func TestLean_Faults_LateReportJoinWait_head_required_cx(t *testing.T) {
	faultsLateReportJoinWait.Check(t, "Workflow.Faults.LateReportJoinWait.head_required_cx")
}

func TestLean_Faults_LateReportJoinWait_refutes(t *testing.T) {
	faultsLateReportJoinWait.Check(t, "Workflow.Faults.LateReportJoinWait.refutes")
}

var progressReportOpen = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressReportOpen",
	"Workflow.Progress.Close.report_taken_open",
	"Workflow.Progress.Close.report_open")

func TestLean_Progress_Close_report_taken_open(t *testing.T) {
	progressReportOpen.Check(t, "Workflow.Progress.Close.report_taken_open")
}

func TestLean_Progress_Close_report_open(t *testing.T) {
	progressReportOpen.Check(t, "Workflow.Progress.Close.report_open")
}

var faultsReportRefusedM3 = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReportRefusedM3",
	"Workflow.Faults.ReportRefusedM3.nextMove_before",
	"Workflow.Faults.ReportRefusedM3.progressing_before",
	"Workflow.Faults.ReportRefusedM3.strict",
	"Workflow.Faults.ReportRefusedM3.strict_control")

func TestLean_Faults_ReportRefusedM3_nextMove_before(t *testing.T) {
	faultsReportRefusedM3.Check(t, "Workflow.Faults.ReportRefusedM3.nextMove_before")
}

func TestLean_Faults_ReportRefusedM3_progressing_before(t *testing.T) {
	faultsReportRefusedM3.Check(t, "Workflow.Faults.ReportRefusedM3.progressing_before")
}

func TestLean_Faults_ReportRefusedM3_strict(t *testing.T) {
	faultsReportRefusedM3.Check(t, "Workflow.Faults.ReportRefusedM3.strict")
}

func TestLean_Faults_ReportRefusedM3_strict_control(t *testing.T) {
	faultsReportRefusedM3.Check(t, "Workflow.Faults.ReportRefusedM3.strict_control")
}

var witnessesReportRefusals = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.ReportRefusals",
	"Workflow.Witnesses.ReportRefusals.Closed.refused",
	"Workflow.Witnesses.ReportRefusals.Closed.before_fix",
	"Workflow.Witnesses.ReportRefusals.Closed.moves",
	"Workflow.Witnesses.ReportRefusals.Closed.control",
	"Workflow.Witnesses.ReportRefusals.OnMain.refused",
	"Workflow.Witnesses.ReportRefusals.OnMain.stuck",
	"Workflow.Witnesses.ReportRefusals.OnMain.control",
	"Workflow.Witnesses.ReportRefusals.Running.refused",
	"Workflow.Witnesses.ReportRefusals.Running.moves",
	"Workflow.Witnesses.ReportRefusals.Running.control",
	"Workflow.Witnesses.ReportRefusals.Headless.refused",
	"Workflow.Witnesses.ReportRefusals.Headless.stuck",
	"Workflow.Witnesses.ReportRefusals.Headless.control",
	"Workflow.Witnesses.ReportRefusals.ReviewOnMainRefused.stuck",
	"Workflow.Witnesses.ReportRefusals.NothingToMerge.refused",
	"Workflow.Witnesses.ReportRefusals.NothingToMerge.stuck",
	"Workflow.Witnesses.ReportRefusals.NothingToMerge.control",
	"Workflow.Witnesses.ReportRefusals.ForeignClosed.refused",
	"Workflow.Witnesses.ReportRefusals.ForeignClosed.old_m3_false",
	"Workflow.Witnesses.ReportRefusals.ForeignClosed.moves",
	"Workflow.Witnesses.ReportRefusals.ForeignClosed.control",
	"Workflow.Witnesses.ReportRefusals.SelfHead.refused",
	"Workflow.Witnesses.ReportRefusals.SelfHead.stuck",
	"Workflow.Witnesses.ReportRefusals.SelfHead.control",
	"Workflow.Witnesses.ReportRefusals.RunningNoInput.control")

func TestLean_ReportRefusals_Closed_refused(t *testing.T) {
	witnessesReportRefusals.Check(t, "Workflow.Witnesses.ReportRefusals.Closed.refused")
}

func TestLean_ReportRefusals_Closed_before_fix(t *testing.T) {
	witnessesReportRefusals.Check(t, "Workflow.Witnesses.ReportRefusals.Closed.before_fix")
}

func TestLean_ReportRefusals_Closed_moves(t *testing.T) {
	witnessesReportRefusals.Check(t, "Workflow.Witnesses.ReportRefusals.Closed.moves")
}

func TestLean_ReportRefusals_Closed_control(t *testing.T) {
	witnessesReportRefusals.Check(t, "Workflow.Witnesses.ReportRefusals.Closed.control")
}

func TestLean_ReportRefusals_OnMain_refused(t *testing.T) {
	witnessesReportRefusals.Check(t, "Workflow.Witnesses.ReportRefusals.OnMain.refused")
}

func TestLean_ReportRefusals_OnMain_stuck(t *testing.T) {
	witnessesReportRefusals.Check(t, "Workflow.Witnesses.ReportRefusals.OnMain.stuck")
}

func TestLean_ReportRefusals_OnMain_control(t *testing.T) {
	witnessesReportRefusals.Check(t, "Workflow.Witnesses.ReportRefusals.OnMain.control")
}

func TestLean_ReportRefusals_Running_refused(t *testing.T) {
	witnessesReportRefusals.Check(t, "Workflow.Witnesses.ReportRefusals.Running.refused")
}

func TestLean_ReportRefusals_Running_moves(t *testing.T) {
	witnessesReportRefusals.Check(t, "Workflow.Witnesses.ReportRefusals.Running.moves")
}

func TestLean_ReportRefusals_Running_control(t *testing.T) {
	witnessesReportRefusals.Check(t, "Workflow.Witnesses.ReportRefusals.Running.control")
}

func TestLean_ReportRefusals_Headless_control(t *testing.T) {
	witnessesReportRefusals.Check(t, "Workflow.Witnesses.ReportRefusals.Headless.control")
}

func TestLean_ReportRefusals_ReviewOnMainRefused_stuck(t *testing.T) {
	witnessesReportRefusals.Check(t, "Workflow.Witnesses.ReportRefusals.ReviewOnMainRefused.stuck")
}

func TestLean_ReportRefusals_NothingToMerge_refused(t *testing.T) {
	witnessesReportRefusals.Check(t, "Workflow.Witnesses.ReportRefusals.NothingToMerge.refused")
}

func TestLean_ReportRefusals_NothingToMerge_stuck(t *testing.T) {
	witnessesReportRefusals.Check(t, "Workflow.Witnesses.ReportRefusals.NothingToMerge.stuck")
}

func TestLean_ReportRefusals_NothingToMerge_control(t *testing.T) {
	witnessesReportRefusals.Check(t, "Workflow.Witnesses.ReportRefusals.NothingToMerge.control")
}

func TestLean_ReportRefusals_ForeignClosed_refused(t *testing.T) {
	witnessesReportRefusals.Check(t, "Workflow.Witnesses.ReportRefusals.ForeignClosed.refused")
}

func TestLean_ReportRefusals_ForeignClosed_old_m3_false(t *testing.T) {
	witnessesReportRefusals.Check(t, "Workflow.Witnesses.ReportRefusals.ForeignClosed.old_m3_false")
}

func TestLean_ReportRefusals_ForeignClosed_moves(t *testing.T) {
	witnessesReportRefusals.Check(t, "Workflow.Witnesses.ReportRefusals.ForeignClosed.moves")
}

func TestLean_ReportRefusals_ForeignClosed_control(t *testing.T) {
	witnessesReportRefusals.Check(t, "Workflow.Witnesses.ReportRefusals.ForeignClosed.control")
}

func TestLean_ReportRefusals_SelfHead_refused(t *testing.T) {
	witnessesReportRefusals.Check(t, "Workflow.Witnesses.ReportRefusals.SelfHead.refused")
}

func TestLean_ReportRefusals_SelfHead_stuck(t *testing.T) {
	witnessesReportRefusals.Check(t, "Workflow.Witnesses.ReportRefusals.SelfHead.stuck")
}

func TestLean_ReportRefusals_SelfHead_control(t *testing.T) {
	witnessesReportRefusals.Check(t, "Workflow.Witnesses.ReportRefusals.SelfHead.control")
}

func TestLean_ReportRefusals_RunningNoInput_control(t *testing.T) {
	witnessesReportRefusals.Check(t, "Workflow.Witnesses.ReportRefusals.RunningNoInput.control")
}

var reportSameRun = leanlink.NewTheorems("../../lean", "Cores.Workflow.ReportSameRun",
	"Workflow.Progress.SameRun.joinInputEdge_wellFounded",
	"Workflow.Progress.SameRun.case_same")

func TestLean_SameRun_joinInputEdge_wellFounded(t *testing.T) {
	reportSameRun.Check(t, "Workflow.Progress.SameRun.joinInputEdge_wellFounded")
}

func TestLean_SameRun_case_same(t *testing.T) {
	reportSameRun.Check(t, "Workflow.Progress.SameRun.case_same")
}

var runsCurrentFindings = leanlink.NewTheorems("../../lean", "Cores.Workflow.RunsCurrentFindings",
	"Workflow.RunsCurrentFindings.cx1_breaks",
	"Workflow.RunsCurrentFindings.cx2_breaks",
	"Workflow.RunsCurrentFindings.cx3_breaks",
	"Workflow.RunsCurrentFindings.cx4_breaks")

func TestLean_RunsCurrentFindings_cx1_breaks(t *testing.T) {
	runsCurrentFindings.Check(t, "Workflow.RunsCurrentFindings.cx1_breaks")
}

func TestLean_RunsCurrentFindings_cx2_breaks(t *testing.T) {
	runsCurrentFindings.Check(t, "Workflow.RunsCurrentFindings.cx2_breaks")
}

func TestLean_RunsCurrentFindings_cx3_breaks(t *testing.T) {
	runsCurrentFindings.Check(t, "Workflow.RunsCurrentFindings.cx3_breaks")
}

func TestLean_RunsCurrentFindings_cx4_breaks(t *testing.T) {
	runsCurrentFindings.Check(t, "Workflow.RunsCurrentFindings.cx4_breaks")
}

var witnessesAgentInputCycle = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.AgentInputCycle",
	"Workflow.Witnesses.AgentInputCycle.cycle_no_move",
	"Workflow.Witnesses.AgentInputCycle.w_refused",
	"Workflow.Witnesses.AgentInputCycle.control",
	"Workflow.Witnesses.AgentInputCycle.attestSettled",
	"Workflow.Witnesses.AgentInputCycle.not_excluded",
	"Workflow.Witnesses.AgentInputCycle.attestingInput_fails",
	"Workflow.Witnesses.AgentInputCycle.close_fixed")

func TestLean_AgentInputCycle_cycle_no_move(t *testing.T) {
	witnessesAgentInputCycle.Check(t, "Workflow.Witnesses.AgentInputCycle.cycle_no_move")
}

func TestLean_AgentInputCycle_w_refused(t *testing.T) {
	witnessesAgentInputCycle.Check(t, "Workflow.Witnesses.AgentInputCycle.w_refused")
}

func TestLean_AgentInputCycle_control(t *testing.T) {
	witnessesAgentInputCycle.Check(t, "Workflow.Witnesses.AgentInputCycle.control")
}

func TestLean_AgentInputCycle_attestSettled(t *testing.T) {
	witnessesAgentInputCycle.Check(t, "Workflow.Witnesses.AgentInputCycle.attestSettled")
}

func TestLean_AgentInputCycle_not_excluded(t *testing.T) {
	witnessesAgentInputCycle.Check(t, "Workflow.Witnesses.AgentInputCycle.not_excluded")
}

func TestLean_AgentInputCycle_attestingInput_fails(t *testing.T) {
	witnessesAgentInputCycle.Check(t, "Workflow.Witnesses.AgentInputCycle.attestingInput_fails")
}

func TestLean_AgentInputCycle_close_fixed(t *testing.T) {
	witnessesAgentInputCycle.Check(t, "Workflow.Witnesses.AgentInputCycle.close_fixed")
}

func TestLean_ReportRefusals_Headless_refused(t *testing.T) {
	witnessesReportRefusals.Check(t, "Workflow.Witnesses.ReportRefusals.Headless.refused")
}

func TestLean_ReportRefusals_Headless_stuck(t *testing.T) {
	witnessesReportRefusals.Check(t, "Workflow.Witnesses.ReportRefusals.Headless.stuck")
}

var witnessesRefusedStartOwe = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.RefusedStartOwe",
	"Workflow.Witnesses.RefusedStartOwe.inv",
	"Workflow.Witnesses.RefusedStartOwe.move",
	"Workflow.Witnesses.RefusedStartOwe.openRunCurrent",
	"Workflow.Witnesses.RefusedStartOwe.refusedOweNoRun",
	"Workflow.Witnesses.RefusedStartOwe.eventOK",
	"Workflow.Witnesses.RefusedStartOwe.narrowed_not_old")

func TestLean_Witnesses_RefusedStartOwe_inv(t *testing.T) {
	witnessesRefusedStartOwe.Check(t, "Workflow.Witnesses.RefusedStartOwe.inv")
}

func TestLean_Witnesses_RefusedStartOwe_move(t *testing.T) {
	witnessesRefusedStartOwe.Check(t, "Workflow.Witnesses.RefusedStartOwe.move")
}

func TestLean_Witnesses_RefusedStartOwe_openRunCurrent(t *testing.T) {
	witnessesRefusedStartOwe.Check(t, "Workflow.Witnesses.RefusedStartOwe.openRunCurrent")
}

func TestLean_Witnesses_RefusedStartOwe_refusedOweNoRun(t *testing.T) {
	witnessesRefusedStartOwe.Check(t, "Workflow.Witnesses.RefusedStartOwe.refusedOweNoRun")
}

func TestLean_Witnesses_RefusedStartOwe_eventOK(t *testing.T) {
	witnessesRefusedStartOwe.Check(t, "Workflow.Witnesses.RefusedStartOwe.eventOK")
}

func TestLean_Witnesses_RefusedStartOwe_narrowed_not_old(t *testing.T) {
	witnessesRefusedStartOwe.Check(t, "Workflow.Witnesses.RefusedStartOwe.narrowed_not_old")
}
