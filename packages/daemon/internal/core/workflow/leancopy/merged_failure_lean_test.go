//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

// The theorems of R7's standing failure of work on main (INFRA-3570 spec v129 R7, INFRA-6532): the statement's read of
// the failure (MergedNeverBack), its proof over the copy's step (MergedFailureStandsStep and the modules it rests on),
// its witnesses and controls, and the planted faults it refutes.

var mfMergedNeverBack = leanlink.NewTheorems("../../lean", "Cores.Workflow.MergedNeverBack",
	"Workflow.MergedNeverBack.namedFailed_writtenRow")

func TestLean_MergedNeverBack_namedFailed_writtenRow(t *testing.T) {
	mfMergedNeverBack.Check(t, "Workflow.MergedNeverBack.namedFailed_writtenRow")
}

var mfStandsStep = leanlink.NewTheorems("../../lean", "Cores.Workflow.MergedFailureStandsStep",
	"Workflow.step_merged_never_back", "Workflow.MergedFailureStandsStep.step_merged_failure_stands")

func TestLean_step_merged_never_back(t *testing.T) {
	mfStandsStep.Check(t, "Workflow.step_merged_never_back")
}
func TestLean_MergedFailureStandsStep_step_merged_failure_stands(t *testing.T) {
	mfStandsStep.Check(t, "Workflow.MergedFailureStandsStep.step_merged_failure_stands")
}

var mfKept = leanlink.NewTheorems("../../lean", "Cores.Workflow.MergedFailureKept",
	"Workflow.MergedFailureKept.evidence_kept")

func TestLean_MergedFailureKept_evidence_kept(t *testing.T) {
	mfKept.Check(t, "Workflow.MergedFailureKept.evidence_kept")
}

var mfJoin = leanlink.NewTheorems("../../lean", "Cores.Workflow.MergedFailureJoin",
	"Workflow.MergedFailureJoin.joinedCurrent_report")

func TestLean_MergedFailureJoin_joinedCurrent_report(t *testing.T) {
	mfJoin.Check(t, "Workflow.MergedFailureJoin.joinedCurrent_report")
}

var mfFrames = leanlink.NewTheorems("../../lean", "Cores.Workflow.MergedFailureFrames",
	"Workflow.MergedFailureFrames.KindsKept.trans", "Workflow.MergedFailureFrames.kindsKept_moveOn",
	"Workflow.MergedFailureFrames.kindsKept_rateStep", "Workflow.MergedFailureFrames.kindsKept_readStep",
	"Workflow.MergedFailureFrames.kindsKept_settleAttestations", "Workflow.MergedFailureFrames.endSteps_moveOn",
	"Workflow.MergedFailureFrames.rowAt_moveOn", "Workflow.MergedFailureFrames.rowAt_settleAttestations",
	"Workflow.MergedFailureFrames.entryRun_moveOn", "Workflow.MergedFailureFrames.task_moveOn",
	"Workflow.MergedFailureFrames.endSteps_settleAttestations", "Workflow.MergedFailureFrames.task_settleAttestations",
	"Workflow.MergedFailureFrames.Counter.rowAt_moveOn_needs_distinctTasks",
	"Workflow.MergedFailureFrames.Counter.rowAt_moveOn_needs_place_above_min",
	"Workflow.MergedFailureFrames.Counter.entryRun_moveOn_needs_distinctTasks",
	"Workflow.MergedFailureFrames.Counter.entryRun_moveOn_needs_place_above_min",
	"Workflow.MergedFailureFrames.Counter.rowAt_settleAttestations_needs_distinctTasks")

