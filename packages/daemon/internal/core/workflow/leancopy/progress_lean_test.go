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
	"Workflow.ProgressEventsFindings.apart_moves")

func TestLean_Progress_apart_moves(t *testing.T) {
	progressEventsFindings.Check(t, "Workflow.ProgressEventsFindings.apart_moves")
}

var progressCloseWhole = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressCloseWhole",
	"Workflow.Progress.Close.close_progress",
	"Workflow.Progress.Close.closeProgressExcluded_step",
	"Workflow.Progress.Close.close_heldBlocked",
	"Workflow.Progress.Close.mid_generation",
	"Workflow.Progress.Close.midActs_keep",
	"Workflow.Progress.Close.availRel",
	"Workflow.Progress.Close.avail_inv_step",
	"Workflow.Progress.Close.post_keeps",
	"Workflow.Progress.Close.post_heldBlocked",
	"Workflow.Progress.Close.closeRel_post")

func TestLean_Progress_close_progress(t *testing.T) {
	progressCloseWhole.Check(t, "Workflow.Progress.Close.close_progress")
}

func TestLean_Progress_closeProgressExcluded_step(t *testing.T) {
	progressCloseWhole.Check(t, "Workflow.Progress.Close.closeProgressExcluded_step")
}

func TestLean_Progress_close_heldBlocked(t *testing.T) {
	progressCloseWhole.Check(t, "Workflow.Progress.Close.close_heldBlocked")
}

func TestLean_Progress_mid_generation(t *testing.T) {
	progressCloseWhole.Check(t, "Workflow.Progress.Close.mid_generation")
}

func TestLean_Progress_midActs_keep(t *testing.T) {
	progressCloseWhole.Check(t, "Workflow.Progress.Close.midActs_keep")
}

func TestLean_Progress_availRel(t *testing.T) {
	progressCloseWhole.Check(t, "Workflow.Progress.Close.availRel")
}

func TestLean_Progress_avail_inv_step(t *testing.T) {
	progressCloseWhole.Check(t, "Workflow.Progress.Close.avail_inv_step")
}

func TestLean_Progress_post_keeps(t *testing.T) {
	progressCloseWhole.Check(t, "Workflow.Progress.Close.post_keeps")
}

func TestLean_Progress_post_heldBlocked(t *testing.T) {
	progressCloseWhole.Check(t, "Workflow.Progress.Close.post_heldBlocked")
}

func TestLean_Progress_closeRel_post(t *testing.T) {
	progressCloseWhole.Check(t, "Workflow.Progress.Close.closeRel_post")
}

var progressHeldBlocked = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressHeldBlocked",
	"Workflow.Progress.agentAvailable_blocked")

func TestLean_Progress_agentAvailable_blocked(t *testing.T) {
	progressHeldBlocked.Check(t, "Workflow.Progress.agentAvailable_blocked")
}

var progressHeldChain = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressHeldChain",
	"Workflow.Progress.HeldChain.earlier_wf",
	"Workflow.Progress.HeldChain.no_self_block",
	"Workflow.Progress.HeldChain.occupant_not_held",
	"Workflow.Progress.HeldChain.chain_ends",
	"Workflow.Progress.HeldChain.EH.route",
	"Workflow.Progress.HeldChain.EH.t_moves_only_held",
	"Workflow.Progress.HeldChain.EH.blocker_moves")

func TestLean_Progress_HeldChain_earlier_wf(t *testing.T) {
	progressHeldChain.Check(t, "Workflow.Progress.HeldChain.earlier_wf")
}

func TestLean_Progress_HeldChain_no_self_block(t *testing.T) {
	progressHeldChain.Check(t, "Workflow.Progress.HeldChain.no_self_block")
}

func TestLean_Progress_HeldChain_occupant_not_held(t *testing.T) {
	progressHeldChain.Check(t, "Workflow.Progress.HeldChain.occupant_not_held")
}

func TestLean_Progress_HeldChain_chain_ends(t *testing.T) {
	progressHeldChain.Check(t, "Workflow.Progress.HeldChain.chain_ends")
}

func TestLean_Progress_HeldChain_EH_route(t *testing.T) {
	progressHeldChain.Check(t, "Workflow.Progress.HeldChain.EH.route")
}

func TestLean_Progress_HeldChain_EH_t_moves_only_held(t *testing.T) {
	progressHeldChain.Check(t, "Workflow.Progress.HeldChain.EH.t_moves_only_held")
}

func TestLean_Progress_HeldChain_EH_blocker_moves(t *testing.T) {
	progressHeldChain.Check(t, "Workflow.Progress.HeldChain.EH.blocker_moves")
}

var progressCloseActs = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressCloseActs",
	"Workflow.Progress.Close.ActsControl.x1_write",
	"Workflow.Progress.Close.ActsControl.midU_acts",
	"Workflow.Progress.Close.ActsControl.closeU_ok",
	"Workflow.Progress.Close.ActsControl.no_acts_release",
	"Workflow.Progress.Close.ActsControl.between_acts",
	"Workflow.Progress.Close.ActsControl.acts_hold",
	"Workflow.Progress.Close.ActsControl.acts_unoccupied",
	"Workflow.Progress.Close.ActsControl.acts_release",
	"Workflow.Progress.Close.ActsControl.acts_held_move",
	"Workflow.Progress.Close.ActsControl.acts_progress",
	"Workflow.Progress.Close.ActsControl.regression_hold",
	"Workflow.Progress.Close.ActsControl.regression_ok",
	"Workflow.Progress.Close.ActsControl.preFix_refuted",
	"Workflow.Progress.Close.ActsControl.postU_acts",
	"Workflow.Progress.Close.ActsControl.regression_refused")

func TestLean_Progress_x1_write(t *testing.T) {
	progressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.x1_write")
}

func TestLean_Progress_midU_acts(t *testing.T) {
	progressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.midU_acts")
}

func TestLean_Progress_closeU_ok(t *testing.T) {
	progressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.closeU_ok")
}

func TestLean_Progress_no_acts_release(t *testing.T) {
	progressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.no_acts_release")
}

func TestLean_Progress_between_acts(t *testing.T) {
	progressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.between_acts")
}

func TestLean_Progress_acts_hold(t *testing.T) {
	progressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.acts_hold")
}

func TestLean_Progress_acts_unoccupied(t *testing.T) {
	progressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.acts_unoccupied")
}

func TestLean_Progress_acts_release(t *testing.T) {
	progressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.acts_release")
}

func TestLean_Progress_acts_held_move(t *testing.T) {
	progressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.acts_held_move")
}

func TestLean_Progress_acts_progress(t *testing.T) {
	progressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.acts_progress")
}

func TestLean_Progress_regression_hold(t *testing.T) {
	progressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.regression_hold")
}

func TestLean_Progress_regression_ok(t *testing.T) {
	progressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.regression_ok")
}

