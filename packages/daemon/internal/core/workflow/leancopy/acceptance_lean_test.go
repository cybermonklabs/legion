//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var accDoneMidLoop = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Settle.DoneMidLoop",
	"Workflow.Acceptance.Settle.DoneMidLoop.midOut_is_not_a_settle",
	"Workflow.Acceptance.Settle.DoneMidLoop.mid_facts",
	"Workflow.Acceptance.Settle.DoneMidLoop.no_origin",
	"Workflow.Acceptance.Settle.DoneMidLoop.rule_refuses")

func TestLean_Acc_DoneMidLoop_midOut_is_not_a_settle(t *testing.T) {
	accDoneMidLoop.Check(t, "Workflow.Acceptance.Settle.DoneMidLoop.midOut_is_not_a_settle")
}

func TestLean_Acc_DoneMidLoop_mid_facts(t *testing.T) {
	accDoneMidLoop.Check(t, "Workflow.Acceptance.Settle.DoneMidLoop.mid_facts")
}

func TestLean_Acc_DoneMidLoop_no_origin(t *testing.T) {
	accDoneMidLoop.Check(t, "Workflow.Acceptance.Settle.DoneMidLoop.no_origin")
}

func TestLean_Acc_DoneMidLoop_rule_refuses(t *testing.T) {
	accDoneMidLoop.Check(t, "Workflow.Acceptance.Settle.DoneMidLoop.rule_refuses")
}

var accDoneUnattested = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Settle.DoneUnattested",
	"Workflow.Acceptance.Settle.DoneUnattested.doneOut_is_not_a_settle",
	"Workflow.Acceptance.Settle.DoneUnattested.incomplete_facts",
	"Workflow.Acceptance.Settle.DoneUnattested.runOut_is_not_a_settle",
	"Workflow.Acceptance.Settle.DoneUnattested.run_facts",
	"Workflow.Acceptance.Settle.DoneUnattested.doneOut_settle_differs")

func TestLean_Acc_DoneUnattested_doneOut_is_not_a_settle(t *testing.T) {
	accDoneUnattested.Check(t, "Workflow.Acceptance.Settle.DoneUnattested.doneOut_is_not_a_settle")
}

func TestLean_Acc_DoneUnattested_incomplete_facts(t *testing.T) {
	accDoneUnattested.Check(t, "Workflow.Acceptance.Settle.DoneUnattested.incomplete_facts")
}

func TestLean_Acc_DoneUnattested_runOut_is_not_a_settle(t *testing.T) {
	accDoneUnattested.Check(t, "Workflow.Acceptance.Settle.DoneUnattested.runOut_is_not_a_settle")
}

func TestLean_Acc_DoneUnattested_run_facts(t *testing.T) {
	accDoneUnattested.Check(t, "Workflow.Acceptance.Settle.DoneUnattested.run_facts")
}

func TestLean_Acc_DoneUnattested_doneOut_settle_differs(t *testing.T) {
	accDoneUnattested.Check(t, "Workflow.Acceptance.Settle.DoneUnattested.doneOut_settle_differs")
}

var accGateIdentity = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Settle.GateIdentity",
	"Workflow.Acceptance.Settle.GateIdentity.identity_is_not_a_settle",
	"Workflow.Acceptance.Settle.GateIdentity.gate_facts",
	"Workflow.Acceptance.Settle.GateIdentity.chain_moves_through_gate")

func TestLean_Acc_GateIdentity_identity_is_not_a_settle(t *testing.T) {
	accGateIdentity.Check(t, "Workflow.Acceptance.Settle.GateIdentity.identity_is_not_a_settle")
}

func TestLean_Acc_GateIdentity_gate_facts(t *testing.T) {
	accGateIdentity.Check(t, "Workflow.Acceptance.Settle.GateIdentity.gate_facts")
}

func TestLean_Acc_GateIdentity_chain_moves_through_gate(t *testing.T) {
	accGateIdentity.Check(t, "Workflow.Acceptance.Settle.GateIdentity.chain_moves_through_gate")
}

var accMoveOnUnconstrained = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Settle.MoveOnUnconstrained",
	"Workflow.Acceptance.Settle.MoveOnUnconstrained.stayOut_is_not_a_settle",
	"Workflow.Acceptance.Settle.MoveOnUnconstrained.stopOut_is_not_a_settle",
	"Workflow.Acceptance.Settle.MoveOnUnconstrained.enter_facts",
	"Workflow.Acceptance.Settle.MoveOnUnconstrained.firstOnlyOut_is_not_a_settle",
	"Workflow.Acceptance.Settle.MoveOnUnconstrained.firstOnly_facts",
	"Workflow.Acceptance.Settle.MoveOnUnconstrained.junkOut_is_not_a_settle",
	"Workflow.Acceptance.Settle.MoveOnUnconstrained.junk_facts",
	"Workflow.Acceptance.Settle.MoveOnUnconstrained.chain_enters",
	"Workflow.Acceptance.Settle.MoveOnUnconstrained.not_entered",
	"Workflow.Acceptance.Settle.MoveOnUnconstrained.chain_moves_second")

