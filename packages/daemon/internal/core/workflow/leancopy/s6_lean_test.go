//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

// These tests check the Lean workflow copy's theorems and planted faults for moves back, retries,
// and lost workers.

var s6Judge = leanlink.NewTheorems("../../lean", "Cores.Workflow.S6Judge",
	"Workflow.S6Judge.backwardJudge_applied", "Workflow.S6Judge.retryJudge_rehold", "Workflow.S6Judge.retryJudge_owes",
	"Workflow.S6Judge.workerLostJudge_reowe", "Workflow.S6Judge.OwnedWaitCase.owned_wait_refuses",
	"Workflow.S6Judge.OwnedWaitCase.no_wait_control")

func TestLean_S6Judge_backwardJudge_applied(t *testing.T) {
	s6Judge.Check(t, "Workflow.S6Judge.backwardJudge_applied")
}
func TestLean_S6Judge_retryJudge_rehold(t *testing.T) {
	s6Judge.Check(t, "Workflow.S6Judge.retryJudge_rehold")
}
func TestLean_S6Judge_retryJudge_owes(t *testing.T) {
	s6Judge.Check(t, "Workflow.S6Judge.retryJudge_owes")
}
func TestLean_S6Judge_workerLostJudge_reowe(t *testing.T) {
	s6Judge.Check(t, "Workflow.S6Judge.workerLostJudge_reowe")
}

func TestLean_S6Judge_owned_wait_refuses(t *testing.T) {
	s6Judge.Check(t, "Workflow.S6Judge.OwnedWaitCase.owned_wait_refuses")
}

func TestLean_S6Judge_no_wait_control(t *testing.T) {
	s6Judge.Check(t, "Workflow.S6Judge.OwnedWaitCase.no_wait_control")
}

var s6C5 = leanlink.NewTheorems("../../lean", "Cores.Workflow.C5",
	"Workflow.good_backward", "Workflow.good_retry", "Workflow.good_workerLost")

func TestLean_good_backward(t *testing.T)   { s6C5.Check(t, "Workflow.good_backward") }
func TestLean_good_retry(t *testing.T)      { s6C5.Check(t, "Workflow.good_retry") }
func TestLean_good_workerLost(t *testing.T) { s6C5.Check(t, "Workflow.good_workerLost") }

var s6Starts = leanlink.NewTheorems("../../lean", "Cores.Workflow.C5Starts",
	"Workflow.keptBy_backward", "Workflow.keptBy_restartOut")

func TestLean_keptBy_backward(t *testing.T)   { s6Starts.Check(t, "Workflow.keptBy_backward") }
func TestLean_keptBy_restartOut(t *testing.T) { s6Starts.Check(t, "Workflow.keptBy_restartOut") }

var s6Agents = leanlink.NewTheorems("../../lean", "Cores.Workflow.StartAgentWhole",
	"Workflow.backward_keeps", "Workflow.retry_keeps", "Workflow.workerLost_keeps")

func TestLean_backward_keeps(t *testing.T)   { s6Agents.Check(t, "Workflow.backward_keeps") }
func TestLean_retry_keeps(t *testing.T)      { s6Agents.Check(t, "Workflow.retry_keeps") }
func TestLean_workerLost_keeps(t *testing.T) { s6Agents.Check(t, "Workflow.workerLost_keeps") }

var s6Guarantees = leanlink.NewTheorems("../../lean", "Cores.Workflow.S6Guarantees",
	"Workflow.on_main_unchanged", "Workflow.fresh_retry_reaches_start", "Workflow.fresh_held_start_kept",
	"Workflow.lost_worker_owed", "Workflow.return_counted_once")

func TestLean_on_main_unchanged(t *testing.T) { s6Guarantees.Check(t, "Workflow.on_main_unchanged") }
func TestLean_fresh_retry_reaches_start(t *testing.T) {
	s6Guarantees.Check(t, "Workflow.fresh_retry_reaches_start")
}
func TestLean_fresh_held_start_kept(t *testing.T) {
	s6Guarantees.Check(t, "Workflow.fresh_held_start_kept")
}
func TestLean_lost_worker_owed(t *testing.T) { s6Guarantees.Check(t, "Workflow.lost_worker_owed") }
func TestLean_return_counted_once(t *testing.T) {
	s6Guarantees.Check(t, "Workflow.return_counted_once")
}

