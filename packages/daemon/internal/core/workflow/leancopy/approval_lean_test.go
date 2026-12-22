//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

// The yes/no approval of INFRA-3570 spec v117, R13 (the owner's answer to D7): the frame that every event but a pull
// request event keeps it, the three step-level guarantees, the table of its reset events and six planted faults.

var approvalKept = leanlink.NewTheorems("../../lean", "Cores.Workflow.ApprovalKept",
	"Workflow.step_kept_off_pull",
	"Workflow.step_approval_kept_off_pull",
	"Workflow.pullRequestEvent_frame",
	"Workflow.pullRequestEvent_approval",
	"Workflow.report_approvalKept",
	"Workflow.settle_approvalKept",
	"Workflow.settleStart_approvalKept",
	"Workflow.agentAvailable_approvalKept",
	"Workflow.awaitAgent_approvalKept",
	"Workflow.Ak.tellMerger",
	"Workflow.Ak.roundAfter")

func TestLean_step_kept_off_pull(t *testing.T) { approvalKept.Check(t, "Workflow.step_kept_off_pull") }
func TestLean_step_approval_kept_off_pull(t *testing.T) {
	approvalKept.Check(t, "Workflow.step_approval_kept_off_pull")
}
func TestLean_pullRequestEvent_frame(t *testing.T) {
	approvalKept.Check(t, "Workflow.pullRequestEvent_frame")
}
func TestLean_pullRequestEvent_approval(t *testing.T) {
	approvalKept.Check(t, "Workflow.pullRequestEvent_approval")
}
func TestLean_report_approvalKept(t *testing.T) {
	approvalKept.Check(t, "Workflow.report_approvalKept")
}
func TestLean_settle_approvalKept(t *testing.T) {
	approvalKept.Check(t, "Workflow.settle_approvalKept")
}
func TestLean_settleStart_approvalKept(t *testing.T) {
	approvalKept.Check(t, "Workflow.settleStart_approvalKept")
}
func TestLean_agentAvailable_approvalKept(t *testing.T) {
	approvalKept.Check(t, "Workflow.agentAvailable_approvalKept")
}
func TestLean_awaitAgent_approvalKept(t *testing.T) {
	approvalKept.Check(t, "Workflow.awaitAgent_approvalKept")
}
func TestLean_Ak_tellMerger(t *testing.T) { approvalKept.Check(t, "Workflow.Ak.tellMerger") }
func TestLean_Ak_roundAfter(t *testing.T) { approvalKept.Check(t, "Workflow.Ak.roundAfter") }

var approvalBool = leanlink.NewTheorems("../../lean", "Cores.Workflow.ApprovalBool",
	"Workflow.ApprovalBool.step_merges_only_on_yes",
	"Workflow.ApprovalBool.step_reset_reads_no",
	"Workflow.ApprovalBool.step_yes_only_by_approving_review",
	"Workflow.ApprovalBool.step_merge_of_main_keeps",
	"Workflow.ApprovalBool.step_base_change_keeps",
	"Workflow.ApprovalBool.step_frame",
	"Workflow.ApprovalBool.reviewOn_frame",
	"Workflow.ApprovalBool.reviewOn_reset",
	"Workflow.ApprovalBool.changeOn_frame",
	"Workflow.ApprovalBool.gatePull_approval",
	"Workflow.ApprovalBool.resetBy_change_isSome")

