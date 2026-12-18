//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

// The progress guarantee (INFRA-6532, LEGION 2026-12-17 22:45Z): every open task of an issue that wants agents has a
// next move after every fact (Cores/Workflow/Progress.lean, Fact.lean), its parts, its findings and its controls.

var progressFinal = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressFinal",
	"Workflow.Progress.fact_keeps_progress_step",
	"Workflow.Progress.run_keeps_progress_step")

func TestLean_Progress_fact_keeps_progress_step(t *testing.T) {
	progressFinal.Check(t, "Workflow.Progress.fact_keeps_progress_step")
}

func TestLean_Progress_run_keeps_progress_step(t *testing.T) {
	progressFinal.Check(t, "Workflow.Progress.run_keeps_progress_step")
}

var progressFact = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressFact",
	"Workflow.Progress.fact_keeps_progress_excluded_of",
	"Workflow.Progress.run_keeps_progress_excluded_of")

func TestLean_Progress_fact_keeps_progress_excluded_of(t *testing.T) {
	progressFact.Check(t, "Workflow.Progress.fact_keeps_progress_excluded_of")
}

func TestLean_Progress_run_keeps_progress_excluded_of(t *testing.T) {
	progressFact.Check(t, "Workflow.Progress.run_keeps_progress_excluded_of")
}

var progressWhole = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressWhole",
	"Workflow.Progress.fact_keeps_progress_of",
	"Workflow.Progress.run_keeps_progress_of",
	"Workflow.Progress.allEventsKeep_step")

func TestLean_Progress_fact_keeps_progress_of(t *testing.T) {
	progressWhole.Check(t, "Workflow.Progress.fact_keeps_progress_of")
}

func TestLean_Progress_run_keeps_progress_of(t *testing.T) {
	progressWhole.Check(t, "Workflow.Progress.run_keeps_progress_of")
}

func TestLean_Progress_allEventsKeep_step(t *testing.T) {
	progressWhole.Check(t, "Workflow.Progress.allEventsKeep_step")
}

var progressWrites = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressWrites",
	"Workflow.Progress.writeKeeps")

func TestLean_Progress_writeKeeps(t *testing.T) {
	progressWrites.Check(t, "Workflow.Progress.writeKeeps")
}

var progressReport = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressReport",
	"Workflow.ProgressReport.reportKeeps")

func TestLean_Progress_reportKeeps(t *testing.T) {
	progressReport.Check(t, "Workflow.ProgressReport.reportKeeps")
}

var progressEvents = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressEvents",
	"Workflow.ProgressEvents.eventKeeps_delivered")

func TestLean_Progress_eventKeeps_delivered(t *testing.T) {
	progressEvents.Check(t, "Workflow.ProgressEvents.eventKeeps_delivered")
}

var progressSettle = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressSettle",
	"Workflow.ProgressSettle.eventKeeps_settleStart")

func TestLean_Progress_eventKeeps_settleStart(t *testing.T) {
	progressSettle.Check(t, "Workflow.ProgressSettle.eventKeeps_settleStart")
}

var progressEventsWhole = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressEventsWhole",
	"Workflow.ProgressEventsWhole.eventKeeps_agentAvailable",
	"Workflow.ProgressEventsWhole.eventKeeps_workPoint",
	"Workflow.ProgressEventsWhole.eventKeeps_awaitAgent",
	"Workflow.ProgressEventsWhole.eventKeeps_pullRequest",
	"Workflow.ProgressEventsWhole.eventKeeps_settle")

func TestLean_Progress_eventKeeps_agentAvailable(t *testing.T) {
	progressEventsWhole.Check(t, "Workflow.ProgressEventsWhole.eventKeeps_agentAvailable")
}

func TestLean_Progress_eventKeeps_workPoint(t *testing.T) {
	progressEventsWhole.Check(t, "Workflow.ProgressEventsWhole.eventKeeps_workPoint")
}

func TestLean_Progress_eventKeeps_awaitAgent(t *testing.T) {
	progressEventsWhole.Check(t, "Workflow.ProgressEventsWhole.eventKeeps_awaitAgent")
}

