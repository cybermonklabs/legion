//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

// The progress guarantee (INFRA-6532): every open task of an issue that wants agents has a next move after every
// fact, over #10082's copy. Each theorem below rests only on Lean's three standard axioms and is in the gate's
// required set (leanlink's Verify). The guarantee's theorems themselves (fact_keeps_progress_step,
// run_keeps_progress_step, plan_carried_out_step) rest on the SHARED stalls' sorries and are not registered:
// Cores/Workflow/README.md lists those sorries.

var progressModFaultsProgressAttesterUnreadWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ProgressAttesterUnreadWaits",
	"Workflow.Faults.ProgressAttesterUnreadWaits.refutes",
	"Workflow.Faults.ProgressAttesterUnreadWaits.control")

func TestLean_Faults_ProgressAttesterUnreadWaits_refutes(t *testing.T) {
	progressModFaultsProgressAttesterUnreadWaits.Check(t, "Workflow.Faults.ProgressAttesterUnreadWaits.refutes")
}

func TestLean_Faults_ProgressAttesterUnreadWaits_control(t *testing.T) {
	progressModFaultsProgressAttesterUnreadWaits.Check(t, "Workflow.Faults.ProgressAttesterUnreadWaits.control")
}

var progressModFaultsProgressGateUnreadWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ProgressGateUnreadWaits",
	"Workflow.Faults.ProgressGateUnreadWaits.refutes",
	"Workflow.Faults.ProgressGateUnreadWaits.control")

func TestLean_Faults_ProgressGateUnreadWaits_refutes(t *testing.T) {
	progressModFaultsProgressGateUnreadWaits.Check(t, "Workflow.Faults.ProgressGateUnreadWaits.refutes")
}

func TestLean_Faults_ProgressGateUnreadWaits_control(t *testing.T) {
	progressModFaultsProgressGateUnreadWaits.Check(t, "Workflow.Faults.ProgressGateUnreadWaits.control")
}

var progressModFaultsProgressLackingWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ProgressLackingWaits",
	"Workflow.Faults.ProgressLackingWaits.refutes",
	"Workflow.Faults.ProgressLackingWaits.control")

func TestLean_Faults_ProgressLackingWaits_refutes(t *testing.T) {
	progressModFaultsProgressLackingWaits.Check(t, "Workflow.Faults.ProgressLackingWaits.refutes")
}

func TestLean_Faults_ProgressLackingWaits_control(t *testing.T) {
	progressModFaultsProgressLackingWaits.Check(t, "Workflow.Faults.ProgressLackingWaits.control")
}

var progressModFaultsProgressLinkedRejection = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ProgressLinkedRejection",
	"Workflow.Faults.ProgressLinkedRejection.refutes",
	"Workflow.Faults.ProgressLinkedRejection.run_refutes",
	"Workflow.Faults.ProgressLinkedRejection.planted2_staleOwnEvidence",
	"Workflow.Faults.ProgressLinkedRejection.control_reviewRoundOpen")

func TestLean_Faults_ProgressLinkedRejection_refutes(t *testing.T) {
	progressModFaultsProgressLinkedRejection.Check(t, "Workflow.Faults.ProgressLinkedRejection.refutes")
}

func TestLean_Faults_ProgressLinkedRejection_run_refutes(t *testing.T) {
	progressModFaultsProgressLinkedRejection.Check(t, "Workflow.Faults.ProgressLinkedRejection.run_refutes")
}

func TestLean_Faults_ProgressLinkedRejection_planted2_staleOwnEvidence(t *testing.T) {
	progressModFaultsProgressLinkedRejection.Check(t, "Workflow.Faults.ProgressLinkedRejection.planted2_staleOwnEvidence")
}

func TestLean_Faults_ProgressLinkedRejection_control_reviewRoundOpen(t *testing.T) {
	progressModFaultsProgressLinkedRejection.Check(t, "Workflow.Faults.ProgressLinkedRejection.control_reviewRoundOpen")
}

var progressModFaultsProgressMergedGateWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ProgressMergedGateWaits",
	"Workflow.Faults.ProgressMergedGateWaits.refutes",
	"Workflow.Faults.ProgressMergedGateWaits.control")

func TestLean_Faults_ProgressMergedGateWaits_refutes(t *testing.T) {
	progressModFaultsProgressMergedGateWaits.Check(t, "Workflow.Faults.ProgressMergedGateWaits.refutes")
}

func TestLean_Faults_ProgressMergedGateWaits_control(t *testing.T) {
	progressModFaultsProgressMergedGateWaits.Check(t, "Workflow.Faults.ProgressMergedGateWaits.control")
}

var progressModFaultsProgressUnreadWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ProgressUnreadWaits",
	"Workflow.Faults.ProgressUnreadWaits.refutes",
	"Workflow.Faults.ProgressUnreadWaits.control")

func TestLean_Faults_ProgressUnreadWaits_refutes(t *testing.T) {
	progressModFaultsProgressUnreadWaits.Check(t, "Workflow.Faults.ProgressUnreadWaits.refutes")
}

func TestLean_Faults_ProgressUnreadWaits_control(t *testing.T) {
	progressModFaultsProgressUnreadWaits.Check(t, "Workflow.Faults.ProgressUnreadWaits.control")
}

var progressModProgressAttestPass = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressAttestPass",
	"Workflow.ProgressReport.settle_keeps_of",
	"Workflow.ProgressReport.settle_preserves",
	"Workflow.ProgressReport.settleAttestations_keeps_of",
	"Workflow.ProgressReport.settleAttestations_grows_of",
	"Workflow.ProgressReport.settleAttestations_keeps")

func TestLean_ProgressReport_settle_keeps_of(t *testing.T) {
	progressModProgressAttestPass.Check(t, "Workflow.ProgressReport.settle_keeps_of")
}

func TestLean_ProgressReport_settle_preserves(t *testing.T) {
	progressModProgressAttestPass.Check(t, "Workflow.ProgressReport.settle_preserves")
}

func TestLean_ProgressReport_settleAttestations_keeps_of(t *testing.T) {
	progressModProgressAttestPass.Check(t, "Workflow.ProgressReport.settleAttestations_keeps_of")
}

func TestLean_ProgressReport_settleAttestations_grows_of(t *testing.T) {
	progressModProgressAttestPass.Check(t, "Workflow.ProgressReport.settleAttestations_grows_of")
}

func TestLean_ProgressReport_settleAttestations_keeps(t *testing.T) {
	progressModProgressAttestPass.Check(t, "Workflow.ProgressReport.settleAttestations_keeps")
}

var progressModProgressAvailable = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressAvailable",
	"Workflow.ProgressAvailable.eventKeeps_agentAvailable_of",
	"Workflow.ProgressAvailable.eventKeeps_workPoint_of")

func TestLean_ProgressAvailable_eventKeeps_agentAvailable_of(t *testing.T) {
	progressModProgressAvailable.Check(t, "Workflow.ProgressAvailable.eventKeeps_agentAvailable_of")
}

func TestLean_ProgressAvailable_eventKeeps_workPoint_of(t *testing.T) {
	progressModProgressAvailable.Check(t, "Workflow.ProgressAvailable.eventKeeps_workPoint_of")
}

var progressModProgressClose = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressClose",
	"Workflow.Progress.Close.progressing_of_settled",
	"Workflow.Progress.Close.held_next",
	"Workflow.Progress.Close.byRank_next",
	"Workflow.Progress.Close.attest_next")

func TestLean_Progress_Close_progressing_of_settled(t *testing.T) {
	progressModProgressClose.Check(t, "Workflow.Progress.Close.progressing_of_settled")
}

func TestLean_Progress_Close_held_next(t *testing.T) {
	progressModProgressClose.Check(t, "Workflow.Progress.Close.held_next")
}

func TestLean_Progress_Close_byRank_next(t *testing.T) {
	progressModProgressClose.Check(t, "Workflow.Progress.Close.byRank_next")
}

func TestLean_Progress_Close_attest_next(t *testing.T) {
	progressModProgressClose.Check(t, "Workflow.Progress.Close.attest_next")
}

var progressModProgressCloseActs = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressCloseActs",
	"Workflow.Progress.Close.ActsControl.midU_acts",
	"Workflow.Progress.Close.ActsControl.postU_acts",
	"Workflow.Progress.Close.ActsControl.closeU_ok",
	"Workflow.Progress.Close.ActsControl.no_acts_release",
	"Workflow.Progress.Close.ActsControl.between_acts",
	"Workflow.Progress.Close.ActsControl.acts_hold",
	"Workflow.Progress.Close.ActsControl.acts_unoccupied",
	"Workflow.Progress.Close.ActsControl.acts_release",
	"Workflow.Progress.Close.ActsControl.acts_held_move",
	"Workflow.Progress.Close.ActsControl.acts_progress",
	"Workflow.Progress.Close.ActsControl.regression_ok",
	"Workflow.Progress.Close.ActsControl.regression_hold",
	"Workflow.Progress.Close.ActsControl.regression_refused",
	"Workflow.Progress.Close.ActsControl.preFix_refuted")

func TestLean_Progress_Close_ActsControl_midU_acts(t *testing.T) {
	progressModProgressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.midU_acts")
}

func TestLean_Progress_Close_ActsControl_postU_acts(t *testing.T) {
	progressModProgressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.postU_acts")
}

func TestLean_Progress_Close_ActsControl_closeU_ok(t *testing.T) {
	progressModProgressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.closeU_ok")
}

func TestLean_Progress_Close_ActsControl_no_acts_release(t *testing.T) {
	progressModProgressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.no_acts_release")
}

func TestLean_Progress_Close_ActsControl_between_acts(t *testing.T) {
	progressModProgressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.between_acts")
}

func TestLean_Progress_Close_ActsControl_acts_hold(t *testing.T) {
	progressModProgressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.acts_hold")
}

func TestLean_Progress_Close_ActsControl_acts_unoccupied(t *testing.T) {
	progressModProgressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.acts_unoccupied")
}

func TestLean_Progress_Close_ActsControl_acts_release(t *testing.T) {
	progressModProgressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.acts_release")
}

func TestLean_Progress_Close_ActsControl_acts_held_move(t *testing.T) {
	progressModProgressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.acts_held_move")
}

func TestLean_Progress_Close_ActsControl_acts_progress(t *testing.T) {
	progressModProgressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.acts_progress")
}

func TestLean_Progress_Close_ActsControl_regression_ok(t *testing.T) {
	progressModProgressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.regression_ok")
}

func TestLean_Progress_Close_ActsControl_regression_hold(t *testing.T) {
	progressModProgressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.regression_hold")
}

func TestLean_Progress_Close_ActsControl_regression_refused(t *testing.T) {
	progressModProgressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.regression_refused")
}

func TestLean_Progress_Close_ActsControl_preFix_refuted(t *testing.T) {
	progressModProgressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.preFix_refuted")
}

var progressModProgressCloseAvail = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressCloseAvail",
	"Workflow.Progress.Close.agentAvailable_frame",
	"Workflow.Progress.Close.agentAvailable_fields",
	"Workflow.Progress.Close.returnLacking_keeps")

func TestLean_Progress_Close_agentAvailable_frame(t *testing.T) {
	progressModProgressCloseAvail.Check(t, "Workflow.Progress.Close.agentAvailable_frame")
}