func TestLean_ApprovalBool_step_merges_only_on_yes(t *testing.T) {
	approvalBool.Check(t, "Workflow.ApprovalBool.step_merges_only_on_yes")
}
func TestLean_ApprovalBool_step_reset_reads_no(t *testing.T) {
	approvalBool.Check(t, "Workflow.ApprovalBool.step_reset_reads_no")
}
func TestLean_ApprovalBool_step_yes_only_by_approving_review(t *testing.T) {
	approvalBool.Check(t, "Workflow.ApprovalBool.step_yes_only_by_approving_review")
}
func TestLean_ApprovalBool_step_merge_of_main_keeps(t *testing.T) {
	approvalBool.Check(t, "Workflow.ApprovalBool.step_merge_of_main_keeps")
}
func TestLean_ApprovalBool_step_base_change_keeps(t *testing.T) {
	approvalBool.Check(t, "Workflow.ApprovalBool.step_base_change_keeps")
}
func TestLean_ApprovalBool_step_frame(t *testing.T) {
	approvalBool.Check(t, "Workflow.ApprovalBool.step_frame")
}
func TestLean_ApprovalBool_reviewOn_frame(t *testing.T) {
	approvalBool.Check(t, "Workflow.ApprovalBool.reviewOn_frame")
}
func TestLean_ApprovalBool_reviewOn_reset(t *testing.T) {
	approvalBool.Check(t, "Workflow.ApprovalBool.reviewOn_reset")
}
func TestLean_ApprovalBool_changeOn_frame(t *testing.T) {
	approvalBool.Check(t, "Workflow.ApprovalBool.changeOn_frame")
}
func TestLean_ApprovalBool_gatePull_approval(t *testing.T) {
	approvalBool.Check(t, "Workflow.ApprovalBool.gatePull_approval")
}
func TestLean_ApprovalBool_resetBy_change_isSome(t *testing.T) {
	approvalBool.Check(t, "Workflow.ApprovalBool.resetBy_change_isSome")
}

var approvalTable = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.ApprovalBool",
	"Workflow.Witnesses.ApprovalBool.new_work_resets_old_false",
	"Workflow.Witnesses.ApprovalBool.hold_words_old_false",
	"Workflow.Witnesses.ApprovalBool.new_work_resets",
	"Workflow.Witnesses.ApprovalBool.return_to_approved_head_keeps",
	"Workflow.Witnesses.ApprovalBool.dismissal_resets",
	"Workflow.Witnesses.ApprovalBool.request_for_changes_resets",
	"Workflow.Witnesses.ApprovalBool.merge_of_main_keeps",
	"Workflow.Witnesses.ApprovalBool.base_change_keeps",
	"Workflow.Witnesses.ApprovalBool.base_change_with_work_flag_keeps",
	"Workflow.Witnesses.ApprovalBool.same_head_keeps",
	"Workflow.Witnesses.ApprovalBool.approval_keeps",
	"Workflow.Witnesses.ApprovalBool.comment_keeps",
	"Workflow.Witnesses.ApprovalBool.hold_words_never_reset",
	"Workflow.Witnesses.ApprovalBool.hold_words_reset")

func TestLean_Witnesses_ApprovalBool_new_work_resets(t *testing.T) {
	approvalTable.Check(t, "Workflow.Witnesses.ApprovalBool.new_work_resets")
}
func TestLean_Witnesses_ApprovalBool_return_to_approved_head_keeps(t *testing.T) {
	approvalTable.Check(t, "Workflow.Witnesses.ApprovalBool.return_to_approved_head_keeps")
}
func TestLean_Witnesses_ApprovalBool_dismissal_resets(t *testing.T) {
	approvalTable.Check(t, "Workflow.Witnesses.ApprovalBool.dismissal_resets")
}
func TestLean_Witnesses_ApprovalBool_request_for_changes_resets(t *testing.T) {
	approvalTable.Check(t, "Workflow.Witnesses.ApprovalBool.request_for_changes_resets")
}
func TestLean_Witnesses_ApprovalBool_merge_of_main_keeps(t *testing.T) {
	approvalTable.Check(t, "Workflow.Witnesses.ApprovalBool.merge_of_main_keeps")
}
func TestLean_Witnesses_ApprovalBool_base_change_keeps(t *testing.T) {
	approvalTable.Check(t, "Workflow.Witnesses.ApprovalBool.base_change_keeps")
}
func TestLean_Witnesses_ApprovalBool_base_change_with_work_flag_keeps(t *testing.T) {
	approvalTable.Check(t, "Workflow.Witnesses.ApprovalBool.base_change_with_work_flag_keeps")
}
func TestLean_Witnesses_ApprovalBool_same_head_keeps(t *testing.T) {
	approvalTable.Check(t, "Workflow.Witnesses.ApprovalBool.same_head_keeps")
}
func TestLean_Witnesses_ApprovalBool_approval_keeps(t *testing.T) {
	approvalTable.Check(t, "Workflow.Witnesses.ApprovalBool.approval_keeps")
}
func TestLean_Witnesses_ApprovalBool_comment_keeps(t *testing.T) {
	approvalTable.Check(t, "Workflow.Witnesses.ApprovalBool.comment_keeps")
}
func TestLean_Witnesses_ApprovalBool_hold_words_never_reset(t *testing.T) {
	approvalTable.Check(t, "Workflow.Witnesses.ApprovalBool.hold_words_never_reset")
}
func TestLean_Witnesses_ApprovalBool_hold_words_reset(t *testing.T) {
	approvalTable.Check(t, "Workflow.Witnesses.ApprovalBool.hold_words_reset")
}