func TestLean_Acc_MoveOnUnconstrained_stayOut_is_not_a_settle(t *testing.T) {
	accMoveOnUnconstrained.Check(t, "Workflow.Acceptance.Settle.MoveOnUnconstrained.stayOut_is_not_a_settle")
}

func TestLean_Acc_MoveOnUnconstrained_stopOut_is_not_a_settle(t *testing.T) {
	accMoveOnUnconstrained.Check(t, "Workflow.Acceptance.Settle.MoveOnUnconstrained.stopOut_is_not_a_settle")
}

func TestLean_Acc_MoveOnUnconstrained_enter_facts(t *testing.T) {
	accMoveOnUnconstrained.Check(t, "Workflow.Acceptance.Settle.MoveOnUnconstrained.enter_facts")
}

func TestLean_Acc_MoveOnUnconstrained_firstOnlyOut_is_not_a_settle(t *testing.T) {
	accMoveOnUnconstrained.Check(t, "Workflow.Acceptance.Settle.MoveOnUnconstrained.firstOnlyOut_is_not_a_settle")
}

func TestLean_Acc_MoveOnUnconstrained_firstOnly_facts(t *testing.T) {
	accMoveOnUnconstrained.Check(t, "Workflow.Acceptance.Settle.MoveOnUnconstrained.firstOnly_facts")
}

func TestLean_Acc_MoveOnUnconstrained_junkOut_is_not_a_settle(t *testing.T) {
	accMoveOnUnconstrained.Check(t, "Workflow.Acceptance.Settle.MoveOnUnconstrained.junkOut_is_not_a_settle")
}

func TestLean_Acc_MoveOnUnconstrained_junk_facts(t *testing.T) {
	accMoveOnUnconstrained.Check(t, "Workflow.Acceptance.Settle.MoveOnUnconstrained.junk_facts")
}

func TestLean_Acc_MoveOnUnconstrained_chain_enters(t *testing.T) {
	accMoveOnUnconstrained.Check(t, "Workflow.Acceptance.Settle.MoveOnUnconstrained.chain_enters")
}

func TestLean_Acc_MoveOnUnconstrained_not_entered(t *testing.T) {
	accMoveOnUnconstrained.Check(t, "Workflow.Acceptance.Settle.MoveOnUnconstrained.not_entered")
}

func TestLean_Acc_MoveOnUnconstrained_chain_moves_second(t *testing.T) {
	accMoveOnUnconstrained.Check(t, "Workflow.Acceptance.Settle.MoveOnUnconstrained.chain_moves_second")
}

var accOneRound = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Settle.OneRound",
	"Workflow.Acceptance.Settle.OneRound.oneRoundOut_is_not_a_settle",
	"Workflow.Acceptance.Settle.OneRound.chain_facts",
	"Workflow.Acceptance.Settle.OneRound.not_one_round")

func TestLean_Acc_OneRound_oneRoundOut_is_not_a_settle(t *testing.T) {
	accOneRound.Check(t, "Workflow.Acceptance.Settle.OneRound.oneRoundOut_is_not_a_settle")
}

func TestLean_Acc_OneRound_chain_facts(t *testing.T) {
	accOneRound.Check(t, "Workflow.Acceptance.Settle.OneRound.chain_facts")
}

func TestLean_Acc_OneRound_not_one_round(t *testing.T) {
	accOneRound.Check(t, "Workflow.Acceptance.Settle.OneRound.not_one_round")
}

var accReadNotAsked = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Settle.ReadNotAsked",
	"Workflow.Acceptance.Settle.ReadNotAsked.identity_is_not_a_settle",
	"Workflow.Acceptance.Settle.ReadNotAsked.read_facts",
	"Workflow.Acceptance.Settle.ReadNotAsked.not_unasked")

func TestLean_Acc_ReadNotAsked_identity_is_not_a_settle(t *testing.T) {
	accReadNotAsked.Check(t, "Workflow.Acceptance.Settle.ReadNotAsked.identity_is_not_a_settle")
}

func TestLean_Acc_ReadNotAsked_read_facts(t *testing.T) {
	accReadNotAsked.Check(t, "Workflow.Acceptance.Settle.ReadNotAsked.read_facts")
}

