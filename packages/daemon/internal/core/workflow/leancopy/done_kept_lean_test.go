//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

// Guarantees 7a and 8a (INFRA-6532, the statements LEGION agreed at 2026-12-18 01:12Z): Cores/Workflow/DoneKept.lean.

var doneKept = leanlink.NewTheorems("../../lean", "Cores.Workflow.DoneKept",
	"Workflow.DoneKept.step_keeps_tasks", "Workflow.DoneKept.run_keeps_tasks")

func TestLean_DoneKept_step_keeps_tasks(t *testing.T) {
	doneKept.Check(t, "Workflow.DoneKept.step_keeps_tasks")
}
func TestLean_DoneKept_run_keeps_tasks(t *testing.T) {
	doneKept.Check(t, "Workflow.DoneKept.run_keeps_tasks")
}

var doneKeptStep = leanlink.NewTheorems("../../lean", "Cores.Workflow.DoneKeptStep",
	"Workflow.unattested_done_past_last", "Workflow.run_done_as_r7")

func TestLean_unattested_done_past_last(t *testing.T) {
	doneKeptStep.Check(t, "Workflow.unattested_done_past_last")
}
func TestLean_run_done_as_r7(t *testing.T) { doneKeptStep.Check(t, "Workflow.run_done_as_r7") }

var mergeDoneStep = leanlink.NewTheorems("../../lean", "Cores.Workflow.MergeDoneStep",
	"Workflow.merging_done_on_main", "Workflow.run_merging_done_on_main", "Workflow.done_only_as_r7")

func TestLean_merging_done_on_main(t *testing.T) {
	mergeDoneStep.Check(t, "Workflow.merging_done_on_main")
}
func TestLean_run_merging_done_on_main(t *testing.T) {
	mergeDoneStep.Check(t, "Workflow.run_merging_done_on_main")
}
func TestLean_done_only_as_r7(t *testing.T) { mergeDoneStep.Check(t, "Workflow.done_only_as_r7") }

var dropsTasks = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.DropsTasks",
	"Workflow.Faults.DropsTasks.copy_keeps", "Workflow.Faults.DropsTasks.control",
	"Workflow.Faults.DropsTasks.undone_fires", "Workflow.Faults.DropsTasks.undone_refuted",
	"Workflow.Faults.DropsTasks.unimplemented_fires", "Workflow.Faults.DropsTasks.unimplemented_refuted")

func TestLean_Faults_DropsTasks_copy_keeps(t *testing.T) {
	dropsTasks.Check(t, "Workflow.Faults.DropsTasks.copy_keeps")
}
func TestLean_Faults_DropsTasks_control(t *testing.T) {
	dropsTasks.Check(t, "Workflow.Faults.DropsTasks.control")
}
func TestLean_Faults_DropsTasks_undone_fires(t *testing.T) {
	dropsTasks.Check(t, "Workflow.Faults.DropsTasks.undone_fires")
}
func TestLean_Faults_DropsTasks_undone_refuted(t *testing.T) {
	dropsTasks.Check(t, "Workflow.Faults.DropsTasks.undone_refuted")
}
func TestLean_Faults_DropsTasks_unimplemented_fires(t *testing.T) {
	dropsTasks.Check(t, "Workflow.Faults.DropsTasks.unimplemented_fires")
}
func TestLean_Faults_DropsTasks_unimplemented_refuted(t *testing.T) {
	dropsTasks.Check(t, "Workflow.Faults.DropsTasks.unimplemented_refuted")
}

var doneEarly = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.DoneEarly",
	"Workflow.Faults.DoneEarly.control", "Workflow.Faults.DoneEarly.copy_moves", "Workflow.Faults.DoneEarly.fires",
	"Workflow.Faults.DoneEarly.refuted")

func TestLean_Faults_DoneEarly_control(t *testing.T) {
	doneEarly.Check(t, "Workflow.Faults.DoneEarly.control")
}
func TestLean_Faults_DoneEarly_copy_moves(t *testing.T) {
	doneEarly.Check(t, "Workflow.Faults.DoneEarly.copy_moves")
}
func TestLean_Faults_DoneEarly_fires(t *testing.T) {
	doneEarly.Check(t, "Workflow.Faults.DoneEarly.fires")
}
func TestLean_Faults_DoneEarly_refuted(t *testing.T) {
	doneEarly.Check(t, "Workflow.Faults.DoneEarly.refuted")
}

// 7a(1) at the passed head (#10082's Lean reviewer, finding B2; LEGION 2026-12-18 23:14Z).
var doneOnStalePass = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.DoneOnStalePass",
	"Workflow.Faults.DoneOnStalePass.copy_keeps_passed", "Workflow.Faults.DoneOnStalePass.fires",
	"Workflow.Faults.DoneOnStalePass.meets_no_head", "Workflow.Faults.DoneOnStalePass.attester_head_accepts",
	"Workflow.Faults.DoneOnStalePass.refuted", "Workflow.Faults.DoneOnStalePass.control",
	"Workflow.Faults.DoneOnStalePass.control_here")