func TestLean_Progress_eventKeeps_pullRequest(t *testing.T) {
	progressEventsWhole.Check(t, "Workflow.ProgressEventsWhole.eventKeeps_pullRequest")
}

func TestLean_Progress_eventKeeps_settle(t *testing.T) {
	progressEventsWhole.Check(t, "Workflow.ProgressEventsWhole.eventKeeps_settle")
}

var progressEventsFindings = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressEventsFindings",
	"Workflow.ProgressEventsFindings.stale_fact_iff",
	"Workflow.ProgressEventsFindings.stale_no_progress",
	"Workflow.ProgressEventsFindings.apart_fact_iff",
	"Workflow.ProgressEventsFindings.apart_no_progress")

func TestLean_Progress_stale_fact_iff(t *testing.T) {
	progressEventsFindings.Check(t, "Workflow.ProgressEventsFindings.stale_fact_iff")
}

func TestLean_Progress_stale_no_progress(t *testing.T) {
	progressEventsFindings.Check(t, "Workflow.ProgressEventsFindings.stale_no_progress")
}

func TestLean_Progress_apart_fact_iff(t *testing.T) {
	progressEventsFindings.Check(t, "Workflow.ProgressEventsFindings.apart_fact_iff")
}

func TestLean_Progress_apart_no_progress(t *testing.T) {
	progressEventsFindings.Check(t, "Workflow.ProgressEventsFindings.apart_no_progress")
}

var progressCloseWhole = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressCloseWhole",
	"Workflow.Progress.Close.close_progress",
	"Workflow.Progress.Close.closeProgressExcluded_step")

func TestLean_Progress_close_progress(t *testing.T) {
	progressCloseWhole.Check(t, "Workflow.Progress.Close.close_progress")
}

func TestLean_Progress_closeProgressExcluded_step(t *testing.T) {
	progressCloseWhole.Check(t, "Workflow.Progress.Close.closeProgressExcluded_step")
}

var progressCloseActs = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressCloseActs",
	"Workflow.Progress.Close.ActsControl.midU_acts",
	"Workflow.Progress.Close.ActsControl.no_acts_release",
	"Workflow.Progress.Close.ActsControl.acts_hold",
	"Workflow.Progress.Close.ActsControl.acts_held_move")

func TestLean_Progress_midU_acts(t *testing.T) {
	progressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.midU_acts")
}

func TestLean_Progress_no_acts_release(t *testing.T) {
	progressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.no_acts_release")
}

func TestLean_Progress_acts_hold(t *testing.T) {
	progressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.acts_hold")
}

func TestLean_Progress_acts_held_move(t *testing.T) {
	progressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.acts_held_move")
}

var progressCloseCx = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressCloseCx",
	"Workflow.Progress.Close.Cx.cx_mergeAtClosedPull",
	"Workflow.Progress.Close.Cx.fact_mergeAtClosedPull",
	"Workflow.Progress.Close.Cx.factKeepsProgress_false",
	"Workflow.Progress.Close.Cx.cx_pullMovedAfterPass",
	"Workflow.Progress.Close.Cx.fact_pullMovedAfterPass",
	"Workflow.Progress.Close.Cx.cx_finishedAttesterUncovered",
	"Workflow.Progress.Close.Cx.cx_ownAttestationStale",
	"Workflow.Progress.Close.Cx.cx_ownAttestationStale_gate",
	"Workflow.Progress.Close.Cx.gate_stale_control",
	"Workflow.Progress.Close.Cx.read_after_return_control",
	"Workflow.Progress.Close.Cx.cx_approvalNotAtHead",
	"Workflow.Progress.Close.Cx.fact_approvalNotAtHead",
	"Workflow.Progress.Close.Cx.cx_gateUnreadable",
	"Workflow.Progress.Close.Cx.fact_gateUnreadable",
	"Workflow.Progress.Close.Cx.cx_workNotStanding",
	"Workflow.Progress.Close.Cx.closeProgress_false")

func TestLean_Progress_cx_mergeAtClosedPull(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.cx_mergeAtClosedPull")
}

func TestLean_Progress_fact_mergeAtClosedPull(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.fact_mergeAtClosedPull")
}