var s6Cases = leanlink.NewTheorems("../../lean", "Cores.Workflow.S6Cases",
	"Workflow.S6Cases.merged_refused", "Workflow.S6Cases.tester_moves_back", "Workflow.S6Cases.stale_entry_refused",
	"Workflow.S6Cases.not_the_role_refused", "Workflow.S6Cases.no_row_refused", "Workflow.S6Cases.return_to_planning",
	"Workflow.S6Cases.merger_carries_defects", "Workflow.S6Cases.stale_generation_refused",
	"Workflow.S6Cases.retry_owes_entry", "Workflow.S6Cases.retry_other_claim_refused",
	"Workflow.S6Cases.retry_lingering_refused", "Workflow.S6Cases.retry_holds_fresh",
	"Workflow.S6Cases.retry_enters_unentered", "Workflow.S6Cases.worker_lost_owes", "Workflow.S6Cases.worker_lost_stops",
	"Workflow.S6Cases.worker_lost_stops_hours_later", "Workflow.S6Cases.worker_lost_reowes_other_step",
	"Workflow.S6Cases.worker_lost_reowes_other_entry",
	"Workflow.S6Cases.retry_awaits_children",
	"Workflow.S6Cases.moved_back_held_names_reason", "Workflow.S6Cases.moved_back_held_posts_nothing",
	"Workflow.S6Cases.owner_names_acceptance",
	"Workflow.S6Cases.keyed_steps_listed", "Workflow.S6Cases.fail_names_acceptance",
	"Workflow.S6Cases.held_parent_retried_on_both_lines", "Workflow.S6Cases.moved_back_hold_told",
	"Workflow.S6Cases.outside_refused")

func TestLean_S6Cases_fail_names_acceptance(t *testing.T) {
	s6Cases.Check(t, "Workflow.S6Cases.fail_names_acceptance")
}
func TestLean_S6Cases_held_parent_retried_on_both_lines(t *testing.T) {
	s6Cases.Check(t, "Workflow.S6Cases.held_parent_retried_on_both_lines")
}
func TestLean_S6Cases_moved_back_hold_told(t *testing.T) {
	s6Cases.Check(t, "Workflow.S6Cases.moved_back_hold_told")
}
func TestLean_S6Cases_outside_refused(t *testing.T) {
	s6Cases.Check(t, "Workflow.S6Cases.outside_refused")
}

var retroHeldMove = leanlink.NewTheorems("../../lean", "Cores.Workflow.RetroHeldMove",
	"Workflow.RetroHeldMove.holdRetro_task", "Workflow.RetroHeldMove.holdRetro_words",
	"Workflow.RetroHeldMove.holdsStart_sets_move", "Workflow.RetroHeldMove.holdsStart_words",
	"Workflow.RetroHeldMove.retell_keeps_move", "Workflow.RetroHeldMove.retell_after_hold")

func TestLean_RetroHeldMove_holdRetro_task(t *testing.T) {
	retroHeldMove.Check(t, "Workflow.RetroHeldMove.holdRetro_task")
}
func TestLean_RetroHeldMove_holdRetro_words(t *testing.T) {
	retroHeldMove.Check(t, "Workflow.RetroHeldMove.holdRetro_words")
}
func TestLean_RetroHeldMove_holdsStart_sets_move(t *testing.T) {
	retroHeldMove.Check(t, "Workflow.RetroHeldMove.holdsStart_sets_move")
}
func TestLean_RetroHeldMove_holdsStart_words(t *testing.T) {
	retroHeldMove.Check(t, "Workflow.RetroHeldMove.holdsStart_words")
}
func TestLean_RetroHeldMove_retell_keeps_move(t *testing.T) {
	retroHeldMove.Check(t, "Workflow.RetroHeldMove.retell_keeps_move")
}
func TestLean_RetroHeldMove_retell_after_hold(t *testing.T) {
	retroHeldMove.Check(t, "Workflow.RetroHeldMove.retell_after_hold")
}

