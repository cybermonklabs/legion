//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var c5Settle = leanlink.NewTheorems("../../lean", "Cores.Workflow.C5",
	"Workflow.endOverRuns_pass", "Workflow.settle_start_only_ends", "Workflow.settle_start_leaves_nothing_owed",
	"Workflow.await_agent_opens_one_start", "Workflow.await_agent_held_changes_nothing", "Workflow.good_awaitAgent",
	"Workflow.good_settle", "Workflow.good_settleStart", "Workflow.Ok.endOverRuns", "Workflow.Ok.releaseHeldRetro",
	"Workflow.Ok.joinCarried", "Workflow.await_agent_coverage", "Workflow.await_agent_again_coverage",
	"Workflow.run_end_coverage", "Workflow.await_agent_opens_distinct",
	"Workflow.await_agent_opens_at_most_one_ungrouped", "Workflow.await_agent_opens_two_members_witness",
	"Workflow.await_agent_opens_one_ungrouped_control", "Workflow.await_agent_free_coverage")

func TestLean_endOverRuns_pass(t *testing.T) { c5Settle.Check(t, "Workflow.endOverRuns_pass") }
func TestLean_settle_start_only_ends(t *testing.T) {
	c5Settle.Check(t, "Workflow.settle_start_only_ends")
}
func TestLean_settle_start_leaves_nothing_owed(t *testing.T) {
	c5Settle.Check(t, "Workflow.settle_start_leaves_nothing_owed")
}
func TestLean_await_agent_opens_one_start(t *testing.T) {
	c5Settle.Check(t, "Workflow.await_agent_opens_one_start")
}
func TestLean_await_agent_held_changes_nothing(t *testing.T) {
	c5Settle.Check(t, "Workflow.await_agent_held_changes_nothing")
}
func TestLean_good_awaitAgent(t *testing.T)      { c5Settle.Check(t, "Workflow.good_awaitAgent") }
func TestLean_good_settle(t *testing.T)          { c5Settle.Check(t, "Workflow.good_settle") }
func TestLean_good_settleStart(t *testing.T)     { c5Settle.Check(t, "Workflow.good_settleStart") }
func TestLean_Ok_endOverRuns(t *testing.T)       { c5Settle.Check(t, "Workflow.Ok.endOverRuns") }
func TestLean_Ok_releaseHeldRetro(t *testing.T)  { c5Settle.Check(t, "Workflow.Ok.releaseHeldRetro") }
func TestLean_Ok_joinCarried(t *testing.T)       { c5Settle.Check(t, "Workflow.Ok.joinCarried") }
func TestLean_await_agent_coverage(t *testing.T) { c5Settle.Check(t, "Workflow.await_agent_coverage") }
func TestLean_await_agent_again_coverage(t *testing.T) {
	c5Settle.Check(t, "Workflow.await_agent_again_coverage")
}
func TestLean_run_end_coverage(t *testing.T) { c5Settle.Check(t, "Workflow.run_end_coverage") }
func TestLean_await_agent_opens_distinct(t *testing.T) {
	c5Settle.Check(t, "Workflow.await_agent_opens_distinct")
}
func TestLean_await_agent_opens_at_most_one_ungrouped(t *testing.T) {
	c5Settle.Check(t, "Workflow.await_agent_opens_at_most_one_ungrouped")
}
func TestLean_await_agent_opens_two_members_witness(t *testing.T) {
	c5Settle.Check(t, "Workflow.await_agent_opens_two_members_witness")
}
func TestLean_await_agent_opens_one_ungrouped_control(t *testing.T) {
	c5Settle.Check(t, "Workflow.await_agent_opens_one_ungrouped_control")
}
func TestLean_await_agent_free_coverage(t *testing.T) {
	c5Settle.Check(t, "Workflow.await_agent_free_coverage")
}

var startHandedOff = leanlink.NewTheorems("../../lean", "Cores.Workflow.StartHandedOff",
	"Workflow.StartHandedOff.free_starts", "Workflow.StartHandedOff.busy_waits",
	"Workflow.StartHandedOff.busy_twice_opens_one_wait", "Workflow.StartHandedOff.owed_not_checked_again",
	"Workflow.StartHandedOff.one_live_start", "Workflow.StartHandedOff.stored_claim_waits",
	"Workflow.StartHandedOff.line_claim_starts")

func TestLean_StartHandedOff_free_starts(t *testing.T) {
	startHandedOff.Check(t, "Workflow.StartHandedOff.free_starts")
}
func TestLean_StartHandedOff_busy_waits(t *testing.T) {
	startHandedOff.Check(t, "Workflow.StartHandedOff.busy_waits")
}
func TestLean_StartHandedOff_busy_twice_opens_one_wait(t *testing.T) {
	startHandedOff.Check(t, "Workflow.StartHandedOff.busy_twice_opens_one_wait")
}
func TestLean_StartHandedOff_owed_not_checked_again(t *testing.T) {
	startHandedOff.Check(t, "Workflow.StartHandedOff.owed_not_checked_again")
}
func TestLean_StartHandedOff_one_live_start(t *testing.T) {
	startHandedOff.Check(t, "Workflow.StartHandedOff.one_live_start")
}
func TestLean_StartHandedOff_stored_claim_waits(t *testing.T) {
	startHandedOff.Check(t, "Workflow.StartHandedOff.stored_claim_waits")
}
func TestLean_StartHandedOff_line_claim_starts(t *testing.T) {
	startHandedOff.Check(t, "Workflow.StartHandedOff.line_claim_starts")
}

var handGroupFacts = leanlink.NewTheorems("../../lean", "Cores.Workflow.HandGroupFacts",
	"Workflow.HandGroup.enterMember_accepting")

func TestLean_HandGroup_enterMember_accepting(t *testing.T) {
	handGroupFacts.Check(t, "Workflow.HandGroup.enterMember_accepting")
}

var startOneDecider = leanlink.NewTheorems("../../lean", "Cores.Workflow.StartOneDecider",
	"Workflow.no_double_start", "Workflow.no_double_start_alone", "Workflow.no_lost_start",
	"Workflow.owed_start_not_checked_again", "Workflow.owed_group_not_checked_again", "Workflow.owed_start_covers",
	"Workflow.HandGroupRetirementWitness.started_group_can_retire",
	"Workflow.HandGroupRetirementWitness.retiring_can_require_a_fresh_start",
	"Workflow.HandGroupRetirementWitness.held_owe_can_require_a_fresh_start",
	"Workflow.HandGroupRetirementWitness.current_runs_and_foreign_stale_control",
	"Workflow.HandGroupRetirementWitness.unheld_and_other_role_owe_control",
	"Workflow.await_agent_starts_at", "Workflow.old_no_double_start_refuted", "Workflow.old_no_lost_start_refuted",
	"Workflow.old_owed_start_not_checked_again_refuted", "Workflow.controls_by_theorem",
	"Workflow.S2Witness.double_start_witness", "Workflow.S2Witness.double_start_control",
	"Workflow.S2Witness.lost_start_witness", "Workflow.S2Witness.lost_start_control",
	"Workflow.S2Witness.owed_start_witness", "Workflow.S2Witness.owed_start_control")

func TestLean_no_double_start(t *testing.T) { startOneDecider.Check(t, "Workflow.no_double_start") }
func TestLean_no_double_start_alone(t *testing.T) {
	startOneDecider.Check(t, "Workflow.no_double_start_alone")
}
func TestLean_no_lost_start(t *testing.T) { startOneDecider.Check(t, "Workflow.no_lost_start") }
func TestLean_owed_start_not_checked_again(t *testing.T) {
	startOneDecider.Check(t, "Workflow.owed_start_not_checked_again")
}
func TestLean_owed_group_not_checked_again(t *testing.T) {
	startOneDecider.Check(t, "Workflow.owed_group_not_checked_again")
}
func TestLean_HandGroupRetirementWitness_started_group_can_retire(t *testing.T) {
	startOneDecider.Check(t, "Workflow.HandGroupRetirementWitness.started_group_can_retire")
}
func TestLean_HandGroupRetirementWitness_retiring_can_require_a_fresh_start(t *testing.T) {
	startOneDecider.Check(t, "Workflow.HandGroupRetirementWitness.retiring_can_require_a_fresh_start")
}
func TestLean_HandGroupRetirementWitness_held_owe_can_require_a_fresh_start(t *testing.T) {
	startOneDecider.Check(t, "Workflow.HandGroupRetirementWitness.held_owe_can_require_a_fresh_start")
}
func TestLean_HandGroupRetirementWitness_current_runs_and_foreign_stale_control(t *testing.T) {
	startOneDecider.Check(t, "Workflow.HandGroupRetirementWitness.current_runs_and_foreign_stale_control")
}
func TestLean_HandGroupRetirementWitness_unheld_and_other_role_owe_control(t *testing.T) {
	startOneDecider.Check(t, "Workflow.HandGroupRetirementWitness.unheld_and_other_role_owe_control")
}
func TestLean_owed_start_covers(t *testing.T) { startOneDecider.Check(t, "Workflow.owed_start_covers") }
func TestLean_await_agent_starts_at(t *testing.T) {
	startOneDecider.Check(t, "Workflow.await_agent_starts_at")
}
func TestLean_old_no_double_start_refuted(t *testing.T) {
	startOneDecider.Check(t, "Workflow.old_no_double_start_refuted")
}
func TestLean_old_no_lost_start_refuted(t *testing.T) {
	startOneDecider.Check(t, "Workflow.old_no_lost_start_refuted")
}
func TestLean_old_owed_start_not_checked_again_refuted(t *testing.T) {
	startOneDecider.Check(t, "Workflow.old_owed_start_not_checked_again_refuted")
}
func TestLean_controls_by_theorem(t *testing.T) {
	startOneDecider.Check(t, "Workflow.controls_by_theorem")
}
func TestLean_S2Witness_double_start_witness(t *testing.T) {
	startOneDecider.Check(t, "Workflow.S2Witness.double_start_witness")
}
func TestLean_S2Witness_double_start_control(t *testing.T) {
	startOneDecider.Check(t, "Workflow.S2Witness.double_start_control")
}
func TestLean_S2Witness_lost_start_witness(t *testing.T) {
	startOneDecider.Check(t, "Workflow.S2Witness.lost_start_witness")
}
func TestLean_S2Witness_lost_start_control(t *testing.T) {
	startOneDecider.Check(t, "Workflow.S2Witness.lost_start_control")
}
func TestLean_S2Witness_owed_start_witness(t *testing.T) {
	startOneDecider.Check(t, "Workflow.S2Witness.owed_start_witness")
}
func TestLean_S2Witness_owed_start_control(t *testing.T) {
	startOneDecider.Check(t, "Workflow.S2Witness.owed_start_control")
}

var startMemberNotLost = leanlink.NewTheorems("../../lean", "Cores.Workflow.StartMemberNotLost",
	"Workflow.no_lost_member_start", "Workflow.no_lost_start_covers", "Workflow.member_starts_only_refuted",
	"Workflow.S2Witness.member_accept_witness", "Workflow.S2Witness.member_accept_control")

func TestLean_no_lost_member_start(t *testing.T) {
	startMemberNotLost.Check(t, "Workflow.no_lost_member_start")
}
func TestLean_no_lost_start_covers(t *testing.T) {
	startMemberNotLost.Check(t, "Workflow.no_lost_start_covers")
}
func TestLean_member_starts_only_refuted(t *testing.T) {
	startMemberNotLost.Check(t, "Workflow.member_starts_only_refuted")
}
func TestLean_S2Witness_member_accept_witness(t *testing.T) {
	startMemberNotLost.Check(t, "Workflow.S2Witness.member_accept_witness")
}
func TestLean_S2Witness_member_accept_control(t *testing.T) {
	startMemberNotLost.Check(t, "Workflow.S2Witness.member_accept_control")
}