func TestLean_Progress_Close_agentAvailable_fields(t *testing.T) {
	progressModProgressCloseAvail.Check(t, "Workflow.Progress.Close.agentAvailable_fields")
}

func TestLean_Progress_Close_returnLacking_keeps(t *testing.T) {
	progressModProgressCloseAvail.Check(t, "Workflow.Progress.Close.returnLacking_keeps")
}

var progressModProgressCloseCx = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressCloseCx",
	"Workflow.Progress.Close.Cx.closeCx_static",
	"Workflow.Progress.Close.Cx.cx_mergeAtClosedPull",
	"Workflow.Progress.Close.Cx.factKeepsProgress_false",
	"Workflow.Progress.Close.Cx.pullMoved_answer_taken",
	"Workflow.Progress.Close.Cx.cx_finishedAttesterOnMain",
	"Workflow.Progress.Close.Cx.cx_ownAttestationStale",
	"Workflow.Progress.Close.Cx.gate_cycle",
	"Workflow.Progress.Close.Cx.gate_no_moves",
	"Workflow.Progress.Close.Cx.gate_stale_control",
	"Workflow.Progress.Close.Cx.read_after_return_control",
	"Workflow.Progress.Close.Cx.unreadableGate_control",
	"Workflow.Progress.Close.Cx.cx_workNotStandingImpl",
	"Workflow.Progress.Close.Cx.cx_workNotStandingMain",
	"Workflow.Progress.Close.Cx.cx_mainUnjoined_rejoins",
	"Workflow.Progress.Close.Cx.workNotStanding_unjoined_rejoins")

func TestLean_Progress_Close_Cx_closeCx_static(t *testing.T) {
	progressModProgressCloseCx.Check(t, "Workflow.Progress.Close.Cx.closeCx_static")
}

func TestLean_Progress_Close_Cx_cx_mergeAtClosedPull(t *testing.T) {
	progressModProgressCloseCx.Check(t, "Workflow.Progress.Close.Cx.cx_mergeAtClosedPull")
}

func TestLean_Progress_Close_Cx_factKeepsProgress_false(t *testing.T) {
	progressModProgressCloseCx.Check(t, "Workflow.Progress.Close.Cx.factKeepsProgress_false")
}

func TestLean_Progress_Close_Cx_pullMoved_answer_taken(t *testing.T) {
	progressModProgressCloseCx.Check(t, "Workflow.Progress.Close.Cx.pullMoved_answer_taken")
}

func TestLean_Progress_Close_Cx_cx_finishedAttesterOnMain(t *testing.T) {
	progressModProgressCloseCx.Check(t, "Workflow.Progress.Close.Cx.cx_finishedAttesterOnMain")
}

func TestLean_Progress_Close_Cx_cx_ownAttestationStale(t *testing.T) {
	progressModProgressCloseCx.Check(t, "Workflow.Progress.Close.Cx.cx_ownAttestationStale")
}

func TestLean_Progress_Close_Cx_gate_cycle(t *testing.T) {
	progressModProgressCloseCx.Check(t, "Workflow.Progress.Close.Cx.gate_cycle")
}

func TestLean_Progress_Close_Cx_gate_no_moves(t *testing.T) {
	progressModProgressCloseCx.Check(t, "Workflow.Progress.Close.Cx.gate_no_moves")
}

func TestLean_Progress_Close_Cx_gate_stale_control(t *testing.T) {
	progressModProgressCloseCx.Check(t, "Workflow.Progress.Close.Cx.gate_stale_control")
}

func TestLean_Progress_Close_Cx_read_after_return_control(t *testing.T) {
	progressModProgressCloseCx.Check(t, "Workflow.Progress.Close.Cx.read_after_return_control")
}

func TestLean_Progress_Close_Cx_unreadableGate_control(t *testing.T) {
	progressModProgressCloseCx.Check(t, "Workflow.Progress.Close.Cx.unreadableGate_control")
}

func TestLean_Progress_Close_Cx_cx_workNotStandingImpl(t *testing.T) {
	progressModProgressCloseCx.Check(t, "Workflow.Progress.Close.Cx.cx_workNotStandingImpl")
}

func TestLean_Progress_Close_Cx_cx_workNotStandingMain(t *testing.T) {
	progressModProgressCloseCx.Check(t, "Workflow.Progress.Close.Cx.cx_workNotStandingMain")
}

func TestLean_Progress_Close_Cx_cx_mainUnjoined_rejoins(t *testing.T) {
	progressModProgressCloseCx.Check(t, "Workflow.Progress.Close.Cx.cx_mainUnjoined_rejoins")
}

func TestLean_Progress_Close_Cx_workNotStanding_unjoined_rejoins(t *testing.T) {
	progressModProgressCloseCx.Check(t, "Workflow.Progress.Close.Cx.workNotStanding_unjoined_rejoins")
}

var progressModProgressCloseCx2 = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressCloseCx2",
	"Workflow.Progress.Close.CxOrdering.cx_mergeMissingAttestationHead",
	"Workflow.Progress.Close.CxOrdering.cx_headsRecorded",
	"Workflow.Progress.Close.CxOrdering.close_static")

func TestLean_Progress_Close_CxOrdering_cx_mergeMissingAttestationHead(t *testing.T) {
	progressModProgressCloseCx2.Check(t, "Workflow.Progress.Close.CxOrdering.cx_mergeMissingAttestationHead")
}

func TestLean_Progress_Close_CxOrdering_cx_headsRecorded(t *testing.T) {
	progressModProgressCloseCx2.Check(t, "Workflow.Progress.Close.CxOrdering.cx_headsRecorded")
}

func TestLean_Progress_Close_CxOrdering_close_static(t *testing.T) {
	progressModProgressCloseCx2.Check(t, "Workflow.Progress.Close.CxOrdering.close_static")
}

var progressModProgressCloseCx3 = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressCloseCx3",
	"Workflow.Progress.Close.Cx.cx_selfFail",
	"Workflow.Progress.Close.Cx.noReadHead_control",
	"Workflow.Progress.Close.Cx.readHead_control")

func TestLean_Progress_Close_Cx_cx_selfFail(t *testing.T) {
	progressModProgressCloseCx3.Check(t, "Workflow.Progress.Close.Cx.cx_selfFail")
}

func TestLean_Progress_Close_Cx_noReadHead_control(t *testing.T) {
	progressModProgressCloseCx3.Check(t, "Workflow.Progress.Close.Cx.noReadHead_control")
}

func TestLean_Progress_Close_Cx_readHead_control(t *testing.T) {
	progressModProgressCloseCx3.Check(t, "Workflow.Progress.Close.Cx.readHead_control")
}

var progressModProgressCloseLacking = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressCloseLacking",
	"Workflow.Progress.Close.returnLacking_tasks")

var progressModProgressCloseFix = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressCloseFix",
	"Workflow.Progress.Close.settleInput_contract",
	"Workflow.Progress.Close.closeFact_eq",
	"Workflow.Progress.Close.settleFix_fixpoint")

func TestLean_Progress_Close_returnLacking_tasks(t *testing.T) {
	progressModProgressCloseLacking.Check(t, "Workflow.Progress.Close.returnLacking_tasks")
}

func TestLean_Progress_Close_settleInput_contract(t *testing.T) {
	progressModProgressCloseFix.Check(t, "Workflow.Progress.Close.settleInput_contract")
}

func TestLean_Progress_Close_closeFact_eq(t *testing.T) {
	progressModProgressCloseFix.Check(t, "Workflow.Progress.Close.closeFact_eq")
}

func TestLean_Progress_Close_settleFix_fixpoint(t *testing.T) {
	progressModProgressCloseFix.Check(t, "Workflow.Progress.Close.settleFix_fixpoint")
}

var progressModProgressCloseRead = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressCloseRead",
	"Workflow.Progress.Close.uncovered_of_taskAttested",
	"Workflow.Progress.Close.containsAttestationHeads_agree",
	"Workflow.Progress.Close.joinInputs_ready")

func TestLean_Progress_Close_uncovered_of_taskAttested(t *testing.T) {
	progressModProgressCloseRead.Check(t, "Workflow.Progress.Close.uncovered_of_taskAttested")
}

func TestLean_Progress_Close_containsAttestationHeads_agree(t *testing.T) {
	progressModProgressCloseRead.Check(t, "Workflow.Progress.Close.containsAttestationHeads_agree")
}

func TestLean_Progress_Close_joinInputs_ready(t *testing.T) {
	progressModProgressCloseRead.Check(t, "Workflow.Progress.Close.joinInputs_ready")
}

var progressModProgressCloseRoute = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressCloseRoute",
	"Workflow.Progress.Close.Route.r0_progressing",
	"Workflow.Progress.Close.Route.r1_progressing",
	"Workflow.Progress.Close.Route.acts1_ok",
	"Workflow.Progress.Close.Route.fact2_waits",
	"Workflow.Progress.Close.Route.route_stalls")

func TestLean_Progress_Close_Route_r0_progressing(t *testing.T) {
	progressModProgressCloseRoute.Check(t, "Workflow.Progress.Close.Route.r0_progressing")
}

func TestLean_Progress_Close_Route_r1_progressing(t *testing.T) {
	progressModProgressCloseRoute.Check(t, "Workflow.Progress.Close.Route.r1_progressing")
}

func TestLean_Progress_Close_Route_acts1_ok(t *testing.T) {
	progressModProgressCloseRoute.Check(t, "Workflow.Progress.Close.Route.acts1_ok")
}

func TestLean_Progress_Close_Route_fact2_waits(t *testing.T) {
	progressModProgressCloseRoute.Check(t, "Workflow.Progress.Close.Route.fact2_waits")
}

func TestLean_Progress_Close_Route_route_stalls(t *testing.T) {
	progressModProgressCloseRoute.Check(t, "Workflow.Progress.Close.Route.route_stalls")
}

var progressModProgressCloseSettle = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressCloseSettle",
	"Workflow.Progress.Close.attestSettled_of_rel",
	"Workflow.Progress.Close.attestationComplete_wait",
	"Workflow.Progress.Close.settle_holds_pending")

func TestLean_Progress_Close_attestSettled_of_rel(t *testing.T) {
	progressModProgressCloseSettle.Check(t, "Workflow.Progress.Close.attestSettled_of_rel")
}

func TestLean_Progress_Close_attestationComplete_wait(t *testing.T) {
	progressModProgressCloseSettle.Check(t, "Workflow.Progress.Close.attestationComplete_wait")
}

func TestLean_Progress_Close_settle_holds_pending(t *testing.T) {
	progressModProgressCloseSettle.Check(t, "Workflow.Progress.Close.settle_holds_pending")
}

var progressModProgressCloseWhole = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressCloseWhole",
	"Workflow.Progress.Close.close_progress",
	"Workflow.Progress.Close.closeRel",
	"Workflow.Progress.Close.fixRel",
	"Workflow.Progress.Close.close_heldBlocked",
	"Workflow.Progress.Close.post_heldBlocked")

func TestLean_Progress_Close_close_progress(t *testing.T) {
	progressModProgressCloseWhole.Check(t, "Workflow.Progress.Close.close_progress")
}

func TestLean_Progress_Close_closeRel(t *testing.T) {
	progressModProgressCloseWhole.Check(t, "Workflow.Progress.Close.closeRel")
}