var s6RetryReadsStepRole = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.S6RetryReadsStepRole",
	"Workflow.Faults.S6RetryReadsStepRole.fires", "Workflow.Faults.S6RetryReadsStepRole.control",
	"Workflow.Faults.S6RetryReadsStepRole.refutes")

func TestLean_Faults_S6RetryReadsStepRole_fires(t *testing.T) {
	s6RetryReadsStepRole.Check(t, "Workflow.Faults.S6RetryReadsStepRole.fires")
}
func TestLean_Faults_S6RetryReadsStepRole_control(t *testing.T) {
	s6RetryReadsStepRole.Check(t, "Workflow.Faults.S6RetryReadsStepRole.control")
}
func TestLean_Faults_S6RetryReadsStepRole_refutes(t *testing.T) {
	s6RetryReadsStepRole.Check(t, "Workflow.Faults.S6RetryReadsStepRole.refutes")
}

var s6RetellPassed = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.S6RetellPassed",
	"Workflow.Faults.S6RetellPassed.fires", "Workflow.Faults.S6RetellPassed.control",
	"Workflow.Faults.S6RetellPassed.refutes")

func TestLean_Faults_S6RetellPassed_fires(t *testing.T) {
	s6RetellPassed.Check(t, "Workflow.Faults.S6RetellPassed.fires")
}
func TestLean_Faults_S6RetellPassed_control(t *testing.T) {
	s6RetellPassed.Check(t, "Workflow.Faults.S6RetellPassed.control")
}
func TestLean_Faults_S6RetellPassed_refutes(t *testing.T) {
	s6RetellPassed.Check(t, "Workflow.Faults.S6RetellPassed.refutes")
}

func TestLean_S6Cases_merged_refused(t *testing.T) {
	s6Cases.Check(t, "Workflow.S6Cases.merged_refused")
}
func TestLean_S6Cases_tester_moves_back(t *testing.T) {
	s6Cases.Check(t, "Workflow.S6Cases.tester_moves_back")
}
func TestLean_S6Cases_stale_entry_refused(t *testing.T) {
	s6Cases.Check(t, "Workflow.S6Cases.stale_entry_refused")
}
func TestLean_S6Cases_not_the_role_refused(t *testing.T) {
	s6Cases.Check(t, "Workflow.S6Cases.not_the_role_refused")
}
func TestLean_S6Cases_no_row_refused(t *testing.T) {
	s6Cases.Check(t, "Workflow.S6Cases.no_row_refused")
}
func TestLean_S6Cases_return_to_planning(t *testing.T) {
	s6Cases.Check(t, "Workflow.S6Cases.return_to_planning")
}
func TestLean_S6Cases_merger_carries_defects(t *testing.T) {
	s6Cases.Check(t, "Workflow.S6Cases.merger_carries_defects")
}
func TestLean_S6Cases_stale_generation_refused(t *testing.T) {
	s6Cases.Check(t, "Workflow.S6Cases.stale_generation_refused")
}
func TestLean_S6Cases_retry_owes_entry(t *testing.T) {
	s6Cases.Check(t, "Workflow.S6Cases.retry_owes_entry")
}
func TestLean_S6Cases_retry_other_claim_refused(t *testing.T) {
	s6Cases.Check(t, "Workflow.S6Cases.retry_other_claim_refused")
}
func TestLean_S6Cases_retry_lingering_refused(t *testing.T) {
	s6Cases.Check(t, "Workflow.S6Cases.retry_lingering_refused")
}
func TestLean_S6Cases_retry_holds_fresh(t *testing.T) {
	s6Cases.Check(t, "Workflow.S6Cases.retry_holds_fresh")
}
func TestLean_S6Cases_retry_enters_unentered(t *testing.T) {
	s6Cases.Check(t, "Workflow.S6Cases.retry_enters_unentered")
}
func TestLean_S6Cases_worker_lost_owes(t *testing.T) {
	s6Cases.Check(t, "Workflow.S6Cases.worker_lost_owes")
}
func TestLean_S6Cases_worker_lost_stops(t *testing.T) {
	s6Cases.Check(t, "Workflow.S6Cases.worker_lost_stops")
}
func TestLean_S6Cases_worker_lost_stops_hours_later(t *testing.T) {
	s6Cases.Check(t, "Workflow.S6Cases.worker_lost_stops_hours_later")
}
func TestLean_S6Cases_worker_lost_reowes_other_step(t *testing.T) {
	s6Cases.Check(t, "Workflow.S6Cases.worker_lost_reowes_other_step")
}
func TestLean_S6Cases_worker_lost_reowes_other_entry(t *testing.T) {
	s6Cases.Check(t, "Workflow.S6Cases.worker_lost_reowes_other_entry")
}
func TestLean_S6Cases_retry_awaits_children(t *testing.T) {
	s6Cases.Check(t, "Workflow.S6Cases.retry_awaits_children")
}
func TestLean_S6Cases_moved_back_held_names_reason(t *testing.T) {
	s6Cases.Check(t, "Workflow.S6Cases.moved_back_held_names_reason")
}
func TestLean_S6Cases_moved_back_held_posts_nothing(t *testing.T) {
	s6Cases.Check(t, "Workflow.S6Cases.moved_back_held_posts_nothing")
}
func TestLean_S6Cases_owner_names_acceptance(t *testing.T) {
	s6Cases.Check(t, "Workflow.S6Cases.owner_names_acceptance")
}
func TestLean_S6Cases_keyed_steps_listed(t *testing.T) {
	s6Cases.Check(t, "Workflow.S6Cases.keyed_steps_listed")
}

