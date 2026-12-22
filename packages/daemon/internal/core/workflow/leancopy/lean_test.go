//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var codec = &leanlink.Theorems{Project: "../../lean", Module: "Cores.Workflow.Codec", Names: []string{
	"Workflow.state_get_put", "Workflow.pullRequest_get_put", "Workflow.task_get_put",
	"Workflow.lineStep_get_put", "Workflow.run_get_put", "Workflow.row_get_put", "Workflow.applied_get_put",
	"Workflow.owed_get_put", "Workflow.event_get_put", "Workflow.report_get_put", "Workflow.effect_get_put",
	"Workflow.owe_get_put", "Workflow.handoff_get_put", "Workflow.notice_get_put", "Workflow.refusal_get_put",
	"Workflow.workPoint_get_put", "Workflow.mergerReceipt_get_put", "Workflow.attestation_get_put",
	"Workflow.told_get_put", "Workflow.mergeForward_get_put", "Workflow.landedMergeForward_get_put",
	"Workflow.push_get_put", "Workflow.reviewDecision_get_put", "Workflow.deferredStuck_get_put",
	"Workflow.stuckTold_get_put", "Workflow.childrenWait_get_put", "Workflow.openChild_get_put",
	"Workflow.restingRoot_get_put", "Workflow.input_get_put", "Workflow.reviewRead_get_put",
	"Workflow.attestationRead_get_put", "Workflow.pullRequestEvent_get_put", "Workflow.stepRecord_get_put",
	"Workflow.pullRequestKey_get_put", "Workflow.tell_get_put", "Workflow.lateReview_get_put",
	"Workflow.readInputs_get_put", "Workflow.join_get_put", "Workflow.message_get_put",
	"Workflow.failedInput_get_put",
}}

func TestLean_state_get_put(t *testing.T)       { codec.Check(t, "Workflow.state_get_put") }
func TestLean_pullRequest_get_put(t *testing.T) { codec.Check(t, "Workflow.pullRequest_get_put") }
func TestLean_task_get_put(t *testing.T)        { codec.Check(t, "Workflow.task_get_put") }
func TestLean_lineStep_get_put(t *testing.T)    { codec.Check(t, "Workflow.lineStep_get_put") }
func TestLean_run_get_put(t *testing.T)         { codec.Check(t, "Workflow.run_get_put") }
func TestLean_row_get_put(t *testing.T)         { codec.Check(t, "Workflow.row_get_put") }
func TestLean_applied_get_put(t *testing.T)     { codec.Check(t, "Workflow.applied_get_put") }
func TestLean_owed_get_put(t *testing.T)        { codec.Check(t, "Workflow.owed_get_put") }
func TestLean_event_get_put(t *testing.T)       { codec.Check(t, "Workflow.event_get_put") }
func TestLean_report_get_put(t *testing.T)      { codec.Check(t, "Workflow.report_get_put") }
func TestLean_effect_get_put(t *testing.T)      { codec.Check(t, "Workflow.effect_get_put") }
func TestLean_owe_get_put(t *testing.T)         { codec.Check(t, "Workflow.owe_get_put") }
func TestLean_handoff_get_put(t *testing.T)     { codec.Check(t, "Workflow.handoff_get_put") }
func TestLean_notice_get_put(t *testing.T)      { codec.Check(t, "Workflow.notice_get_put") }
func TestLean_refusal_get_put(t *testing.T)     { codec.Check(t, "Workflow.refusal_get_put") }
func TestLean_workPoint_get_put(t *testing.T)   { codec.Check(t, "Workflow.workPoint_get_put") }
func TestLean_mergerReceipt_get_put(t *testing.T) {
	codec.Check(t, "Workflow.mergerReceipt_get_put")
}
func TestLean_attestation_get_put(t *testing.T) { codec.Check(t, "Workflow.attestation_get_put") }
func TestLean_told_get_put(t *testing.T)        { codec.Check(t, "Workflow.told_get_put") }
func TestLean_mergeForward_get_put(t *testing.T) {
	codec.Check(t, "Workflow.mergeForward_get_put")
}
func TestLean_landedMergeForward_get_put(t *testing.T) {
	codec.Check(t, "Workflow.landedMergeForward_get_put")
}
func TestLean_push_get_put(t *testing.T) { codec.Check(t, "Workflow.push_get_put") }
func TestLean_reviewDecision_get_put(t *testing.T) {
	codec.Check(t, "Workflow.reviewDecision_get_put")
}
func TestLean_deferredStuck_get_put(t *testing.T) {
	codec.Check(t, "Workflow.deferredStuck_get_put")
}
func TestLean_stuckTold_get_put(t *testing.T) { codec.Check(t, "Workflow.stuckTold_get_put") }
func TestLean_childrenWait_get_put(t *testing.T) {
	codec.Check(t, "Workflow.childrenWait_get_put")
}
func TestLean_openChild_get_put(t *testing.T)   { codec.Check(t, "Workflow.openChild_get_put") }
func TestLean_restingRoot_get_put(t *testing.T) { codec.Check(t, "Workflow.restingRoot_get_put") }
func TestLean_input_get_put(t *testing.T)       { codec.Check(t, "Workflow.input_get_put") }
func TestLean_reviewRead_get_put(t *testing.T)  { codec.Check(t, "Workflow.reviewRead_get_put") }
func TestLean_attestationRead_get_put(t *testing.T) {
	codec.Check(t, "Workflow.attestationRead_get_put")
}
func TestLean_pullRequestEvent_get_put(t *testing.T) {
	codec.Check(t, "Workflow.pullRequestEvent_get_put")
}
func TestLean_stepRecord_get_put(t *testing.T) { codec.Check(t, "Workflow.stepRecord_get_put") }
func TestLean_pullRequestKey_get_put(t *testing.T) {
	codec.Check(t, "Workflow.pullRequestKey_get_put")
}
func TestLean_tell_get_put(t *testing.T)        { codec.Check(t, "Workflow.tell_get_put") }
func TestLean_lateReview_get_put(t *testing.T)  { codec.Check(t, "Workflow.lateReview_get_put") }
func TestLean_readInputs_get_put(t *testing.T)  { codec.Check(t, "Workflow.readInputs_get_put") }
func TestLean_join_get_put(t *testing.T)        { codec.Check(t, "Workflow.join_get_put") }
func TestLean_message_get_put(t *testing.T)     { codec.Check(t, "Workflow.message_get_put") }
func TestLean_failedInput_get_put(t *testing.T) { codec.Check(t, "Workflow.failedInput_get_put") }

var proofs = leanlink.NewTheorems("../../lean", "Cores.Workflow.Proofs",
	"Workflow.valid_report_advances_coverage_0", "Workflow.valid_report_advances_coverage_3",
	"Workflow.repeated_receipt_refused",
	"Workflow.valid_report_advances_coverage_4", "Workflow.valid_report_advances_coverage_5a",
	"Workflow.valid_report_advances_coverage_5b", "Workflow.valid_report_advances_coverage_6",
	"Workflow.valid_report_advances_coverage_6b", "Workflow.valid_report_advances_coverage_7",
	"Workflow.valid_report_advances_coverage_7_holds", "Workflow.valid_report_advances_coverage_8",
	"Workflow.n3_failed_report_runs_its_step_again",
	"Workflow.valid_report_advances_coverage_9", "Workflow.valid_report_advances_coverage_9b",
	"Workflow.valid_report_advances_coverage_10", "Workflow.attesting_pass_waits",
	"Workflow.valid_report_advances_coverage_11", "Workflow.valid_report_advances_coverage_12",
	"Workflow.valid_report_advances_coverage_13", "Workflow.valid_report_advances_coverage_14",
	"Workflow.valid_report_advances_coverage_15", "Workflow.valid_report_advances_coverage_16",
	"Workflow.valid_report_advances_coverage_17", "Workflow.valid_report_advances_coverage_19",
	"Workflow.valid_report_advances_coverage_21", "Workflow.valid_report_advances_coverage_22",
	"Workflow.valid_report_advances_coverage_24", "Workflow.valid_report_advances_coverage_25",
	"Workflow.valid_report_advances_coverage_26", "Workflow.valid_report_advances_coverage_27",
	"Workflow.enters_from", "Workflow.busy_review_entry", "Workflow.merge_entry_clears_retro_hold",
	"Workflow.enters", "Workflow.start_point", "Workflow.agent_available",
	"Workflow.start_point_coverage", "Workflow.stale_reads_the_first_task", "Workflow.inputReturn_step",
	"Workflow.inputReturns_trace",
	"Workflow.Leaves_owed", "Workflow.moveOn_leaves_place", "Workflow.returnWork_leaves_place",
	"Workflow.returnInput_leaves_place", "Workflow.clause4a", "Workflow.clause3a", "Workflow.ReportRule.valid_placed",
	"Workflow.clause3a_atRead", "Workflow.clause3a_serial_read", "Workflow.Clause3aJoin.witness", "Workflow.Clause3aJoin.control",
	"Workflow.EntryReadyCarry.witness", "Workflow.EntryReadyCarry.control",
	"Workflow.EntryReadyCarry.children_keeps_carry",
)