var startAgentExclusive = leanlink.NewTheorems("../../lean", "Cores.Workflow.StartAgentExclusive",
	"Workflow.handoff_decides_one_live_start", "Workflow.handoff_keeps_one_live_start", "Workflow.oneLiveStart_of",
	"Workflow.StartAgentRelease.wholeGroupOf_memberView", "Workflow.StartAgentRelease.groupAgentRunning_live_apart",
	"Workflow.EntryRowFrame.keeps",
	"Workflow.SnapshotFault.snapshot_with_y_holds", "Workflow.SnapshotFault.snapshot_with_y_by_theorem",
	"Workflow.SnapshotFault.snapshot_without_y_breaks", "Workflow.MergerHandOff.two_starts_owed",
	"Workflow.MergerHandOff.two_starts_by_theorem", "Workflow.MergerHandOff.owed_beside_live_start",
	"Workflow.snapshot_old_of", "Workflow.apart_iff_old", "Workflow.inv_old_of",
	"Workflow.invalidAgentWait_waits", "Workflow.liveTask_iff_old_of_ungrouped", "Workflow.handoff_answer_iff_of_ungrouped",
	"Workflow.liveTask_iff_before_reported_head_of_ungrouped",
	"Workflow.StartAgent.group_keeps", "Workflow.MemberWaitsOnOther.witness", "Workflow.MemberWaitsOnOther.control",
	"Workflow.HandGroup.OnlyMemberOccupants.find?_eq", "Workflow.HandGroup.OnlyMemberOccupants.pairwise",
	"Workflow.reserves_iff_at", "Workflow.RunningSnapshot.fwd", "Workflow.RunningSnapshot.rows",
	"Workflow.RunningSnapshot.stands", "Workflow.RunningSnapshot.owned",
	"Workflow.RunningSnapshot.members", "Workflow.RunningSnapshot.retroPlaces", "Workflow.RunningSnapshot.of_parts",
	"Workflow.liveKeyId_of_liveId", "Workflow.liveKeyId_iff_old",
	"Workflow.GroupHandoffAnswer.witness", "Workflow.GroupHandoffAnswer.control",
	"Workflow.GroupFirstWaits.witness", "Workflow.GroupFirstWaits.control",
	"Workflow.GroupStoredClaim.waits", "Workflow.GroupStoredClaim.control",
	"Workflow.GroupStoredClaim.old_inputs_rejected", "Workflow.GroupStoredClaim.idle_busy", "Workflow.GroupStoredClaim.idle_free",
	"Workflow.StrongHandoffPreservedSibling.witness", "Workflow.StrongHandoffPreservedSibling.control",
	"Workflow.GroupPreservationBoundary.intermediate_witness", "Workflow.GroupPreservationBoundary.intermediate_control",
	"Workflow.GroupPreservationBoundary.sibling_witness", "Workflow.GroupPreservationBoundary.sibling_control",
	"Workflow.GroupPreservationBoundary.completed_fold_witness", "Workflow.GroupPreservationBoundary.running_fold_control",
	"Workflow.GroupPreservationBoundary.preflight_prefix", "Workflow.GroupPreservationBoundary.preflight_control",
	"Workflow.GroupPreservationBoundary.retro_survives", "Workflow.GroupPreservationBoundary.retro_control",
	"Workflow.GroupPreservationBoundary.serial_hold_on_group", "Workflow.GroupPreservationBoundary.serial_hold_control")

func TestLean_handoff_decides_one_live_start(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.handoff_decides_one_live_start")
}
func TestLean_handoff_keeps_one_live_start(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.handoff_keeps_one_live_start")
}
func TestLean_wholeGroupOf_memberView(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.StartAgentRelease.wholeGroupOf_memberView")
}
func TestLean_groupAgentRunning_live_apart(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.StartAgentRelease.groupAgentRunning_live_apart")
}
func TestLean_oneLiveStart_of(t *testing.T) { startAgentExclusive.Check(t, "Workflow.oneLiveStart_of") }
func TestLean_EntryRowFrame_keeps(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.EntryRowFrame.keeps")
}
func TestLean_SnapshotFault_snapshot_with_y_holds(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.SnapshotFault.snapshot_with_y_holds")
}
func TestLean_SnapshotFault_snapshot_with_y_by_theorem(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.SnapshotFault.snapshot_with_y_by_theorem")
}
func TestLean_SnapshotFault_snapshot_without_y_breaks(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.SnapshotFault.snapshot_without_y_breaks")
}
func TestLean_MergerHandOff_two_starts_owed(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.MergerHandOff.two_starts_owed")
}
func TestLean_MergerHandOff_two_starts_by_theorem(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.MergerHandOff.two_starts_by_theorem")
}
func TestLean_MergerHandOff_owed_beside_live_start(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.MergerHandOff.owed_beside_live_start")
}
func TestLean_snapshot_old_of(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.snapshot_old_of")
}
func TestLean_apart_iff_old(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.apart_iff_old")
}
func TestLean_inv_old_of(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.inv_old_of")
}
func TestLean_invalidAgentWait_waits(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.invalidAgentWait_waits")
}
func TestLean_liveTask_iff_old_of_ungrouped(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.liveTask_iff_old_of_ungrouped")
}
func TestLean_liveTask_iff_before_reported_head_of_ungrouped(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.liveTask_iff_before_reported_head_of_ungrouped")
}
func TestLean_handoff_answer_iff_of_ungrouped(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.handoff_answer_iff_of_ungrouped")
}
func TestLean_StartAgent_group_keeps(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.StartAgent.group_keeps")
}
func TestLean_MemberWaitsOnOther_witness(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.MemberWaitsOnOther.witness")
}
func TestLean_MemberWaitsOnOther_control(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.MemberWaitsOnOther.control")
}
func TestLean_GroupHandoffAnswer_witness(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.GroupHandoffAnswer.witness")
}
func TestLean_GroupHandoffAnswer_control(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.GroupHandoffAnswer.control")
}
func TestLean_GroupFirstWaits_witness(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.GroupFirstWaits.witness")
}
func TestLean_GroupFirstWaits_control(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.GroupFirstWaits.control")
}
func TestLean_GroupStoredClaim_waits(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.GroupStoredClaim.waits")
}
func TestLean_GroupStoredClaim_control(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.GroupStoredClaim.control")
}
func TestLean_GroupStoredClaim_old_inputs_rejected(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.GroupStoredClaim.old_inputs_rejected")
}
func TestLean_GroupStoredClaim_idle_busy(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.GroupStoredClaim.idle_busy")
}
func TestLean_GroupStoredClaim_idle_free(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.GroupStoredClaim.idle_free")
}
func TestLean_StrongHandoffPreservedSibling_witness(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.StrongHandoffPreservedSibling.witness")
}
func TestLean_StrongHandoffPreservedSibling_control(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.StrongHandoffPreservedSibling.control")
}
func TestLean_GroupPreservationBoundary_intermediate_witness(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.GroupPreservationBoundary.intermediate_witness")
}
func TestLean_GroupPreservationBoundary_intermediate_control(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.GroupPreservationBoundary.intermediate_control")
}
func TestLean_GroupPreservationBoundary_sibling_witness(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.GroupPreservationBoundary.sibling_witness")
}
func TestLean_GroupPreservationBoundary_sibling_control(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.GroupPreservationBoundary.sibling_control")
}
func TestLean_GroupPreservationBoundary_completed_fold_witness(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.GroupPreservationBoundary.completed_fold_witness")
}
func TestLean_GroupPreservationBoundary_running_fold_control(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.GroupPreservationBoundary.running_fold_control")
}
func TestLean_GroupPreservationBoundary_preflight_prefix(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.GroupPreservationBoundary.preflight_prefix")
}
func TestLean_GroupPreservationBoundary_preflight_control(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.GroupPreservationBoundary.preflight_control")
}
func TestLean_GroupPreservationBoundary_retro_survives(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.GroupPreservationBoundary.retro_survives")
}
func TestLean_GroupPreservationBoundary_retro_control(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.GroupPreservationBoundary.retro_control")
}
func TestLean_GroupPreservationBoundary_serial_hold_on_group(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.GroupPreservationBoundary.serial_hold_on_group")
}
func TestLean_GroupPreservationBoundary_serial_hold_control(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.GroupPreservationBoundary.serial_hold_control")
}
func TestLean_OnlyMemberOccupants_find_eq(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.HandGroup.OnlyMemberOccupants.find?_eq")
}
func TestLean_OnlyMemberOccupants_pairwise(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.HandGroup.OnlyMemberOccupants.pairwise")
}
func TestLean_reserves_iff_at(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.reserves_iff_at")
}
func TestLean_RunningSnapshot_fwd(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.RunningSnapshot.fwd")
}
func TestLean_RunningSnapshot_rows(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.RunningSnapshot.rows")
}
func TestLean_RunningSnapshot_stands(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.RunningSnapshot.stands")
}
func TestLean_RunningSnapshot_owned(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.RunningSnapshot.owned")
}
func TestLean_RunningSnapshot_members(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.RunningSnapshot.members")
}
func TestLean_RunningSnapshot_retroPlaces(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.RunningSnapshot.retroPlaces")
}
func TestLean_RunningSnapshot_of_parts(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.RunningSnapshot.of_parts")
}
func TestLean_liveKeyId_of_liveId(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.liveKeyId_of_liveId")
}
func TestLean_liveKeyId_iff_old(t *testing.T) {
	startAgentExclusive.Check(t, "Workflow.liveKeyId_iff_old")
}

var startAgentStep = leanlink.NewTheorems("../../lean", "Cores.Workflow.StartAgentStep",
	"Workflow.snapshotWithout_lookup", "Workflow.snapshotWithout_valid", "Workflow.snapshotWithout_revivable",
	"Workflow.StartAgentStep.EntryFrame.rowFrame",
	"Workflow.StartAgentStep.EntryFrame.lookupSelf", "Workflow.StartAgentStep.entry_member_clauses",
	"Workflow.StartAgentStep.EntryFrame.retroPlaces", "Workflow.StartAgentStep.move_entry_retroPlaces_of",
	"Workflow.StartAgentStep.calm_keeps", "Workflow.StartAgentStep.calm_keeps_but", "Workflow.StartAgentStep.calm_keeps_but'",
	"Workflow.StartAgentStep.inactive_entry_member_clauses",
	"Workflow.StartAgentStep.entered_keeps",
	"Workflow.StartAgentStep.EntryAgents.trans", "Workflow.StartAgentStep.EntryAgents.of_memberOccupants",
	"Workflow.StartAgentStep.move_entry_keeps", "Workflow.StaleEntry.stale_entry_waiting_refused",
	"Workflow.StaleEntry.stale_entry_attestation_refused", "Workflow.StaleEntry.stale_entry_children_refused",
	"Workflow.StaleEntry.stale_entry_running_reowes",
	"Workflow.SiblingGuardPlant.witness", "Workflow.SiblingGuardPlant.control",
	"Workflow.LiveSiblingsDistinct.witness", "Workflow.LiveSiblingsDistinct.missing_member",
	"Workflow.StaleSoleOccupant.witness", "Workflow.StaleSoleOccupant.control",
	"Workflow.DeliveredSiblingAlias.witness", "Workflow.DeliveredSiblingAlias.control",
	"Workflow.StrongDeliveryRowProbe.witness", "Workflow.StrongDeliveryRowProbe.control",
	"Workflow.DeliveryWaitOwner.witness", "Workflow.DeliveryWaitOwner.control",
	"Workflow.MoveEntryWaitRowProbe.witness", "Workflow.MoveEntryWaitRowProbe.control",
	"Workflow.MoveEntryWaitRowProbe.solo_witness", "Workflow.MoveEntryWaitRowProbe.solo_control",
	"Workflow.ChildHeldHandoffProbe.witness", "Workflow.ChildHeldHandoffProbe.control",
	"Workflow.MoveEntryStateProbe.witness", "Workflow.MoveEntryStateProbe.control",
	"Workflow.MoveEntryStateProbe.unrelated_wait_witness", "Workflow.MoveEntryStateProbe.unrelated_wait_control",
	"Workflow.HandoffWaitOwnerPhaseProbe.witness", "Workflow.HandoffWaitOwnerPhaseProbe.control",
	"Workflow.OwnerRetroSettleProbe.witness", "Workflow.OwnerRetroSettleProbe.control",
	"Workflow.EntryLoadFactsProbe.owner_witness", "Workflow.EntryLoadFactsProbe.flag_witness", "Workflow.EntryLoadFactsProbe.control",
	"Workflow.EntryLoadFactsProbe.retro_owner_witness", "Workflow.EntryLoadFactsProbe.retro_flag_witness",
	"Workflow.EntryLoadFactsProbe.retro_control", "Workflow.EntryHoldMask.wait_case", "Workflow.EntryHoldMask.wait_control",
	"Workflow.EntryHoldMask.queue_case", "Workflow.EntryHoldMask.queue_control",
	"Workflow.EntryRetroPlaceBoundary.relabels_retro", "Workflow.EntryRetroPlaceBoundary.unchanged_line_control",
	"Workflow.EntryRetroPlaceBoundary.calm_relabels", "Workflow.EntryRetroPlaceBoundary.calm_control")