var s6OnMainMovesBack = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.S6OnMainMovesBack",
	"Workflow.Faults.S6OnMainMovesBack.fires", "Workflow.Faults.S6OnMainMovesBack.control",
	"Workflow.Faults.S6OnMainMovesBack.refutes", "Workflow.Faults.S6OnMainMovesBack.outside_fires",
	"Workflow.Faults.S6OnMainMovesBack.outside_control", "Workflow.Faults.S6OnMainMovesBack.outside_refutes",
	"Workflow.Faults.S6OnMainMovesBack.outside_sent_back")

func TestLean_Faults_S6OnMainMovesBack_fires(t *testing.T) {
	s6OnMainMovesBack.Check(t, "Workflow.Faults.S6OnMainMovesBack.fires")
}
func TestLean_Faults_S6OnMainMovesBack_control(t *testing.T) {
	s6OnMainMovesBack.Check(t, "Workflow.Faults.S6OnMainMovesBack.control")
}
func TestLean_Faults_S6OnMainMovesBack_refutes(t *testing.T) {
	s6OnMainMovesBack.Check(t, "Workflow.Faults.S6OnMainMovesBack.refutes")
}
func TestLean_Faults_S6OnMainMovesBack_outside_fires(t *testing.T) {
	s6OnMainMovesBack.Check(t, "Workflow.Faults.S6OnMainMovesBack.outside_fires")
}
func TestLean_Faults_S6OnMainMovesBack_outside_control(t *testing.T) {
	s6OnMainMovesBack.Check(t, "Workflow.Faults.S6OnMainMovesBack.outside_control")
}
func TestLean_Faults_S6OnMainMovesBack_outside_refutes(t *testing.T) {
	s6OnMainMovesBack.Check(t, "Workflow.Faults.S6OnMainMovesBack.outside_refutes")
}
func TestLean_Faults_S6OnMainMovesBack_outside_sent_back(t *testing.T) {
	s6OnMainMovesBack.Check(t, "Workflow.Faults.S6OnMainMovesBack.outside_sent_back")
}