func TestLean_Progress_Close_fixRel(t *testing.T) {
	progressModProgressCloseWhole.Check(t, "Workflow.Progress.Close.fixRel")
}

func TestLean_Progress_Close_close_heldBlocked(t *testing.T) {
	progressModProgressCloseWhole.Check(t, "Workflow.Progress.Close.close_heldBlocked")
}

func TestLean_Progress_Close_post_heldBlocked(t *testing.T) {
	progressModProgressCloseWhole.Check(t, "Workflow.Progress.Close.post_heldBlocked")
}

var progressModProgressEntry = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressEntry",
	"Workflow.ProgressEntry.Keeps.invAt",
	"Workflow.ProgressEntry.Keeps.step",
	"Workflow.ProgressEntry.closeOwed_keeps",
	"Workflow.ProgressEntry.mootOwed_keeps",
	"Workflow.ProgressEntry.owe_keeps",
	"Workflow.ProgressEntry.putTask_keeps",
	"Workflow.ProgressEntry.putRun_keeps",
	"Workflow.ProgressEntry.forgetRunningAgent_keeps",
	"Workflow.ProgressEntry.rememberRunningAgent_keeps",
	"Workflow.ProgressEntry.mootAgentTask_keeps",
	"Workflow.ProgressEntry.mootAgentWait_keeps",
	"Workflow.ProgressEntry.removeAgentWait_keeps",
	"Workflow.ProgressEntry.rejoinAttester_keeps",
	"Workflow.ProgressEntry.enterReady_keeps",
	"Workflow.ProgressEntry.enterReady_agent_keeps",
	"Workflow.ProgressEntry.waitAgent_keeps")

func TestLean_ProgressEntry_Keeps_invAt(t *testing.T) {
	progressModProgressEntry.Check(t, "Workflow.ProgressEntry.Keeps.invAt")
}

func TestLean_ProgressEntry_Keeps_step(t *testing.T) {
	progressModProgressEntry.Check(t, "Workflow.ProgressEntry.Keeps.step")
}

func TestLean_ProgressEntry_closeOwed_keeps(t *testing.T) {
	progressModProgressEntry.Check(t, "Workflow.ProgressEntry.closeOwed_keeps")
}

func TestLean_ProgressEntry_mootOwed_keeps(t *testing.T) {
	progressModProgressEntry.Check(t, "Workflow.ProgressEntry.mootOwed_keeps")
}

func TestLean_ProgressEntry_owe_keeps(t *testing.T) {
	progressModProgressEntry.Check(t, "Workflow.ProgressEntry.owe_keeps")
}

func TestLean_ProgressEntry_putTask_keeps(t *testing.T) {
	progressModProgressEntry.Check(t, "Workflow.ProgressEntry.putTask_keeps")
}

func TestLean_ProgressEntry_putRun_keeps(t *testing.T) {
	progressModProgressEntry.Check(t, "Workflow.ProgressEntry.putRun_keeps")
}

func TestLean_ProgressEntry_forgetRunningAgent_keeps(t *testing.T) {
	progressModProgressEntry.Check(t, "Workflow.ProgressEntry.forgetRunningAgent_keeps")
}

func TestLean_ProgressEntry_rememberRunningAgent_keeps(t *testing.T) {
	progressModProgressEntry.Check(t, "Workflow.ProgressEntry.rememberRunningAgent_keeps")
}

func TestLean_ProgressEntry_mootAgentTask_keeps(t *testing.T) {
	progressModProgressEntry.Check(t, "Workflow.ProgressEntry.mootAgentTask_keeps")
}

func TestLean_ProgressEntry_mootAgentWait_keeps(t *testing.T) {
	progressModProgressEntry.Check(t, "Workflow.ProgressEntry.mootAgentWait_keeps")
}

func TestLean_ProgressEntry_removeAgentWait_keeps(t *testing.T) {
	progressModProgressEntry.Check(t, "Workflow.ProgressEntry.removeAgentWait_keeps")
}

func TestLean_ProgressEntry_rejoinAttester_keeps(t *testing.T) {
	progressModProgressEntry.Check(t, "Workflow.ProgressEntry.rejoinAttester_keeps")
}

func TestLean_ProgressEntry_enterReady_keeps(t *testing.T) {
	progressModProgressEntry.Check(t, "Workflow.ProgressEntry.enterReady_keeps")
}

func TestLean_ProgressEntry_enterReady_agent_keeps(t *testing.T) {
	progressModProgressEntry.Check(t, "Workflow.ProgressEntry.enterReady_agent_keeps")
}

func TestLean_ProgressEntry_waitAgent_keeps(t *testing.T) {
	progressModProgressEntry.Check(t, "Workflow.ProgressEntry.waitAgent_keeps")
}

var progressModProgressEntryAttest = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressEntryAttest",
	"Workflow.ProgressEntry.fr_queueAttestationRead",
	"Workflow.ProgressEntry.fr_tellInputHead",
	"Workflow.ProgressEntry.grows_finishAttested",
	"Workflow.ProgressEntry.finishAttested_keeps",
	"Workflow.ProgressEntry.grows_mergeAttested",
	"Workflow.ProgressEntry.mergeAttested_keeps",
	"Workflow.ProgressEntry.mergeAttested_task",
	"Workflow.ProgressEntry.grows_waitAttestation",
	"Workflow.ProgressEntry.waitAttestation_keeps",
	"Workflow.ProgressEntry.grows_passAttested",
	"Workflow.ProgressEntry.passAttested_keeps",
	"Workflow.ProgressEntry.passAttested_task")

func TestLean_ProgressEntry_fr_queueAttestationRead(t *testing.T) {
	progressModProgressEntryAttest.Check(t, "Workflow.ProgressEntry.fr_queueAttestationRead")
}

func TestLean_ProgressEntry_fr_tellInputHead(t *testing.T) {
	progressModProgressEntryAttest.Check(t, "Workflow.ProgressEntry.fr_tellInputHead")
}

func TestLean_ProgressEntry_grows_finishAttested(t *testing.T) {
	progressModProgressEntryAttest.Check(t, "Workflow.ProgressEntry.grows_finishAttested")
}

func TestLean_ProgressEntry_finishAttested_keeps(t *testing.T) {
	progressModProgressEntryAttest.Check(t, "Workflow.ProgressEntry.finishAttested_keeps")
}

func TestLean_ProgressEntry_grows_mergeAttested(t *testing.T) {
	progressModProgressEntryAttest.Check(t, "Workflow.ProgressEntry.grows_mergeAttested")
}

func TestLean_ProgressEntry_mergeAttested_keeps(t *testing.T) {
	progressModProgressEntryAttest.Check(t, "Workflow.ProgressEntry.mergeAttested_keeps")
}

func TestLean_ProgressEntry_mergeAttested_task(t *testing.T) {
	progressModProgressEntryAttest.Check(t, "Workflow.ProgressEntry.mergeAttested_task")
}

func TestLean_ProgressEntry_grows_waitAttestation(t *testing.T) {
	progressModProgressEntryAttest.Check(t, "Workflow.ProgressEntry.grows_waitAttestation")
}

func TestLean_ProgressEntry_waitAttestation_keeps(t *testing.T) {
	progressModProgressEntryAttest.Check(t, "Workflow.ProgressEntry.waitAttestation_keeps")
}

func TestLean_ProgressEntry_grows_passAttested(t *testing.T) {
	progressModProgressEntryAttest.Check(t, "Workflow.ProgressEntry.grows_passAttested")
}

func TestLean_ProgressEntry_passAttested_keeps(t *testing.T) {
	progressModProgressEntryAttest.Check(t, "Workflow.ProgressEntry.passAttested_keeps")
}

func TestLean_ProgressEntry_passAttested_task(t *testing.T) {
	progressModProgressEntryAttest.Check(t, "Workflow.ProgressEntry.passAttested_task")
}

var progressModProgressEntryMoves = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressEntryMoves",
	"Workflow.ProgressEntry.grows_holdRetro",
	"Workflow.ProgressEntry.grows_awaitChildren",
	"Workflow.ProgressEntry.grows_rememberHeldRetroAgent",
	"Workflow.ProgressEntry.grows_holdsStart",
	"Workflow.ProgressEntry.grows_enterRest",
	"Workflow.ProgressEntry.grows_enter",
	"Workflow.ProgressEntry.enterRest_keeps",
	"Workflow.ProgressEntry.enter_keeps",
	"Workflow.ProgressEntry.leaves_keeps",
	"Workflow.ProgressEntry.grows_leaves",
	"Workflow.ProgressEntry.leavesFor_keeps",
	"Workflow.ProgressEntry.grows_leavesFor",
	"Workflow.ProgressEntry.leftFrom_keeps",
	"Workflow.ProgressEntry.grows_leftFrom",
	"Workflow.ProgressEntry.toInt_add_one",
	"Workflow.ProgressEntry.len_pos_of_stepAt",
	"Workflow.ProgressEntry.stepAt_next",
	"Workflow.ProgressEntry.doneState_cases",
	"Workflow.ProgressEntry.carried_passedTask",
	"Workflow.ProgressEntry.waitAttestation_keepsQ",
	"Workflow.ProgressEntry.passAttested_held_keeps",
	"Workflow.ProgressEntry.grows_tasks",
	"Workflow.ProgressEntry.grows_moveOn",
	"Workflow.ProgressEntry.moveOn_keeps",
	"Workflow.ProgressEntry.Keeps.drop",
	"Workflow.ProgressEntry.oweFailedFrom_ids",
	"Workflow.ProgressEntry.fr_oweFailed",
	"Workflow.ProgressEntry.forIn_early",
	"Workflow.ProgressEntry.failure_spec",
	"Workflow.ProgressEntry.invalidAgentWait_failed",
	"Workflow.ProgressEntry.setAgentWaitFailure_keeps",
	"Workflow.ProgressEntry.grows_setAgentWaitFailure",
	"Workflow.ProgressEntry.markAgentWait_keeps",
	"Workflow.ProgressEntry.grows_markAgentWait",
	"Workflow.ProgressEntry.inputTail_loop",
	"Workflow.ProgressEntry.grows_inputTail",
	"Workflow.ProgressEntry.grows_returnInput",
	"Workflow.ProgressEntry.inputTail_keeps",
	"Workflow.ProgressEntry.returnInput_keeps",
	"Workflow.ProgressEntry.grows_returnInputs",
	"Workflow.ProgressEntry.returnInputs_keeps",
	"Workflow.ProgressEntry.grows_returnAttested",
	"Workflow.ProgressEntry.returnAttested_true_keeps",
	"Workflow.ProgressEntry.returnAttested_keeps",
	"Workflow.ProgressEntry.firstImpl_step",
	"Workflow.ProgressEntry.isStepPlace_step",
	"Workflow.ProgressEntry.returnTarget_step",
	"Workflow.ProgressEntry.returnWork_zero",
	"Workflow.ProgressEntry.grows_returnWork",
	"Workflow.ProgressEntry.returnWork_keeps")

func TestLean_ProgressEntry_grows_holdRetro(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.grows_holdRetro")
}

func TestLean_ProgressEntry_grows_awaitChildren(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.grows_awaitChildren")
}