func TestLean_snapshotWithout_lookup(t *testing.T) {
	startAgentStep.Check(t, "Workflow.snapshotWithout_lookup")
}
func TestLean_snapshotWithout_valid(t *testing.T) {
	startAgentStep.Check(t, "Workflow.snapshotWithout_valid")
}
func TestLean_snapshotWithout_revivable(t *testing.T) {
	startAgentStep.Check(t, "Workflow.snapshotWithout_revivable")
}
func TestLean_StartAgentStep_EntryFrame_rowFrame(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StartAgentStep.EntryFrame.rowFrame")
}
func TestLean_StartAgentStep_EntryFrame_lookupSelf(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StartAgentStep.EntryFrame.lookupSelf")
}
func TestLean_StartAgentStep_EntryFrame_retroPlaces(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StartAgentStep.EntryFrame.retroPlaces")
}
func TestLean_StartAgentStep_entry_member_clauses(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StartAgentStep.entry_member_clauses")
}
func TestLean_StartAgentStep_inactive_entry_member_clauses(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StartAgentStep.inactive_entry_member_clauses")
}
func TestLean_StartAgentStep_entered_keeps(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StartAgentStep.entered_keeps")
}
func TestLean_StartAgentStep_move_entry_keeps(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StartAgentStep.move_entry_keeps")
}
func TestLean_StartAgentStep_move_entry_retroPlaces_of(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StartAgentStep.move_entry_retroPlaces_of")
}
func TestLean_StartAgentStep_calm_keeps(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StartAgentStep.calm_keeps")
}
func TestLean_StartAgentStep_calm_keeps_but(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StartAgentStep.calm_keeps_but")
}
func TestLean_StartAgentStep_calm_keeps_but_single(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StartAgentStep.calm_keeps_but'")
}
func TestLean_EntryAgents_trans(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StartAgentStep.EntryAgents.trans")
}
func TestLean_EntryAgents_of_memberOccupants(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StartAgentStep.EntryAgents.of_memberOccupants")
}
func TestLean_SiblingGuardPlant_witness(t *testing.T) {
	startAgentStep.Check(t, "Workflow.SiblingGuardPlant.witness")
}
func TestLean_SiblingGuardPlant_control(t *testing.T) {
	startAgentStep.Check(t, "Workflow.SiblingGuardPlant.control")
}
func TestLean_LiveSiblingsDistinct_witness(t *testing.T) {
	startAgentStep.Check(t, "Workflow.LiveSiblingsDistinct.witness")
}
func TestLean_LiveSiblingsDistinct_missing_member(t *testing.T) {
	startAgentStep.Check(t, "Workflow.LiveSiblingsDistinct.missing_member")
}
func TestLean_StaleSoleOccupant_witness(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StaleSoleOccupant.witness")
}
func TestLean_StaleSoleOccupant_control(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StaleSoleOccupant.control")
}
func TestLean_DeliveredSiblingAlias_witness(t *testing.T) {
	startAgentStep.Check(t, "Workflow.DeliveredSiblingAlias.witness")
}
func TestLean_DeliveredSiblingAlias_control(t *testing.T) {
	startAgentStep.Check(t, "Workflow.DeliveredSiblingAlias.control")
}
func TestLean_StrongDeliveryRowProbe_witness(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StrongDeliveryRowProbe.witness")
}
func TestLean_StrongDeliveryRowProbe_control(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StrongDeliveryRowProbe.control")
}
func TestLean_DeliveryWaitOwner_witness(t *testing.T) {
	startAgentStep.Check(t, "Workflow.DeliveryWaitOwner.witness")
}
func TestLean_DeliveryWaitOwner_control(t *testing.T) {
	startAgentStep.Check(t, "Workflow.DeliveryWaitOwner.control")
}
func TestLean_MoveEntryWaitRowProbe_witness(t *testing.T) {
	startAgentStep.Check(t, "Workflow.MoveEntryWaitRowProbe.witness")
}
func TestLean_MoveEntryWaitRowProbe_control(t *testing.T) {
	startAgentStep.Check(t, "Workflow.MoveEntryWaitRowProbe.control")
}
func TestLean_MoveEntryWaitRowProbe_solo_witness(t *testing.T) {
	startAgentStep.Check(t, "Workflow.MoveEntryWaitRowProbe.solo_witness")
}
func TestLean_MoveEntryWaitRowProbe_solo_control(t *testing.T) {
	startAgentStep.Check(t, "Workflow.MoveEntryWaitRowProbe.solo_control")
}
func TestLean_ChildHeldHandoffProbe_witness(t *testing.T) {
	startAgentStep.Check(t, "Workflow.ChildHeldHandoffProbe.witness")
}
func TestLean_ChildHeldHandoffProbe_control(t *testing.T) {
	startAgentStep.Check(t, "Workflow.ChildHeldHandoffProbe.control")
}
func TestLean_MoveEntryStateProbe_witness(t *testing.T) {
	startAgentStep.Check(t, "Workflow.MoveEntryStateProbe.witness")
}
func TestLean_MoveEntryStateProbe_control(t *testing.T) {
	startAgentStep.Check(t, "Workflow.MoveEntryStateProbe.control")
}
func TestLean_MoveEntryStateProbe_unrelated_wait_witness(t *testing.T) {
	startAgentStep.Check(t, "Workflow.MoveEntryStateProbe.unrelated_wait_witness")
}
func TestLean_MoveEntryStateProbe_unrelated_wait_control(t *testing.T) {
	startAgentStep.Check(t, "Workflow.MoveEntryStateProbe.unrelated_wait_control")
}
func TestLean_HandoffWaitOwnerPhaseProbe_witness(t *testing.T) {
	startAgentStep.Check(t, "Workflow.HandoffWaitOwnerPhaseProbe.witness")
}
func TestLean_HandoffWaitOwnerPhaseProbe_control(t *testing.T) {
	startAgentStep.Check(t, "Workflow.HandoffWaitOwnerPhaseProbe.control")
}
func TestLean_OwnerRetroSettleProbe_witness(t *testing.T) {
	startAgentStep.Check(t, "Workflow.OwnerRetroSettleProbe.witness")
}
func TestLean_OwnerRetroSettleProbe_control(t *testing.T) {
	startAgentStep.Check(t, "Workflow.OwnerRetroSettleProbe.control")
}
func TestLean_EntryLoadFactsProbe_owner_witness(t *testing.T) {
	startAgentStep.Check(t, "Workflow.EntryLoadFactsProbe.owner_witness")
}
func TestLean_EntryLoadFactsProbe_flag_witness(t *testing.T) {
	startAgentStep.Check(t, "Workflow.EntryLoadFactsProbe.flag_witness")
}
func TestLean_EntryLoadFactsProbe_control(t *testing.T) {
	startAgentStep.Check(t, "Workflow.EntryLoadFactsProbe.control")
}
func TestLean_EntryLoadFactsProbe_retro_owner_witness(t *testing.T) {
	startAgentStep.Check(t, "Workflow.EntryLoadFactsProbe.retro_owner_witness")
}
func TestLean_EntryLoadFactsProbe_retro_flag_witness(t *testing.T) {
	startAgentStep.Check(t, "Workflow.EntryLoadFactsProbe.retro_flag_witness")
}
func TestLean_EntryLoadFactsProbe_retro_control(t *testing.T) {
	startAgentStep.Check(t, "Workflow.EntryLoadFactsProbe.retro_control")
}
func TestLean_EntryHoldMask_wait_case(t *testing.T) {
	startAgentStep.Check(t, "Workflow.EntryHoldMask.wait_case")
}
func TestLean_EntryHoldMask_wait_control(t *testing.T) {
	startAgentStep.Check(t, "Workflow.EntryHoldMask.wait_control")
}
func TestLean_EntryHoldMask_queue_case(t *testing.T) {
	startAgentStep.Check(t, "Workflow.EntryHoldMask.queue_case")
}
func TestLean_EntryHoldMask_queue_control(t *testing.T) {
	startAgentStep.Check(t, "Workflow.EntryHoldMask.queue_control")
}
func TestLean_EntryRetroPlaceBoundary_relabels_retro(t *testing.T) {
	startAgentStep.Check(t, "Workflow.EntryRetroPlaceBoundary.relabels_retro")
}
func TestLean_EntryRetroPlaceBoundary_unchanged_line_control(t *testing.T) {
	startAgentStep.Check(t, "Workflow.EntryRetroPlaceBoundary.unchanged_line_control")
}
func TestLean_EntryRetroPlaceBoundary_calm_relabels(t *testing.T) {
	startAgentStep.Check(t, "Workflow.EntryRetroPlaceBoundary.calm_relabels")
}
func TestLean_EntryRetroPlaceBoundary_calm_control(t *testing.T) {
	startAgentStep.Check(t, "Workflow.EntryRetroPlaceBoundary.calm_control")
}
func TestLean_StaleEntry_stale_entry_waiting_refused(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StaleEntry.stale_entry_waiting_refused")
}
func TestLean_StaleEntry_stale_entry_attestation_refused(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StaleEntry.stale_entry_attestation_refused")
}
func TestLean_StaleEntry_stale_entry_children_refused(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StaleEntry.stale_entry_children_refused")
}
func TestLean_StaleEntry_stale_entry_running_reowes(t *testing.T) {
	startAgentStep.Check(t, "Workflow.StaleEntry.stale_entry_running_reowes")
}

var staleEntryReowes = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.StaleEntryReowes",
	"Workflow.Faults.StaleEntryReowes.fires", "Workflow.Faults.StaleEntryReowes.refutes",
	"Workflow.Faults.StaleEntryReowes.control")

func TestLean_Faults_StaleEntryReowes_fires(t *testing.T) {
	staleEntryReowes.Check(t, "Workflow.Faults.StaleEntryReowes.fires")
}
func TestLean_Faults_StaleEntryReowes_refutes(t *testing.T) {
	staleEntryReowes.Check(t, "Workflow.Faults.StaleEntryReowes.refutes")
}
func TestLean_Faults_StaleEntryReowes_control(t *testing.T) {
	staleEntryReowes.Check(t, "Workflow.Faults.StaleEntryReowes.control")
}

var staleAgentReservations = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.StaleAgentReservations",
	"Workflow.Faults.StaleAgentReservations.rejoin_refutes", "Workflow.Faults.StaleAgentReservations.rejoin_control",
	"Workflow.Faults.StaleAgentReservations.member_wait_refutes", "Workflow.Faults.StaleAgentReservations.member_wait_control",
	"Workflow.Faults.StaleAgentReservations.actual_rejoin_removes_occupants",
	"Workflow.Faults.StaleAgentReservations.actual_rejoin_waits_for_verifying",
	"Workflow.Faults.StaleAgentReservations.verifying_defers_rejoin",
	"Workflow.Faults.StaleAgentReservations.verifying_deferral_control",
	"Workflow.Faults.StaleAgentReservations.already_verifying_wait_control",
	"Workflow.Faults.StaleAgentReservations.transition_and_plant", "Workflow.Progress.readyJoin_has_no_occupant")

func TestLean_Faults_StaleAgentReservations_rejoin_refutes(t *testing.T) {
	staleAgentReservations.Check(t, "Workflow.Faults.StaleAgentReservations.rejoin_refutes")
}
func TestLean_Faults_StaleAgentReservations_rejoin_control(t *testing.T) {
	staleAgentReservations.Check(t, "Workflow.Faults.StaleAgentReservations.rejoin_control")
}
func TestLean_Faults_StaleAgentReservations_member_wait_refutes(t *testing.T) {
	staleAgentReservations.Check(t, "Workflow.Faults.StaleAgentReservations.member_wait_refutes")
}
func TestLean_Faults_StaleAgentReservations_member_wait_control(t *testing.T) {
	staleAgentReservations.Check(t, "Workflow.Faults.StaleAgentReservations.member_wait_control")
}
func TestLean_Faults_StaleAgentReservations_actual_rejoin_removes_occupants(t *testing.T) {
	staleAgentReservations.Check(t, "Workflow.Faults.StaleAgentReservations.actual_rejoin_removes_occupants")
}
func TestLean_Faults_StaleAgentReservations_actual_rejoin_waits_for_verifying(t *testing.T) {
	staleAgentReservations.Check(t, "Workflow.Faults.StaleAgentReservations.actual_rejoin_waits_for_verifying")
}
func TestLean_Faults_StaleAgentReservations_verifying_defers_rejoin(t *testing.T) {
	staleAgentReservations.Check(t, "Workflow.Faults.StaleAgentReservations.verifying_defers_rejoin")
}
func TestLean_Faults_StaleAgentReservations_verifying_deferral_control(t *testing.T) {
	staleAgentReservations.Check(t, "Workflow.Faults.StaleAgentReservations.verifying_deferral_control")
}
func TestLean_Faults_StaleAgentReservations_already_verifying_wait_control(t *testing.T) {
	staleAgentReservations.Check(t, "Workflow.Faults.StaleAgentReservations.already_verifying_wait_control")
}
func TestLean_Faults_StaleAgentReservations_transition_and_plant(t *testing.T) {
	staleAgentReservations.Check(t, "Workflow.Faults.StaleAgentReservations.transition_and_plant")
}
func TestLean_Progress_readyJoin_has_no_occupant(t *testing.T) {
	staleAgentReservations.Check(t, "Workflow.Progress.readyJoin_has_no_occupant")
}

var startAlwaysWaits = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.StartAlwaysWaits",
	"Workflow.Faults.StartAlwaysWaits.fires", "Workflow.Faults.StartAlwaysWaits.control",
	"Workflow.Faults.StartAlwaysWaits.refutes")

func TestLean_Faults_StartAlwaysWaits_fires(t *testing.T) {
	startAlwaysWaits.Check(t, "Workflow.Faults.StartAlwaysWaits.fires")
}
func TestLean_Faults_StartAlwaysWaits_control(t *testing.T) {
	startAlwaysWaits.Check(t, "Workflow.Faults.StartAlwaysWaits.control")
}
func TestLean_Faults_StartAlwaysWaits_refutes(t *testing.T) {
	startAlwaysWaits.Check(t, "Workflow.Faults.StartAlwaysWaits.refutes")
}

var startWhileBusy = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.StartWhileBusy",
	"Workflow.Faults.StartWhileBusy.fires", "Workflow.Faults.StartWhileBusy.control",
	"Workflow.Faults.StartWhileBusy.refutes")

func TestLean_Faults_StartWhileBusy_fires(t *testing.T) {
	startWhileBusy.Check(t, "Workflow.Faults.StartWhileBusy.fires")
}
func TestLean_Faults_StartWhileBusy_control(t *testing.T) {
	startWhileBusy.Check(t, "Workflow.Faults.StartWhileBusy.control")
}
func TestLean_Faults_StartWhileBusy_refutes(t *testing.T) {
	startWhileBusy.Check(t, "Workflow.Faults.StartWhileBusy.refutes")
}

var settleRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.SettleRules",
	"Workflow.settle_start_runs_end", "Workflow.settle_start_no_other_pass", "Workflow.settle_start_coverage",
	"Workflow.settle_start_gen0_coverage", "Workflow.SettleRules.runsEnded_endOverRuns", "Workflow.SettleRules.runOver_iff")

func TestLean_settle_start_runs_end(t *testing.T) {
	settleRules.Check(t, "Workflow.settle_start_runs_end")
}
func TestLean_settle_start_no_other_pass(t *testing.T) {
	settleRules.Check(t, "Workflow.settle_start_no_other_pass")
}
func TestLean_settle_start_coverage(t *testing.T) {
	settleRules.Check(t, "Workflow.settle_start_coverage")
}
func TestLean_settle_start_gen0_coverage(t *testing.T) {
	settleRules.Check(t, "Workflow.settle_start_gen0_coverage")
}
func TestLean_SettleRules_runsEnded_endOverRuns(t *testing.T) {
	settleRules.Check(t, "Workflow.SettleRules.runsEnded_endOverRuns")
}
func TestLean_SettleRules_runOver_iff(t *testing.T) {
	settleRules.Check(t, "Workflow.SettleRules.runOver_iff")
}

var settlePasses = leanlink.NewTheorems("../../lean", "Cores.Workflow.SettlePasses",
	"Workflow.settle_passes", "Workflow.settle_passes_coverage")

func TestLean_settle_passes(t *testing.T) { settlePasses.Check(t, "Workflow.settle_passes") }
func TestLean_settle_passes_coverage(t *testing.T) {
	settlePasses.Check(t, "Workflow.settle_passes_coverage")
}

var settleKeptWitnesses = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.SettleKept",
	"Workflow.Witnesses.SettleKept.entry_witness", "Workflow.Witnesses.SettleKept.entry_control",
	"Workflow.Witnesses.SettleKept.settle_witness", "Workflow.Witnesses.SettleKept.settle_control",
	"Workflow.Witnesses.SettleKept.prior_entry", "Workflow.Witnesses.SettleKept.prior_settle")

func TestLean_SettleKept_entry_witness(t *testing.T) {
	settleKeptWitnesses.Check(t, "Workflow.Witnesses.SettleKept.entry_witness")
}

func TestLean_SettleKept_entry_control(t *testing.T) {
	settleKeptWitnesses.Check(t, "Workflow.Witnesses.SettleKept.entry_control")
}

func TestLean_SettleKept_settle_witness(t *testing.T) {
	settleKeptWitnesses.Check(t, "Workflow.Witnesses.SettleKept.settle_witness")
}

func TestLean_SettleKept_settle_control(t *testing.T) {
	settleKeptWitnesses.Check(t, "Workflow.Witnesses.SettleKept.settle_control")
}

func TestLean_SettleKept_prior_entry(t *testing.T) {
	settleKeptWitnesses.Check(t, "Workflow.Witnesses.SettleKept.prior_entry")
}

func TestLean_SettleKept_prior_settle(t *testing.T) {
	settleKeptWitnesses.Check(t, "Workflow.Witnesses.SettleKept.prior_settle")
}

var settleStartOpens = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.SettleStartOpens",
	"Workflow.Faults.SettleStartOpens.refutes", "Workflow.Faults.SettleStartOpens.unchanged")

func TestLean_Faults_SettleStartOpens_refutes(t *testing.T) {
	settleStartOpens.Check(t, "Workflow.Faults.SettleStartOpens.refutes")
}
func TestLean_Faults_SettleStartOpens_unchanged(t *testing.T) {
	settleStartOpens.Check(t, "Workflow.Faults.SettleStartOpens.unchanged")
}

var runEndLeavesOwed = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RunEndLeavesOwed",
	"Workflow.Faults.RunEndLeavesOwed.refutes", "Workflow.Faults.RunEndLeavesOwed.unchanged")

func TestLean_Faults_RunEndLeavesOwed_refutes(t *testing.T) {
	runEndLeavesOwed.Check(t, "Workflow.Faults.RunEndLeavesOwed.refutes")
}
func TestLean_Faults_RunEndLeavesOwed_unchanged(t *testing.T) {
	runEndLeavesOwed.Check(t, "Workflow.Faults.RunEndLeavesOwed.unchanged")
}

var awaitAgentAgain = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.AwaitAgentAgain",
	"Workflow.Faults.AwaitAgentAgain.refutes", "Workflow.Faults.AwaitAgentAgain.unchanged")

func TestLean_Faults_AwaitAgentAgain_refutes(t *testing.T) {
	awaitAgentAgain.Check(t, "Workflow.Faults.AwaitAgentAgain.refutes")
}
func TestLean_Faults_AwaitAgentAgain_unchanged(t *testing.T) {
	awaitAgentAgain.Check(t, "Workflow.Faults.AwaitAgentAgain.unchanged")
}

var settleStartRetro = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.SettleStartRetro",
	"Workflow.Faults.SettleStartRetro.refutes")

func TestLean_Faults_SettleStartRetro_refutes(t *testing.T) {
	settleStartRetro.Check(t, "Workflow.Faults.SettleStartRetro.refutes")
}

var runEndOwnEnds = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RunEndOwnEnds",
	"Workflow.Faults.RunEndOwnEnds.refutes")

func TestLean_Faults_RunEndOwnEnds_refutes(t *testing.T) {
	runEndOwnEnds.Check(t, "Workflow.Faults.RunEndOwnEnds.refutes")
}

var settleReleaseFirst = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.SettleReleaseFirst",
	"Workflow.Faults.SettleReleaseFirst.refutes")

func TestLean_Faults_SettleReleaseFirst_refutes(t *testing.T) {
	settleReleaseFirst.Check(t, "Workflow.Faults.SettleReleaseFirst.refutes")
}

var c5SettleRunEnd = leanlink.NewTheorems("../../lean", "Cores.Workflow.C5Settle",
	"Workflow.settle_run_end_owes", "Workflow.settle_run_end_coverage", "Workflow.AddsOwes.settleAttestations",
	"Workflow.AddsOwes.releaseHeldRetro", "Workflow.AddsOwes.joinCarried")

func TestLean_settle_run_end_owes(t *testing.T) {
	c5SettleRunEnd.Check(t, "Workflow.settle_run_end_owes")
}
func TestLean_settle_run_end_coverage(t *testing.T) {
	c5SettleRunEnd.Check(t, "Workflow.settle_run_end_coverage")
}
func TestLean_AddsOwes_settleAttestations(t *testing.T) {
	c5SettleRunEnd.Check(t, "Workflow.AddsOwes.settleAttestations")
}
func TestLean_AddsOwes_releaseHeldRetro(t *testing.T) {
	c5SettleRunEnd.Check(t, "Workflow.AddsOwes.releaseHeldRetro")
}
func TestLean_AddsOwes_joinCarried(t *testing.T) {
	c5SettleRunEnd.Check(t, "Workflow.AddsOwes.joinCarried")
}

var releaseKeepsOwed = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReleaseKeepsOwed",
	"Workflow.Faults.ReleaseKeepsOwed.refutes", "Workflow.Faults.ReleaseKeepsOwed.unchanged")

func TestLean_Faults_ReleaseKeepsOwed_refutes(t *testing.T) {
	releaseKeepsOwed.Check(t, "Workflow.Faults.ReleaseKeepsOwed.refutes")
}
func TestLean_Faults_ReleaseKeepsOwed_unchanged(t *testing.T) {
	releaseKeepsOwed.Check(t, "Workflow.Faults.ReleaseKeepsOwed.unchanged")
}

var awaitAgentRepeat = leanlink.NewTheorems("../../lean", "Cores.Workflow.AwaitAgentRepeat",
	"Workflow.await_agent_again_changes_nothing", "Workflow.await_agent_again_takes_at_episode0",
	"Workflow.await_agent_twice_coverage",
	"Workflow.GroupEpisode0.witness", "Workflow.GroupEpisode0.control",
	"Workflow.SerialTakenReplay.taken_replay_witness", "Workflow.SerialTakenReplay.taken_replay_control",
	"Workflow.GroupIdsBelow.witness", "Workflow.GroupIdsBelow.control",
	"Workflow.HandoffPreflightReplay.wrap_witness", "Workflow.HandoffPreflightReplay.wrap_control",
	"Workflow.GroupAcceptanceReplay.witness", "Workflow.GroupAcceptanceReplay.control",
	"Workflow.GroupAcceptanceReplay.ordered_control",
	"Workflow.StaleMemberMootProbe.witness", "Workflow.StaleMemberMootProbe.control",
	"Workflow.StaleMemberMootProbe.foreign_withdrawals_remain",
	"Workflow.AwaitAgentRepeat.answers_at_of_ungrouped", "Workflow.AwaitAgentRepeat.awaitAgent_cases_of_ungrouped",
	"Workflow.AwaitAgentRepeat.handGroup_tasks", "Workflow.AwaitAgentRepeat.awaitAgent_group",
	"Workflow.AwaitAgentRepeat.awaitAgent_refuses_join_wait",
	"Workflow.JoinWaitHandoff.group_refusal", "Workflow.JoinWaitHandoff.solo_refusal", "Workflow.JoinWaitHandoff.idle_control",
	"Workflow.AwaitAgentRepeat.putRun_ordered", "Workflow.AwaitAgentRepeat.handGroup_answers",
	"Workflow.AwaitAgentRepeat.handGroup_mint_bound")

func TestLean_await_agent_again_changes_nothing(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.await_agent_again_changes_nothing")
}
func TestLean_await_agent_again_takes_at_episode0(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.await_agent_again_takes_at_episode0")
}
func TestLean_await_agent_twice_coverage(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.await_agent_twice_coverage")
}
func TestLean_GroupEpisode0_witness(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.GroupEpisode0.witness")
}
func TestLean_GroupEpisode0_control(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.GroupEpisode0.control")
}
func TestLean_SerialTakenReplay_taken_replay_witness(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.SerialTakenReplay.taken_replay_witness")
}
func TestLean_SerialTakenReplay_taken_replay_control(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.SerialTakenReplay.taken_replay_control")
}
func TestLean_GroupIdsBelow_witness(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.GroupIdsBelow.witness")
}
func TestLean_GroupIdsBelow_control(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.GroupIdsBelow.control")
}
func TestLean_HandoffPreflightReplay_wrap_witness(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.HandoffPreflightReplay.wrap_witness")
}
func TestLean_HandoffPreflightReplay_wrap_control(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.HandoffPreflightReplay.wrap_control")
}
func TestLean_GroupAcceptanceReplay_witness(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.GroupAcceptanceReplay.witness")
}
func TestLean_GroupAcceptanceReplay_control(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.GroupAcceptanceReplay.control")
}
func TestLean_GroupAcceptanceReplay_ordered_control(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.GroupAcceptanceReplay.ordered_control")
}
func TestLean_StaleMemberMootProbe_witness(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.StaleMemberMootProbe.witness")
}
func TestLean_StaleMemberMootProbe_control(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.StaleMemberMootProbe.control")
}
func TestLean_StaleMemberMootProbe_foreign_withdrawals_remain(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.StaleMemberMootProbe.foreign_withdrawals_remain")
}
func TestLean_AwaitAgentRepeat_answers_at_of_ungrouped(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.AwaitAgentRepeat.answers_at_of_ungrouped")
}
func TestLean_AwaitAgentRepeat_awaitAgent_cases_of_ungrouped(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.AwaitAgentRepeat.awaitAgent_cases_of_ungrouped")
}
func TestLean_AwaitAgentRepeat_handGroup_tasks(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.AwaitAgentRepeat.handGroup_tasks")
}
func TestLean_AwaitAgentRepeat_awaitAgent_group(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.AwaitAgentRepeat.awaitAgent_group")
}
func TestLean_AwaitAgentRepeat_awaitAgent_refuses_join_wait(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.AwaitAgentRepeat.awaitAgent_refuses_join_wait")
}
func TestLean_JoinWaitHandoff_group_refusal(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.JoinWaitHandoff.group_refusal")
}
func TestLean_JoinWaitHandoff_solo_refusal(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.JoinWaitHandoff.solo_refusal")
}
func TestLean_JoinWaitHandoff_idle_control(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.JoinWaitHandoff.idle_control")
}
func TestLean_AwaitAgentRepeat_putRun_ordered(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.AwaitAgentRepeat.putRun_ordered")
}
func TestLean_AwaitAgentRepeat_handGroup_answers(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.AwaitAgentRepeat.handGroup_answers")
}
func TestLean_AwaitAgentRepeat_handGroup_mint_bound(t *testing.T) {
	awaitAgentRepeat.Check(t, "Workflow.AwaitAgentRepeat.handGroup_mint_bound")
}

var awaitAgentRetakes = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.AwaitAgentRetakes",
	"Workflow.Faults.AwaitAgentRetakes.refutes")

func TestLean_Faults_AwaitAgentRetakes_refutes(t *testing.T) {
	awaitAgentRetakes.Check(t, "Workflow.Faults.AwaitAgentRetakes.refutes")
}