func TestLean_Progress_preFix_refuted(t *testing.T) {
	progressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.preFix_refuted")
}

func TestLean_Progress_postU_acts(t *testing.T) {
	progressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.postU_acts")
}

func TestLean_Progress_regression_refused(t *testing.T) {
	progressCloseActs.Check(t, "Workflow.Progress.Close.ActsControl.regression_refused")
}

var progressCloseCx = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressCloseCx",
	"Workflow.Progress.Close.Cx.cx_mergeAtClosedPull",
	"Workflow.Progress.Close.Cx.merger_report_refused",
	"Workflow.Progress.Close.Cx.pullCleared_write",
	"Workflow.Progress.Close.Cx.fact_mergeAtClosedPull",
	"Workflow.Progress.Close.Cx.gitHub_clear_refused",
	"Workflow.Progress.Close.Cx.pullMoved_control",
	"Workflow.Progress.Close.Cx.pullMoved_answer_refused",
	"Workflow.Progress.Close.Cx.testerOnMain_control",
	"Workflow.Progress.Close.Cx.passedOnMain_control",
	"Workflow.Progress.Close.Cx.cx_finishedAttesterVerifying",
	"Workflow.Progress.Close.Cx.cx_ownAttestationStale",
	"Workflow.Progress.Close.Cx.selfStale_close",
	"Workflow.Progress.Close.Cx.gate_rerun_control",
	"Workflow.Progress.Close.Cx.gate_stale_control",
	"Workflow.Progress.Close.Cx.read_after_return_control",
	"Workflow.Progress.Close.Cx.approvalBehind_control",
	"Workflow.Progress.Close.Cx.unreadableGate_control",
	"Workflow.Progress.Close.Cx.cx_workNotStandingImpl",
	"Workflow.Progress.Close.Cx.mainUnstood_control",
	"Workflow.Progress.Close.Cx.workUnstood_control",
	"Workflow.Progress.Close.Cx.closeProgress_false")

func TestLean_Progress_cx_mergeAtClosedPull(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.cx_mergeAtClosedPull")
}

func TestLean_Progress_merger_report_refused(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.merger_report_refused")
}

func TestLean_Progress_pullCleared_write(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.pullCleared_write")
}

func TestLean_Progress_fact_mergeAtClosedPull(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.fact_mergeAtClosedPull")
}

func TestLean_Progress_gitHub_clear_refused(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.gitHub_clear_refused")
}

func TestLean_Progress_pullMoved_control(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.pullMoved_control")
}

func TestLean_Progress_pullMoved_answer_refused(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.pullMoved_answer_refused")
}

func TestLean_Progress_testerOnMain_control(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.testerOnMain_control")
}

func TestLean_Progress_passedOnMain_control(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.passedOnMain_control")
}

func TestLean_Progress_cx_finishedAttesterVerifying(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.cx_finishedAttesterVerifying")
}

func TestLean_Progress_cx_ownAttestationStale(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.cx_ownAttestationStale")
}

func TestLean_Progress_selfStale_close(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.selfStale_close")
}

func TestLean_Progress_gate_rerun_control(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.gate_rerun_control")
}

func TestLean_Progress_gate_stale_control(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.gate_stale_control")
}

func TestLean_Progress_read_after_return_control(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.read_after_return_control")
}

func TestLean_Progress_approvalBehind_control(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.approvalBehind_control")
}

func TestLean_Progress_unreadableGate_control(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.unreadableGate_control")
}

func TestLean_Progress_cx_workNotStandingImpl(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.cx_workNotStandingImpl")
}

func TestLean_Progress_mainUnstood_control(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.mainUnstood_control")
}

func TestLean_Progress_workUnstood_control(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.workUnstood_control")
}

func TestLean_Progress_closeProgress_false(t *testing.T) {
	progressCloseCx.Check(t, "Workflow.Progress.Close.Cx.closeProgress_false")
}

var progressCloseCx2 = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressCloseCx2",
	"Workflow.Progress.Close.CxOrdering.passedMerge_control",
	"Workflow.Progress.Close.CxOrdering.cx_headsRecorded",
	"Workflow.Progress.Close.CxOrdering.close_static",
	"Workflow.Progress.Close.CxOrdering.closeProgress_false_heads")

func TestLean_Progress_passedMerge_control(t *testing.T) {
	progressCloseCx2.Check(t, "Workflow.Progress.Close.CxOrdering.passedMerge_control")
}

func TestLean_Progress_cx_headsRecorded(t *testing.T) {
	progressCloseCx2.Check(t, "Workflow.Progress.Close.CxOrdering.cx_headsRecorded")
}

func TestLean_Progress_close_static(t *testing.T) {
	progressCloseCx2.Check(t, "Workflow.Progress.Close.CxOrdering.close_static")
}

func TestLean_Progress_closeProgress_false_heads(t *testing.T) {
	progressCloseCx2.Check(t, "Workflow.Progress.Close.CxOrdering.closeProgress_false_heads")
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
	"Workflow.Progress.Holds.agent_held_cx",
	"Workflow.Progress.Holds.held_free_no_move",
	"Workflow.Progress.Holds.agent_free_control",
	"Workflow.Progress.Holds.stale_children_moves",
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

func TestLean_Progress_agent_held_cx(t *testing.T) {
	progressHolds.Check(t, "Workflow.Progress.Holds.agent_held_cx")
}

func TestLean_Progress_held_free_no_move(t *testing.T) {
	progressHolds.Check(t, "Workflow.Progress.Holds.held_free_no_move")
}

func TestLean_Progress_agent_free_control(t *testing.T) {
	progressHolds.Check(t, "Workflow.Progress.Holds.agent_free_control")
}

func TestLean_Progress_stale_children_moves(t *testing.T) {
	progressHolds.Check(t, "Workflow.Progress.Holds.stale_children_moves")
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
	"Workflow.Faults.ProgressMergedGateWaits.refutes_excluded",
	"Workflow.Faults.ProgressMergedGateWaits.control")

func TestLean_Faults_ProgressMergedGateWaits_refutes(t *testing.T) {
	faultsProgressMergedGateWaits.Check(t, "Workflow.Faults.ProgressMergedGateWaits.refutes")
}

func TestLean_Faults_ProgressMergedGateWaits_refutes_excluded(t *testing.T) {
	faultsProgressMergedGateWaits.Check(t, "Workflow.Faults.ProgressMergedGateWaits.refutes_excluded")
}

func TestLean_Faults_ProgressMergedGateWaits_control(t *testing.T) {
	faultsProgressMergedGateWaits.Check(t, "Workflow.Faults.ProgressMergedGateWaits.control")
}

var faultsProgressLinkedRejection = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ProgressLinkedRejection",
	"Workflow.Faults.ProgressLinkedRejection.round1",
	"Workflow.Faults.ProgressLinkedRejection.round2",
	"Workflow.Faults.ProgressLinkedRejection.each_round_has_a_move",
	"Workflow.Faults.ProgressLinkedRejection.control")