func TestLean_Progress_factKeepsProgress_false(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.factKeepsProgress_false")
}

func TestLean_Progress_cx_pullMovedAfterPass(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.cx_pullMovedAfterPass")
}

func TestLean_Progress_fact_pullMovedAfterPass(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.fact_pullMovedAfterPass")
}

func TestLean_Progress_cx_finishedAttesterUncovered(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.cx_finishedAttesterUncovered")
}

func TestLean_Progress_cx_ownAttestationStale(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.cx_ownAttestationStale")
}

func TestLean_Progress_cx_ownAttestationStale_gate(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.cx_ownAttestationStale_gate")
}

func TestLean_Progress_gate_stale_control(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.gate_stale_control")
}

func TestLean_Progress_read_after_return_control(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.read_after_return_control")
}

func TestLean_Progress_cx_approvalNotAtHead(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.cx_approvalNotAtHead")
}

func TestLean_Progress_fact_approvalNotAtHead(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.fact_approvalNotAtHead")
}

func TestLean_Progress_cx_gateUnreadable(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.cx_gateUnreadable")
}

func TestLean_Progress_fact_gateUnreadable(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.fact_gateUnreadable")
}

func TestLean_Progress_cx_workNotStanding(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.cx_workNotStanding")
}

func TestLean_Progress_closeProgress_false(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.closeProgress_false")
}

var progressCloseCx2 = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressCloseCx2",
	"Workflow.Progress.Close.CxOrdering.cx_finishOwed",
	"Workflow.Progress.Close.CxOrdering.fact_finishOwed",
	"Workflow.Progress.Close.CxOrdering.cx_staleJoinUnrejoined",
	"Workflow.Progress.Close.CxOrdering.fact_staleJoinUnrejoined",
	"Workflow.Progress.Close.CxOrdering.cx_attestationReleasable",
	"Workflow.Progress.Close.CxOrdering.fact_attestationReleasable",
	"Workflow.Progress.Close.CxOrdering.cx_missingAttestationHead",
	"Workflow.Progress.Close.CxOrdering.cx_headsRecorded",
	"Workflow.Progress.Close.CxOrdering.settle_again",
	"Workflow.Progress.Close.CxOrdering.closeProgress_false_ordering",
	"Workflow.Progress.Close.CxOrdering.factKeepsProgress_false_ordering")

func TestLean_Progress_cx_finishOwed(t *testing.T) {
	progressCloseCx2.Check(t, "Workflow.Progress.Close.CxOrdering.cx_finishOwed")
}

func TestLean_Progress_fact_finishOwed(t *testing.T) {
	progressCloseCx2.Check(t, "Workflow.Progress.Close.CxOrdering.fact_finishOwed")
}

func TestLean_Progress_cx_staleJoinUnrejoined(t *testing.T) {
	progressCloseCx2.Check(t, "Workflow.Progress.Close.CxOrdering.cx_staleJoinUnrejoined")
}

func TestLean_Progress_fact_staleJoinUnrejoined(t *testing.T) {
	progressCloseCx2.Check(t, "Workflow.Progress.Close.CxOrdering.fact_staleJoinUnrejoined")
}

func TestLean_Progress_cx_attestationReleasable(t *testing.T) {
	progressCloseCx2.Check(t, "Workflow.Progress.Close.CxOrdering.cx_attestationReleasable")
}

func TestLean_Progress_fact_attestationReleasable(t *testing.T) {
	progressCloseCx2.Check(t, "Workflow.Progress.Close.CxOrdering.fact_attestationReleasable")
}

func TestLean_Progress_cx_missingAttestationHead(t *testing.T) {
	progressCloseCx2.Check(t, "Workflow.Progress.Close.CxOrdering.cx_missingAttestationHead")
}

func TestLean_Progress_cx_headsRecorded(t *testing.T) {
	progressCloseCx2.Check(t, "Workflow.Progress.Close.CxOrdering.cx_headsRecorded")
}

func TestLean_Progress_settle_again(t *testing.T) {
	progressCloseCx2.Check(t, "Workflow.Progress.Close.CxOrdering.settle_again")
}