var s6RetryStartsHeld = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.S6RetryStartsHeld",
	"Workflow.Faults.S6RetryStartsHeld.fires", "Workflow.Faults.S6RetryStartsHeld.control",
	"Workflow.Faults.S6RetryStartsHeld.refutes")

func TestLean_Faults_S6RetryStartsHeld_fires(t *testing.T) {
	s6RetryStartsHeld.Check(t, "Workflow.Faults.S6RetryStartsHeld.fires")
}
func TestLean_Faults_S6RetryStartsHeld_control(t *testing.T) {
	s6RetryStartsHeld.Check(t, "Workflow.Faults.S6RetryStartsHeld.control")
}
func TestLean_Faults_S6RetryStartsHeld_refutes(t *testing.T) {
	s6RetryStartsHeld.Check(t, "Workflow.Faults.S6RetryStartsHeld.refutes")
}

var s6FreshDropped = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.S6FreshDropped",
	"Workflow.Faults.S6FreshDropped.fires", "Workflow.Faults.S6FreshDropped.control",
	"Workflow.Faults.S6FreshDropped.refutes")

func TestLean_Faults_S6FreshDropped_fires(t *testing.T) {
	s6FreshDropped.Check(t, "Workflow.Faults.S6FreshDropped.fires")
}
func TestLean_Faults_S6FreshDropped_control(t *testing.T) {
	s6FreshDropped.Check(t, "Workflow.Faults.S6FreshDropped.control")
}
func TestLean_Faults_S6FreshDropped_refutes(t *testing.T) {
	s6FreshDropped.Check(t, "Workflow.Faults.S6FreshDropped.refutes")
}

var s6LostWorkerSilent = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.S6LostWorkerSilent",
	"Workflow.Faults.S6LostWorkerSilent.fires", "Workflow.Faults.S6LostWorkerSilent.control",
	"Workflow.Faults.S6LostWorkerSilent.refutes")

func TestLean_Faults_S6LostWorkerSilent_fires(t *testing.T) {
	s6LostWorkerSilent.Check(t, "Workflow.Faults.S6LostWorkerSilent.fires")
}
func TestLean_Faults_S6LostWorkerSilent_control(t *testing.T) {
	s6LostWorkerSilent.Check(t, "Workflow.Faults.S6LostWorkerSilent.control")
}
func TestLean_Faults_S6LostWorkerSilent_refutes(t *testing.T) {
	s6LostWorkerSilent.Check(t, "Workflow.Faults.S6LostWorkerSilent.refutes")
}

var s6CountedTwice = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.S6CountedTwice",
	"Workflow.Faults.S6CountedTwice.fires", "Workflow.Faults.S6CountedTwice.control",
	"Workflow.Faults.S6CountedTwice.refutes")

func TestLean_Faults_S6CountedTwice_fires(t *testing.T) {
	s6CountedTwice.Check(t, "Workflow.Faults.S6CountedTwice.fires")
}
func TestLean_Faults_S6CountedTwice_control(t *testing.T) {
	s6CountedTwice.Check(t, "Workflow.Faults.S6CountedTwice.control")
}
func TestLean_Faults_S6CountedTwice_refutes(t *testing.T) {
	s6CountedTwice.Check(t, "Workflow.Faults.S6CountedTwice.refutes")
}

var s6StepNamedByRole = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.S6StepNamedByRole",
	"Workflow.Faults.S6StepNamedByRole.fires", "Workflow.Faults.S6StepNamedByRole.control",
	"Workflow.Faults.S6StepNamedByRole.refutes")

func TestLean_Faults_S6StepNamedByRole_fires(t *testing.T) {
	s6StepNamedByRole.Check(t, "Workflow.Faults.S6StepNamedByRole.fires")
}
func TestLean_Faults_S6StepNamedByRole_control(t *testing.T) {
	s6StepNamedByRole.Check(t, "Workflow.Faults.S6StepNamedByRole.control")
}
func TestLean_Faults_S6StepNamedByRole_refutes(t *testing.T) {
	s6StepNamedByRole.Check(t, "Workflow.Faults.S6StepNamedByRole.refutes")
}