func TestLean_Acc_ReadNotAsked_not_unasked(t *testing.T) {
	accReadNotAsked.Check(t, "Workflow.Acceptance.Settle.ReadNotAsked.not_unasked")
}

var accRejections = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Settle.Rejections",
	"Workflow.Acceptance.Settle.Rejections.identity_not_settle_moves",
	"Workflow.Acceptance.Settle.Rejections.identity_not_settle_passes",
	"Workflow.Acceptance.Settle.Rejections.complete_copy_accepted",
	"Workflow.Acceptance.Settle.Rejections.joinedTask_state",
	"Workflow.Acceptance.Settle.Rejections.wrongPlace_rejected",
	"Workflow.Acceptance.Settle.Rejections.noSecond_facts",
	"Workflow.Acceptance.Settle.Rejections.noSecond_rejected",
	"Workflow.Acceptance.Settle.Rejections.two_copy_accepted",
	"Workflow.Acceptance.Settle.Rejections.noEffect_rejected",
	"Workflow.Acceptance.Settle.Rejections.enter_copy_accepted",
	"Workflow.Acceptance.Settle.Rejections.noJoin_rejected",
	"Workflow.Acceptance.Settle.Rejections.rejoin_copy_accepted",
	"Workflow.Acceptance.Settle.Rejections.old_guard_moved_without_row",
	"Workflow.Acceptance.Settle.Rejections.solo_wait_rejected",
	"Workflow.Acceptance.Settle.Rejections.fault_identity_at_complete")

func TestLean_Acc_Rejections_identity_not_settle_moves(t *testing.T) {
	accRejections.Check(t, "Workflow.Acceptance.Settle.Rejections.identity_not_settle_moves")
}

func TestLean_Acc_Rejections_identity_not_settle_passes(t *testing.T) {
	accRejections.Check(t, "Workflow.Acceptance.Settle.Rejections.identity_not_settle_passes")
}

func TestLean_Acc_Rejections_complete_copy_accepted(t *testing.T) {
	accRejections.Check(t, "Workflow.Acceptance.Settle.Rejections.complete_copy_accepted")
}

func TestLean_Acc_Rejections_joinedTask_state(t *testing.T) {
	accRejections.Check(t, "Workflow.Acceptance.Settle.Rejections.joinedTask_state")
}

func TestLean_Acc_Rejections_wrongPlace_rejected(t *testing.T) {
	accRejections.Check(t, "Workflow.Acceptance.Settle.Rejections.wrongPlace_rejected")
}

func TestLean_Acc_Rejections_noSecond_facts(t *testing.T) {
	accRejections.Check(t, "Workflow.Acceptance.Settle.Rejections.noSecond_facts")
}

func TestLean_Acc_Rejections_noSecond_rejected(t *testing.T) {
	accRejections.Check(t, "Workflow.Acceptance.Settle.Rejections.noSecond_rejected")
}

func TestLean_Acc_Rejections_two_copy_accepted(t *testing.T) {
	accRejections.Check(t, "Workflow.Acceptance.Settle.Rejections.two_copy_accepted")
}

func TestLean_Acc_Rejections_noEffect_rejected(t *testing.T) {
	accRejections.Check(t, "Workflow.Acceptance.Settle.Rejections.noEffect_rejected")
}

func TestLean_Acc_Rejections_enter_copy_accepted(t *testing.T) {
	accRejections.Check(t, "Workflow.Acceptance.Settle.Rejections.enter_copy_accepted")
}

func TestLean_Acc_Rejections_noJoin_rejected(t *testing.T) {
	accRejections.Check(t, "Workflow.Acceptance.Settle.Rejections.noJoin_rejected")
}

func TestLean_Acc_Rejections_rejoin_copy_accepted(t *testing.T) {
	accRejections.Check(t, "Workflow.Acceptance.Settle.Rejections.rejoin_copy_accepted")
}

func TestLean_Acc_Rejections_old_guard_moved_without_row(t *testing.T) {
	accRejections.Check(t, "Workflow.Acceptance.Settle.Rejections.old_guard_moved_without_row")
}

func TestLean_Acc_Rejections_solo_wait_rejected(t *testing.T) {
	accRejections.Check(t, "Workflow.Acceptance.Settle.Rejections.solo_wait_rejected")
}

func TestLean_Acc_Rejections_fault_identity_at_complete(t *testing.T) {
	accRejections.Check(t, "Workflow.Acceptance.Settle.Rejections.fault_identity_at_complete")
}

var accRejoinKeepsOwed = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Settle.RejoinKeepsOwed",
	"Workflow.Acceptance.Settle.RejoinKeepsOwed.keepOut_is_not_a_settle",
	"Workflow.Acceptance.Settle.RejoinKeepsOwed.rejoin_facts",
	"Workflow.Acceptance.Settle.RejoinKeepsOwed.keepOut_settle_differs",
	"Workflow.Acceptance.Settle.RejoinKeepsOwed.chain_moots")