func TestLean_Faults_ProgressLinkedRejection_round1(t *testing.T) {
	faultsProgressLinkedRejection.Check(t, "Workflow.Faults.ProgressLinkedRejection.round1")
}

func TestLean_Faults_ProgressLinkedRejection_round2(t *testing.T) {
	faultsProgressLinkedRejection.Check(t, "Workflow.Faults.ProgressLinkedRejection.round2")
}

func TestLean_Faults_ProgressLinkedRejection_each_round_has_a_move(t *testing.T) {
	faultsProgressLinkedRejection.Check(t, "Workflow.Faults.ProgressLinkedRejection.each_round_has_a_move")
}

func TestLean_Faults_ProgressLinkedRejection_control(t *testing.T) {
	faultsProgressLinkedRejection.Check(t, "Workflow.Faults.ProgressLinkedRejection.control")
}

var progressCloseCx3 = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressCloseCx3",
	"Workflow.Progress.Close.Cx.cx_selfFail",
	"Workflow.Progress.Close.Cx.mainGate_control",
	"Workflow.Progress.Close.Cx.mainFail_control",
	"Workflow.Progress.Close.Cx.noReadHead_control",
	"Workflow.Progress.Close.Cx.readHead_control")

func TestLean_Progress_cx_selfFail(t *testing.T) {
	progressCloseCx3.Check(t, "Workflow.Progress.Close.Cx.cx_selfFail")
}

func TestLean_Progress_mainGate_control(t *testing.T) {
	progressCloseCx3.Check(t, "Workflow.Progress.Close.Cx.mainGate_control")
}

func TestLean_Progress_mainFail_control(t *testing.T) {
	progressCloseCx3.Check(t, "Workflow.Progress.Close.Cx.mainFail_control")
}

func TestLean_Progress_close_noReadHead_control(t *testing.T) {
	progressCloseCx3.Check(t, "Workflow.Progress.Close.Cx.noReadHead_control")
}

func TestLean_Progress_readHead_control(t *testing.T) {
	progressCloseCx3.Check(t, "Workflow.Progress.Close.Cx.readHead_control")
}

var progressCloseRoute = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressCloseRoute",
	"Workflow.Progress.Close.Route.r0_progressing",
	"Workflow.Progress.Close.Route.r1_progressing",
	"Workflow.Progress.Close.Route.fact2_rejoins",
	"Workflow.Progress.Close.Route.route_ends")

func TestLean_Progress_route_r0_progressing(t *testing.T) {
	progressCloseRoute.Check(t, "Workflow.Progress.Close.Route.r0_progressing")
}

func TestLean_Progress_route_r1_progressing(t *testing.T) {
	progressCloseRoute.Check(t, "Workflow.Progress.Close.Route.r1_progressing")
}

func TestLean_Progress_route_fact2_rejoins(t *testing.T) {
	progressCloseRoute.Check(t, "Workflow.Progress.Close.Route.fact2_rejoins")
}

func TestLean_Progress_route_ends(t *testing.T) {
	progressCloseRoute.Check(t, "Workflow.Progress.Close.Route.route_ends")
}

var progressKept = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressKept",
	"Workflow.Progress.kept_empty",
	"Workflow.Progress.factOf_kept",
	"Workflow.Progress.runFacts_kept")

func TestLean_Progress_kept_empty(t *testing.T) {
	progressKept.Check(t, "Workflow.Progress.kept_empty")
}

func TestLean_Progress_factOf_kept(t *testing.T) {
	progressKept.Check(t, "Workflow.Progress.factOf_kept")
}

func TestLean_Progress_runFacts_kept(t *testing.T) {
	progressKept.Check(t, "Workflow.Progress.runFacts_kept")
}

var progressKeptAll = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressKeptAll",
	"Workflow.Progress.actsHeadsOf_step",
	"Workflow.Progress.factOf_keptAll",
	"Workflow.Progress.runFacts_keptAll",
	"Workflow.Progress.runFacts_shapes",
	"Workflow.Progress.excluded_of_stated")

func TestLean_Progress_actsHeadsOf_step(t *testing.T) {
	progressKeptAll.Check(t, "Workflow.Progress.actsHeadsOf_step")
}

func TestLean_Progress_factOf_keptAll(t *testing.T) {
	progressKeptAll.Check(t, "Workflow.Progress.factOf_keptAll")
}

func TestLean_Progress_runFacts_keptAll(t *testing.T) {
	progressKeptAll.Check(t, "Workflow.Progress.runFacts_keptAll")
}

func TestLean_Progress_runFacts_shapes(t *testing.T) {
	progressKeptAll.Check(t, "Workflow.Progress.runFacts_shapes")
}

func TestLean_Progress_excluded_of_stated(t *testing.T) {
	progressKeptAll.Check(t, "Workflow.Progress.excluded_of_stated")
}

var progressPassedNoMerge = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressPassedNoMerge",
	"Workflow.Progress.step_passedNoMerge",
	"Workflow.Progress.write_passedNoMerge",
	"Workflow.Progress.factOf_passedNoMerge",
	"Workflow.Progress.runFacts_passedNoMerge",
	"Workflow.Progress.no_passed_merge")

func TestLean_Progress_step_passedNoMerge(t *testing.T) {
	progressPassedNoMerge.Check(t, "Workflow.Progress.step_passedNoMerge")
}

func TestLean_Progress_write_passedNoMerge(t *testing.T) {
	progressPassedNoMerge.Check(t, "Workflow.Progress.write_passedNoMerge")
}

func TestLean_Progress_factOf_passedNoMerge(t *testing.T) {
	progressPassedNoMerge.Check(t, "Workflow.Progress.factOf_passedNoMerge")
}

func TestLean_Progress_runFacts_passedNoMerge(t *testing.T) {
	progressPassedNoMerge.Check(t, "Workflow.Progress.runFacts_passedNoMerge")
}

func TestLean_Progress_no_passed_merge(t *testing.T) {
	progressPassedNoMerge.Check(t, "Workflow.Progress.no_passed_merge")
}

var faultsProgressReadmitOwes = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ProgressReadmitOwes",
	"Workflow.Faults.ProgressReadmitOwes.refutes",
	"Workflow.Faults.ProgressReadmitOwes.contract_blocks_registered",
	"Workflow.Faults.ProgressReadmitOwes.control",
	"Workflow.Faults.ProgressReadmitOwes.control_progress")

func TestLean_Faults_ProgressReadmitOwes_refutes(t *testing.T) {
	faultsProgressReadmitOwes.Check(t, "Workflow.Faults.ProgressReadmitOwes.refutes")
}

func TestLean_Faults_ProgressReadmitOwes_contract_blocks_registered(t *testing.T) {
	faultsProgressReadmitOwes.Check(t, "Workflow.Faults.ProgressReadmitOwes.contract_blocks_registered")
}