var approvalFaults = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ApprovalBool",
	"Workflow.Faults.ApprovalBool.copy_is_pullRequestEvent",
	"Workflow.Faults.ApprovalBool.fires_reset",
	"Workflow.Faults.ApprovalBool.refutes_reset",
	"Workflow.Faults.ApprovalBool.control_reset",
	"Workflow.Faults.ApprovalBool.control_reset_here",
	"Workflow.Faults.ApprovalBool.fires_yes",
	"Workflow.Faults.ApprovalBool.refutes_yes",
	"Workflow.Faults.ApprovalBool.control_yes",
	"Workflow.Faults.ApprovalBool.control_yes_here",
	"Workflow.Faults.ApprovalBool.fires_mainMerge",
	"Workflow.Faults.ApprovalBool.refutes_mainMerge",
	"Workflow.Faults.ApprovalBool.control_mainMerge",
	"Workflow.Faults.ApprovalBool.control_mainMerge_here",
	"Workflow.Faults.ApprovalBool.fires_base",
	"Workflow.Faults.ApprovalBool.refutes_base",
	"Workflow.Faults.ApprovalBool.control_base",
	"Workflow.Faults.ApprovalBool.control_base_here",
	"Workflow.Faults.ApprovalBool.fires_merge",
	"Workflow.Faults.ApprovalBool.refutes_merge",
	"Workflow.Faults.ApprovalBool.control_merge",
	"Workflow.Faults.ApprovalBool.control_merge_here",
	"Workflow.Faults.ApprovalBool.fires_earlier",
	"Workflow.Faults.ApprovalBool.refutes_earlier",
	"Workflow.Faults.ApprovalBool.control_earlier_here")

func TestLean_Faults_ApprovalBool_copy_is_pullRequestEvent(t *testing.T) {
	approvalFaults.Check(t, "Workflow.Faults.ApprovalBool.copy_is_pullRequestEvent")
}
func TestLean_Faults_ApprovalBool_fires_reset(t *testing.T) {
	approvalFaults.Check(t, "Workflow.Faults.ApprovalBool.fires_reset")
}
func TestLean_Faults_ApprovalBool_refutes_reset(t *testing.T) {
	approvalFaults.Check(t, "Workflow.Faults.ApprovalBool.refutes_reset")
}
func TestLean_Faults_ApprovalBool_control_reset(t *testing.T) {
	approvalFaults.Check(t, "Workflow.Faults.ApprovalBool.control_reset")
}
func TestLean_Faults_ApprovalBool_control_reset_here(t *testing.T) {
	approvalFaults.Check(t, "Workflow.Faults.ApprovalBool.control_reset_here")
}
func TestLean_Faults_ApprovalBool_fires_yes(t *testing.T) {
	approvalFaults.Check(t, "Workflow.Faults.ApprovalBool.fires_yes")
}
func TestLean_Faults_ApprovalBool_refutes_yes(t *testing.T) {
	approvalFaults.Check(t, "Workflow.Faults.ApprovalBool.refutes_yes")
}
func TestLean_Faults_ApprovalBool_control_yes(t *testing.T) {
	approvalFaults.Check(t, "Workflow.Faults.ApprovalBool.control_yes")
}
func TestLean_Faults_ApprovalBool_control_yes_here(t *testing.T) {
	approvalFaults.Check(t, "Workflow.Faults.ApprovalBool.control_yes_here")
}
func TestLean_Faults_ApprovalBool_fires_mainMerge(t *testing.T) {
	approvalFaults.Check(t, "Workflow.Faults.ApprovalBool.fires_mainMerge")
}
func TestLean_Faults_ApprovalBool_refutes_mainMerge(t *testing.T) {
	approvalFaults.Check(t, "Workflow.Faults.ApprovalBool.refutes_mainMerge")
}
func TestLean_Faults_ApprovalBool_control_mainMerge(t *testing.T) {
	approvalFaults.Check(t, "Workflow.Faults.ApprovalBool.control_mainMerge")
}
func TestLean_Faults_ApprovalBool_control_mainMerge_here(t *testing.T) {
	approvalFaults.Check(t, "Workflow.Faults.ApprovalBool.control_mainMerge_here")
}
func TestLean_Faults_ApprovalBool_fires_base(t *testing.T) {
	approvalFaults.Check(t, "Workflow.Faults.ApprovalBool.fires_base")
}
func TestLean_Faults_ApprovalBool_refutes_base(t *testing.T) {
	approvalFaults.Check(t, "Workflow.Faults.ApprovalBool.refutes_base")
}
func TestLean_Faults_ApprovalBool_control_base(t *testing.T) {
	approvalFaults.Check(t, "Workflow.Faults.ApprovalBool.control_base")
}
func TestLean_Faults_ApprovalBool_control_base_here(t *testing.T) {
	approvalFaults.Check(t, "Workflow.Faults.ApprovalBool.control_base_here")
}
func TestLean_Faults_ApprovalBool_fires_merge(t *testing.T) {
	approvalFaults.Check(t, "Workflow.Faults.ApprovalBool.fires_merge")
}
func TestLean_Faults_ApprovalBool_refutes_merge(t *testing.T) {
	approvalFaults.Check(t, "Workflow.Faults.ApprovalBool.refutes_merge")
}
func TestLean_Faults_ApprovalBool_control_merge(t *testing.T) {
	approvalFaults.Check(t, "Workflow.Faults.ApprovalBool.control_merge")
}
func TestLean_Faults_ApprovalBool_control_merge_here(t *testing.T) {
	approvalFaults.Check(t, "Workflow.Faults.ApprovalBool.control_merge_here")
}
func TestLean_Faults_ApprovalBool_fires_earlier(t *testing.T) {
	approvalFaults.Check(t, "Workflow.Faults.ApprovalBool.fires_earlier")
}
func TestLean_Faults_ApprovalBool_refutes_earlier(t *testing.T) {
	approvalFaults.Check(t, "Workflow.Faults.ApprovalBool.refutes_earlier")
}
func TestLean_Faults_ApprovalBool_control_earlier_here(t *testing.T) {
	approvalFaults.Check(t, "Workflow.Faults.ApprovalBool.control_earlier_here")
}