// The lost-role fixes of LEGION's decision of 2026-12-19 04:37:14Z (#10082 design row 3): a task that leaves a place
// moots each start still owed to it there, and a report read against a superseded run is refused.
var supersedingRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.SupersedingRules",
	"Workflow.supersedingEntry_eq_iff", "Workflow.supersedingEntry_gt_iff", "Workflow.runsStep_iff")

var proofsBase = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProofsBase", "Workflow.report_superseded",
	"Workflow.report_stalePlace")

// Rule 9a: another place's report, which phase alone reads as current, is refused unspent.
var otherPlaceReport = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.OtherPlaceReport",
	"Workflow.Faults.OtherPlaceReport.other_place_report_cleared", "Workflow.Faults.OtherPlaceReport.refutes_other_place",
	"Workflow.Faults.OtherPlaceReport.other_place_control", "Workflow.Faults.OtherPlaceReport.custom_place_report_cleared",
	"Workflow.Faults.OtherPlaceReport.refutes_custom_place", "Workflow.Faults.OtherPlaceReport.custom_place_control",
	"Workflow.Faults.OtherPlaceReport.waiting_report_cleared", "Workflow.Faults.OtherPlaceReport.refutes_waiting",
	"Workflow.Faults.OtherPlaceReport.same_phase_report_cleared", "Workflow.Faults.OtherPlaceReport.refutes_same_phase",
	"Workflow.Faults.OtherPlaceReport.same_phase_control", "Workflow.Faults.OtherPlaceReport.no_run_role_cleared",
	"Workflow.Faults.OtherPlaceReport.refutes_no_run_role", "Workflow.Faults.OtherPlaceReport.no_run_role_control")

var oweLeavesPlace = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.OweLeavesPlace",
	"Workflow.Faults.OweLeavesPlace.fires_a", "Workflow.Faults.OweLeavesPlace.refutes_a",
	"Workflow.Faults.OweLeavesPlace.control_owe_stays", "Workflow.Faults.OweLeavesPlace.control_current_a",
	"Workflow.Faults.OweLeavesPlace.fires_b", "Workflow.Faults.OweLeavesPlace.refutes_b",
	"Workflow.Faults.OweLeavesPlace.control_current_b")

var joinRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.JoinRules", "Workflow.JoinRules.returnGroup_onMain",
	"Workflow.JoinRules.JoinedLateReview.tellsAndSpends", "Workflow.JoinRules.JoinedLateReview.refutesLateMemberRefused",
	"Workflow.JoinRules.JoinedLateReview.serialControl", "Workflow.JoinRules.TakenMemberWait.taken_refutes",
	"Workflow.JoinRules.TakenMemberWait.untaken_control", "Workflow.JoinRules.TakenMemberWait.serial_control")

var lateMemberRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProofsBase", "Workflow.reportMember_place", "Workflow.lateMember_review")

func TestLean_JoinRules_returnGroup_onMain(t *testing.T) {
	joinRules.Check(t, "Workflow.JoinRules.returnGroup_onMain")
}

func TestLean_JoinedLateReview_tellsAndSpends(t *testing.T) {
	joinRules.Check(t, "Workflow.JoinRules.JoinedLateReview.tellsAndSpends")
}

func TestLean_JoinedLateReview_refutesLateMemberRefused(t *testing.T) {
	joinRules.Check(t, "Workflow.JoinRules.JoinedLateReview.refutesLateMemberRefused")
}

func TestLean_JoinedLateReview_serialControl(t *testing.T) {
	joinRules.Check(t, "Workflow.JoinRules.JoinedLateReview.serialControl")
}

func TestLean_TakenMemberWait_taken_refutes(t *testing.T) {
	joinRules.Check(t, "Workflow.JoinRules.TakenMemberWait.taken_refutes")
}

func TestLean_TakenMemberWait_untaken_control(t *testing.T) {
	joinRules.Check(t, "Workflow.JoinRules.TakenMemberWait.untaken_control")
}

func TestLean_TakenMemberWait_serial_control(t *testing.T) {
	joinRules.Check(t, "Workflow.JoinRules.TakenMemberWait.serial_control")
}

func TestLean_reportMember_place(t *testing.T) {
	lateMemberRules.Check(t, "Workflow.reportMember_place")
}

func TestLean_lateMember_review(t *testing.T) {
	lateMemberRules.Check(t, "Workflow.lateMember_review")
}