func TestLean_Acc_RejoinKeepsOwed_keepOut_is_not_a_settle(t *testing.T) {
	accRejoinKeepsOwed.Check(t, "Workflow.Acceptance.Settle.RejoinKeepsOwed.keepOut_is_not_a_settle")
}

func TestLean_Acc_RejoinKeepsOwed_rejoin_facts(t *testing.T) {
	accRejoinKeepsOwed.Check(t, "Workflow.Acceptance.Settle.RejoinKeepsOwed.rejoin_facts")
}

func TestLean_Acc_RejoinKeepsOwed_keepOut_settle_differs(t *testing.T) {
	accRejoinKeepsOwed.Check(t, "Workflow.Acceptance.Settle.RejoinKeepsOwed.keepOut_settle_differs")
}

func TestLean_Acc_RejoinKeepsOwed_chain_moots(t *testing.T) {
	accRejoinKeepsOwed.Check(t, "Workflow.Acceptance.Settle.RejoinKeepsOwed.chain_moots")
}

var accStayMoved = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Settle.StayMoved",
	"Workflow.Acceptance.Settle.StayMoved.notReadyOut_is_not_a_settle",
	"Workflow.Acceptance.Settle.StayMoved.notReady_facts",
	"Workflow.Acceptance.Settle.StayMoved.reviewOut_is_not_a_settle",
	"Workflow.Acceptance.Settle.StayMoved.review_facts")

func TestLean_Acc_StayMoved_notReadyOut_is_not_a_settle(t *testing.T) {
	accStayMoved.Check(t, "Workflow.Acceptance.Settle.StayMoved.notReadyOut_is_not_a_settle")
}

func TestLean_Acc_StayMoved_notReady_facts(t *testing.T) {
	accStayMoved.Check(t, "Workflow.Acceptance.Settle.StayMoved.notReady_facts")
}

func TestLean_Acc_StayMoved_reviewOut_is_not_a_settle(t *testing.T) {
	accStayMoved.Check(t, "Workflow.Acceptance.Settle.StayMoved.reviewOut_is_not_a_settle")
}

func TestLean_Acc_StayMoved_review_facts(t *testing.T) {
	accStayMoved.Check(t, "Workflow.Acceptance.Settle.StayMoved.review_facts")
}

var accAttestingPartition = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Workflow.AttestingPartition",
	"AccWf.AttestingPartition.partition", "AccWf.AttestingPartition.fail_split",
	"AccWf.AttestingPartition.gate_split")

func TestLean_Acc_AttestingPartition_partition(t *testing.T) {
	accAttestingPartition.Check(t, "AccWf.AttestingPartition.partition")
}

func TestLean_Acc_AttestingPartition_fail_split(t *testing.T) {
	accAttestingPartition.Check(t, "AccWf.AttestingPartition.fail_split")
}

func TestLean_Acc_AttestingPartition_gate_split(t *testing.T) {
	accAttestingPartition.Check(t, "AccWf.AttestingPartition.gate_split")
}

var accB4Closed = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Workflow.B4Closed",
	"AccWf.B4Closed.moot_closed")

func TestLean_Acc_B4Closed_moot_closed(t *testing.T) {
	accB4Closed.Check(t, "AccWf.B4Closed.moot_closed")
}

var accC7Closed = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Workflow.C7Closed",
	"AccWf.C7Closed.ignores_closed", "AccWf.C7Closed.moves_closed", "AccWf.C7Closed.case_facts")

func TestLean_Acc_C7Closed_ignores_closed(t *testing.T) {
	accC7Closed.Check(t, "AccWf.C7Closed.ignores_closed")
}

func TestLean_Acc_C7Closed_moves_closed(t *testing.T) {
	accC7Closed.Check(t, "AccWf.C7Closed.moves_closed")
}

func TestLean_Acc_C7Closed_case_facts(t *testing.T) {
	accC7Closed.Check(t, "AccWf.C7Closed.case_facts")
}

var accEntryForgetsHeldStart = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Workflow.EntryForgetsHeldStart",
	"AccWf.EntryForgetsHeldStart.refutes", "AccWf.EntryForgetsHeldStart.case_facts",
	"AccWf.EntryForgetsHeldStart.broken_other", "AccWf.EntryForgetsHeldStart.rejected_c5",
	"AccWf.EntryForgetsHeldStart.held_start_lost")

func TestLean_Acc_EntryForgetsHeldStart_refutes(t *testing.T) {
	accEntryForgetsHeldStart.Check(t, "AccWf.EntryForgetsHeldStart.refutes")
}