// The planted faults of S3Owner2's Go head c2101c3a ("keep review decisions tied to the heads they read"): the
// approved head, the merger's words without a reviewer's step or a saved approval, the resets, the legacy approval
// carry, the review outside a round, and the approval's binding at a move on.

var c2101MergerHoldsWithoutReviewer = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.MergerHoldsWithoutReviewer",
	"Workflow.Faults.MergerHoldsWithoutReviewer.fires",
	"Workflow.Faults.MergerHoldsWithoutReviewer.refutes",
	"Workflow.Faults.MergerHoldsWithoutReviewer.control",
	"Workflow.Faults.MergerHoldsWithoutReviewer.control_here")

func TestLean_Faults_MergerHoldsWithoutReviewer_fires(t *testing.T) {
	c2101MergerHoldsWithoutReviewer.Check(t, "Workflow.Faults.MergerHoldsWithoutReviewer.fires")
}
func TestLean_Faults_MergerHoldsWithoutReviewer_refutes(t *testing.T) {
	c2101MergerHoldsWithoutReviewer.Check(t, "Workflow.Faults.MergerHoldsWithoutReviewer.refutes")
}
func TestLean_Faults_MergerHoldsWithoutReviewer_control(t *testing.T) {
	c2101MergerHoldsWithoutReviewer.Check(t, "Workflow.Faults.MergerHoldsWithoutReviewer.control")
}
func TestLean_Faults_MergerHoldsWithoutReviewer_control_here(t *testing.T) {
	c2101MergerHoldsWithoutReviewer.Check(t, "Workflow.Faults.MergerHoldsWithoutReviewer.control_here")
}

var c2101MergerHoldsPreUpgrade = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.MergerHoldsPreUpgrade",
	"Workflow.Faults.MergerHoldsPreUpgrade.fires",
	"Workflow.Faults.MergerHoldsPreUpgrade.refutes",
	"Workflow.Faults.MergerHoldsPreUpgrade.control",
	"Workflow.Faults.MergerHoldsPreUpgrade.control_here")