func TestLean_Leaves_owed(t *testing.T) { proofs.Check(t, "Workflow.Leaves_owed") }
func TestLean_moveOn_leaves_place(t *testing.T) {
	proofs.Check(t, "Workflow.moveOn_leaves_place")
}
func TestLean_returnWork_leaves_place(t *testing.T) {
	proofs.Check(t, "Workflow.returnWork_leaves_place")
}
func TestLean_returnInput_leaves_place(t *testing.T) {
	proofs.Check(t, "Workflow.returnInput_leaves_place")
}
func TestLean_clause4a(t *testing.T)        { proofs.Check(t, "Workflow.clause4a") }
func TestLean_clause3a(t *testing.T)        { proofs.Check(t, "Workflow.clause3a") }
func TestLean_clause3a_atRead(t *testing.T) { proofs.Check(t, "Workflow.clause3a_atRead") }
func TestLean_clause3a_serial_read(t *testing.T) {
	proofs.Check(t, "Workflow.clause3a_serial_read")
}
func TestLean_Clause3aJoin_witness(t *testing.T) { proofs.Check(t, "Workflow.Clause3aJoin.witness") }
func TestLean_Clause3aJoin_control(t *testing.T) { proofs.Check(t, "Workflow.Clause3aJoin.control") }
func TestLean_EntryReadyCarry_witness(t *testing.T) {
	proofs.Check(t, "Workflow.EntryReadyCarry.witness")
}
func TestLean_EntryReadyCarry_control(t *testing.T) {
	proofs.Check(t, "Workflow.EntryReadyCarry.control")
}
func TestLean_EntryReadyCarry_children_keeps_carry(t *testing.T) {
	proofs.Check(t, "Workflow.EntryReadyCarry.children_keeps_carry")
}
func TestLean_ReportRule_valid_placed(t *testing.T) {
	proofs.Check(t, "Workflow.ReportRule.valid_placed")
}
func TestLean_report_superseded(t *testing.T) { proofsBase.Check(t, "Workflow.report_superseded") }
func TestLean_report_stalePlace(t *testing.T) { proofsBase.Check(t, "Workflow.report_stalePlace") }
func TestLean_Faults_OtherPlaceReport_other_place_report_cleared(t *testing.T) {
	otherPlaceReport.Check(t, "Workflow.Faults.OtherPlaceReport.other_place_report_cleared")
}
func TestLean_Faults_OtherPlaceReport_refutes_other_place(t *testing.T) {
	otherPlaceReport.Check(t, "Workflow.Faults.OtherPlaceReport.refutes_other_place")
}
func TestLean_Faults_OtherPlaceReport_other_place_control(t *testing.T) {
	otherPlaceReport.Check(t, "Workflow.Faults.OtherPlaceReport.other_place_control")
}
func TestLean_Faults_OtherPlaceReport_custom_place_report_cleared(t *testing.T) {
	otherPlaceReport.Check(t, "Workflow.Faults.OtherPlaceReport.custom_place_report_cleared")
}
func TestLean_Faults_OtherPlaceReport_refutes_custom_place(t *testing.T) {
	otherPlaceReport.Check(t, "Workflow.Faults.OtherPlaceReport.refutes_custom_place")
}
func TestLean_Faults_OtherPlaceReport_custom_place_control(t *testing.T) {
	otherPlaceReport.Check(t, "Workflow.Faults.OtherPlaceReport.custom_place_control")
}
func TestLean_Faults_OtherPlaceReport_waiting_report_cleared(t *testing.T) {
	otherPlaceReport.Check(t, "Workflow.Faults.OtherPlaceReport.waiting_report_cleared")
}
func TestLean_Faults_OtherPlaceReport_refutes_waiting(t *testing.T) {
	otherPlaceReport.Check(t, "Workflow.Faults.OtherPlaceReport.refutes_waiting")
}
func TestLean_Faults_OtherPlaceReport_same_phase_report_cleared(t *testing.T) {
	otherPlaceReport.Check(t, "Workflow.Faults.OtherPlaceReport.same_phase_report_cleared")
}
func TestLean_Faults_OtherPlaceReport_refutes_same_phase(t *testing.T) {
	otherPlaceReport.Check(t, "Workflow.Faults.OtherPlaceReport.refutes_same_phase")
}
func TestLean_Faults_OtherPlaceReport_same_phase_control(t *testing.T) {
	otherPlaceReport.Check(t, "Workflow.Faults.OtherPlaceReport.same_phase_control")
}
func TestLean_Faults_OtherPlaceReport_no_run_role_cleared(t *testing.T) {
	otherPlaceReport.Check(t, "Workflow.Faults.OtherPlaceReport.no_run_role_cleared")
}
func TestLean_Faults_OtherPlaceReport_refutes_no_run_role(t *testing.T) {
	otherPlaceReport.Check(t, "Workflow.Faults.OtherPlaceReport.refutes_no_run_role")
}
func TestLean_Faults_OtherPlaceReport_no_run_role_control(t *testing.T) {
	otherPlaceReport.Check(t, "Workflow.Faults.OtherPlaceReport.no_run_role_control")
}
func TestLean_supersedingEntry_eq_iff(t *testing.T) {
	supersedingRules.Check(t, "Workflow.supersedingEntry_eq_iff")
}
func TestLean_supersedingEntry_gt_iff(t *testing.T) {
	supersedingRules.Check(t, "Workflow.supersedingEntry_gt_iff")
}
func TestLean_runsStep_iff(t *testing.T) { supersedingRules.Check(t, "Workflow.runsStep_iff") }
func TestLean_Faults_OweLeavesPlace_fires_a(t *testing.T) {
	oweLeavesPlace.Check(t, "Workflow.Faults.OweLeavesPlace.fires_a")
}
func TestLean_Faults_OweLeavesPlace_refutes_a(t *testing.T) {
	oweLeavesPlace.Check(t, "Workflow.Faults.OweLeavesPlace.refutes_a")
}
func TestLean_Faults_OweLeavesPlace_control_owe_stays(t *testing.T) {
	oweLeavesPlace.Check(t, "Workflow.Faults.OweLeavesPlace.control_owe_stays")
}
func TestLean_Faults_OweLeavesPlace_control_current_a(t *testing.T) {
	oweLeavesPlace.Check(t, "Workflow.Faults.OweLeavesPlace.control_current_a")
}
func TestLean_Faults_OweLeavesPlace_fires_b(t *testing.T) {
	oweLeavesPlace.Check(t, "Workflow.Faults.OweLeavesPlace.fires_b")
}
func TestLean_Faults_OweLeavesPlace_refutes_b(t *testing.T) {
	oweLeavesPlace.Check(t, "Workflow.Faults.OweLeavesPlace.refutes_b")
}
func TestLean_Faults_OweLeavesPlace_control_current_b(t *testing.T) {
	oweLeavesPlace.Check(t, "Workflow.Faults.OweLeavesPlace.control_current_b")
}

// The rejoin round: the rejoin clears its entered step's round but for the completion the settle's rejoin reads
// and a person's approval held on an unreported row, so a person's approval passes a rejoined task only on a
// report given on the new join, no decision from before the rejoin decides it, and a task waiting on an
// unreported row is joined again.
var rejoinRound = leanlink.NewTheorems("../../lean", "Cores.Workflow.RejoinRound",
	"Workflow.RejoinRound.rowOf_map", "Workflow.RejoinRound.rejoin_clears",
	"Workflow.RejoinRound.pullRound_unreported_person", "Workflow.RejoinRound.unreported_rejoins",
	"Workflow.RejoinRound.approval_after_rejoin")

var approvalAfterRejoin = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ApprovalAfterRejoin",
	"Workflow.Faults.ApprovalAfterRejoin.fires_ii_round", "Workflow.Faults.ApprovalAfterRejoin.fires_ii",
	"Workflow.Faults.ApprovalAfterRejoin.refutes_ii", "Workflow.Faults.ApprovalAfterRejoin.control_2a",
	"Workflow.Faults.ApprovalAfterRejoin.fires_stall", "Workflow.Faults.ApprovalAfterRejoin.refutes_stall",
	"Workflow.Faults.ApprovalAfterRejoin.held_approval_decides", "Workflow.Faults.ApprovalAfterRejoin.fires_iv",
	"Workflow.Faults.ApprovalAfterRejoin.held_approval_moved_head", "Workflow.Faults.ApprovalAfterRejoin.refutes_iv",
	"Workflow.Faults.ApprovalAfterRejoin.control_iv")

func TestLean_RejoinRound_rowOf_map(t *testing.T) {
	rejoinRound.Check(t, "Workflow.RejoinRound.rowOf_map")
}
func TestLean_RejoinRound_rejoin_clears(t *testing.T) {
	rejoinRound.Check(t, "Workflow.RejoinRound.rejoin_clears")
}
func TestLean_RejoinRound_pullRound_unreported_person(t *testing.T) {
	rejoinRound.Check(t, "Workflow.RejoinRound.pullRound_unreported_person")
}
func TestLean_RejoinRound_unreported_rejoins(t *testing.T) {
	rejoinRound.Check(t, "Workflow.RejoinRound.unreported_rejoins")
}
func TestLean_RejoinRound_approval_after_rejoin(t *testing.T) {
	rejoinRound.Check(t, "Workflow.RejoinRound.approval_after_rejoin")
}
func TestLean_Faults_ApprovalAfterRejoin_fires_ii_round(t *testing.T) {
	approvalAfterRejoin.Check(t, "Workflow.Faults.ApprovalAfterRejoin.fires_ii_round")
}
func TestLean_Faults_ApprovalAfterRejoin_fires_ii(t *testing.T) {
	approvalAfterRejoin.Check(t, "Workflow.Faults.ApprovalAfterRejoin.fires_ii")
}
func TestLean_Faults_ApprovalAfterRejoin_refutes_ii(t *testing.T) {
	approvalAfterRejoin.Check(t, "Workflow.Faults.ApprovalAfterRejoin.refutes_ii")
}
func TestLean_Faults_ApprovalAfterRejoin_control_2a(t *testing.T) {
	approvalAfterRejoin.Check(t, "Workflow.Faults.ApprovalAfterRejoin.control_2a")
}
func TestLean_Faults_ApprovalAfterRejoin_fires_stall(t *testing.T) {
	approvalAfterRejoin.Check(t, "Workflow.Faults.ApprovalAfterRejoin.fires_stall")
}
func TestLean_Faults_ApprovalAfterRejoin_refutes_stall(t *testing.T) {
	approvalAfterRejoin.Check(t, "Workflow.Faults.ApprovalAfterRejoin.refutes_stall")
}
func TestLean_Faults_ApprovalAfterRejoin_held_approval_decides(t *testing.T) {
	approvalAfterRejoin.Check(t, "Workflow.Faults.ApprovalAfterRejoin.held_approval_decides")
}
func TestLean_Faults_ApprovalAfterRejoin_held_approval_moved_head(t *testing.T) {
	approvalAfterRejoin.Check(t, "Workflow.Faults.ApprovalAfterRejoin.held_approval_moved_head")
}
func TestLean_Faults_ApprovalAfterRejoin_fires_iv(t *testing.T) {
	approvalAfterRejoin.Check(t, "Workflow.Faults.ApprovalAfterRejoin.fires_iv")
}
func TestLean_Faults_ApprovalAfterRejoin_refutes_iv(t *testing.T) {
	approvalAfterRejoin.Check(t, "Workflow.Faults.ApprovalAfterRejoin.refutes_iv")
}
func TestLean_Faults_ApprovalAfterRejoin_control_iv(t *testing.T) {
	approvalAfterRejoin.Check(t, "Workflow.Faults.ApprovalAfterRejoin.control_iv")
}