func TestLean_Acc_EntryForgetsHeldStart_case_facts(t *testing.T) {
	accEntryForgetsHeldStart.Check(t, "AccWf.EntryForgetsHeldStart.case_facts")
}

func TestLean_Acc_EntryForgetsHeldStart_broken_other(t *testing.T) {
	accEntryForgetsHeldStart.Check(t, "AccWf.EntryForgetsHeldStart.broken_other")
}

func TestLean_Acc_EntryForgetsHeldStart_rejected_c5(t *testing.T) {
	accEntryForgetsHeldStart.Check(t, "AccWf.EntryForgetsHeldStart.rejected_c5")
}

func TestLean_Acc_EntryForgetsHeldStart_held_start_lost(t *testing.T) {
	accEntryForgetsHeldStart.Check(t, "AccWf.EntryForgetsHeldStart.held_start_lost")
}

var accIdentityAndControls = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Workflow.IdentityAndControls",
	"AccWf.IdentityAndControls.id_rejects_report", "AccWf.IdentityAndControls.id_rejects_open",
	"AccWf.IdentityAndControls.id_satisfies_rest", "AccWf.IdentityAndControls.drops_pass_rejected",
	"AccWf.IdentityAndControls.drops_pass_facts")

func TestLean_Acc_IdentityAndControls_id_rejects_report(t *testing.T) {
	accIdentityAndControls.Check(t, "AccWf.IdentityAndControls.id_rejects_report")
}

func TestLean_Acc_IdentityAndControls_id_rejects_open(t *testing.T) {
	accIdentityAndControls.Check(t, "AccWf.IdentityAndControls.id_rejects_open")
}

func TestLean_Acc_IdentityAndControls_id_satisfies_rest(t *testing.T) {
	accIdentityAndControls.Check(t, "AccWf.IdentityAndControls.id_satisfies_rest")
}

func TestLean_Acc_IdentityAndControls_drops_pass_rejected(t *testing.T) {
	accIdentityAndControls.Check(t, "AccWf.IdentityAndControls.drops_pass_rejected")
}

func TestLean_Acc_IdentityAndControls_drops_pass_facts(t *testing.T) {
	accIdentityAndControls.Check(t, "AccWf.IdentityAndControls.drops_pass_facts")
}

var accL15Reading = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Workflow.L15Reading",
	"AccWf.L15Reading.readings_differ", "AccWf.L15Reading.own_row_takes_the_pass",
	"AccWf.L15Reading.faulted_step_keeps_other_events")

func TestLean_Acc_L15Reading_readings_differ(t *testing.T) {
	accL15Reading.Check(t, "AccWf.L15Reading.readings_differ")
}

func TestLean_Acc_L15Reading_own_row_takes_the_pass(t *testing.T) {
	accL15Reading.Check(t, "AccWf.L15Reading.own_row_takes_the_pass")
}

func TestLean_Acc_L15Reading_faulted_step_keeps_other_events(t *testing.T) {
	accL15Reading.Check(t, "AccWf.L15Reading.faulted_step_keeps_other_events")
}

var accOpenOnceSilent = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Workflow.OpenOnceSilent",
	"AccWf.OpenOnceSilent.spend_only_rejected_c5", "AccWf.OpenOnceSilent.spend_only_rejected",
	"AccWf.OpenOnceSilent.silent_other", "AccWf.OpenOnceSilent.silent_satisfies_reports",
	"AccWf.OpenOnceSilent.silent_differs")

func TestLean_Acc_OpenOnceSilent_spend_only_rejected_c5(t *testing.T) {
	accOpenOnceSilent.Check(t, "AccWf.OpenOnceSilent.spend_only_rejected_c5")
}

func TestLean_Acc_OpenOnceSilent_spend_only_rejected(t *testing.T) {
	accOpenOnceSilent.Check(t, "AccWf.OpenOnceSilent.spend_only_rejected")
}

func TestLean_Acc_OpenOnceSilent_silent_other(t *testing.T) {
	accOpenOnceSilent.Check(t, "AccWf.OpenOnceSilent.silent_other")
}

func TestLean_Acc_OpenOnceSilent_silent_satisfies_reports(t *testing.T) {
	accOpenOnceSilent.Check(t, "AccWf.OpenOnceSilent.silent_satisfies_reports")
}

func TestLean_Acc_OpenOnceSilent_silent_differs(t *testing.T) {
	accOpenOnceSilent.Check(t, "AccWf.OpenOnceSilent.silent_differs")
}

var accSettleSkipsAttest = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Workflow.SettleSkipsAttest",
	"AccWf.SettleSkipsAttest.skip_fails_settle_passes", "AccWf.SettleSkipsAttest.skip_differs",
	"AccWf.SettleSkipsAttest.joinedTask_wait")