func TestLean_Faults_MergerHoldsPreUpgrade_fires(t *testing.T) {
	c2101MergerHoldsPreUpgrade.Check(t, "Workflow.Faults.MergerHoldsPreUpgrade.fires")
}
func TestLean_Faults_MergerHoldsPreUpgrade_refutes(t *testing.T) {
	c2101MergerHoldsPreUpgrade.Check(t, "Workflow.Faults.MergerHoldsPreUpgrade.refutes")
}
func TestLean_Faults_MergerHoldsPreUpgrade_control(t *testing.T) {
	c2101MergerHoldsPreUpgrade.Check(t, "Workflow.Faults.MergerHoldsPreUpgrade.control")
}
func TestLean_Faults_MergerHoldsPreUpgrade_control_here(t *testing.T) {
	c2101MergerHoldsPreUpgrade.Check(t, "Workflow.Faults.MergerHoldsPreUpgrade.control_here")
}

var c2101HoldWhyNoReviewer = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.HoldWhyNoReviewer",
	"Workflow.Faults.HoldWhyNoReviewer.fires",
	"Workflow.Faults.HoldWhyNoReviewer.refutes",
	"Workflow.Faults.HoldWhyNoReviewer.control",
	"Workflow.Faults.HoldWhyNoReviewer.control_here")

func TestLean_Faults_HoldWhyNoReviewer_fires(t *testing.T) {
	c2101HoldWhyNoReviewer.Check(t, "Workflow.Faults.HoldWhyNoReviewer.fires")
}
func TestLean_Faults_HoldWhyNoReviewer_refutes(t *testing.T) {
	c2101HoldWhyNoReviewer.Check(t, "Workflow.Faults.HoldWhyNoReviewer.refutes")
}
func TestLean_Faults_HoldWhyNoReviewer_control(t *testing.T) {
	c2101HoldWhyNoReviewer.Check(t, "Workflow.Faults.HoldWhyNoReviewer.control")
}
func TestLean_Faults_HoldWhyNoReviewer_control_here(t *testing.T) {
	c2101HoldWhyNoReviewer.Check(t, "Workflow.Faults.HoldWhyNoReviewer.control_here")
}

var c2101ResetOnApprovedHead = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ResetOnApprovedHead",
	"Workflow.Faults.ResetOnApprovedHead.fires",
	"Workflow.Faults.ResetOnApprovedHead.refutes",
	"Workflow.Faults.ResetOnApprovedHead.control",
	"Workflow.Faults.ResetOnApprovedHead.control_here")

func TestLean_Faults_ResetOnApprovedHead_fires(t *testing.T) {
	c2101ResetOnApprovedHead.Check(t, "Workflow.Faults.ResetOnApprovedHead.fires")
}
func TestLean_Faults_ResetOnApprovedHead_refutes(t *testing.T) {
	c2101ResetOnApprovedHead.Check(t, "Workflow.Faults.ResetOnApprovedHead.refutes")
}
func TestLean_Faults_ResetOnApprovedHead_control(t *testing.T) {
	c2101ResetOnApprovedHead.Check(t, "Workflow.Faults.ResetOnApprovedHead.control")
}
func TestLean_Faults_ResetOnApprovedHead_control_here(t *testing.T) {
	c2101ResetOnApprovedHead.Check(t, "Workflow.Faults.ResetOnApprovedHead.control_here")
}

var c2101ApprovalHeadDropped = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ApprovalHeadDropped",
	"Workflow.Faults.ApprovalHeadDropped.fires",
	"Workflow.Faults.ApprovalHeadDropped.refutes",
	"Workflow.Faults.ApprovalHeadDropped.control",
	"Workflow.Faults.ApprovalHeadDropped.control_here")

func TestLean_Faults_ApprovalHeadDropped_fires(t *testing.T) {
	c2101ApprovalHeadDropped.Check(t, "Workflow.Faults.ApprovalHeadDropped.fires")
}
func TestLean_Faults_ApprovalHeadDropped_refutes(t *testing.T) {
	c2101ApprovalHeadDropped.Check(t, "Workflow.Faults.ApprovalHeadDropped.refutes")
}
func TestLean_Faults_ApprovalHeadDropped_control(t *testing.T) {
	c2101ApprovalHeadDropped.Check(t, "Workflow.Faults.ApprovalHeadDropped.control")
}
func TestLean_Faults_ApprovalHeadDropped_control_here(t *testing.T) {
	c2101ApprovalHeadDropped.Check(t, "Workflow.Faults.ApprovalHeadDropped.control_here")
}

