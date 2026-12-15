//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var c5Helpers = leanlink.NewTheorems("../../lean", "Cores.Workflow.C5",
	"Workflow.step_good", "Workflow.Ok.enter", "Workflow.Ok.returnWork",
	"Workflow.ok_moot_owe_frame", "Workflow.ok_moot_mergeBase", "Workflow.ok_moot_takeMerge",
	"Workflow.merge_take_cause_coverage", "Workflow.merge_base_cause_coverage",
	"Workflow.merged_with_owed_refutes_old_moot_contract", "Workflow.workflow_moot_kind", "Workflow.workflow_moot_reason")

var c5Frames = leanlink.NewTheorems("../../lean", "Cores.Workflow.C5Frames",
	"Workflow.C5Frames.lines_refl", "Workflow.C5Frames.linked_of_fields", "Workflow.C5Frames.linked_getD",
	"Workflow.C5Frames.lines_putTask", "Workflow.C5Frames.linked_merging", "Workflow.C5Frames.linked_forIn",
	"Workflow.C5Frames.countRound_fields", "Workflow.C5Frames.linked_countRound")

var c5ResendFault = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.OpenOnResend",
	"Workflow.Faults.OpenOnResend.refutes_open_once")

func TestLean_step_good(t *testing.T)         { c5Helpers.Check(t, "Workflow.step_good") }
func TestLean_Ok_enter(t *testing.T)          { c5Helpers.Check(t, "Workflow.Ok.enter") }
func TestLean_Ok_returnWork(t *testing.T)     { c5Helpers.Check(t, "Workflow.Ok.returnWork") }
func TestLean_ok_moot_owe_frame(t *testing.T) { c5Helpers.Check(t, "Workflow.ok_moot_owe_frame") }
func TestLean_ok_moot_mergeBase(t *testing.T) { c5Helpers.Check(t, "Workflow.ok_moot_mergeBase") }
func TestLean_ok_moot_takeMerge(t *testing.T) { c5Helpers.Check(t, "Workflow.ok_moot_takeMerge") }
func TestLean_merge_take_cause_coverage(t *testing.T) {
	c5Helpers.Check(t, "Workflow.merge_take_cause_coverage")
}
func TestLean_merge_base_cause_coverage(t *testing.T) {
	c5Helpers.Check(t, "Workflow.merge_base_cause_coverage")
}
func TestLean_merged_with_owed_refutes_old_moot_contract(t *testing.T) {
	c5Helpers.Check(t, "Workflow.merged_with_owed_refutes_old_moot_contract")
}
func TestLean_workflow_moot_kind(t *testing.T)   { c5Helpers.Check(t, "Workflow.workflow_moot_kind") }
func TestLean_workflow_moot_reason(t *testing.T) { c5Helpers.Check(t, "Workflow.workflow_moot_reason") }
func TestLean_C5Frames_lines_refl(t *testing.T)  { c5Frames.Check(t, "Workflow.C5Frames.lines_refl") }
func TestLean_C5Frames_linked_of_fields(t *testing.T) {
	c5Frames.Check(t, "Workflow.C5Frames.linked_of_fields")
}
func TestLean_C5Frames_linked_getD(t *testing.T) { c5Frames.Check(t, "Workflow.C5Frames.linked_getD") }
func TestLean_C5Frames_lines_putTask(t *testing.T) {
	c5Frames.Check(t, "Workflow.C5Frames.lines_putTask")
}
func TestLean_C5Frames_linked_merging(t *testing.T) {
	c5Frames.Check(t, "Workflow.C5Frames.linked_merging")
}
func TestLean_C5Frames_linked_forIn(t *testing.T) {
	c5Frames.Check(t, "Workflow.C5Frames.linked_forIn")
}
func TestLean_C5Frames_countRound_fields(t *testing.T) {
	c5Frames.Check(t, "Workflow.C5Frames.countRound_fields")
}
func TestLean_C5Frames_linked_countRound(t *testing.T) {
	c5Frames.Check(t, "Workflow.C5Frames.linked_countRound")
}
func TestLean_OpenOnResend_refutes_open_once(t *testing.T) {
	c5ResendFault.Check(t, "Workflow.Faults.OpenOnResend.refutes_open_once")
}
