//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var testingJudgement = leanlink.NewTheorems("../../lean", "Cores.Workflow.TestingJudgement",
	"Workflow.TestingRules.judge_waits_missing", "Workflow.TestingRules.judge_pass_iff_yes",
	"Workflow.TestingRules.judge_leavesCI_skips_ci", "Workflow.TestingRules.judge_former_head_fails_not_ended")

var testingRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.TestingRules",
	"Workflow.TestingRules.testing_rule", "Workflow.TestingRules.testingMoveOf_rule")

var testingLaws = leanlink.NewTheorems("../../lean", "Cores.Workflow.TestingLaws",
	"Workflow.TestingRules.fence_unmet_moves_nothing", "Workflow.TestingRules.early_fail_moves_nothing",
	"Workflow.TestingRules.tested_head_only", "Workflow.TestingRules.report_asks_bound",
	"Workflow.TestingRules.bound_told_once", "Workflow.TestingRules.serial_report_keeps_no_verdict",
	"Workflow.TestingRules.report_holds_bound", "Workflow.TestingRules.no_head_marks_bound",
	"Workflow.TestingRules.wait_bound_drops_its_wait", "Workflow.TestingRules.task_wait_decides_nothing",
	"Workflow.TestingRules.task_wait_bound_marks")

func TestLean_TestingRules_testing_rule(t *testing.T) {
	testingRules.Check(t, "Workflow.TestingRules.testing_rule")
}
func TestLean_TestingRules_testingMoveOf_rule(t *testing.T) {
	testingRules.Check(t, "Workflow.TestingRules.testingMoveOf_rule")
}
func TestLean_TestingRules_judge_waits_missing(t *testing.T) {
	testingJudgement.Check(t, "Workflow.TestingRules.judge_waits_missing")
}
func TestLean_TestingRules_judge_pass_iff_yes(t *testing.T) {
	testingJudgement.Check(t, "Workflow.TestingRules.judge_pass_iff_yes")
}
func TestLean_TestingRules_judge_leavesCI_skips_ci(t *testing.T) {
	testingJudgement.Check(t, "Workflow.TestingRules.judge_leavesCI_skips_ci")
}
func TestLean_TestingRules_judge_former_head_fails_not_ended(t *testing.T) {
	testingJudgement.Check(t, "Workflow.TestingRules.judge_former_head_fails_not_ended")
}
func TestLean_TestingRules_fence_unmet_moves_nothing(t *testing.T) {
	testingLaws.Check(t, "Workflow.TestingRules.fence_unmet_moves_nothing")
}
func TestLean_TestingRules_early_fail_moves_nothing(t *testing.T) {
	testingLaws.Check(t, "Workflow.TestingRules.early_fail_moves_nothing")
}
func TestLean_TestingRules_tested_head_only(t *testing.T) {
	testingLaws.Check(t, "Workflow.TestingRules.tested_head_only")
}
func TestLean_TestingRules_report_asks_bound(t *testing.T) {
	testingLaws.Check(t, "Workflow.TestingRules.report_asks_bound")
}
func TestLean_TestingRules_bound_told_once(t *testing.T) {
	testingLaws.Check(t, "Workflow.TestingRules.bound_told_once")
}
func TestLean_TestingRules_serial_report_keeps_no_verdict(t *testing.T) {
	testingLaws.Check(t, "Workflow.TestingRules.serial_report_keeps_no_verdict")
}
func TestLean_TestingRules_report_holds_bound(t *testing.T) {
	testingLaws.Check(t, "Workflow.TestingRules.report_holds_bound")
}
func TestLean_TestingRules_no_head_marks_bound(t *testing.T) {
	testingLaws.Check(t, "Workflow.TestingRules.no_head_marks_bound")
}
func TestLean_TestingRules_wait_bound_drops_its_wait(t *testing.T) {
	testingLaws.Check(t, "Workflow.TestingRules.wait_bound_drops_its_wait")
}
func TestLean_TestingRules_task_wait_decides_nothing(t *testing.T) {
	testingLaws.Check(t, "Workflow.TestingRules.task_wait_decides_nothing")
}
func TestLean_TestingRules_task_wait_bound_marks(t *testing.T) {
	testingLaws.Check(t, "Workflow.TestingRules.task_wait_bound_marks")
}