var c2101OwnApprovalAnyReview = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.OwnApprovalAnyReview",
	"Workflow.Faults.OwnApprovalAnyReview.old_stands_false",
	"Workflow.Faults.OwnApprovalAnyReview.fires",
	"Workflow.Faults.OwnApprovalAnyReview.refutes",
	"Workflow.Faults.OwnApprovalAnyReview.control",
	"Workflow.Faults.OwnApprovalAnyReview.control_here")

func TestLean_Faults_OwnApprovalAnyReview_fires(t *testing.T) {
	c2101OwnApprovalAnyReview.Check(t, "Workflow.Faults.OwnApprovalAnyReview.fires")
}
func TestLean_Faults_OwnApprovalAnyReview_refutes(t *testing.T) {
	c2101OwnApprovalAnyReview.Check(t, "Workflow.Faults.OwnApprovalAnyReview.refutes")
}
func TestLean_Faults_OwnApprovalAnyReview_control(t *testing.T) {
	c2101OwnApprovalAnyReview.Check(t, "Workflow.Faults.OwnApprovalAnyReview.control")
}
func TestLean_Faults_OwnApprovalAnyReview_control_here(t *testing.T) {
	c2101OwnApprovalAnyReview.Check(t, "Workflow.Faults.OwnApprovalAnyReview.control_here")
}

var c2101ResetKeepsApprovedHead = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ResetKeepsApprovedHead",
	"Workflow.Faults.ResetKeepsApprovedHead.old_merging_false",
	"Workflow.Faults.ResetKeepsApprovedHead.old_off_false",
	"Workflow.Faults.ResetKeepsApprovedHead.fires",
	"Workflow.Faults.ResetKeepsApprovedHead.refutes",
	"Workflow.Faults.ResetKeepsApprovedHead.control",
	"Workflow.Faults.ResetKeepsApprovedHead.control_here",
	"Workflow.Faults.ResetKeepsApprovedHead.fires_gate",
	"Workflow.Faults.ResetKeepsApprovedHead.refutes_gate",
	"Workflow.Faults.ResetKeepsApprovedHead.control_gate")

func TestLean_Faults_ResetKeepsApprovedHead_fires(t *testing.T) {
	c2101ResetKeepsApprovedHead.Check(t, "Workflow.Faults.ResetKeepsApprovedHead.fires")
}
func TestLean_Faults_ResetKeepsApprovedHead_refutes(t *testing.T) {
	c2101ResetKeepsApprovedHead.Check(t, "Workflow.Faults.ResetKeepsApprovedHead.refutes")
}
func TestLean_Faults_ResetKeepsApprovedHead_control(t *testing.T) {
	c2101ResetKeepsApprovedHead.Check(t, "Workflow.Faults.ResetKeepsApprovedHead.control")
}
func TestLean_Faults_ResetKeepsApprovedHead_control_here(t *testing.T) {
	c2101ResetKeepsApprovedHead.Check(t, "Workflow.Faults.ResetKeepsApprovedHead.control_here")
}
func TestLean_Faults_ResetKeepsApprovedHead_fires_gate(t *testing.T) {
	c2101ResetKeepsApprovedHead.Check(t, "Workflow.Faults.ResetKeepsApprovedHead.fires_gate")
}
func TestLean_Faults_ResetKeepsApprovedHead_refutes_gate(t *testing.T) {
	c2101ResetKeepsApprovedHead.Check(t, "Workflow.Faults.ResetKeepsApprovedHead.refutes_gate")
}
func TestLean_Faults_ResetKeepsApprovedHead_control_gate(t *testing.T) {
	c2101ResetKeepsApprovedHead.Check(t, "Workflow.Faults.ResetKeepsApprovedHead.control_gate")
}

var c2101ResetNeedsReruns = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ResetNeedsReruns",
	"Workflow.Faults.ResetNeedsReruns.fires",
	"Workflow.Faults.ResetNeedsReruns.refutes",
	"Workflow.Faults.ResetNeedsReruns.control",
	"Workflow.Faults.ResetNeedsReruns.control_here")