var settleAttest = leanlink.NewTheorems("../../lean", "Cores.Workflow.SettleAttest",
	"Workflow.settle_moves", "Workflow.settle_moves_rule_coverage", "Workflow.SettleAttest.settle_chain",
	"Workflow.SettleAttest.chain_left", "Workflow.SettleAttest.gateOpensAt_iff", "Workflow.SettleAttest.moveOn_other",
	"Workflow.SettleAttest.before_first_step_not_rejoined", "Workflow.SettleAttest.step_before_first_step",
	"Workflow.SettleAttest.settleAt_no_take", "Workflow.SettleAttest.settleAttestations_no_take",
	"Workflow.SettleAttest.finishAttested_group", "Workflow.SettleAttest.settlePass_no_take",
	"Workflow.SettleAttest.MemberMoveTrace.witness", "Workflow.SettleAttest.MemberMoveTrace.control",
	"Workflow.SettleAttest.MemberMoveTrace.group_distinguishes", "Workflow.SettleAttest.MemberMoveTrace.carry_distinguishes")

func TestLean_SettleAttest_settle_chain(t *testing.T) {
	settleAttest.Check(t, "Workflow.SettleAttest.settle_chain")
}
func TestLean_SettleAttest_chain_left(t *testing.T) {
	settleAttest.Check(t, "Workflow.SettleAttest.chain_left")
}
func TestLean_SettleAttest_gateOpensAt_iff(t *testing.T) {
	settleAttest.Check(t, "Workflow.SettleAttest.gateOpensAt_iff")
}
func TestLean_SettleAttest_moveOn_other(t *testing.T) {
	settleAttest.Check(t, "Workflow.SettleAttest.moveOn_other")
}
func TestLean_SettleAttest_before_first_step_not_rejoined(t *testing.T) {
	settleAttest.Check(t, "Workflow.SettleAttest.before_first_step_not_rejoined")
}
func TestLean_SettleAttest_step_before_first_step(t *testing.T) {
	settleAttest.Check(t, "Workflow.SettleAttest.step_before_first_step")
}

func TestLean_SettleAttest_finishAttested_group(t *testing.T) {
	settleAttest.Check(t, "Workflow.SettleAttest.finishAttested_group")
}

func TestLean_SettleAttest_settlePass_no_take(t *testing.T) {
	settleAttest.Check(t, "Workflow.SettleAttest.settlePass_no_take")
}

var firstStartRejoin = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.FirstStartRejoin",
	"Workflow.Faults.FirstStartRejoin.waits", "Workflow.Faults.FirstStartRejoin.refutes",
	"Workflow.Faults.FirstStartRejoin.control")

func TestLean_Faults_FirstStartRejoin_waits(t *testing.T) {
	firstStartRejoin.Check(t, "Workflow.Faults.FirstStartRejoin.waits")
}
func TestLean_Faults_FirstStartRejoin_refutes(t *testing.T) {
	firstStartRejoin.Check(t, "Workflow.Faults.FirstStartRejoin.refutes")
}
func TestLean_Faults_FirstStartRejoin_control(t *testing.T) {
	firstStartRejoin.Check(t, "Workflow.Faults.FirstStartRejoin.control")
}

// LEGION's ruling of 2026-12-19 11:30:16Z, option (a) (ClassifyJoinWait's case (iii)): once its inputs pass again, the
// settle rejoins, its join carried, a task that implements nothing and waits for attestation before its first join.
var firstJoinRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.FirstJoinRules",
	"Workflow.FirstJoinRules.unjoined_in", "Workflow.FirstJoinRules.fj_rejoins",
	"Workflow.FirstJoinRules.fj_settle_rejoins", "Workflow.FirstJoinRules.joined_waits",
	"Workflow.FirstJoinRules.ran_waits", "Workflow.FirstJoinRules.not_ready_waits",
	"Workflow.FirstJoinRules.unguarded_refuted", "Workflow.FirstJoinRules.unguarded_control")

var faultsFirstJoinStalls = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.FirstJoinStalls",
	"Workflow.Faults.FirstJoinStalls.plant_fixed", "Workflow.Faults.FirstJoinStalls.never_rejoined",
	"Workflow.Faults.FirstJoinStalls.refutes", "Workflow.Faults.FirstJoinStalls.control")

func TestLean_FirstJoinRules_unjoined_in(t *testing.T) {
	firstJoinRules.Check(t, "Workflow.FirstJoinRules.unjoined_in")
}
func TestLean_FirstJoinRules_fj_rejoins(t *testing.T) {
	firstJoinRules.Check(t, "Workflow.FirstJoinRules.fj_rejoins")
}
func TestLean_FirstJoinRules_fj_settle_rejoins(t *testing.T) {
	firstJoinRules.Check(t, "Workflow.FirstJoinRules.fj_settle_rejoins")
}
func TestLean_FirstJoinRules_joined_waits(t *testing.T) {
	firstJoinRules.Check(t, "Workflow.FirstJoinRules.joined_waits")
}
func TestLean_FirstJoinRules_ran_waits(t *testing.T) {
	firstJoinRules.Check(t, "Workflow.FirstJoinRules.ran_waits")
}
func TestLean_FirstJoinRules_not_ready_waits(t *testing.T) {
	firstJoinRules.Check(t, "Workflow.FirstJoinRules.not_ready_waits")
}
func TestLean_FirstJoinRules_unguarded_refuted(t *testing.T) {
	firstJoinRules.Check(t, "Workflow.FirstJoinRules.unguarded_refuted")
}
func TestLean_FirstJoinRules_unguarded_control(t *testing.T) {
	firstJoinRules.Check(t, "Workflow.FirstJoinRules.unguarded_control")
}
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

func TestLean_settle_moves(t *testing.T) { settleAttest.Check(t, "Workflow.settle_moves") }
func TestLean_settle_moves_rule_coverage(t *testing.T) {
	settleAttest.Check(t, "Workflow.settle_moves_rule_coverage")
}

func TestLean_endGroupEntryRuns_mints(t *testing.T) {
	settleAttest.Check(t, "Workflow.SettleAttest.endGroupEntryRuns_mints")
}

func TestLean_SettleAttest_settleAt_no_take(t *testing.T) {
	settleAttest.Check(t, "Workflow.SettleAttest.settleAt_no_take")
}

func TestLean_SettleAttest_settleAttestations_no_take(t *testing.T) {
	settleAttest.Check(t, "Workflow.SettleAttest.settleAttestations_no_take")
}

func TestLean_SettleAttest_MemberMoveTrace_witness(t *testing.T) {
	settleAttest.Check(t, "Workflow.SettleAttest.MemberMoveTrace.witness")
}

func TestLean_SettleAttest_MemberMoveTrace_control(t *testing.T) {
	settleAttest.Check(t, "Workflow.SettleAttest.MemberMoveTrace.control")
}

func TestLean_SettleAttest_MemberMoveTrace_group_distinguishes(t *testing.T) {
	settleAttest.Check(t, "Workflow.SettleAttest.MemberMoveTrace.group_distinguishes")
}

func TestLean_SettleAttest_MemberMoveTrace_carry_distinguishes(t *testing.T) {
	settleAttest.Check(t, "Workflow.SettleAttest.MemberMoveTrace.carry_distinguishes")
}

var settlePassesIdentity = leanlink.NewTheorems("../../lean", "Cores.Workflow.SettlePasses",
	"Workflow.SettlePasses.identity_does_not_settle")

func TestLean_SettlePasses_identity_does_not_settle(t *testing.T) {
	settlePassesIdentity.Check(t, "Workflow.SettlePasses.identity_does_not_settle")
}

var settleLeavesComplete = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.SettleLeavesComplete",
	"Workflow.Faults.SettleLeavesComplete.refutes")

func TestLean_Faults_SettleLeavesComplete_refutes(t *testing.T) {
	settleLeavesComplete.Check(t, "Workflow.Faults.SettleLeavesComplete.refutes")
}

var settleGateFaults = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.SettleGateFaults",
	"Workflow.Faults.SettleGateFaults.holdsOpen_refuted", "Workflow.Faults.SettleGateFaults.ignoresGate_refuted",
	"Workflow.Faults.SettleGateFaults.endsInPlace_refuted")

func TestLean_Faults_SettleGateFaults_holdsOpen_refuted(t *testing.T) {
	settleGateFaults.Check(t, "Workflow.Faults.SettleGateFaults.holdsOpen_refuted")
}
func TestLean_Faults_SettleGateFaults_ignoresGate_refuted(t *testing.T) {
	settleGateFaults.Check(t, "Workflow.Faults.SettleGateFaults.ignoresGate_refuted")
}
func TestLean_Faults_SettleGateFaults_endsInPlace_refuted(t *testing.T) {
	settleGateFaults.Check(t, "Workflow.Faults.SettleGateFaults.endsInPlace_refuted")
}

var stationaryMove = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.StationaryMove",
	"ReviewStationaryMove.stationary_is_not_a_settle",
	"ReviewStationaryMove.actual_move_changes_task_but_admitted_output_does_not")

func TestLean_ReviewStationaryMove_stationary_is_not_a_settle(t *testing.T) {
	stationaryMove.Check(t, "ReviewStationaryMove.stationary_is_not_a_settle")
}
func TestLean_ReviewStationaryMove_actual_move_changes_task(t *testing.T) {
	stationaryMove.Check(t, "ReviewStationaryMove.actual_move_changes_task_but_admitted_output_does_not")
}

var proofsSettleFrame = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProofsSettle",
	"Workflow.settle_moves_frame")

func TestLean_settle_moves_frame(t *testing.T) {
	proofsSettleFrame.Check(t, "Workflow.settle_moves_frame")
}

var roundRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.RoundRules",
	"Workflow.RoundRules.reviewRound_rule", "Workflow.RoundRules.pullRound_rule",
	"Workflow.RoundRules.mergeOutcomeOf_eq", "Workflow.RoundRules.drafts_decide_nothing",
	"Workflow.RoundRules.drafts_alone_judge_nothing", "Workflow.RoundRules.round_names_a_member")

func TestLean_RoundRules_reviewRound_rule(t *testing.T) {
	roundRules.Check(t, "Workflow.RoundRules.reviewRound_rule")
}
func TestLean_RoundRules_pullRound_rule(t *testing.T) {
	roundRules.Check(t, "Workflow.RoundRules.pullRound_rule")
}
func TestLean_RoundRules_mergeOutcomeOf_eq(t *testing.T) {
	roundRules.Check(t, "Workflow.RoundRules.mergeOutcomeOf_eq")
}
func TestLean_RoundRules_drafts_decide_nothing(t *testing.T) {
	roundRules.Check(t, "Workflow.RoundRules.drafts_decide_nothing")
}
func TestLean_RoundRules_drafts_alone_judge_nothing(t *testing.T) {
	roundRules.Check(t, "Workflow.RoundRules.drafts_alone_judge_nothing")
}
func TestLean_RoundRules_round_names_a_member(t *testing.T) {
	roundRules.Check(t, "Workflow.RoundRules.round_names_a_member")
}

var attestRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.AttestRules",
	"Workflow.AttestRules.attestationOf_code", "Workflow.AttestRules.report_rule",
	"Workflow.AttestRules.report_names")

func TestLean_AttestRules_attestationOf_code(t *testing.T) {
	attestRules.Check(t, "Workflow.AttestRules.attestationOf_code")
}
func TestLean_AttestRules_report_rule(t *testing.T) {
	attestRules.Check(t, "Workflow.AttestRules.report_rule")
}
func TestLean_AttestRules_report_names(t *testing.T) {
	attestRules.Check(t, "Workflow.AttestRules.report_names")
}

var proofsBaseAttest = leanlink.NewTheorems("../../lean", "Cores.Workflow.ProofsBase",
	"Workflow.attestationRefused_copy")

func TestLean_attestationRefused_copy(t *testing.T) {
	proofsBaseAttest.Check(t, "Workflow.attestationRefused_copy")
}

var attestNamesOnly = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.AttestNamesOnly",
	"Workflow.Faults.AttestNamesOnly.refutes", "Workflow.Faults.AttestNamesOnly.controls")

func TestLean_Faults_AttestNamesOnly_refutes(t *testing.T) {
	attestNamesOnly.Check(t, "Workflow.Faults.AttestNamesOnly.refutes")
}
func TestLean_Faults_AttestNamesOnly_controls(t *testing.T) {
	attestNamesOnly.Check(t, "Workflow.Faults.AttestNamesOnly.controls")
}

var roundStuckOpened = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RoundStuckOpened",
	"Workflow.Faults.RoundStuckOpened.refutes", "Workflow.Faults.RoundStuckOpened.controls")

func TestLean_Faults_RoundStuckOpened_refutes(t *testing.T) {
	roundStuckOpened.Check(t, "Workflow.Faults.RoundStuckOpened.refutes")
}
func TestLean_Faults_RoundStuckOpened_controls(t *testing.T) {
	roundStuckOpened.Check(t, "Workflow.Faults.RoundStuckOpened.controls")
}

var witnessesDraftLinked = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.DraftLinked",
	"Workflow.Witnesses.DraftLinked.no_linked_moves", "Workflow.Witnesses.DraftLinked.draft_linked_moves",
	"Workflow.Witnesses.DraftLinked.ready_linked_stuck")

func TestLean_Witnesses_DraftLinked_no_linked_moves(t *testing.T) {
	witnessesDraftLinked.Check(t, "Workflow.Witnesses.DraftLinked.no_linked_moves")
}
func TestLean_Witnesses_DraftLinked_draft_linked_moves(t *testing.T) {
	witnessesDraftLinked.Check(t, "Workflow.Witnesses.DraftLinked.draft_linked_moves")
}
func TestLean_Witnesses_DraftLinked_ready_linked_stuck(t *testing.T) {
	witnessesDraftLinked.Check(t, "Workflow.Witnesses.DraftLinked.ready_linked_stuck")
}