func TestLean_Acc_SettleSkipsAttest_skip_fails_settle_passes(t *testing.T) {
	accSettleSkipsAttest.Check(t, "AccWf.SettleSkipsAttest.skip_fails_settle_passes")
}

func TestLean_Acc_SettleSkipsAttest_skip_differs(t *testing.T) {
	accSettleSkipsAttest.Check(t, "AccWf.SettleSkipsAttest.skip_differs")
}

func TestLean_Acc_SettleSkipsAttest_joinedTask_wait(t *testing.T) {
	accSettleSkipsAttest.Check(t, "AccWf.SettleSkipsAttest.joinedTask_wait")
}

var accStillDropsMergerOwed = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Workflow.StillDropsMergerOwed",
	"AccWf.StillDropsMergerOwed.refutes", "AccWf.StillDropsMergerOwed.case_facts",
	"AccWf.StillDropsMergerOwed.broken_other", "AccWf.StillDropsMergerOwed.satisfies_c5",
	"AccWf.StillDropsMergerOwed.merger_completion_lost")

func TestLean_Acc_StillDropsMergerOwed_refutes(t *testing.T) {
	accStillDropsMergerOwed.Check(t, "AccWf.StillDropsMergerOwed.refutes")
}

func TestLean_Acc_StillDropsMergerOwed_case_facts(t *testing.T) {
	accStillDropsMergerOwed.Check(t, "AccWf.StillDropsMergerOwed.case_facts")
}

func TestLean_Acc_StillDropsMergerOwed_broken_other(t *testing.T) {
	accStillDropsMergerOwed.Check(t, "AccWf.StillDropsMergerOwed.broken_other")
}

func TestLean_Acc_StillDropsMergerOwed_satisfies_c5(t *testing.T) {
	accStillDropsMergerOwed.Check(t, "AccWf.StillDropsMergerOwed.satisfies_c5")
}

func TestLean_Acc_StillDropsMergerOwed_merger_completion_lost(t *testing.T) {
	accStillDropsMergerOwed.Check(t, "AccWf.StillDropsMergerOwed.merger_completion_lost")
}

var accStuckForgesApproval = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Workflow.StuckForgesApproval",
	"AccWf.StuckForgesApproval.refutes", "AccWf.StuckForgesApproval.case_facts",
	"AccWf.StuckForgesApproval.broken_other", "AccWf.StuckForgesApproval.forged_facts",
	"AccWf.StuckForgesApproval.satisfies_c5", "AccWf.StuckForgesApproval.forged_approval_moves_on")

func TestLean_Acc_StuckForgesApproval_refutes(t *testing.T) {
	accStuckForgesApproval.Check(t, "AccWf.StuckForgesApproval.refutes")
}

func TestLean_Acc_StuckForgesApproval_case_facts(t *testing.T) {
	accStuckForgesApproval.Check(t, "AccWf.StuckForgesApproval.case_facts")
}

func TestLean_Acc_StuckForgesApproval_broken_other(t *testing.T) {
	accStuckForgesApproval.Check(t, "AccWf.StuckForgesApproval.broken_other")
}

func TestLean_Acc_StuckForgesApproval_forged_facts(t *testing.T) {
	accStuckForgesApproval.Check(t, "AccWf.StuckForgesApproval.forged_facts")
}

func TestLean_Acc_StuckForgesApproval_satisfies_c5(t *testing.T) {
	accStuckForgesApproval.Check(t, "AccWf.StuckForgesApproval.satisfies_c5")
}

func TestLean_Acc_StuckForgesApproval_forged_approval_moves_on(t *testing.T) {
	accStuckForgesApproval.Check(t, "AccWf.StuckForgesApproval.forged_approval_moves_on")
}

var accStuckForgetsHeldStart = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Workflow.StuckForgetsHeldStart",
	"AccWf.StuckForgetsHeldStart.refutes", "AccWf.StuckForgetsHeldStart.case_facts",
	"AccWf.StuckForgetsHeldStart.broken_other", "AccWf.StuckForgetsHeldStart.rejected_c5",
	"AccWf.StuckForgetsHeldStart.held_start_lost")

func TestLean_Acc_StuckForgetsHeldStart_refutes(t *testing.T) {
	accStuckForgetsHeldStart.Check(t, "AccWf.StuckForgetsHeldStart.refutes")
}

func TestLean_Acc_StuckForgetsHeldStart_case_facts(t *testing.T) {
	accStuckForgetsHeldStart.Check(t, "AccWf.StuckForgetsHeldStart.case_facts")
}