func TestLean_Progress_closeProgress_false_ordering(t *testing.T) {
	progressCloseCx2.Check(t, "Workflow.Progress.Close.CxOrdering.closeProgress_false_ordering")
}

func TestLean_Progress_factKeepsProgress_false_ordering(t *testing.T) {
	progressCloseCx2.Check(t, "Workflow.Progress.Close.CxOrdering.factKeepsProgress_false_ordering")
}

var progressHolds = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressHolds",
	"Workflow.Progress.Holds.lingers_cx",
	"Workflow.Progress.Holds.beneath_cx",
	"Workflow.Progress.Holds.resting_cx",
	"Workflow.Progress.Holds.child_retro_cx",
	"Workflow.Progress.Holds.awaiting_cx",
	"Workflow.Progress.Holds.planning_impl_control",
	"Workflow.Progress.Holds.planning_retro_control",
	"Workflow.Progress.Holds.ledger_unheld",
	"Workflow.Progress.Holds.write_keeps_unheld",
	"Workflow.Progress.Holds.held_cx",
	"Workflow.Progress.Holds.held_control",
	"Workflow.Progress.Holds.agent_held_moves",
	"Workflow.Progress.Holds.agent_free_control",
	"Workflow.Progress.Holds.stale_children_excluded",
	"Workflow.Progress.Holds.stale_free_control")

func TestLean_Progress_lingers_cx(t *testing.T) {
	progressHolds.Check(t, "Workflow.Progress.Holds.lingers_cx")
}

func TestLean_Progress_beneath_cx(t *testing.T) {
	progressHolds.Check(t, "Workflow.Progress.Holds.beneath_cx")
}

func TestLean_Progress_resting_cx(t *testing.T) {
	progressHolds.Check(t, "Workflow.Progress.Holds.resting_cx")
}

func TestLean_Progress_child_retro_cx(t *testing.T) {
	progressHolds.Check(t, "Workflow.Progress.Holds.child_retro_cx")
}

func TestLean_Progress_awaiting_cx(t *testing.T) {
	progressHolds.Check(t, "Workflow.Progress.Holds.awaiting_cx")
}

func TestLean_Progress_planning_impl_control(t *testing.T) {
	progressHolds.Check(t, "Workflow.Progress.Holds.planning_impl_control")
}

func TestLean_Progress_planning_retro_control(t *testing.T) {
	progressHolds.Check(t, "Workflow.Progress.Holds.planning_retro_control")
}

func TestLean_Progress_ledger_unheld(t *testing.T) {
	progressHolds.Check(t, "Workflow.Progress.Holds.ledger_unheld")
}

func TestLean_Progress_write_keeps_unheld(t *testing.T) {
	progressHolds.Check(t, "Workflow.Progress.Holds.write_keeps_unheld")
}

func TestLean_Progress_held_cx(t *testing.T) {
	progressHolds.Check(t, "Workflow.Progress.Holds.held_cx")
}

func TestLean_Progress_held_control(t *testing.T) {
	progressHolds.Check(t, "Workflow.Progress.Holds.held_control")
}

func TestLean_Progress_agent_held_moves(t *testing.T) {
	progressHolds.Check(t, "Workflow.Progress.Holds.agent_held_moves")
}

func TestLean_Progress_agent_free_control(t *testing.T) {
	progressHolds.Check(t, "Workflow.Progress.Holds.agent_free_control")
}

func TestLean_Progress_stale_children_excluded(t *testing.T) {
	progressHolds.Check(t, "Workflow.Progress.Holds.stale_children_excluded")
}

func TestLean_Progress_stale_free_control(t *testing.T) {
	progressHolds.Check(t, "Workflow.Progress.Holds.stale_free_control")
}

var progressRelease = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressRelease",
	"Workflow.Progress.owed_releases",
	"Workflow.Progress.report_releases",
	"Workflow.Progress.read_releases",
	"Workflow.Progress.join_releases",
	"Workflow.Progress.waitsOn_releases",
	"Workflow.Progress.needsWait_releases",
	"Workflow.Progress.acceptance_releases",
	"Workflow.Progress.pullRequestElsewhere_releases",
	"Workflow.Progress.pullRequestClosed_releases",
	"Workflow.Progress.reviewRound_releases",
	"Workflow.Progress.closeHeld_releases",
	"Workflow.Progress.mergedIntoIssueBase_releases",
	"Workflow.Progress.mergeQueued_releases",
	"Workflow.Progress.startReady_releases",
	"Workflow.Progress.engineMove_releases")