func TestLean_MergedFailureFrames_KindsKept_trans(t *testing.T) {
	mfFrames.Check(t, "Workflow.MergedFailureFrames.KindsKept.trans")
}
func TestLean_MergedFailureFrames_kindsKept_moveOn(t *testing.T) {
	mfFrames.Check(t, "Workflow.MergedFailureFrames.kindsKept_moveOn")
}
func TestLean_MergedFailureFrames_kindsKept_rateStep(t *testing.T) {
	mfFrames.Check(t, "Workflow.MergedFailureFrames.kindsKept_rateStep")
}
func TestLean_MergedFailureFrames_kindsKept_readStep(t *testing.T) {
	mfFrames.Check(t, "Workflow.MergedFailureFrames.kindsKept_readStep")
}
func TestLean_MergedFailureFrames_kindsKept_settleAttestations(t *testing.T) {
	mfFrames.Check(t, "Workflow.MergedFailureFrames.kindsKept_settleAttestations")
}
func TestLean_MergedFailureFrames_endSteps_moveOn(t *testing.T) {
	mfFrames.Check(t, "Workflow.MergedFailureFrames.endSteps_moveOn")
}
func TestLean_MergedFailureFrames_rowAt_moveOn(t *testing.T) {
	mfFrames.Check(t, "Workflow.MergedFailureFrames.rowAt_moveOn")
}
func TestLean_MergedFailureFrames_rowAt_settleAttestations(t *testing.T) {
	mfFrames.Check(t, "Workflow.MergedFailureFrames.rowAt_settleAttestations")
}
func TestLean_MergedFailureFrames_entryRun_moveOn(t *testing.T) {
	mfFrames.Check(t, "Workflow.MergedFailureFrames.entryRun_moveOn")
}
func TestLean_MergedFailureFrames_task_moveOn(t *testing.T) {
	mfFrames.Check(t, "Workflow.MergedFailureFrames.task_moveOn")
}
func TestLean_MergedFailureFrames_endSteps_settleAttestations(t *testing.T) {
	mfFrames.Check(t, "Workflow.MergedFailureFrames.endSteps_settleAttestations")
}
func TestLean_MergedFailureFrames_task_settleAttestations(t *testing.T) {
	mfFrames.Check(t, "Workflow.MergedFailureFrames.task_settleAttestations")
}
func TestLean_MergedFailureFrames_Counter_rowAt_moveOn_needs_distinctTasks(t *testing.T) {
	mfFrames.Check(t, "Workflow.MergedFailureFrames.Counter.rowAt_moveOn_needs_distinctTasks")
}
func TestLean_MergedFailureFrames_Counter_rowAt_moveOn_needs_place_above_min(t *testing.T) {
	mfFrames.Check(t, "Workflow.MergedFailureFrames.Counter.rowAt_moveOn_needs_place_above_min")
}
func TestLean_MergedFailureFrames_Counter_entryRun_moveOn_needs_distinctTasks(t *testing.T) {
	mfFrames.Check(t, "Workflow.MergedFailureFrames.Counter.entryRun_moveOn_needs_distinctTasks")
}
func TestLean_MergedFailureFrames_Counter_entryRun_moveOn_needs_place_above_min(t *testing.T) {
	mfFrames.Check(t, "Workflow.MergedFailureFrames.Counter.entryRun_moveOn_needs_place_above_min")
}
func TestLean_MergedFailureFrames_Counter_rowAt_settleAttestations_needs_distinctTasks(t *testing.T) {
	mfFrames.Check(t, "Workflow.MergedFailureFrames.Counter.rowAt_settleAttestations_needs_distinctTasks")
}

var mfOwnMainFailure = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.OwnMainFailure",
	"Workflow.Witnesses.OwnMainFailure.own_failure_stands")

func TestLean_Witnesses_OwnMainFailure_own_failure_stands(t *testing.T) {
	mfOwnMainFailure.Check(t, "Workflow.Witnesses.OwnMainFailure.own_failure_stands")
}