var draftJudged = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.DraftJudged",
	"Workflow.Faults.DraftJudged.control", "Workflow.Faults.DraftJudged.refutes",
	"Workflow.Faults.DraftJudged.refutes_decides")

func TestLean_Faults_DraftJudged_control(t *testing.T) {
	draftJudged.Check(t, "Workflow.Faults.DraftJudged.control")
}
func TestLean_Faults_DraftJudged_refutes(t *testing.T) {
	draftJudged.Check(t, "Workflow.Faults.DraftJudged.refutes")
}
func TestLean_Faults_DraftJudged_refutes_decides(t *testing.T) {
	draftJudged.Check(t, "Workflow.Faults.DraftJudged.refutes_decides")
}

var saStartAgentMove = leanlink.NewTheorems("../../lean", "Cores.Workflow.StartAgentMove",
	"Workflow.waitAttestation_keeps", "Workflow.moveOn_keeps", "Workflow.returnInput_keeps", "Workflow.returnInputs_keeps", "Workflow.returnAttested_keeps", "Workflow.returnWork_keeps", "Workflow.settleRound_keeps",
	"Workflow.EntryCallerBoundary.empty_owner_witness", "Workflow.EntryCallerBoundary.named_owner_control",
	"Workflow.EntryCallerBoundary.flagged_return_witness", "Workflow.EntryCallerBoundary.unflagged_return_control")

func TestLean_waitAttestation_keeps(t *testing.T) {
	saStartAgentMove.Check(t, "Workflow.waitAttestation_keeps")
}

func TestLean_moveOn_keeps(t *testing.T) {
	saStartAgentMove.Check(t, "Workflow.moveOn_keeps")
}

func TestLean_returnInput_keeps(t *testing.T) {
	saStartAgentMove.Check(t, "Workflow.returnInput_keeps")
}

func TestLean_empty_owner_witness(t *testing.T) {
	saStartAgentMove.Check(t, "Workflow.EntryCallerBoundary.empty_owner_witness")
}

func TestLean_named_owner_control(t *testing.T) {
	saStartAgentMove.Check(t, "Workflow.EntryCallerBoundary.named_owner_control")
}

func TestLean_flagged_return_witness(t *testing.T) {
	saStartAgentMove.Check(t, "Workflow.EntryCallerBoundary.flagged_return_witness")
}

func TestLean_unflagged_return_control(t *testing.T) {
	saStartAgentMove.Check(t, "Workflow.EntryCallerBoundary.unflagged_return_control")
}

func TestLean_returnInputs_keeps(t *testing.T) {
	saStartAgentMove.Check(t, "Workflow.returnInputs_keeps")
}

func TestLean_returnAttested_keeps(t *testing.T) {
	saStartAgentMove.Check(t, "Workflow.returnAttested_keeps")
}

func TestLean_returnWork_keeps(t *testing.T) {
	saStartAgentMove.Check(t, "Workflow.returnWork_keeps")
}

func TestLean_settleRound_keeps(t *testing.T) {
	saStartAgentMove.Check(t, "Workflow.settleRound_keeps")
}

var saStartAgentSettle = leanlink.NewTheorems("../../lean", "Cores.Workflow.StartAgentSettle",
	"Workflow.StartAgentSettle.rejoin_calm",
	"Workflow.StartAgentSettle.RejoinOccupants.declined_rejoin", "Workflow.StartAgentSettle.RejoinOccupants.fresh_hold",
	"Workflow.StartAgentSettle.RejoinOccupants.actual_rejoin", "Workflow.StartAgentSettle.RejoinOccupants.already_held",
	"Workflow.settleAttestations_keeps", "Workflow.settle_keeps", "Workflow.settleStart_keeps")

func TestLean_StartAgentSettle_rejoin_calm(t *testing.T) {
	saStartAgentSettle.Check(t, "Workflow.StartAgentSettle.rejoin_calm")
}

func TestLean_RejoinOccupants_declined_rejoin(t *testing.T) {
	saStartAgentSettle.Check(t, "Workflow.StartAgentSettle.RejoinOccupants.declined_rejoin")
}

func TestLean_RejoinOccupants_fresh_hold(t *testing.T) {
	saStartAgentSettle.Check(t, "Workflow.StartAgentSettle.RejoinOccupants.fresh_hold")
}

func TestLean_RejoinOccupants_actual_rejoin(t *testing.T) {
	saStartAgentSettle.Check(t, "Workflow.StartAgentSettle.RejoinOccupants.actual_rejoin")
}

func TestLean_RejoinOccupants_already_held(t *testing.T) {
	saStartAgentSettle.Check(t, "Workflow.StartAgentSettle.RejoinOccupants.already_held")
}

func TestLean_settleAttestations_keeps(t *testing.T) {
	saStartAgentSettle.Check(t, "Workflow.settleAttestations_keeps")
}

func TestLean_settle_keeps(t *testing.T) {
	saStartAgentSettle.Check(t, "Workflow.settle_keeps")
}

func TestLean_settleStart_keeps(t *testing.T) {
	saStartAgentSettle.Check(t, "Workflow.settleStart_keeps")
}

var saStartAgentRelease = leanlink.NewTheorems("../../lean", "Cores.Workflow.StartAgentRelease",
	"Workflow.delivered_keeps", "Workflow.agentAvailable_keeps",
	"Workflow.SharedMemberAgent.witness", "Workflow.SharedMemberAgent.control",
	"Workflow.SharedMemberAgent.cleared_row_control")

func TestLean_delivered_keeps(t *testing.T) {
	saStartAgentRelease.Check(t, "Workflow.delivered_keeps")
}

func TestLean_agentAvailable_keeps(t *testing.T) {
	saStartAgentRelease.Check(t, "Workflow.agentAvailable_keeps")
}

func TestLean_SharedMemberAgent_witness(t *testing.T) {
	saStartAgentRelease.Check(t, "Workflow.SharedMemberAgent.witness")
}

func TestLean_SharedMemberAgent_control(t *testing.T) {
	saStartAgentRelease.Check(t, "Workflow.SharedMemberAgent.control")
}

func TestLean_SharedMemberAgent_cleared_row_control(t *testing.T) {
	saStartAgentRelease.Check(t, "Workflow.SharedMemberAgent.cleared_row_control")
}

func TestLean_pullRequest_keeps(t *testing.T) {
	saStartAgentGroup.Check(t, "Workflow.pullRequest_keeps")
}

func TestLean_report_keeps(t *testing.T) {
	saStartAgentGroup.Check(t, "Workflow.report_keeps")
}

func TestLean_settleGroup_keeps(t *testing.T) {
	saStartAgentGroup.Check(t, "Workflow.StartAgentGroup.settleGroup_keeps")
}

func TestLean_endHold_group_keeps(t *testing.T) {
	saStartAgentGroup.Check(t, "Workflow.StartAgentGroup.endHold_group_keeps")
}

func TestLean_releaseMemberEpisode_witness(t *testing.T) {
	saStartAgentGroup.Check(t, "Workflow.ReleaseMemberEpisode.witness")
}

func TestLean_releaseMemberEpisode_control(t *testing.T) {
	saStartAgentGroup.Check(t, "Workflow.ReleaseMemberEpisode.control")
}

func TestLean_releaseMemberEpisode_minted_control(t *testing.T) {
	saStartAgentGroup.Check(t, "Workflow.ReleaseMemberEpisode.minted_control")
}

func TestLean_takenEndHold_witness(t *testing.T) {
	saStartAgentGroup.Check(t, "Workflow.TakenEndHold.witness")
}

func TestLean_takenEndHold_control(t *testing.T) {
	saStartAgentGroup.Check(t, "Workflow.TakenEndHold.control")
}

var saStartAgentGroup = leanlink.NewTheorems("../../lean", "Cores.Workflow.StartAgentGroup",
	"Workflow.pullRequest_keeps", "Workflow.report_keeps", "Workflow.StartAgentGroup.settleGroup_keeps",
	"Workflow.StartAgentGroup.endHold_group_keeps",
	"Workflow.ReleaseMemberEpisode.witness", "Workflow.ReleaseMemberEpisode.control",
	"Workflow.ReleaseMemberEpisode.minted_control",
	"Workflow.TakenEndHold.witness", "Workflow.TakenEndHold.control",
	"Workflow.ReportedGroupHead.witness", "Workflow.ReportedGroupHead.control",
	"Workflow.ReportedGroupHead.blocked_member", "Workflow.ReportedGroupHead.blocked_no_settle",
	"Workflow.ReportedGroupHead.missing_member", "Workflow.ReportedGroupHead.missing_no_settle")

func TestLean_reportedGroupHead_witness(t *testing.T) {
	saStartAgentGroup.Check(t, "Workflow.ReportedGroupHead.witness")
}

func TestLean_reportedGroupHead_control(t *testing.T) {
	saStartAgentGroup.Check(t, "Workflow.ReportedGroupHead.control")
}

func TestLean_reportedGroupHead_blocked_member(t *testing.T) {
	saStartAgentGroup.Check(t, "Workflow.ReportedGroupHead.blocked_member")
}

func TestLean_reportedGroupHead_blocked_no_settle(t *testing.T) {
	saStartAgentGroup.Check(t, "Workflow.ReportedGroupHead.blocked_no_settle")
}

func TestLean_reportedGroupHead_missing_member(t *testing.T) {
	saStartAgentGroup.Check(t, "Workflow.ReportedGroupHead.missing_member")
}

func TestLean_reportedGroupHead_missing_no_settle(t *testing.T) {
	saStartAgentGroup.Check(t, "Workflow.ReportedGroupHead.missing_no_settle")
}

var saStartAgentWhole = leanlink.NewTheorems("../../lean", "Cores.Workflow.StartAgentWhole",
	"Workflow.step_keeps_inv", "Workflow.step_keeps_one_live_start", "Workflow.run_keeps_one_live_start", "Workflow.awaitAgent_keeps",
	"Workflow.step_keeps_retro_open_off_step_places")

func TestLean_step_keeps_inv(t *testing.T) {
	saStartAgentWhole.Check(t, "Workflow.step_keeps_inv")
}

func TestLean_step_keeps_retro_open_off_step_places(t *testing.T) {
	saStartAgentWhole.Check(t, "Workflow.step_keeps_retro_open_off_step_places")
}

func TestLean_step_keeps_one_live_start(t *testing.T) {
	saStartAgentWhole.Check(t, "Workflow.step_keeps_one_live_start")
}

func TestLean_run_keeps_one_live_start(t *testing.T) {
	saStartAgentWhole.Check(t, "Workflow.run_keeps_one_live_start")
}

func TestLean_awaitAgent_keeps(t *testing.T) {
	saStartAgentWhole.Check(t, "Workflow.awaitAgent_keeps")
}

var saAttestWaitKeepsOwed = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.AttestWaitKeepsOwed",
	"Workflow.Faults.AttestWaitKeepsOwed.wait_refutes", "Workflow.Faults.AttestWaitKeepsOwed.moveOn_refutes", "Workflow.Faults.AttestWaitKeepsOwed.pullRequest_refutes", "Workflow.Faults.AttestWaitKeepsOwed.report_reaches_wait", "Workflow.Faults.AttestWaitKeepsOwed.wait_control", "Workflow.Faults.AttestWaitKeepsOwed.moveOn_control", "Workflow.Faults.AttestWaitKeepsOwed.pullRequest_control", "Workflow.Faults.AttestWaitKeepsOwed.moveOn_fixed_control", "Workflow.Faults.AttestWaitKeepsOwed.pullRequest_fixed_control", "Workflow.Faults.AttestWaitKeepsOwed.report_fixed_control")

func TestLean_Faults_AttestWaitKeepsOwed_wait_refutes(t *testing.T) {
	saAttestWaitKeepsOwed.Check(t, "Workflow.Faults.AttestWaitKeepsOwed.wait_refutes")
}

func TestLean_Faults_AttestWaitKeepsOwed_moveOn_refutes(t *testing.T) {
	saAttestWaitKeepsOwed.Check(t, "Workflow.Faults.AttestWaitKeepsOwed.moveOn_refutes")
}

func TestLean_Faults_AttestWaitKeepsOwed_pullRequest_refutes(t *testing.T) {
	saAttestWaitKeepsOwed.Check(t, "Workflow.Faults.AttestWaitKeepsOwed.pullRequest_refutes")
}

func TestLean_Faults_AttestWaitKeepsOwed_report_reaches_wait(t *testing.T) {
	saAttestWaitKeepsOwed.Check(t, "Workflow.Faults.AttestWaitKeepsOwed.report_reaches_wait")
}

func TestLean_Faults_AttestWaitKeepsOwed_wait_control(t *testing.T) {
	saAttestWaitKeepsOwed.Check(t, "Workflow.Faults.AttestWaitKeepsOwed.wait_control")
}

func TestLean_Faults_AttestWaitKeepsOwed_moveOn_control(t *testing.T) {
	saAttestWaitKeepsOwed.Check(t, "Workflow.Faults.AttestWaitKeepsOwed.moveOn_control")
}