func TestLean_ProgressEntry_grows_rememberHeldRetroAgent(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.grows_rememberHeldRetroAgent")
}

func TestLean_ProgressEntry_grows_holdsStart(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.grows_holdsStart")
}

func TestLean_ProgressEntry_grows_enterRest(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.grows_enterRest")
}

func TestLean_ProgressEntry_grows_enter(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.grows_enter")
}

func TestLean_ProgressEntry_enterRest_keeps(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.enterRest_keeps")
}

func TestLean_ProgressEntry_enter_keeps(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.enter_keeps")
}

func TestLean_ProgressEntry_leaves_keeps(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.leaves_keeps")
}

func TestLean_ProgressEntry_grows_leaves(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.grows_leaves")
}

func TestLean_ProgressEntry_leavesFor_keeps(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.leavesFor_keeps")
}

func TestLean_ProgressEntry_grows_leavesFor(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.grows_leavesFor")
}

func TestLean_ProgressEntry_leftFrom_keeps(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.leftFrom_keeps")
}

func TestLean_ProgressEntry_grows_leftFrom(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.grows_leftFrom")
}

func TestLean_ProgressEntry_toInt_add_one(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.toInt_add_one")
}

func TestLean_ProgressEntry_len_pos_of_stepAt(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.len_pos_of_stepAt")
}

func TestLean_ProgressEntry_stepAt_next(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.stepAt_next")
}

func TestLean_ProgressEntry_doneState_cases(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.doneState_cases")
}

func TestLean_ProgressEntry_carried_passedTask(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.carried_passedTask")
}

func TestLean_ProgressEntry_waitAttestation_keepsQ(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.waitAttestation_keepsQ")
}

func TestLean_ProgressEntry_passAttested_held_keeps(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.passAttested_held_keeps")
}

func TestLean_ProgressEntry_grows_tasks(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.grows_tasks")
}

func TestLean_ProgressEntry_grows_moveOn(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.grows_moveOn")
}

func TestLean_ProgressEntry_moveOn_keeps(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.moveOn_keeps")
}

func TestLean_ProgressEntry_Keeps_drop(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.Keeps.drop")
}

func TestLean_ProgressEntry_oweFailedFrom_ids(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.oweFailedFrom_ids")
}

func TestLean_ProgressEntry_fr_oweFailed(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.fr_oweFailed")
}

func TestLean_ProgressEntry_forIn_early(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.forIn_early")
}

func TestLean_ProgressEntry_failure_spec(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.failure_spec")
}

func TestLean_ProgressEntry_invalidAgentWait_failed(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.invalidAgentWait_failed")
}

func TestLean_ProgressEntry_setAgentWaitFailure_keeps(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.setAgentWaitFailure_keeps")
}

func TestLean_ProgressEntry_grows_setAgentWaitFailure(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.grows_setAgentWaitFailure")
}

func TestLean_ProgressEntry_markAgentWait_keeps(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.markAgentWait_keeps")
}

func TestLean_ProgressEntry_grows_markAgentWait(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.grows_markAgentWait")
}

func TestLean_ProgressEntry_inputTail_loop(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.inputTail_loop")
}

func TestLean_ProgressEntry_grows_inputTail(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.grows_inputTail")
}

func TestLean_ProgressEntry_grows_returnInput(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.grows_returnInput")
}

func TestLean_ProgressEntry_inputTail_keeps(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.inputTail_keeps")
}

func TestLean_ProgressEntry_returnInput_keeps(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.returnInput_keeps")
}

func TestLean_ProgressEntry_grows_returnInputs(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.grows_returnInputs")
}

func TestLean_ProgressEntry_returnInputs_keeps(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.returnInputs_keeps")
}

func TestLean_ProgressEntry_grows_returnAttested(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.grows_returnAttested")
}

func TestLean_ProgressEntry_returnAttested_true_keeps(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.returnAttested_true_keeps")
}

func TestLean_ProgressEntry_returnAttested_keeps(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.returnAttested_keeps")
}

func TestLean_ProgressEntry_firstImpl_step(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.firstImpl_step")
}

func TestLean_ProgressEntry_isStepPlace_step(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.isStepPlace_step")
}

func TestLean_ProgressEntry_returnTarget_step(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.returnTarget_step")
}

func TestLean_ProgressEntry_returnWork_zero(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.returnWork_zero")
}

func TestLean_ProgressEntry_grows_returnWork(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.grows_returnWork")
}

func TestLean_ProgressEntry_returnWork_keeps(t *testing.T) {
	progressModProgressEntryMoves.Check(t, "Workflow.ProgressEntry.returnWork_keeps")
}

var progressModProgressEvents = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressEvents",
	"Workflow.ProgressEvents.eventKeeps_delivered",
	"Workflow.ProgressEvents.awaitAgent_keeps_of",
	"Workflow.ProgressEvents.endHold_keeps",
	"Workflow.ProgressEvents.eventKeeps_pullRequest_of")

func TestLean_ProgressEvents_eventKeeps_delivered(t *testing.T) {
	progressModProgressEvents.Check(t, "Workflow.ProgressEvents.eventKeeps_delivered")
}

func TestLean_ProgressEvents_awaitAgent_keeps_of(t *testing.T) {
	progressModProgressEvents.Check(t, "Workflow.ProgressEvents.awaitAgent_keeps_of")
}

func TestLean_ProgressEvents_endHold_keeps(t *testing.T) {
	progressModProgressEvents.Check(t, "Workflow.ProgressEvents.endHold_keeps")
}

func TestLean_ProgressEvents_eventKeeps_pullRequest_of(t *testing.T) {
	progressModProgressEvents.Check(t, "Workflow.ProgressEvents.eventKeeps_pullRequest_of")
}

var progressModProgressEventsFindings = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressEventsFindings",
	"Workflow.ProgressEventsFindings.apart_fact_iff",
	"Workflow.ProgressEventsFindings.apart_no_progress",
	"Workflow.ProgressEventsFindings.apart_stalls",
	"Workflow.ProgressEventsFindings.apart_refutes")

func TestLean_ProgressEventsFindings_apart_fact_iff(t *testing.T) {
	progressModProgressEventsFindings.Check(t, "Workflow.ProgressEventsFindings.apart_fact_iff")
}

func TestLean_ProgressEventsFindings_apart_no_progress(t *testing.T) {
	progressModProgressEventsFindings.Check(t, "Workflow.ProgressEventsFindings.apart_no_progress")
}

func TestLean_ProgressEventsFindings_apart_stalls(t *testing.T) {
	progressModProgressEventsFindings.Check(t, "Workflow.ProgressEventsFindings.apart_stalls")
}

func TestLean_ProgressEventsFindings_apart_refutes(t *testing.T) {
	progressModProgressEventsFindings.Check(t, "Workflow.ProgressEventsFindings.apart_refutes")
}

var progressModProgressEventsWhole = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressEventsWhole",
	"Workflow.ProgressEventsWhole.eventKeeps_agentAvailable",
	"Workflow.ProgressEventsWhole.eventKeeps_workPoint",
	"Workflow.ProgressEventsWhole.eventKeeps_awaitAgent",
	"Workflow.ProgressEventsWhole.eventKeeps_pullRequest",
	"Workflow.ProgressEventsWhole.eventKeeps_settle")

func TestLean_ProgressEventsWhole_eventKeeps_agentAvailable(t *testing.T) {
	progressModProgressEventsWhole.Check(t, "Workflow.ProgressEventsWhole.eventKeeps_agentAvailable")
}

func TestLean_ProgressEventsWhole_eventKeeps_workPoint(t *testing.T) {
	progressModProgressEventsWhole.Check(t, "Workflow.ProgressEventsWhole.eventKeeps_workPoint")
}

func TestLean_ProgressEventsWhole_eventKeeps_awaitAgent(t *testing.T) {
	progressModProgressEventsWhole.Check(t, "Workflow.ProgressEventsWhole.eventKeeps_awaitAgent")
}

func TestLean_ProgressEventsWhole_eventKeeps_pullRequest(t *testing.T) {
	progressModProgressEventsWhole.Check(t, "Workflow.ProgressEventsWhole.eventKeeps_pullRequest")
}

func TestLean_ProgressEventsWhole_eventKeeps_settle(t *testing.T) {
	progressModProgressEventsWhole.Check(t, "Workflow.ProgressEventsWhole.eventKeeps_settle")
}

var progressModProgressFact = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressFact",
	"Workflow.Progress.fact_keeps_progress_of",
	"Workflow.Progress.run_keeps_progress_of")

func TestLean_Progress_fact_keeps_progress_of(t *testing.T) {
	progressModProgressFact.Check(t, "Workflow.Progress.fact_keeps_progress_of")
}

func TestLean_Progress_run_keeps_progress_of(t *testing.T) {
	progressModProgressFact.Check(t, "Workflow.Progress.run_keeps_progress_of")
}

var progressModProgressHeldBlocked = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressHeldBlocked",
	"Workflow.Progress.agentAvailable_blocked")

func TestLean_Progress_agentAvailable_blocked(t *testing.T) {
	progressModProgressHeldBlocked.Check(t, "Workflow.Progress.agentAvailable_blocked")
}

var progressModProgressHeldBridge = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressHeldBridge",
	"Workflow.Progress.HeldBridge.close_eq_heldRelease",
	"Workflow.Progress.HeldBridge.waitersRunNothing_of_inv",
	"Workflow.Progress.HeldBridge.Twin.inv_two_held_starts",
	"Workflow.Progress.HeldBridge.loadContract_of_inv")

func TestLean_Progress_HeldBridge_close_eq_heldRelease(t *testing.T) {
	progressModProgressHeldBridge.Check(t, "Workflow.Progress.HeldBridge.close_eq_heldRelease")
}

func TestLean_Progress_HeldBridge_waitersRunNothing_of_inv(t *testing.T) {
	progressModProgressHeldBridge.Check(t, "Workflow.Progress.HeldBridge.waitersRunNothing_of_inv")
}

func TestLean_Progress_HeldBridge_Twin_inv_two_held_starts(t *testing.T) {
	progressModProgressHeldBridge.Check(t, "Workflow.Progress.HeldBridge.Twin.inv_two_held_starts")
}

func TestLean_Progress_HeldBridge_loadContract_of_inv(t *testing.T) {
	progressModProgressHeldBridge.Check(t, "Workflow.Progress.HeldBridge.loadContract_of_inv")
}

var progressModProgressHeldChain = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressHeldChain",
	"Workflow.Progress.HeldChain.earlier_wf",
	"Workflow.Progress.HeldChain.no_self_block",
	"Workflow.Progress.HeldChain.occupant_not_held",
	"Workflow.Progress.HeldChain.chain_ends",
	"Workflow.Progress.HeldChain.EH.route",
	"Workflow.Progress.HeldChain.EH.t_moves_only_held",
	"Workflow.Progress.HeldChain.EH.blocker_moves")

func TestLean_Progress_HeldChain_earlier_wf(t *testing.T) {
	progressModProgressHeldChain.Check(t, "Workflow.Progress.HeldChain.earlier_wf")
}

func TestLean_Progress_HeldChain_no_self_block(t *testing.T) {
	progressModProgressHeldChain.Check(t, "Workflow.Progress.HeldChain.no_self_block")
}