var mfEvidence = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.MergedFailureEvidence",
	"Workflow.Witnesses.MergedFailureEvidence.newer_evidence_kept",
	"Workflow.Witnesses.MergedFailureEvidence.stale_join_clears_report",
	"Workflow.Witnesses.MergedFailureEvidence.stale_join_control",
	"Workflow.Witnesses.MergedFailureEvidence.moved_join_control",
	"Workflow.Witnesses.MergedFailureEvidence.moved_marker_control",
	"Workflow.Witnesses.MergedFailureEvidence.old_later_row_keeps_marker",
	"Workflow.Witnesses.MergedFailureEvidence.mixed_next_failure_recovers",
	"Workflow.Witnesses.MergedFailureEvidence.duplicate_row_shadows_report",
	"Workflow.Witnesses.MergedFailureEvidence.duplicate_evidence_shadows_failure",
	"Workflow.Witnesses.MergedFailureEvidence.missing_source_run_taken",
	"Workflow.Witnesses.MergedFailureEvidence.started_run_ends_no_run_marker",
	"Workflow.Witnesses.MergedFailureEvidence.no_commit_defect_head",
	"Workflow.Witnesses.MergedFailureEvidence.held_failure_has_no_end",
	"Workflow.Witnesses.MergedFailureEvidence.joined_mark_holds",
	"Workflow.Witnesses.MergedFailureEvidence.unread_no_run_mark_rejoins",
	"Workflow.Witnesses.MergedFailureEvidence.left_main_rejoins",
	"Workflow.Witnesses.MergedFailureEvidence.own_leaves_main_control",
	"Workflow.Witnesses.MergedFailureEvidence.gate_opened_failure_ends_failed")

func TestLean_Witnesses_MergedFailureEvidence_newer_evidence_kept(t *testing.T) {
	mfEvidence.Check(t, "Workflow.Witnesses.MergedFailureEvidence.newer_evidence_kept")
}
func TestLean_Witnesses_MergedFailureEvidence_stale_join_clears_report(t *testing.T) {
	mfEvidence.Check(t, "Workflow.Witnesses.MergedFailureEvidence.stale_join_clears_report")
}
func TestLean_Witnesses_MergedFailureEvidence_stale_join_control(t *testing.T) {
	mfEvidence.Check(t, "Workflow.Witnesses.MergedFailureEvidence.stale_join_control")
}
func TestLean_Witnesses_MergedFailureEvidence_moved_join_control(t *testing.T) {
	mfEvidence.Check(t, "Workflow.Witnesses.MergedFailureEvidence.moved_join_control")
}
func TestLean_Witnesses_MergedFailureEvidence_moved_marker_control(t *testing.T) {
	mfEvidence.Check(t, "Workflow.Witnesses.MergedFailureEvidence.moved_marker_control")
}
func TestLean_Witnesses_MergedFailureEvidence_old_later_row_keeps_marker(t *testing.T) {
	mfEvidence.Check(t, "Workflow.Witnesses.MergedFailureEvidence.old_later_row_keeps_marker")
}
func TestLean_Witnesses_MergedFailureEvidence_mixed_next_failure_recovers(t *testing.T) {
	mfEvidence.Check(t, "Workflow.Witnesses.MergedFailureEvidence.mixed_next_failure_recovers")
}
func TestLean_Witnesses_MergedFailureEvidence_duplicate_row_shadows_report(t *testing.T) {
	mfEvidence.Check(t, "Workflow.Witnesses.MergedFailureEvidence.duplicate_row_shadows_report")
}
func TestLean_Witnesses_MergedFailureEvidence_duplicate_evidence_shadows_failure(t *testing.T) {
	mfEvidence.Check(t, "Workflow.Witnesses.MergedFailureEvidence.duplicate_evidence_shadows_failure")
}
func TestLean_Witnesses_MergedFailureEvidence_missing_source_run_taken(t *testing.T) {
	mfEvidence.Check(t, "Workflow.Witnesses.MergedFailureEvidence.missing_source_run_taken")
}
func TestLean_Witnesses_MergedFailureEvidence_started_run_ends_no_run_marker(t *testing.T) {
	mfEvidence.Check(t, "Workflow.Witnesses.MergedFailureEvidence.started_run_ends_no_run_marker")
}
func TestLean_Witnesses_MergedFailureEvidence_no_commit_defect_head(t *testing.T) {
	mfEvidence.Check(t, "Workflow.Witnesses.MergedFailureEvidence.no_commit_defect_head")
}
func TestLean_Witnesses_MergedFailureEvidence_held_failure_has_no_end(t *testing.T) {
	mfEvidence.Check(t, "Workflow.Witnesses.MergedFailureEvidence.held_failure_has_no_end")
}
func TestLean_Witnesses_MergedFailureEvidence_joined_mark_holds(t *testing.T) {
	mfEvidence.Check(t, "Workflow.Witnesses.MergedFailureEvidence.joined_mark_holds")
}
func TestLean_Witnesses_MergedFailureEvidence_unread_no_run_mark_rejoins(t *testing.T) {
	mfEvidence.Check(t, "Workflow.Witnesses.MergedFailureEvidence.unread_no_run_mark_rejoins")
}
func TestLean_Witnesses_MergedFailureEvidence_left_main_rejoins(t *testing.T) {
	mfEvidence.Check(t, "Workflow.Witnesses.MergedFailureEvidence.left_main_rejoins")
}
func TestLean_Witnesses_MergedFailureEvidence_own_leaves_main_control(t *testing.T) {
	mfEvidence.Check(t, "Workflow.Witnesses.MergedFailureEvidence.own_leaves_main_control")
}
func TestLean_Witnesses_MergedFailureEvidence_gate_opened_failure_ends_failed(t *testing.T) {
	mfEvidence.Check(t, "Workflow.Witnesses.MergedFailureEvidence.gate_opened_failure_ends_failed")
}