func TestLean_Faults_ProgressReadmitOwes_control(t *testing.T) {
	faultsProgressReadmitOwes.Check(t, "Workflow.Faults.ProgressReadmitOwes.control")
}

func TestLean_Faults_ProgressReadmitOwes_control_progress(t *testing.T) {
	faultsProgressReadmitOwes.Check(t, "Workflow.Faults.ProgressReadmitOwes.control_progress")
}

var faultsProgressTreeClearStall = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ProgressTreeClearStall",
	"Workflow.Faults.ProgressTreeClearStall.refutes",
	"Workflow.Faults.ProgressTreeClearStall.refutes_old_github",
	"Workflow.Faults.ProgressTreeClearStall.gap_blocks",
	"Workflow.Faults.ProgressTreeClearStall.control",
	"Workflow.Faults.ProgressTreeClearStall.control_progress")

func TestLean_Faults_ProgressTreeClearStall_refutes(t *testing.T) {
	faultsProgressTreeClearStall.Check(t, "Workflow.Faults.ProgressTreeClearStall.refutes")
}

func TestLean_Faults_ProgressTreeClearStall_refutes_old_github(t *testing.T) {
	faultsProgressTreeClearStall.Check(t, "Workflow.Faults.ProgressTreeClearStall.refutes_old_github")
}

func TestLean_Faults_ProgressTreeClearStall_gap_blocks(t *testing.T) {
	faultsProgressTreeClearStall.Check(t, "Workflow.Faults.ProgressTreeClearStall.gap_blocks")
}

func TestLean_Faults_ProgressTreeClearStall_control(t *testing.T) {
	faultsProgressTreeClearStall.Check(t, "Workflow.Faults.ProgressTreeClearStall.control")
}

func TestLean_Faults_ProgressTreeClearStall_control_progress(t *testing.T) {
	faultsProgressTreeClearStall.Check(t, "Workflow.Faults.ProgressTreeClearStall.control_progress")
}

var progressPassHead = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressPassHead",
	"Workflow.PassHead.step_passReadHead",
	"Workflow.Progress.write_passReadHead",
	"Workflow.Progress.factOf_passReadHead",
	"Workflow.Progress.runFacts_passReadHead",
	"Workflow.Progress.not_noReadHead")

func TestLean_Progress_step_passReadHead(t *testing.T) {
	progressPassHead.Check(t, "Workflow.PassHead.step_passReadHead")
}

func TestLean_Progress_write_passReadHead(t *testing.T) {
	progressPassHead.Check(t, "Workflow.Progress.write_passReadHead")
}

func TestLean_Progress_factOf_passReadHead(t *testing.T) {
	progressPassHead.Check(t, "Workflow.Progress.factOf_passReadHead")
}

func TestLean_Progress_runFacts_passReadHead(t *testing.T) {
	progressPassHead.Check(t, "Workflow.Progress.runFacts_passReadHead")
}

func TestLean_Progress_not_noReadHead(t *testing.T) {
	progressPassHead.Check(t, "Workflow.Progress.not_noReadHead")
}

var progressReleaseOwnHead = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressRelease",
	"Workflow.Progress.read_releases_ownHead",
	"Workflow.Progress.headOf_putInput",
	"Workflow.Progress.headOf_putInput_unsorted")

func TestLean_Progress_read_releases_ownHead(t *testing.T) {
	progressReleaseOwnHead.Check(t, "Workflow.Progress.read_releases_ownHead")
}

func TestLean_Progress_headOf_putInput(t *testing.T) {
	progressReleaseOwnHead.Check(t, "Workflow.Progress.headOf_putInput")
}

func TestLean_Progress_headOf_putInput_unsorted(t *testing.T) {
	progressReleaseOwnHead.Check(t, "Workflow.Progress.headOf_putInput_unsorted")
}

var progressReviewRoutes = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressWrites",
	"Workflow.Progress.Writes.ReviewRoutes.handoff_route_breaks",
	"Workflow.Progress.Writes.ReviewRoutes.handoff_route_refutes",
	"Workflow.Progress.Writes.ReviewRoutes.odd_round_breaks",
	"Workflow.Progress.Writes.ReviewRoutes.odd_round_refutes",
	"Workflow.Progress.Writes.ReviewRoutes.passed_round_unjudged")

func TestLean_Progress_handoff_route_breaks(t *testing.T) {
	progressReviewRoutes.Check(t, "Workflow.Progress.Writes.ReviewRoutes.handoff_route_breaks")
}

func TestLean_Progress_handoff_route_refutes(t *testing.T) {
	progressReviewRoutes.Check(t, "Workflow.Progress.Writes.ReviewRoutes.handoff_route_refutes")
}

func TestLean_Progress_odd_round_breaks(t *testing.T) {
	progressReviewRoutes.Check(t, "Workflow.Progress.Writes.ReviewRoutes.odd_round_breaks")
}

func TestLean_Progress_odd_round_refutes(t *testing.T) {
	progressReviewRoutes.Check(t, "Workflow.Progress.Writes.ReviewRoutes.odd_round_refutes")
}

func TestLean_Progress_passed_round_unjudged(t *testing.T) {
	progressReviewRoutes.Check(t, "Workflow.Progress.Writes.ReviewRoutes.passed_round_unjudged")
}

var progressHoldsReview = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressHolds",
	"Workflow.Progress.Holds.review_holds_none")

func TestLean_Progress_review_holds_none(t *testing.T) {
	progressHoldsReview.Check(t, "Workflow.Progress.Holds.review_holds_none")
}

var progressReleaseMoves = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressRelease",
	"Workflow.Progress.acceptance_move",
	"Workflow.Progress.prem_of_headRecordedAt",
	"Workflow.Progress.mergedIntoIssueBase_reopens",
	"Workflow.Progress.mergedIntoIssueBase_refused",
	"Workflow.Progress.startReady_join_releases",
	"Workflow.Progress.join_run",
	"Workflow.Progress.owed_entry_room",
	"Workflow.Progress.noPlan_releases",
	"Workflow.Progress.readyMove_unjoined")

func TestLean_Progress_acceptance_move(t *testing.T) {
	progressReleaseMoves.Check(t, "Workflow.Progress.acceptance_move")
}

func TestLean_Progress_prem_of_headRecordedAt(t *testing.T) {
	progressReleaseMoves.Check(t, "Workflow.Progress.prem_of_headRecordedAt")
}

func TestLean_Progress_mergedIntoIssueBase_reopens(t *testing.T) {
	progressReleaseMoves.Check(t, "Workflow.Progress.mergedIntoIssueBase_reopens")
}

func TestLean_Progress_mergedIntoIssueBase_refused(t *testing.T) {
	progressReleaseMoves.Check(t, "Workflow.Progress.mergedIntoIssueBase_refused")
}