func TestLean_Progress_owed_releases(t *testing.T) {
	progressRelease.Check(t, "Workflow.Progress.owed_releases")
}

func TestLean_Progress_report_releases(t *testing.T) {
	progressRelease.Check(t, "Workflow.Progress.report_releases")
}

func TestLean_Progress_read_releases(t *testing.T) {
	progressRelease.Check(t, "Workflow.Progress.read_releases")
}

func TestLean_Progress_join_releases(t *testing.T) {
	progressRelease.Check(t, "Workflow.Progress.join_releases")
}

func TestLean_Progress_waitsOn_releases(t *testing.T) {
	progressRelease.Check(t, "Workflow.Progress.waitsOn_releases")
}

func TestLean_Progress_needsWait_releases(t *testing.T) {
	progressRelease.Check(t, "Workflow.Progress.needsWait_releases")
}

func TestLean_Progress_acceptance_releases(t *testing.T) {
	progressRelease.Check(t, "Workflow.Progress.acceptance_releases")
}

func TestLean_Progress_pullRequestElsewhere_releases(t *testing.T) {
	progressRelease.Check(t, "Workflow.Progress.pullRequestElsewhere_releases")
}

func TestLean_Progress_pullRequestClosed_releases(t *testing.T) {
	progressRelease.Check(t, "Workflow.Progress.pullRequestClosed_releases")
}

func TestLean_Progress_reviewRound_releases(t *testing.T) {
	progressRelease.Check(t, "Workflow.Progress.reviewRound_releases")
}

func TestLean_Progress_closeHeld_releases(t *testing.T) {
	progressRelease.Check(t, "Workflow.Progress.closeHeld_releases")
}

func TestLean_Progress_mergedIntoIssueBase_releases(t *testing.T) {
	progressRelease.Check(t, "Workflow.Progress.mergedIntoIssueBase_releases")
}

func TestLean_Progress_mergeQueued_releases(t *testing.T) {
	progressRelease.Check(t, "Workflow.Progress.mergeQueued_releases")
}

func TestLean_Progress_startReady_releases(t *testing.T) {
	progressRelease.Check(t, "Workflow.Progress.startReady_releases")
}

func TestLean_Progress_engineMove_releases(t *testing.T) {
	progressRelease.Check(t, "Workflow.Progress.engineMove_releases")
}

var progressRelease2 = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressRelease2",
	"Workflow.Progress.held_releases",
	"Workflow.Progress.held_moves",
	"Workflow.Progress.HeldOccupantCx.cx_unreleased",
	"Workflow.Progress.HeldOccupantCx.control_released")

func TestLean_Progress_held_releases(t *testing.T) {
	progressRelease2.Check(t, "Workflow.Progress.held_releases")
}

func TestLean_Progress_held_moves(t *testing.T) {
	progressRelease2.Check(t, "Workflow.Progress.held_moves")
}

func TestLean_Progress_held_cx_unreleased(t *testing.T) {
	progressRelease2.Check(t, "Workflow.Progress.HeldOccupantCx.cx_unreleased")
}

func TestLean_Progress_held_control_released(t *testing.T) {
	progressRelease2.Check(t, "Workflow.Progress.HeldOccupantCx.control_released")
}

var faultsProgressLackingWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ProgressLackingWaits",
	"Workflow.Faults.ProgressLackingWaits.refutes_excluded",
	"Workflow.Faults.ProgressLackingWaits.control")

func TestLean_Faults_ProgressLackingWaits_refutes_excluded(t *testing.T) {
	faultsProgressLackingWaits.Check(t, "Workflow.Faults.ProgressLackingWaits.refutes_excluded")
}

func TestLean_Faults_ProgressLackingWaits_control(t *testing.T) {
	faultsProgressLackingWaits.Check(t, "Workflow.Faults.ProgressLackingWaits.control")
}

var faultsProgressUnreadWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ProgressUnreadWaits",
	"Workflow.Faults.ProgressUnreadWaits.refutes_excluded",
	"Workflow.Faults.ProgressUnreadWaits.control")

func TestLean_Faults_ProgressUnreadWaits_refutes_excluded(t *testing.T) {
	faultsProgressUnreadWaits.Check(t, "Workflow.Faults.ProgressUnreadWaits.refutes_excluded")
}

func TestLean_Faults_ProgressUnreadWaits_control(t *testing.T) {
	faultsProgressUnreadWaits.Check(t, "Workflow.Faults.ProgressUnreadWaits.control")
}

var faultsProgressGateUnreadWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ProgressGateUnreadWaits",
	"Workflow.Faults.ProgressGateUnreadWaits.refutes_excluded",
	"Workflow.Faults.ProgressGateUnreadWaits.control")

func TestLean_Faults_ProgressGateUnreadWaits_refutes_excluded(t *testing.T) {
	faultsProgressGateUnreadWaits.Check(t, "Workflow.Faults.ProgressGateUnreadWaits.refutes_excluded")
}

func TestLean_Faults_ProgressGateUnreadWaits_control(t *testing.T) {
	faultsProgressGateUnreadWaits.Check(t, "Workflow.Faults.ProgressGateUnreadWaits.control")
}

var faultsProgressAttesterUnreadWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ProgressAttesterUnreadWaits",
	"Workflow.Faults.ProgressAttesterUnreadWaits.refutes_excluded",
	"Workflow.Faults.ProgressAttesterUnreadWaits.control")

func TestLean_Faults_ProgressAttesterUnreadWaits_refutes_excluded(t *testing.T) {
	faultsProgressAttesterUnreadWaits.Check(t, "Workflow.Faults.ProgressAttesterUnreadWaits.refutes_excluded")
}

func TestLean_Faults_ProgressAttesterUnreadWaits_control(t *testing.T) {
	faultsProgressAttesterUnreadWaits.Check(t, "Workflow.Faults.ProgressAttesterUnreadWaits.control")
}

var faultsProgressMergedGateWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ProgressMergedGateWaits",
	"Workflow.Faults.ProgressMergedGateWaits.refutes",
	"Workflow.Faults.ProgressMergedGateWaits.planted_releasable",
	"Workflow.Faults.ProgressMergedGateWaits.planted_not_excluded",
	"Workflow.Faults.ProgressMergedGateWaits.control")

func TestLean_Faults_ProgressMergedGateWaits_refutes(t *testing.T) {
	faultsProgressMergedGateWaits.Check(t, "Workflow.Faults.ProgressMergedGateWaits.refutes")
}

func TestLean_Faults_ProgressMergedGateWaits_planted_releasable(t *testing.T) {
	faultsProgressMergedGateWaits.Check(t, "Workflow.Faults.ProgressMergedGateWaits.planted_releasable")
}

func TestLean_Faults_ProgressMergedGateWaits_planted_not_excluded(t *testing.T) {
	faultsProgressMergedGateWaits.Check(t, "Workflow.Faults.ProgressMergedGateWaits.planted_not_excluded")
}

func TestLean_Faults_ProgressMergedGateWaits_control(t *testing.T) {
	faultsProgressMergedGateWaits.Check(t, "Workflow.Faults.ProgressMergedGateWaits.control")
}

var faultsProgressLinkedRejection = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ProgressLinkedRejection",
	"Workflow.Faults.ProgressLinkedRejection.refutes",
	"Workflow.Faults.ProgressLinkedRejection.run_refutes",
	"Workflow.Faults.ProgressLinkedRejection.planted2_failedAtHead",
	"Workflow.Faults.ProgressLinkedRejection.planted2_not_excluded",
	"Workflow.Faults.ProgressLinkedRejection.control")

func TestLean_Faults_ProgressLinkedRejection_refutes(t *testing.T) {
	faultsProgressLinkedRejection.Check(t, "Workflow.Faults.ProgressLinkedRejection.refutes")
}

