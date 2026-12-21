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
	"Workflow.ApprovalBool.tellMerger_requires_approval",
	"Workflow.ApprovalBool.tellMerger_reviewerless_uses_loaded_head",
	"Workflow.ApprovalBool.step_reset_reads_no",
	"Workflow.ApprovalBool.step_yes_only_by_approving_review",
	"Workflow.ApprovalBool.step_merge_of_main_keeps",
	"Workflow.ApprovalBool.step_base_change_keeps",
	"Workflow.ApprovalBool.step_frame",
	"Workflow.ApprovalBool.roundEvent_review",
	"Workflow.ApprovalBool.pullRequestStep_review",
	"Workflow.ApprovalBool.changeOn_frame",
	"Workflow.ApprovalBool.gatePull_approval",
	"Workflow.ApprovalBool.resetBy_change_isSome")

func TestLean_ApprovalBool_tellMerger_requires_approval(t *testing.T) {
	approvalBool.Check(t, "Workflow.ApprovalBool.tellMerger_requires_approval")
}
func TestLean_ApprovalBool_tellMerger_reviewerless_uses_loaded_head(t *testing.T) {
	approvalBool.Check(t, "Workflow.ApprovalBool.tellMerger_reviewerless_uses_loaded_head")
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
func TestLean_ApprovalBool_roundEvent_review(t *testing.T) {
	approvalBool.Check(t, "Workflow.ApprovalBool.roundEvent_review")
}
func TestLean_ApprovalBool_pullRequestStep_review(t *testing.T) {
	approvalBool.Check(t, "Workflow.ApprovalBool.pullRequestStep_review")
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
	"Workflow.Witnesses.ApprovalBool.new_work_resets",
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