// The engine's review handler (Engine.review, workflow/review.go): the route the exclusion WorkNotStanding names, and
// each case beside it against review.go.
var reviewHandler = leanlink.NewTheorems("../../lean", "Cores.Workflow.ReviewHandler",
	"Workflow.ReviewHandler.handler_leaves_unstood", "Workflow.ReviewHandler.handler_cases")

func TestLean_ReviewHandler_handler_leaves_unstood(t *testing.T) {
	reviewHandler.Check(t, "Workflow.ReviewHandler.handler_leaves_unstood")
}
func TestLean_ReviewHandler_handler_cases(t *testing.T) {
	reviewHandler.Check(t, "Workflow.ReviewHandler.handler_cases")
}

func TestLean_start_point_coverage(t *testing.T) { proofs.Check(t, "Workflow.start_point_coverage") }
func TestLean_stale_reads_the_first_task(t *testing.T) {
	proofs.Check(t, "Workflow.stale_reads_the_first_task")
}
func TestLean_inputReturn_step(t *testing.T)   { proofs.Check(t, "Workflow.inputReturn_step") }
func TestLean_inputReturns_trace(t *testing.T) { proofs.Check(t, "Workflow.inputReturns_trace") }

var proofsAttest = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProofsAttest", "Workflow.mootAgentTask_spec")

func TestLean_mootAgentTask_spec(t *testing.T) { proofsAttest.Check(t, "Workflow.mootAgentTask_spec") }

var agentWaitRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.AgentWaitRules",
	"Workflow.staleWait_eq", "Workflow.agentBusy_iff", "Workflow.waitReady_iff", "Workflow.runsUnder_iff",
	"Workflow.taskWithId_eq", "Workflow.taskWithId_any", "Workflow.sameAgent_iff",
	"Workflow.agentBusyUnder_iff", "Workflow.startBusy_iff")

func TestLean_staleWait_eq(t *testing.T)   { agentWaitRules.Check(t, "Workflow.staleWait_eq") }
func TestLean_agentBusy_iff(t *testing.T)  { agentWaitRules.Check(t, "Workflow.agentBusy_iff") }
func TestLean_waitReady_iff(t *testing.T)  { agentWaitRules.Check(t, "Workflow.waitReady_iff") }
func TestLean_runsUnder_iff(t *testing.T)  { agentWaitRules.Check(t, "Workflow.runsUnder_iff") }
func TestLean_taskWithId_eq(t *testing.T)  { agentWaitRules.Check(t, "Workflow.taskWithId_eq") }
func TestLean_taskWithId_any(t *testing.T) { agentWaitRules.Check(t, "Workflow.taskWithId_any") }
func TestLean_sameAgent_iff(t *testing.T)  { agentWaitRules.Check(t, "Workflow.sameAgent_iff") }

func TestLean_agentBusyUnder_iff(t *testing.T) {
	agentWaitRules.Check(t, "Workflow.agentBusyUnder_iff")
}
func TestLean_startBusy_iff(t *testing.T) { agentWaitRules.Check(t, "Workflow.startBusy_iff") }

func TestLean_enters_from(t *testing.T)       { proofs.Check(t, "Workflow.enters_from") }
func TestLean_busy_review_entry(t *testing.T) { proofs.Check(t, "Workflow.busy_review_entry") }
func TestLean_merge_entry_clears_retro_hold(t *testing.T) {
	proofs.Check(t, "Workflow.merge_entry_clears_retro_hold")
}
func TestLean_enters(t *testing.T)          { proofs.Check(t, "Workflow.enters") }
func TestLean_start_point(t *testing.T)     { proofs.Check(t, "Workflow.start_point") }
func TestLean_agent_available(t *testing.T) { proofs.Check(t, "Workflow.agent_available") }

var restated = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.Restated",
	"Workflow.Witnesses.live_hold_keeps_record_and_obligations", "Workflow.Witnesses.held_pass_ends_run",
	"Workflow.Witnesses.late_review_reports_step", "Workflow.Witnesses.row_falls_back_to_latest_run",
	"Workflow.Witnesses.busy_retro_start_empties_told_record", "Workflow.Witnesses.busy_retro_start_holds_for_open_child")

func TestLean_Witnesses_busy_retro_start_empties_told_record(t *testing.T) {
	restated.Check(t, "Workflow.Witnesses.busy_retro_start_empties_told_record")
}
func TestLean_Witnesses_busy_retro_start_holds_for_open_child(t *testing.T) {
	restated.Check(t, "Workflow.Witnesses.busy_retro_start_holds_for_open_child")
}

func TestLean_Witnesses_live_hold_keeps_record_and_obligations(t *testing.T) {
	restated.Check(t, "Workflow.Witnesses.live_hold_keeps_record_and_obligations")
}
func TestLean_Witnesses_held_pass_ends_run(t *testing.T) {
	restated.Check(t, "Workflow.Witnesses.held_pass_ends_run")
}
func TestLean_Witnesses_late_review_reports_step(t *testing.T) {
	restated.Check(t, "Workflow.Witnesses.late_review_reports_step")
}
func TestLean_Witnesses_row_falls_back_to_latest_run(t *testing.T) {
	restated.Check(t, "Workflow.Witnesses.row_falls_back_to_latest_run")
}

func TestLean_valid_report_advances_coverage_0(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_0")
}
func TestLean_repeated_receipt_refused(t *testing.T) {
	proofs.Check(t, "Workflow.repeated_receipt_refused")
}
func TestLean_valid_report_advances_coverage_3(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_3")
}
func TestLean_valid_report_advances_coverage_4(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_4")
}
func TestLean_valid_report_advances_coverage_5a(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_5a")
}
func TestLean_valid_report_advances_coverage_5b(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_5b")
}
func TestLean_valid_report_advances_coverage_6(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_6")
}
func TestLean_valid_report_advances_coverage_6b(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_6b")
}
func TestLean_valid_report_advances_coverage_7(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_7")
}
func TestLean_valid_report_advances_coverage_7_holds(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_7_holds")
}
func TestLean_valid_report_advances_coverage_8(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_8")
}
func TestLean_n3_failed_report_runs_its_step_again(t *testing.T) {
	proofs.Check(t, "Workflow.n3_failed_report_runs_its_step_again")
}
func TestLean_valid_report_advances_coverage_9(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_9")
}
func TestLean_valid_report_advances_coverage_9b(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_9b")
}
func TestLean_valid_report_advances_coverage_10(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_10")
}
func TestLean_attesting_pass_waits(t *testing.T) { proofs.Check(t, "Workflow.attesting_pass_waits") }
func TestLean_valid_report_advances_coverage_11(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_11")
}
func TestLean_valid_report_advances_coverage_12(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_12")
}
func TestLean_valid_report_advances_coverage_13(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_13")
}
func TestLean_valid_report_advances_coverage_14(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_14")
}
func TestLean_valid_report_advances_coverage_15(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_15")
}
func TestLean_valid_report_advances_coverage_16(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_16")
}
func TestLean_valid_report_advances_coverage_17(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_17")
}
func TestLean_valid_report_advances_coverage_19(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_19")
}
func TestLean_valid_report_advances_coverage_21(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_21")
}
func TestLean_valid_report_advances_coverage_22(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_22")
}
func TestLean_valid_report_advances_coverage_24(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_24")
}
func TestLean_valid_report_advances_coverage_25(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_25")
}
func TestLean_valid_report_advances_coverage_26(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_26")
}
func TestLean_valid_report_advances_coverage_27(t *testing.T) {
	proofs.Check(t, "Workflow.valid_report_advances_coverage_27")
}

var l15 = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.L15", "Workflow.Faults.L15.refutes",
	"Workflow.Faults.L15.refuses_without_owe", "Workflow.Faults.L15.other_events_kept")

func TestLean_Faults_L15_refutes(t *testing.T) { l15.Check(t, "Workflow.Faults.L15.refutes") }
func TestLean_Faults_L15_refuses_without_owe(t *testing.T) {
	l15.Check(t, "Workflow.Faults.L15.refuses_without_owe")
}
func TestLean_Faults_L15_other_events_kept(t *testing.T) {
	l15.Check(t, "Workflow.Faults.L15.other_events_kept")
}

var c5Answers = leanlink.NewTheorems("../../lean", "Cores.Workflow.C5Answers",
	"Workflow.await_agent_holds_start", "Workflow.await_agent_owes_free_start", "Workflow.delivered_closes",
	"Workflow.await_agent_holds_coverage",
	"Workflow.delivered_closes_coverage", "Workflow.stale_agent_available_is_quiet")