func TestLean_Faults_ProgressLinkedRejection_run_refutes(t *testing.T) {
	faultsProgressLinkedRejection.Check(t, "Workflow.Faults.ProgressLinkedRejection.run_refutes")
}

func TestLean_Faults_ProgressLinkedRejection_planted2_failedAtHead(t *testing.T) {
	faultsProgressLinkedRejection.Check(t, "Workflow.Faults.ProgressLinkedRejection.planted2_failedAtHead")
}

func TestLean_Faults_ProgressLinkedRejection_planted2_not_excluded(t *testing.T) {
	faultsProgressLinkedRejection.Check(t, "Workflow.Faults.ProgressLinkedRejection.planted2_not_excluded")
}

func TestLean_Faults_ProgressLinkedRejection_control(t *testing.T) {
	faultsProgressLinkedRejection.Check(t, "Workflow.Faults.ProgressLinkedRejection.control")
}

var progressCloseCx3 = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressCloseCx3",
	"Workflow.Progress.Close.Cx.cx_failedAtHead_open",
	"Workflow.Progress.Close.Cx.cx_failedAtHead_finished",
	"Workflow.Progress.Close.Cx.failOpen_cycle",
	"Workflow.Progress.Close.Cx.failState_pass_control")

func TestLean_Progress_cx_failedAtHead_open(t *testing.T) {
	progressCloseCx3.Check(t, "Workflow.Progress.Close.Cx.cx_failedAtHead_open")
}

func TestLean_Progress_cx_failedAtHead_finished(t *testing.T) {
	progressCloseCx3.Check(t, "Workflow.Progress.Close.Cx.cx_failedAtHead_finished")
}

func TestLean_Progress_failOpen_cycle(t *testing.T) {
	progressCloseCx3.Check(t, "Workflow.Progress.Close.Cx.failOpen_cycle")
}

func TestLean_Progress_failState_pass_control(t *testing.T) {
	progressCloseCx3.Check(t, "Workflow.Progress.Close.Cx.failState_pass_control")
}

var progressCloseRoute = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressCloseRoute",
	"Workflow.Progress.Close.Route.r0_progressing",
	"Workflow.Progress.Close.Route.r1_progressing",
	"Workflow.Progress.Close.Route.r2_stuck",
	"Workflow.Progress.Close.Route.route_refutes",
	"Workflow.Progress.Close.Route.route_run_refutes",
	"Workflow.Progress.Close.Route.route_not_excluded",
	"Workflow.Progress.Close.Route.r4_stuck",
	"Workflow.Progress.Close.Route.route_finished_refutes",
	"Workflow.Progress.Close.Route.route_finished_not_excluded")

func TestLean_Progress_route_r0_progressing(t *testing.T) {
	progressCloseRoute.Check(t, "Workflow.Progress.Close.Route.r0_progressing")
}

func TestLean_Progress_route_r1_progressing(t *testing.T) {
	progressCloseRoute.Check(t, "Workflow.Progress.Close.Route.r1_progressing")
}

func TestLean_Progress_route_r2_stuck(t *testing.T) {
	progressCloseRoute.Check(t, "Workflow.Progress.Close.Route.r2_stuck")
}

func TestLean_Progress_route_refutes(t *testing.T) {
	progressCloseRoute.Check(t, "Workflow.Progress.Close.Route.route_refutes")
}

func TestLean_Progress_route_run_refutes(t *testing.T) {
	progressCloseRoute.Check(t, "Workflow.Progress.Close.Route.route_run_refutes")
}

func TestLean_Progress_route_not_excluded(t *testing.T) {
	progressCloseRoute.Check(t, "Workflow.Progress.Close.Route.route_not_excluded")
}

func TestLean_Progress_route_r4_stuck(t *testing.T) {
	progressCloseRoute.Check(t, "Workflow.Progress.Close.Route.r4_stuck")
}

func TestLean_Progress_route_finished_refutes(t *testing.T) {
	progressCloseRoute.Check(t, "Workflow.Progress.Close.Route.route_finished_refutes")
}

func TestLean_Progress_route_finished_not_excluded(t *testing.T) {
	progressCloseRoute.Check(t, "Workflow.Progress.Close.Route.route_finished_not_excluded")
}