var testingTaskWaitIgnored = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.TestingTaskWaitIgnored",
	"Workflow.Faults.TestingTaskWaitIgnored.refutes", "Workflow.Faults.TestingTaskWaitIgnored.controls")

func TestLean_Faults_TestingTaskWaitIgnored_refutes(t *testing.T) {
	testingTaskWaitIgnored.Check(t, "Workflow.Faults.TestingTaskWaitIgnored.refutes")
}
func TestLean_Faults_TestingTaskWaitIgnored_controls(t *testing.T) {
	testingTaskWaitIgnored.Check(t, "Workflow.Faults.TestingTaskWaitIgnored.controls")
}

var testingTaskWaitUntold = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.TestingTaskWaitUntold",
	"Workflow.Faults.TestingTaskWaitUntold.refutes", "Workflow.Faults.TestingTaskWaitUntold.controls")

func TestLean_Faults_TestingTaskWaitUntold_refutes(t *testing.T) {
	testingTaskWaitUntold.Check(t, "Workflow.Faults.TestingTaskWaitUntold.refutes")
}
func TestLean_Faults_TestingTaskWaitUntold_controls(t *testing.T) {
	testingTaskWaitUntold.Check(t, "Workflow.Faults.TestingTaskWaitUntold.controls")
}

var testingBoundNotHeld = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.TestingBoundNotHeld",
	"Workflow.Faults.TestingBoundNotHeld.refutes", "Workflow.Faults.TestingBoundNotHeld.controls")

func TestLean_Faults_TestingBoundNotHeld_refutes(t *testing.T) {
	testingBoundNotHeld.Check(t, "Workflow.Faults.TestingBoundNotHeld.refutes")
}
func TestLean_Faults_TestingBoundNotHeld_controls(t *testing.T) {
	testingBoundNotHeld.Check(t, "Workflow.Faults.TestingBoundNotHeld.controls")
}

var testingNoHeadUnmarked = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.TestingNoHeadUnmarked",
	"Workflow.Faults.TestingNoHeadUnmarked.refutes", "Workflow.Faults.TestingNoHeadUnmarked.controls")

func TestLean_Faults_TestingNoHeadUnmarked_refutes(t *testing.T) {
	testingNoHeadUnmarked.Check(t, "Workflow.Faults.TestingNoHeadUnmarked.refutes")
}
func TestLean_Faults_TestingNoHeadUnmarked_controls(t *testing.T) {
	testingNoHeadUnmarked.Check(t, "Workflow.Faults.TestingNoHeadUnmarked.controls")
}

var testingBoundKept = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.TestingBoundKept",
	"Workflow.Faults.TestingBoundKept.refutes", "Workflow.Faults.TestingBoundKept.controls")

func TestLean_Faults_TestingBoundKept_refutes(t *testing.T) {
	testingBoundKept.Check(t, "Workflow.Faults.TestingBoundKept.refutes")
}
func TestLean_Faults_TestingBoundKept_controls(t *testing.T) {
	testingBoundKept.Check(t, "Workflow.Faults.TestingBoundKept.controls")
}

var testingSkipsMissing = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.TestingSkipsMissing",
	"Workflow.Faults.TestingSkipsMissing.refutes", "Workflow.Faults.TestingSkipsMissing.controls")

func TestLean_Faults_TestingSkipsMissing_refutes(t *testing.T) {
	testingSkipsMissing.Check(t, "Workflow.Faults.TestingSkipsMissing.refutes")
}
func TestLean_Faults_TestingSkipsMissing_controls(t *testing.T) {
	testingSkipsMissing.Check(t, "Workflow.Faults.TestingSkipsMissing.controls")
}

var testingLeavesCIOn = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.TestingLeavesCIOn",
	"Workflow.Faults.TestingLeavesCIOn.refutes", "Workflow.Faults.TestingLeavesCIOn.controls")