func TestLean_Progress_startReady_join_releases(t *testing.T) {
	progressReleaseMoves.Check(t, "Workflow.Progress.startReady_join_releases")
}

func TestLean_Progress_join_run(t *testing.T) {
	progressReleaseMoves.Check(t, "Workflow.Progress.join_run")
}

func TestLean_Progress_owed_entry_room(t *testing.T) {
	progressReleaseMoves.Check(t, "Workflow.Progress.owed_entry_room")
}

func TestLean_Progress_noPlan_releases(t *testing.T) {
	progressReleaseMoves.Check(t, "Workflow.Progress.noPlan_releases")
}

func TestLean_Progress_readyMove_unjoined(t *testing.T) {
	progressReleaseMoves.Check(t, "Workflow.Progress.readyMove_unjoined")
}

var progressSelfCoveredStep8 = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressSelfCoveredStep8",
	"Workflow.SelfCovStep.step_selfFrame",
	"Workflow.SelfCovStep.reviewHandler_frame",
	"Workflow.SelfCovStep.roundSettle_frame")

func TestLean_Progress_step_selfFrame(t *testing.T) {
	progressSelfCoveredStep8.Check(t, "Workflow.SelfCovStep.step_selfFrame")
}

func TestLean_Progress_reviewHandler_frame(t *testing.T) {
	progressSelfCoveredStep8.Check(t, "Workflow.SelfCovStep.reviewHandler_frame")
}

func TestLean_Progress_roundSettle_frame(t *testing.T) {
	progressSelfCoveredStep8.Check(t, "Workflow.SelfCovStep.roundSettle_frame")
}

var progressSelfCoveredStep9 = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressSelfCoveredStep9",
	"Workflow.SelfCovStep.not_ownAttestationStale",
	"Workflow.SelfCovStep.not_failedAtHead",
	"Workflow.SelfCovStep.factOf_excludes",
	"Workflow.SelfCovStep.runFacts_excludes")

func TestLean_Progress_not_ownAttestationStale(t *testing.T) {
	progressSelfCoveredStep9.Check(t, "Workflow.SelfCovStep.not_ownAttestationStale")
}

func TestLean_Progress_not_failedAtHead(t *testing.T) {
	progressSelfCoveredStep9.Check(t, "Workflow.SelfCovStep.not_failedAtHead")
}

func TestLean_Progress_factOf_excludes(t *testing.T) {
	progressSelfCoveredStep9.Check(t, "Workflow.SelfCovStep.factOf_excludes")
}

func TestLean_Progress_runFacts_excludes(t *testing.T) {
	progressSelfCoveredStep9.Check(t, "Workflow.SelfCovStep.runFacts_excludes")
}

var progressSelfCoveredStep10 = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressSelfCoveredStep10",
	"Workflow.Progress.selfCovered_of_ind",
	"Workflow.Progress.runFacts_selfCovered")

func TestLean_Progress_selfCovered_of_ind(t *testing.T) {
	progressSelfCoveredStep10.Check(t, "Workflow.Progress.selfCovered_of_ind")
}

func TestLean_Progress_runFacts_selfCovered(t *testing.T) {
	progressSelfCoveredStep10.Check(t, "Workflow.Progress.runFacts_selfCovered")
}

var progressSelfCoveredStep11 = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressSelfCoveredStep11",
	"Workflow.SelfCovStep.write_selfFrame",
	"Workflow.SelfCovStep.actsN_selfFrame",
	"Workflow.SelfCovStep.factOf_selfFrame",
	"Workflow.SelfCovStep.runFacts_selfFrame")

func TestLean_Progress_write_selfFrame(t *testing.T) {
	progressSelfCoveredStep11.Check(t, "Workflow.SelfCovStep.write_selfFrame")
}

func TestLean_Progress_actsN_selfFrame(t *testing.T) {
	progressSelfCoveredStep11.Check(t, "Workflow.SelfCovStep.actsN_selfFrame")
}

func TestLean_Progress_factOf_selfFrame(t *testing.T) {
	progressSelfCoveredStep11.Check(t, "Workflow.SelfCovStep.factOf_selfFrame")
}

func TestLean_Progress_runFacts_selfFrame(t *testing.T) {
	progressSelfCoveredStep11.Check(t, "Workflow.SelfCovStep.runFacts_selfFrame")
}

var faultsProgressWaitingOnMain = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ProgressWaitingOnMain",
	"Workflow.Faults.ProgressWaitingOnMain.refutes",
	"Workflow.Faults.ProgressWaitingOnMain.control")

func TestLean_Faults_ProgressWaitingOnMain_refutes(t *testing.T) {
	faultsProgressWaitingOnMain.Check(t, "Workflow.Faults.ProgressWaitingOnMain.refutes")
}

func TestLean_Faults_ProgressWaitingOnMain_control(t *testing.T) {
	faultsProgressWaitingOnMain.Check(t, "Workflow.Faults.ProgressWaitingOnMain.control")
}

var faultsProgressVersionOverEnded = leanlink.NewTheorems("../../lean",
	"Cores.Workflow.Faults.ProgressVersionOverEnded",
	"Workflow.Faults.ProgressVersionOverEnded.refutes",
	"Workflow.Faults.ProgressVersionOverEnded.control")

func TestLean_Faults_ProgressVersionOverEnded_refutes(t *testing.T) {
	faultsProgressVersionOverEnded.Check(t, "Workflow.Faults.ProgressVersionOverEnded.refutes")
}

func TestLean_Faults_ProgressVersionOverEnded_control(t *testing.T) {
	faultsProgressVersionOverEnded.Check(t, "Workflow.Faults.ProgressVersionOverEnded.control")
}

var progressJoinedHead = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressJoinedHead",
	"Workflow.Progress.JoinedHead.fj_moves",
	"Workflow.Progress.JoinedHead.joinWaitMove_breaks",
	"Workflow.Progress.JoinedHead.attestWaitMove_breaks",
	"Workflow.Progress.JoinedHead.emptyAttestApprove_breaks",
	"Workflow.Progress.JoinedHead.implementingQuiet_breaks",
	"Workflow.Progress.JoinedHead.readHead_clears",
	"Workflow.Progress.JoinedHead.replan_rerun_kept",
	"Workflow.Progress.JoinedHead.runStartedInputs_breaks",
	"Workflow.Progress.JoinedHead.runStarted_join_kept",
	"Workflow.Progress.JoinedHead.waitAttestJoin_breaks",
	"Workflow.Progress.JoinedHead.vacuousJoin_current")

func TestLean_Progress_JoinedHead_fj_moves(t *testing.T) {
	progressJoinedHead.Check(t, "Workflow.Progress.JoinedHead.fj_moves")
}

func TestLean_Progress_JoinedHead_joinWaitMove_breaks(t *testing.T) {
	progressJoinedHead.Check(t, "Workflow.Progress.JoinedHead.joinWaitMove_breaks")
}