func TestLean_await_agent_holds_start(t *testing.T) {
	c5Answers.Check(t, "Workflow.await_agent_holds_start")
}
func TestLean_await_agent_owes_free_start(t *testing.T) {
	c5Answers.Check(t, "Workflow.await_agent_owes_free_start")
}
func TestLean_delivered_closes(t *testing.T) { c5Answers.Check(t, "Workflow.delivered_closes") }
func TestLean_await_agent_holds_coverage(t *testing.T) {
	c5Answers.Check(t, "Workflow.await_agent_holds_coverage")
}
func TestLean_delivered_closes_coverage(t *testing.T) {
	c5Answers.Check(t, "Workflow.delivered_closes_coverage")
}
func TestLean_stale_agent_available_is_quiet(t *testing.T) {
	c5Answers.Check(t, "Workflow.stale_agent_available_is_quiet")
}

var c5Starts = leanlink.NewTheorems("../../lean", "Cores.Workflow.C5Starts",
	"Workflow.held_starts_kept", "Workflow.held_starts_kept_coverage")

func TestLean_held_starts_kept(t *testing.T) {
	c5Starts.Check(t, "Workflow.held_starts_kept")
}
func TestLean_held_starts_kept_coverage(t *testing.T) {
	c5Starts.Check(t, "Workflow.held_starts_kept_coverage")
}

var c5Points = leanlink.NewTheorems("../../lean", "Cores.Workflow.C5Points",
	"Workflow.start_point_rule", "Workflow.agent_available_rule", "Workflow.start_rules_coverage")

func TestLean_start_point_rule(t *testing.T) {
	c5Points.Check(t, "Workflow.start_point_rule")
}
func TestLean_agent_available_rule(t *testing.T) {
	c5Points.Check(t, "Workflow.agent_available_rule")
}
func TestLean_start_rules_coverage(t *testing.T) {
	c5Points.Check(t, "Workflow.start_rules_coverage")
}

var c5Queue = leanlink.NewTheorems("../../lean", "Cores.Workflow.C5Queue",
	"Workflow.WaitsBefore.trans", "Workflow.WaitsBefore.congr", "Workflow.WaitersOrdered.sublist",
	"Workflow.WaitersOrdered.set_keys", "Workflow.Queue.loop", "Workflow.Queue.spec", "Workflow.put_pairwise",
	"Workflow.put_pairwise_fresh",
	"Workflow.string_compare_lt", "Workflow.string_compare_gt", "Workflow.put_waitersOrdered")

func TestLean_WaitsBefore_trans(t *testing.T) { c5Queue.Check(t, "Workflow.WaitsBefore.trans") }
func TestLean_WaitsBefore_congr(t *testing.T) { c5Queue.Check(t, "Workflow.WaitsBefore.congr") }
func TestLean_WaitersOrdered_sublist(t *testing.T) {
	c5Queue.Check(t, "Workflow.WaitersOrdered.sublist")
}
func TestLean_WaitersOrdered_set_keys(t *testing.T) {
	c5Queue.Check(t, "Workflow.WaitersOrdered.set_keys")
}
func TestLean_Queue_loop(t *testing.T)         { c5Queue.Check(t, "Workflow.Queue.loop") }
func TestLean_Queue_spec(t *testing.T)         { c5Queue.Check(t, "Workflow.Queue.spec") }
func TestLean_put_pairwise(t *testing.T)       { c5Queue.Check(t, "Workflow.put_pairwise") }
func TestLean_string_compare_lt(t *testing.T)  { c5Queue.Check(t, "Workflow.string_compare_lt") }
func TestLean_string_compare_gt(t *testing.T)  { c5Queue.Check(t, "Workflow.string_compare_gt") }
func TestLean_put_waitersOrdered(t *testing.T) { c5Queue.Check(t, "Workflow.put_waitersOrdered") }

func TestLean_put_pairwise_fresh(t *testing.T) {
	c5Queue.Check(t, "Workflow.put_pairwise_fresh")
}

var c5StartsOrder = leanlink.NewTheorems("../../lean", "Cores.Workflow.C5Starts",
	"Workflow.waiters_keep_order", "Workflow.waiters_keep_order_coverage")

func TestLean_waiters_keep_order(t *testing.T) { c5StartsOrder.Check(t, "Workflow.waiters_keep_order") }
func TestLean_waiters_keep_order_coverage(t *testing.T) {
	c5StartsOrder.Check(t, "Workflow.waiters_keep_order_coverage")
}

var queueReversed = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.QueueReversed",
	"Workflow.Faults.QueueReversed.refutes", "Workflow.Faults.QueueReversed.unchanged",
	"Workflow.Faults.QueueReversed.fires", "Workflow.Faults.QueueReversed.kept",
	"Workflow.Faults.QueueReversed.start_point", "Workflow.Faults.QueueReversed.agent_available")

func TestLean_Faults_QueueReversed_refutes(t *testing.T) {
	queueReversed.Check(t, "Workflow.Faults.QueueReversed.refutes")
}
func TestLean_Faults_QueueReversed_unchanged(t *testing.T) {
	queueReversed.Check(t, "Workflow.Faults.QueueReversed.unchanged")
}
func TestLean_Faults_QueueReversed_fires(t *testing.T) {
	queueReversed.Check(t, "Workflow.Faults.QueueReversed.fires")
}
func TestLean_Faults_QueueReversed_kept(t *testing.T) {
	queueReversed.Check(t, "Workflow.Faults.QueueReversed.kept")
}
func TestLean_Faults_QueueReversed_start_point(t *testing.T) {
	queueReversed.Check(t, "Workflow.Faults.QueueReversed.start_point")
}
func TestLean_Faults_QueueReversed_agent_available(t *testing.T) {
	queueReversed.Check(t, "Workflow.Faults.QueueReversed.agent_available")
}

var awaitLosesSince = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.AwaitLosesSince",
	"Workflow.Faults.AwaitLosesSince.refutes", "Workflow.Faults.AwaitLosesSince.unchanged",
	"Workflow.Faults.AwaitLosesSince.fires", "Workflow.Faults.AwaitLosesSince.refutes_kept_legacy",
	"Workflow.Faults.AwaitLosesSince.fires_kept_legacy")

func TestLean_Faults_AwaitLosesSince_refutes(t *testing.T) {
	awaitLosesSince.Check(t, "Workflow.Faults.AwaitLosesSince.refutes")
}
func TestLean_Faults_AwaitLosesSince_unchanged(t *testing.T) {
	awaitLosesSince.Check(t, "Workflow.Faults.AwaitLosesSince.unchanged")
}
func TestLean_Faults_AwaitLosesSince_fires(t *testing.T) {
	awaitLosesSince.Check(t, "Workflow.Faults.AwaitLosesSince.fires")
}
func TestLean_Faults_AwaitLosesSince_refutes_kept_legacy(t *testing.T) {
	awaitLosesSince.Check(t, "Workflow.Faults.AwaitLosesSince.refutes_kept_legacy")
}
func TestLean_Faults_AwaitLosesSince_fires_kept_legacy(t *testing.T) {
	awaitLosesSince.Check(t, "Workflow.Faults.AwaitLosesSince.fires_kept_legacy")
}

var staleDropsStarts = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.StaleDropsStarts",
	"Workflow.Faults.StaleDropsStarts.refutes", "Workflow.Faults.StaleDropsStarts.unchanged")

func TestLean_Faults_StaleDropsStarts_refutes(t *testing.T) {
	staleDropsStarts.Check(t, "Workflow.Faults.StaleDropsStarts.refutes")
}
func TestLean_Faults_StaleDropsStarts_unchanged(t *testing.T) {
	staleDropsStarts.Check(t, "Workflow.Faults.StaleDropsStarts.unchanged")
}

var silentAnswers = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.SilentAnswers",
	"Workflow.Faults.SilentAnswers.refutes_await", "Workflow.Faults.SilentAnswers.refutes_delivered",
	"Workflow.Faults.SilentAnswers.unchanged")

func TestLean_Faults_SilentAnswers_refutes_await(t *testing.T) {
	silentAnswers.Check(t, "Workflow.Faults.SilentAnswers.refutes_await")
}
func TestLean_Faults_SilentAnswers_refutes_delivered(t *testing.T) {
	silentAnswers.Check(t, "Workflow.Faults.SilentAnswers.refutes_delivered")
}
func TestLean_Faults_SilentAnswers_unchanged(t *testing.T) {
	silentAnswers.Check(t, "Workflow.Faults.SilentAnswers.unchanged")
}