func TestLean_Faults_AttestWaitKeepsOwed_pullRequest_control(t *testing.T) {
	saAttestWaitKeepsOwed.Check(t, "Workflow.Faults.AttestWaitKeepsOwed.pullRequest_control")
}

func TestLean_Faults_AttestWaitKeepsOwed_moveOn_fixed_control(t *testing.T) {
	saAttestWaitKeepsOwed.Check(t, "Workflow.Faults.AttestWaitKeepsOwed.moveOn_fixed_control")
}

func TestLean_Faults_AttestWaitKeepsOwed_pullRequest_fixed_control(t *testing.T) {
	saAttestWaitKeepsOwed.Check(t, "Workflow.Faults.AttestWaitKeepsOwed.pullRequest_fixed_control")
}

func TestLean_Faults_AttestWaitKeepsOwed_report_fixed_control(t *testing.T) {
	saAttestWaitKeepsOwed.Check(t, "Workflow.Faults.AttestWaitKeepsOwed.report_fixed_control")
}

var saStartRunFrame = leanlink.NewTheorems("../../lean", "Cores.Workflow.StartRunFrame",
	"Workflow.step_runs_sublist", "Workflow.step_keeps_open_runs_apart", "Workflow.run_keeps_open_runs_apart")

func TestLean_step_runs_sublist(t *testing.T) { saStartRunFrame.Check(t, "Workflow.step_runs_sublist") }
func TestLean_step_keeps_open_runs_apart(t *testing.T) {
	saStartRunFrame.Check(t, "Workflow.step_keeps_open_runs_apart")
}
func TestLean_run_keeps_open_runs_apart(t *testing.T) {
	saStartRunFrame.Check(t, "Workflow.run_keeps_open_runs_apart")
}

var saStartRunOnce = leanlink.NewTheorems("../../lean", "Cores.Workflow.StartRunOnce",
	"Workflow.handoff_opens_one_run", "Workflow.handoff_opens_one_run_ungrouped", "Workflow.settle_start_clears",
	"Workflow.settle_start_ends_none", "Workflow.handoff_one_run", "Workflow.handoff_one_run_ungrouped",
	"Workflow.PromotionStart.starts_once", "Workflow.CallerRunFault.caller_run_breaks",
	"Workflow.CallerRunFault.handoff_needs_the_contract", "Workflow.CallerRunFault.unopened_holds",
	"Workflow.CallerRunFault.unopened_by_theorem", "Workflow.HandOffWitness.two_runs_witness",
	"Workflow.HandOffWitness.one_run_control", "Workflow.HandOffWitness.two_runs_after_settle_witness",
	"Workflow.HandOffWitness.one_run_after_settle_control", "Workflow.HandOffWitness.old_handoff_opens_one_run_refuted")

func TestLean_handoff_opens_one_run(t *testing.T) {
	saStartRunOnce.Check(t, "Workflow.handoff_opens_one_run")
}
func TestLean_handoff_opens_one_run_ungrouped(t *testing.T) {
	saStartRunOnce.Check(t, "Workflow.handoff_opens_one_run_ungrouped")
}
func TestLean_settle_start_clears(t *testing.T) {
	saStartRunOnce.Check(t, "Workflow.settle_start_clears")
}
func TestLean_settle_start_ends_none(t *testing.T) {
	saStartRunOnce.Check(t, "Workflow.settle_start_ends_none")
}
func TestLean_handoff_one_run(t *testing.T) { saStartRunOnce.Check(t, "Workflow.handoff_one_run") }
func TestLean_handoff_one_run_ungrouped(t *testing.T) {
	saStartRunOnce.Check(t, "Workflow.handoff_one_run_ungrouped")
}
func TestLean_PromotionStart_starts_once(t *testing.T) {
	saStartRunOnce.Check(t, "Workflow.PromotionStart.starts_once")
}
func TestLean_CallerRunFault_caller_run_breaks(t *testing.T) {
	saStartRunOnce.Check(t, "Workflow.CallerRunFault.caller_run_breaks")
}
func TestLean_CallerRunFault_handoff_needs_the_contract(t *testing.T) {
	saStartRunOnce.Check(t, "Workflow.CallerRunFault.handoff_needs_the_contract")
}
func TestLean_CallerRunFault_unopened_holds(t *testing.T) {
	saStartRunOnce.Check(t, "Workflow.CallerRunFault.unopened_holds")
}
func TestLean_CallerRunFault_unopened_by_theorem(t *testing.T) {
	saStartRunOnce.Check(t, "Workflow.CallerRunFault.unopened_by_theorem")
}
func TestLean_HandOffWitness_two_runs_witness(t *testing.T) {
	saStartRunOnce.Check(t, "Workflow.HandOffWitness.two_runs_witness")
}
func TestLean_HandOffWitness_one_run_control(t *testing.T) {
	saStartRunOnce.Check(t, "Workflow.HandOffWitness.one_run_control")
}
func TestLean_HandOffWitness_two_runs_after_settle_witness(t *testing.T) {
	saStartRunOnce.Check(t, "Workflow.HandOffWitness.two_runs_after_settle_witness")
}
func TestLean_HandOffWitness_one_run_after_settle_control(t *testing.T) {
	saStartRunOnce.Check(t, "Workflow.HandOffWitness.one_run_after_settle_control")
}
func TestLean_HandOffWitness_old_handoff_opens_one_run_refuted(t *testing.T) {
	saStartRunOnce.Check(t, "Workflow.HandOffWitness.old_handoff_opens_one_run_refuted")
}

var saHandOffOpensRun = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.HandOffOpensRun",
	"Workflow.Faults.HandOffOpensRun.fires", "Workflow.Faults.HandOffOpensRun.refutes",
	"Workflow.Faults.HandOffOpensRun.control", "Workflow.Faults.HandOffOpensRun.control_here")

func TestLean_Faults_HandOffOpensRun_fires(t *testing.T) {
	saHandOffOpensRun.Check(t, "Workflow.Faults.HandOffOpensRun.fires")
}
func TestLean_Faults_HandOffOpensRun_refutes(t *testing.T) {
	saHandOffOpensRun.Check(t, "Workflow.Faults.HandOffOpensRun.refutes")
}
func TestLean_Faults_HandOffOpensRun_control(t *testing.T) {
	saHandOffOpensRun.Check(t, "Workflow.Faults.HandOffOpensRun.control")
}
func TestLean_Faults_HandOffOpensRun_control_here(t *testing.T) {
	saHandOffOpensRun.Check(t, "Workflow.Faults.HandOffOpensRun.control_here")
}

var saSettleRerun = leanlink.NewTheorems("../../lean", "Cores.Workflow.SettleRerun",
	"Workflow.settle_start_keeps_rerun_owed", "Workflow.settle_rerun_keeps_owe", "Workflow.RelaunchSplit.contract",
	"Workflow.RelaunchSplit.keeps_the_owed_start")

func TestLean_settle_start_keeps_rerun_owed(t *testing.T) {
	saSettleRerun.Check(t, "Workflow.settle_start_keeps_rerun_owed")
}
func TestLean_settle_rerun_keeps_owe(t *testing.T) {
	saSettleRerun.Check(t, "Workflow.settle_rerun_keeps_owe")
}
func TestLean_RelaunchSplit_contract(t *testing.T) {
	saSettleRerun.Check(t, "Workflow.RelaunchSplit.contract")
}
func TestLean_RelaunchSplit_keeps_the_owed_start(t *testing.T) {
	saSettleRerun.Check(t, "Workflow.RelaunchSplit.keeps_the_owed_start")
}

var saRerunWithdrawsOwe = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RerunWithdrawsOwe",
	"Workflow.Faults.RerunWithdrawsOwe.fires", "Workflow.Faults.RerunWithdrawsOwe.refutes",
	"Workflow.Faults.RerunWithdrawsOwe.control", "Workflow.Faults.RerunWithdrawsOwe.control_here")

func TestLean_Faults_RerunWithdrawsOwe_fires(t *testing.T) {
	saRerunWithdrawsOwe.Check(t, "Workflow.Faults.RerunWithdrawsOwe.fires")
}
func TestLean_Faults_RerunWithdrawsOwe_refutes(t *testing.T) {
	saRerunWithdrawsOwe.Check(t, "Workflow.Faults.RerunWithdrawsOwe.refutes")
}
func TestLean_Faults_RerunWithdrawsOwe_control(t *testing.T) {
	saRerunWithdrawsOwe.Check(t, "Workflow.Faults.RerunWithdrawsOwe.control")
}
func TestLean_Faults_RerunWithdrawsOwe_control_here(t *testing.T) {
	saRerunWithdrawsOwe.Check(t, "Workflow.Faults.RerunWithdrawsOwe.control_here")
}

var saJoinedGroupOnMain = leanlink.NewTheorems("../../lean", "Cores.Workflow.MergedNeverBack",
	"Workflow.MergedNeverBack.JoinedGroupOnMain.contract", "Workflow.MergedNeverBack.JoinedGroupOnMain.failed_keeps",
	"Workflow.MergedNeverBack.JoinedGroupOnMain.passing_moves")

func TestLean_JoinedGroupOnMain_contract(t *testing.T) {
	saJoinedGroupOnMain.Check(t, "Workflow.MergedNeverBack.JoinedGroupOnMain.contract")
}

func TestLean_JoinedGroupOnMain_failed_keeps(t *testing.T) {
	saJoinedGroupOnMain.Check(t, "Workflow.MergedNeverBack.JoinedGroupOnMain.failed_keeps")
}

func TestLean_JoinedGroupOnMain_passing_moves(t *testing.T) {
	saJoinedGroupOnMain.Check(t, "Workflow.MergedNeverBack.JoinedGroupOnMain.passing_moves")
}

var saMergedNeverBackWalk = leanlink.NewTheorems("../../lean", "Cores.Workflow.MergedNeverBackWalk",
	"Workflow.KeepsMerged.ofMemberFrame", "Workflow.KeepsMerged.settleGroup")

func TestLean_KeepsMerged_ofMemberFrame(t *testing.T) {
	saMergedNeverBackWalk.Check(t, "Workflow.KeepsMerged.ofMemberFrame")
}

func TestLean_KeepsMerged_settleGroup(t *testing.T) {
	saMergedNeverBackWalk.Check(t, "Workflow.KeepsMerged.settleGroup")
}

var saMergedNeverBackStep = leanlink.NewTheorems("../../lean", "Cores.Workflow.MergedNeverBackStep",
	"Workflow.step_merged_never_back", "Workflow.run_merged_never_back",
	"Workflow.step_flag_at_loaded_head", "Workflow.run_flag_at_loaded_head", "Workflow.run_merged_stays")

func TestLean_step_merged_never_back(t *testing.T) {
	saMergedNeverBackStep.Check(t, "Workflow.step_merged_never_back")
}
func TestLean_run_merged_never_back(t *testing.T) {
	saMergedNeverBackStep.Check(t, "Workflow.run_merged_never_back")
}
func TestLean_step_flag_at_loaded_head(t *testing.T) {
	saMergedNeverBackStep.Check(t, "Workflow.step_flag_at_loaded_head")
}
func TestLean_run_flag_at_loaded_head(t *testing.T) {
	saMergedNeverBackStep.Check(t, "Workflow.run_flag_at_loaded_head")
}
func TestLean_run_merged_stays(t *testing.T) {
	saMergedNeverBackStep.Check(t, "Workflow.run_merged_stays")
}

var saFlagOutlivesHead = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.FlagOutlivesHead",
	"Workflow.Faults.FlagOutlivesHead.copy_rule", "Workflow.Faults.FlagOutlivesHead.fires",
	"Workflow.Faults.FlagOutlivesHead.controls", "Workflow.Faults.FlagOutlivesHead.refutes")

func TestLean_Faults_FlagOutlivesHead_copy_rule(t *testing.T) {
	saFlagOutlivesHead.Check(t, "Workflow.Faults.FlagOutlivesHead.copy_rule")
}
func TestLean_Faults_FlagOutlivesHead_fires(t *testing.T) {
	saFlagOutlivesHead.Check(t, "Workflow.Faults.FlagOutlivesHead.fires")
}
func TestLean_Faults_FlagOutlivesHead_controls(t *testing.T) {
	saFlagOutlivesHead.Check(t, "Workflow.Faults.FlagOutlivesHead.controls")
}
func TestLean_Faults_FlagOutlivesHead_refutes(t *testing.T) {
	saFlagOutlivesHead.Check(t, "Workflow.Faults.FlagOutlivesHead.refutes")
}

var saMergedSentBack = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.MergedSentBack",
	"Workflow.Faults.MergedSentBack.returns_fires", "Workflow.Faults.MergedSentBack.returns_refuted",
	"Workflow.Faults.MergedSentBack.copy_keeps_own", "Workflow.Faults.MergedSentBack.rejoins_control",
	"Workflow.Faults.MergedSentBack.drops_fires", "Workflow.Faults.MergedSentBack.drops_refuted",
	"Workflow.Faults.MergedSentBack.copy_refuses_main", "Workflow.Faults.MergedSentBack.control",
	"Workflow.Faults.MergedSentBack.outside_fires", "Workflow.Faults.MergedSentBack.outside_refuted",
	"Workflow.Faults.MergedSentBack.copy_keeps_outside")