func TestLean_Faults_ResetNeedsReruns_fires(t *testing.T) {
	c2101ResetNeedsReruns.Check(t, "Workflow.Faults.ResetNeedsReruns.fires")
}
func TestLean_Faults_ResetNeedsReruns_refutes(t *testing.T) {
	c2101ResetNeedsReruns.Check(t, "Workflow.Faults.ResetNeedsReruns.refutes")
}
func TestLean_Faults_ResetNeedsReruns_control(t *testing.T) {
	c2101ResetNeedsReruns.Check(t, "Workflow.Faults.ResetNeedsReruns.control")
}
func TestLean_Faults_ResetNeedsReruns_control_here(t *testing.T) {
	c2101ResetNeedsReruns.Check(t, "Workflow.Faults.ResetNeedsReruns.control_here")
}

var c2101ReviewOutsideRoundDecides = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewOutsideRoundDecides",
	"Workflow.Faults.ReviewOutsideRoundDecides.fires",
	"Workflow.Faults.ReviewOutsideRoundDecides.refutes",
	"Workflow.Faults.ReviewOutsideRoundDecides.control",
	"Workflow.Faults.ReviewOutsideRoundDecides.control_here")

func TestLean_Faults_ReviewOutsideRoundDecides_fires(t *testing.T) {
	c2101ReviewOutsideRoundDecides.Check(t, "Workflow.Faults.ReviewOutsideRoundDecides.fires")
}
func TestLean_Faults_ReviewOutsideRoundDecides_refutes(t *testing.T) {
	c2101ReviewOutsideRoundDecides.Check(t, "Workflow.Faults.ReviewOutsideRoundDecides.refutes")
}
func TestLean_Faults_ReviewOutsideRoundDecides_control(t *testing.T) {
	c2101ReviewOutsideRoundDecides.Check(t, "Workflow.Faults.ReviewOutsideRoundDecides.control")
}
func TestLean_Faults_ReviewOutsideRoundDecides_control_here(t *testing.T) {
	c2101ReviewOutsideRoundDecides.Check(t, "Workflow.Faults.ReviewOutsideRoundDecides.control_here")
}

var c2101LegacyApprovalDropped = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.LegacyApprovalDropped",
	"Workflow.Faults.LegacyApprovalDropped.fires",
	"Workflow.Faults.LegacyApprovalDropped.refutes",
	"Workflow.Faults.LegacyApprovalDropped.control",
	"Workflow.Faults.LegacyApprovalDropped.control_here")

func TestLean_Faults_LegacyApprovalDropped_fires(t *testing.T) {
	c2101LegacyApprovalDropped.Check(t, "Workflow.Faults.LegacyApprovalDropped.fires")
}
func TestLean_Faults_LegacyApprovalDropped_refutes(t *testing.T) {
	c2101LegacyApprovalDropped.Check(t, "Workflow.Faults.LegacyApprovalDropped.refutes")
}
func TestLean_Faults_LegacyApprovalDropped_control(t *testing.T) {
	c2101LegacyApprovalDropped.Check(t, "Workflow.Faults.LegacyApprovalDropped.control")
}
func TestLean_Faults_LegacyApprovalDropped_control_here(t *testing.T) {
	c2101LegacyApprovalDropped.Check(t, "Workflow.Faults.LegacyApprovalDropped.control_here")
}

var c2101ApprovalUnbound = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ApprovalUnbound",
	"Workflow.Faults.ApprovalUnbound.fires",
	"Workflow.Faults.ApprovalUnbound.refutes",
	"Workflow.Faults.ApprovalUnbound.control",
	"Workflow.Faults.ApprovalUnbound.control_here")

func TestLean_Faults_ApprovalUnbound_fires(t *testing.T) {
	c2101ApprovalUnbound.Check(t, "Workflow.Faults.ApprovalUnbound.fires")
}
func TestLean_Faults_ApprovalUnbound_refutes(t *testing.T) {
	c2101ApprovalUnbound.Check(t, "Workflow.Faults.ApprovalUnbound.refutes")
}
func TestLean_Faults_ApprovalUnbound_control(t *testing.T) {
	c2101ApprovalUnbound.Check(t, "Workflow.Faults.ApprovalUnbound.control")
}
func TestLean_Faults_ApprovalUnbound_control_here(t *testing.T) {
	c2101ApprovalUnbound.Check(t, "Workflow.Faults.ApprovalUnbound.control_here")
}