var deliveredDiscards = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.DeliveredDiscards",
	"Workflow.Faults.DeliveredDiscards.refutes", "Workflow.Faults.DeliveredDiscards.unchanged")

func TestLean_Faults_DeliveredDiscards_refutes(t *testing.T) {
	deliveredDiscards.Check(t, "Workflow.Faults.DeliveredDiscards.refutes")
}
func TestLean_Faults_DeliveredDiscards_unchanged(t *testing.T) {
	deliveredDiscards.Check(t, "Workflow.Faults.DeliveredDiscards.unchanged")
}

var awaitDropsOwed = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.AwaitDropsOwed",
	"Workflow.Faults.AwaitDropsOwed.refutes", "Workflow.Faults.AwaitDropsOwed.unchanged")

func TestLean_Faults_AwaitDropsOwed_refutes(t *testing.T) {
	awaitDropsOwed.Check(t, "Workflow.Faults.AwaitDropsOwed.refutes")
}
func TestLean_Faults_AwaitDropsOwed_unchanged(t *testing.T) {
	awaitDropsOwed.Check(t, "Workflow.Faults.AwaitDropsOwed.unchanged")
}

var workStandsGap = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.WorkStandsGap",
	"Workflow.Witnesses.WorkStandsGap.old_guard_settles_uncompleted")

func TestLean_Witnesses_WorkStandsGap_old_guard_settles_uncompleted(t *testing.T) {
	workStandsGap.Check(t, "Workflow.Witnesses.WorkStandsGap.old_guard_settles_uncompleted")
}

var groupEntryRetirement = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.GroupEntryRetirement",
	"Workflow.Witnesses.GroupEntryRetirement.witness", "Workflow.Witnesses.GroupEntryRetirement.control",
	"Workflow.Witnesses.GroupEntryRetirement.Cause.destination_run_witness", "Workflow.Witnesses.GroupEntryRetirement.Cause.no_old_run_control",
	"Workflow.Witnesses.GroupEntryRetirement.ReturnOrder.grouped_named_witness",
	"Workflow.Witnesses.GroupEntryRetirement.ReturnOrder.unnamed_control",
	"Workflow.Witnesses.GroupEntryRetirement.ReturnOrder.serial_named_control",
	"Workflow.Witnesses.GroupEntryRetirement.ReturnOrder.serial_unnamed_control",
	"Workflow.Witnesses.GroupEntryRetirement.AwaitCause.synthetic_entry",
	"Workflow.Witnesses.GroupEntryRetirement.AwaitCause.await_control")

func TestLean_Witnesses_GroupEntryRetirement_witness(t *testing.T) {
	groupEntryRetirement.Check(t, "Workflow.Witnesses.GroupEntryRetirement.witness")
}

func TestLean_Witnesses_GroupEntryRetirement_control(t *testing.T) {
	groupEntryRetirement.Check(t, "Workflow.Witnesses.GroupEntryRetirement.control")
}

func TestLean_Witnesses_GroupEntryRetirement_destination_run_witness(t *testing.T) {
	groupEntryRetirement.Check(t, "Workflow.Witnesses.GroupEntryRetirement.Cause.destination_run_witness")
}

func TestLean_Witnesses_GroupEntryRetirement_no_old_run_control(t *testing.T) {
	groupEntryRetirement.Check(t, "Workflow.Witnesses.GroupEntryRetirement.Cause.no_old_run_control")
}

func TestLean_Witnesses_GroupEntryRetirement_grouped_named(t *testing.T) {
	groupEntryRetirement.Check(t, "Workflow.Witnesses.GroupEntryRetirement.ReturnOrder.grouped_named_witness")
}

func TestLean_Witnesses_GroupEntryRetirement_unnamed(t *testing.T) {
	groupEntryRetirement.Check(t, "Workflow.Witnesses.GroupEntryRetirement.ReturnOrder.unnamed_control")
}

func TestLean_Witnesses_GroupEntryRetirement_serial_named(t *testing.T) {
	groupEntryRetirement.Check(t, "Workflow.Witnesses.GroupEntryRetirement.ReturnOrder.serial_named_control")
}

func TestLean_Witnesses_GroupEntryRetirement_serial_unnamed(t *testing.T) {
	groupEntryRetirement.Check(t, "Workflow.Witnesses.GroupEntryRetirement.ReturnOrder.serial_unnamed_control")
}

func TestLean_Witnesses_GroupEntryRetirement_await_synthetic_entry(t *testing.T) {
	groupEntryRetirement.Check(t, "Workflow.Witnesses.GroupEntryRetirement.AwaitCause.synthetic_entry")
}

func TestLean_Witnesses_GroupEntryRetirement_await_control(t *testing.T) {
	groupEntryRetirement.Check(t, "Workflow.Witnesses.GroupEntryRetirement.AwaitCause.await_control")
}

var refusalReceipt = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RefusalReceipt",
	"Workflow.Faults.RefusalReceipt.refutes", "Workflow.Faults.RefusalReceipt.refusal_changes_a_later_report")

func TestLean_Faults_RefusalReceipt_refutes(t *testing.T) {
	refusalReceipt.Check(t, "Workflow.Faults.RefusalReceipt.refutes")
}
func TestLean_Faults_RefusalReceipt_refusal_changes_a_later_report(t *testing.T) {
	refusalReceipt.Check(t, "Workflow.Faults.RefusalReceipt.refusal_changes_a_later_report")
}

var attestingPass = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.AttestingPass",
	"Workflow.Faults.AttestingPass.refutes", "Workflow.Faults.AttestingPass.drops_a_valid_pass")

func TestLean_Faults_AttestingPass_refutes(t *testing.T) {
	attestingPass.Check(t, "Workflow.Faults.AttestingPass.refutes")
}
func TestLean_Faults_AttestingPass_drops_a_valid_pass(t *testing.T) {
	attestingPass.Check(t, "Workflow.Faults.AttestingPass.drops_a_valid_pass")
}

var resetAllocator = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ResetAllocator",
	"Workflow.Faults.ResetAllocator.refutes", "Workflow.Faults.ResetAllocator.reset_allocator_reuses_an_effect_id")

func TestLean_Faults_ResetAllocator_refutes(t *testing.T) {
	resetAllocator.Check(t, "Workflow.Faults.ResetAllocator.refutes")
}
func TestLean_Faults_ResetAllocator_reset_allocator_reuses_an_effect_id(t *testing.T) {
	resetAllocator.Check(t, "Workflow.Faults.ResetAllocator.reset_allocator_reuses_an_effect_id")
}

var attestingPassThrough = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.AttestingPassThrough",
	"Workflow.Faults.AttestingPassThrough.refutes", "Workflow.Faults.AttestingPassThrough.drops_a_pass_let_through")

func TestLean_Faults_AttestingPassThrough_refutes(t *testing.T) {
	attestingPassThrough.Check(t, "Workflow.Faults.AttestingPassThrough.refutes")
}
func TestLean_Faults_AttestingPassThrough_drops_a_pass_let_through(t *testing.T) {
	attestingPassThrough.Check(t, "Workflow.Faults.AttestingPassThrough.drops_a_pass_let_through")
}

var attestingSilent = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.AttestingSilent",
	"Workflow.Faults.AttestingSilent.refutes_merger", "Workflow.Faults.AttestingSilent.refutes_held",
	"Workflow.Faults.AttestingSilent.silences")

func TestLean_Faults_AttestingSilent_refutes_merger(t *testing.T) {
	attestingSilent.Check(t, "Workflow.Faults.AttestingSilent.refutes_merger")
}
func TestLean_Faults_AttestingSilent_refutes_held(t *testing.T) {
	attestingSilent.Check(t, "Workflow.Faults.AttestingSilent.refutes_held")
}
func TestLean_Faults_AttestingSilent_silences(t *testing.T) {
	attestingSilent.Check(t, "Workflow.Faults.AttestingSilent.silences")
}

var attestingMoves = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.AttestingMoves",
	"Workflow.Faults.AttestingMoves.refutes_still", "Workflow.Faults.AttestingMoves.refutes_stuck",
	"Workflow.Faults.AttestingMoves.refutes_defer", "Workflow.Faults.AttestingMoves.cases",
	"Workflow.Faults.AttestingMoves.refutes_held", "Workflow.Faults.AttestingMoves.held_case")