func TestLean_Progress_HeldChain_occupant_not_held(t *testing.T) {
	progressModProgressHeldChain.Check(t, "Workflow.Progress.HeldChain.occupant_not_held")
}

func TestLean_Progress_HeldChain_chain_ends(t *testing.T) {
	progressModProgressHeldChain.Check(t, "Workflow.Progress.HeldChain.chain_ends")
}

func TestLean_Progress_HeldChain_EH_route(t *testing.T) {
	progressModProgressHeldChain.Check(t, "Workflow.Progress.HeldChain.EH.route")
}

func TestLean_Progress_HeldChain_EH_t_moves_only_held(t *testing.T) {
	progressModProgressHeldChain.Check(t, "Workflow.Progress.HeldChain.EH.t_moves_only_held")
}

func TestLean_Progress_HeldChain_EH_blocker_moves(t *testing.T) {
	progressModProgressHeldChain.Check(t, "Workflow.Progress.HeldChain.EH.blocker_moves")
}

var progressModProgressHolds = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressHolds",
	"Workflow.Progress.Holds.planning_impl_control",
	"Workflow.Progress.Holds.lingers_cx",
	"Workflow.Progress.Holds.planning_retro_control",
	"Workflow.Progress.Holds.beneath_cx",
	"Workflow.Progress.Holds.resting_cx",
	"Workflow.Progress.Holds.child_retro_cx",
	"Workflow.Progress.Holds.awaiting_cx",
	"Workflow.Progress.Holds.ledger_unheld",
	"Workflow.Progress.Holds.held_control",
	"Workflow.Progress.Holds.held_cx",
	"Workflow.Progress.Holds.agent_free_control",
	"Workflow.Progress.Holds.agent_held_cx",
	"Workflow.Progress.Holds.held_free_no_move",
	"Workflow.Progress.Holds.readmit_ends_waits",
	"Workflow.Progress.Holds.stale_free_control",
	"Workflow.Progress.Holds.stale_children_excluded",
	"Workflow.Progress.Holds.holds_stalls",
	"Workflow.Progress.Holds.holds_refutes",
	"Workflow.Progress.Holds.reviewHandler_unheld",
	"Workflow.Progress.Holds.roundSettle_unheld",
	"Workflow.Progress.Holds.review_holds_none")

func TestLean_Progress_Holds_planning_impl_control(t *testing.T) {
	progressModProgressHolds.Check(t, "Workflow.Progress.Holds.planning_impl_control")
}

func TestLean_Progress_Holds_lingers_cx(t *testing.T) {
	progressModProgressHolds.Check(t, "Workflow.Progress.Holds.lingers_cx")
}

func TestLean_Progress_Holds_planning_retro_control(t *testing.T) {
	progressModProgressHolds.Check(t, "Workflow.Progress.Holds.planning_retro_control")
}

func TestLean_Progress_Holds_beneath_cx(t *testing.T) {
	progressModProgressHolds.Check(t, "Workflow.Progress.Holds.beneath_cx")
}

func TestLean_Progress_Holds_resting_cx(t *testing.T) {
	progressModProgressHolds.Check(t, "Workflow.Progress.Holds.resting_cx")
}

func TestLean_Progress_Holds_child_retro_cx(t *testing.T) {
	progressModProgressHolds.Check(t, "Workflow.Progress.Holds.child_retro_cx")
}

func TestLean_Progress_Holds_awaiting_cx(t *testing.T) {
	progressModProgressHolds.Check(t, "Workflow.Progress.Holds.awaiting_cx")
}

func TestLean_Progress_Holds_ledger_unheld(t *testing.T) {
	progressModProgressHolds.Check(t, "Workflow.Progress.Holds.ledger_unheld")
}

func TestLean_Progress_Holds_held_control(t *testing.T) {
	progressModProgressHolds.Check(t, "Workflow.Progress.Holds.held_control")
}

func TestLean_Progress_Holds_held_cx(t *testing.T) {
	progressModProgressHolds.Check(t, "Workflow.Progress.Holds.held_cx")
}

func TestLean_Progress_Holds_agent_free_control(t *testing.T) {
	progressModProgressHolds.Check(t, "Workflow.Progress.Holds.agent_free_control")
}

func TestLean_Progress_Holds_agent_held_cx(t *testing.T) {
	progressModProgressHolds.Check(t, "Workflow.Progress.Holds.agent_held_cx")
}

func TestLean_Progress_Holds_held_free_no_move(t *testing.T) {
	progressModProgressHolds.Check(t, "Workflow.Progress.Holds.held_free_no_move")
}

func TestLean_Progress_Holds_readmit_ends_waits(t *testing.T) {
	progressModProgressHolds.Check(t, "Workflow.Progress.Holds.readmit_ends_waits")
}

func TestLean_Progress_Holds_stale_free_control(t *testing.T) {
	progressModProgressHolds.Check(t, "Workflow.Progress.Holds.stale_free_control")
}

func TestLean_Progress_Holds_stale_children_excluded(t *testing.T) {
	progressModProgressHolds.Check(t, "Workflow.Progress.Holds.stale_children_excluded")
}

func TestLean_Progress_Holds_holds_stalls(t *testing.T) {
	progressModProgressHolds.Check(t, "Workflow.Progress.Holds.holds_stalls")
}

func TestLean_Progress_Holds_holds_refutes(t *testing.T) {
	progressModProgressHolds.Check(t, "Workflow.Progress.Holds.holds_refutes")
}

func TestLean_Progress_Holds_reviewHandler_unheld(t *testing.T) {
	progressModProgressHolds.Check(t, "Workflow.Progress.Holds.reviewHandler_unheld")
}

func TestLean_Progress_Holds_roundSettle_unheld(t *testing.T) {
	progressModProgressHolds.Check(t, "Workflow.Progress.Holds.roundSettle_unheld")
}

func TestLean_Progress_Holds_review_holds_none(t *testing.T) {
	progressModProgressHolds.Check(t, "Workflow.Progress.Holds.review_holds_none")
}

var progressModProgressKept = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressKept",
	"Workflow.Progress.kept_empty")

func TestLean_Progress_kept_empty(t *testing.T) {
	progressModProgressKept.Check(t, "Workflow.Progress.kept_empty")
}

var progressModProgressPassHead = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressPassHead",
	"Workflow.PassHead.step_passReadHead",
	"Workflow.Progress.not_noReadHead",
	"Workflow.Progress.coverBad_eq",
	"Workflow.Progress.noReadHead_control",
	"Workflow.Progress.reviewHandler_passReadHead",
	"Workflow.Progress.roundSettle_passReadHead")

func TestLean_PassHead_step_passReadHead(t *testing.T) {
	progressModProgressPassHead.Check(t, "Workflow.PassHead.step_passReadHead")
}

func TestLean_Progress_not_noReadHead(t *testing.T) {
	progressModProgressPassHead.Check(t, "Workflow.Progress.not_noReadHead")
}

func TestLean_Progress_coverBad_eq(t *testing.T) {
	progressModProgressPassHead.Check(t, "Workflow.Progress.coverBad_eq")
}

func TestLean_Progress_noReadHead_control(t *testing.T) {
	progressModProgressPassHead.Check(t, "Workflow.Progress.noReadHead_control")
}

func TestLean_Progress_reviewHandler_passReadHead(t *testing.T) {
	progressModProgressPassHead.Check(t, "Workflow.Progress.reviewHandler_passReadHead")
}

func TestLean_Progress_roundSettle_passReadHead(t *testing.T) {
	progressModProgressPassHead.Check(t, "Workflow.Progress.roundSettle_passReadHead")
}

var progressModProgressRelease = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressRelease",
	"Workflow.Progress.headOf_putInput_unsorted",
	"Workflow.Progress.owed_releases",
	"Workflow.Progress.report_releases",
	"Workflow.Progress.read_releases",
	"Workflow.Progress.headOf_putInput",
	"Workflow.Progress.read_releases_ownHead",
	"Workflow.Progress.join_releases",
	"Workflow.Progress.waitsOn_releases",
	"Workflow.Progress.needsWait_releases",
	"Workflow.Progress.acceptance_releases",
	"Workflow.Progress.pullRequestElsewhere_releases",
	"Workflow.Progress.reviewRound_releases",
	"Workflow.Progress.closeHeld_releases",
	"Workflow.Progress.mergedIntoIssueBase_releases",
	"Workflow.Progress.pullRequestClosed_releases",
	"Workflow.Progress.mergeQueued_releases",
	"Workflow.Progress.startReady_releases",
	"Workflow.Progress.startReadyJoin_releases",
	"Workflow.Progress.engineMove_releases",
	"Workflow.Progress.heldByVerifying_releases",
	"Workflow.Progress.pendingHold_releases",
	"Workflow.Progress.gitHubMerge_keepsNoConflict",
	"Workflow.Progress.gitHubMerge_keepsNoConflict_witness")

func TestLean_Progress_pendingHold_releases(t *testing.T) {
	progressModProgressRelease.Check(t, "Workflow.Progress.pendingHold_releases")
}

func TestLean_Progress_headOf_putInput_unsorted(t *testing.T) {
	progressModProgressRelease.Check(t, "Workflow.Progress.headOf_putInput_unsorted")
}

func TestLean_Progress_owed_releases(t *testing.T) {
	progressModProgressRelease.Check(t, "Workflow.Progress.owed_releases")
}

func TestLean_Progress_report_releases(t *testing.T) {
	progressModProgressRelease.Check(t, "Workflow.Progress.report_releases")
}

func TestLean_Progress_read_releases(t *testing.T) {
	progressModProgressRelease.Check(t, "Workflow.Progress.read_releases")
}

func TestLean_Progress_headOf_putInput(t *testing.T) {
	progressModProgressRelease.Check(t, "Workflow.Progress.headOf_putInput")
}

func TestLean_Progress_read_releases_ownHead(t *testing.T) {
	progressModProgressRelease.Check(t, "Workflow.Progress.read_releases_ownHead")
}

func TestLean_Progress_join_releases(t *testing.T) {
	progressModProgressRelease.Check(t, "Workflow.Progress.join_releases")
}

func TestLean_Progress_waitsOn_releases(t *testing.T) {
	progressModProgressRelease.Check(t, "Workflow.Progress.waitsOn_releases")
}

func TestLean_Progress_needsWait_releases(t *testing.T) {
	progressModProgressRelease.Check(t, "Workflow.Progress.needsWait_releases")
}

func TestLean_Progress_acceptance_releases(t *testing.T) {
	progressModProgressRelease.Check(t, "Workflow.Progress.acceptance_releases")
}

func TestLean_Progress_pullRequestElsewhere_releases(t *testing.T) {
	progressModProgressRelease.Check(t, "Workflow.Progress.pullRequestElsewhere_releases")
}

func TestLean_Progress_reviewRound_releases(t *testing.T) {
	progressModProgressRelease.Check(t, "Workflow.Progress.reviewRound_releases")
}

func TestLean_Progress_closeHeld_releases(t *testing.T) {
	progressModProgressRelease.Check(t, "Workflow.Progress.closeHeld_releases")
}

func TestLean_Progress_mergedIntoIssueBase_releases(t *testing.T) {
	progressModProgressRelease.Check(t, "Workflow.Progress.mergedIntoIssueBase_releases")
}