func TestLean_Acc_StuckForgetsHeldStart_broken_other(t *testing.T) {
	accStuckForgetsHeldStart.Check(t, "AccWf.StuckForgetsHeldStart.broken_other")
}

func TestLean_Acc_StuckForgetsHeldStart_rejected_c5(t *testing.T) {
	accStuckForgetsHeldStart.Check(t, "AccWf.StuckForgetsHeldStart.rejected_c5")
}

func TestLean_Acc_StuckForgetsHeldStart_held_start_lost(t *testing.T) {
	accStuckForgetsHeldStart.Check(t, "AccWf.StuckForgetsHeldStart.held_start_lost")
}

var accAwaitStateUnheld = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Workflow.AwaitStateUnheld",
	"AccWf.AwaitStateUnheld.refutes", "AccWf.AwaitStateUnheld.control")

func TestLean_Acc_AwaitStateUnheld_refutes(t *testing.T) {
	accAwaitStateUnheld.Check(t, "AccWf.AwaitStateUnheld.refutes")
}

func TestLean_Acc_AwaitStateUnheld_control(t *testing.T) {
	accAwaitStateUnheld.Check(t, "AccWf.AwaitStateUnheld.control")
}

var accAwaitPayloadForged = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Workflow.AwaitPayloadForged",
	"AccWf.AwaitPayloadForged.refutes", "AccWf.AwaitPayloadForged.control")

func TestLean_Acc_AwaitPayloadForged_refutes(t *testing.T) {
	accAwaitPayloadForged.Check(t, "AccWf.AwaitPayloadForged.refutes")
}

func TestLean_Acc_AwaitPayloadForged_control(t *testing.T) {
	accAwaitPayloadForged.Check(t, "AccWf.AwaitPayloadForged.control")
}

var accAwaitKeepsOwedClosed = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Workflow.AwaitKeepsOwedClosed",
	"AccWf.AwaitKeepsOwedClosed.refutes", "AccWf.AwaitKeepsOwedClosed.case_facts")

func TestLean_Acc_AwaitKeepsOwedClosed_refutes(t *testing.T) {
	accAwaitKeepsOwedClosed.Check(t, "AccWf.AwaitKeepsOwedClosed.refutes")
}

func TestLean_Acc_AwaitKeepsOwedClosed_case_facts(t *testing.T) {
	accAwaitKeepsOwedClosed.Check(t, "AccWf.AwaitKeepsOwedClosed.case_facts")
}

var accAwaitStartStateClosed = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Workflow.AwaitStartStateClosed",
	"AccWf.AwaitStartStateClosed.refutes_episode", "AccWf.AwaitStartStateClosed.refutes_report",
	"AccWf.AwaitStartStateClosed.refutes_since", "AccWf.AwaitStartStateClosed.refutes_forgets",
	"AccWf.AwaitStartStateClosed.facts")

func TestLean_Acc_AwaitStartStateClosed_refutes_episode(t *testing.T) {
	accAwaitStartStateClosed.Check(t, "AccWf.AwaitStartStateClosed.refutes_episode")
}

func TestLean_Acc_AwaitStartStateClosed_refutes_report(t *testing.T) {
	accAwaitStartStateClosed.Check(t, "AccWf.AwaitStartStateClosed.refutes_report")
}

func TestLean_Acc_AwaitStartStateClosed_refutes_since(t *testing.T) {
	accAwaitStartStateClosed.Check(t, "AccWf.AwaitStartStateClosed.refutes_since")
}

func TestLean_Acc_AwaitStartStateClosed_refutes_forgets(t *testing.T) {
	accAwaitStartStateClosed.Check(t, "AccWf.AwaitStartStateClosed.refutes_forgets")
}

func TestLean_Acc_AwaitStartStateClosed_facts(t *testing.T) {
	accAwaitStartStateClosed.Check(t, "AccWf.AwaitStartStateClosed.facts")
}

var accAwaitAcceptForgetsClosed = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Workflow.AwaitAcceptForgetsClosed",
	"AccWf.AwaitAcceptForgetsClosed.refutes", "AccWf.AwaitAcceptForgetsClosed.case_facts",
	"AccWf.AwaitAcceptForgetsClosed.held_start_lost", "AccWf.AwaitAcceptForgetsClosed.refutes_rewrite",
	"AccWf.AwaitAcceptForgetsClosed.rewrite_facts")

func TestLean_Acc_AwaitAcceptForgetsClosed_refutes(t *testing.T) {
	accAwaitAcceptForgetsClosed.Check(t, "AccWf.AwaitAcceptForgetsClosed.refutes")
}