func TestLean_Faults_DoneOnStalePass_copy_keeps_passed(t *testing.T) {
	doneOnStalePass.Check(t, "Workflow.Faults.DoneOnStalePass.copy_keeps_passed")
}
func TestLean_Faults_DoneOnStalePass_fires(t *testing.T) {
	doneOnStalePass.Check(t, "Workflow.Faults.DoneOnStalePass.fires")
}
func TestLean_Faults_DoneOnStalePass_meets_no_head(t *testing.T) {
	doneOnStalePass.Check(t, "Workflow.Faults.DoneOnStalePass.meets_no_head")
}
func TestLean_Faults_DoneOnStalePass_attester_head_accepts(t *testing.T) {
	doneOnStalePass.Check(t, "Workflow.Faults.DoneOnStalePass.attester_head_accepts")
}
func TestLean_Faults_DoneOnStalePass_refuted(t *testing.T) {
	doneOnStalePass.Check(t, "Workflow.Faults.DoneOnStalePass.refuted")
}
func TestLean_Faults_DoneOnStalePass_control(t *testing.T) {
	doneOnStalePass.Check(t, "Workflow.Faults.DoneOnStalePass.control")
}
func TestLean_Faults_DoneOnStalePass_control_here(t *testing.T) {
	doneOnStalePass.Check(t, "Workflow.Faults.DoneOnStalePass.control_here")
}

var mergeTakenOffMain = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.MergeTakenOffMain",
	"Workflow.Faults.MergeTakenOffMain.control", "Workflow.Faults.MergeTakenOffMain.one_fires",
	"Workflow.Faults.MergeTakenOffMain.copy_owes_one", "Workflow.Faults.MergeTakenOffMain.one_refuted",
	"Workflow.Faults.MergeTakenOffMain.takes_own_merge", "Workflow.Faults.MergeTakenOffMain.two_fires",
	"Workflow.Faults.MergeTakenOffMain.copy_owes_two", "Workflow.Faults.MergeTakenOffMain.two_refuted")

func TestLean_Faults_MergeTakenOffMain_control(t *testing.T) {
	mergeTakenOffMain.Check(t, "Workflow.Faults.MergeTakenOffMain.control")
}
func TestLean_Faults_MergeTakenOffMain_one_fires(t *testing.T) {
	mergeTakenOffMain.Check(t, "Workflow.Faults.MergeTakenOffMain.one_fires")
}
func TestLean_Faults_MergeTakenOffMain_copy_owes_one(t *testing.T) {
	mergeTakenOffMain.Check(t, "Workflow.Faults.MergeTakenOffMain.copy_owes_one")
}
func TestLean_Faults_MergeTakenOffMain_one_refuted(t *testing.T) {
	mergeTakenOffMain.Check(t, "Workflow.Faults.MergeTakenOffMain.one_refuted")
}
func TestLean_Faults_MergeTakenOffMain_takes_own_merge(t *testing.T) {
	mergeTakenOffMain.Check(t, "Workflow.Faults.MergeTakenOffMain.takes_own_merge")
}
func TestLean_Faults_MergeTakenOffMain_two_fires(t *testing.T) {
	mergeTakenOffMain.Check(t, "Workflow.Faults.MergeTakenOffMain.two_fires")
}
func TestLean_Faults_MergeTakenOffMain_copy_owes_two(t *testing.T) {
	mergeTakenOffMain.Check(t, "Workflow.Faults.MergeTakenOffMain.copy_owes_two")
}
func TestLean_Faults_MergeTakenOffMain_two_refuted(t *testing.T) {
	mergeTakenOffMain.Check(t, "Workflow.Faults.MergeTakenOffMain.two_refuted")
}

var doneUnattested = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.DoneUnattested",
	"Workflow.Witnesses.DoneUnattested.dropped_done", "Workflow.Witnesses.DoneUnattested.dropped_attested",
	"Workflow.Witnesses.DoneUnattested.retyped_done", "Workflow.Witnesses.DoneUnattested.retyped_attested",
	"Workflow.Witnesses.DoneUnattested.kept_passed")

func TestLean_Witnesses_DoneUnattested_dropped_done(t *testing.T) {
	doneUnattested.Check(t, "Workflow.Witnesses.DoneUnattested.dropped_done")
}
func TestLean_Witnesses_DoneUnattested_dropped_attested(t *testing.T) {
	doneUnattested.Check(t, "Workflow.Witnesses.DoneUnattested.dropped_attested")
}
func TestLean_Witnesses_DoneUnattested_retyped_done(t *testing.T) {
	doneUnattested.Check(t, "Workflow.Witnesses.DoneUnattested.retyped_done")
}
func TestLean_Witnesses_DoneUnattested_retyped_attested(t *testing.T) {
	doneUnattested.Check(t, "Workflow.Witnesses.DoneUnattested.retyped_attested")
}
func TestLean_Witnesses_DoneUnattested_kept_passed(t *testing.T) {
	doneUnattested.Check(t, "Workflow.Witnesses.DoneUnattested.kept_passed")
}