func TestLean_Progress_pullRequestClosed_releases(t *testing.T) {
	progressModProgressRelease.Check(t, "Workflow.Progress.pullRequestClosed_releases")
}

func TestLean_Progress_mergeQueued_releases(t *testing.T) {
	progressModProgressRelease.Check(t, "Workflow.Progress.mergeQueued_releases")
}

func TestLean_Progress_startReady_releases(t *testing.T) {
	progressModProgressRelease.Check(t, "Workflow.Progress.startReady_releases")
}

func TestLean_Progress_startReadyJoin_releases(t *testing.T) {
	progressModProgressRelease.Check(t, "Workflow.Progress.startReadyJoin_releases")
}

func TestLean_Progress_engineMove_releases(t *testing.T) {
	progressModProgressRelease.Check(t, "Workflow.Progress.engineMove_releases")
}

func TestLean_Progress_heldByVerifying_releases(t *testing.T) {
	progressModProgressRelease.Check(t, "Workflow.Progress.heldByVerifying_releases")
}

func TestLean_Progress_gitHubMerge_keepsNoConflict(t *testing.T) {
	progressModProgressRelease.Check(t, "Workflow.Progress.gitHubMerge_keepsNoConflict")
}

func TestLean_Progress_gitHubMerge_keepsNoConflict_witness(t *testing.T) {
	progressModProgressRelease.Check(t, "Workflow.Progress.gitHubMerge_keepsNoConflict_witness")
}

var progressModProgressRelease2 = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressRelease2",
	"Workflow.Progress.held_releases",
	"Workflow.Progress.held_moves",
	"Workflow.Progress.HeldOccupantCx.cx_unreleased",
	"Workflow.Progress.HeldOccupantCx.control_released")

func TestLean_Progress_held_releases(t *testing.T) {
	progressModProgressRelease2.Check(t, "Workflow.Progress.held_releases")
}

func TestLean_Progress_held_moves(t *testing.T) {
	progressModProgressRelease2.Check(t, "Workflow.Progress.held_moves")
}

func TestLean_Progress_HeldOccupantCx_cx_unreleased(t *testing.T) {
	progressModProgressRelease2.Check(t, "Workflow.Progress.HeldOccupantCx.cx_unreleased")
}

func TestLean_Progress_HeldOccupantCx_control_released(t *testing.T) {
	progressModProgressRelease2.Check(t, "Workflow.Progress.HeldOccupantCx.control_released")
}

var progressModProgressReport = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressReport",
	"Workflow.ProgressReport.report_invAt",
	"Workflow.ProgressReport.reportKeeps_of",
	"Workflow.ProgressReport.reportKeeps")

func TestLean_ProgressReport_report_invAt(t *testing.T) {
	progressModProgressReport.Check(t, "Workflow.ProgressReport.report_invAt")
}

func TestLean_ProgressReport_reportKeeps_of(t *testing.T) {
	progressModProgressReport.Check(t, "Workflow.ProgressReport.reportKeeps_of")
}

func TestLean_ProgressReport_reportKeeps(t *testing.T) {
	progressModProgressReport.Check(t, "Workflow.ProgressReport.reportKeeps")
}

var progressModProgressReportFrame = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressReportFrame",
	"Workflow.ProgressReport.entry_spec",
	"Workflow.ProgressReport.returnTo_lt")

func TestLean_ProgressReport_entry_spec(t *testing.T) {
	progressModProgressReportFrame.Check(t, "Workflow.ProgressReport.entry_spec")
}

func TestLean_ProgressReport_returnTo_lt(t *testing.T) {
	progressModProgressReportFrame.Check(t, "Workflow.ProgressReport.returnTo_lt")
}

var progressModProgressReportRound = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressReportRound",
	"Workflow.ProgressReport.settleRound_keeps_of",
	"Workflow.ProgressReport.settleRound_keeps")

func TestLean_ProgressReport_settleRound_keeps_of(t *testing.T) {
	progressModProgressReportRound.Check(t, "Workflow.ProgressReport.settleRound_keeps_of")
}

func TestLean_ProgressReport_settleRound_keeps(t *testing.T) {
	progressModProgressReportRound.Check(t, "Workflow.ProgressReport.settleRound_keeps")
}

var progressModProgressReportStill = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressReportStill",
	"Workflow.ProgressReport.report_still")

func TestLean_ProgressReport_report_still(t *testing.T) {
	progressModProgressReportStill.Check(t, "Workflow.ProgressReport.report_still")
}

var progressModProgressReportTaken = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressReportTaken",
	"Workflow.ProgressReport.taken_keeps_of")

func TestLean_ProgressReport_taken_keeps_of(t *testing.T) {
	progressModProgressReportTaken.Check(t, "Workflow.ProgressReport.taken_keeps_of")
}

var progressModProgressRequests = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressRequests",
	"Workflow.ProgressRequests.moveBack_keeps",
	"Workflow.ProgressRequests.waitAgent_unwaited",
	"Workflow.ProgressRequests.restartOut_keeps",
	"Workflow.ProgressRequests.eventKeeps_backward",
	"Workflow.ProgressRequests.eventKeeps_retry",
	"Workflow.ProgressRequests.eventKeeps_workerLost")

func TestLean_ProgressRequests_moveBack_keeps(t *testing.T) {
	progressModProgressRequests.Check(t, "Workflow.ProgressRequests.moveBack_keeps")
}

func TestLean_ProgressRequests_waitAgent_unwaited(t *testing.T) {
	progressModProgressRequests.Check(t, "Workflow.ProgressRequests.waitAgent_unwaited")
}

func TestLean_ProgressRequests_restartOut_keeps(t *testing.T) {
	progressModProgressRequests.Check(t, "Workflow.ProgressRequests.restartOut_keeps")
}

func TestLean_ProgressRequests_eventKeeps_backward(t *testing.T) {
	progressModProgressRequests.Check(t, "Workflow.ProgressRequests.eventKeeps_backward")
}

func TestLean_ProgressRequests_eventKeeps_retry(t *testing.T) {
	progressModProgressRequests.Check(t, "Workflow.ProgressRequests.eventKeeps_retry")
}

func TestLean_ProgressRequests_eventKeeps_workerLost(t *testing.T) {
	progressModProgressRequests.Check(t, "Workflow.ProgressRequests.eventKeeps_workerLost")
}

var progressModProgressSelfCovered = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressSelfCovered",
	"Workflow.Progress.write_selfCovered",
	"Workflow.Progress.write_noMergeWaits",
	"Workflow.Progress.selfStale_selfFail_fail",
	"Workflow.Progress.selfCovered_control",
	"Workflow.Progress.SelfCov.r1_route",
	"Workflow.Progress.SelfCov.r1_excluded",
	"Workflow.Progress.SelfCov.r2_route",
	"Workflow.Progress.SelfCov.r2_excluded",
	"Workflow.Progress.SelfCov.r2_control",
	"Workflow.Progress.SelfCov.r3_route",
	"Workflow.Progress.SelfCov.r3_excluded",
	"Workflow.Progress.SelfCov.r4_route",
	"Workflow.Progress.SelfCov.r4_excluded",
	"Workflow.Progress.SelfCov.r5_route",
	"Workflow.Progress.SelfCov.r5_excluded",
	"Workflow.Progress.SelfCov.r6_route",
	"Workflow.Progress.SelfCov.round_write_breaks")

func TestLean_Progress_write_selfCovered(t *testing.T) {
	progressModProgressSelfCovered.Check(t, "Workflow.Progress.write_selfCovered")
}

func TestLean_Progress_write_noMergeWaits(t *testing.T) {
	progressModProgressSelfCovered.Check(t, "Workflow.Progress.write_noMergeWaits")
}

func TestLean_Progress_selfStale_selfFail_fail(t *testing.T) {
	progressModProgressSelfCovered.Check(t, "Workflow.Progress.selfStale_selfFail_fail")
}

func TestLean_Progress_selfCovered_control(t *testing.T) {
	progressModProgressSelfCovered.Check(t, "Workflow.Progress.selfCovered_control")
}

func TestLean_Progress_SelfCov_r1_route(t *testing.T) {
	progressModProgressSelfCovered.Check(t, "Workflow.Progress.SelfCov.r1_route")
}

func TestLean_Progress_SelfCov_r1_excluded(t *testing.T) {
	progressModProgressSelfCovered.Check(t, "Workflow.Progress.SelfCov.r1_excluded")
}

func TestLean_Progress_SelfCov_r2_route(t *testing.T) {
	progressModProgressSelfCovered.Check(t, "Workflow.Progress.SelfCov.r2_route")
}

func TestLean_Progress_SelfCov_r2_excluded(t *testing.T) {
	progressModProgressSelfCovered.Check(t, "Workflow.Progress.SelfCov.r2_excluded")
}

func TestLean_Progress_SelfCov_r2_control(t *testing.T) {
	progressModProgressSelfCovered.Check(t, "Workflow.Progress.SelfCov.r2_control")
}

func TestLean_Progress_SelfCov_r3_route(t *testing.T) {
	progressModProgressSelfCovered.Check(t, "Workflow.Progress.SelfCov.r3_route")
}

func TestLean_Progress_SelfCov_r3_excluded(t *testing.T) {
	progressModProgressSelfCovered.Check(t, "Workflow.Progress.SelfCov.r3_excluded")
}

func TestLean_Progress_SelfCov_r4_route(t *testing.T) {
	progressModProgressSelfCovered.Check(t, "Workflow.Progress.SelfCov.r4_route")
}

func TestLean_Progress_SelfCov_r4_excluded(t *testing.T) {
	progressModProgressSelfCovered.Check(t, "Workflow.Progress.SelfCov.r4_excluded")
}

func TestLean_Progress_SelfCov_r5_route(t *testing.T) {
	progressModProgressSelfCovered.Check(t, "Workflow.Progress.SelfCov.r5_route")
}

func TestLean_Progress_SelfCov_r5_excluded(t *testing.T) {
	progressModProgressSelfCovered.Check(t, "Workflow.Progress.SelfCov.r5_excluded")
}

func TestLean_Progress_SelfCov_r6_route(t *testing.T) {
	progressModProgressSelfCovered.Check(t, "Workflow.Progress.SelfCov.r6_route")
}

func TestLean_Progress_SelfCov_round_write_breaks(t *testing.T) {
	progressModProgressSelfCovered.Check(t, "Workflow.Progress.SelfCov.round_write_breaks")
}

var progressModProgressSettle = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressSettle",
	"Workflow.ProgressSettle.eventKeeps_settleStart",
	"Workflow.ProgressSettle.endOverRuns_keeps",
	"Workflow.ProgressSettle.joinCarried_keeps",
	"Workflow.ProgressSettle.releaseHeldRetro_inv",
	"Workflow.ProgressSettle.eventKeeps_settle_of")

func TestLean_ProgressSettle_eventKeeps_settleStart(t *testing.T) {
	progressModProgressSettle.Check(t, "Workflow.ProgressSettle.eventKeeps_settleStart")
}

func TestLean_ProgressSettle_endOverRuns_keeps(t *testing.T) {
	progressModProgressSettle.Check(t, "Workflow.ProgressSettle.endOverRuns_keeps")
}

func TestLean_ProgressSettle_joinCarried_keeps(t *testing.T) {
	progressModProgressSettle.Check(t, "Workflow.ProgressSettle.joinCarried_keeps")
}