func TestLean_Faults_AttestingMoves_refutes_still(t *testing.T) {
	attestingMoves.Check(t, "Workflow.Faults.AttestingMoves.refutes_still")
}
func TestLean_Faults_AttestingMoves_refutes_stuck(t *testing.T) {
	attestingMoves.Check(t, "Workflow.Faults.AttestingMoves.refutes_stuck")
}
func TestLean_Faults_AttestingMoves_refutes_defer(t *testing.T) {
	attestingMoves.Check(t, "Workflow.Faults.AttestingMoves.refutes_defer")
}
func TestLean_Faults_AttestingMoves_cases(t *testing.T) {
	attestingMoves.Check(t, "Workflow.Faults.AttestingMoves.cases")
}
func TestLean_Faults_AttestingMoves_refutes_held(t *testing.T) {
	attestingMoves.Check(t, "Workflow.Faults.AttestingMoves.refutes_held")
}
func TestLean_Faults_AttestingMoves_held_case(t *testing.T) {
	attestingMoves.Check(t, "Workflow.Faults.AttestingMoves.held_case")
}

var attestingFail = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.AttestingFail",
	"Workflow.Faults.AttestingFail.refutes_normal", "Workflow.Faults.AttestingFail.refutes_inputs",
	"Workflow.Faults.AttestingFail.cases", "Workflow.Faults.AttestingFail.refutes_empty",
	"Workflow.Faults.AttestingFail.empty_case")

func TestLean_Faults_AttestingFail_refutes_normal(t *testing.T) {
	attestingFail.Check(t, "Workflow.Faults.AttestingFail.refutes_normal")
}
func TestLean_Faults_AttestingFail_refutes_inputs(t *testing.T) {
	attestingFail.Check(t, "Workflow.Faults.AttestingFail.refutes_inputs")
}
func TestLean_Faults_AttestingFail_cases(t *testing.T) {
	attestingFail.Check(t, "Workflow.Faults.AttestingFail.cases")
}
func TestLean_Faults_AttestingFail_refutes_empty(t *testing.T) {
	attestingFail.Check(t, "Workflow.Faults.AttestingFail.refutes_empty")
}
func TestLean_Faults_AttestingFail_empty_case(t *testing.T) {
	attestingFail.Check(t, "Workflow.Faults.AttestingFail.empty_case")
}

var attestingReviewGate = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.AttestingReviewGate",
	"Workflow.Faults.AttestingReviewGate.refutes", "Workflow.Faults.AttestingReviewGate.adjacent")

func TestLean_Faults_AttestingReviewGate_refutes(t *testing.T) {
	attestingReviewGate.Check(t, "Workflow.Faults.AttestingReviewGate.refutes")
}
func TestLean_Faults_AttestingReviewGate_adjacent(t *testing.T) {
	attestingReviewGate.Check(t, "Workflow.Faults.AttestingReviewGate.adjacent")
}

var attestingApprovalRefused = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.AttestingApprovalRefused",
	"Workflow.Faults.AttestingApprovalRefused.refutes", "Workflow.Faults.AttestingApprovalRefused.adjacent",
	"Workflow.Faults.AttestingApprovalRefused.refutes_reject", "Workflow.Faults.AttestingApprovalRefused.adjacent_reject")

func TestLean_Faults_AttestingApprovalRefused_refutes(t *testing.T) {
	attestingApprovalRefused.Check(t, "Workflow.Faults.AttestingApprovalRefused.refutes")
}
func TestLean_Faults_AttestingApprovalRefused_adjacent(t *testing.T) {
	attestingApprovalRefused.Check(t, "Workflow.Faults.AttestingApprovalRefused.adjacent")
}
func TestLean_Faults_AttestingApprovalRefused_refutes_reject(t *testing.T) {
	attestingApprovalRefused.Check(t, "Workflow.Faults.AttestingApprovalRefused.refutes_reject")
}
func TestLean_Faults_AttestingApprovalRefused_adjacent_reject(t *testing.T) {
	attestingApprovalRefused.Check(t, "Workflow.Faults.AttestingApprovalRefused.adjacent_reject")
}

var c5 = &leanlink.Theorems{Project: "../../lean", Module: "Cores.Workflow.C5", Names: []string{
	"Workflow.open_once", "Workflow.close_only_at_outcome", "Workflow.moot_only_at_withdrawal",
	"Workflow.work_point_closes_nothing", "Workflow.refused_again_opens_nothing",
	"Workflow.open_once_coverage", "Workflow.close_only_at_outcome_coverage",
	"Workflow.moot_only_at_withdrawal_coverage", "Workflow.work_point_closes_nothing_coverage",
	"Workflow.refused_again_opens_nothing_coverage",
	"Workflow.resend_opens_nothing", "Workflow.resend_opens_nothing_coverage",
	"Workflow.merged_with_owed_counterexample",
}}

func TestLean_open_once(t *testing.T)               { c5.Check(t, "Workflow.open_once") }
func TestLean_close_only_at_outcome(t *testing.T)   { c5.Check(t, "Workflow.close_only_at_outcome") }
func TestLean_moot_only_at_withdrawal(t *testing.T) { c5.Check(t, "Workflow.moot_only_at_withdrawal") }
func TestLean_work_point_closes_nothing(t *testing.T) {
	c5.Check(t, "Workflow.work_point_closes_nothing")
}
func TestLean_open_once_coverage(t *testing.T) { c5.Check(t, "Workflow.open_once_coverage") }
func TestLean_close_only_at_outcome_coverage(t *testing.T) {
	c5.Check(t, "Workflow.close_only_at_outcome_coverage")
}
func TestLean_moot_only_at_withdrawal_coverage(t *testing.T) {
	c5.Check(t, "Workflow.moot_only_at_withdrawal_coverage")
}

func TestLean_merged_with_owed_counterexample(t *testing.T) {
	c5.Check(t, "Workflow.merged_with_owed_counterexample")
}
func TestLean_work_point_closes_nothing_coverage(t *testing.T) {
	c5.Check(t, "Workflow.work_point_closes_nothing_coverage")
}
func TestLean_refused_again_opens_nothing(t *testing.T) {
	c5.Check(t, "Workflow.refused_again_opens_nothing")
}
func TestLean_refused_again_opens_nothing_coverage(t *testing.T) {
	c5.Check(t, "Workflow.refused_again_opens_nothing_coverage")
}

func TestLean_resend_opens_nothing(t *testing.T) {
	c5.Check(t, "Workflow.resend_opens_nothing")
}
func TestLean_resend_opens_nothing_coverage(t *testing.T) {
	c5.Check(t, "Workflow.resend_opens_nothing_coverage")
}

var openOnResend = &leanlink.Theorems{Project: "../../lean", Module: "Cores.Workflow.Faults.OpenOnResend",
	Names: []string{"Workflow.Faults.OpenOnResend.refutes_resend", "Workflow.Faults.OpenOnResend.refutes"}}

func TestLean_Faults_OpenOnResend_refutes_resend(t *testing.T) {
	openOnResend.Check(t, "Workflow.Faults.OpenOnResend.refutes_resend")
}
func TestLean_Faults_OpenOnResend_refutes(t *testing.T) {
	openOnResend.Check(t, "Workflow.Faults.OpenOnResend.refutes")
}

var openTwice = &leanlink.Theorems{Project: "../../lean", Module: "Cores.Workflow.Faults.OpenTwice",
	Names: []string{"Workflow.Faults.OpenTwice.refutes"}}

func TestLean_Faults_OpenTwice_refutes(t *testing.T) {
	openTwice.Check(t, "Workflow.Faults.OpenTwice.refutes")
}

var closeEarly = &leanlink.Theorems{Project: "../../lean", Module: "Cores.Workflow.Faults.CloseEarly",
	Names: []string{"Workflow.Faults.CloseEarly.refutes"}}

func TestLean_Faults_CloseEarly_refutes(t *testing.T) {
	closeEarly.Check(t, "Workflow.Faults.CloseEarly.refutes")
}

var mootAnyBy = &leanlink.Theorems{Project: "../../lean", Module: "Cores.Workflow.Faults.MootAnyBy",
	Names: []string{"Workflow.Faults.MootAnyBy.refutes", "Workflow.Faults.MootAnyBy.unchanged"}}

func TestLean_Faults_MootAnyBy_refutes(t *testing.T) {
	mootAnyBy.Check(t, "Workflow.Faults.MootAnyBy.refutes")
}
func TestLean_Faults_MootAnyBy_unchanged(t *testing.T) {
	mootAnyBy.Check(t, "Workflow.Faults.MootAnyBy.unchanged")
}