func TestLean_Progress_JoinedHead_attestWaitMove_breaks(t *testing.T) {
	progressJoinedHead.Check(t, "Workflow.Progress.JoinedHead.attestWaitMove_breaks")
}

func TestLean_Progress_JoinedHead_emptyAttestApprove_breaks(t *testing.T) {
	progressJoinedHead.Check(t, "Workflow.Progress.JoinedHead.emptyAttestApprove_breaks")
}

func TestLean_Progress_JoinedHead_implementingQuiet_breaks(t *testing.T) {
	progressJoinedHead.Check(t, "Workflow.Progress.JoinedHead.implementingQuiet_breaks")
}

func TestLean_Progress_JoinedHead_readHead_clears(t *testing.T) {
	progressJoinedHead.Check(t, "Workflow.Progress.JoinedHead.readHead_clears")
}

func TestLean_Progress_JoinedHead_runStartedInputs_breaks(t *testing.T) {
	progressJoinedHead.Check(t, "Workflow.Progress.JoinedHead.runStartedInputs_breaks")
}

func TestLean_Progress_JoinedHead_replan_rerun_kept(t *testing.T) {
	progressJoinedHead.Check(t, "Workflow.Progress.JoinedHead.replan_rerun_kept")
}

func TestLean_Progress_JoinedHead_runStarted_join_kept(t *testing.T) {
	progressJoinedHead.Check(t, "Workflow.Progress.JoinedHead.runStarted_join_kept")
}

func TestLean_Progress_JoinedHead_waitAttestJoin_breaks(t *testing.T) {
	progressJoinedHead.Check(t, "Workflow.Progress.JoinedHead.waitAttestJoin_breaks")
}

func TestLean_Progress_JoinedHead_vacuousJoin_current(t *testing.T) {
	progressJoinedHead.Check(t, "Workflow.Progress.JoinedHead.vacuousJoin_current")
}

var progressJoinedHeadEvents = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressJoinedHeadEvents",
	"Workflow.JHWalk.step_joinedHeadKept")

func TestLean_JHWalk_step_joinedHeadKept(t *testing.T) {
	progressJoinedHeadEvents.Check(t, "Workflow.JHWalk.step_joinedHeadKept")
}

var progressJoinedHeadWrites = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressJoinedHeadWrites",
	"Workflow.JHWalk.write_joinedHeadKept",
	"Workflow.JHWalk.factOf_joinedHeadKept")

func TestLean_JHWalk_write_joinedHeadKept(t *testing.T) {
	progressJoinedHeadWrites.Check(t, "Workflow.JHWalk.write_joinedHeadKept")
}

func TestLean_JHWalk_factOf_joinedHeadKept(t *testing.T) {
	progressJoinedHeadWrites.Check(t, "Workflow.JHWalk.factOf_joinedHeadKept")
}

var progressPullKept = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressPullKept",
	"Workflow.Progress.noMergeAtClosedPull_of_pullKept")

func TestLean_Progress_noMergeAtClosedPull_of_pullKept(t *testing.T) {
	progressPullKept.Check(t, "Workflow.Progress.noMergeAtClosedPull_of_pullKept")
}

var progressPullKeptReport = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressPullKeptReport",
	"Workflow.taken_row_safe",
	"Workflow.PullKeptReport.report_takenQ")

func TestLean_taken_row_safe(t *testing.T) {
	progressPullKeptReport.Check(t, "Workflow.taken_row_safe")
}

func TestLean_PullKeptReport_report_takenQ(t *testing.T) {
	progressPullKeptReport.Check(t, "Workflow.PullKeptReport.report_takenQ")
}

var progressPullKeptStep = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressPullKeptStep",
	"Workflow.PullKeptStep.step_pullKept")

func TestLean_PullKeptStep_step_pullKept(t *testing.T) {
	progressPullKeptStep.Check(t, "Workflow.PullKeptStep.step_pullKept")
}

var progressPullKeptEngine = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressPullKeptEngine",
	"Workflow.PullKeptEngine.reviewHandler_mergerKept",
	"Workflow.PullKeptEngine.roundSettle_mergerKept")

func TestLean_PullKeptEngine_reviewHandler_mergerKept(t *testing.T) {
	progressPullKeptEngine.Check(t, "Workflow.PullKeptEngine.reviewHandler_mergerKept")
}

func TestLean_PullKeptEngine_roundSettle_mergerKept(t *testing.T) {
	progressPullKeptEngine.Check(t, "Workflow.PullKeptEngine.roundSettle_mergerKept")
}

var progressPullKeptWrite = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressPullKeptWrite",
	"Workflow.PullKeptWrite.write_mergerKept")

func TestLean_PullKeptWrite_write_mergerKept(t *testing.T) {
	progressPullKeptWrite.Check(t, "Workflow.PullKeptWrite.write_mergerKept")
}

var progressPullKeptFact = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressPullKeptFact",
	"Workflow.PullKeptFact.factOf_pullKept")

func TestLean_PullKeptFact_factOf_pullKept(t *testing.T) {
	progressPullKeptFact.Check(t, "Workflow.PullKeptFact.factOf_pullKept")
}

var faultsProgressReplanRow = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ProgressReplanRow",
	"Workflow.Faults.ProgressReplanRow.refutes",
	"Workflow.Faults.ProgressReplanRow.control")

func TestLean_Faults_ProgressReplanRow_refutes(t *testing.T) {
	faultsProgressReplanRow.Check(t, "Workflow.Faults.ProgressReplanRow.refutes")
}

func TestLean_Faults_ProgressReplanRow_control(t *testing.T) {
	faultsProgressReplanRow.Check(t, "Workflow.Faults.ProgressReplanRow.control")
}

var faultsProgressReplanBeyond = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ProgressReplanBeyond",
	"Workflow.Faults.ProgressReplanBeyond.refutes",
	"Workflow.Faults.ProgressReplanBeyond.control")

func TestLean_Faults_ProgressReplanBeyond_refutes(t *testing.T) {
	faultsProgressReplanBeyond.Check(t, "Workflow.Faults.ProgressReplanBeyond.refutes")
}

func TestLean_Faults_ProgressReplanBeyond_control(t *testing.T) {
	faultsProgressReplanBeyond.Check(t, "Workflow.Faults.ProgressReplanBeyond.control")
}

var faultsProgressPullCleared = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ProgressPullCleared",
	"Workflow.Faults.ProgressPullCleared.gitHub_refutes",
	"Workflow.Faults.ProgressPullCleared.gitHub_control",
	"Workflow.Faults.ProgressPullCleared.clear_refutes",
	"Workflow.Faults.ProgressPullCleared.restart_refutes",
	"Workflow.Faults.ProgressPullCleared.clear_control")

func TestLean_Faults_ProgressPullCleared_gitHub_refutes(t *testing.T) {
	faultsProgressPullCleared.Check(t, "Workflow.Faults.ProgressPullCleared.gitHub_refutes")
}