func TestLean_ProgressSettle_releaseHeldRetro_inv(t *testing.T) {
	progressModProgressSettle.Check(t, "Workflow.ProgressSettle.releaseHeldRetro_inv")
}

func TestLean_ProgressSettle_eventKeeps_settle_of(t *testing.T) {
	progressModProgressSettle.Check(t, "Workflow.ProgressSettle.eventKeeps_settle_of")
}

var progressModProgressStalls = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressStalls",
	"Workflow.Progress.Stalls.Stalls.refutes",
	"Workflow.Progress.Stalls.mergeAtClosedPull_stalls",
	"Workflow.Progress.Stalls.staleEvidence_stalls",
	"Workflow.Progress.Stalls.finishedAttester_stalls",
	"Workflow.Progress.Stalls.pullMoved_stalls",
	"Workflow.Progress.Stalls.approvalNotAtHead_stalls",
	"Workflow.Progress.Stalls.mergeMissingHead_stalls",
	"Workflow.Progress.Stalls.workNotStanding_stalls",
	"Workflow.Progress.Stalls.headsUnrecorded_stalls",
	"Workflow.Progress.Stalls.mainGate_stalls",
	"Workflow.Progress.Stalls.reviewRound_stalls",
	"Workflow.Progress.Stalls.settleFixpoint_onePass",
	"Workflow.Progress.Stalls.readmit_stalls",
	"Workflow.Progress.Stalls.readmit_start_stalls",
	"Workflow.Progress.Stalls.readmit_agent_stalls",
	"Workflow.Progress.Stalls.readmit_needs_noMergeWaits")

func TestLean_Progress_Stalls_Stalls_refutes(t *testing.T) {
	progressModProgressStalls.Check(t, "Workflow.Progress.Stalls.Stalls.refutes")
}

func TestLean_Progress_Stalls_mergeAtClosedPull_stalls(t *testing.T) {
	progressModProgressStalls.Check(t, "Workflow.Progress.Stalls.mergeAtClosedPull_stalls")
}

func TestLean_Progress_Stalls_staleEvidence_stalls(t *testing.T) {
	progressModProgressStalls.Check(t, "Workflow.Progress.Stalls.staleEvidence_stalls")
}

func TestLean_Progress_Stalls_finishedAttester_stalls(t *testing.T) {
	progressModProgressStalls.Check(t, "Workflow.Progress.Stalls.finishedAttester_stalls")
}

func TestLean_Progress_Stalls_pullMoved_stalls(t *testing.T) {
	progressModProgressStalls.Check(t, "Workflow.Progress.Stalls.pullMoved_stalls")
}

func TestLean_Progress_Stalls_approvalNotAtHead_stalls(t *testing.T) {
	progressModProgressStalls.Check(t, "Workflow.Progress.Stalls.approvalNotAtHead_stalls")
}

func TestLean_Progress_Stalls_mergeMissingHead_stalls(t *testing.T) {
	progressModProgressStalls.Check(t, "Workflow.Progress.Stalls.mergeMissingHead_stalls")
}

func TestLean_Progress_Stalls_workNotStanding_stalls(t *testing.T) {
	progressModProgressStalls.Check(t, "Workflow.Progress.Stalls.workNotStanding_stalls")
}

func TestLean_Progress_Stalls_headsUnrecorded_stalls(t *testing.T) {
	progressModProgressStalls.Check(t, "Workflow.Progress.Stalls.headsUnrecorded_stalls")
}

func TestLean_Progress_Stalls_mainGate_stalls(t *testing.T) {
	progressModProgressStalls.Check(t, "Workflow.Progress.Stalls.mainGate_stalls")
}

func TestLean_Progress_Stalls_reviewRound_stalls(t *testing.T) {
	progressModProgressStalls.Check(t, "Workflow.Progress.Stalls.reviewRound_stalls")
}

func TestLean_Progress_Stalls_settleFixpoint_onePass(t *testing.T) {
	progressModProgressStalls.Check(t, "Workflow.Progress.Stalls.settleFixpoint_onePass")
}

func TestLean_Progress_Stalls_readmit_stalls(t *testing.T) {
	progressModProgressStalls.Check(t, "Workflow.Progress.Stalls.readmit_stalls")
}

func TestLean_Progress_Stalls_readmit_start_stalls(t *testing.T) {
	progressModProgressStalls.Check(t, "Workflow.Progress.Stalls.readmit_start_stalls")
}

func TestLean_Progress_Stalls_readmit_agent_stalls(t *testing.T) {
	progressModProgressStalls.Check(t, "Workflow.Progress.Stalls.readmit_agent_stalls")
}

func TestLean_Progress_Stalls_readmit_needs_noMergeWaits(t *testing.T) {
	progressModProgressStalls.Check(t, "Workflow.Progress.Stalls.readmit_needs_noMergeWaits")
}

var progressModProgressStallsReview = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressStallsReview",
	"Workflow.Progress.Stalls.reviewHandler_stalls")

func TestLean_Progress_Stalls_reviewHandler_stalls(t *testing.T) {
	progressModProgressStallsReview.Check(t, "Workflow.Progress.Stalls.reviewHandler_stalls")
}

var progressModProgressStated = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressStated",
	"Workflow.Progress.contract_of_L",
	"Workflow.Progress.contractL_of",
	"Workflow.Progress.invL_of",
	"Workflow.Progress.inv_of_L",
	"Workflow.Progress.actsOK_of_actsL",
	"Workflow.Progress.actsL_of_actsOK",
	"Workflow.Progress.factActs_of_L",
	"Workflow.Progress.factActsL_of",
	"Workflow.Progress.factsOKL_of",
	"Workflow.Progress.oneSink_refutes_two_sinks",
	"Workflow.Progress.oneSink_one_sink",
	"Workflow.Progress.oneSink_two_sinks_at_merge")

func TestLean_Progress_contract_of_L(t *testing.T) {
	progressModProgressStated.Check(t, "Workflow.Progress.contract_of_L")
}

func TestLean_Progress_contractL_of(t *testing.T) {
	progressModProgressStated.Check(t, "Workflow.Progress.contractL_of")
}

func TestLean_Progress_invL_of(t *testing.T) {
	progressModProgressStated.Check(t, "Workflow.Progress.invL_of")
}

func TestLean_Progress_inv_of_L(t *testing.T) {
	progressModProgressStated.Check(t, "Workflow.Progress.inv_of_L")
}

func TestLean_Progress_actsOK_of_actsL(t *testing.T) {
	progressModProgressStated.Check(t, "Workflow.Progress.actsOK_of_actsL")
}

func TestLean_Progress_actsL_of_actsOK(t *testing.T) {
	progressModProgressStated.Check(t, "Workflow.Progress.actsL_of_actsOK")
}

func TestLean_Progress_factActs_of_L(t *testing.T) {
	progressModProgressStated.Check(t, "Workflow.Progress.factActs_of_L")
}

func TestLean_Progress_factActsL_of(t *testing.T) {
	progressModProgressStated.Check(t, "Workflow.Progress.factActsL_of")
}

func TestLean_Progress_factsOKL_of(t *testing.T) {
	progressModProgressStated.Check(t, "Workflow.Progress.factsOKL_of")
}

func TestLean_Progress_oneSink_refutes_two_sinks(t *testing.T) {
	progressModProgressStated.Check(t, "Workflow.Progress.oneSink_refutes_two_sinks")
}

func TestLean_Progress_oneSink_one_sink(t *testing.T) {
	progressModProgressStated.Check(t, "Workflow.Progress.oneSink_one_sink")
}

func TestLean_Progress_oneSink_two_sinks_at_merge(t *testing.T) {
	progressModProgressStated.Check(t, "Workflow.Progress.oneSink_two_sinks_at_merge")
}

var progressModProgressWhole = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressWhole",
	"Workflow.Progress.allEventsKeep_step")

func TestLean_Progress_allEventsKeep_step(t *testing.T) {
	progressModProgressWhole.Check(t, "Workflow.Progress.allEventsKeep_step")
}

var progressModProgressWrites = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressWrites",
	"Workflow.Progress.Writes.ledger_readmit",
	"Workflow.Progress.Writes.ledger_gitHub",
	"Workflow.Progress.Writes.heldStart_phase",
	"Workflow.Progress.Writes.closeAct_noMergeWaits",
	"Workflow.Progress.Writes.ledger_reviewHandler",
	"Workflow.Progress.Writes.ledger_roundSettle")

func TestLean_Progress_Writes_ledger_readmit(t *testing.T) {
	progressModProgressWrites.Check(t, "Workflow.Progress.Writes.ledger_readmit")
}

func TestLean_Progress_Writes_ledger_gitHub(t *testing.T) {
	progressModProgressWrites.Check(t, "Workflow.Progress.Writes.ledger_gitHub")
}

func TestLean_Progress_Writes_heldStart_phase(t *testing.T) {
	progressModProgressWrites.Check(t, "Workflow.Progress.Writes.heldStart_phase")
}

func TestLean_Progress_Writes_closeAct_noMergeWaits(t *testing.T) {
	progressModProgressWrites.Check(t, "Workflow.Progress.Writes.closeAct_noMergeWaits")
}

func TestLean_Progress_Writes_ledger_reviewHandler(t *testing.T) {
	progressModProgressWrites.Check(t, "Workflow.Progress.Writes.ledger_reviewHandler")
}

func TestLean_Progress_Writes_ledger_roundSettle(t *testing.T) {
	progressModProgressWrites.Check(t, "Workflow.Progress.Writes.ledger_roundSettle")
}

var progressModWitnessesReachFinishedOnMain = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.ReachFinishedOnMain",
	"Workflow.Witnesses.ReachFinishedOnMain.witness_stuck",
	"Workflow.Witnesses.ReachFinishedOnMain.witness_off_main_stalls",
	"Workflow.Witnesses.ReachFinishedOnMain.route_stalls",
	"Workflow.Witnesses.ReachFinishedOnMain.acts1_ok",
	"Workflow.Witnesses.ReachFinishedOnMain.acts2_ok",
	"Workflow.Witnesses.ReachFinishedOnMain.acts3_ok",
	"Workflow.Witnesses.ReachFinishedOnMain.acts4_ok",
	"Workflow.Witnesses.ReachFinishedOnMain.acts5_ok",
	"Workflow.Witnesses.ReachFinishedOnMain.route_off_main_stalls",
	"Workflow.Witnesses.ReachFinishedOnMain.acts3o_ok",
	"Workflow.Witnesses.ReachFinishedOnMain.acts4o_ok",
	"Workflow.Witnesses.ReachFinishedOnMain.acts5o_ok",
	"Workflow.Witnesses.ReachFinishedOnMain.control_passed_on_main_rejoined",
	"Workflow.Witnesses.ReachFinishedOnMain.control_flag_drops")

func TestLean_Witnesses_ReachFinishedOnMain_witness_stuck(t *testing.T) {
	progressModWitnessesReachFinishedOnMain.Check(t, "Workflow.Witnesses.ReachFinishedOnMain.witness_stuck")
}

func TestLean_Witnesses_ReachFinishedOnMain_witness_off_main_stalls(t *testing.T) {
	progressModWitnessesReachFinishedOnMain.Check(t, "Workflow.Witnesses.ReachFinishedOnMain.witness_off_main_stalls")
}