var workPointCloses = &leanlink.Theorems{Project: "../../lean", Module: "Cores.Workflow.Faults.WorkPointCloses",
	Names: []string{"Workflow.Faults.WorkPointCloses.refutes"}}

func TestLean_Faults_WorkPointCloses_refutes(t *testing.T) {
	workPointCloses.Check(t, "Workflow.Faults.WorkPointCloses.refutes")
}

var oweAgain = &leanlink.Theorems{Project: "../../lean", Module: "Cores.Workflow.Faults.OweAgain",
	Names: []string{"Workflow.Faults.OweAgain.refutes"}}

func TestLean_Faults_OweAgain_refutes(t *testing.T) {
	oweAgain.Check(t, "Workflow.Faults.OweAgain.refutes")
}

var inferredRecorded = &leanlink.Theorems{Project: "../../lean", Module: "Cores.Workflow.Faults.InferredRecorded",
	Names: []string{"Workflow.Faults.InferredRecorded.refutes_repeat", "Workflow.Faults.InferredRecorded.refutes_unspent",
		"Workflow.Faults.InferredRecorded.control"}}

func TestLean_Faults_InferredRecorded_refutes_repeat(t *testing.T) {
	inferredRecorded.Check(t, "Workflow.Faults.InferredRecorded.refutes_repeat")
}
func TestLean_Faults_InferredRecorded_refutes_unspent(t *testing.T) {
	inferredRecorded.Check(t, "Workflow.Faults.InferredRecorded.refutes_unspent")
}
func TestLean_Faults_InferredRecorded_control(t *testing.T) {
	inferredRecorded.Check(t, "Workflow.Faults.InferredRecorded.control")
}

var returnedInputs = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProofsReturn",
	"Workflow.returnAttested_input_trace", "Workflow.returnInputTrace_inputs", "Workflow.returnInputTrace_loop",
	"Workflow.returnInputTrace_coverage", "Workflow.oweFailedFrom_last_returned_owe", "Workflow.returnAttested_coverage",
	"Workflow.returnInputStep_skipped", "Workflow.failedTellSegments_coverage",
	"Workflow.oweFailedFrom_shape", "Workflow.oweFailedFrom_account",
	"Workflow.oweFailedFrom_none", "Workflow.oweFailedFrom_last", "Workflow.returnInputStep_effects",
	"Workflow.returnInputStep_context",
	"Workflow.returnInputTrace_chain", "Workflow.enter_attests", "Workflow.enter_append", "Workflow.enter_shape",
	"Workflow.returnAttested_held_trace", "Workflow.holdInputs_frame",
)

func TestLean_enter_append(t *testing.T) { returnedInputs.Check(t, "Workflow.enter_append") }
func TestLean_enter_shape(t *testing.T)  { returnedInputs.Check(t, "Workflow.enter_shape") }

func TestLean_returnAttested_input_trace(t *testing.T) {
	returnedInputs.Check(t, "Workflow.returnAttested_input_trace")
}
func TestLean_returnAttested_held_trace(t *testing.T) {
	returnedInputs.Check(t, "Workflow.returnAttested_held_trace")
}
func TestLean_holdInputs_frame(t *testing.T) {
	returnedInputs.Check(t, "Workflow.holdInputs_frame")
}

var revokeHolds = leanlink.NewTheorems("../../lean", "Cores.Workflow.Proofs",
	"Workflow.revoke_holds", "Workflow.revoke_returns_or_holds")

func TestLean_revoke_holds(t *testing.T) { revokeHolds.Check(t, "Workflow.revoke_holds") }
func TestLean_revoke_returns_or_holds(t *testing.T) {
	revokeHolds.Check(t, "Workflow.revoke_returns_or_holds")
}

var faultsRevokeWhileVerifying = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RevokeWhileVerifying",
	"Workflow.Faults.RevokeWhileVerifying.fires",
	"Workflow.Faults.RevokeWhileVerifying.refutes",
	"Workflow.Faults.RevokeWhileVerifying.control")

func TestLean_Faults_RevokeWhileVerifying_fires(t *testing.T) {
	faultsRevokeWhileVerifying.Check(t, "Workflow.Faults.RevokeWhileVerifying.fires")
}
func TestLean_Faults_RevokeWhileVerifying_refutes(t *testing.T) {
	faultsRevokeWhileVerifying.Check(t, "Workflow.Faults.RevokeWhileVerifying.refutes")
}
func TestLean_Faults_RevokeWhileVerifying_control(t *testing.T) {
	faultsRevokeWhileVerifying.Check(t, "Workflow.Faults.RevokeWhileVerifying.control")
}
func TestLean_returnInputTrace_inputs(t *testing.T) {
	returnedInputs.Check(t, "Workflow.returnInputTrace_inputs")
}
func TestLean_returnInputTrace_loop(t *testing.T) {
	returnedInputs.Check(t, "Workflow.returnInputTrace_loop")
}
func TestLean_returnInputTrace_coverage(t *testing.T) {
	returnedInputs.Check(t, "Workflow.returnInputTrace_coverage")
}
func TestLean_oweFailedFrom_last_returned_owe(t *testing.T) {
	returnedInputs.Check(t, "Workflow.oweFailedFrom_last_returned_owe")
}
func TestLean_returnAttested_coverage(t *testing.T) {
	returnedInputs.Check(t, "Workflow.returnAttested_coverage")
}

func TestLean_returnInputStep_skipped(t *testing.T) {
	returnedInputs.Check(t, "Workflow.returnInputStep_skipped")
}
func TestLean_failedTellSegments_coverage(t *testing.T) {
	returnedInputs.Check(t, "Workflow.failedTellSegments_coverage")
}
func TestLean_oweFailedFrom_shape(t *testing.T) {
	returnedInputs.Check(t, "Workflow.oweFailedFrom_shape")
}
func TestLean_oweFailedFrom_account(t *testing.T) {
	returnedInputs.Check(t, "Workflow.oweFailedFrom_account")
}
func TestLean_oweFailedFrom_none(t *testing.T) {
	returnedInputs.Check(t, "Workflow.oweFailedFrom_none")
}
func TestLean_oweFailedFrom_last(t *testing.T) {
	returnedInputs.Check(t, "Workflow.oweFailedFrom_last")
}
func TestLean_returnInputStep_effects(t *testing.T) {
	returnedInputs.Check(t, "Workflow.returnInputStep_effects")
}
func TestLean_returnInputStep_context(t *testing.T) {
	returnedInputs.Check(t, "Workflow.returnInputStep_context")
}
func TestLean_returnInputTrace_chain(t *testing.T) {
	returnedInputs.Check(t, "Workflow.returnInputTrace_chain")
}
func TestLean_enter_attests(t *testing.T) { returnedInputs.Check(t, "Workflow.enter_attests") }

var returnOweFailure = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReturnOweFailure",
	"Workflow.Faults.ReturnOweFailure.refutes", "Workflow.Faults.ReturnOweFailure.witness",
	"Workflow.Faults.ReturnOweFailure.refutes_first", "Workflow.Faults.ReturnOweFailure.refutes_from")

func TestLean_Faults_ReturnOweFailure_refutes(t *testing.T) {
	returnOweFailure.Check(t, "Workflow.Faults.ReturnOweFailure.refutes")
}
func TestLean_Faults_ReturnOweFailure_witness(t *testing.T) {
	returnOweFailure.Check(t, "Workflow.Faults.ReturnOweFailure.witness")
}
func TestLean_Faults_ReturnOweFailure_refutes_first(t *testing.T) {
	returnOweFailure.Check(t, "Workflow.Faults.ReturnOweFailure.refutes_first")
}
func TestLean_Faults_ReturnOweFailure_refutes_from(t *testing.T) {
	returnOweFailure.Check(t, "Workflow.Faults.ReturnOweFailure.refutes_from")
}

var mergedEvent = leanlink.NewTheorems("../../lean", "Cores.Workflow.PullRequestMergeWitness",
	"Workflow.PullRequestMergeWitness.merged_event_enters_merge",
	"Workflow.PullRequestMergeWitness.merged_into_issue_base_enters_merge")

func TestLean_merged_event_enters_merge(t *testing.T) {
	mergedEvent.Check(t, "Workflow.PullRequestMergeWitness.merged_event_enters_merge")
}

func TestLean_merged_into_issue_base_enters_merge(t *testing.T) {
	mergedEvent.Check(t, "Workflow.PullRequestMergeWitness.merged_into_issue_base_enters_merge")
}