func TestLean_Faults_TestingLeavesCIOn_refutes(t *testing.T) {
	testingLeavesCIOn.Check(t, "Workflow.Faults.TestingLeavesCIOn.refutes")
}
func TestLean_Faults_TestingLeavesCIOn_controls(t *testing.T) {
	testingLeavesCIOn.Check(t, "Workflow.Faults.TestingLeavesCIOn.controls")
}

var testingBelowFence = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.TestingBelowFence",
	"Workflow.Faults.TestingBelowFence.refutes", "Workflow.Faults.TestingBelowFence.controls")

func TestLean_Faults_TestingBelowFence_refutes(t *testing.T) {
	testingBelowFence.Check(t, "Workflow.Faults.TestingBelowFence.refutes")
}
func TestLean_Faults_TestingBelowFence_controls(t *testing.T) {
	testingBelowFence.Check(t, "Workflow.Faults.TestingBelowFence.controls")
}

var testingPullHead = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.TestingPullHead",
	"Workflow.Faults.TestingPullHead.refutes", "Workflow.Faults.TestingPullHead.controls")

func TestLean_Faults_TestingPullHead_refutes(t *testing.T) {
	testingPullHead.Check(t, "Workflow.Faults.TestingPullHead.refutes")
}
func TestLean_Faults_TestingPullHead_controls(t *testing.T) {
	testingPullHead.Check(t, "Workflow.Faults.TestingPullHead.controls")
}

var testingFailsNoRead = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.TestingFailsNoRead",
	"Workflow.Faults.TestingFailsNoRead.refutes", "Workflow.Faults.TestingFailsNoRead.controls")

func TestLean_Faults_TestingFailsNoRead_refutes(t *testing.T) {
	testingFailsNoRead.Check(t, "Workflow.Faults.TestingFailsNoRead.refutes")
}
func TestLean_Faults_TestingFailsNoRead_controls(t *testing.T) {
	testingFailsNoRead.Check(t, "Workflow.Faults.TestingFailsNoRead.controls")
}

var testingEarlyFail = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.TestingEarlyFail",
	"Workflow.Faults.TestingEarlyFail.refutes", "Workflow.Faults.TestingEarlyFail.controls")

func TestLean_Faults_TestingEarlyFail_refutes(t *testing.T) {
	testingEarlyFail.Check(t, "Workflow.Faults.TestingEarlyFail.refutes")
}
func TestLean_Faults_TestingEarlyFail_controls(t *testing.T) {
	testingEarlyFail.Check(t, "Workflow.Faults.TestingEarlyFail.controls")
}

var testingKeepsPass = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.TestingKeepsPass",
	"Workflow.Faults.TestingKeepsPass.refutes", "Workflow.Faults.TestingKeepsPass.controls")

func TestLean_Faults_TestingKeepsPass_refutes(t *testing.T) {
	testingKeepsPass.Check(t, "Workflow.Faults.TestingKeepsPass.refutes")
}
func TestLean_Faults_TestingKeepsPass_controls(t *testing.T) {
	testingKeepsPass.Check(t, "Workflow.Faults.TestingKeepsPass.controls")
}

var testingBoundTwice = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.TestingBoundTwice",
	"Workflow.Faults.TestingBoundTwice.refutes", "Workflow.Faults.TestingBoundTwice.controls")

func TestLean_Faults_TestingBoundTwice_refutes(t *testing.T) {
	testingBoundTwice.Check(t, "Workflow.Faults.TestingBoundTwice.refutes")
}
func TestLean_Faults_TestingBoundTwice_controls(t *testing.T) {
	testingBoundTwice.Check(t, "Workflow.Faults.TestingBoundTwice.controls")
}

var testingNoBound = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.TestingNoBound",
	"Workflow.Faults.TestingNoBound.refutes", "Workflow.Faults.TestingNoBound.controls")

func TestLean_Faults_TestingNoBound_refutes(t *testing.T) {
	testingNoBound.Check(t, "Workflow.Faults.TestingNoBound.refutes")
}
func TestLean_Faults_TestingNoBound_controls(t *testing.T) {
	testingNoBound.Check(t, "Workflow.Faults.TestingNoBound.controls")
}