var mfRefusedPlant = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.MergedFailureRefusedPlant",
	"Workflow.Faults.MergedFailureRefusedPlant.plant_refuses", "Workflow.Faults.MergedFailureRefusedPlant.refutes",
	"Workflow.Faults.MergedFailureRefusedPlant.controls_f3", "Workflow.Faults.MergedFailureRefusedPlant.refutes_own",
	"Workflow.Faults.MergedFailureRefusedPlant.controls_own")

func TestLean_Faults_MergedFailureRefusedPlant_plant_refuses(t *testing.T) {
	mfRefusedPlant.Check(t, "Workflow.Faults.MergedFailureRefusedPlant.plant_refuses")
}
func TestLean_Faults_MergedFailureRefusedPlant_refutes(t *testing.T) {
	mfRefusedPlant.Check(t, "Workflow.Faults.MergedFailureRefusedPlant.refutes")
}
func TestLean_Faults_MergedFailureRefusedPlant_controls_f3(t *testing.T) {
	mfRefusedPlant.Check(t, "Workflow.Faults.MergedFailureRefusedPlant.controls_f3")
}
func TestLean_Faults_MergedFailureRefusedPlant_refutes_own(t *testing.T) {
	mfRefusedPlant.Check(t, "Workflow.Faults.MergedFailureRefusedPlant.refutes_own")
}
func TestLean_Faults_MergedFailureRefusedPlant_controls_own(t *testing.T) {
	mfRefusedPlant.Check(t, "Workflow.Faults.MergedFailureRefusedPlant.controls_own")
}

var mfHeldEndsPassed = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.HeldFailureEndsPassed",
	"Workflow.Faults.HeldFailureEndsPassed.plant_ends_passed", "Workflow.Faults.HeldFailureEndsPassed.refutes",
	"Workflow.Faults.HeldFailureEndsPassed.controls")

func TestLean_Faults_HeldFailureEndsPassed_plant_ends_passed(t *testing.T) {
	mfHeldEndsPassed.Check(t, "Workflow.Faults.HeldFailureEndsPassed.plant_ends_passed")
}
func TestLean_Faults_HeldFailureEndsPassed_refutes(t *testing.T) {
	mfHeldEndsPassed.Check(t, "Workflow.Faults.HeldFailureEndsPassed.refutes")
}
func TestLean_Faults_HeldFailureEndsPassed_controls(t *testing.T) {
	mfHeldEndsPassed.Check(t, "Workflow.Faults.HeldFailureEndsPassed.controls")
}