var c2101SettleBindsTaskPull = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.SettleBindsTaskPull",
	"Workflow.Faults.SettleBindsTaskPull.fires",
	"Workflow.Faults.SettleBindsTaskPull.refutes",
	"Workflow.Faults.SettleBindsTaskPull.control",
	"Workflow.Faults.SettleBindsTaskPull.control_here")

func TestLean_Faults_SettleBindsTaskPull_fires(t *testing.T) {
	c2101SettleBindsTaskPull.Check(t, "Workflow.Faults.SettleBindsTaskPull.fires")
}
func TestLean_Faults_SettleBindsTaskPull_refutes(t *testing.T) {
	c2101SettleBindsTaskPull.Check(t, "Workflow.Faults.SettleBindsTaskPull.refutes")
}
func TestLean_Faults_SettleBindsTaskPull_control(t *testing.T) {
	c2101SettleBindsTaskPull.Check(t, "Workflow.Faults.SettleBindsTaskPull.control")
}
func TestLean_Faults_SettleBindsTaskPull_control_here(t *testing.T) {
	c2101SettleBindsTaskPull.Check(t, "Workflow.Faults.SettleBindsTaskPull.control_here")
}

var c2101RecordedResetsApprovedHead = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RecordedResetsApprovedHead",
	"Workflow.Faults.RecordedResetsApprovedHead.old_newWork_false",
	"Workflow.Faults.RecordedResetsApprovedHead.old_covers_new_work_resets_false",
	"Workflow.Faults.RecordedResetsApprovedHead.fires",
	"Workflow.Faults.RecordedResetsApprovedHead.refutes",
	"Workflow.Faults.RecordedResetsApprovedHead.control",
	"Workflow.Faults.RecordedResetsApprovedHead.control_here")

func TestLean_Faults_RecordedResetsApprovedHead_fires(t *testing.T) {
	c2101RecordedResetsApprovedHead.Check(t, "Workflow.Faults.RecordedResetsApprovedHead.fires")
}

func TestLean_Faults_RecordedResetsApprovedHead_refutes(t *testing.T) {
	c2101RecordedResetsApprovedHead.Check(t, "Workflow.Faults.RecordedResetsApprovedHead.refutes")
}

func TestLean_Faults_RecordedResetsApprovedHead_control(t *testing.T) {
	c2101RecordedResetsApprovedHead.Check(t, "Workflow.Faults.RecordedResetsApprovedHead.control")
}

func TestLean_Faults_RecordedResetsApprovedHead_control_here(t *testing.T) {
	c2101RecordedResetsApprovedHead.Check(t, "Workflow.Faults.RecordedResetsApprovedHead.control_here")
}

func TestLean_Faults_OwnApprovalAnyReview_old_stands_false(t *testing.T) {
	c2101OwnApprovalAnyReview.Check(t, "Workflow.Faults.OwnApprovalAnyReview.old_stands_false")
}

func TestLean_Faults_RecordedResetsApprovedHead_old_newWork_false(t *testing.T) {
	c2101RecordedResetsApprovedHead.Check(t, "Workflow.Faults.RecordedResetsApprovedHead.old_newWork_false")
}

func TestLean_Faults_RecordedResetsApprovedHead_old_covers_new_work_resets_false(t *testing.T) {
	c2101RecordedResetsApprovedHead.Check(t, "Workflow.Faults.RecordedResetsApprovedHead.old_covers_new_work_resets_false")
}

func TestLean_Faults_ResetKeepsApprovedHead_old_merging_false(t *testing.T) {
	c2101ResetKeepsApprovedHead.Check(t, "Workflow.Faults.ResetKeepsApprovedHead.old_merging_false")
}

func TestLean_Faults_ResetKeepsApprovedHead_old_off_false(t *testing.T) {
	c2101ResetKeepsApprovedHead.Check(t, "Workflow.Faults.ResetKeepsApprovedHead.old_off_false")
}

func TestLean_Witnesses_ApprovalBool_new_work_resets_old_false(t *testing.T) {
	approvalTable.Check(t, "Workflow.Witnesses.ApprovalBool.new_work_resets_old_false")
}

func TestLean_Witnesses_ApprovalBool_hold_words_old_false(t *testing.T) {
	approvalTable.Check(t, "Workflow.Witnesses.ApprovalBool.hold_words_old_false")
}