func TestLean_Acc_AwaitAcceptForgetsClosed_case_facts(t *testing.T) {
	accAwaitAcceptForgetsClosed.Check(t, "AccWf.AwaitAcceptForgetsClosed.case_facts")
}

func TestLean_Acc_AwaitAcceptForgetsClosed_held_start_lost(t *testing.T) {
	accAwaitAcceptForgetsClosed.Check(t, "AccWf.AwaitAcceptForgetsClosed.held_start_lost")
}

func TestLean_Acc_AwaitAcceptForgetsClosed_refutes_rewrite(t *testing.T) {
	accAwaitAcceptForgetsClosed.Check(t, "AccWf.AwaitAcceptForgetsClosed.refutes_rewrite")
}

func TestLean_Acc_AwaitAcceptForgetsClosed_rewrite_facts(t *testing.T) {
	accAwaitAcceptForgetsClosed.Check(t, "AccWf.AwaitAcceptForgetsClosed.rewrite_facts")
}

var accAwaitMoveForgetsClosed = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Workflow.AwaitMoveForgetsClosed",
	"AccWf.AwaitMoveForgetsClosed.refutes_done", "AccWf.AwaitMoveForgetsClosed.done_facts",
	"AccWf.AwaitMoveForgetsClosed.done_held_start_lost", "AccWf.AwaitMoveForgetsClosed.refutes_retro",
	"AccWf.AwaitMoveForgetsClosed.retro_facts", "AccWf.AwaitMoveForgetsClosed.retro_held_start_lost")

func TestLean_Acc_AwaitMoveForgetsClosed_refutes_done(t *testing.T) {
	accAwaitMoveForgetsClosed.Check(t, "AccWf.AwaitMoveForgetsClosed.refutes_done")
}

func TestLean_Acc_AwaitMoveForgetsClosed_done_facts(t *testing.T) {
	accAwaitMoveForgetsClosed.Check(t, "AccWf.AwaitMoveForgetsClosed.done_facts")
}

func TestLean_Acc_AwaitMoveForgetsClosed_done_held_start_lost(t *testing.T) {
	accAwaitMoveForgetsClosed.Check(t, "AccWf.AwaitMoveForgetsClosed.done_held_start_lost")
}

func TestLean_Acc_AwaitMoveForgetsClosed_refutes_retro(t *testing.T) {
	accAwaitMoveForgetsClosed.Check(t, "AccWf.AwaitMoveForgetsClosed.refutes_retro")
}

func TestLean_Acc_AwaitMoveForgetsClosed_retro_facts(t *testing.T) {
	accAwaitMoveForgetsClosed.Check(t, "AccWf.AwaitMoveForgetsClosed.retro_facts")
}

func TestLean_Acc_AwaitMoveForgetsClosed_retro_held_start_lost(t *testing.T) {
	accAwaitMoveForgetsClosed.Check(t, "AccWf.AwaitMoveForgetsClosed.retro_held_start_lost")
}

var accAwaitSilentStartPointClosed = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Workflow.AwaitSilentStartPointClosed",
	"AccWf.AwaitSilentStartPointClosed.refutes", "AccWf.AwaitSilentStartPointClosed.case_facts",
	"AccWf.AwaitSilentStartPointClosed.fires")

func TestLean_Acc_AwaitSilentStartPointClosed_fires(t *testing.T) {
	accAwaitSilentStartPointClosed.Check(t, "AccWf.AwaitSilentStartPointClosed.fires")
}

func TestLean_Acc_AwaitSilentStartPointClosed_refutes(t *testing.T) {
	accAwaitSilentStartPointClosed.Check(t, "AccWf.AwaitSilentStartPointClosed.refutes")
}

func TestLean_Acc_AwaitSilentStartPointClosed_case_facts(t *testing.T) {
	accAwaitSilentStartPointClosed.Check(t, "AccWf.AwaitSilentStartPointClosed.case_facts")
}

var accAwaitBusyStartClosed = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Workflow.AwaitBusyStartClosed",
	"AccWf.AwaitBusyStartClosed.refutes", "AccWf.AwaitBusyStartClosed.case_facts",
	"AccWf.AwaitBusyStartClosed.fires")

func TestLean_Acc_AwaitBusyStartClosed_fires(t *testing.T) {
	accAwaitBusyStartClosed.Check(t, "AccWf.AwaitBusyStartClosed.fires")
}

func TestLean_Acc_AwaitBusyStartClosed_refutes(t *testing.T) {
	accAwaitBusyStartClosed.Check(t, "AccWf.AwaitBusyStartClosed.refutes")
}

func TestLean_Acc_AwaitBusyStartClosed_case_facts(t *testing.T) {
	accAwaitBusyStartClosed.Check(t, "AccWf.AwaitBusyStartClosed.case_facts")
}
