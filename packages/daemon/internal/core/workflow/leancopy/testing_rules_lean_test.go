//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var testingRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.TestingRules",
	"Workflow.TestingRules.testing_rule", "Workflow.TestingRules.testingMoveOf_rule",
	"Workflow.TestingRules.judge_waits_missing", "Workflow.TestingRules.judge_pass_iff_yes",
	"Workflow.TestingRules.judge_leavesCI_skips_ci", "Workflow.TestingRules.judge_former_head_fails_not_ended",
	"Workflow.TestingRules.fence_unmet_moves_nothing", "Workflow.TestingRules.early_fail_moves_nothing",
	"Workflow.TestingRules.tested_head_only", "Workflow.TestingRules.report_asks_bound",
	"Workflow.TestingRules.bound_told_once", "Workflow.TestingRules.serial_report_keeps_no_verdict")

func TestLean_TestingRules_testing_rule(t *testing.T) {
	testingRules.Check(t, "Workflow.TestingRules.testing_rule")
}
func TestLean_TestingRules_testingMoveOf_rule(t *testing.T) {
	testingRules.Check(t, "Workflow.TestingRules.testingMoveOf_rule")
}
func TestLean_TestingRules_judge_waits_missing(t *testing.T) {
	testingRules.Check(t, "Workflow.TestingRules.judge_waits_missing")
}
func TestLean_TestingRules_judge_pass_iff_yes(t *testing.T) {
	testingRules.Check(t, "Workflow.TestingRules.judge_pass_iff_yes")
}
func TestLean_TestingRules_judge_leavesCI_skips_ci(t *testing.T) {
	testingRules.Check(t, "Workflow.TestingRules.judge_leavesCI_skips_ci")
}
func TestLean_TestingRules_judge_former_head_fails_not_ended(t *testing.T) {
	testingRules.Check(t, "Workflow.TestingRules.judge_former_head_fails_not_ended")
}
func TestLean_TestingRules_fence_unmet_moves_nothing(t *testing.T) {
	testingRules.Check(t, "Workflow.TestingRules.fence_unmet_moves_nothing")
}
func TestLean_TestingRules_early_fail_moves_nothing(t *testing.T) {
	testingRules.Check(t, "Workflow.TestingRules.early_fail_moves_nothing")
}
func TestLean_TestingRules_tested_head_only(t *testing.T) {
	testingRules.Check(t, "Workflow.TestingRules.tested_head_only")
}
func TestLean_TestingRules_report_asks_bound(t *testing.T) {
	testingRules.Check(t, "Workflow.TestingRules.report_asks_bound")
}
func TestLean_TestingRules_bound_told_once(t *testing.T) {
	testingRules.Check(t, "Workflow.TestingRules.bound_told_once")
}
func TestLean_TestingRules_serial_report_keeps_no_verdict(t *testing.T) {
	testingRules.Check(t, "Workflow.TestingRules.serial_report_keeps_no_verdict")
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