func TestLean_Faults_ProgressPullCleared_gitHub_control(t *testing.T) {
	faultsProgressPullCleared.Check(t, "Workflow.Faults.ProgressPullCleared.gitHub_control")
}

func TestLean_Faults_ProgressPullCleared_clear_refutes(t *testing.T) {
	faultsProgressPullCleared.Check(t, "Workflow.Faults.ProgressPullCleared.clear_refutes")
}

func TestLean_Faults_ProgressPullCleared_restart_refutes(t *testing.T) {
	faultsProgressPullCleared.Check(t, "Workflow.Faults.ProgressPullCleared.restart_refutes")
}

func TestLean_Faults_ProgressPullCleared_clear_control(t *testing.T) {
	faultsProgressPullCleared.Check(t, "Workflow.Faults.ProgressPullCleared.clear_control")
}

// HeldReleaseFix (216cc20f on #10082's line, ported): the close's hand-on after every hand-off, and the bridge from
// guarantee 1's close to it (ProgressHeldBridge.lean).

var heldRelease = leanlink.NewTheorems("../../lean", "Cores.Workflow.HeldRelease",
	"Workflow.HeldRelease.agent_available_none_ready",
	"Workflow.HeldRelease.close_releases_held",
	"Workflow.HeldRelease.close_starts_earliest",
	"Workflow.HeldRelease.fixed_starts_a",
	"Workflow.HeldRelease.fixed_releases",
	"Workflow.HeldRelease.waitAgentOf_twin",
	"Workflow.HeldRelease.not_ready_of_twin",
	"Workflow.HeldRelease.notReady_before",
	"Workflow.HeldRelease.contract_after",
	"Workflow.HeldRelease.pass_none_ready")

func TestLean_HeldRelease_agent_available_none_ready(t *testing.T) {
	heldRelease.Check(t, "Workflow.HeldRelease.agent_available_none_ready")
}

func TestLean_HeldRelease_close_releases_held(t *testing.T) {
	heldRelease.Check(t, "Workflow.HeldRelease.close_releases_held")
}

func TestLean_HeldRelease_close_starts_earliest(t *testing.T) {
	heldRelease.Check(t, "Workflow.HeldRelease.close_starts_earliest")
}

func TestLean_HeldRelease_fixed_starts_a(t *testing.T) {
	heldRelease.Check(t, "Workflow.HeldRelease.fixed_starts_a")
}

func TestLean_HeldRelease_fixed_releases(t *testing.T) {
	heldRelease.Check(t, "Workflow.HeldRelease.fixed_releases")
}

func TestLean_HeldRelease_waitAgentOf_twin(t *testing.T) {
	heldRelease.Check(t, "Workflow.HeldRelease.waitAgentOf_twin")
}

func TestLean_HeldRelease_not_ready_of_twin(t *testing.T) {
	heldRelease.Check(t, "Workflow.HeldRelease.not_ready_of_twin")
}

func TestLean_HeldRelease_notReady_before(t *testing.T) {
	heldRelease.Check(t, "Workflow.HeldRelease.notReady_before")
}

func TestLean_HeldRelease_contract_after(t *testing.T) {
	heldRelease.Check(t, "Workflow.HeldRelease.contract_after")
}

func TestLean_HeldRelease_pass_none_ready(t *testing.T) {
	heldRelease.Check(t, "Workflow.HeldRelease.pass_none_ready")
}

var heldReleaseEarly = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.HeldReleaseEarly",
	"Workflow.Faults.HeldReleaseEarly.fires",
	"Workflow.Faults.HeldReleaseEarly.fixed",
	"Workflow.Faults.HeldReleaseEarly.refutes",
	"Workflow.Faults.HeldReleaseEarly.control_point",
	"Workflow.Faults.HeldReleaseEarly.control_join")

func TestLean_Faults_HeldReleaseEarly_fires(t *testing.T) {
	heldReleaseEarly.Check(t, "Workflow.Faults.HeldReleaseEarly.fires")
}

func TestLean_Faults_HeldReleaseEarly_fixed(t *testing.T) {
	heldReleaseEarly.Check(t, "Workflow.Faults.HeldReleaseEarly.fixed")
}

func TestLean_Faults_HeldReleaseEarly_refutes(t *testing.T) {
	heldReleaseEarly.Check(t, "Workflow.Faults.HeldReleaseEarly.refutes")
}

func TestLean_Faults_HeldReleaseEarly_control_point(t *testing.T) {
	heldReleaseEarly.Check(t, "Workflow.Faults.HeldReleaseEarly.control_point")
}

func TestLean_Faults_HeldReleaseEarly_control_join(t *testing.T) {
	heldReleaseEarly.Check(t, "Workflow.Faults.HeldReleaseEarly.control_join")
}

var progressHeldBridge = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProgressHeldBridge",
	"Workflow.Progress.HeldBridge.close_eq_heldRelease",
	"Workflow.Progress.HeldBridge.waitersRunNothing_of_inv",
	"Workflow.Progress.HeldBridge.Twin.inv_two_held_starts",
	"Workflow.Progress.HeldBridge.loadContract_of_inv")

func TestLean_Progress_HeldBridge_close_eq_heldRelease(t *testing.T) {
	progressHeldBridge.Check(t, "Workflow.Progress.HeldBridge.close_eq_heldRelease")
}

func TestLean_Progress_HeldBridge_waitersRunNothing_of_inv(t *testing.T) {
	progressHeldBridge.Check(t, "Workflow.Progress.HeldBridge.waitersRunNothing_of_inv")
}

func TestLean_Progress_HeldBridge_Twin_inv_two_held_starts(t *testing.T) {
	progressHeldBridge.Check(t, "Workflow.Progress.HeldBridge.Twin.inv_two_held_starts")
}

func TestLean_Progress_HeldBridge_loadContract_of_inv(t *testing.T) {
	progressHeldBridge.Check(t, "Workflow.Progress.HeldBridge.loadContract_of_inv")
}

// The retro's starts (INFRA-6532, RunStartCheck): no reader takes a retro run for a task's current run, and the
// retro beside the merge is a fact the registered writes admit and the old ones refuse.

var progressRetro = leanlink.NewTheorems("../../lean", "Cores.Workflow.RetroStart",
	"Workflow.Progress.Retro.place_zero_no_step",
	"Workflow.Progress.Retro.step_place_ge_one",
	"Workflow.Progress.Retro.isStepPlace_ne_zero",
	"Workflow.Progress.Retro.retro_unstood",
	"Workflow.Progress.Retro.retroStart_unread",
	"Workflow.Progress.Retro.retroRestart_unread",
	"Workflow.Progress.Retro.retroStart_out_progressing")

func TestLean_Progress_Retro_place_zero_no_step(t *testing.T) {
	progressRetro.Check(t, "Workflow.Progress.Retro.place_zero_no_step")
}