func TestLean_Witnesses_ReachFinishedOnMain_route_stalls(t *testing.T) {
	progressModWitnessesReachFinishedOnMain.Check(t, "Workflow.Witnesses.ReachFinishedOnMain.route_stalls")
}

func TestLean_Witnesses_ReachFinishedOnMain_acts1_ok(t *testing.T) {
	progressModWitnessesReachFinishedOnMain.Check(t, "Workflow.Witnesses.ReachFinishedOnMain.acts1_ok")
}

func TestLean_Witnesses_ReachFinishedOnMain_acts2_ok(t *testing.T) {
	progressModWitnessesReachFinishedOnMain.Check(t, "Workflow.Witnesses.ReachFinishedOnMain.acts2_ok")
}

func TestLean_Witnesses_ReachFinishedOnMain_acts3_ok(t *testing.T) {
	progressModWitnessesReachFinishedOnMain.Check(t, "Workflow.Witnesses.ReachFinishedOnMain.acts3_ok")
}

func TestLean_Witnesses_ReachFinishedOnMain_acts4_ok(t *testing.T) {
	progressModWitnessesReachFinishedOnMain.Check(t, "Workflow.Witnesses.ReachFinishedOnMain.acts4_ok")
}

func TestLean_Witnesses_ReachFinishedOnMain_acts5_ok(t *testing.T) {
	progressModWitnessesReachFinishedOnMain.Check(t, "Workflow.Witnesses.ReachFinishedOnMain.acts5_ok")
}

func TestLean_Witnesses_ReachFinishedOnMain_route_off_main_stalls(t *testing.T) {
	progressModWitnessesReachFinishedOnMain.Check(t, "Workflow.Witnesses.ReachFinishedOnMain.route_off_main_stalls")
}

func TestLean_Witnesses_ReachFinishedOnMain_acts3o_ok(t *testing.T) {
	progressModWitnessesReachFinishedOnMain.Check(t, "Workflow.Witnesses.ReachFinishedOnMain.acts3o_ok")
}

func TestLean_Witnesses_ReachFinishedOnMain_acts4o_ok(t *testing.T) {
	progressModWitnessesReachFinishedOnMain.Check(t, "Workflow.Witnesses.ReachFinishedOnMain.acts4o_ok")
}

func TestLean_Witnesses_ReachFinishedOnMain_acts5o_ok(t *testing.T) {
	progressModWitnessesReachFinishedOnMain.Check(t, "Workflow.Witnesses.ReachFinishedOnMain.acts5o_ok")
}

func TestLean_Witnesses_ReachFinishedOnMain_control_passed_on_main_rejoined(t *testing.T) {
	progressModWitnessesReachFinishedOnMain.Check(t, "Workflow.Witnesses.ReachFinishedOnMain.control_passed_on_main_rejoined")
}

func TestLean_Witnesses_ReachFinishedOnMain_control_flag_drops(t *testing.T) {
	progressModWitnessesReachFinishedOnMain.Check(t, "Workflow.Witnesses.ReachFinishedOnMain.control_flag_drops")
}

var progressModWitnessesReachMergeMissing = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.ReachMergeMissing",
	"Workflow.Witnesses.ReachMergeMissing.route_stalls",
	"Workflow.Witnesses.ReachMergeMissing.route_rejoins",
	"Workflow.Witnesses.ReachMergeMissing.control_capture_before_enqueue",
	"Workflow.Witnesses.ReachMergeMissing.changed_attestation_keeps_current_work",
	"Workflow.Witnesses.ReachMergeMissing.no_head_gate_notice",
	"Workflow.Witnesses.ReachMergeMissing.missing_heads_gate_notice",
	"Workflow.Witnesses.ReachMergeMissing.partial_read_gate_notice",
	"Workflow.Witnesses.ReachMergeMissing.gate_moved_pass_precedes_notice",
	"Workflow.Witnesses.ReachMergeMissing.gate_moved_blocked_work_precedes_notice",
	"Workflow.Witnesses.ReachMergeMissing.gate_rejoins_with_passed_need",
	"Workflow.Witnesses.ReachMergeMissing.gate_rejoins_without_current_run",
	"Workflow.Witnesses.ReachMergeMissing.gate_reads_with_current_run",
	"Workflow.Witnesses.ReachMergeMissing.gate_already_queued_read_counts",
	"Workflow.Witnesses.ReachMergeMissing.gate_unread_blocked_notifies_once",
	"Workflow.Witnesses.ReachMergeMissing.gate_rejoins_after_unread_gate_head_changes",
	"Workflow.Witnesses.ReachMergeMissing.gate_rejoins_after_unread_gate_input_changes",
	"Workflow.Witnesses.ReachMergeMissing.gate_rejoins_after_standing_work_read",
	"Workflow.Witnesses.ReachMergeMissing.gate_work_blocked_names_input_once",
	"Workflow.Witnesses.ReachMergeMissing.gate_rejoins_after_work_gate_head_changes",
	"Workflow.Witnesses.ReachMergeMissing.gate_rejoins_after_work_gate_input_changes",
	"Workflow.Witnesses.ReachMergeMissing.gate_covered_work_stays_quiet",
	"Workflow.Witnesses.ReachMergeMissing.gate_work_and_attestation_stalls_share_notice_key",
	"Workflow.Witnesses.ReachMergeMissing.pending_hold_start_contract",
	"Workflow.Witnesses.ReachMergeMissing.pending_hold_reached_by_close",
	"Workflow.Witnesses.ReachMergeMissing.pending_hold_scoped",
	"Workflow.Witnesses.ReachMergeMissing.pending_hold_old_statement_false",
	"Workflow.Witnesses.ReachMergeMissing.pending_hold_is_next_move",
	"Workflow.Witnesses.ReachMergeMissing.pending_hold_next_settle_records_wait",
	"Workflow.Witnesses.ReachMergeMissing.pending_hold_no_verifier_control",
	"Workflow.Witnesses.ReachMergeMissing.control_passed_split_breaks",
	"Workflow.Witnesses.ReachMergeMissing.acts1_ok",
	"Workflow.Witnesses.ReachMergeMissing.acts2_ok",
	"Workflow.Witnesses.ReachMergeMissing.control_full",
	"Workflow.Witnesses.ReachMergeMissing.guard_takes",
	"Workflow.Witnesses.ReachMergeMissing.answer_closes",
	"Workflow.Witnesses.ReachMergeMissing.control_own_head_only")

func TestLean_Witnesses_ReachMergeMissing_route_stalls(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.route_stalls")
}

func TestLean_Witnesses_ReachMergeMissing_route_rejoins(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.route_rejoins")
}

func TestLean_Witnesses_ReachMergeMissing_control_capture_before_enqueue(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.control_capture_before_enqueue")
}

func TestLean_Witnesses_ReachMergeMissing_changed_attestation_keeps_current_work(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.changed_attestation_keeps_current_work")
}

func TestLean_Witnesses_ReachMergeMissing_no_head_gate_notice(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.no_head_gate_notice")
}

func TestLean_Witnesses_ReachMergeMissing_missing_heads_gate_notice(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.missing_heads_gate_notice")
}

func TestLean_Witnesses_ReachMergeMissing_partial_read_gate_notice(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.partial_read_gate_notice")
}

func TestLean_Witnesses_ReachMergeMissing_gate_moved_pass_precedes_notice(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.gate_moved_pass_precedes_notice")
}

func TestLean_Witnesses_ReachMergeMissing_gate_moved_blocked_work_precedes_notice(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.gate_moved_blocked_work_precedes_notice")
}

func TestLean_Witnesses_ReachMergeMissing_gate_rejoins_with_passed_need(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.gate_rejoins_with_passed_need")
}

func TestLean_Witnesses_ReachMergeMissing_gate_rejoins_without_current_run(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.gate_rejoins_without_current_run")
}

func TestLean_Witnesses_ReachMergeMissing_gate_reads_with_current_run(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.gate_reads_with_current_run")
}

func TestLean_Witnesses_ReachMergeMissing_gate_already_queued_read_counts(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.gate_already_queued_read_counts")
}

func TestLean_Witnesses_ReachMergeMissing_gate_unread_blocked_notifies_once(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.gate_unread_blocked_notifies_once")
}

func TestLean_Witnesses_ReachMergeMissing_gate_rejoins_after_unread_gate_head_changes(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.gate_rejoins_after_unread_gate_head_changes")
}

func TestLean_Witnesses_ReachMergeMissing_gate_rejoins_after_unread_gate_input_changes(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.gate_rejoins_after_unread_gate_input_changes")
}

func TestLean_Witnesses_ReachMergeMissing_gate_rejoins_after_standing_work_read(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.gate_rejoins_after_standing_work_read")
}

func TestLean_Witnesses_ReachMergeMissing_gate_work_blocked_names_input_once(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.gate_work_blocked_names_input_once")
}

func TestLean_Witnesses_ReachMergeMissing_gate_rejoins_after_work_gate_head_changes(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.gate_rejoins_after_work_gate_head_changes")
}

func TestLean_Witnesses_ReachMergeMissing_gate_rejoins_after_work_gate_input_changes(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.gate_rejoins_after_work_gate_input_changes")
}

func TestLean_Witnesses_ReachMergeMissing_gate_covered_work_stays_quiet(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.gate_covered_work_stays_quiet")
}

func TestLean_Witnesses_ReachMergeMissing_gate_work_and_attestation_stalls_share_notice_key(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.gate_work_and_attestation_stalls_share_notice_key")
}

func TestLean_Witnesses_ReachMergeMissing_pending_hold_start_contract(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.pending_hold_start_contract")
}

func TestLean_Witnesses_ReachMergeMissing_pending_hold_reached_by_close(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.pending_hold_reached_by_close")
}

func TestLean_Witnesses_ReachMergeMissing_pending_hold_scoped(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.pending_hold_scoped")
}

func TestLean_Witnesses_ReachMergeMissing_pending_hold_old_statement_false(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.pending_hold_old_statement_false")
}

func TestLean_Witnesses_ReachMergeMissing_pending_hold_is_next_move(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.pending_hold_is_next_move")
}

func TestLean_Witnesses_ReachMergeMissing_pending_hold_next_settle_records_wait(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.pending_hold_next_settle_records_wait")
}

func TestLean_Witnesses_ReachMergeMissing_pending_hold_no_verifier_control(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.pending_hold_no_verifier_control")
}

func TestLean_Witnesses_ReachMergeMissing_control_passed_split_breaks(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.control_passed_split_breaks")
}

func TestLean_Witnesses_ReachMergeMissing_acts1_ok(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.acts1_ok")
}

func TestLean_Witnesses_ReachMergeMissing_acts2_ok(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.acts2_ok")
}

func TestLean_Witnesses_ReachMergeMissing_control_full(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.control_full")
}

func TestLean_Witnesses_ReachMergeMissing_guard_takes(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.guard_takes")
}

func TestLean_Witnesses_ReachMergeMissing_answer_closes(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.answer_closes")
}

func TestLean_Witnesses_ReachMergeMissing_control_own_head_only(t *testing.T) {
	progressModWitnessesReachMergeMissing.Check(t, "Workflow.Witnesses.ReachMergeMissing.control_own_head_only")
}