func TestLean_Faults_MergedSentBack_returns_fires(t *testing.T) {
	saMergedSentBack.Check(t, "Workflow.Faults.MergedSentBack.returns_fires")
}
func TestLean_Faults_MergedSentBack_returns_refuted(t *testing.T) {
	saMergedSentBack.Check(t, "Workflow.Faults.MergedSentBack.returns_refuted")
}
func TestLean_Faults_MergedSentBack_copy_keeps_own(t *testing.T) {
	saMergedSentBack.Check(t, "Workflow.Faults.MergedSentBack.copy_keeps_own")
}
func TestLean_Faults_MergedSentBack_rejoins_control(t *testing.T) {
	saMergedSentBack.Check(t, "Workflow.Faults.MergedSentBack.rejoins_control")
}

var saOnMainRejoin = leanlink.NewTheorems("../../lean", "Cores.Workflow.OnMainRejoin",
	"Workflow.OnMainRejoin.rejoins_on_main", "Workflow.OnMainRejoin.rejoins_waiting_on_main")

func TestLean_OnMainRejoin_rejoins_on_main(t *testing.T) {
	saOnMainRejoin.Check(t, "Workflow.OnMainRejoin.rejoins_on_main")
}
func TestLean_OnMainRejoin_rejoins_waiting_on_main(t *testing.T) {
	saOnMainRejoin.Check(t, "Workflow.OnMainRejoin.rejoins_waiting_on_main")
}

var saOnMainStaleJoinSkips = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.OnMainStaleJoinSkips",
	"Workflow.Faults.OnMainStaleJoinSkips.facts", "Workflow.Faults.OnMainStaleJoinSkips.controls",
	"Workflow.Faults.OnMainStaleJoinSkips.refutes_skip", "Workflow.Faults.OnMainStaleJoinSkips.refutes_fields")

func TestLean_Faults_OnMainStaleJoinSkips_facts(t *testing.T) {
	saOnMainStaleJoinSkips.Check(t, "Workflow.Faults.OnMainStaleJoinSkips.facts")
}
func TestLean_Faults_OnMainStaleJoinSkips_controls(t *testing.T) {
	saOnMainStaleJoinSkips.Check(t, "Workflow.Faults.OnMainStaleJoinSkips.controls")
}
func TestLean_Faults_OnMainStaleJoinSkips_refutes_skip(t *testing.T) {
	saOnMainStaleJoinSkips.Check(t, "Workflow.Faults.OnMainStaleJoinSkips.refutes_skip")
}
func TestLean_Faults_OnMainStaleJoinSkips_refutes_fields(t *testing.T) {
	saOnMainStaleJoinSkips.Check(t, "Workflow.Faults.OnMainStaleJoinSkips.refutes_fields")
}

var saOnMainWaitingPasses = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.OnMainWaitingPasses",
	"Workflow.Faults.OnMainWaitingPasses.facts", "Workflow.Faults.OnMainWaitingPasses.controls",
	"Workflow.Faults.OnMainWaitingPasses.plant_stalls", "Workflow.Faults.OnMainWaitingPasses.refutes_guard")

func TestLean_Faults_OnMainWaitingPasses_facts(t *testing.T) {
	saOnMainWaitingPasses.Check(t, "Workflow.Faults.OnMainWaitingPasses.facts")
}
func TestLean_Faults_OnMainWaitingPasses_controls(t *testing.T) {
	saOnMainWaitingPasses.Check(t, "Workflow.Faults.OnMainWaitingPasses.controls")
}
func TestLean_Faults_OnMainWaitingPasses_plant_stalls(t *testing.T) {
	saOnMainWaitingPasses.Check(t, "Workflow.Faults.OnMainWaitingPasses.plant_stalls")
}
func TestLean_Faults_OnMainWaitingPasses_refutes_guard(t *testing.T) {
	saOnMainWaitingPasses.Check(t, "Workflow.Faults.OnMainWaitingPasses.refutes_guard")
}
func TestLean_Faults_MergedSentBack_drops_fires(t *testing.T) {
	saMergedSentBack.Check(t, "Workflow.Faults.MergedSentBack.drops_fires")
}
func TestLean_Faults_MergedSentBack_drops_refuted(t *testing.T) {
	saMergedSentBack.Check(t, "Workflow.Faults.MergedSentBack.drops_refuted")
}
func TestLean_Faults_MergedSentBack_copy_refuses_main(t *testing.T) {
	saMergedSentBack.Check(t, "Workflow.Faults.MergedSentBack.copy_refuses_main")
}
func TestLean_Faults_MergedSentBack_control(t *testing.T) {
	saMergedSentBack.Check(t, "Workflow.Faults.MergedSentBack.control")
}
func TestLean_Faults_MergedSentBack_outside_fires(t *testing.T) {
	saMergedSentBack.Check(t, "Workflow.Faults.MergedSentBack.outside_fires")
}
func TestLean_Faults_MergedSentBack_outside_refuted(t *testing.T) {
	saMergedSentBack.Check(t, "Workflow.Faults.MergedSentBack.outside_refuted")
}
func TestLean_Faults_MergedSentBack_copy_keeps_outside(t *testing.T) {
	saMergedSentBack.Check(t, "Workflow.Faults.MergedSentBack.copy_keeps_outside")
}

var saLateReportTaken = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.LateReportTaken",
	"Workflow.Faults.LateReportTaken.attestCode_takes_late", "Workflow.Faults.LateReportTaken.facts",
	"Workflow.Faults.LateReportTaken.controls", "Workflow.Faults.LateReportTaken.refutes")

func TestLean_Faults_LateReportTaken_attestCode_takes_late(t *testing.T) {
	saLateReportTaken.Check(t, "Workflow.Faults.LateReportTaken.attestCode_takes_late")
}
func TestLean_Faults_LateReportTaken_facts(t *testing.T) {
	saLateReportTaken.Check(t, "Workflow.Faults.LateReportTaken.facts")
}
func TestLean_Faults_LateReportTaken_controls(t *testing.T) {
	saLateReportTaken.Check(t, "Workflow.Faults.LateReportTaken.controls")
}
func TestLean_Faults_LateReportTaken_refutes(t *testing.T) {
	saLateReportTaken.Check(t, "Workflow.Faults.LateReportTaken.refutes")
}

var heldRelease = leanlink.NewTheorems("../../lean", "Cores.Workflow.HeldRelease",
	"Workflow.HeldRelease.agent_available_none_ready", "Workflow.HeldRelease.close_releases_held",
	"Workflow.HeldRelease.close_starts_earliest", "Workflow.HeldRelease.fixed_starts_a",
	"Workflow.HeldRelease.fixed_releases",
	"Workflow.HeldRelease.GroupOccupantReplaced.witness", "Workflow.HeldRelease.GroupOccupantReplaced.control",
	"Workflow.HeldRelease.UnsortedMemberOccupants.witness", "Workflow.HeldRelease.UnsortedMemberOccupants.control",
	"Workflow.HeldRelease.MemberOwedAndWaiting.witness", "Workflow.HeldRelease.MemberOwedAndWaiting.control")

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

func TestLean_HeldRelease_GroupOccupantReplaced_witness(t *testing.T) {
	heldRelease.Check(t, "Workflow.HeldRelease.GroupOccupantReplaced.witness")
}
func TestLean_HeldRelease_GroupOccupantReplaced_control(t *testing.T) {
	heldRelease.Check(t, "Workflow.HeldRelease.GroupOccupantReplaced.control")
}
func TestLean_HeldRelease_UnsortedMemberOccupants_witness(t *testing.T) {
	heldRelease.Check(t, "Workflow.HeldRelease.UnsortedMemberOccupants.witness")
}
func TestLean_HeldRelease_UnsortedMemberOccupants_control(t *testing.T) {
	heldRelease.Check(t, "Workflow.HeldRelease.UnsortedMemberOccupants.control")
}
func TestLean_HeldRelease_MemberOwedAndWaiting_witness(t *testing.T) {
	heldRelease.Check(t, "Workflow.HeldRelease.MemberOwedAndWaiting.witness")
}
func TestLean_HeldRelease_MemberOwedAndWaiting_control(t *testing.T) {
	heldRelease.Check(t, "Workflow.HeldRelease.MemberOwedAndWaiting.control")
}

var memberClausesKeep = leanlink.NewTheorems("../../lean", "Cores.Workflow.MemberClausesKeep",
	"Workflow.HeldRelease.DuplicateMemberWait.duplicate_member_wait_refutes",
	"Workflow.HeldRelease.DuplicateMemberWait.duplicate_member_wait_control",
	"Workflow.HeldRelease.DuplicateMemberWait.ordinary_wait_at_group_refutes",
	"Workflow.HeldRelease.DuplicateMemberWait.ordinary_wait_at_group_control",
	"Workflow.HeldRelease.DuplicateMemberWait.last_member_stale_reowe_refused",
	"Workflow.HeldRelease.DuplicateMemberWait.last_member_stale_reowe_control",
	"Workflow.HeldRelease.DuplicateMemberWait.different_role_attestation_write",
	"Workflow.HeldRelease.OccupantWaitBoundary.dormant_occupant_counterexample",
	"Workflow.HeldRelease.OccupantWaitBoundary.dormant_occupant_controls",
	"Workflow.HeldRelease.OccupantWaitBoundary.released_retro_clears_wait",
	"Workflow.HeldRelease.BusyMemberOweKey.busy_member_withdraws_other_roles",
	"Workflow.HeldRelease.BusyMemberOweKey.busy_member_withdrawal_controls",
	"Workflow.HeldRelease.OwnedWaitKeys.rejoin_excludes_duplicate_owned_waits",
	"Workflow.HeldRelease.OwnedWaitKeys.rejoin_owned_wait_controls",
	"Workflow.HeldRelease.OwnedWaitKeys.member_wait_retires_owned_key",
	"Workflow.HeldRelease.step_keeps_member_clauses")

func TestLean_different_role_attestation_write(t *testing.T) {
	memberClausesKeep.Check(t, "Workflow.HeldRelease.DuplicateMemberWait.different_role_attestation_write")
}

func TestLean_dormant_occupant_counterexample(t *testing.T) {
	memberClausesKeep.Check(t, "Workflow.HeldRelease.OccupantWaitBoundary.dormant_occupant_counterexample")
}

func TestLean_dormant_occupant_controls(t *testing.T) {
	memberClausesKeep.Check(t, "Workflow.HeldRelease.OccupantWaitBoundary.dormant_occupant_controls")
}

func TestLean_released_retro_clears_wait(t *testing.T) {
	memberClausesKeep.Check(t, "Workflow.HeldRelease.OccupantWaitBoundary.released_retro_clears_wait")
}

func TestLean_busy_member_withdraws_other_roles(t *testing.T) {
	memberClausesKeep.Check(t, "Workflow.HeldRelease.BusyMemberOweKey.busy_member_withdraws_other_roles")
}

func TestLean_busy_member_withdrawal_controls(t *testing.T) {
	memberClausesKeep.Check(t, "Workflow.HeldRelease.BusyMemberOweKey.busy_member_withdrawal_controls")
}

func TestLean_rejoin_excludes_duplicate_owned_waits(t *testing.T) {
	memberClausesKeep.Check(t, "Workflow.HeldRelease.OwnedWaitKeys.rejoin_excludes_duplicate_owned_waits")
}

func TestLean_rejoin_owned_wait_controls(t *testing.T) {
	memberClausesKeep.Check(t, "Workflow.HeldRelease.OwnedWaitKeys.rejoin_owned_wait_controls")
}

func TestLean_member_wait_retires_owned_key(t *testing.T) {
	memberClausesKeep.Check(t, "Workflow.HeldRelease.OwnedWaitKeys.member_wait_retires_owned_key")
}

func TestLean_duplicate_member_wait_refutes(t *testing.T) {
	memberClausesKeep.Check(t, "Workflow.HeldRelease.DuplicateMemberWait.duplicate_member_wait_refutes")
}

func TestLean_duplicate_member_wait_control(t *testing.T) {
	memberClausesKeep.Check(t, "Workflow.HeldRelease.DuplicateMemberWait.duplicate_member_wait_control")
}

func TestLean_ordinary_wait_at_group_refutes(t *testing.T) {
	memberClausesKeep.Check(t, "Workflow.HeldRelease.DuplicateMemberWait.ordinary_wait_at_group_refutes")
}

func TestLean_ordinary_wait_at_group_control(t *testing.T) {
	memberClausesKeep.Check(t, "Workflow.HeldRelease.DuplicateMemberWait.ordinary_wait_at_group_control")
}

func TestLean_last_member_stale_reowe_refused(t *testing.T) {
	memberClausesKeep.Check(t, "Workflow.HeldRelease.DuplicateMemberWait.last_member_stale_reowe_refused")
}

func TestLean_last_member_stale_reowe_control(t *testing.T) {
	memberClausesKeep.Check(t, "Workflow.HeldRelease.DuplicateMemberWait.last_member_stale_reowe_control")
}

func TestLean_step_keeps_member_clauses(t *testing.T) {
	memberClausesKeep.Check(t, "Workflow.HeldRelease.step_keeps_member_clauses")
}

var heldReleaseEarly = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.HeldReleaseEarly",
	"Workflow.Faults.HeldReleaseEarly.fires", "Workflow.Faults.HeldReleaseEarly.fixed",
	"Workflow.Faults.HeldReleaseEarly.refutes", "Workflow.Faults.HeldReleaseEarly.control_point",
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