func TestLean_Progress_Retro_step_place_ge_one(t *testing.T) {
	progressRetro.Check(t, "Workflow.Progress.Retro.step_place_ge_one")
}

func TestLean_Progress_Retro_isStepPlace_ne_zero(t *testing.T) {
	progressRetro.Check(t, "Workflow.Progress.Retro.isStepPlace_ne_zero")
}

func TestLean_Progress_Retro_retro_unstood(t *testing.T) {
	progressRetro.Check(t, "Workflow.Progress.Retro.retro_unstood")
}

func TestLean_Progress_Retro_retroStart_unread(t *testing.T) {
	progressRetro.Check(t, "Workflow.Progress.Retro.retroStart_unread")
}

func TestLean_Progress_Retro_retroRestart_unread(t *testing.T) {
	progressRetro.Check(t, "Workflow.Progress.Retro.retroRestart_unread")
}

func TestLean_Progress_Retro_retroStart_out_progressing(t *testing.T) {
	progressRetro.Check(t, "Workflow.Progress.Retro.retroStart_out_progressing")
}

var faultsRetroBesideMerge = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RetroBesideMerge",
	"Workflow.Faults.RetroBesideMerge.retro_write",
	"Workflow.Faults.RetroBesideMerge.acts_ok",
	"Workflow.Faults.RetroBesideMerge.acts_loads",
	"Workflow.Faults.RetroBesideMerge.unread",
	"Workflow.Faults.RetroBesideMerge.control",
	"Workflow.Faults.RetroBesideMerge.refutes",
	"Workflow.Faults.RetroBesideMerge.old_startRun_refuses")

func TestLean_Faults_RetroBesideMerge_retro_write(t *testing.T) {
	faultsRetroBesideMerge.Check(t, "Workflow.Faults.RetroBesideMerge.retro_write")
}

func TestLean_Faults_RetroBesideMerge_acts_ok(t *testing.T) {
	faultsRetroBesideMerge.Check(t, "Workflow.Faults.RetroBesideMerge.acts_ok")
}

func TestLean_Faults_RetroBesideMerge_acts_loads(t *testing.T) {
	faultsRetroBesideMerge.Check(t, "Workflow.Faults.RetroBesideMerge.acts_loads")
}

func TestLean_Faults_RetroBesideMerge_unread(t *testing.T) {
	faultsRetroBesideMerge.Check(t, "Workflow.Faults.RetroBesideMerge.unread")
}

func TestLean_Faults_RetroBesideMerge_control(t *testing.T) {
	faultsRetroBesideMerge.Check(t, "Workflow.Faults.RetroBesideMerge.control")
}

func TestLean_Faults_RetroBesideMerge_refutes(t *testing.T) {
	faultsRetroBesideMerge.Check(t, "Workflow.Faults.RetroBesideMerge.refutes")
}

func TestLean_Faults_RetroBesideMerge_old_startRun_refuses(t *testing.T) {
	faultsRetroBesideMerge.Check(t, "Workflow.Faults.RetroBesideMerge.old_startRun_refuses")
}

// M3 of a started task (Main, 2026-12-20, on RunStartCheck's 1f): the retro beside the merge left open under a task
// waiting at no act (a named gap, pending t-retro-end) is no next move of that task.
var faultsRetroAtNoAct = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RetroAtNoAct",
	"Workflow.Faults.RetroAtNoAct.before_inv",
	"Workflow.Faults.RetroAtNoAct.old_counts",
	"Workflow.Faults.RetroAtNoAct.retro_no_step",
	"Workflow.Faults.RetroAtNoAct.new_refuses",
	"Workflow.Faults.RetroAtNoAct.control",
	"Workflow.Faults.RetroAtNoAct.moves_by_need")

func TestLean_Faults_RetroAtNoAct_before_inv(t *testing.T) {
	faultsRetroAtNoAct.Check(t, "Workflow.Faults.RetroAtNoAct.before_inv")
}

func TestLean_Faults_RetroAtNoAct_old_counts(t *testing.T) {
	faultsRetroAtNoAct.Check(t, "Workflow.Faults.RetroAtNoAct.old_counts")
}

func TestLean_Faults_RetroAtNoAct_retro_no_step(t *testing.T) {
	faultsRetroAtNoAct.Check(t, "Workflow.Faults.RetroAtNoAct.retro_no_step")
}

func TestLean_Faults_RetroAtNoAct_new_refuses(t *testing.T) {
	faultsRetroAtNoAct.Check(t, "Workflow.Faults.RetroAtNoAct.new_refuses")
}

func TestLean_Faults_RetroAtNoAct_control(t *testing.T) {
	faultsRetroAtNoAct.Check(t, "Workflow.Faults.RetroAtNoAct.control")
}

func TestLean_Faults_RetroAtNoAct_moves_by_need(t *testing.T) {
	faultsRetroAtNoAct.Check(t, "Workflow.Faults.RetroAtNoAct.moves_by_need")
}

// The engine's move of a task back out of its merge leaves no retro of the generation open (Main, 2026-12-20, its
// condition (2) on the premise form): with the retro open the registered writes refuse the move, and with the retro's
// end written first they admit it.
var faultsReturnRetroOpen = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReturnRetroOpen",
	"Workflow.Faults.ReturnRetroOpen.premise_fails",
	"Workflow.Faults.ReturnRetroOpen.no_write",
	"Workflow.Faults.ReturnRetroOpen.refuses",
	"Workflow.Faults.ReturnRetroOpen.ended_write",
	"Workflow.Faults.ReturnRetroOpen.moved_write",
	"Workflow.Faults.ReturnRetroOpen.control")

func TestLean_Faults_ReturnRetroOpen_premise_fails(t *testing.T) {
	faultsReturnRetroOpen.Check(t, "Workflow.Faults.ReturnRetroOpen.premise_fails")
}

func TestLean_Faults_ReturnRetroOpen_no_write(t *testing.T) {
	faultsReturnRetroOpen.Check(t, "Workflow.Faults.ReturnRetroOpen.no_write")
}

func TestLean_Faults_ReturnRetroOpen_refuses(t *testing.T) {
	faultsReturnRetroOpen.Check(t, "Workflow.Faults.ReturnRetroOpen.refuses")
}

func TestLean_Faults_ReturnRetroOpen_ended_write(t *testing.T) {
	faultsReturnRetroOpen.Check(t, "Workflow.Faults.ReturnRetroOpen.ended_write")
}

func TestLean_Faults_ReturnRetroOpen_moved_write(t *testing.T) {
	faultsReturnRetroOpen.Check(t, "Workflow.Faults.ReturnRetroOpen.moved_write")
}

func TestLean_Faults_ReturnRetroOpen_control(t *testing.T) {
	faultsReturnRetroOpen.Check(t, "Workflow.Faults.ReturnRetroOpen.control")
}
