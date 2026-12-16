//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var mrFaultsDefectReadsDone = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.DefectReadsDone",
	"Workflow.Faults.DefectReadsDone.on_main_one_defect",
	"Workflow.Faults.DefectReadsDone.refutes",
	"Workflow.Faults.DefectReadsDone.through_f_input_returns")

func TestLean_Faults_DefectReadsDone_on_main_one_defect(t *testing.T) {
	mrFaultsDefectReadsDone.Check(t, "Workflow.Faults.DefectReadsDone.on_main_one_defect")
}

func TestLean_Faults_DefectReadsDone_refutes(t *testing.T) {
	mrFaultsDefectReadsDone.Check(t, "Workflow.Faults.DefectReadsDone.refutes")
}

func TestLean_Faults_DefectReadsDone_through_f_input_returns(t *testing.T) {
	mrFaultsDefectReadsDone.Check(t, "Workflow.Faults.DefectReadsDone.through_f_input_returns")
}

var mrFaultsDefectRecordedTwice = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.DefectRecordedTwice",
	"Workflow.Faults.DefectRecordedTwice.copy_records_once",
	"Workflow.Faults.DefectRecordedTwice.fault_records_twice",
	"Workflow.Faults.DefectRecordedTwice.refutes",
	"Workflow.Faults.DefectRecordedTwice.refutes_first")

func TestLean_Faults_DefectRecordedTwice_copy_records_once(t *testing.T) {
	mrFaultsDefectRecordedTwice.Check(t, "Workflow.Faults.DefectRecordedTwice.copy_records_once")
}

func TestLean_Faults_DefectRecordedTwice_fault_records_twice(t *testing.T) {
	mrFaultsDefectRecordedTwice.Check(t, "Workflow.Faults.DefectRecordedTwice.fault_records_twice")
}

func TestLean_Faults_DefectRecordedTwice_refutes(t *testing.T) {
	mrFaultsDefectRecordedTwice.Check(t, "Workflow.Faults.DefectRecordedTwice.refutes")
}

func TestLean_Faults_DefectRecordedTwice_refutes_first(t *testing.T) {
	mrFaultsDefectRecordedTwice.Check(t, "Workflow.Faults.DefectRecordedTwice.refutes_first")
}

var mrFaultsFailedFixCountsAll = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.FailedFixCountsAll",
	"Workflow.Faults.FailedFixCountsAll.refutes")

func TestLean_Faults_FailedFixCountsAll_refutes(t *testing.T) {
	mrFaultsFailedFixCountsAll.Check(t, "Workflow.Faults.FailedFixCountsAll.refutes")
}

var mrFaultsFailedFixUncounted = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.FailedFixUncounted",
	"Workflow.Faults.FailedFixUncounted.refutes",
	"Workflow.Faults.FailedFixUncounted.today_counts_nothing")

func TestLean_Faults_FailedFixUncounted_refutes(t *testing.T) {
	mrFaultsFailedFixUncounted.Check(t, "Workflow.Faults.FailedFixUncounted.refutes")
}

func TestLean_Faults_FailedFixUncounted_today_counts_nothing(t *testing.T) {
	mrFaultsFailedFixUncounted.Check(t, "Workflow.Faults.FailedFixUncounted.today_counts_nothing")
}

var mrFaultsHeadFailedIgnored = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.HeadFailedIgnored",
	"Workflow.Faults.HeadFailedIgnored.all_on_main_cancels",
	"Workflow.Faults.HeadFailedIgnored.implementing_returns",
	"Workflow.Faults.HeadFailedIgnored.refutes",
	"Workflow.Faults.HeadFailedIgnored.stale_head_ignored",
	"Workflow.Faults.HeadFailedIgnored.start_names_failing_check",
	"Workflow.Faults.HeadFailedIgnored.through_f_returns")

func TestLean_Faults_HeadFailedIgnored_all_on_main_cancels(t *testing.T) {
	mrFaultsHeadFailedIgnored.Check(t, "Workflow.Faults.HeadFailedIgnored.all_on_main_cancels")
}

func TestLean_Faults_HeadFailedIgnored_implementing_returns(t *testing.T) {
	mrFaultsHeadFailedIgnored.Check(t, "Workflow.Faults.HeadFailedIgnored.implementing_returns")
}

func TestLean_Faults_HeadFailedIgnored_refutes(t *testing.T) {
	mrFaultsHeadFailedIgnored.Check(t, "Workflow.Faults.HeadFailedIgnored.refutes")
}

func TestLean_Faults_HeadFailedIgnored_stale_head_ignored(t *testing.T) {
	mrFaultsHeadFailedIgnored.Check(t, "Workflow.Faults.HeadFailedIgnored.stale_head_ignored")
}

func TestLean_Faults_HeadFailedIgnored_start_names_failing_check(t *testing.T) {
	mrFaultsHeadFailedIgnored.Check(t, "Workflow.Faults.HeadFailedIgnored.start_names_failing_check")
}

func TestLean_Faults_HeadFailedIgnored_through_f_returns(t *testing.T) {
	mrFaultsHeadFailedIgnored.Check(t, "Workflow.Faults.HeadFailedIgnored.through_f_returns")
}

var mrFaultsHeadFailedTwice = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.HeadFailedTwice",
	"Workflow.Faults.HeadFailedTwice.afterFirst_contract",
	"Workflow.Faults.HeadFailedTwice.new_check_joins_while_owed",
	"Workflow.Faults.HeadFailedTwice.new_check_told_once_delivered",
	"Workflow.Faults.HeadFailedTwice.twice_refuted",
	"Workflow.Faults.HeadFailedTwice.twice_returns_twice")

func TestLean_Faults_HeadFailedTwice_afterFirst_contract(t *testing.T) {
	mrFaultsHeadFailedTwice.Check(t, "Workflow.Faults.HeadFailedTwice.afterFirst_contract")
}

func TestLean_Faults_HeadFailedTwice_new_check_joins_while_owed(t *testing.T) {
	mrFaultsHeadFailedTwice.Check(t, "Workflow.Faults.HeadFailedTwice.new_check_joins_while_owed")
}

func TestLean_Faults_HeadFailedTwice_new_check_told_once_delivered(t *testing.T) {
	mrFaultsHeadFailedTwice.Check(t, "Workflow.Faults.HeadFailedTwice.new_check_told_once_delivered")
}

func TestLean_Faults_HeadFailedTwice_twice_refuted(t *testing.T) {
	mrFaultsHeadFailedTwice.Check(t, "Workflow.Faults.HeadFailedTwice.twice_refuted")
}

func TestLean_Faults_HeadFailedTwice_twice_returns_twice(t *testing.T) {
	mrFaultsHeadFailedTwice.Check(t, "Workflow.Faults.HeadFailedTwice.twice_returns_twice")
}

var mrFaultsRerunEveryMultiple = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RerunEveryMultiple",
	"Workflow.Faults.RerunEveryMultiple.control",
	"Workflow.Faults.RerunEveryMultiple.refutes")

func TestLean_Faults_RerunEveryMultiple_control(t *testing.T) {
	mrFaultsRerunEveryMultiple.Check(t, "Workflow.Faults.RerunEveryMultiple.control")
}

func TestLean_Faults_RerunEveryMultiple_refutes(t *testing.T) {
	mrFaultsRerunEveryMultiple.Check(t, "Workflow.Faults.RerunEveryMultiple.refutes")
}

var mrFaultsRerunHeadFailedIgnored = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RerunHeadFailedIgnored",
	"Workflow.Faults.RerunHeadFailedIgnored.control",
	"Workflow.Faults.RerunHeadFailedIgnored.refutes")

func TestLean_Faults_RerunHeadFailedIgnored_control(t *testing.T) {
	mrFaultsRerunHeadFailedIgnored.Check(t, "Workflow.Faults.RerunHeadFailedIgnored.control")
}

func TestLean_Faults_RerunHeadFailedIgnored_refutes(t *testing.T) {
	mrFaultsRerunHeadFailedIgnored.Check(t, "Workflow.Faults.RerunHeadFailedIgnored.refutes")
}

var mrFaultsRerunIgnored = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RerunIgnored",
	"Workflow.Faults.RerunIgnored.control",
	"Workflow.Faults.RerunIgnored.refutes")

func TestLean_Faults_RerunIgnored_control(t *testing.T) {
	mrFaultsRerunIgnored.Check(t, "Workflow.Faults.RerunIgnored.control")
}

func TestLean_Faults_RerunIgnored_refutes(t *testing.T) {
	mrFaultsRerunIgnored.Check(t, "Workflow.Faults.RerunIgnored.refutes")
}

var mrFaultsRerunNeverResets = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RerunNeverResets",
	"Workflow.Faults.RerunNeverResets.control",
	"Workflow.Faults.RerunNeverResets.refutes")

func TestLean_Faults_RerunNeverResets_control(t *testing.T) {
	mrFaultsRerunNeverResets.Check(t, "Workflow.Faults.RerunNeverResets.control")
}

func TestLean_Faults_RerunNeverResets_refutes(t *testing.T) {
	mrFaultsRerunNeverResets.Check(t, "Workflow.Faults.RerunNeverResets.refutes")
}

var mrFaultsRerunWrongWords = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RerunWrongWords",
	"Workflow.Faults.RerunWrongWords.control",
	"Workflow.Faults.RerunWrongWords.refutes")

func TestLean_Faults_RerunWrongWords_control(t *testing.T) {
	mrFaultsRerunWrongWords.Check(t, "Workflow.Faults.RerunWrongWords.control")
}

func TestLean_Faults_RerunWrongWords_refutes(t *testing.T) {
	mrFaultsRerunWrongWords.Check(t, "Workflow.Faults.RerunWrongWords.refutes")
}

var mrFaultsReviewHeadFailedRefused = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewHeadFailedRefused",
	"Workflow.Faults.ReviewHeadFailedRefused.extra_starts_refused",
	"Workflow.Faults.ReviewHeadFailedRefused.gap_outside_contract",
	"Workflow.Faults.ReviewHeadFailedRefused.implementing_contract",
	"Workflow.Faults.ReviewHeadFailedRefused.never_holds_refused",
	"Workflow.Faults.ReviewHeadFailedRefused.no_run_ends_refused",
	"Workflow.Faults.ReviewHeadFailedRefused.on_main_contract",
	"Workflow.Faults.ReviewHeadFailedRefused.stuck_implementer_refused",
	"Workflow.Faults.ReviewHeadFailedRefused.wrong_defect_refused",
	"Workflow.Faults.ReviewHeadFailedRefused.wrong_starts_refused")

func TestLean_Faults_ReviewHeadFailedRefused_extra_starts_refused(t *testing.T) {
	mrFaultsReviewHeadFailedRefused.Check(t, "Workflow.Faults.ReviewHeadFailedRefused.extra_starts_refused")
}

func TestLean_Faults_ReviewHeadFailedRefused_gap_outside_contract(t *testing.T) {
	mrFaultsReviewHeadFailedRefused.Check(t, "Workflow.Faults.ReviewHeadFailedRefused.gap_outside_contract")
}

func TestLean_Faults_ReviewHeadFailedRefused_implementing_contract(t *testing.T) {
	mrFaultsReviewHeadFailedRefused.Check(t, "Workflow.Faults.ReviewHeadFailedRefused.implementing_contract")
}

func TestLean_Faults_ReviewHeadFailedRefused_never_holds_refused(t *testing.T) {
	mrFaultsReviewHeadFailedRefused.Check(t, "Workflow.Faults.ReviewHeadFailedRefused.never_holds_refused")
}

func TestLean_Faults_ReviewHeadFailedRefused_no_run_ends_refused(t *testing.T) {
	mrFaultsReviewHeadFailedRefused.Check(t, "Workflow.Faults.ReviewHeadFailedRefused.no_run_ends_refused")
}

func TestLean_Faults_ReviewHeadFailedRefused_on_main_contract(t *testing.T) {
	mrFaultsReviewHeadFailedRefused.Check(t, "Workflow.Faults.ReviewHeadFailedRefused.on_main_contract")
}

func TestLean_Faults_ReviewHeadFailedRefused_stuck_implementer_refused(t *testing.T) {
	mrFaultsReviewHeadFailedRefused.Check(t, "Workflow.Faults.ReviewHeadFailedRefused.stuck_implementer_refused")
}

func TestLean_Faults_ReviewHeadFailedRefused_wrong_defect_refused(t *testing.T) {
	mrFaultsReviewHeadFailedRefused.Check(t, "Workflow.Faults.ReviewHeadFailedRefused.wrong_defect_refused")
}

func TestLean_Faults_ReviewHeadFailedRefused_wrong_starts_refused(t *testing.T) {
	mrFaultsReviewHeadFailedRefused.Check(t, "Workflow.Faults.ReviewHeadFailedRefused.wrong_starts_refused")
}

var mrFaultsReviewHeadFailedRefused2 = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewHeadFailedRefused2",
	"Workflow.Faults.ReviewHeadFailedRefused2.copy_cancel_ends_listed_run",
	"Workflow.Faults.ReviewHeadFailedRefused2.forget_input_frame_refused",
	"Workflow.Faults.ReviewHeadFailedRefused2.invented_hold_refused",
	"Workflow.Faults.ReviewHeadFailedRefused2.invented_wait_refused",
	"Workflow.Faults.ReviewHeadFailedRefused2.second_failure_records_no_defect",
	"Workflow.Faults.ReviewHeadFailedRefused2.wrong_input_starts_refused")

func TestLean_Faults_ReviewHeadFailedRefused2_copy_cancel_ends_listed_run(t *testing.T) {
	mrFaultsReviewHeadFailedRefused2.Check(t, "Workflow.Faults.ReviewHeadFailedRefused2.copy_cancel_ends_listed_run")
}

func TestLean_Faults_ReviewHeadFailedRefused2_forget_input_frame_refused(t *testing.T) {
	mrFaultsReviewHeadFailedRefused2.Check(t, "Workflow.Faults.ReviewHeadFailedRefused2.forget_input_frame_refused")
}

func TestLean_Faults_ReviewHeadFailedRefused2_invented_hold_refused(t *testing.T) {
	mrFaultsReviewHeadFailedRefused2.Check(t, "Workflow.Faults.ReviewHeadFailedRefused2.invented_hold_refused")
}

func TestLean_Faults_ReviewHeadFailedRefused2_invented_wait_refused(t *testing.T) {
	mrFaultsReviewHeadFailedRefused2.Check(t, "Workflow.Faults.ReviewHeadFailedRefused2.invented_wait_refused")
}

func TestLean_Faults_ReviewHeadFailedRefused2_second_failure_records_no_defect(t *testing.T) {
	mrFaultsReviewHeadFailedRefused2.Check(t, "Workflow.Faults.ReviewHeadFailedRefused2.second_failure_records_no_defect")
}

func TestLean_Faults_ReviewHeadFailedRefused2_wrong_input_starts_refused(t *testing.T) {
	mrFaultsReviewHeadFailedRefused2.Check(t, "Workflow.Faults.ReviewHeadFailedRefused2.wrong_input_starts_refused")
}

var mrFaultsReviewHeadFailedSol = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewHeadFailedSol",
	"Workflow.Faults.ReviewHeadFailedSol.always_start_ignores_an_open_run",
	"Workflow.Faults.ReviewHeadFailedSol.always_start_satisfies_frees_change",
	"Workflow.Faults.ReviewHeadFailedSol.cancel_without_ending_run",
	"Workflow.Faults.ReviewHeadFailedSol.dropEnd_cancel",
	"Workflow.Faults.ReviewHeadFailedSol.dropEnd_counts",
	"Workflow.Faults.ReviewHeadFailedSol.duplicate_counts",
	"Workflow.Faults.ReviewHeadFailedSol.duplicate_input_start",
	"Workflow.Faults.ReviewHeadFailedSol.duplicate_keeps",
	"Workflow.Faults.ReviewHeadFailedSol.extraStarts_satisfies_rule",
	"Workflow.Faults.ReviewHeadFailedSol.gap_contract",
	"Workflow.Faults.ReviewHeadFailedSol.gap_current",
	"Workflow.Faults.ReviewHeadFailedSol.gap_ignored_by_an_accepted_step",
	"Workflow.Faults.ReviewHeadFailedSol.gap_named",
	"Workflow.Faults.ReviewHeadFailedSol.gap_not_return_step",
	"Workflow.Faults.ReviewHeadFailedSol.ignoreGap_satisfies_rule",
	"Workflow.Faults.ReviewHeadFailedSol.implementing_task_stays_passed_with_old_head",
	"Workflow.Faults.ReviewHeadFailedSol.leaving_integration_running_is_rejected",
	"Workflow.Faults.ReviewHeadFailedSol.noRunEnds_satisfies_rule",
	"Workflow.Faults.ReviewHeadFailedSol.orphan_run_does_not_hold_guard",
	"Workflow.Faults.ReviewHeadFailedSol.returned_key_can_stay_done",
	"Workflow.Faults.ReviewHeadFailedSol.returning_on_main_input_is_rejected",
	"Workflow.Faults.ReviewHeadFailedSol.stuckImplementer_satisfies_rule",
	"Workflow.Faults.ReviewHeadFailedSol.wrongStart_cancel",
	"Workflow.Faults.ReviewHeadFailedSol.wrongStart_counts",
	"Workflow.Faults.ReviewHeadFailedSol.wrongStarts_satisfies_rule",
	"Workflow.Faults.ReviewHeadFailedSol.wrong_defect_payload",
	"Workflow.Faults.ReviewHeadFailedSol.wrong_starts_for_returned_input")

func TestLean_Faults_ReviewHeadFailedSol_always_start_ignores_an_open_run(t *testing.T) {
	mrFaultsReviewHeadFailedSol.Check(t, "Workflow.Faults.ReviewHeadFailedSol.always_start_ignores_an_open_run")
}

func TestLean_Faults_ReviewHeadFailedSol_always_start_satisfies_frees_change(t *testing.T) {
	mrFaultsReviewHeadFailedSol.Check(t, "Workflow.Faults.ReviewHeadFailedSol.always_start_satisfies_frees_change")
}

func TestLean_Faults_ReviewHeadFailedSol_cancel_without_ending_run(t *testing.T) {
	mrFaultsReviewHeadFailedSol.Check(t, "Workflow.Faults.ReviewHeadFailedSol.cancel_without_ending_run")
}

func TestLean_Faults_ReviewHeadFailedSol_dropEnd_cancel(t *testing.T) {
	mrFaultsReviewHeadFailedSol.Check(t, "Workflow.Faults.ReviewHeadFailedSol.dropEnd_cancel")
}

func TestLean_Faults_ReviewHeadFailedSol_dropEnd_counts(t *testing.T) {
	mrFaultsReviewHeadFailedSol.Check(t, "Workflow.Faults.ReviewHeadFailedSol.dropEnd_counts")
}

func TestLean_Faults_ReviewHeadFailedSol_duplicate_counts(t *testing.T) {
	mrFaultsReviewHeadFailedSol.Check(t, "Workflow.Faults.ReviewHeadFailedSol.duplicate_counts")
}

func TestLean_Faults_ReviewHeadFailedSol_duplicate_input_start(t *testing.T) {
	mrFaultsReviewHeadFailedSol.Check(t, "Workflow.Faults.ReviewHeadFailedSol.duplicate_input_start")
}

func TestLean_Faults_ReviewHeadFailedSol_duplicate_keeps(t *testing.T) {
	mrFaultsReviewHeadFailedSol.Check(t, "Workflow.Faults.ReviewHeadFailedSol.duplicate_keeps")
}

func TestLean_Faults_ReviewHeadFailedSol_extraStarts_satisfies_rule(t *testing.T) {
	mrFaultsReviewHeadFailedSol.Check(t, "Workflow.Faults.ReviewHeadFailedSol.extraStarts_satisfies_rule")
}

func TestLean_Faults_ReviewHeadFailedSol_gap_contract(t *testing.T) {
	mrFaultsReviewHeadFailedSol.Check(t, "Workflow.Faults.ReviewHeadFailedSol.gap_contract")
}

func TestLean_Faults_ReviewHeadFailedSol_gap_current(t *testing.T) {
	mrFaultsReviewHeadFailedSol.Check(t, "Workflow.Faults.ReviewHeadFailedSol.gap_current")
}

func TestLean_Faults_ReviewHeadFailedSol_gap_ignored_by_an_accepted_step(t *testing.T) {
	mrFaultsReviewHeadFailedSol.Check(t, "Workflow.Faults.ReviewHeadFailedSol.gap_ignored_by_an_accepted_step")
}

func TestLean_Faults_ReviewHeadFailedSol_gap_named(t *testing.T) {
	mrFaultsReviewHeadFailedSol.Check(t, "Workflow.Faults.ReviewHeadFailedSol.gap_named")
}

func TestLean_Faults_ReviewHeadFailedSol_gap_not_return_step(t *testing.T) {
	mrFaultsReviewHeadFailedSol.Check(t, "Workflow.Faults.ReviewHeadFailedSol.gap_not_return_step")
}

func TestLean_Faults_ReviewHeadFailedSol_ignoreGap_satisfies_rule(t *testing.T) {
	mrFaultsReviewHeadFailedSol.Check(t, "Workflow.Faults.ReviewHeadFailedSol.ignoreGap_satisfies_rule")
}

func TestLean_Faults_ReviewHeadFailedSol_implementing_task_stays_passed_with_old_head(t *testing.T) {
	mrFaultsReviewHeadFailedSol.Check(t, "Workflow.Faults.ReviewHeadFailedSol.implementing_task_stays_passed_with_old_head")
}

func TestLean_Faults_ReviewHeadFailedSol_leaving_integration_running_is_rejected(t *testing.T) {
	mrFaultsReviewHeadFailedSol.Check(t, "Workflow.Faults.ReviewHeadFailedSol.leaving_integration_running_is_rejected")
}

func TestLean_Faults_ReviewHeadFailedSol_noRunEnds_satisfies_rule(t *testing.T) {
	mrFaultsReviewHeadFailedSol.Check(t, "Workflow.Faults.ReviewHeadFailedSol.noRunEnds_satisfies_rule")
}

func TestLean_Faults_ReviewHeadFailedSol_orphan_run_does_not_hold_guard(t *testing.T) {
	mrFaultsReviewHeadFailedSol.Check(t, "Workflow.Faults.ReviewHeadFailedSol.orphan_run_does_not_hold_guard")
}

func TestLean_Faults_ReviewHeadFailedSol_returned_key_can_stay_done(t *testing.T) {
	mrFaultsReviewHeadFailedSol.Check(t, "Workflow.Faults.ReviewHeadFailedSol.returned_key_can_stay_done")
}

func TestLean_Faults_ReviewHeadFailedSol_returning_on_main_input_is_rejected(t *testing.T) {
	mrFaultsReviewHeadFailedSol.Check(t, "Workflow.Faults.ReviewHeadFailedSol.returning_on_main_input_is_rejected")
}

func TestLean_Faults_ReviewHeadFailedSol_stuckImplementer_satisfies_rule(t *testing.T) {
	mrFaultsReviewHeadFailedSol.Check(t, "Workflow.Faults.ReviewHeadFailedSol.stuckImplementer_satisfies_rule")
}

func TestLean_Faults_ReviewHeadFailedSol_wrongStart_cancel(t *testing.T) {
	mrFaultsReviewHeadFailedSol.Check(t, "Workflow.Faults.ReviewHeadFailedSol.wrongStart_cancel")
}

func TestLean_Faults_ReviewHeadFailedSol_wrongStart_counts(t *testing.T) {
	mrFaultsReviewHeadFailedSol.Check(t, "Workflow.Faults.ReviewHeadFailedSol.wrongStart_counts")
}

func TestLean_Faults_ReviewHeadFailedSol_wrongStarts_satisfies_rule(t *testing.T) {
	mrFaultsReviewHeadFailedSol.Check(t, "Workflow.Faults.ReviewHeadFailedSol.wrongStarts_satisfies_rule")
}

func TestLean_Faults_ReviewHeadFailedSol_wrong_defect_payload(t *testing.T) {
	mrFaultsReviewHeadFailedSol.Check(t, "Workflow.Faults.ReviewHeadFailedSol.wrong_defect_payload")
}

func TestLean_Faults_ReviewHeadFailedSol_wrong_starts_for_returned_input(t *testing.T) {
	mrFaultsReviewHeadFailedSol.Check(t, "Workflow.Faults.ReviewHeadFailedSol.wrong_starts_for_returned_input")
}

var mrFaultsReviewHeadInputFrameSol = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewHeadInputFrameSol",
	"Workflow.Faults.ReviewHeadInputFrameSol.forgotten_input_frame_satisfies_whole",
	"Workflow.Faults.ReviewHeadInputFrameSol.impl_first_is_a_weaker_domain",
	"Workflow.Faults.ReviewHeadInputFrameSol.non_input_frame_is_enforced",
	"Workflow.Faults.ReviewHeadInputFrameSol.other_case",
	"Workflow.Faults.ReviewHeadInputFrameSol.returned_input_dependencies_changed",
	"Workflow.Faults.ReviewHeadInputFrameSol.selected_case",
	"Workflow.Faults.ReviewHeadInputFrameSol.source_contract")

func TestLean_Faults_ReviewHeadInputFrameSol_forgotten_input_frame_satisfies_whole(t *testing.T) {
	mrFaultsReviewHeadInputFrameSol.Check(t, "Workflow.Faults.ReviewHeadInputFrameSol.forgotten_input_frame_satisfies_whole")
}

func TestLean_Faults_ReviewHeadInputFrameSol_impl_first_is_a_weaker_domain(t *testing.T) {
	mrFaultsReviewHeadInputFrameSol.Check(t, "Workflow.Faults.ReviewHeadInputFrameSol.impl_first_is_a_weaker_domain")
}

func TestLean_Faults_ReviewHeadInputFrameSol_non_input_frame_is_enforced(t *testing.T) {
	mrFaultsReviewHeadInputFrameSol.Check(t, "Workflow.Faults.ReviewHeadInputFrameSol.non_input_frame_is_enforced")
}

func TestLean_Faults_ReviewHeadInputFrameSol_other_case(t *testing.T) {
	mrFaultsReviewHeadInputFrameSol.Check(t, "Workflow.Faults.ReviewHeadInputFrameSol.other_case")
}

func TestLean_Faults_ReviewHeadInputFrameSol_returned_input_dependencies_changed(t *testing.T) {
	mrFaultsReviewHeadInputFrameSol.Check(t, "Workflow.Faults.ReviewHeadInputFrameSol.returned_input_dependencies_changed")
}

func TestLean_Faults_ReviewHeadInputFrameSol_selected_case(t *testing.T) {
	mrFaultsReviewHeadInputFrameSol.Check(t, "Workflow.Faults.ReviewHeadInputFrameSol.selected_case")
}

func TestLean_Faults_ReviewHeadInputFrameSol_source_contract(t *testing.T) {
	mrFaultsReviewHeadInputFrameSol.Check(t, "Workflow.Faults.ReviewHeadInputFrameSol.source_contract")
}

var mrFaultsReviewHeadWholeSol = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewHeadWholeSol",
	"Workflow.Faults.ReviewHeadWholeSol.actual_open_without_selected_run",
	"Workflow.Faults.ReviewHeadWholeSol.input_counts",
	"Workflow.Faults.ReviewHeadWholeSol.input_defect",
	"Workflow.Faults.ReviewHeadWholeSol.input_end_identity",
	"Workflow.Faults.ReviewHeadWholeSol.input_kind",
	"Workflow.Faults.ReviewHeadWholeSol.input_start",
	"Workflow.Faults.ReviewHeadWholeSol.invented_hold_satisfies_whole",
	"Workflow.Faults.ReviewHeadWholeSol.invented_hold_without_a_cause",
	"Workflow.Faults.ReviewHeadWholeSol.wrong_input_starts_satisfy_whole",
	"Workflow.Faults.ReviewHeadWholeSol.wrong_returned_input_start")

func TestLean_Faults_ReviewHeadWholeSol_actual_open_without_selected_run(t *testing.T) {
	mrFaultsReviewHeadWholeSol.Check(t, "Workflow.Faults.ReviewHeadWholeSol.actual_open_without_selected_run")
}

func TestLean_Faults_ReviewHeadWholeSol_input_counts(t *testing.T) {
	mrFaultsReviewHeadWholeSol.Check(t, "Workflow.Faults.ReviewHeadWholeSol.input_counts")
}

func TestLean_Faults_ReviewHeadWholeSol_input_defect(t *testing.T) {
	mrFaultsReviewHeadWholeSol.Check(t, "Workflow.Faults.ReviewHeadWholeSol.input_defect")
}

func TestLean_Faults_ReviewHeadWholeSol_input_end_identity(t *testing.T) {
	mrFaultsReviewHeadWholeSol.Check(t, "Workflow.Faults.ReviewHeadWholeSol.input_end_identity")
}

func TestLean_Faults_ReviewHeadWholeSol_input_kind(t *testing.T) {
	mrFaultsReviewHeadWholeSol.Check(t, "Workflow.Faults.ReviewHeadWholeSol.input_kind")
}

func TestLean_Faults_ReviewHeadWholeSol_input_start(t *testing.T) {
	mrFaultsReviewHeadWholeSol.Check(t, "Workflow.Faults.ReviewHeadWholeSol.input_start")
}

func TestLean_Faults_ReviewHeadWholeSol_invented_hold_satisfies_whole(t *testing.T) {
	mrFaultsReviewHeadWholeSol.Check(t, "Workflow.Faults.ReviewHeadWholeSol.invented_hold_satisfies_whole")
}

func TestLean_Faults_ReviewHeadWholeSol_invented_hold_without_a_cause(t *testing.T) {
	mrFaultsReviewHeadWholeSol.Check(t, "Workflow.Faults.ReviewHeadWholeSol.invented_hold_without_a_cause")
}

func TestLean_Faults_ReviewHeadWholeSol_wrong_input_starts_satisfy_whole(t *testing.T) {
	mrFaultsReviewHeadWholeSol.Check(t, "Workflow.Faults.ReviewHeadWholeSol.wrong_input_starts_satisfy_whole")
}

func TestLean_Faults_ReviewHeadWholeSol_wrong_returned_input_start(t *testing.T) {
	mrFaultsReviewHeadWholeSol.Check(t, "Workflow.Faults.ReviewHeadWholeSol.wrong_returned_input_start")
}

var mrFaultsReviewModelSol = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewModelSol",
	"Workflow.Faults.ReviewModelSol.copy_emits_return_and_cap_effects",
	"Workflow.Faults.ReviewModelSol.countNamed_changes_named_return",
	"Workflow.Faults.ReviewModelSol.countNamed_refused",
	"Workflow.Faults.ReviewModelSol.countNamed_satisfies_failed_fix_rule",
	"Workflow.Faults.ReviewModelSol.countNamed_satisfies_non_fix_uncounted",
	"Workflow.Faults.ReviewModelSol.endOnly_has_no_return_or_cap_effects",
	"Workflow.Faults.ReviewModelSol.endOnly_refused",
	"Workflow.Faults.ReviewModelSol.endOnly_satisfies_failed_fix_rule",
	"Workflow.Faults.ReviewModelSol.endOnly_satisfies_non_fix_uncounted",
	"Workflow.Faults.ReviewModelSol.ignoreNonFix_leaves_tester_unreturned",
	"Workflow.Faults.ReviewModelSol.ignoreNonFix_refused",
	"Workflow.Faults.ReviewModelSol.ignoreNonFix_satisfies_failed_fix_rule",
	"Workflow.Faults.ReviewModelSol.ignoreNonFix_satisfies_non_fix_uncounted",
	"Workflow.Faults.ReviewModelSol.noOp_fails_failed_fix_rule",
	"Workflow.Faults.ReviewModelSol.noOp_refused",
	"Workflow.Faults.ReviewModelSol.noOp_satisfies_non_fix_uncounted")

func TestLean_Faults_ReviewModelSol_copy_emits_return_and_cap_effects(t *testing.T) {
	mrFaultsReviewModelSol.Check(t, "Workflow.Faults.ReviewModelSol.copy_emits_return_and_cap_effects")
}

func TestLean_Faults_ReviewModelSol_countNamed_changes_named_return(t *testing.T) {
	mrFaultsReviewModelSol.Check(t, "Workflow.Faults.ReviewModelSol.countNamed_changes_named_return")
}

func TestLean_Faults_ReviewModelSol_countNamed_refused(t *testing.T) {
	mrFaultsReviewModelSol.Check(t, "Workflow.Faults.ReviewModelSol.countNamed_refused")
}

func TestLean_Faults_ReviewModelSol_countNamed_satisfies_failed_fix_rule(t *testing.T) {
	mrFaultsReviewModelSol.Check(t, "Workflow.Faults.ReviewModelSol.countNamed_satisfies_failed_fix_rule")
}

func TestLean_Faults_ReviewModelSol_countNamed_satisfies_non_fix_uncounted(t *testing.T) {
	mrFaultsReviewModelSol.Check(t, "Workflow.Faults.ReviewModelSol.countNamed_satisfies_non_fix_uncounted")
}

func TestLean_Faults_ReviewModelSol_endOnly_has_no_return_or_cap_effects(t *testing.T) {
	mrFaultsReviewModelSol.Check(t, "Workflow.Faults.ReviewModelSol.endOnly_has_no_return_or_cap_effects")
}

func TestLean_Faults_ReviewModelSol_endOnly_refused(t *testing.T) {
	mrFaultsReviewModelSol.Check(t, "Workflow.Faults.ReviewModelSol.endOnly_refused")
}

func TestLean_Faults_ReviewModelSol_endOnly_satisfies_failed_fix_rule(t *testing.T) {
	mrFaultsReviewModelSol.Check(t, "Workflow.Faults.ReviewModelSol.endOnly_satisfies_failed_fix_rule")
}

func TestLean_Faults_ReviewModelSol_endOnly_satisfies_non_fix_uncounted(t *testing.T) {
	mrFaultsReviewModelSol.Check(t, "Workflow.Faults.ReviewModelSol.endOnly_satisfies_non_fix_uncounted")
}

func TestLean_Faults_ReviewModelSol_ignoreNonFix_leaves_tester_unreturned(t *testing.T) {
	mrFaultsReviewModelSol.Check(t, "Workflow.Faults.ReviewModelSol.ignoreNonFix_leaves_tester_unreturned")
}

func TestLean_Faults_ReviewModelSol_ignoreNonFix_refused(t *testing.T) {
	mrFaultsReviewModelSol.Check(t, "Workflow.Faults.ReviewModelSol.ignoreNonFix_refused")
}

func TestLean_Faults_ReviewModelSol_ignoreNonFix_satisfies_failed_fix_rule(t *testing.T) {
	mrFaultsReviewModelSol.Check(t, "Workflow.Faults.ReviewModelSol.ignoreNonFix_satisfies_failed_fix_rule")
}

func TestLean_Faults_ReviewModelSol_ignoreNonFix_satisfies_non_fix_uncounted(t *testing.T) {
	mrFaultsReviewModelSol.Check(t, "Workflow.Faults.ReviewModelSol.ignoreNonFix_satisfies_non_fix_uncounted")
}

func TestLean_Faults_ReviewModelSol_noOp_fails_failed_fix_rule(t *testing.T) {
	mrFaultsReviewModelSol.Check(t, "Workflow.Faults.ReviewModelSol.noOp_fails_failed_fix_rule")
}

func TestLean_Faults_ReviewModelSol_noOp_refused(t *testing.T) {
	mrFaultsReviewModelSol.Check(t, "Workflow.Faults.ReviewModelSol.noOp_refused")
}

func TestLean_Faults_ReviewModelSol_noOp_satisfies_non_fix_uncounted(t *testing.T) {
	mrFaultsReviewModelSol.Check(t, "Workflow.Faults.ReviewModelSol.noOp_satisfies_non_fix_uncounted")
}

var mrFaultsReviewReportFrameSol = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewReportFrameSol",
	"Workflow.Faults.ReviewReportFrameSol.after_effects",
	"Workflow.Faults.ReviewReportFrameSol.after_get",
	"Workflow.Faults.ReviewReportFrameSol.after_starts",
	"Workflow.Faults.ReviewReportFrameSol.after_tasks",
	"Workflow.Faults.ReviewReportFrameSol.promote_frame",
	"Workflow.Faults.ReviewReportFrameSol.promote_key",
	"Workflow.Faults.ReviewReportFrameSol.promote_running",
	"Workflow.Faults.ReviewReportFrameSol.promoted_get",
	"Workflow.Faults.ReviewReportFrameSol.unearned_finish_and_unrelated_tell",
	"Workflow.Faults.ReviewReportFrameSol.valid_defect_fixture")

func TestLean_Faults_ReviewReportFrameSol_after_effects(t *testing.T) {
	mrFaultsReviewReportFrameSol.Check(t, "Workflow.Faults.ReviewReportFrameSol.after_effects")
}

func TestLean_Faults_ReviewReportFrameSol_after_get(t *testing.T) {
	mrFaultsReviewReportFrameSol.Check(t, "Workflow.Faults.ReviewReportFrameSol.after_get")
}

func TestLean_Faults_ReviewReportFrameSol_after_starts(t *testing.T) {
	mrFaultsReviewReportFrameSol.Check(t, "Workflow.Faults.ReviewReportFrameSol.after_starts")
}

func TestLean_Faults_ReviewReportFrameSol_after_tasks(t *testing.T) {
	mrFaultsReviewReportFrameSol.Check(t, "Workflow.Faults.ReviewReportFrameSol.after_tasks")
}

func TestLean_Faults_ReviewReportFrameSol_promote_frame(t *testing.T) {
	mrFaultsReviewReportFrameSol.Check(t, "Workflow.Faults.ReviewReportFrameSol.promote_frame")
}

func TestLean_Faults_ReviewReportFrameSol_promote_key(t *testing.T) {
	mrFaultsReviewReportFrameSol.Check(t, "Workflow.Faults.ReviewReportFrameSol.promote_key")
}

func TestLean_Faults_ReviewReportFrameSol_promote_running(t *testing.T) {
	mrFaultsReviewReportFrameSol.Check(t, "Workflow.Faults.ReviewReportFrameSol.promote_running")
}

func TestLean_Faults_ReviewReportFrameSol_promoted_get(t *testing.T) {
	mrFaultsReviewReportFrameSol.Check(t, "Workflow.Faults.ReviewReportFrameSol.promoted_get")
}

func TestLean_Faults_ReviewReportFrameSol_unearned_finish_and_unrelated_tell(t *testing.T) {
	mrFaultsReviewReportFrameSol.Check(t, "Workflow.Faults.ReviewReportFrameSol.unearned_finish_and_unrelated_tell")
}

func TestLean_Faults_ReviewReportFrameSol_valid_defect_fixture(t *testing.T) {
	mrFaultsReviewReportFrameSol.Check(t, "Workflow.Faults.ReviewReportFrameSol.valid_defect_fixture")
}

var mrFaultsReviewReportInputSol = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewReportInputSol",
	"Workflow.Faults.ReviewReportInputSol.arbitrary_input_wait_and_start",
	"Workflow.Faults.ReviewReportInputSol.bad_input_defect_frame",
	"Workflow.Faults.ReviewReportInputSol.modified_defects",
	"Workflow.Faults.ReviewReportInputSol.modified_entered",
	"Workflow.Faults.ReviewReportInputSol.modified_length",
	"Workflow.Faults.ReviewReportInputSol.modified_ne",
	"Workflow.Faults.ReviewReportInputSol.modified_returned",
	"Workflow.Faults.ReviewReportInputSol.modified_self",
	"Workflow.Faults.ReviewReportInputSol.modified_starts",
	"Workflow.Faults.ReviewReportInputSol.other_case",
	"Workflow.Faults.ReviewReportInputSol.selected",
	"Workflow.Faults.ReviewReportInputSol.wrong_kind",
	"Workflow.Faults.ReviewReportInputSol.wrong_start")

func TestLean_Faults_ReviewReportInputSol_arbitrary_input_wait_and_start(t *testing.T) {
	mrFaultsReviewReportInputSol.Check(t, "Workflow.Faults.ReviewReportInputSol.arbitrary_input_wait_and_start")
}

func TestLean_Faults_ReviewReportInputSol_bad_input_defect_frame(t *testing.T) {
	mrFaultsReviewReportInputSol.Check(t, "Workflow.Faults.ReviewReportInputSol.bad_input_defect_frame")
}

func TestLean_Faults_ReviewReportInputSol_modified_defects(t *testing.T) {
	mrFaultsReviewReportInputSol.Check(t, "Workflow.Faults.ReviewReportInputSol.modified_defects")
}

func TestLean_Faults_ReviewReportInputSol_modified_entered(t *testing.T) {
	mrFaultsReviewReportInputSol.Check(t, "Workflow.Faults.ReviewReportInputSol.modified_entered")
}

func TestLean_Faults_ReviewReportInputSol_modified_length(t *testing.T) {
	mrFaultsReviewReportInputSol.Check(t, "Workflow.Faults.ReviewReportInputSol.modified_length")
}

func TestLean_Faults_ReviewReportInputSol_modified_ne(t *testing.T) {
	mrFaultsReviewReportInputSol.Check(t, "Workflow.Faults.ReviewReportInputSol.modified_ne")
}

func TestLean_Faults_ReviewReportInputSol_modified_returned(t *testing.T) {
	mrFaultsReviewReportInputSol.Check(t, "Workflow.Faults.ReviewReportInputSol.modified_returned")
}

func TestLean_Faults_ReviewReportInputSol_modified_self(t *testing.T) {
	mrFaultsReviewReportInputSol.Check(t, "Workflow.Faults.ReviewReportInputSol.modified_self")
}

func TestLean_Faults_ReviewReportInputSol_modified_starts(t *testing.T) {
	mrFaultsReviewReportInputSol.Check(t, "Workflow.Faults.ReviewReportInputSol.modified_starts")
}

func TestLean_Faults_ReviewReportInputSol_other_case(t *testing.T) {
	mrFaultsReviewReportInputSol.Check(t, "Workflow.Faults.ReviewReportInputSol.other_case")
}

func TestLean_Faults_ReviewReportInputSol_selected(t *testing.T) {
	mrFaultsReviewReportInputSol.Check(t, "Workflow.Faults.ReviewReportInputSol.selected")
}

func TestLean_Faults_ReviewReportInputSol_wrong_kind(t *testing.T) {
	mrFaultsReviewReportInputSol.Check(t, "Workflow.Faults.ReviewReportInputSol.wrong_kind")
}

func TestLean_Faults_ReviewReportInputSol_wrong_start(t *testing.T) {
	mrFaultsReviewReportInputSol.Check(t, "Workflow.Faults.ReviewReportInputSol.wrong_start")
}

var mrFaultsReviewReportRefused = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewReportRefused",
	"Workflow.Faults.ReviewReportRefused.badInput_holds_a",
	"Workflow.Faults.ReviewReportRefused.badInput_start_misplaced",
	"Workflow.Faults.ReviewReportRefused.copy_meets_gate",
	"Workflow.Faults.ReviewReportRefused.defect_frame_effects_refuse_overFinish",
	"Workflow.Faults.ReviewReportRefused.defect_frame_refuses_overFinish",
	"Workflow.Faults.ReviewReportRefused.overFinish_finishes_x",
	"Workflow.Faults.ReviewReportRefused.report_path_refuses_badInput",
	"Workflow.Faults.ReviewReportRefused.report_path_refuses_overFinish",
	"Workflow.Faults.ReviewReportRefused.running_of_cases")

func TestLean_Faults_ReviewReportRefused_badInput_holds_a(t *testing.T) {
	mrFaultsReviewReportRefused.Check(t, "Workflow.Faults.ReviewReportRefused.badInput_holds_a")
}

func TestLean_Faults_ReviewReportRefused_badInput_start_misplaced(t *testing.T) {
	mrFaultsReviewReportRefused.Check(t, "Workflow.Faults.ReviewReportRefused.badInput_start_misplaced")
}

func TestLean_Faults_ReviewReportRefused_copy_meets_gate(t *testing.T) {
	mrFaultsReviewReportRefused.Check(t, "Workflow.Faults.ReviewReportRefused.copy_meets_gate")
}

func TestLean_Faults_ReviewReportRefused_defect_frame_effects_refuse_overFinish(t *testing.T) {
	mrFaultsReviewReportRefused.Check(t, "Workflow.Faults.ReviewReportRefused.defect_frame_effects_refuse_overFinish")
}

func TestLean_Faults_ReviewReportRefused_defect_frame_refuses_overFinish(t *testing.T) {
	mrFaultsReviewReportRefused.Check(t, "Workflow.Faults.ReviewReportRefused.defect_frame_refuses_overFinish")
}

func TestLean_Faults_ReviewReportRefused_overFinish_finishes_x(t *testing.T) {
	mrFaultsReviewReportRefused.Check(t, "Workflow.Faults.ReviewReportRefused.overFinish_finishes_x")
}

func TestLean_Faults_ReviewReportRefused_report_path_refuses_badInput(t *testing.T) {
	mrFaultsReviewReportRefused.Check(t, "Workflow.Faults.ReviewReportRefused.report_path_refuses_badInput")
}

func TestLean_Faults_ReviewReportRefused_report_path_refuses_overFinish(t *testing.T) {
	mrFaultsReviewReportRefused.Check(t, "Workflow.Faults.ReviewReportRefused.report_path_refuses_overFinish")
}

func TestLean_Faults_ReviewReportRefused_running_of_cases(t *testing.T) {
	mrFaultsReviewReportRefused.Check(t, "Workflow.Faults.ReviewReportRefused.running_of_cases")
}

var mrFaultsReviewRerunNonImplementing = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewRerunNonImplementing",
	"Workflow.Faults.ReviewRerunNonImplementing.control",
	"Workflow.Faults.ReviewRerunNonImplementing.copy_runs_again",
	"Workflow.Faults.ReviewRerunNonImplementing.refutes",
	"Workflow.Faults.ReviewRerunNonImplementing.rejoin_control",
	"Workflow.Faults.ReviewRerunNonImplementing.rejoin_refutes",
	"Workflow.Faults.ReviewRerunNonImplementing.skips_eq",
	"Workflow.Faults.ReviewRerunNonImplementing.skips_whole")

func TestLean_Faults_ReviewRerunNonImplementing_control(t *testing.T) {
	mrFaultsReviewRerunNonImplementing.Check(t, "Workflow.Faults.ReviewRerunNonImplementing.control")
}

func TestLean_Faults_ReviewRerunNonImplementing_copy_runs_again(t *testing.T) {
	mrFaultsReviewRerunNonImplementing.Check(t, "Workflow.Faults.ReviewRerunNonImplementing.copy_runs_again")
}

func TestLean_Faults_ReviewRerunNonImplementing_refutes(t *testing.T) {
	mrFaultsReviewRerunNonImplementing.Check(t, "Workflow.Faults.ReviewRerunNonImplementing.refutes")
}

func TestLean_Faults_ReviewRerunNonImplementing_rejoin_control(t *testing.T) {
	mrFaultsReviewRerunNonImplementing.Check(t, "Workflow.Faults.ReviewRerunNonImplementing.rejoin_control")
}

func TestLean_Faults_ReviewRerunNonImplementing_rejoin_refutes(t *testing.T) {
	mrFaultsReviewRerunNonImplementing.Check(t, "Workflow.Faults.ReviewRerunNonImplementing.rejoin_refutes")
}

func TestLean_Faults_ReviewRerunNonImplementing_skips_eq(t *testing.T) {
	mrFaultsReviewRerunNonImplementing.Check(t, "Workflow.Faults.ReviewRerunNonImplementing.skips_eq")
}

func TestLean_Faults_ReviewRerunNonImplementing_skips_whole(t *testing.T) {
	mrFaultsReviewRerunNonImplementing.Check(t, "Workflow.Faults.ReviewRerunNonImplementing.skips_whole")
}

var mrFaultsReviewRerunOtherWaiter = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewRerunOtherWaiter",
	"Workflow.Faults.ReviewRerunOtherWaiter.b_starts_fresh",
	"Workflow.Faults.ReviewRerunOtherWaiter.b_waiters_fresh",
	"Workflow.Faults.ReviewRerunOtherWaiter.control",
	"Workflow.Faults.ReviewRerunOtherWaiter.markOthers_own",
	"Workflow.Faults.ReviewRerunOtherWaiter.othersFresh_whole",
	"Workflow.Faults.ReviewRerunOtherWaiter.refutes")

func TestLean_Faults_ReviewRerunOtherWaiter_b_starts_fresh(t *testing.T) {
	mrFaultsReviewRerunOtherWaiter.Check(t, "Workflow.Faults.ReviewRerunOtherWaiter.b_starts_fresh")
}

func TestLean_Faults_ReviewRerunOtherWaiter_b_waiters_fresh(t *testing.T) {
	mrFaultsReviewRerunOtherWaiter.Check(t, "Workflow.Faults.ReviewRerunOtherWaiter.b_waiters_fresh")
}

func TestLean_Faults_ReviewRerunOtherWaiter_control(t *testing.T) {
	mrFaultsReviewRerunOtherWaiter.Check(t, "Workflow.Faults.ReviewRerunOtherWaiter.control")
}

func TestLean_Faults_ReviewRerunOtherWaiter_markOthers_own(t *testing.T) {
	mrFaultsReviewRerunOtherWaiter.Check(t, "Workflow.Faults.ReviewRerunOtherWaiter.markOthers_own")
}

func TestLean_Faults_ReviewRerunOtherWaiter_othersFresh_whole(t *testing.T) {
	mrFaultsReviewRerunOtherWaiter.Check(t, "Workflow.Faults.ReviewRerunOtherWaiter.othersFresh_whole")
}

func TestLean_Faults_ReviewRerunOtherWaiter_refutes(t *testing.T) {
	mrFaultsReviewRerunOtherWaiter.Check(t, "Workflow.Faults.ReviewRerunOtherWaiter.refutes")
}

var mrFaultsReviewRerunOwner2H = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewRerunOwner2H",
	"Workflow.Faults.ReviewRerunOwner2H.control",
	"Workflow.Faults.ReviewRerunOwner2H.copy_meets",
	"Workflow.Faults.ReviewRerunOwner2H.copy_tells_once",
	"Workflow.Faults.ReviewRerunOwner2H.refutes")

func TestLean_Faults_ReviewRerunOwner2H_control(t *testing.T) {
	mrFaultsReviewRerunOwner2H.Check(t, "Workflow.Faults.ReviewRerunOwner2H.control")
}

func TestLean_Faults_ReviewRerunOwner2H_copy_meets(t *testing.T) {
	mrFaultsReviewRerunOwner2H.Check(t, "Workflow.Faults.ReviewRerunOwner2H.copy_meets")
}

func TestLean_Faults_ReviewRerunOwner2H_copy_tells_once(t *testing.T) {
	mrFaultsReviewRerunOwner2H.Check(t, "Workflow.Faults.ReviewRerunOwner2H.copy_tells_once")
}

func TestLean_Faults_ReviewRerunOwner2H_refutes(t *testing.T) {
	mrFaultsReviewRerunOwner2H.Check(t, "Workflow.Faults.ReviewRerunOwner2H.refutes")
}

var mrFaultsReviewRerunWords = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewRerunWords",
	"Workflow.Faults.ReviewRerunWords.control",
	"Workflow.Faults.ReviewRerunWords.countP_garble",
	"Workflow.Faults.ReviewRerunWords.garble_cases",
	"Workflow.Faults.ReviewRerunWords.garble_same",
	"Workflow.Faults.ReviewRerunWords.refutes")

func TestLean_Faults_ReviewRerunWords_control(t *testing.T) {
	mrFaultsReviewRerunWords.Check(t, "Workflow.Faults.ReviewRerunWords.control")
}

func TestLean_Faults_ReviewRerunWords_countP_garble(t *testing.T) {
	mrFaultsReviewRerunWords.Check(t, "Workflow.Faults.ReviewRerunWords.countP_garble")
}

func TestLean_Faults_ReviewRerunWords_garble_cases(t *testing.T) {
	mrFaultsReviewRerunWords.Check(t, "Workflow.Faults.ReviewRerunWords.garble_cases")
}

func TestLean_Faults_ReviewRerunWords_garble_same(t *testing.T) {
	mrFaultsReviewRerunWords.Check(t, "Workflow.Faults.ReviewRerunWords.garble_same")
}

func TestLean_Faults_ReviewRerunWords_refutes(t *testing.T) {
	mrFaultsReviewRerunWords.Check(t, "Workflow.Faults.ReviewRerunWords.refutes")
}

var mrFaultsReviewReturnExactRefused = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewReturnExactRefused",
	"Workflow.Faults.ReviewReturnExactRefused.bad_caps",
	"Workflow.Faults.ReviewReturnExactRefused.bad_counts",
	"Workflow.Faults.ReviewReturnExactRefused.childrenInstead_meets_r3",
	"Workflow.Faults.ReviewReturnExactRefused.childrenInstead_refused",
	"Workflow.Faults.ReviewReturnExactRefused.copy_heads",
	"Workflow.Faults.ReviewReturnExactRefused.heldOwe_of_ne",
	"Workflow.Faults.ReviewReturnExactRefused.isStart_held",
	"Workflow.Faults.ReviewReturnExactRefused.meets_r3_of",
	"Workflow.Faults.ReviewReturnExactRefused.opensRight_cons",
	"Workflow.Faults.ReviewReturnExactRefused.opensRight_prepend",
	"Workflow.Faults.ReviewReturnExactRefused.original_eight",
	"Workflow.Faults.ReviewReturnExactRefused.original_order",
	"Workflow.Faults.ReviewReturnExactRefused.postFirst_fixture",
	"Workflow.Faults.ReviewReturnExactRefused.postFirst_meets_r3",
	"Workflow.Faults.ReviewReturnExactRefused.postFirst_other",
	"Workflow.Faults.ReviewReturnExactRefused.postFirst_refused",
	"Workflow.Faults.ReviewReturnExactRefused.ready_head",
	"Workflow.Faults.ReviewReturnExactRefused.strayMoot_meets_r3",
	"Workflow.Faults.ReviewReturnExactRefused.strayMoot_refused",
	"Workflow.Faults.ReviewReturnExactRefused.strayMoots_kind",
	"Workflow.Faults.ReviewReturnExactRefused.wrong_held")

func TestLean_Faults_ReviewReturnExactRefused_bad_caps(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.bad_caps")
}

func TestLean_Faults_ReviewReturnExactRefused_bad_counts(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.bad_counts")
}

func TestLean_Faults_ReviewReturnExactRefused_childrenInstead_meets_r3(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.childrenInstead_meets_r3")
}

func TestLean_Faults_ReviewReturnExactRefused_childrenInstead_refused(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.childrenInstead_refused")
}

func TestLean_Faults_ReviewReturnExactRefused_copy_heads(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.copy_heads")
}

func TestLean_Faults_ReviewReturnExactRefused_heldOwe_of_ne(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.heldOwe_of_ne")
}

func TestLean_Faults_ReviewReturnExactRefused_isStart_held(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.isStart_held")
}

func TestLean_Faults_ReviewReturnExactRefused_meets_r3_of(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.meets_r3_of")
}

func TestLean_Faults_ReviewReturnExactRefused_opensRight_cons(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.opensRight_cons")
}

func TestLean_Faults_ReviewReturnExactRefused_opensRight_prepend(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.opensRight_prepend")
}

func TestLean_Faults_ReviewReturnExactRefused_original_eight(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.original_eight")
}

func TestLean_Faults_ReviewReturnExactRefused_original_order(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.original_order")
}

func TestLean_Faults_ReviewReturnExactRefused_postFirst_fixture(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.postFirst_fixture")
}

func TestLean_Faults_ReviewReturnExactRefused_postFirst_meets_r3(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.postFirst_meets_r3")
}

func TestLean_Faults_ReviewReturnExactRefused_postFirst_other(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.postFirst_other")
}

func TestLean_Faults_ReviewReturnExactRefused_postFirst_refused(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.postFirst_refused")
}

func TestLean_Faults_ReviewReturnExactRefused_ready_head(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.ready_head")
}

func TestLean_Faults_ReviewReturnExactRefused_strayMoot_meets_r3(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.strayMoot_meets_r3")
}

func TestLean_Faults_ReviewReturnExactRefused_strayMoot_refused(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.strayMoot_refused")
}

func TestLean_Faults_ReviewReturnExactRefused_strayMoots_kind(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.strayMoots_kind")
}

func TestLean_Faults_ReviewReturnExactRefused_wrong_held(t *testing.T) {
	mrFaultsReviewReturnExactRefused.Check(t, "Workflow.Faults.ReviewReturnExactRefused.wrong_held")
}

var mrFaultsReviewReturnOrderSol = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewReturnOrderSol",
	"Workflow.Faults.ReviewReturnOrderSol.bad_counts",
	"Workflow.Faults.ReviewReturnOrderSol.bad_ends",
	"Workflow.Faults.ReviewReturnOrderSol.bad_opens",
	"Workflow.Faults.ReviewReturnOrderSol.bad_order",
	"Workflow.Faults.ReviewReturnOrderSol.ids_stay_in_order",
	"Workflow.Faults.ReviewReturnOrderSol.lifted_members",
	"Workflow.Faults.ReviewReturnOrderSol.original_nine",
	"Workflow.Faults.ReviewReturnOrderSol.original_order",
	"Workflow.Faults.ReviewReturnOrderSol.reordered_exact",
	"Workflow.Faults.ReviewReturnOrderSol.reordered_fixture",
	"Workflow.Faults.ReviewReturnOrderSol.reordered_other",
	"Workflow.Faults.ReviewReturnOrderSol.reordered_output_differs",
	"Workflow.Faults.ReviewReturnOrderSol.reordered_rule",
	"Workflow.Faults.ReviewReturnOrderSol.reordered_satisfies_whole")

func TestLean_Faults_ReviewReturnOrderSol_bad_counts(t *testing.T) {
	mrFaultsReviewReturnOrderSol.Check(t, "Workflow.Faults.ReviewReturnOrderSol.bad_counts")
}

func TestLean_Faults_ReviewReturnOrderSol_bad_ends(t *testing.T) {
	mrFaultsReviewReturnOrderSol.Check(t, "Workflow.Faults.ReviewReturnOrderSol.bad_ends")
}

func TestLean_Faults_ReviewReturnOrderSol_bad_opens(t *testing.T) {
	mrFaultsReviewReturnOrderSol.Check(t, "Workflow.Faults.ReviewReturnOrderSol.bad_opens")
}

func TestLean_Faults_ReviewReturnOrderSol_bad_order(t *testing.T) {
	mrFaultsReviewReturnOrderSol.Check(t, "Workflow.Faults.ReviewReturnOrderSol.bad_order")
}

func TestLean_Faults_ReviewReturnOrderSol_ids_stay_in_order(t *testing.T) {
	mrFaultsReviewReturnOrderSol.Check(t, "Workflow.Faults.ReviewReturnOrderSol.ids_stay_in_order")
}

func TestLean_Faults_ReviewReturnOrderSol_lifted_members(t *testing.T) {
	mrFaultsReviewReturnOrderSol.Check(t, "Workflow.Faults.ReviewReturnOrderSol.lifted_members")
}

func TestLean_Faults_ReviewReturnOrderSol_original_nine(t *testing.T) {
	mrFaultsReviewReturnOrderSol.Check(t, "Workflow.Faults.ReviewReturnOrderSol.original_nine")
}

func TestLean_Faults_ReviewReturnOrderSol_original_order(t *testing.T) {
	mrFaultsReviewReturnOrderSol.Check(t, "Workflow.Faults.ReviewReturnOrderSol.original_order")
}

func TestLean_Faults_ReviewReturnOrderSol_reordered_exact(t *testing.T) {
	mrFaultsReviewReturnOrderSol.Check(t, "Workflow.Faults.ReviewReturnOrderSol.reordered_exact")
}

func TestLean_Faults_ReviewReturnOrderSol_reordered_fixture(t *testing.T) {
	mrFaultsReviewReturnOrderSol.Check(t, "Workflow.Faults.ReviewReturnOrderSol.reordered_fixture")
}

func TestLean_Faults_ReviewReturnOrderSol_reordered_other(t *testing.T) {
	mrFaultsReviewReturnOrderSol.Check(t, "Workflow.Faults.ReviewReturnOrderSol.reordered_other")
}

func TestLean_Faults_ReviewReturnOrderSol_reordered_output_differs(t *testing.T) {
	mrFaultsReviewReturnOrderSol.Check(t, "Workflow.Faults.ReviewReturnOrderSol.reordered_output_differs")
}

func TestLean_Faults_ReviewReturnOrderSol_reordered_rule(t *testing.T) {
	mrFaultsReviewReturnOrderSol.Check(t, "Workflow.Faults.ReviewReturnOrderSol.reordered_rule")
}

func TestLean_Faults_ReviewReturnOrderSol_reordered_satisfies_whole(t *testing.T) {
	mrFaultsReviewReturnOrderSol.Check(t, "Workflow.Faults.ReviewReturnOrderSol.reordered_satisfies_whole")
}

var mrFaultsReviewReturnRecipientsSol = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewReturnRecipientsSol",
	"Workflow.Faults.ReviewReturnRecipientsSol.extra_claim_receives_a_tell",
	"Workflow.Faults.ReviewReturnRecipientsSol.extra_recipient_satisfies_return_rule",
	"Workflow.Faults.ReviewReturnRecipientsSol.prefix_counts",
	"Workflow.Faults.ReviewReturnRecipientsSol.prefix_ends")

func TestLean_Faults_ReviewReturnRecipientsSol_extra_claim_receives_a_tell(t *testing.T) {
	mrFaultsReviewReturnRecipientsSol.Check(t, "Workflow.Faults.ReviewReturnRecipientsSol.extra_claim_receives_a_tell")
}

func TestLean_Faults_ReviewReturnRecipientsSol_extra_recipient_satisfies_return_rule(t *testing.T) {
	mrFaultsReviewReturnRecipientsSol.Check(t, "Workflow.Faults.ReviewReturnRecipientsSol.extra_recipient_satisfies_return_rule")
}

func TestLean_Faults_ReviewReturnRecipientsSol_prefix_counts(t *testing.T) {
	mrFaultsReviewReturnRecipientsSol.Check(t, "Workflow.Faults.ReviewReturnRecipientsSol.prefix_counts")
}

func TestLean_Faults_ReviewReturnRecipientsSol_prefix_ends(t *testing.T) {
	mrFaultsReviewReturnRecipientsSol.Check(t, "Workflow.Faults.ReviewReturnRecipientsSol.prefix_ends")
}

var mrFaultsReviewReturnRefused = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewReturnRefused",
	"Workflow.Faults.ReviewReturnRefused.duplicate_starts_refused",
	"Workflow.Faults.ReviewReturnRefused.extra_recipient_refused",
	"Workflow.Faults.ReviewReturnRefused.wrong_starts_refused")

func TestLean_Faults_ReviewReturnRefused_duplicate_starts_refused(t *testing.T) {
	mrFaultsReviewReturnRefused.Check(t, "Workflow.Faults.ReviewReturnRefused.duplicate_starts_refused")
}

func TestLean_Faults_ReviewReturnRefused_extra_recipient_refused(t *testing.T) {
	mrFaultsReviewReturnRefused.Check(t, "Workflow.Faults.ReviewReturnRefused.extra_recipient_refused")
}

func TestLean_Faults_ReviewReturnRefused_wrong_starts_refused(t *testing.T) {
	mrFaultsReviewReturnRefused.Check(t, "Workflow.Faults.ReviewReturnRefused.wrong_starts_refused")
}

var mrFaultsReviewReturnRefused2 = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewReturnRefused2",
	"Workflow.Faults.ReviewReturnRefused2.getElem?_getD",
	"Workflow.Faults.ReviewReturnRefused2.poisoned_refused",
	"Workflow.Faults.ReviewReturnRefused2.reordered_refused")

func TestLean_Faults_ReviewReturnRefused2_getElem_q_getD(t *testing.T) {
	mrFaultsReviewReturnRefused2.Check(t, "Workflow.Faults.ReviewReturnRefused2.getElem?_getD")
}

func TestLean_Faults_ReviewReturnRefused2_poisoned_refused(t *testing.T) {
	mrFaultsReviewReturnRefused2.Check(t, "Workflow.Faults.ReviewReturnRefused2.poisoned_refused")
}

func TestLean_Faults_ReviewReturnRefused2_reordered_refused(t *testing.T) {
	mrFaultsReviewReturnRefused2.Check(t, "Workflow.Faults.ReviewReturnRefused2.reordered_refused")
}

var mrFaultsReviewReturnSol = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewReturnSol",
	"Workflow.Faults.ReviewReturnSol.duplicate_last",
	"Workflow.Faults.ReviewReturnSol.duplicate_starts_satisfy_return_rule",
	"Workflow.Faults.ReviewReturnSol.two_return_starts",
	"Workflow.Faults.ReviewReturnSol.wrong_cap",
	"Workflow.Faults.ReviewReturnSol.wrong_counts",
	"Workflow.Faults.ReviewReturnSol.wrong_ends",
	"Workflow.Faults.ReviewReturnSol.wrong_required_claims_are_refused",
	"Workflow.Faults.ReviewReturnSol.wrong_start_and_cap_payloads",
	"Workflow.Faults.ReviewReturnSol.wrong_starts_satisfy_return_rule")

func TestLean_Faults_ReviewReturnSol_duplicate_last(t *testing.T) {
	mrFaultsReviewReturnSol.Check(t, "Workflow.Faults.ReviewReturnSol.duplicate_last")
}

func TestLean_Faults_ReviewReturnSol_duplicate_starts_satisfy_return_rule(t *testing.T) {
	mrFaultsReviewReturnSol.Check(t, "Workflow.Faults.ReviewReturnSol.duplicate_starts_satisfy_return_rule")
}

func TestLean_Faults_ReviewReturnSol_two_return_starts(t *testing.T) {
	mrFaultsReviewReturnSol.Check(t, "Workflow.Faults.ReviewReturnSol.two_return_starts")
}

func TestLean_Faults_ReviewReturnSol_wrong_cap(t *testing.T) {
	mrFaultsReviewReturnSol.Check(t, "Workflow.Faults.ReviewReturnSol.wrong_cap")
}

func TestLean_Faults_ReviewReturnSol_wrong_counts(t *testing.T) {
	mrFaultsReviewReturnSol.Check(t, "Workflow.Faults.ReviewReturnSol.wrong_counts")
}

func TestLean_Faults_ReviewReturnSol_wrong_ends(t *testing.T) {
	mrFaultsReviewReturnSol.Check(t, "Workflow.Faults.ReviewReturnSol.wrong_ends")
}

func TestLean_Faults_ReviewReturnSol_wrong_required_claims_are_refused(t *testing.T) {
	mrFaultsReviewReturnSol.Check(t, "Workflow.Faults.ReviewReturnSol.wrong_required_claims_are_refused")
}

func TestLean_Faults_ReviewReturnSol_wrong_start_and_cap_payloads(t *testing.T) {
	mrFaultsReviewReturnSol.Check(t, "Workflow.Faults.ReviewReturnSol.wrong_start_and_cap_payloads")
}

func TestLean_Faults_ReviewReturnSol_wrong_starts_satisfy_return_rule(t *testing.T) {
	mrFaultsReviewReturnSol.Check(t, "Workflow.Faults.ReviewReturnSol.wrong_starts_satisfy_return_rule")
}

var mrFaultsReviewReturnWholeSol = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewReturnWholeSol",
	"Workflow.Faults.ReviewReturnWholeSol.corrupt_open_payload_present",
	"Workflow.Faults.ReviewReturnWholeSol.poison_cap_count",
	"Workflow.Faults.ReviewReturnWholeSol.poison_cap_identity",
	"Workflow.Faults.ReviewReturnWholeSol.poison_cap_seen",
	"Workflow.Faults.ReviewReturnWholeSol.poison_counts",
	"Workflow.Faults.ReviewReturnWholeSol.poison_ends",
	"Workflow.Faults.ReviewReturnWholeSol.poison_episode",
	"Workflow.Faults.ReviewReturnWholeSol.poison_non_open",
	"Workflow.Faults.ReviewReturnWholeSol.poison_opens",
	"Workflow.Faults.ReviewReturnWholeSol.poison_wrong_count",
	"Workflow.Faults.ReviewReturnWholeSol.poisoned_return_exact",
	"Workflow.Faults.ReviewReturnWholeSol.poisoned_return_rule",
	"Workflow.Faults.ReviewReturnWholeSol.poisoned_satisfies_whole")

func TestLean_Faults_ReviewReturnWholeSol_corrupt_open_payload_present(t *testing.T) {
	mrFaultsReviewReturnWholeSol.Check(t, "Workflow.Faults.ReviewReturnWholeSol.corrupt_open_payload_present")
}

func TestLean_Faults_ReviewReturnWholeSol_poison_cap_count(t *testing.T) {
	mrFaultsReviewReturnWholeSol.Check(t, "Workflow.Faults.ReviewReturnWholeSol.poison_cap_count")
}

func TestLean_Faults_ReviewReturnWholeSol_poison_cap_identity(t *testing.T) {
	mrFaultsReviewReturnWholeSol.Check(t, "Workflow.Faults.ReviewReturnWholeSol.poison_cap_identity")
}

func TestLean_Faults_ReviewReturnWholeSol_poison_cap_seen(t *testing.T) {
	mrFaultsReviewReturnWholeSol.Check(t, "Workflow.Faults.ReviewReturnWholeSol.poison_cap_seen")
}

func TestLean_Faults_ReviewReturnWholeSol_poison_counts(t *testing.T) {
	mrFaultsReviewReturnWholeSol.Check(t, "Workflow.Faults.ReviewReturnWholeSol.poison_counts")
}

func TestLean_Faults_ReviewReturnWholeSol_poison_ends(t *testing.T) {
	mrFaultsReviewReturnWholeSol.Check(t, "Workflow.Faults.ReviewReturnWholeSol.poison_ends")
}

func TestLean_Faults_ReviewReturnWholeSol_poison_episode(t *testing.T) {
	mrFaultsReviewReturnWholeSol.Check(t, "Workflow.Faults.ReviewReturnWholeSol.poison_episode")
}

func TestLean_Faults_ReviewReturnWholeSol_poison_non_open(t *testing.T) {
	mrFaultsReviewReturnWholeSol.Check(t, "Workflow.Faults.ReviewReturnWholeSol.poison_non_open")
}

func TestLean_Faults_ReviewReturnWholeSol_poison_opens(t *testing.T) {
	mrFaultsReviewReturnWholeSol.Check(t, "Workflow.Faults.ReviewReturnWholeSol.poison_opens")
}

func TestLean_Faults_ReviewReturnWholeSol_poison_wrong_count(t *testing.T) {
	mrFaultsReviewReturnWholeSol.Check(t, "Workflow.Faults.ReviewReturnWholeSol.poison_wrong_count")
}

func TestLean_Faults_ReviewReturnWholeSol_poisoned_return_exact(t *testing.T) {
	mrFaultsReviewReturnWholeSol.Check(t, "Workflow.Faults.ReviewReturnWholeSol.poisoned_return_exact")
}

func TestLean_Faults_ReviewReturnWholeSol_poisoned_return_rule(t *testing.T) {
	mrFaultsReviewReturnWholeSol.Check(t, "Workflow.Faults.ReviewReturnWholeSol.poisoned_return_rule")
}

func TestLean_Faults_ReviewReturnWholeSol_poisoned_satisfies_whole(t *testing.T) {
	mrFaultsReviewReturnWholeSol.Check(t, "Workflow.Faults.ReviewReturnWholeSol.poisoned_satisfies_whole")
}

var mrFaultsWaitingHoldsChange = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.WaitingHoldsChange",
	"Workflow.Faults.WaitingHoldsChange.deadlock",
	"Workflow.Faults.WaitingHoldsChange.refutes")

func TestLean_Faults_WaitingHoldsChange_deadlock(t *testing.T) {
	mrFaultsWaitingHoldsChange.Check(t, "Workflow.Faults.WaitingHoldsChange.deadlock")
}

func TestLean_Faults_WaitingHoldsChange_refutes(t *testing.T) {
	mrFaultsWaitingHoldsChange.Check(t, "Workflow.Faults.WaitingHoldsChange.refutes")
}

var mrRowsCapDoc = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.CapDoc",
	"Workflow.Rows.addAgent_agentsOf",
	"Workflow.Rows.capAgents_doc",
	"Workflow.Rows.capLoop",
	"Workflow.Rows.distinct_append_single",
	"Workflow.Rows.docCapAgents_claim",
	"Workflow.Rows.docCapAgents_complete",
	"Workflow.Rows.docCapAgents_nodup",
	"Workflow.Rows.find_claim",
	"Workflow.Rows.foldl_addAgent",
	"Workflow.Rows.foldl_keepNew_mem",
	"Workflow.Rows.foldl_keepNew_nodup",
	"Workflow.Rows.headD_append_of_ne",
	"Workflow.Rows.highestRun_cons_not",
	"Workflow.Rows.highestRun_cons_of",
	"Workflow.Rows.highestRun_none",
	"Workflow.Rows.highestRun_spec",
	"Workflow.Rows.indexLoop",
	"Workflow.Rows.mem_distinct",
	"Workflow.Rows.mem_promptedFrom",
	"Workflow.Rows.nodup_distinct",
	"Workflow.Rows.promptedFrom_cons",
	"Workflow.Rows.runsLoop")

func TestLean_Rows_CapDoc_Rows_addAgent_agentsOf(t *testing.T) {
	mrRowsCapDoc.Check(t, "Workflow.Rows.addAgent_agentsOf")
}

func TestLean_Rows_CapDoc_Rows_capAgents_doc(t *testing.T) {
	mrRowsCapDoc.Check(t, "Workflow.Rows.capAgents_doc")
}

func TestLean_Rows_CapDoc_Rows_capLoop(t *testing.T) {
	mrRowsCapDoc.Check(t, "Workflow.Rows.capLoop")
}

func TestLean_Rows_CapDoc_Rows_distinct_append_single(t *testing.T) {
	mrRowsCapDoc.Check(t, "Workflow.Rows.distinct_append_single")
}

func TestLean_Rows_CapDoc_Rows_docCapAgents_claim(t *testing.T) {
	mrRowsCapDoc.Check(t, "Workflow.Rows.docCapAgents_claim")
}

func TestLean_Rows_CapDoc_Rows_docCapAgents_complete(t *testing.T) {
	mrRowsCapDoc.Check(t, "Workflow.Rows.docCapAgents_complete")
}

func TestLean_Rows_CapDoc_Rows_docCapAgents_nodup(t *testing.T) {
	mrRowsCapDoc.Check(t, "Workflow.Rows.docCapAgents_nodup")
}

func TestLean_Rows_CapDoc_Rows_find_claim(t *testing.T) {
	mrRowsCapDoc.Check(t, "Workflow.Rows.find_claim")
}

func TestLean_Rows_CapDoc_Rows_foldl_addAgent(t *testing.T) {
	mrRowsCapDoc.Check(t, "Workflow.Rows.foldl_addAgent")
}

func TestLean_Rows_CapDoc_Rows_foldl_keepNew_mem(t *testing.T) {
	mrRowsCapDoc.Check(t, "Workflow.Rows.foldl_keepNew_mem")
}

func TestLean_Rows_CapDoc_Rows_foldl_keepNew_nodup(t *testing.T) {
	mrRowsCapDoc.Check(t, "Workflow.Rows.foldl_keepNew_nodup")
}

func TestLean_Rows_CapDoc_Rows_headD_append_of_ne(t *testing.T) {
	mrRowsCapDoc.Check(t, "Workflow.Rows.headD_append_of_ne")
}

func TestLean_Rows_CapDoc_Rows_highestRun_cons_not(t *testing.T) {
	mrRowsCapDoc.Check(t, "Workflow.Rows.highestRun_cons_not")
}

func TestLean_Rows_CapDoc_Rows_highestRun_cons_of(t *testing.T) {
	mrRowsCapDoc.Check(t, "Workflow.Rows.highestRun_cons_of")
}

func TestLean_Rows_CapDoc_Rows_highestRun_none(t *testing.T) {
	mrRowsCapDoc.Check(t, "Workflow.Rows.highestRun_none")
}

func TestLean_Rows_CapDoc_Rows_highestRun_spec(t *testing.T) {
	mrRowsCapDoc.Check(t, "Workflow.Rows.highestRun_spec")
}

func TestLean_Rows_CapDoc_Rows_indexLoop(t *testing.T) {
	mrRowsCapDoc.Check(t, "Workflow.Rows.indexLoop")
}

func TestLean_Rows_CapDoc_Rows_mem_distinct(t *testing.T) {
	mrRowsCapDoc.Check(t, "Workflow.Rows.mem_distinct")
}

func TestLean_Rows_CapDoc_Rows_mem_promptedFrom(t *testing.T) {
	mrRowsCapDoc.Check(t, "Workflow.Rows.mem_promptedFrom")
}

func TestLean_Rows_CapDoc_Rows_nodup_distinct(t *testing.T) {
	mrRowsCapDoc.Check(t, "Workflow.Rows.nodup_distinct")
}

func TestLean_Rows_CapDoc_Rows_promptedFrom_cons(t *testing.T) {
	mrRowsCapDoc.Check(t, "Workflow.Rows.promptedFrom_cons")
}

func TestLean_Rows_CapDoc_Rows_runsLoop(t *testing.T) {
	mrRowsCapDoc.Check(t, "Workflow.Rows.runsLoop")
}

var mrRowsCapTells = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.CapTells",
	"Workflow.Rows.capTells_cap",
	"Workflow.Rows.capTells_reruns",
	"Workflow.Rows.cap_enter",
	"Workflow.Rows.cap_enterReady",
	"Workflow.Rows.cap_holdsStart",
	"Workflow.Rows.cap_mootAgentTask",
	"Workflow.Rows.cap_mootOwed",
	"Workflow.Rows.cap_takeMerge",
	"Workflow.Rows.cap_waitAgent",
	"Workflow.Rows.countRound_tells_exact",
	"Workflow.Rows.countRound_tells_none",
	"Workflow.Rows.count_ite_emit_cap",
	"Workflow.Rows.count_ite_emit_cap_id",
	"Workflow.Rows.count_ite_eq",
	"Workflow.Rows.count_ite_eq_id",
	"Workflow.Rows.forIn_append_map",
	"Workflow.Rows.moot_not_cap",
	"Workflow.Rows.rerunTells_cap")

func TestLean_Rows_CapTells_Rows_capTells_cap(t *testing.T) {
	mrRowsCapTells.Check(t, "Workflow.Rows.capTells_cap")
}

func TestLean_Rows_CapTells_Rows_capTells_reruns(t *testing.T) {
	mrRowsCapTells.Check(t, "Workflow.Rows.capTells_reruns")
}

func TestLean_Rows_CapTells_Rows_cap_enter(t *testing.T) {
	mrRowsCapTells.Check(t, "Workflow.Rows.cap_enter")
}

func TestLean_Rows_CapTells_Rows_cap_enterReady(t *testing.T) {
	mrRowsCapTells.Check(t, "Workflow.Rows.cap_enterReady")
}

func TestLean_Rows_CapTells_Rows_cap_holdsStart(t *testing.T) {
	mrRowsCapTells.Check(t, "Workflow.Rows.cap_holdsStart")
}

func TestLean_Rows_CapTells_Rows_cap_mootAgentTask(t *testing.T) {
	mrRowsCapTells.Check(t, "Workflow.Rows.cap_mootAgentTask")
}

func TestLean_Rows_CapTells_Rows_cap_mootOwed(t *testing.T) {
	mrRowsCapTells.Check(t, "Workflow.Rows.cap_mootOwed")
}

func TestLean_Rows_CapTells_Rows_cap_takeMerge(t *testing.T) {
	mrRowsCapTells.Check(t, "Workflow.Rows.cap_takeMerge")
}

func TestLean_Rows_CapTells_Rows_cap_waitAgent(t *testing.T) {
	mrRowsCapTells.Check(t, "Workflow.Rows.cap_waitAgent")
}

func TestLean_Rows_CapTells_Rows_countRound_tells_exact(t *testing.T) {
	mrRowsCapTells.Check(t, "Workflow.Rows.countRound_tells_exact")
}

func TestLean_Rows_CapTells_Rows_countRound_tells_none(t *testing.T) {
	mrRowsCapTells.Check(t, "Workflow.Rows.countRound_tells_none")
}

func TestLean_Rows_CapTells_Rows_count_ite_emit_cap(t *testing.T) {
	mrRowsCapTells.Check(t, "Workflow.Rows.count_ite_emit_cap")
}

func TestLean_Rows_CapTells_Rows_count_ite_emit_cap_id(t *testing.T) {
	mrRowsCapTells.Check(t, "Workflow.Rows.count_ite_emit_cap_id")
}

func TestLean_Rows_CapTells_Rows_count_ite_eq(t *testing.T) {
	mrRowsCapTells.Check(t, "Workflow.Rows.count_ite_eq")
}

func TestLean_Rows_CapTells_Rows_count_ite_eq_id(t *testing.T) {
	mrRowsCapTells.Check(t, "Workflow.Rows.count_ite_eq_id")
}

func TestLean_Rows_CapTells_Rows_forIn_append_map(t *testing.T) {
	mrRowsCapTells.Check(t, "Workflow.Rows.forIn_append_map")
}

func TestLean_Rows_CapTells_Rows_moot_not_cap(t *testing.T) {
	mrRowsCapTells.Check(t, "Workflow.Rows.moot_not_cap")
}

func TestLean_Rows_CapTells_Rows_rerunTells_cap(t *testing.T) {
	mrRowsCapTells.Check(t, "Workflow.Rows.rerunTells_cap")
}

var mrRowsChangeGuard = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.ChangeGuard",
	"Workflow.Rows.ChangeGuard.cancel_frees_change",
	"Workflow.Rows.ChangeGuard.changeMayStart_rule",
	"Workflow.Rows.ChangeGuard.frees_change",
	"Workflow.Rows.ChangeGuard.never_guard_refuted",
	"Workflow.Rows.ChangeGuard.openRuns_guard_refuted",
	"Workflow.Rows.ChangeGuard.tasks_guard_refuted")

func TestLean_Rows_ChangeGuard_cancel_frees_change(t *testing.T) {
	mrRowsChangeGuard.Check(t, "Workflow.Rows.ChangeGuard.cancel_frees_change")
}

func TestLean_Rows_ChangeGuard_changeMayStart_rule(t *testing.T) {
	mrRowsChangeGuard.Check(t, "Workflow.Rows.ChangeGuard.changeMayStart_rule")
}

func TestLean_Rows_ChangeGuard_frees_change(t *testing.T) {
	mrRowsChangeGuard.Check(t, "Workflow.Rows.ChangeGuard.frees_change")
}

func TestLean_Rows_ChangeGuard_never_guard_refuted(t *testing.T) {
	mrRowsChangeGuard.Check(t, "Workflow.Rows.ChangeGuard.never_guard_refuted")
}

func TestLean_Rows_ChangeGuard_openRuns_guard_refuted(t *testing.T) {
	mrRowsChangeGuard.Check(t, "Workflow.Rows.ChangeGuard.openRuns_guard_refuted")
}

func TestLean_Rows_ChangeGuard_tasks_guard_refuted(t *testing.T) {
	mrRowsChangeGuard.Check(t, "Workflow.Rows.ChangeGuard.tasks_guard_refuted")
}

var mrRowsChangeStart = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.ChangeStart",
	"Workflow.Rows.ChangeStart.cancelled_before_merge",
	"Workflow.Rows.ChangeStart.changeStarts_rule",
	"Workflow.Rows.ChangeStart.held_control",
	"Workflow.Rows.ChangeStart.ignoresHold_refuted",
	"Workflow.Rows.ChangeStart.rule_starts_after_cancel",
	"Workflow.Rows.ChangeStart.today_never_starts",
	"Workflow.Rows.ChangeStart.today_refuted")

func TestLean_Rows_ChangeStart_cancelled_before_merge(t *testing.T) {
	mrRowsChangeStart.Check(t, "Workflow.Rows.ChangeStart.cancelled_before_merge")
}

func TestLean_Rows_ChangeStart_changeStarts_rule(t *testing.T) {
	mrRowsChangeStart.Check(t, "Workflow.Rows.ChangeStart.changeStarts_rule")
}

func TestLean_Rows_ChangeStart_held_control(t *testing.T) {
	mrRowsChangeStart.Check(t, "Workflow.Rows.ChangeStart.held_control")
}

func TestLean_Rows_ChangeStart_ignoresHold_refuted(t *testing.T) {
	mrRowsChangeStart.Check(t, "Workflow.Rows.ChangeStart.ignoresHold_refuted")
}

func TestLean_Rows_ChangeStart_rule_starts_after_cancel(t *testing.T) {
	mrRowsChangeStart.Check(t, "Workflow.Rows.ChangeStart.rule_starts_after_cancel")
}

func TestLean_Rows_ChangeStart_today_never_starts(t *testing.T) {
	mrRowsChangeStart.Check(t, "Workflow.Rows.ChangeStart.today_never_starts")
}

func TestLean_Rows_ChangeStart_today_refuted(t *testing.T) {
	mrRowsChangeStart.Check(t, "Workflow.Rows.ChangeStart.today_refuted")
}

var mrRowsEffects = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.Effects",
	"Workflow.Rows.capAgents_congr",
	"Workflow.Rows.count_emit",
	"Workflow.Rows.count_forget",
	"Workflow.Rows.count_ite",
	"Workflow.Rows.count_ite'",
	"Workflow.Rows.count_mk",
	"Workflow.Rows.count_mootAgentTask",
	"Workflow.Rows.count_mootOwed",
	"Workflow.Rows.count_remember",
	"Workflow.Rows.count_rememberHeld",
	"Workflow.Rows.count_tellEnded",
	"Workflow.Rows.defects_awaitChildren",
	"Workflow.Rows.defects_enter",
	"Workflow.Rows.defects_enterReady",
	"Workflow.Rows.defects_holdRetro",
	"Workflow.Rows.defects_holdsStart",
	"Workflow.Rows.defects_mootAgentTask",
	"Workflow.Rows.defects_mootOwed",
	"Workflow.Rows.defects_owe",
	"Workflow.Rows.defects_oweTask",
	"Workflow.Rows.defects_takeMerge",
	"Workflow.Rows.defects_waitAgent",
	"Workflow.Rows.enter_starts",
	"Workflow.Rows.holdsStart_starts",
	"Workflow.Rows.moot_not_defect",
	"Workflow.Rows.moot_not_start",
	"Workflow.Rows.starts_awaitChildren",
	"Workflow.Rows.starts_awaitChildren_ge",
	"Workflow.Rows.starts_enterReady",
	"Workflow.Rows.starts_enterReady_ge",
	"Workflow.Rows.starts_enter_ge",
	"Workflow.Rows.starts_holdRetro_ge",
	"Workflow.Rows.starts_holdsStart_ge",
	"Workflow.Rows.starts_mootAgentTask",
	"Workflow.Rows.starts_mootOwed",
	"Workflow.Rows.starts_owe",
	"Workflow.Rows.starts_takeMerge_ge",
	"Workflow.Rows.starts_waitAgent",
	"Workflow.Rows.starts_waitAgent_eq",
	"Workflow.Rows.starts_waitAgent_ge")

func TestLean_Rows_Effects_Rows_capAgents_congr(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.capAgents_congr")
}

func TestLean_Rows_Effects_Rows_count_emit(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.count_emit")
}

func TestLean_Rows_Effects_Rows_count_forget(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.count_forget")
}

func TestLean_Rows_Effects_Rows_count_ite(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.count_ite")
}

func TestLean_Rows_Effects_Rows_count_ite_prime(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.count_ite'")
}

func TestLean_Rows_Effects_Rows_count_mk(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.count_mk")
}

func TestLean_Rows_Effects_Rows_count_mootAgentTask(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.count_mootAgentTask")
}

func TestLean_Rows_Effects_Rows_count_mootOwed(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.count_mootOwed")
}

func TestLean_Rows_Effects_Rows_count_remember(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.count_remember")
}

func TestLean_Rows_Effects_Rows_count_rememberHeld(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.count_rememberHeld")
}

func TestLean_Rows_Effects_Rows_count_tellEnded(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.count_tellEnded")
}

func TestLean_Rows_Effects_Rows_defects_awaitChildren(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.defects_awaitChildren")
}

func TestLean_Rows_Effects_Rows_defects_enter(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.defects_enter")
}

func TestLean_Rows_Effects_Rows_defects_enterReady(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.defects_enterReady")
}

func TestLean_Rows_Effects_Rows_defects_holdRetro(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.defects_holdRetro")
}

func TestLean_Rows_Effects_Rows_defects_holdsStart(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.defects_holdsStart")
}

func TestLean_Rows_Effects_Rows_defects_mootAgentTask(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.defects_mootAgentTask")
}

func TestLean_Rows_Effects_Rows_defects_mootOwed(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.defects_mootOwed")
}

func TestLean_Rows_Effects_Rows_defects_owe(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.defects_owe")
}

func TestLean_Rows_Effects_Rows_defects_oweTask(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.defects_oweTask")
}

func TestLean_Rows_Effects_Rows_defects_takeMerge(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.defects_takeMerge")
}

func TestLean_Rows_Effects_Rows_defects_waitAgent(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.defects_waitAgent")
}

func TestLean_Rows_Effects_Rows_enter_starts(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.enter_starts")
}

func TestLean_Rows_Effects_Rows_holdsStart_starts(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.holdsStart_starts")
}

func TestLean_Rows_Effects_Rows_moot_not_defect(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.moot_not_defect")
}

func TestLean_Rows_Effects_Rows_moot_not_start(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.moot_not_start")
}

func TestLean_Rows_Effects_Rows_starts_awaitChildren(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_awaitChildren")
}

func TestLean_Rows_Effects_Rows_starts_awaitChildren_ge(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_awaitChildren_ge")
}

func TestLean_Rows_Effects_Rows_starts_enterReady(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_enterReady")
}

func TestLean_Rows_Effects_Rows_starts_enterReady_ge(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_enterReady_ge")
}

func TestLean_Rows_Effects_Rows_starts_enter_ge(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_enter_ge")
}

func TestLean_Rows_Effects_Rows_starts_holdRetro_ge(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_holdRetro_ge")
}

func TestLean_Rows_Effects_Rows_starts_holdsStart_ge(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_holdsStart_ge")
}

func TestLean_Rows_Effects_Rows_starts_mootAgentTask(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_mootAgentTask")
}

func TestLean_Rows_Effects_Rows_starts_mootOwed(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_mootOwed")
}

func TestLean_Rows_Effects_Rows_starts_owe(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_owe")
}

func TestLean_Rows_Effects_Rows_starts_takeMerge_ge(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_takeMerge_ge")
}

func TestLean_Rows_Effects_Rows_starts_waitAgent(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_waitAgent")
}

func TestLean_Rows_Effects_Rows_starts_waitAgent_eq(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_waitAgent_eq")
}

func TestLean_Rows_Effects_Rows_starts_waitAgent_ge(t *testing.T) {
	mrRowsEffects.Check(t, "Workflow.Rows.starts_waitAgent_ge")
}

var mrRowsEnterExact = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.EnterExact",
	"Workflow.Rows.EnterExact.agentOn_eq",
	"Workflow.Rows.EnterExact.awaitChildren_shape",
	"Workflow.Rows.EnterExact.busyBlock_counts",
	"Workflow.Rows.EnterExact.busyBlock_id",
	"Workflow.Rows.EnterExact.busyBlock_shape",
	"Workflow.Rows.EnterExact.busy_forget",
	"Workflow.Rows.EnterExact.busy_iff",
	"Workflow.Rows.EnterExact.busy_put",
	"Workflow.Rows.EnterExact.capAgents_length",
	"Workflow.Rows.EnterExact.childrenHold_forget",
	"Workflow.Rows.EnterExact.childrenHold_iff",
	"Workflow.Rows.EnterExact.childrenReason_eq",
	"Workflow.Rows.EnterExact.countP_filter_ne",
	"Workflow.Rows.EnterExact.countP_filter_self",
	"Workflow.Rows.EnterExact.countP_mark",
	"Workflow.Rows.EnterExact.countP_put",
	"Workflow.Rows.EnterExact.countRound_frame",
	"Workflow.Rows.EnterExact.countRound_tells_length",
	"Workflow.Rows.EnterExact.emitTells_counts",
	"Workflow.Rows.EnterExact.emitTells_shape",
	"Workflow.Rows.EnterExact.emit_count",
	"Workflow.Rows.EnterExact.emit_moot",
	"Workflow.Rows.EnterExact.endedTail_default",
	"Workflow.Rows.EnterExact.endedTail_length",
	"Workflow.Rows.EnterExact.enterReady_counts",
	"Workflow.Rows.EnterExact.enterReady_eq",
	"Workflow.Rows.EnterExact.enterReady_shape",
	"Workflow.Rows.EnterExact.enter_busy_await_id",
	"Workflow.Rows.EnterExact.enter_busy_counts",
	"Workflow.Rows.EnterExact.enter_cases",
	"Workflow.Rows.EnterExact.enter_counts",
	"Workflow.Rows.EnterExact.eq_of_countP_one",
	"Workflow.Rows.EnterExact.failure_loop",
	"Workflow.Rows.EnterExact.find?_findIdx?",
	"Workflow.Rows.EnterExact.find?_set_ne",
	"Workflow.Rows.EnterExact.findIdx_loop",
	"Workflow.Rows.EnterExact.firstWithId_eq",
	"Workflow.Rows.EnterExact.forIn_any",
	"Workflow.Rows.EnterExact.forIn_congr",
	"Workflow.Rows.EnterExact.forIn_snoc_length",
	"Workflow.Rows.EnterExact.forIn_yield_foldl",
	"Workflow.Rows.EnterExact.forget_eq",
	"Workflow.Rows.EnterExact.fresh_after",
	"Workflow.Rows.EnterExact.grows_app",
	"Workflow.Rows.EnterExact.grows_busyBlock",
	"Workflow.Rows.EnterExact.grows_emit",
	"Workflow.Rows.EnterExact.grows_enterReady",
	"Workflow.Rows.EnterExact.grows_mootAgentTask",
	"Workflow.Rows.EnterExact.grows_mootOwed",
	"Workflow.Rows.EnterExact.grows_owe",
	"Workflow.Rows.EnterExact.grows_oweTail",
	"Workflow.Rows.EnterExact.grows_readyTail",
	"Workflow.Rows.EnterExact.grows_remember",
	"Workflow.Rows.EnterExact.grows_rowsIf",
	"Workflow.Rows.EnterExact.grows_same",
	"Workflow.Rows.EnterExact.grows_tellEnded",
	"Workflow.Rows.EnterExact.grows_trans",
	"Workflow.Rows.EnterExact.grows_waitAgent",
	"Workflow.Rows.EnterExact.holdingPhase_iff",
	"Workflow.Rows.EnterExact.holdsStart_working",
	"Workflow.Rows.EnterExact.idsCtl_breaks",
	"Workflow.Rows.EnterExact.idsCtl_busy",
	"Workflow.Rows.EnterExact.inputTail_counts",
	"Workflow.Rows.EnterExact.inputTail_exact",
	"Workflow.Rows.EnterExact.keys_loop",
	"Workflow.Rows.EnterExact.le_sum_map",
	"Workflow.Rows.EnterExact.length_put",
	"Workflow.Rows.EnterExact.liftTask_id",
	"Workflow.Rows.EnterExact.liftedWait_keep",
	"Workflow.Rows.EnterExact.map_beforeWait",
	"Workflow.Rows.EnterExact.mem_put",
	"Workflow.Rows.EnterExact.mem_put_of_ne",
	"Workflow.Rows.EnterExact.mem_set_cases",
	"Workflow.Rows.EnterExact.mem_set_or",
	"Workflow.Rows.EnterExact.mootAgentTask_loop",
	"Workflow.Rows.EnterExact.mootAgentTask_spec",
	"Workflow.Rows.EnterExact.mootOf_owed",
	"Workflow.Rows.EnterExact.mootOf_wait",
	"Workflow.Rows.EnterExact.mootOwed_eq",
	"Workflow.Rows.EnterExact.mootOwed_ids",
	"Workflow.Rows.EnterExact.not_childrenHold_default",
	"Workflow.Rows.EnterExact.oneAgent_iff",
	"Workflow.Rows.EnterExact.oweFailedFrom_last",
	"Workflow.Rows.EnterExact.oweFailedFrom_length",
	"Workflow.Rows.EnterExact.oweTail_owed",
	"Workflow.Rows.EnterExact.oweTail_shape",
	"Workflow.Rows.EnterExact.owe_owed",
	"Workflow.Rows.EnterExact.readyTail_owed",
	"Workflow.Rows.EnterExact.readyTail_shape",
	"Workflow.Rows.EnterExact.rememberHeld_eq",
	"Workflow.Rows.EnterExact.remember_eq",
	"Workflow.Rows.EnterExact.returnInput_counts",
	"Workflow.Rows.EnterExact.returnInputs_foldl",
	"Workflow.Rows.EnterExact.returnInputs_lifted",
	"Workflow.Rows.EnterExact.rowsIf_eq",
	"Workflow.Rows.EnterExact.runsAs_iff",
	"Workflow.Rows.EnterExact.setAgentWaitFailure_cases",
	"Workflow.Rows.EnterExact.set_exists_iff",
	"Workflow.Rows.EnterExact.skip_or_done",
	"Workflow.Rows.EnterExact.startWithdrawals_length",
	"Workflow.Rows.EnterExact.startWithdrawals_spec",
	"Workflow.Rows.EnterExact.takeWhile_all",
	"Workflow.Rows.EnterExact.takeWhile_stop",
	"Workflow.Rows.EnterExact.tellEnded_shape",
	"Workflow.Rows.EnterExact.toInt_add_ofNat",
	"Workflow.Rows.EnterExact.toInt_after",
	"Workflow.Rows.EnterExact.toInt_next",
	"Workflow.Rows.EnterExact.waitAgent_id",
	"Workflow.Rows.EnterExact.waitAgent_shape",
	"Workflow.Rows.EnterExact.waitStale_eq",
	"Workflow.Rows.EnterExact.waitValid_stale",
	"Workflow.Rows.enter_exact",
	"Workflow.Rows.mootCtl_kind",
	"Workflow.Rows.mootCtl_own",
	"Workflow.Rows.mootCtl_refused",
	"Workflow.Rows.returnInput_exact",
	"Workflow.Rows.returnInputs_exact")

func TestLean_Rows_EnterExact_Rows_enter_exact(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.enter_exact")
}

func TestLean_Rows_EnterExact_Rows_mootCtl_kind(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.mootCtl_kind")
}

func TestLean_Rows_EnterExact_Rows_mootCtl_own(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.mootCtl_own")
}

func TestLean_Rows_EnterExact_Rows_mootCtl_refused(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.mootCtl_refused")
}

func TestLean_Rows_EnterExact_Rows_returnInput_exact(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.returnInput_exact")
}

func TestLean_Rows_EnterExact_Rows_returnInputs_exact(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.returnInputs_exact")
}

func TestLean_Rows_EnterExact_agentOn_eq(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.agentOn_eq")
}

func TestLean_Rows_EnterExact_awaitChildren_shape(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.awaitChildren_shape")
}

func TestLean_Rows_EnterExact_busyBlock_counts(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.busyBlock_counts")
}

func TestLean_Rows_EnterExact_busyBlock_id(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.busyBlock_id")
}

func TestLean_Rows_EnterExact_busyBlock_shape(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.busyBlock_shape")
}

func TestLean_Rows_EnterExact_busy_forget(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.busy_forget")
}

func TestLean_Rows_EnterExact_busy_iff(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.busy_iff")
}

func TestLean_Rows_EnterExact_busy_put(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.busy_put")
}

func TestLean_Rows_EnterExact_capAgents_length(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.capAgents_length")
}

func TestLean_Rows_EnterExact_childrenHold_forget(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.childrenHold_forget")
}

func TestLean_Rows_EnterExact_childrenHold_iff(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.childrenHold_iff")
}

func TestLean_Rows_EnterExact_childrenReason_eq(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.childrenReason_eq")
}

func TestLean_Rows_EnterExact_countP_filter_ne(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.countP_filter_ne")
}

func TestLean_Rows_EnterExact_countP_filter_self(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.countP_filter_self")
}

func TestLean_Rows_EnterExact_countP_mark(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.countP_mark")
}

func TestLean_Rows_EnterExact_countP_put(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.countP_put")
}

func TestLean_Rows_EnterExact_countRound_frame(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.countRound_frame")
}

func TestLean_Rows_EnterExact_countRound_tells_length(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.countRound_tells_length")
}

func TestLean_Rows_EnterExact_emitTells_counts(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.emitTells_counts")
}

func TestLean_Rows_EnterExact_emitTells_shape(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.emitTells_shape")
}

func TestLean_Rows_EnterExact_emit_count(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.emit_count")
}

func TestLean_Rows_EnterExact_emit_moot(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.emit_moot")
}

func TestLean_Rows_EnterExact_endedTail_default(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.endedTail_default")
}

func TestLean_Rows_EnterExact_endedTail_length(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.endedTail_length")
}

func TestLean_Rows_EnterExact_enterReady_counts(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.enterReady_counts")
}

func TestLean_Rows_EnterExact_enterReady_eq(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.enterReady_eq")
}

func TestLean_Rows_EnterExact_enterReady_shape(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.enterReady_shape")
}

func TestLean_Rows_EnterExact_enter_busy_await_id(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.enter_busy_await_id")
}

func TestLean_Rows_EnterExact_enter_busy_counts(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.enter_busy_counts")
}

func TestLean_Rows_EnterExact_enter_cases(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.enter_cases")
}

func TestLean_Rows_EnterExact_enter_counts(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.enter_counts")
}

func TestLean_Rows_EnterExact_eq_of_countP_one(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.eq_of_countP_one")
}

func TestLean_Rows_EnterExact_failure_loop(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.failure_loop")
}

func TestLean_Rows_EnterExact_findIdx_loop(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.findIdx_loop")
}

func TestLean_Rows_EnterExact_find_q_findIdx_q(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.find?_findIdx?")
}

func TestLean_Rows_EnterExact_find_q_set_ne(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.find?_set_ne")
}

func TestLean_Rows_EnterExact_firstWithId_eq(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.firstWithId_eq")
}

func TestLean_Rows_EnterExact_forIn_any(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.forIn_any")
}

func TestLean_Rows_EnterExact_forIn_congr(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.forIn_congr")
}

func TestLean_Rows_EnterExact_forIn_snoc_length(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.forIn_snoc_length")
}

func TestLean_Rows_EnterExact_forIn_yield_foldl(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.forIn_yield_foldl")
}

func TestLean_Rows_EnterExact_forget_eq(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.forget_eq")
}

func TestLean_Rows_EnterExact_fresh_after(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.fresh_after")
}

func TestLean_Rows_EnterExact_grows_app(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_app")
}

func TestLean_Rows_EnterExact_grows_busyBlock(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_busyBlock")
}

func TestLean_Rows_EnterExact_grows_emit(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_emit")
}

func TestLean_Rows_EnterExact_grows_enterReady(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_enterReady")
}

func TestLean_Rows_EnterExact_grows_mootAgentTask(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_mootAgentTask")
}

func TestLean_Rows_EnterExact_grows_mootOwed(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_mootOwed")
}

func TestLean_Rows_EnterExact_grows_owe(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_owe")
}

func TestLean_Rows_EnterExact_grows_oweTail(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_oweTail")
}

func TestLean_Rows_EnterExact_grows_readyTail(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_readyTail")
}

func TestLean_Rows_EnterExact_grows_remember(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_remember")
}

func TestLean_Rows_EnterExact_grows_rowsIf(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_rowsIf")
}

func TestLean_Rows_EnterExact_grows_same(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_same")
}

func TestLean_Rows_EnterExact_grows_tellEnded(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_tellEnded")
}

func TestLean_Rows_EnterExact_grows_trans(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_trans")
}

func TestLean_Rows_EnterExact_grows_waitAgent(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.grows_waitAgent")
}

func TestLean_Rows_EnterExact_holdingPhase_iff(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.holdingPhase_iff")
}

func TestLean_Rows_EnterExact_holdsStart_working(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.holdsStart_working")
}

func TestLean_Rows_EnterExact_idsCtl_breaks(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.idsCtl_breaks")
}

func TestLean_Rows_EnterExact_idsCtl_busy(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.idsCtl_busy")
}

func TestLean_Rows_EnterExact_inputTail_counts(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.inputTail_counts")
}

func TestLean_Rows_EnterExact_inputTail_exact(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.inputTail_exact")
}

func TestLean_Rows_EnterExact_keys_loop(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.keys_loop")
}

func TestLean_Rows_EnterExact_le_sum_map(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.le_sum_map")
}

func TestLean_Rows_EnterExact_length_put(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.length_put")
}

func TestLean_Rows_EnterExact_liftTask_id(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.liftTask_id")
}

func TestLean_Rows_EnterExact_liftedWait_keep(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.liftedWait_keep")
}

func TestLean_Rows_EnterExact_map_beforeWait(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.map_beforeWait")
}

func TestLean_Rows_EnterExact_mem_put(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.mem_put")
}

func TestLean_Rows_EnterExact_mem_put_of_ne(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.mem_put_of_ne")
}

func TestLean_Rows_EnterExact_mem_set_cases(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.mem_set_cases")
}

func TestLean_Rows_EnterExact_mem_set_or(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.mem_set_or")
}

func TestLean_Rows_EnterExact_mootAgentTask_loop(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.mootAgentTask_loop")
}

func TestLean_Rows_EnterExact_mootAgentTask_spec(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.mootAgentTask_spec")
}

func TestLean_Rows_EnterExact_mootOf_owed(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.mootOf_owed")
}

func TestLean_Rows_EnterExact_mootOf_wait(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.mootOf_wait")
}

func TestLean_Rows_EnterExact_mootOwed_eq(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.mootOwed_eq")
}

func TestLean_Rows_EnterExact_mootOwed_ids(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.mootOwed_ids")
}

func TestLean_Rows_EnterExact_not_childrenHold_default(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.not_childrenHold_default")
}

func TestLean_Rows_EnterExact_oneAgent_iff(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.oneAgent_iff")
}

func TestLean_Rows_EnterExact_oweFailedFrom_last(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.oweFailedFrom_last")
}

func TestLean_Rows_EnterExact_oweFailedFrom_length(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.oweFailedFrom_length")
}

func TestLean_Rows_EnterExact_oweTail_owed(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.oweTail_owed")
}

func TestLean_Rows_EnterExact_oweTail_shape(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.oweTail_shape")
}

func TestLean_Rows_EnterExact_owe_owed(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.owe_owed")
}

func TestLean_Rows_EnterExact_readyTail_owed(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.readyTail_owed")
}

func TestLean_Rows_EnterExact_readyTail_shape(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.readyTail_shape")
}

func TestLean_Rows_EnterExact_rememberHeld_eq(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.rememberHeld_eq")
}

func TestLean_Rows_EnterExact_remember_eq(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.remember_eq")
}

func TestLean_Rows_EnterExact_returnInput_counts(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.returnInput_counts")
}

func TestLean_Rows_EnterExact_returnInputs_foldl(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.returnInputs_foldl")
}

func TestLean_Rows_EnterExact_returnInputs_lifted(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.returnInputs_lifted")
}

func TestLean_Rows_EnterExact_rowsIf_eq(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.rowsIf_eq")
}

func TestLean_Rows_EnterExact_runsAs_iff(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.runsAs_iff")
}

func TestLean_Rows_EnterExact_setAgentWaitFailure_cases(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.setAgentWaitFailure_cases")
}

func TestLean_Rows_EnterExact_set_exists_iff(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.set_exists_iff")
}

func TestLean_Rows_EnterExact_skip_or_done(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.skip_or_done")
}

func TestLean_Rows_EnterExact_startWithdrawals_length(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.startWithdrawals_length")
}

func TestLean_Rows_EnterExact_startWithdrawals_spec(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.startWithdrawals_spec")
}

func TestLean_Rows_EnterExact_takeWhile_all(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.takeWhile_all")
}

func TestLean_Rows_EnterExact_takeWhile_stop(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.takeWhile_stop")
}

func TestLean_Rows_EnterExact_tellEnded_shape(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.tellEnded_shape")
}

func TestLean_Rows_EnterExact_toInt_add_ofNat(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.toInt_add_ofNat")
}

func TestLean_Rows_EnterExact_toInt_after(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.toInt_after")
}

func TestLean_Rows_EnterExact_toInt_next(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.toInt_next")
}

func TestLean_Rows_EnterExact_waitAgent_id(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.waitAgent_id")
}

func TestLean_Rows_EnterExact_waitAgent_shape(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.waitAgent_shape")
}

func TestLean_Rows_EnterExact_waitStale_eq(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.waitStale_eq")
}

func TestLean_Rows_EnterExact_waitValid_stale(t *testing.T) {
	mrRowsEnterExact.Check(t, "Workflow.Rows.EnterExact.waitValid_stale")
}

var mrRowsEnterFields = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.EnterFields",
	"Workflow.Rows.Entered.refl",
	"Workflow.Rows.enterReady_tasks_eq",
	"Workflow.Rows.enter_fields",
	"Workflow.Rows.putTask_getD_same")

func TestLean_Rows_EnterFields_Rows_Entered_refl(t *testing.T) {
	mrRowsEnterFields.Check(t, "Workflow.Rows.Entered.refl")
}

func TestLean_Rows_EnterFields_Rows_enterReady_tasks_eq(t *testing.T) {
	mrRowsEnterFields.Check(t, "Workflow.Rows.enterReady_tasks_eq")
}

func TestLean_Rows_EnterFields_Rows_enter_fields(t *testing.T) {
	mrRowsEnterFields.Check(t, "Workflow.Rows.enter_fields")
}

func TestLean_Rows_EnterFields_Rows_putTask_getD_same(t *testing.T) {
	mrRowsEnterFields.Check(t, "Workflow.Rows.putTask_getD_same")
}

var mrRowsFailedFix = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.FailedFix",
	"Workflow.Rows.FailedFix.defectOf_implements",
	"Workflow.Rows.FailedFix.failed_fix_returns",
	"Workflow.Rows.FailedFix.first_fix_runs_again",
	"Workflow.Rows.FailedFix.non_fix_uncounted",
	"Workflow.Rows.FailedFix.only_fix_runs_again",
	"Workflow.Rows.FailedFix.refix_capped_tells",
	"Workflow.Rows.FailedFix.refix_returns_counted",
	"Workflow.Rows.FailedFix.returnAttested_implements",
	"Workflow.Rows.FailedFix.returnPlace_spec",
	"Workflow.Rows.FailedFix.returned_task",
	"Workflow.Rows.FailedFix.tester_returns_uncounted")

func TestLean_Rows_FailedFix_defectOf_implements(t *testing.T) {
	mrRowsFailedFix.Check(t, "Workflow.Rows.FailedFix.defectOf_implements")
}

func TestLean_Rows_FailedFix_failed_fix_returns(t *testing.T) {
	mrRowsFailedFix.Check(t, "Workflow.Rows.FailedFix.failed_fix_returns")
}

func TestLean_Rows_FailedFix_first_fix_runs_again(t *testing.T) {
	mrRowsFailedFix.Check(t, "Workflow.Rows.FailedFix.first_fix_runs_again")
}

func TestLean_Rows_FailedFix_non_fix_uncounted(t *testing.T) {
	mrRowsFailedFix.Check(t, "Workflow.Rows.FailedFix.non_fix_uncounted")
}

func TestLean_Rows_FailedFix_only_fix_runs_again(t *testing.T) {
	mrRowsFailedFix.Check(t, "Workflow.Rows.FailedFix.only_fix_runs_again")
}

func TestLean_Rows_FailedFix_refix_capped_tells(t *testing.T) {
	mrRowsFailedFix.Check(t, "Workflow.Rows.FailedFix.refix_capped_tells")
}

func TestLean_Rows_FailedFix_refix_returns_counted(t *testing.T) {
	mrRowsFailedFix.Check(t, "Workflow.Rows.FailedFix.refix_returns_counted")
}

func TestLean_Rows_FailedFix_returnAttested_implements(t *testing.T) {
	mrRowsFailedFix.Check(t, "Workflow.Rows.FailedFix.returnAttested_implements")
}

func TestLean_Rows_FailedFix_returnPlace_spec(t *testing.T) {
	mrRowsFailedFix.Check(t, "Workflow.Rows.FailedFix.returnPlace_spec")
}

func TestLean_Rows_FailedFix_returned_task(t *testing.T) {
	mrRowsFailedFix.Check(t, "Workflow.Rows.FailedFix.returned_task")
}

func TestLean_Rows_FailedFix_tester_returns_uncounted(t *testing.T) {
	mrRowsFailedFix.Check(t, "Workflow.Rows.FailedFix.tester_returns_uncounted")
}

var mrRowsFrame = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.Frame",
	"Workflow.Rows.Frame.ids",
	"Workflow.Rows.Frame.ite",
	"Workflow.Rows.Frame.key_eq",
	"Workflow.Rows.Frame.of_eq",
	"Workflow.Rows.Frame.put",
	"Workflow.Rows.Frame.refl",
	"Workflow.Rows.Frame.taskIndex",
	"Workflow.Rows.Frame.trans",
	"Workflow.Rows.awaitChildren_tasks",
	"Workflow.Rows.closeOwed_tasks",
	"Workflow.Rows.emit_tasks",
	"Workflow.Rows.enterReady_frame",
	"Workflow.Rows.enter_frame",
	"Workflow.Rows.firstIndex_first",
	"Workflow.Rows.firstIndex_none",
	"Workflow.Rows.firstIndex_of_first",
	"Workflow.Rows.firstIndex_some_get",
	"Workflow.Rows.forIn_inv",
	"Workflow.Rows.forIn_inv_mem",
	"Workflow.Rows.forgetRunningAgent_tasks",
	"Workflow.Rows.holdRetro_tasks",
	"Workflow.Rows.holdsStart_frame",
	"Workflow.Rows.id_bind",
	"Workflow.Rows.id_pure",
	"Workflow.Rows.id_run",
	"Workflow.Rows.ite_id_s_tasks",
	"Workflow.Rows.ite_s_tasks",
	"Workflow.Rows.mootAgentTask_tasks",
	"Workflow.Rows.mootOwed_tasks",
	"Workflow.Rows.owe_tasks",
	"Workflow.Rows.rememberHeldRetroAgent_tasks",
	"Workflow.Rows.rememberRunningAgent_tasks",
	"Workflow.Rows.takeMerge_tasks",
	"Workflow.Rows.taskIndex_eq",
	"Workflow.Rows.taskIndex_getD_self",
	"Workflow.Rows.taskIndex_loop",
	"Workflow.Rows.taskIndex_of_ids",
	"Workflow.Rows.tellEnded_tasks",
	"Workflow.Rows.waitAgent_tasks")

func TestLean_Rows_Frame_Rows_awaitChildren_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.awaitChildren_tasks")
}

func TestLean_Rows_Frame_Rows_closeOwed_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.closeOwed_tasks")
}

func TestLean_Rows_Frame_Rows_emit_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.emit_tasks")
}

func TestLean_Rows_Frame_Rows_enterReady_frame(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.enterReady_frame")
}

func TestLean_Rows_Frame_Rows_enter_frame(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.enter_frame")
}

func TestLean_Rows_Frame_Rows_firstIndex_first(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.firstIndex_first")
}

func TestLean_Rows_Frame_Rows_firstIndex_none(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.firstIndex_none")
}

func TestLean_Rows_Frame_Rows_firstIndex_of_first(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.firstIndex_of_first")
}

func TestLean_Rows_Frame_Rows_firstIndex_some_get(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.firstIndex_some_get")
}

func TestLean_Rows_Frame_Rows_forIn_inv(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.forIn_inv")
}

func TestLean_Rows_Frame_Rows_forIn_inv_mem(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.forIn_inv_mem")
}

func TestLean_Rows_Frame_Rows_forgetRunningAgent_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.forgetRunningAgent_tasks")
}

func TestLean_Rows_Frame_Rows_holdRetro_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.holdRetro_tasks")
}

func TestLean_Rows_Frame_Rows_holdsStart_frame(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.holdsStart_frame")
}

func TestLean_Rows_Frame_Rows_id_bind(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.id_bind")
}

func TestLean_Rows_Frame_Rows_id_pure(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.id_pure")
}

func TestLean_Rows_Frame_Rows_id_run(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.id_run")
}

func TestLean_Rows_Frame_Rows_ite_id_s_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.ite_id_s_tasks")
}

func TestLean_Rows_Frame_Rows_ite_s_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.ite_s_tasks")
}

func TestLean_Rows_Frame_Rows_mootAgentTask_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.mootAgentTask_tasks")
}

func TestLean_Rows_Frame_Rows_mootOwed_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.mootOwed_tasks")
}

func TestLean_Rows_Frame_Rows_owe_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.owe_tasks")
}

func TestLean_Rows_Frame_Rows_rememberHeldRetroAgent_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.rememberHeldRetroAgent_tasks")
}

func TestLean_Rows_Frame_Rows_rememberRunningAgent_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.rememberRunningAgent_tasks")
}

func TestLean_Rows_Frame_Rows_takeMerge_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.takeMerge_tasks")
}

func TestLean_Rows_Frame_Rows_taskIndex_eq(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.taskIndex_eq")
}

func TestLean_Rows_Frame_Rows_taskIndex_getD_self(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.taskIndex_getD_self")
}

func TestLean_Rows_Frame_Rows_taskIndex_loop(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.taskIndex_loop")
}

func TestLean_Rows_Frame_Rows_taskIndex_of_ids(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.taskIndex_of_ids")
}

func TestLean_Rows_Frame_Rows_tellEnded_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.tellEnded_tasks")
}

func TestLean_Rows_Frame_Rows_waitAgent_tasks(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.waitAgent_tasks")
}

func TestLean_Rows_Frame_ids(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.Frame.ids")
}

func TestLean_Rows_Frame_ite(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.Frame.ite")
}

func TestLean_Rows_Frame_key_eq(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.Frame.key_eq")
}

func TestLean_Rows_Frame_of_eq(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.Frame.of_eq")
}

func TestLean_Rows_Frame_put(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.Frame.put")
}

func TestLean_Rows_Frame_refl(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.Frame.refl")
}

func TestLean_Rows_Frame_taskIndex(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.Frame.taskIndex")
}

func TestLean_Rows_Frame_trans(t *testing.T) {
	mrRowsFrame.Check(t, "Workflow.Rows.Frame.trans")
}

var mrRowsHeadFailed = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.HeadFailed",
	"Workflow.Rows.HeadFailed.contract_put",
	"Workflow.Rows.HeadFailed.emitTells_eq",
	"Workflow.Rows.HeadFailed.enterTail_spec",
	"Workflow.Rows.HeadFailed.mem_set_cases",
	"Workflow.Rows.HeadFailed.prefixOf_spec",
	"Workflow.Rows.HeadFailed.putTask_getD_ne",
	"Workflow.Rows.HeadFailed.putTask_getD_self",
	"Workflow.Rows.HeadFailed.step_headFailed",
	"Workflow.Rows.HeadFailed.target_phases",
	"Workflow.Rows.HeadFailed.taskIndex_found_iff")

func TestLean_Rows_HeadFailed_contract_put(t *testing.T) {
	mrRowsHeadFailed.Check(t, "Workflow.Rows.HeadFailed.contract_put")
}

func TestLean_Rows_HeadFailed_emitTells_eq(t *testing.T) {
	mrRowsHeadFailed.Check(t, "Workflow.Rows.HeadFailed.emitTells_eq")
}

func TestLean_Rows_HeadFailed_enterTail_spec(t *testing.T) {
	mrRowsHeadFailed.Check(t, "Workflow.Rows.HeadFailed.enterTail_spec")
}

func TestLean_Rows_HeadFailed_mem_set_cases(t *testing.T) {
	mrRowsHeadFailed.Check(t, "Workflow.Rows.HeadFailed.mem_set_cases")
}

func TestLean_Rows_HeadFailed_prefixOf_spec(t *testing.T) {
	mrRowsHeadFailed.Check(t, "Workflow.Rows.HeadFailed.prefixOf_spec")
}

func TestLean_Rows_HeadFailed_putTask_getD_ne(t *testing.T) {
	mrRowsHeadFailed.Check(t, "Workflow.Rows.HeadFailed.putTask_getD_ne")
}

func TestLean_Rows_HeadFailed_putTask_getD_self(t *testing.T) {
	mrRowsHeadFailed.Check(t, "Workflow.Rows.HeadFailed.putTask_getD_self")
}

func TestLean_Rows_HeadFailed_step_headFailed(t *testing.T) {
	mrRowsHeadFailed.Check(t, "Workflow.Rows.HeadFailed.step_headFailed")
}

func TestLean_Rows_HeadFailed_target_phases(t *testing.T) {
	mrRowsHeadFailed.Check(t, "Workflow.Rows.HeadFailed.target_phases")
}

func TestLean_Rows_HeadFailed_taskIndex_found_iff(t *testing.T) {
	mrRowsHeadFailed.Check(t, "Workflow.Rows.HeadFailed.taskIndex_found_iff")
}

var mrRowsHeadFailedArms = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.HeadFailedArms",
	"Workflow.Rows.HeadFailed.branches_opens",
	"Workflow.Rows.HeadFailed.busy_congr",
	"Workflow.Rows.HeadFailed.busy_prefix",
	"Workflow.Rows.HeadFailed.busy_task_congr",
	"Workflow.Rows.HeadFailed.cancel_exact",
	"Workflow.Rows.HeadFailed.claimOf_congr",
	"Workflow.Rows.HeadFailed.endOpenRuns_waiters",
	"Workflow.Rows.HeadFailed.find?_set_ne",
	"Workflow.Rows.HeadFailed.forIn_first",
	"Workflow.Rows.HeadFailed.impl_exact",
	"Workflow.Rows.HeadFailed.impl_start",
	"Workflow.Rows.HeadFailed.markFresh_keeps",
	"Workflow.Rows.HeadFailed.opensPast_append_quiet",
	"Workflow.Rows.HeadFailed.opensSince_endOpenRuns",
	"Workflow.Rows.HeadFailed.opensSince_inputTail",
	"Workflow.Rows.HeadFailed.opensSince_markFresh",
	"Workflow.Rows.HeadFailed.opensSince_recordDefect",
	"Workflow.Rows.HeadFailed.opensSince_rerunTail",
	"Workflow.Rows.HeadFailed.opensSince_returnInputs",
	"Workflow.Rows.HeadFailed.opensSince_upd",
	"Workflow.Rows.HeadFailed.prefix_eq",
	"Workflow.Rows.HeadFailed.prefix_runs",
	"Workflow.Rows.HeadFailed.rerunTail_keeps",
	"Workflow.Rows.HeadFailed.sameStart_refl",
	"Workflow.Rows.HeadFailed.sameWait_refl",
	"Workflow.Rows.HeadFailed.setAgentWaitFresh_cases",
	"Workflow.Rows.HeadFailed.setAgentWaitFresh_find",
	"Workflow.Rows.HeadFailed.set_fresh_from",
	"Workflow.Rows.HeadFailed.set_fresh_keeps",
	"Workflow.Rows.HeadFailed.tellsLoop_waiters")

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_branches_opens(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.branches_opens")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_busy_congr(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.busy_congr")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_busy_prefix(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.busy_prefix")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_busy_task_congr(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.busy_task_congr")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_cancel_exact(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.cancel_exact")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_claimOf_congr(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.claimOf_congr")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_endOpenRuns_waiters(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.endOpenRuns_waiters")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_find_q_set_ne(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.find?_set_ne")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_forIn_first(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.forIn_first")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_impl_exact(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.impl_exact")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_impl_start(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.impl_start")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_markFresh_keeps(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.markFresh_keeps")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_opensPast_append_quiet(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.opensPast_append_quiet")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_opensSince_endOpenRuns(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.opensSince_endOpenRuns")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_opensSince_inputTail(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.opensSince_inputTail")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_opensSince_markFresh(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.opensSince_markFresh")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_opensSince_recordDefect(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.opensSince_recordDefect")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_opensSince_rerunTail(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.opensSince_rerunTail")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_opensSince_returnInputs(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.opensSince_returnInputs")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_opensSince_upd(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.opensSince_upd")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_prefix_eq(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.prefix_eq")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_prefix_runs(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.prefix_runs")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_rerunTail_keeps(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.rerunTail_keeps")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_sameStart_refl(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.sameStart_refl")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_sameWait_refl(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.sameWait_refl")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_setAgentWaitFresh_cases(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.setAgentWaitFresh_cases")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_setAgentWaitFresh_find(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.setAgentWaitFresh_find")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_set_fresh_from(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.set_fresh_from")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_set_fresh_keeps(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.set_fresh_keeps")
}

func TestLean_Rows_HeadFailedArms_Rows_HeadFailed_tellsLoop_waiters(t *testing.T) {
	mrRowsHeadFailedArms.Check(t, "Workflow.Rows.HeadFailed.tellsLoop_waiters")
}

var mrRowsHeadFailedBranches = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.HeadFailedBranches",
	"Workflow.Rows.HeadFailed.branch_cancel",
	"Workflow.Rows.HeadFailed.branch_impl",
	"Workflow.Rows.HeadFailed.branch_wait",
	"Workflow.Rows.HeadFailed.endOpenRuns_count",
	"Workflow.Rows.HeadFailed.endOpenRuns_eq",
	"Workflow.Rows.HeadFailed.endOpenRuns_keeps",
	"Workflow.Rows.HeadFailed.endOpenRuns_spec",
	"Workflow.Rows.HeadFailed.endOpenRuns_tasks",
	"Workflow.Rows.HeadFailed.end_not_defect",
	"Workflow.Rows.HeadFailed.end_not_start",
	"Workflow.Rows.HeadFailed.endsLoop_spec",
	"Workflow.Rows.HeadFailed.forget_openDefects",
	"Workflow.Rows.HeadFailed.headFailed_current",
	"Workflow.Rows.HeadFailed.head_failed_rule",
	"Workflow.Rows.HeadFailed.implCode_eq",
	"Workflow.Rows.HeadFailed.mootOwed_openDefects",
	"Workflow.Rows.HeadFailed.prefix_open",
	"Workflow.Rows.HeadFailed.recordDefect_cases",
	"Workflow.Rows.HeadFailed.recordDefect_count",
	"Workflow.Rows.HeadFailed.recordDefect_openRuns",
	"Workflow.Rows.HeadFailed.recordDefect_outOfWorkflow",
	"Workflow.Rows.HeadFailed.recordDefect_tasks")

func TestLean_Rows_HeadFailedBranches_Rows_HeadFailed_branch_cancel(t *testing.T) {
	mrRowsHeadFailedBranches.Check(t, "Workflow.Rows.HeadFailed.branch_cancel")
}

func TestLean_Rows_HeadFailedBranches_Rows_HeadFailed_branch_impl(t *testing.T) {
	mrRowsHeadFailedBranches.Check(t, "Workflow.Rows.HeadFailed.branch_impl")
}

func TestLean_Rows_HeadFailedBranches_Rows_HeadFailed_branch_wait(t *testing.T) {
	mrRowsHeadFailedBranches.Check(t, "Workflow.Rows.HeadFailed.branch_wait")
}

func TestLean_Rows_HeadFailedBranches_Rows_HeadFailed_endOpenRuns_count(t *testing.T) {
	mrRowsHeadFailedBranches.Check(t, "Workflow.Rows.HeadFailed.endOpenRuns_count")
}

func TestLean_Rows_HeadFailedBranches_Rows_HeadFailed_endOpenRuns_eq(t *testing.T) {
	mrRowsHeadFailedBranches.Check(t, "Workflow.Rows.HeadFailed.endOpenRuns_eq")
}

func TestLean_Rows_HeadFailedBranches_Rows_HeadFailed_endOpenRuns_keeps(t *testing.T) {
	mrRowsHeadFailedBranches.Check(t, "Workflow.Rows.HeadFailed.endOpenRuns_keeps")
}

func TestLean_Rows_HeadFailedBranches_Rows_HeadFailed_endOpenRuns_spec(t *testing.T) {
	mrRowsHeadFailedBranches.Check(t, "Workflow.Rows.HeadFailed.endOpenRuns_spec")
}

func TestLean_Rows_HeadFailedBranches_Rows_HeadFailed_endOpenRuns_tasks(t *testing.T) {
	mrRowsHeadFailedBranches.Check(t, "Workflow.Rows.HeadFailed.endOpenRuns_tasks")
}

func TestLean_Rows_HeadFailedBranches_Rows_HeadFailed_end_not_defect(t *testing.T) {
	mrRowsHeadFailedBranches.Check(t, "Workflow.Rows.HeadFailed.end_not_defect")
}

func TestLean_Rows_HeadFailedBranches_Rows_HeadFailed_end_not_start(t *testing.T) {
	mrRowsHeadFailedBranches.Check(t, "Workflow.Rows.HeadFailed.end_not_start")
}

func TestLean_Rows_HeadFailedBranches_Rows_HeadFailed_endsLoop_spec(t *testing.T) {
	mrRowsHeadFailedBranches.Check(t, "Workflow.Rows.HeadFailed.endsLoop_spec")
}

func TestLean_Rows_HeadFailedBranches_Rows_HeadFailed_forget_openDefects(t *testing.T) {
	mrRowsHeadFailedBranches.Check(t, "Workflow.Rows.HeadFailed.forget_openDefects")
}

func TestLean_Rows_HeadFailedBranches_Rows_HeadFailed_headFailed_current(t *testing.T) {
	mrRowsHeadFailedBranches.Check(t, "Workflow.Rows.HeadFailed.headFailed_current")
}

func TestLean_Rows_HeadFailedBranches_Rows_HeadFailed_head_failed_rule(t *testing.T) {
	mrRowsHeadFailedBranches.Check(t, "Workflow.Rows.HeadFailed.head_failed_rule")
}

func TestLean_Rows_HeadFailedBranches_Rows_HeadFailed_implCode_eq(t *testing.T) {
	mrRowsHeadFailedBranches.Check(t, "Workflow.Rows.HeadFailed.implCode_eq")
}

func TestLean_Rows_HeadFailedBranches_Rows_HeadFailed_mootOwed_openDefects(t *testing.T) {
	mrRowsHeadFailedBranches.Check(t, "Workflow.Rows.HeadFailed.mootOwed_openDefects")
}

func TestLean_Rows_HeadFailedBranches_Rows_HeadFailed_prefix_open(t *testing.T) {
	mrRowsHeadFailedBranches.Check(t, "Workflow.Rows.HeadFailed.prefix_open")
}

func TestLean_Rows_HeadFailedBranches_Rows_HeadFailed_recordDefect_cases(t *testing.T) {
	mrRowsHeadFailedBranches.Check(t, "Workflow.Rows.HeadFailed.recordDefect_cases")
}

func TestLean_Rows_HeadFailedBranches_Rows_HeadFailed_recordDefect_count(t *testing.T) {
	mrRowsHeadFailedBranches.Check(t, "Workflow.Rows.HeadFailed.recordDefect_count")
}

func TestLean_Rows_HeadFailedBranches_Rows_HeadFailed_recordDefect_openRuns(t *testing.T) {
	mrRowsHeadFailedBranches.Check(t, "Workflow.Rows.HeadFailed.recordDefect_openRuns")
}

func TestLean_Rows_HeadFailedBranches_Rows_HeadFailed_recordDefect_outOfWorkflow(t *testing.T) {
	mrRowsHeadFailedBranches.Check(t, "Workflow.Rows.HeadFailed.recordDefect_outOfWorkflow")
}

func TestLean_Rows_HeadFailedBranches_Rows_HeadFailed_recordDefect_tasks(t *testing.T) {
	mrRowsHeadFailedBranches.Check(t, "Workflow.Rows.HeadFailed.recordDefect_tasks")
}

var mrRowsHeadFailedWhole = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.HeadFailedWhole",
	"Workflow.Rows.HeadFailed.forIn_tells",
	"Workflow.Rows.HeadFailed.headFailed_repeat",
	"Workflow.Rows.HeadFailed.head_failed_whole",
	"Workflow.Rows.HeadFailed.mem_put_of_ne",
	"Workflow.Rows.HeadFailed.newly_eq",
	"Workflow.Rows.HeadFailed.repeat_empty",
	"Workflow.Rows.HeadFailed.repeat_told",
	"Workflow.Rows.HeadFailed.repeat_whole",
	"Workflow.Rows.HeadFailed.start_unique'",
	"Workflow.Rows.HeadFailed.undelivered_not",
	"Workflow.Rows.HeadFailed.wait_exact")

func TestLean_Rows_HeadFailedWhole_Rows_HeadFailed_forIn_tells(t *testing.T) {
	mrRowsHeadFailedWhole.Check(t, "Workflow.Rows.HeadFailed.forIn_tells")
}

func TestLean_Rows_HeadFailedWhole_Rows_HeadFailed_headFailed_repeat(t *testing.T) {
	mrRowsHeadFailedWhole.Check(t, "Workflow.Rows.HeadFailed.headFailed_repeat")
}

func TestLean_Rows_HeadFailedWhole_Rows_HeadFailed_head_failed_whole(t *testing.T) {
	mrRowsHeadFailedWhole.Check(t, "Workflow.Rows.HeadFailed.head_failed_whole")
}

func TestLean_Rows_HeadFailedWhole_Rows_HeadFailed_mem_put_of_ne(t *testing.T) {
	mrRowsHeadFailedWhole.Check(t, "Workflow.Rows.HeadFailed.mem_put_of_ne")
}

func TestLean_Rows_HeadFailedWhole_Rows_HeadFailed_newly_eq(t *testing.T) {
	mrRowsHeadFailedWhole.Check(t, "Workflow.Rows.HeadFailed.newly_eq")
}

func TestLean_Rows_HeadFailedWhole_Rows_HeadFailed_repeat_empty(t *testing.T) {
	mrRowsHeadFailedWhole.Check(t, "Workflow.Rows.HeadFailed.repeat_empty")
}

func TestLean_Rows_HeadFailedWhole_Rows_HeadFailed_repeat_told(t *testing.T) {
	mrRowsHeadFailedWhole.Check(t, "Workflow.Rows.HeadFailed.repeat_told")
}

func TestLean_Rows_HeadFailedWhole_Rows_HeadFailed_repeat_whole(t *testing.T) {
	mrRowsHeadFailedWhole.Check(t, "Workflow.Rows.HeadFailed.repeat_whole")
}

func TestLean_Rows_HeadFailedWhole_Rows_HeadFailed_start_unique_prime(t *testing.T) {
	mrRowsHeadFailedWhole.Check(t, "Workflow.Rows.HeadFailed.start_unique'")
}

func TestLean_Rows_HeadFailedWhole_Rows_HeadFailed_undelivered_not(t *testing.T) {
	mrRowsHeadFailedWhole.Check(t, "Workflow.Rows.HeadFailed.undelivered_not")
}

func TestLean_Rows_HeadFailedWhole_Rows_HeadFailed_wait_exact(t *testing.T) {
	mrRowsHeadFailedWhole.Check(t, "Workflow.Rows.HeadFailed.wait_exact")
}

var mrRowsInputs = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.Inputs",
	"Workflow.Rows.countP_oweFailedFrom",
	"Workflow.Rows.countRound_keeps",
	"Workflow.Rows.countRound_tells",
	"Workflow.Rows.count_markFresh",
	"Workflow.Rows.emitTells",
	"Workflow.Rows.forIn_appends",
	"Workflow.Rows.forIn_prefix",
	"Workflow.Rows.getD_mem",
	"Workflow.Rows.ids_of_getD",
	"Workflow.Rows.inputTail_spec",
	"Workflow.Rows.isDefect_failed",
	"Workflow.Rows.isDefect_fresh",
	"Workflow.Rows.isStart_failed",
	"Workflow.Rows.isStart_fresh",
	"Workflow.Rows.mem_of_stepAt",
	"Workflow.Rows.quiet_defect",
	"Workflow.Rows.quiet_start",
	"Workflow.Rows.rerunTail_spec",
	"Workflow.Rows.rerunTells_quiet",
	"Workflow.Rows.returnInput_eq",
	"Workflow.Rows.returnInput_spec",
	"Workflow.Rows.returnInputs_spec",
	"Workflow.Rows.setAgentWaitFailure_tasks",
	"Workflow.Rows.stepAt_congr",
	"Workflow.Rows.taskIndex_mem",
	"Workflow.Rows.taskIndex_nodup")

func TestLean_Rows_Inputs_Rows_countP_oweFailedFrom(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.countP_oweFailedFrom")
}

func TestLean_Rows_Inputs_Rows_countRound_keeps(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.countRound_keeps")
}

func TestLean_Rows_Inputs_Rows_countRound_tells(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.countRound_tells")
}

func TestLean_Rows_Inputs_Rows_count_markFresh(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.count_markFresh")
}

func TestLean_Rows_Inputs_Rows_emitTells(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.emitTells")
}

func TestLean_Rows_Inputs_Rows_forIn_appends(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.forIn_appends")
}

func TestLean_Rows_Inputs_Rows_forIn_prefix(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.forIn_prefix")
}

func TestLean_Rows_Inputs_Rows_getD_mem(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.getD_mem")
}

func TestLean_Rows_Inputs_Rows_ids_of_getD(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.ids_of_getD")
}

func TestLean_Rows_Inputs_Rows_inputTail_spec(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.inputTail_spec")
}

func TestLean_Rows_Inputs_Rows_isDefect_failed(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.isDefect_failed")
}

func TestLean_Rows_Inputs_Rows_isDefect_fresh(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.isDefect_fresh")
}

func TestLean_Rows_Inputs_Rows_isStart_failed(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.isStart_failed")
}

func TestLean_Rows_Inputs_Rows_isStart_fresh(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.isStart_fresh")
}

func TestLean_Rows_Inputs_Rows_mem_of_stepAt(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.mem_of_stepAt")
}

func TestLean_Rows_Inputs_Rows_quiet_defect(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.quiet_defect")
}

func TestLean_Rows_Inputs_Rows_quiet_start(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.quiet_start")
}

func TestLean_Rows_Inputs_Rows_rerunTail_spec(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.rerunTail_spec")
}

func TestLean_Rows_Inputs_Rows_rerunTells_quiet(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.rerunTells_quiet")
}

func TestLean_Rows_Inputs_Rows_returnInput_eq(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.returnInput_eq")
}

func TestLean_Rows_Inputs_Rows_returnInput_spec(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.returnInput_spec")
}

func TestLean_Rows_Inputs_Rows_returnInputs_spec(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.returnInputs_spec")
}

func TestLean_Rows_Inputs_Rows_setAgentWaitFailure_tasks(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.setAgentWaitFailure_tasks")
}

func TestLean_Rows_Inputs_Rows_stepAt_congr(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.stepAt_congr")
}

func TestLean_Rows_Inputs_Rows_taskIndex_mem(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.taskIndex_mem")
}

func TestLean_Rows_Inputs_Rows_taskIndex_nodup(t *testing.T) {
	mrRowsInputs.Check(t, "Workflow.Rows.taskIndex_nodup")
}

var mrRowsInputsOf = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.InputsOf",
	"Workflow.Rows.implementationInputs_spec",
	"Workflow.Rows.taskOf_getD",
	"Workflow.Rows.visitInputs_ok")

func TestLean_Rows_InputsOf_Rows_implementationInputs_spec(t *testing.T) {
	mrRowsInputsOf.Check(t, "Workflow.Rows.implementationInputs_spec")
}

func TestLean_Rows_InputsOf_Rows_taskOf_getD(t *testing.T) {
	mrRowsInputsOf.Check(t, "Workflow.Rows.taskOf_getD")
}

func TestLean_Rows_InputsOf_Rows_visitInputs_ok(t *testing.T) {
	mrRowsInputsOf.Check(t, "Workflow.Rows.visitInputs_ok")
}

var mrRowsLastImpl = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.LastImpl",
	"Workflow.Rows.lastAux_take",
	"Workflow.Rows.lastImplementation_eq",
	"Workflow.Rows.lastImplementation_spec")

func TestLean_Rows_LastImpl_Rows_lastAux_take(t *testing.T) {
	mrRowsLastImpl.Check(t, "Workflow.Rows.lastAux_take")
}

func TestLean_Rows_LastImpl_Rows_lastImplementation_eq(t *testing.T) {
	mrRowsLastImpl.Check(t, "Workflow.Rows.lastImplementation_eq")
}

func TestLean_Rows_LastImpl_Rows_lastImplementation_spec(t *testing.T) {
	mrRowsLastImpl.Check(t, "Workflow.Rows.lastImplementation_spec")
}

var mrRowsOpenSpec = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.OpenSpec",
	"Workflow.Rows.agentWaitSubject_doc",
	"Workflow.Rows.openRight_congr",
	"Workflow.Rows.opensIn_awaitChildren",
	"Workflow.Rows.opensIn_emit",
	"Workflow.Rows.opensIn_enter",
	"Workflow.Rows.opensIn_enterReady",
	"Workflow.Rows.opensIn_forget",
	"Workflow.Rows.opensIn_holdRetro",
	"Workflow.Rows.opensIn_holdsStart",
	"Workflow.Rows.opensIn_ite",
	"Workflow.Rows.opensIn_mootAgentTask",
	"Workflow.Rows.opensIn_mootOwed",
	"Workflow.Rows.opensIn_owe",
	"Workflow.Rows.opensIn_remember",
	"Workflow.Rows.opensIn_rememberHeld",
	"Workflow.Rows.opensIn_takeMerge",
	"Workflow.Rows.opensIn_tellEnded",
	"Workflow.Rows.opensIn_waitAgent",
	"Workflow.Rows.opensRight_append",
	"Workflow.Rows.opensRight_append_open",
	"Workflow.Rows.opensRight_emit",
	"Workflow.Rows.opensRight_enter",
	"Workflow.Rows.opensRight_oweFailedFrom",
	"Workflow.Rows.opensRight_set",
	"Workflow.Rows.subjectOf_doc")

func TestLean_Rows_OpenSpec_Rows_agentWaitSubject_doc(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.agentWaitSubject_doc")
}

func TestLean_Rows_OpenSpec_Rows_openRight_congr(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.openRight_congr")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_awaitChildren(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_awaitChildren")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_emit(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_emit")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_enter(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_enter")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_enterReady(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_enterReady")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_forget(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_forget")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_holdRetro(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_holdRetro")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_holdsStart(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_holdsStart")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_ite(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_ite")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_mootAgentTask(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_mootAgentTask")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_mootOwed(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_mootOwed")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_owe(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_owe")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_remember(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_remember")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_rememberHeld(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_rememberHeld")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_takeMerge(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_takeMerge")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_tellEnded(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_tellEnded")
}

func TestLean_Rows_OpenSpec_Rows_opensIn_waitAgent(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensIn_waitAgent")
}

func TestLean_Rows_OpenSpec_Rows_opensRight_append(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensRight_append")
}

func TestLean_Rows_OpenSpec_Rows_opensRight_append_open(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensRight_append_open")
}

func TestLean_Rows_OpenSpec_Rows_opensRight_emit(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensRight_emit")
}

func TestLean_Rows_OpenSpec_Rows_opensRight_enter(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensRight_enter")
}

func TestLean_Rows_OpenSpec_Rows_opensRight_oweFailedFrom(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensRight_oweFailedFrom")
}

func TestLean_Rows_OpenSpec_Rows_opensRight_set(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.opensRight_set")
}

func TestLean_Rows_OpenSpec_Rows_subjectOf_doc(t *testing.T) {
	mrRowsOpenSpec.Check(t, "Workflow.Rows.subjectOf_doc")
}

var mrRowsPlanContract = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.PlanContract",
	"Workflow.Rows.returnsToStep_of_contract",
	"Workflow.Rows.stepAt_ok_place")

func TestLean_Rows_PlanContract_Rows_returnsToStep_of_contract(t *testing.T) {
	mrRowsPlanContract.Check(t, "Workflow.Rows.returnsToStep_of_contract")
}

func TestLean_Rows_PlanContract_Rows_stepAt_ok_place(t *testing.T) {
	mrRowsPlanContract.Check(t, "Workflow.Rows.stepAt_ok_place")
}

var mrRowsReportPath = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.ReportPath",
	"Workflow.Rows.ReportPath.Adds.emit",
	"Workflow.Rows.ReportPath.Adds.of_eq",
	"Workflow.Rows.ReportPath.Adds.refl",
	"Workflow.Rows.ReportPath.Adds.trans",
	"Workflow.Rows.ReportPath.Clean.holds",
	"Workflow.Rows.ReportPath.Clean.merge",
	"Workflow.Rows.ReportPath.Clean.moot",
	"Workflow.Rows.ReportPath.Clean.notice",
	"Workflow.Rows.ReportPath.Clean.opens",
	"Workflow.Rows.ReportPath.Clean.owes",
	"Workflow.Rows.ReportPath.DoneOrSame.key_eq",
	"Workflow.Rows.ReportPath.DoneOrSame.refl",
	"Workflow.Rows.ReportPath.DoneOrSame.trans",
	"Workflow.Rows.ReportPath.Enters.emit1",
	"Workflow.Rows.ReportPath.Enters.ite",
	"Workflow.Rows.ReportPath.Enters.record",
	"Workflow.Rows.ReportPath.Enters.record_run",
	"Workflow.Rows.ReportPath.Enters.refl",
	"Workflow.Rows.ReportPath.Enters.trans",
	"Workflow.Rows.ReportPath.Gate.emit",
	"Workflow.Rows.ReportPath.Gate.keep",
	"Workflow.Rows.ReportPath.Gate.moves",
	"Workflow.Rows.ReportPath.Gate.refl",
	"Workflow.Rows.ReportPath.Gate.trans",
	"Workflow.Rows.ReportPath.Keeps.emit",
	"Workflow.Rows.ReportPath.Keeps.enters",
	"Workflow.Rows.ReportPath.Keeps.gate",
	"Workflow.Rows.ReportPath.Keeps.moves",
	"Workflow.Rows.ReportPath.Keeps.refl",
	"Workflow.Rows.ReportPath.Keeps.tail",
	"Workflow.Rows.ReportPath.Keeps.trans",
	"Workflow.Rows.ReportPath.Moves.ids",
	"Workflow.Rows.ReportPath.Moves.movesOn",
	"Workflow.Rows.ReportPath.Moves.refl",
	"Workflow.Rows.ReportPath.Moves.trans",
	"Workflow.Rows.ReportPath.MovesOn.emit",
	"Workflow.Rows.ReportPath.MovesOn.trans",
	"Workflow.Rows.ReportPath.OD.emit",
	"Workflow.Rows.ReportPath.OD.ite",
	"Workflow.Rows.ReportPath.OD.refl",
	"Workflow.Rows.ReportPath.OD.trans",
	"Workflow.Rows.ReportPath.OD.upd",
	"Workflow.Rows.ReportPath.Tail.emit",
	"Workflow.Rows.ReportPath.Tail.refl",
	"Workflow.Rows.ReportPath.Tail.trans",
	"Workflow.Rows.ReportPath.askOnce_adds",
	"Workflow.Rows.ReportPath.askOnce_append",
	"Workflow.Rows.ReportPath.askOnce_set",
	"Workflow.Rows.ReportPath.askOnce_tasks",
	"Workflow.Rows.ReportPath.bsearch_found",
	"Workflow.Rows.ReportPath.complete_false",
	"Workflow.Rows.ReportPath.countP_finish",
	"Workflow.Rows.ReportPath.countP_finish_add",
	"Workflow.Rows.ReportPath.count_adds",
	"Workflow.Rows.ReportPath.defectOf_eq",
	"Workflow.Rows.ReportPath.defectOf_notOnMain",
	"Workflow.Rows.ReportPath.defectOf_onMain",
	"Workflow.Rows.ReportPath.defect_frame",
	"Workflow.Rows.ReportPath.defect_gate",
	"Workflow.Rows.ReportPath.defect_moves",
	"Workflow.Rows.ReportPath.defect_open",
	"Workflow.Rows.ReportPath.defect_setup",
	"Workflow.Rows.ReportPath.defect_startOrDefect",
	"Workflow.Rows.ReportPath.doneTasks_eq",
	"Workflow.Rows.ReportPath.end_not_start",
	"Workflow.Rows.ReportPath.end_off",
	"Workflow.Rows.ReportPath.enterReady_enters",
	"Workflow.Rows.ReportPath.enter_enters",
	"Workflow.Rows.ReportPath.enters_owe",
	"Workflow.Rows.ReportPath.evidence_loop",
	"Workflow.Rows.ReportPath.failedInputs_sublist",
	"Workflow.Rows.ReportPath.failedOf_spec",
	"Workflow.Rows.ReportPath.filter_nil",
	"Workflow.Rows.ReportPath.filter_set_same",
	"Workflow.Rows.ReportPath.finishAttested_eq",
	"Workflow.Rows.ReportPath.finishOne_id",
	"Workflow.Rows.ReportPath.finishPass_eq",
	"Workflow.Rows.ReportPath.finishPass_gate",
	"Workflow.Rows.ReportPath.finishRounds_eq",
	"Workflow.Rows.ReportPath.finishRounds_gate",
	"Workflow.Rows.ReportPath.forIn_filter",
	"Workflow.Rows.ReportPath.forIn_first",
	"Workflow.Rows.ReportPath.forIn_pos",
	"Workflow.Rows.ReportPath.foreign_clean",
	"Workflow.Rows.ReportPath.foreign_of_start",
	"Workflow.Rows.ReportPath.foreign_quiet",
	"Workflow.Rows.ReportPath.forget_effects",
	"Workflow.Rows.ReportPath.found_of_onMain",
	"Workflow.Rows.ReportPath.gateRound_adds",
	"Workflow.Rows.ReportPath.gateRounds_adds",
	"Workflow.Rows.ReportPath.gateRounds_ids",
	"Workflow.Rows.ReportPath.gate_writes_reachable",
	"Workflow.Rows.ReportPath.getD_id_of_ids",
	"Workflow.Rows.ReportPath.getD_mid",
	"Workflow.Rows.ReportPath.getD_set_ne",
	"Workflow.Rows.ReportPath.getD_set_self",
	"Workflow.Rows.ReportPath.holdRetro_enters",
	"Workflow.Rows.ReportPath.holdsStart_enters",
	"Workflow.Rows.ReportPath.inputs_case",
	"Workflow.Rows.ReportPath.keeps_forget",
	"Workflow.Rows.ReportPath.keeps_mootAgentTask",
	"Workflow.Rows.ReportPath.keeps_mootOwed",
	"Workflow.Rows.ReportPath.keeps_owe",
	"Workflow.Rows.ReportPath.keeps_remember",
	"Workflow.Rows.ReportPath.keeps_rememberHeld",
	"Workflow.Rows.ReportPath.keeps_tellEnded",
	"Workflow.Rows.ReportPath.map_finish_iff",
	"Workflow.Rows.ReportPath.mergeAttested_gate",
	"Workflow.Rows.ReportPath.mergeAttested_spec",
	"Workflow.Rows.ReportPath.merges_congr",
	"Workflow.Rows.ReportPath.moveOn_movesOn",
	"Workflow.Rows.ReportPath.moveOn_tail",
	"Workflow.Rows.ReportPath.moves_put",
	"Workflow.Rows.ReportPath.namesOther_clean",
	"Workflow.Rows.ReportPath.none_clean",
	"Workflow.Rows.ReportPath.od_askOnce",
	"Workflow.Rows.ReportPath.od_awaitChildren",
	"Workflow.Rows.ReportPath.od_enter",
	"Workflow.Rows.ReportPath.od_enterReady",
	"Workflow.Rows.ReportPath.od_forget",
	"Workflow.Rows.ReportPath.od_gateRounds",
	"Workflow.Rows.ReportPath.od_holdRetro",
	"Workflow.Rows.ReportPath.od_holdsStart",
	"Workflow.Rows.ReportPath.od_mergeAttested",
	"Workflow.Rows.ReportPath.od_mootAgentTask",
	"Workflow.Rows.ReportPath.od_mootOwed",
	"Workflow.Rows.ReportPath.od_moveOn",
	"Workflow.Rows.ReportPath.od_owe",
	"Workflow.Rows.ReportPath.od_passAttested",
	"Workflow.Rows.ReportPath.od_remember",
	"Workflow.Rows.ReportPath.od_rememberHeld",
	"Workflow.Rows.ReportPath.od_takeMerge",
	"Workflow.Rows.ReportPath.od_tellEnded",
	"Workflow.Rows.ReportPath.od_tellOnce",
	"Workflow.Rows.ReportPath.od_waitAgent",
	"Workflow.Rows.ReportPath.od_waitAttestation",
	"Workflow.Rows.ReportPath.owe_effects",
	"Workflow.Rows.ReportPath.passAttested_eq",
	"Workflow.Rows.ReportPath.passAttested_gate",
	"Workflow.Rows.ReportPath.passAttested_moves",
	"Workflow.Rows.ReportPath.passAttested_nogate",
	"Workflow.Rows.ReportPath.passGate_eq",
	"Workflow.Rows.ReportPath.passGate_moves",
	"Workflow.Rows.ReportPath.passRecorded_eq",
	"Workflow.Rows.ReportPath.passRecorded_id",
	"Workflow.Rows.ReportPath.pass_done_step",
	"Workflow.Rows.ReportPath.putRun_filter",
	"Workflow.Rows.ReportPath.putTask_id",
	"Workflow.Rows.ReportPath.queue_eq",
	"Workflow.Rows.ReportPath.queue_keeps",
	"Workflow.Rows.ReportPath.readFor_task",
	"Workflow.Rows.ReportPath.read_named",
	"Workflow.Rows.ReportPath.recordDefect_spec",
	"Workflow.Rows.ReportPath.recordThen_eq",
	"Workflow.Rows.ReportPath.record_defect_counts",
	"Workflow.Rows.ReportPath.record_defect_named",
	"Workflow.Rows.ReportPath.recordedPass_congr",
	"Workflow.Rows.ReportPath.recordedPass_fields",
	"Workflow.Rows.ReportPath.records_mem",
	"Workflow.Rows.ReportPath.records_new",
	"Workflow.Rows.ReportPath.records_open",
	"Workflow.Rows.ReportPath.records_starts",
	"Workflow.Rows.ReportPath.report_path_rule",
	"Workflow.Rows.ReportPath.returnAttested_inputs",
	"Workflow.Rows.ReportPath.returnWork_defect",
	"Workflow.Rows.ReportPath.set_getD_self",
	"Workflow.Rows.ReportPath.set_mid",
	"Workflow.Rows.ReportPath.startOrDefect_quiet",
	"Workflow.Rows.ReportPath.start_keeps",
	"Workflow.Rows.ReportPath.start_startOrDefect",
	"Workflow.Rows.ReportPath.strays_clean",
	"Workflow.Rows.ReportPath.strays_end",
	"Workflow.Rows.ReportPath.strays_of_start",
	"Workflow.Rows.ReportPath.strays_quiet",
	"Workflow.Rows.ReportPath.strict_frame_fails",
	"Workflow.Rows.ReportPath.tail_put",
	"Workflow.Rows.ReportPath.takeMerge_enters",
	"Workflow.Rows.ReportPath.take_getD",
	"Workflow.Rows.ReportPath.tellInputHead_eq",
	"Workflow.Rows.ReportPath.tellInputHead_keeps",
	"Workflow.Rows.ReportPath.tellOnce_adds",
	"Workflow.Rows.ReportPath.tellOnce_agrees",
	"Workflow.Rows.ReportPath.tellOnce_append",
	"Workflow.Rows.ReportPath.tells_loop",
	"Workflow.Rows.ReportPath.two_le",
	"Workflow.Rows.ReportPath.waitAgent_enters",
	"Workflow.Rows.ReportPath.waitAttestation_moves",
	"Workflow.Rows.ReportPath.waitAttestation_spec")

func TestLean_Rows_ReportPath_Adds_emit(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Adds.emit")
}

func TestLean_Rows_ReportPath_Adds_of_eq(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Adds.of_eq")
}

func TestLean_Rows_ReportPath_Adds_refl(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Adds.refl")
}

func TestLean_Rows_ReportPath_Adds_trans(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Adds.trans")
}

func TestLean_Rows_ReportPath_Clean_holds(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Clean.holds")
}

func TestLean_Rows_ReportPath_Clean_merge(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Clean.merge")
}

func TestLean_Rows_ReportPath_Clean_moot(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Clean.moot")
}

func TestLean_Rows_ReportPath_Clean_notice(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Clean.notice")
}

func TestLean_Rows_ReportPath_Clean_opens(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Clean.opens")
}

func TestLean_Rows_ReportPath_Clean_owes(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Clean.owes")
}

func TestLean_Rows_ReportPath_DoneOrSame_key_eq(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.DoneOrSame.key_eq")
}

func TestLean_Rows_ReportPath_DoneOrSame_refl(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.DoneOrSame.refl")
}

func TestLean_Rows_ReportPath_DoneOrSame_trans(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.DoneOrSame.trans")
}

func TestLean_Rows_ReportPath_Enters_emit1(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Enters.emit1")
}

func TestLean_Rows_ReportPath_Enters_ite(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Enters.ite")
}

func TestLean_Rows_ReportPath_Enters_record(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Enters.record")
}

func TestLean_Rows_ReportPath_Enters_record_run(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Enters.record_run")
}

func TestLean_Rows_ReportPath_Enters_refl(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Enters.refl")
}

func TestLean_Rows_ReportPath_Enters_trans(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Enters.trans")
}

func TestLean_Rows_ReportPath_Gate_emit(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Gate.emit")
}

func TestLean_Rows_ReportPath_Gate_keep(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Gate.keep")
}

func TestLean_Rows_ReportPath_Gate_moves(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Gate.moves")
}

func TestLean_Rows_ReportPath_Gate_refl(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Gate.refl")
}

func TestLean_Rows_ReportPath_Gate_trans(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Gate.trans")
}

func TestLean_Rows_ReportPath_Keeps_emit(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Keeps.emit")
}

func TestLean_Rows_ReportPath_Keeps_enters(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Keeps.enters")
}

func TestLean_Rows_ReportPath_Keeps_gate(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Keeps.gate")
}

func TestLean_Rows_ReportPath_Keeps_moves(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Keeps.moves")
}

func TestLean_Rows_ReportPath_Keeps_refl(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Keeps.refl")
}

func TestLean_Rows_ReportPath_Keeps_tail(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Keeps.tail")
}

func TestLean_Rows_ReportPath_Keeps_trans(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Keeps.trans")
}

func TestLean_Rows_ReportPath_MovesOn_emit(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.MovesOn.emit")
}

func TestLean_Rows_ReportPath_MovesOn_trans(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.MovesOn.trans")
}

func TestLean_Rows_ReportPath_Moves_ids(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Moves.ids")
}

func TestLean_Rows_ReportPath_Moves_movesOn(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Moves.movesOn")
}

func TestLean_Rows_ReportPath_Moves_refl(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Moves.refl")
}

func TestLean_Rows_ReportPath_Moves_trans(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Moves.trans")
}

func TestLean_Rows_ReportPath_OD_emit(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.OD.emit")
}

func TestLean_Rows_ReportPath_OD_ite(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.OD.ite")
}

func TestLean_Rows_ReportPath_OD_refl(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.OD.refl")
}

func TestLean_Rows_ReportPath_OD_trans(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.OD.trans")
}

func TestLean_Rows_ReportPath_OD_upd(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.OD.upd")
}

func TestLean_Rows_ReportPath_Tail_emit(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Tail.emit")
}

func TestLean_Rows_ReportPath_Tail_refl(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Tail.refl")
}

func TestLean_Rows_ReportPath_Tail_trans(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.Tail.trans")
}

func TestLean_Rows_ReportPath_askOnce_adds(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.askOnce_adds")
}

func TestLean_Rows_ReportPath_askOnce_append(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.askOnce_append")
}

func TestLean_Rows_ReportPath_askOnce_set(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.askOnce_set")
}

func TestLean_Rows_ReportPath_askOnce_tasks(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.askOnce_tasks")
}

func TestLean_Rows_ReportPath_bsearch_found(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.bsearch_found")
}

func TestLean_Rows_ReportPath_complete_false(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.complete_false")
}

func TestLean_Rows_ReportPath_countP_finish(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.countP_finish")
}

func TestLean_Rows_ReportPath_countP_finish_add(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.countP_finish_add")
}

func TestLean_Rows_ReportPath_count_adds(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.count_adds")
}

func TestLean_Rows_ReportPath_defectOf_eq(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.defectOf_eq")
}

func TestLean_Rows_ReportPath_defectOf_notOnMain(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.defectOf_notOnMain")
}

func TestLean_Rows_ReportPath_defectOf_onMain(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.defectOf_onMain")
}

func TestLean_Rows_ReportPath_defect_frame(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.defect_frame")
}

func TestLean_Rows_ReportPath_defect_gate(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.defect_gate")
}

func TestLean_Rows_ReportPath_defect_moves(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.defect_moves")
}

func TestLean_Rows_ReportPath_defect_open(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.defect_open")
}

func TestLean_Rows_ReportPath_defect_setup(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.defect_setup")
}

func TestLean_Rows_ReportPath_defect_startOrDefect(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.defect_startOrDefect")
}

func TestLean_Rows_ReportPath_doneTasks_eq(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.doneTasks_eq")
}

func TestLean_Rows_ReportPath_end_not_start(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.end_not_start")
}

func TestLean_Rows_ReportPath_end_off(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.end_off")
}

func TestLean_Rows_ReportPath_enterReady_enters(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.enterReady_enters")
}

func TestLean_Rows_ReportPath_enter_enters(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.enter_enters")
}

func TestLean_Rows_ReportPath_enters_owe(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.enters_owe")
}

func TestLean_Rows_ReportPath_evidence_loop(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.evidence_loop")
}

func TestLean_Rows_ReportPath_failedInputs_sublist(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.failedInputs_sublist")
}

func TestLean_Rows_ReportPath_failedOf_spec(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.failedOf_spec")
}

func TestLean_Rows_ReportPath_filter_nil(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.filter_nil")
}

func TestLean_Rows_ReportPath_filter_set_same(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.filter_set_same")
}

func TestLean_Rows_ReportPath_finishAttested_eq(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.finishAttested_eq")
}

func TestLean_Rows_ReportPath_finishOne_id(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.finishOne_id")
}

func TestLean_Rows_ReportPath_finishPass_eq(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.finishPass_eq")
}

func TestLean_Rows_ReportPath_finishPass_gate(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.finishPass_gate")
}

func TestLean_Rows_ReportPath_finishRounds_eq(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.finishRounds_eq")
}

func TestLean_Rows_ReportPath_finishRounds_gate(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.finishRounds_gate")
}

func TestLean_Rows_ReportPath_forIn_filter(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.forIn_filter")
}

func TestLean_Rows_ReportPath_forIn_first(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.forIn_first")
}

func TestLean_Rows_ReportPath_forIn_pos(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.forIn_pos")
}

func TestLean_Rows_ReportPath_foreign_clean(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.foreign_clean")
}

func TestLean_Rows_ReportPath_foreign_of_start(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.foreign_of_start")
}

func TestLean_Rows_ReportPath_foreign_quiet(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.foreign_quiet")
}

func TestLean_Rows_ReportPath_forget_effects(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.forget_effects")
}

func TestLean_Rows_ReportPath_found_of_onMain(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.found_of_onMain")
}

func TestLean_Rows_ReportPath_gateRound_adds(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.gateRound_adds")
}

func TestLean_Rows_ReportPath_gateRounds_adds(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.gateRounds_adds")
}

func TestLean_Rows_ReportPath_gateRounds_ids(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.gateRounds_ids")
}

func TestLean_Rows_ReportPath_gate_writes_reachable(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.gate_writes_reachable")
}

func TestLean_Rows_ReportPath_getD_id_of_ids(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.getD_id_of_ids")
}

func TestLean_Rows_ReportPath_getD_mid(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.getD_mid")
}

func TestLean_Rows_ReportPath_getD_set_ne(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.getD_set_ne")
}

func TestLean_Rows_ReportPath_getD_set_self(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.getD_set_self")
}

func TestLean_Rows_ReportPath_holdRetro_enters(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.holdRetro_enters")
}

func TestLean_Rows_ReportPath_holdsStart_enters(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.holdsStart_enters")
}

func TestLean_Rows_ReportPath_inputs_case(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.inputs_case")
}

func TestLean_Rows_ReportPath_keeps_forget(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.keeps_forget")
}

func TestLean_Rows_ReportPath_keeps_mootAgentTask(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.keeps_mootAgentTask")
}

func TestLean_Rows_ReportPath_keeps_mootOwed(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.keeps_mootOwed")
}

func TestLean_Rows_ReportPath_keeps_owe(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.keeps_owe")
}

func TestLean_Rows_ReportPath_keeps_remember(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.keeps_remember")
}

func TestLean_Rows_ReportPath_keeps_rememberHeld(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.keeps_rememberHeld")
}

func TestLean_Rows_ReportPath_keeps_tellEnded(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.keeps_tellEnded")
}

func TestLean_Rows_ReportPath_map_finish_iff(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.map_finish_iff")
}

func TestLean_Rows_ReportPath_mergeAttested_gate(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.mergeAttested_gate")
}

func TestLean_Rows_ReportPath_mergeAttested_spec(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.mergeAttested_spec")
}

func TestLean_Rows_ReportPath_merges_congr(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.merges_congr")
}

func TestLean_Rows_ReportPath_moveOn_movesOn(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.moveOn_movesOn")
}

func TestLean_Rows_ReportPath_moveOn_tail(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.moveOn_tail")
}

func TestLean_Rows_ReportPath_moves_put(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.moves_put")
}

func TestLean_Rows_ReportPath_namesOther_clean(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.namesOther_clean")
}

func TestLean_Rows_ReportPath_none_clean(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.none_clean")
}

func TestLean_Rows_ReportPath_od_askOnce(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.od_askOnce")
}

func TestLean_Rows_ReportPath_od_awaitChildren(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.od_awaitChildren")
}

func TestLean_Rows_ReportPath_od_enter(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.od_enter")
}

func TestLean_Rows_ReportPath_od_enterReady(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.od_enterReady")
}

func TestLean_Rows_ReportPath_od_forget(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.od_forget")
}

func TestLean_Rows_ReportPath_od_gateRounds(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.od_gateRounds")
}

func TestLean_Rows_ReportPath_od_holdRetro(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.od_holdRetro")
}

func TestLean_Rows_ReportPath_od_holdsStart(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.od_holdsStart")
}

func TestLean_Rows_ReportPath_od_mergeAttested(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.od_mergeAttested")
}

func TestLean_Rows_ReportPath_od_mootAgentTask(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.od_mootAgentTask")
}

func TestLean_Rows_ReportPath_od_mootOwed(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.od_mootOwed")
}

func TestLean_Rows_ReportPath_od_moveOn(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.od_moveOn")
}

func TestLean_Rows_ReportPath_od_owe(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.od_owe")
}

func TestLean_Rows_ReportPath_od_passAttested(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.od_passAttested")
}

func TestLean_Rows_ReportPath_od_remember(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.od_remember")
}

func TestLean_Rows_ReportPath_od_rememberHeld(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.od_rememberHeld")
}

func TestLean_Rows_ReportPath_od_takeMerge(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.od_takeMerge")
}

func TestLean_Rows_ReportPath_od_tellEnded(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.od_tellEnded")
}

func TestLean_Rows_ReportPath_od_tellOnce(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.od_tellOnce")
}

func TestLean_Rows_ReportPath_od_waitAgent(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.od_waitAgent")
}

func TestLean_Rows_ReportPath_od_waitAttestation(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.od_waitAttestation")
}

func TestLean_Rows_ReportPath_owe_effects(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.owe_effects")
}

func TestLean_Rows_ReportPath_passAttested_eq(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.passAttested_eq")
}

func TestLean_Rows_ReportPath_passAttested_gate(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.passAttested_gate")
}

func TestLean_Rows_ReportPath_passAttested_moves(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.passAttested_moves")
}

func TestLean_Rows_ReportPath_passAttested_nogate(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.passAttested_nogate")
}

func TestLean_Rows_ReportPath_passGate_eq(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.passGate_eq")
}

func TestLean_Rows_ReportPath_passGate_moves(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.passGate_moves")
}

func TestLean_Rows_ReportPath_passRecorded_eq(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.passRecorded_eq")
}

func TestLean_Rows_ReportPath_passRecorded_id(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.passRecorded_id")
}

func TestLean_Rows_ReportPath_pass_done_step(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.pass_done_step")
}

func TestLean_Rows_ReportPath_putRun_filter(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.putRun_filter")
}

func TestLean_Rows_ReportPath_putTask_id(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.putTask_id")
}

func TestLean_Rows_ReportPath_queue_eq(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.queue_eq")
}

func TestLean_Rows_ReportPath_queue_keeps(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.queue_keeps")
}

func TestLean_Rows_ReportPath_readFor_task(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.readFor_task")
}

func TestLean_Rows_ReportPath_read_named(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.read_named")
}

func TestLean_Rows_ReportPath_recordDefect_spec(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.recordDefect_spec")
}

func TestLean_Rows_ReportPath_recordThen_eq(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.recordThen_eq")
}

func TestLean_Rows_ReportPath_record_defect_counts(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.record_defect_counts")
}

func TestLean_Rows_ReportPath_record_defect_named(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.record_defect_named")
}

func TestLean_Rows_ReportPath_recordedPass_congr(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.recordedPass_congr")
}

func TestLean_Rows_ReportPath_recordedPass_fields(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.recordedPass_fields")
}

func TestLean_Rows_ReportPath_records_mem(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.records_mem")
}

func TestLean_Rows_ReportPath_records_new(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.records_new")
}

func TestLean_Rows_ReportPath_records_open(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.records_open")
}

func TestLean_Rows_ReportPath_records_starts(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.records_starts")
}

func TestLean_Rows_ReportPath_report_path_rule(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.report_path_rule")
}

func TestLean_Rows_ReportPath_returnAttested_inputs(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.returnAttested_inputs")
}

func TestLean_Rows_ReportPath_returnWork_defect(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.returnWork_defect")
}

func TestLean_Rows_ReportPath_set_getD_self(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.set_getD_self")
}

func TestLean_Rows_ReportPath_set_mid(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.set_mid")
}

func TestLean_Rows_ReportPath_startOrDefect_quiet(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.startOrDefect_quiet")
}

func TestLean_Rows_ReportPath_start_keeps(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.start_keeps")
}

func TestLean_Rows_ReportPath_start_startOrDefect(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.start_startOrDefect")
}

func TestLean_Rows_ReportPath_strays_clean(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.strays_clean")
}

func TestLean_Rows_ReportPath_strays_end(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.strays_end")
}

func TestLean_Rows_ReportPath_strays_of_start(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.strays_of_start")
}

func TestLean_Rows_ReportPath_strays_quiet(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.strays_quiet")
}

func TestLean_Rows_ReportPath_strict_frame_fails(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.strict_frame_fails")
}

func TestLean_Rows_ReportPath_tail_put(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.tail_put")
}

func TestLean_Rows_ReportPath_takeMerge_enters(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.takeMerge_enters")
}

func TestLean_Rows_ReportPath_take_getD(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.take_getD")
}

func TestLean_Rows_ReportPath_tellInputHead_eq(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.tellInputHead_eq")
}

func TestLean_Rows_ReportPath_tellInputHead_keeps(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.tellInputHead_keeps")
}

func TestLean_Rows_ReportPath_tellOnce_adds(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.tellOnce_adds")
}

func TestLean_Rows_ReportPath_tellOnce_agrees(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.tellOnce_agrees")
}

func TestLean_Rows_ReportPath_tellOnce_append(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.tellOnce_append")
}

func TestLean_Rows_ReportPath_tells_loop(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.tells_loop")
}

func TestLean_Rows_ReportPath_two_le(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.two_le")
}

func TestLean_Rows_ReportPath_waitAgent_enters(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.waitAgent_enters")
}

func TestLean_Rows_ReportPath_waitAttestation_moves(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.waitAttestation_moves")
}

func TestLean_Rows_ReportPath_waitAttestation_spec(t *testing.T) {
	mrRowsReportPath.Check(t, "Workflow.Rows.ReportPath.waitAttestation_spec")
}

var mrRowsRerun = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.Rerun",
	"Workflow.Rows.Rerun.EnterOut.keep",
	"Workflow.Rows.Rerun.EnterOut.of_grows",
	"Workflow.Rows.Rerun.EnterOut.rememberHeld",
	"Workflow.Rows.Rerun.EnterOut.tellEnded",
	"Workflow.Rows.Rerun.FreshInv.moot",
	"Workflow.Rows.Rerun.Grows.emit",
	"Workflow.Rows.Rerun.Grows.enterReady",
	"Workflow.Rows.Rerun.Grows.forget",
	"Workflow.Rows.Rerun.Grows.holdRetro",
	"Workflow.Rows.Rerun.Grows.ite",
	"Workflow.Rows.Rerun.Grows.mk",
	"Workflow.Rows.Rerun.Grows.mootAgentTask",
	"Workflow.Rows.Rerun.Grows.mootOwed",
	"Workflow.Rows.Rerun.Grows.out",
	"Workflow.Rows.Rerun.Grows.owe",
	"Workflow.Rows.Rerun.Grows.refl",
	"Workflow.Rows.Rerun.Grows.remember",
	"Workflow.Rows.Rerun.Grows.rememberHeld",
	"Workflow.Rows.Rerun.Grows.same",
	"Workflow.Rows.Rerun.Grows.takeMerge",
	"Workflow.Rows.Rerun.Grows.tellEnded",
	"Workflow.Rows.Rerun.Grows.trans",
	"Workflow.Rows.Rerun.agentAvailable_keeps_fresh",
	"Workflow.Rows.Rerun.attestedInputs_none",
	"Workflow.Rows.Rerun.awaitChildren_out",
	"Workflow.Rows.Rerun.busyBlock_await_new",
	"Workflow.Rows.Rerun.cap_not_rerun",
	"Workflow.Rows.Rerun.clash_marks_other",
	"Workflow.Rows.Rerun.controller_at_twice",
	"Workflow.Rows.Rerun.countP_put",
	"Workflow.Rows.Rerun.countP_set_add",
	"Workflow.Rows.Rerun.countP_split",
	"Workflow.Rows.Rerun.countRound_isCap",
	"Workflow.Rows.Rerun.countRound_reruns",
	"Workflow.Rows.Rerun.cw_frame",
	"Workflow.Rows.Rerun.defect_none",
	"Workflow.Rows.Rerun.defect_starts_nothing",
	"Workflow.Rows.Rerun.emit_issue",
	"Workflow.Rows.Rerun.endedTail_length",
	"Workflow.Rows.Rerun.enterReady_issue",
	"Workflow.Rows.Rerun.enterReady_reruns",
	"Workflow.Rows.Rerun.enter_frames",
	"Workflow.Rows.Rerun.enter_issue",
	"Workflow.Rows.Rerun.enter_not_rerun",
	"Workflow.Rows.Rerun.enter_out",
	"Workflow.Rows.Rerun.enter_reruns",
	"Workflow.Rows.Rerun.forIn_first",
	"Workflow.Rows.Rerun.forIn_last",
	"Workflow.Rows.Rerun.forgetRunningAgent_issue",
	"Workflow.Rows.Rerun.fresh_at_limit",
	"Workflow.Rows.Rerun.fresh_through_wait",
	"Workflow.Rows.Rerun.holdsStart_issue",
	"Workflow.Rows.Rerun.holdsStart_out",
	"Workflow.Rows.Rerun.holdsStart_reruns",
	"Workflow.Rows.Rerun.holdsStart_waiters",
	"Workflow.Rows.Rerun.id_above",
	"Workflow.Rows.Rerun.implements_nothing",
	"Workflow.Rows.Rerun.inputTail_reruns",
	"Workflow.Rows.Rerun.ite_id_s_issue",
	"Workflow.Rows.Rerun.ite_iff",
	"Workflow.Rows.Rerun.ite_s_issue",
	"Workflow.Rows.Rerun.kind_of_start",
	"Workflow.Rows.Rerun.lastFrom_low",
	"Workflow.Rows.Rerun.lastFrom_none",
	"Workflow.Rows.Rerun.lastFrom_one",
	"Workflow.Rows.Rerun.last_of_loop",
	"Workflow.Rows.Rerun.mark_owes",
	"Workflow.Rows.Rerun.mem_put",
	"Workflow.Rows.Rerun.mootAgentTask_issue",
	"Workflow.Rows.Rerun.mootOf_kind",
	"Workflow.Rows.Rerun.mootOwed_issue",
	"Workflow.Rows.Rerun.moveOn_resets",
	"Workflow.Rows.Rerun.never_at_zero",
	"Workflow.Rows.Rerun.notice_kinds",
	"Workflow.Rows.Rerun.or_of_eq",
	"Workflow.Rows.Rerun.oweFreshFrom_eq",
	"Workflow.Rows.Rerun.oweFreshFrom_one",
	"Workflow.Rows.Rerun.owe_holdsStart",
	"Workflow.Rows.Rerun.owe_issue",
	"Workflow.Rows.Rerun.owner_worked",
	"Workflow.Rows.Rerun.owner_worked_at_twice",
	"Workflow.Rows.Rerun.pass_get",
	"Workflow.Rows.Rerun.pass_index",
	"Workflow.Rows.Rerun.pass_resets",
	"Workflow.Rows.Rerun.pass_waiters",
	"Workflow.Rows.Rerun.putTask_getD",
	"Workflow.Rows.Rerun.put_reruns_zero",
	"Workflow.Rows.Rerun.quiet_ended",
	"Workflow.Rows.Rerun.quiet_kinds",
	"Workflow.Rows.Rerun.quiet_moot",
	"Workflow.Rows.Rerun.quiet_notice",
	"Workflow.Rows.Rerun.quiet_of_kind",
	"Workflow.Rows.Rerun.quiet_open",
	"Workflow.Rows.Rerun.quiet_owe",
	"Workflow.Rows.Rerun.rejoin_rule",
	"Workflow.Rows.Rerun.rememberHeldRetroAgent_issue",
	"Workflow.Rows.Rerun.rememberHeldRetroAgent_parts",
	"Workflow.Rows.Rerun.rememberRunningAgent_issue",
	"Workflow.Rows.Rerun.rerunTells_spec",
	"Workflow.Rows.Rerun.rerun_rule",
	"Workflow.Rows.Rerun.rerun_tail",
	"Workflow.Rows.Rerun.reruns_of_tasks",
	"Workflow.Rows.Rerun.reruns_put_of",
	"Workflow.Rows.Rerun.reruns_put_same",
	"Workflow.Rows.Rerun.reruns_zero_put",
	"Workflow.Rows.Rerun.returnAttested_none",
	"Workflow.Rows.Rerun.returnInput_resets",
	"Workflow.Rows.Rerun.returnWork_eq'",
	"Workflow.Rows.Rerun.setAgentWaitFresh_find",
	"Workflow.Rows.Rerun.setAgentWaitFresh_others",
	"Workflow.Rows.Rerun.setChildrenWaitFresh_cw",
	"Workflow.Rows.Rerun.setChildrenWaitFresh_waiters",
	"Workflow.Rows.Rerun.set_clears",
	"Workflow.Rows.Rerun.startFrom_eq",
	"Workflow.Rows.Rerun.start_pass",
	"Workflow.Rows.Rerun.start_unique",
	"Workflow.Rows.Rerun.takeMerge_issue",
	"Workflow.Rows.Rerun.taskIndex_found'",
	"Workflow.Rows.Rerun.tellEnded_issue",
	"Workflow.Rows.Rerun.tellsLoop_append",
	"Workflow.Rows.Rerun.tellsLoop_spec",
	"Workflow.Rows.Rerun.two_ne",
	"Workflow.Rows.Rerun.waitAgent_issue",
	"Workflow.Rows.Rerun.waitAgent_keeps_fresh",
	"Workflow.Rows.Rerun.waitAgent_out",
	"Workflow.Rows.Rerun.waitAgent_parts",
	"Workflow.Rows.Rerun.waitTask_found",
	"Workflow.Rows.Rerun.waiter_marked",
	"Workflow.Rows.Rerun.waiter_of",
	"Workflow.Rows.Rerun.wrap_marks_other")

func TestLean_Rows_Rerun_EnterOut_keep(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.EnterOut.keep")
}

func TestLean_Rows_Rerun_EnterOut_of_grows(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.EnterOut.of_grows")
}

func TestLean_Rows_Rerun_EnterOut_rememberHeld(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.EnterOut.rememberHeld")
}

func TestLean_Rows_Rerun_EnterOut_tellEnded(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.EnterOut.tellEnded")
}

func TestLean_Rows_Rerun_FreshInv_moot(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.FreshInv.moot")
}

func TestLean_Rows_Rerun_Grows_emit(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.Grows.emit")
}

func TestLean_Rows_Rerun_Grows_enterReady(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.Grows.enterReady")
}

func TestLean_Rows_Rerun_Grows_forget(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.Grows.forget")
}

func TestLean_Rows_Rerun_Grows_holdRetro(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.Grows.holdRetro")
}

func TestLean_Rows_Rerun_Grows_ite(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.Grows.ite")
}

func TestLean_Rows_Rerun_Grows_mk(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.Grows.mk")
}

func TestLean_Rows_Rerun_Grows_mootAgentTask(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.Grows.mootAgentTask")
}

func TestLean_Rows_Rerun_Grows_mootOwed(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.Grows.mootOwed")
}

func TestLean_Rows_Rerun_Grows_out(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.Grows.out")
}

func TestLean_Rows_Rerun_Grows_owe(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.Grows.owe")
}

func TestLean_Rows_Rerun_Grows_refl(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.Grows.refl")
}

func TestLean_Rows_Rerun_Grows_remember(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.Grows.remember")
}

func TestLean_Rows_Rerun_Grows_rememberHeld(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.Grows.rememberHeld")
}

func TestLean_Rows_Rerun_Grows_same(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.Grows.same")
}

func TestLean_Rows_Rerun_Grows_takeMerge(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.Grows.takeMerge")
}

func TestLean_Rows_Rerun_Grows_tellEnded(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.Grows.tellEnded")
}

func TestLean_Rows_Rerun_Grows_trans(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.Grows.trans")
}

func TestLean_Rows_Rerun_agentAvailable_keeps_fresh(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.agentAvailable_keeps_fresh")
}

func TestLean_Rows_Rerun_attestedInputs_none(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.attestedInputs_none")
}

func TestLean_Rows_Rerun_awaitChildren_out(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.awaitChildren_out")
}

func TestLean_Rows_Rerun_busyBlock_await_new(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.busyBlock_await_new")
}

func TestLean_Rows_Rerun_cap_not_rerun(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.cap_not_rerun")
}

func TestLean_Rows_Rerun_clash_marks_other(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.clash_marks_other")
}

func TestLean_Rows_Rerun_controller_at_twice(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.controller_at_twice")
}

func TestLean_Rows_Rerun_countP_put(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.countP_put")
}

func TestLean_Rows_Rerun_countP_set_add(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.countP_set_add")
}

func TestLean_Rows_Rerun_countP_split(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.countP_split")
}

func TestLean_Rows_Rerun_countRound_isCap(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.countRound_isCap")
}

func TestLean_Rows_Rerun_countRound_reruns(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.countRound_reruns")
}

func TestLean_Rows_Rerun_cw_frame(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.cw_frame")
}

func TestLean_Rows_Rerun_defect_none(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.defect_none")
}

func TestLean_Rows_Rerun_defect_starts_nothing(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.defect_starts_nothing")
}

func TestLean_Rows_Rerun_emit_issue(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.emit_issue")
}

func TestLean_Rows_Rerun_endedTail_length(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.endedTail_length")
}

func TestLean_Rows_Rerun_enterReady_issue(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.enterReady_issue")
}

func TestLean_Rows_Rerun_enterReady_reruns(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.enterReady_reruns")
}

func TestLean_Rows_Rerun_enter_frames(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.enter_frames")
}

func TestLean_Rows_Rerun_enter_issue(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.enter_issue")
}

func TestLean_Rows_Rerun_enter_not_rerun(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.enter_not_rerun")
}

func TestLean_Rows_Rerun_enter_out(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.enter_out")
}

func TestLean_Rows_Rerun_enter_reruns(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.enter_reruns")
}

func TestLean_Rows_Rerun_forIn_first(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.forIn_first")
}

func TestLean_Rows_Rerun_forIn_last(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.forIn_last")
}

func TestLean_Rows_Rerun_forgetRunningAgent_issue(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.forgetRunningAgent_issue")
}

func TestLean_Rows_Rerun_fresh_at_limit(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.fresh_at_limit")
}

func TestLean_Rows_Rerun_fresh_through_wait(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.fresh_through_wait")
}

func TestLean_Rows_Rerun_holdsStart_issue(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.holdsStart_issue")
}

func TestLean_Rows_Rerun_holdsStart_out(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.holdsStart_out")
}

func TestLean_Rows_Rerun_holdsStart_reruns(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.holdsStart_reruns")
}

func TestLean_Rows_Rerun_holdsStart_waiters(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.holdsStart_waiters")
}

func TestLean_Rows_Rerun_id_above(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.id_above")
}

func TestLean_Rows_Rerun_implements_nothing(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.implements_nothing")
}

func TestLean_Rows_Rerun_inputTail_reruns(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.inputTail_reruns")
}

func TestLean_Rows_Rerun_ite_id_s_issue(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.ite_id_s_issue")
}

func TestLean_Rows_Rerun_ite_iff(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.ite_iff")
}

func TestLean_Rows_Rerun_ite_s_issue(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.ite_s_issue")
}

func TestLean_Rows_Rerun_kind_of_start(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.kind_of_start")
}

func TestLean_Rows_Rerun_lastFrom_low(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.lastFrom_low")
}

func TestLean_Rows_Rerun_lastFrom_none(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.lastFrom_none")
}

func TestLean_Rows_Rerun_lastFrom_one(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.lastFrom_one")
}

func TestLean_Rows_Rerun_last_of_loop(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.last_of_loop")
}

func TestLean_Rows_Rerun_mark_owes(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.mark_owes")
}

func TestLean_Rows_Rerun_mem_put(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.mem_put")
}

func TestLean_Rows_Rerun_mootAgentTask_issue(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.mootAgentTask_issue")
}

func TestLean_Rows_Rerun_mootOf_kind(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.mootOf_kind")
}

func TestLean_Rows_Rerun_mootOwed_issue(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.mootOwed_issue")
}

func TestLean_Rows_Rerun_moveOn_resets(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.moveOn_resets")
}

func TestLean_Rows_Rerun_never_at_zero(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.never_at_zero")
}

func TestLean_Rows_Rerun_notice_kinds(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.notice_kinds")
}

func TestLean_Rows_Rerun_or_of_eq(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.or_of_eq")
}

func TestLean_Rows_Rerun_oweFreshFrom_eq(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.oweFreshFrom_eq")
}

func TestLean_Rows_Rerun_oweFreshFrom_one(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.oweFreshFrom_one")
}

func TestLean_Rows_Rerun_owe_holdsStart(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.owe_holdsStart")
}

func TestLean_Rows_Rerun_owe_issue(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.owe_issue")
}

func TestLean_Rows_Rerun_owner_worked(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.owner_worked")
}

func TestLean_Rows_Rerun_owner_worked_at_twice(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.owner_worked_at_twice")
}

func TestLean_Rows_Rerun_pass_get(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.pass_get")
}

func TestLean_Rows_Rerun_pass_index(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.pass_index")
}

func TestLean_Rows_Rerun_pass_resets(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.pass_resets")
}

func TestLean_Rows_Rerun_pass_waiters(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.pass_waiters")
}

func TestLean_Rows_Rerun_putTask_getD(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.putTask_getD")
}

func TestLean_Rows_Rerun_put_reruns_zero(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.put_reruns_zero")
}

func TestLean_Rows_Rerun_quiet_ended(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.quiet_ended")
}

func TestLean_Rows_Rerun_quiet_kinds(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.quiet_kinds")
}

func TestLean_Rows_Rerun_quiet_moot(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.quiet_moot")
}

func TestLean_Rows_Rerun_quiet_notice(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.quiet_notice")
}

func TestLean_Rows_Rerun_quiet_of_kind(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.quiet_of_kind")
}

func TestLean_Rows_Rerun_quiet_open(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.quiet_open")
}

func TestLean_Rows_Rerun_quiet_owe(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.quiet_owe")
}

func TestLean_Rows_Rerun_rejoin_rule(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.rejoin_rule")
}

func TestLean_Rows_Rerun_rememberHeldRetroAgent_issue(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.rememberHeldRetroAgent_issue")
}

func TestLean_Rows_Rerun_rememberHeldRetroAgent_parts(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.rememberHeldRetroAgent_parts")
}

func TestLean_Rows_Rerun_rememberRunningAgent_issue(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.rememberRunningAgent_issue")
}

func TestLean_Rows_Rerun_rerunTells_spec(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.rerunTells_spec")
}

func TestLean_Rows_Rerun_rerun_rule(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.rerun_rule")
}

func TestLean_Rows_Rerun_rerun_tail(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.rerun_tail")
}

func TestLean_Rows_Rerun_reruns_of_tasks(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.reruns_of_tasks")
}

func TestLean_Rows_Rerun_reruns_put_of(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.reruns_put_of")
}

func TestLean_Rows_Rerun_reruns_put_same(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.reruns_put_same")
}

func TestLean_Rows_Rerun_reruns_zero_put(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.reruns_zero_put")
}

func TestLean_Rows_Rerun_returnAttested_none(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.returnAttested_none")
}

func TestLean_Rows_Rerun_returnInput_resets(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.returnInput_resets")
}

func TestLean_Rows_Rerun_returnWork_eq_prime(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.returnWork_eq'")
}

func TestLean_Rows_Rerun_setAgentWaitFresh_find(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.setAgentWaitFresh_find")
}

func TestLean_Rows_Rerun_setAgentWaitFresh_others(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.setAgentWaitFresh_others")
}

func TestLean_Rows_Rerun_setChildrenWaitFresh_cw(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.setChildrenWaitFresh_cw")
}

func TestLean_Rows_Rerun_setChildrenWaitFresh_waiters(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.setChildrenWaitFresh_waiters")
}

func TestLean_Rows_Rerun_set_clears(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.set_clears")
}

func TestLean_Rows_Rerun_startFrom_eq(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.startFrom_eq")
}

func TestLean_Rows_Rerun_start_pass(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.start_pass")
}

func TestLean_Rows_Rerun_start_unique(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.start_unique")
}

func TestLean_Rows_Rerun_takeMerge_issue(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.takeMerge_issue")
}

func TestLean_Rows_Rerun_taskIndex_found_prime(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.taskIndex_found'")
}

func TestLean_Rows_Rerun_tellEnded_issue(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.tellEnded_issue")
}

func TestLean_Rows_Rerun_tellsLoop_append(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.tellsLoop_append")
}

func TestLean_Rows_Rerun_tellsLoop_spec(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.tellsLoop_spec")
}

func TestLean_Rows_Rerun_two_ne(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.two_ne")
}

func TestLean_Rows_Rerun_waitAgent_issue(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.waitAgent_issue")
}

func TestLean_Rows_Rerun_waitAgent_keeps_fresh(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.waitAgent_keeps_fresh")
}

func TestLean_Rows_Rerun_waitAgent_out(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.waitAgent_out")
}

func TestLean_Rows_Rerun_waitAgent_parts(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.waitAgent_parts")
}

func TestLean_Rows_Rerun_waitTask_found(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.waitTask_found")
}

func TestLean_Rows_Rerun_waiter_marked(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.waiter_marked")
}

func TestLean_Rows_Rerun_waiter_of(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.waiter_of")
}

func TestLean_Rows_Rerun_wrap_marks_other(t *testing.T) {
	mrRowsRerun.Check(t, "Workflow.Rows.Rerun.wrap_marks_other")
}

var mrRowsRerunHeadFailed = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.RerunHeadFailed",
	"Workflow.Rows.RerunHeadFailed.armCode_eq",
	"Workflow.Rows.RerunHeadFailed.arm_spec",
	"Workflow.Rows.RerunHeadFailed.emit_effects",
	"Workflow.Rows.RerunHeadFailed.endOpenRuns_shape",
	"Workflow.Rows.RerunHeadFailed.headFailed_arm",
	"Workflow.Rows.RerunHeadFailed.headFailed_repeat",
	"Workflow.Rows.RerunHeadFailed.headFailed_split",
	"Workflow.Rows.RerunHeadFailed.mootOwed_room",
	"Workflow.Rows.RerunHeadFailed.prefix_shape",
	"Workflow.Rows.RerunHeadFailed.repeat_spec",
	"Workflow.Rows.RerunHeadFailed.rerun_head_failed",
	"Workflow.Rows.RerunHeadFailed.returnsTo_unique",
	"Workflow.Rows.RerunHeadFailed.taskIndex_found'")

func TestLean_Rows_RerunHeadFailed_armCode_eq(t *testing.T) {
	mrRowsRerunHeadFailed.Check(t, "Workflow.Rows.RerunHeadFailed.armCode_eq")
}

func TestLean_Rows_RerunHeadFailed_arm_spec(t *testing.T) {
	mrRowsRerunHeadFailed.Check(t, "Workflow.Rows.RerunHeadFailed.arm_spec")
}

func TestLean_Rows_RerunHeadFailed_emit_effects(t *testing.T) {
	mrRowsRerunHeadFailed.Check(t, "Workflow.Rows.RerunHeadFailed.emit_effects")
}

func TestLean_Rows_RerunHeadFailed_endOpenRuns_shape(t *testing.T) {
	mrRowsRerunHeadFailed.Check(t, "Workflow.Rows.RerunHeadFailed.endOpenRuns_shape")
}

func TestLean_Rows_RerunHeadFailed_headFailed_arm(t *testing.T) {
	mrRowsRerunHeadFailed.Check(t, "Workflow.Rows.RerunHeadFailed.headFailed_arm")
}

func TestLean_Rows_RerunHeadFailed_headFailed_repeat(t *testing.T) {
	mrRowsRerunHeadFailed.Check(t, "Workflow.Rows.RerunHeadFailed.headFailed_repeat")
}

func TestLean_Rows_RerunHeadFailed_headFailed_split(t *testing.T) {
	mrRowsRerunHeadFailed.Check(t, "Workflow.Rows.RerunHeadFailed.headFailed_split")
}

func TestLean_Rows_RerunHeadFailed_mootOwed_room(t *testing.T) {
	mrRowsRerunHeadFailed.Check(t, "Workflow.Rows.RerunHeadFailed.mootOwed_room")
}

func TestLean_Rows_RerunHeadFailed_prefix_shape(t *testing.T) {
	mrRowsRerunHeadFailed.Check(t, "Workflow.Rows.RerunHeadFailed.prefix_shape")
}

func TestLean_Rows_RerunHeadFailed_repeat_spec(t *testing.T) {
	mrRowsRerunHeadFailed.Check(t, "Workflow.Rows.RerunHeadFailed.repeat_spec")
}

func TestLean_Rows_RerunHeadFailed_rerun_head_failed(t *testing.T) {
	mrRowsRerunHeadFailed.Check(t, "Workflow.Rows.RerunHeadFailed.rerun_head_failed")
}

func TestLean_Rows_RerunHeadFailed_returnsTo_unique(t *testing.T) {
	mrRowsRerunHeadFailed.Check(t, "Workflow.Rows.RerunHeadFailed.returnsTo_unique")
}

func TestLean_Rows_RerunHeadFailed_taskIndex_found_prime(t *testing.T) {
	mrRowsRerunHeadFailed.Check(t, "Workflow.Rows.RerunHeadFailed.taskIndex_found'")
}

var mrRowsReturn = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.Return",
	"Workflow.Rows.at_ne_zero_of_stepAt",
	"Workflow.Rows.countRound_key",
	"Workflow.Rows.firstImpl_spec",
	"Workflow.Rows.ids_put",
	"Workflow.Rows.implements_of_stepAt",
	"Workflow.Rows.markFresh_eq",
	"Workflow.Rows.markFresh_tasks",
	"Workflow.Rows.mem_of_getD_implements",
	"Workflow.Rows.ofNat_ne_zero",
	"Workflow.Rows.ofNat_succ",
	"Workflow.Rows.ofNat_succ_sub",
	"Workflow.Rows.ofNat_toInt",
	"Workflow.Rows.rerunTail_tasks",
	"Workflow.Rows.returnTarget_eq",
	"Workflow.Rows.returnTarget_spec",
	"Workflow.Rows.returnWork_eq",
	"Workflow.Rows.setAgentWaitFresh_eq",
	"Workflow.Rows.stepAt_place",
	"Workflow.Rows.tailCode_eq",
	"Workflow.Rows.tailOf_spec",
	"Workflow.Rows.targetLoop",
	"Workflow.Rows.tellsLoop_tasks")

func TestLean_Rows_Return_Rows_at_ne_zero_of_stepAt(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.at_ne_zero_of_stepAt")
}

func TestLean_Rows_Return_Rows_countRound_key(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.countRound_key")
}

func TestLean_Rows_Return_Rows_firstImpl_spec(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.firstImpl_spec")
}

func TestLean_Rows_Return_Rows_ids_put(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.ids_put")
}

func TestLean_Rows_Return_Rows_implements_of_stepAt(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.implements_of_stepAt")
}

func TestLean_Rows_Return_Rows_markFresh_eq(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.markFresh_eq")
}

func TestLean_Rows_Return_Rows_markFresh_tasks(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.markFresh_tasks")
}

func TestLean_Rows_Return_Rows_mem_of_getD_implements(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.mem_of_getD_implements")
}

func TestLean_Rows_Return_Rows_ofNat_ne_zero(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.ofNat_ne_zero")
}

func TestLean_Rows_Return_Rows_ofNat_succ(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.ofNat_succ")
}

func TestLean_Rows_Return_Rows_ofNat_succ_sub(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.ofNat_succ_sub")
}

func TestLean_Rows_Return_Rows_ofNat_toInt(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.ofNat_toInt")
}

func TestLean_Rows_Return_Rows_rerunTail_tasks(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.rerunTail_tasks")
}

func TestLean_Rows_Return_Rows_returnTarget_eq(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.returnTarget_eq")
}

func TestLean_Rows_Return_Rows_returnTarget_spec(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.returnTarget_spec")
}

func TestLean_Rows_Return_Rows_returnWork_eq(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.returnWork_eq")
}

func TestLean_Rows_Return_Rows_setAgentWaitFresh_eq(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.setAgentWaitFresh_eq")
}

func TestLean_Rows_Return_Rows_stepAt_place(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.stepAt_place")
}

func TestLean_Rows_Return_Rows_tailCode_eq(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.tailCode_eq")
}

func TestLean_Rows_Return_Rows_tailOf_spec(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.tailOf_spec")
}

func TestLean_Rows_Return_Rows_targetLoop(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.targetLoop")
}

func TestLean_Rows_Return_Rows_tellsLoop_tasks(t *testing.T) {
	mrRowsReturn.Check(t, "Workflow.Rows.tellsLoop_tasks")
}

var mrRowsReturnRule = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.ReturnRule",
	"Workflow.Rows.ReturnRule.capSeen_lift",
	"Workflow.Rows.ReturnRule.countRound_cap",
	"Workflow.Rows.ReturnRule.count_ite_emit",
	"Workflow.Rows.ReturnRule.count_ite_emit_id",
	"Workflow.Rows.ReturnRule.count_ite_ge",
	"Workflow.Rows.ReturnRule.count_ite_ge_id",
	"Workflow.Rows.ReturnRule.counts_iff",
	"Workflow.Rows.ReturnRule.forIn_append_mem",
	"Workflow.Rows.ReturnRule.holdsStart_told",
	"Workflow.Rows.ReturnRule.mem_emit_of_mem",
	"Workflow.Rows.ReturnRule.mem_emit_self",
	"Workflow.Rows.ReturnRule.moot_not_told",
	"Workflow.Rows.ReturnRule.return_rule",
	"Workflow.Rows.ReturnRule.tellsLoop_cons",
	"Workflow.Rows.ReturnRule.tells_loop_mem",
	"Workflow.Rows.ReturnRule.told_enter",
	"Workflow.Rows.ReturnRule.told_enterReady",
	"Workflow.Rows.ReturnRule.told_takeMerge",
	"Workflow.Rows.ReturnRule.told_waitAgent",
	"Workflow.Rows.ReturnRule.working_dest")

func TestLean_Rows_ReturnRule_capSeen_lift(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.capSeen_lift")
}

func TestLean_Rows_ReturnRule_countRound_cap(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.countRound_cap")
}

func TestLean_Rows_ReturnRule_count_ite_emit(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.count_ite_emit")
}

func TestLean_Rows_ReturnRule_count_ite_emit_id(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.count_ite_emit_id")
}

func TestLean_Rows_ReturnRule_count_ite_ge(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.count_ite_ge")
}

func TestLean_Rows_ReturnRule_count_ite_ge_id(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.count_ite_ge_id")
}

func TestLean_Rows_ReturnRule_counts_iff(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.counts_iff")
}

func TestLean_Rows_ReturnRule_forIn_append_mem(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.forIn_append_mem")
}

func TestLean_Rows_ReturnRule_holdsStart_told(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.holdsStart_told")
}

func TestLean_Rows_ReturnRule_mem_emit_of_mem(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.mem_emit_of_mem")
}

func TestLean_Rows_ReturnRule_mem_emit_self(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.mem_emit_self")
}

func TestLean_Rows_ReturnRule_moot_not_told(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.moot_not_told")
}

func TestLean_Rows_ReturnRule_return_rule(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.return_rule")
}

func TestLean_Rows_ReturnRule_tellsLoop_cons(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.tellsLoop_cons")
}

func TestLean_Rows_ReturnRule_tells_loop_mem(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.tells_loop_mem")
}

func TestLean_Rows_ReturnRule_told_enter(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.told_enter")
}

func TestLean_Rows_ReturnRule_told_enterReady(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.told_enterReady")
}

func TestLean_Rows_ReturnRule_told_takeMerge(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.told_takeMerge")
}

func TestLean_Rows_ReturnRule_told_waitAgent(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.told_waitAgent")
}

func TestLean_Rows_ReturnRule_working_dest(t *testing.T) {
	mrRowsReturnRule.Check(t, "Workflow.Rows.ReturnRule.working_dest")
}

var mrRowsReturnWhole = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.ReturnWhole",
	"Workflow.Rows.ReturnRule.capTellsDoc_ids",
	"Workflow.Rows.ReturnRule.capTells_doc",
	"Workflow.Rows.ReturnRule.capWords_congr",
	"Workflow.Rows.ReturnRule.docCapAgents_congr",
	"Workflow.Rows.ReturnRule.enteredAs_put",
	"Workflow.Rows.ReturnRule.filter_cap_map",
	"Workflow.Rows.ReturnRule.getD_mem_of_lt",
	"Workflow.Rows.ReturnRule.isCap_id",
	"Workflow.Rows.ReturnRule.isStart_id",
	"Workflow.Rows.ReturnRule.isStart_quiet",
	"Workflow.Rows.ReturnRule.limitIs_emit",
	"Workflow.Rows.ReturnRule.limitIs_enter",
	"Workflow.Rows.ReturnRule.limitIs_enterReady",
	"Workflow.Rows.ReturnRule.limitIs_forget",
	"Workflow.Rows.ReturnRule.limitIs_holdsStart",
	"Workflow.Rows.ReturnRule.limitIs_ite",
	"Workflow.Rows.ReturnRule.limitIs_mootAgentTask",
	"Workflow.Rows.ReturnRule.limitIs_mootOwed",
	"Workflow.Rows.ReturnRule.limitIs_owe",
	"Workflow.Rows.ReturnRule.limitIs_remember",
	"Workflow.Rows.ReturnRule.limitIs_rememberHeld",
	"Workflow.Rows.ReturnRule.limitIs_takeMerge",
	"Workflow.Rows.ReturnRule.limitIs_tellEnded",
	"Workflow.Rows.ReturnRule.limitIs_waitAgent",
	"Workflow.Rows.ReturnRule.markFresh_past",
	"Workflow.Rows.ReturnRule.mark_kind",
	"Workflow.Rows.ReturnRule.mark_open",
	"Workflow.Rows.ReturnRule.mark_owe",
	"Workflow.Rows.ReturnRule.marked_effects",
	"Workflow.Rows.ReturnRule.marked_exact",
	"Workflow.Rows.ReturnRule.mootOf_kind",
	"Workflow.Rows.ReturnRule.mootOf_put",
	"Workflow.Rows.ReturnRule.opensAfter_append_right",
	"Workflow.Rows.ReturnRule.opensAfter_markFresh",
	"Workflow.Rows.ReturnRule.opensAfter_rerunTail",
	"Workflow.Rows.ReturnRule.opensAfter_tellsLoop",
	"Workflow.Rows.ReturnRule.opensPast_append",
	"Workflow.Rows.ReturnRule.opensPast_append_open",
	"Workflow.Rows.ReturnRule.opensPast_refl",
	"Workflow.Rows.ReturnRule.opensSince_awaitChildren",
	"Workflow.Rows.ReturnRule.opensSince_emit",
	"Workflow.Rows.ReturnRule.opensSince_enter",
	"Workflow.Rows.ReturnRule.opensSince_enterReady",
	"Workflow.Rows.ReturnRule.opensSince_forget",
	"Workflow.Rows.ReturnRule.opensSince_holdRetro",
	"Workflow.Rows.ReturnRule.opensSince_holdsStart",
	"Workflow.Rows.ReturnRule.opensSince_ite",
	"Workflow.Rows.ReturnRule.opensSince_mootAgentTask",
	"Workflow.Rows.ReturnRule.opensSince_mootOwed",
	"Workflow.Rows.ReturnRule.opensSince_owe",
	"Workflow.Rows.ReturnRule.opensSince_remember",
	"Workflow.Rows.ReturnRule.opensSince_rememberHeld",
	"Workflow.Rows.ReturnRule.opensSince_takeMerge",
	"Workflow.Rows.ReturnRule.opensSince_tellEnded",
	"Workflow.Rows.ReturnRule.opensSince_tellsLoop",
	"Workflow.Rows.ReturnRule.opensSince_waitAgent",
	"Workflow.Rows.ReturnRule.oweFreshFrom_at",
	"Workflow.Rows.ReturnRule.oweFreshFrom_mid",
	"Workflow.Rows.ReturnRule.oweFreshFrom_one",
	"Workflow.Rows.ReturnRule.promptedFrom_congr",
	"Workflow.Rows.ReturnRule.quiet_wrong",
	"Workflow.Rows.ReturnRule.rerunTells_congr",
	"Workflow.Rows.ReturnRule.rerunTells_fresh",
	"Workflow.Rows.ReturnRule.returnExactR3_r2",
	"Workflow.Rows.ReturnRule.returnExact_r2",
	"Workflow.Rows.ReturnRule.returnExact_r3",
	"Workflow.Rows.ReturnRule.return_exact",
	"Workflow.Rows.ReturnRule.return_whole",
	"Workflow.Rows.ReturnRule.tail_quiet",
	"Workflow.Rows.ReturnRule.tellsLoop_added",
	"Workflow.Rows.ReturnRule.wrongStart_id")

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_capTellsDoc_ids(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.capTellsDoc_ids")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_capTells_doc(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.capTells_doc")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_capWords_congr(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.capWords_congr")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_docCapAgents_congr(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.docCapAgents_congr")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_enteredAs_put(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.enteredAs_put")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_filter_cap_map(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.filter_cap_map")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_getD_mem_of_lt(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.getD_mem_of_lt")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_isCap_id(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.isCap_id")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_isStart_id(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.isStart_id")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_isStart_quiet(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.isStart_quiet")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_limitIs_emit(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.limitIs_emit")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_limitIs_enter(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.limitIs_enter")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_limitIs_enterReady(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.limitIs_enterReady")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_limitIs_forget(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.limitIs_forget")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_limitIs_holdsStart(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.limitIs_holdsStart")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_limitIs_ite(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.limitIs_ite")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_limitIs_mootAgentTask(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.limitIs_mootAgentTask")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_limitIs_mootOwed(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.limitIs_mootOwed")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_limitIs_owe(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.limitIs_owe")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_limitIs_remember(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.limitIs_remember")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_limitIs_rememberHeld(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.limitIs_rememberHeld")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_limitIs_takeMerge(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.limitIs_takeMerge")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_limitIs_tellEnded(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.limitIs_tellEnded")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_limitIs_waitAgent(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.limitIs_waitAgent")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_markFresh_past(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.markFresh_past")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_mark_kind(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.mark_kind")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_mark_open(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.mark_open")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_mark_owe(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.mark_owe")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_marked_effects(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.marked_effects")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_marked_exact(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.marked_exact")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_mootOf_kind(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.mootOf_kind")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_mootOf_put(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.mootOf_put")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensAfter_append_right(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensAfter_append_right")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensAfter_markFresh(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensAfter_markFresh")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensAfter_rerunTail(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensAfter_rerunTail")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensAfter_tellsLoop(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensAfter_tellsLoop")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensPast_append(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensPast_append")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensPast_append_open(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensPast_append_open")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensPast_refl(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensPast_refl")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_awaitChildren(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_awaitChildren")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_emit(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_emit")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_enter(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_enter")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_enterReady(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_enterReady")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_forget(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_forget")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_holdRetro(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_holdRetro")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_holdsStart(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_holdsStart")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_ite(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_ite")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_mootAgentTask(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_mootAgentTask")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_mootOwed(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_mootOwed")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_owe(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_owe")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_remember(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_remember")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_rememberHeld(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_rememberHeld")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_takeMerge(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_takeMerge")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_tellEnded(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_tellEnded")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_tellsLoop(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_tellsLoop")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_opensSince_waitAgent(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.opensSince_waitAgent")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_oweFreshFrom_at(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.oweFreshFrom_at")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_oweFreshFrom_mid(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.oweFreshFrom_mid")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_oweFreshFrom_one(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.oweFreshFrom_one")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_promptedFrom_congr(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.promptedFrom_congr")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_quiet_wrong(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.quiet_wrong")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_rerunTells_congr(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.rerunTells_congr")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_rerunTells_fresh(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.rerunTells_fresh")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_returnExactR3_r2(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.returnExactR3_r2")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_returnExact_r2(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.returnExact_r2")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_returnExact_r3(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.returnExact_r3")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_return_exact(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.return_exact")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_return_whole(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.return_whole")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_tail_quiet(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.tail_quiet")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_tellsLoop_added(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.tellsLoop_added")
}

func TestLean_Rows_ReturnWhole_Rows_ReturnRule_wrongStart_id(t *testing.T) {
	mrRowsReturnWhole.Check(t, "Workflow.Rows.ReturnRule.wrongStart_id")
}

var mrRowsRunEnd = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.RunEnd",
	"Workflow.Rows.HeadFailed.Calm.emit",
	"Workflow.Rows.HeadFailed.Calm.ite",
	"Workflow.Rows.HeadFailed.Calm.refl",
	"Workflow.Rows.HeadFailed.Calm.trans",
	"Workflow.Rows.HeadFailed.Calm.upd",
	"Workflow.Rows.HeadFailed.branches_ends",
	"Workflow.Rows.HeadFailed.branches_shape",
	"Workflow.Rows.HeadFailed.calm_awaitChildren",
	"Workflow.Rows.HeadFailed.calm_enter",
	"Workflow.Rows.HeadFailed.calm_enterReady",
	"Workflow.Rows.HeadFailed.calm_forget",
	"Workflow.Rows.HeadFailed.calm_holdRetro",
	"Workflow.Rows.HeadFailed.calm_holdsStart",
	"Workflow.Rows.HeadFailed.calm_inputTail",
	"Workflow.Rows.HeadFailed.calm_mootAgentTask",
	"Workflow.Rows.HeadFailed.calm_mootOwed",
	"Workflow.Rows.HeadFailed.calm_owe",
	"Workflow.Rows.HeadFailed.calm_remember",
	"Workflow.Rows.HeadFailed.calm_rememberHeld",
	"Workflow.Rows.HeadFailed.calm_rerunTail",
	"Workflow.Rows.HeadFailed.calm_returnInput",
	"Workflow.Rows.HeadFailed.calm_returnInputs",
	"Workflow.Rows.HeadFailed.calm_takeMerge",
	"Workflow.Rows.HeadFailed.calm_tellEnded",
	"Workflow.Rows.HeadFailed.calm_tells",
	"Workflow.Rows.HeadFailed.calm_waitAgent",
	"Workflow.Rows.HeadFailed.endSteps_append",
	"Workflow.Rows.HeadFailed.endSteps_endOpenRuns",
	"Workflow.Rows.HeadFailed.prefix_calm",
	"Workflow.Rows.HeadFailed.runEndEffect_step",
	"Workflow.Rows.HeadFailed.setAgentWaitFailure_eq")

func TestLean_Rows_RunEnd_Rows_HeadFailed_Calm_emit(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.Calm.emit")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_Calm_ite(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.Calm.ite")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_Calm_refl(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.Calm.refl")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_Calm_trans(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.Calm.trans")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_Calm_upd(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.Calm.upd")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_branches_ends(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.branches_ends")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_branches_shape(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.branches_shape")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_calm_awaitChildren(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.calm_awaitChildren")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_calm_enter(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.calm_enter")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_calm_enterReady(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.calm_enterReady")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_calm_forget(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.calm_forget")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_calm_holdRetro(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.calm_holdRetro")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_calm_holdsStart(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.calm_holdsStart")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_calm_inputTail(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.calm_inputTail")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_calm_mootAgentTask(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.calm_mootAgentTask")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_calm_mootOwed(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.calm_mootOwed")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_calm_owe(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.calm_owe")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_calm_remember(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.calm_remember")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_calm_rememberHeld(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.calm_rememberHeld")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_calm_rerunTail(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.calm_rerunTail")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_calm_returnInput(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.calm_returnInput")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_calm_returnInputs(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.calm_returnInputs")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_calm_takeMerge(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.calm_takeMerge")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_calm_tellEnded(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.calm_tellEnded")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_calm_tells(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.calm_tells")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_calm_waitAgent(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.calm_waitAgent")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_endSteps_append(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.endSteps_append")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_endSteps_endOpenRuns(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.endSteps_endOpenRuns")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_prefix_calm(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.prefix_calm")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_runEndEffect_step(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.runEndEffect_step")
}

func TestLean_Rows_RunEnd_Rows_HeadFailed_setAgentWaitFailure_eq(t *testing.T) {
	mrRowsRunEnd.Check(t, "Workflow.Rows.HeadFailed.setAgentWaitFailure_eq")
}

var mrRowsStartsExact = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.StartsExact",
	"Workflow.Rows.beq_of_one",
	"Workflow.Rows.claimOf_working",
	"Workflow.Rows.countP_oweFreshFrom",
	"Workflow.Rows.countP_set_same",
	"Workflow.Rows.count_ite_emit'",
	"Workflow.Rows.count_ite_emit_id'",
	"Workflow.Rows.forget_runs",
	"Workflow.Rows.holdsStart_le",
	"Workflow.Rows.holdsStart_runs",
	"Workflow.Rows.mootAgentTask_runs",
	"Workflow.Rows.mootOwed_runs",
	"Workflow.Rows.moot_not_wrong",
	"Workflow.Rows.opensAfter_append",
	"Workflow.Rows.opensAfter_append_open",
	"Workflow.Rows.opensAfter_awaitChildren",
	"Workflow.Rows.opensAfter_emit",
	"Workflow.Rows.opensAfter_enter",
	"Workflow.Rows.opensAfter_enterReady",
	"Workflow.Rows.opensAfter_forget",
	"Workflow.Rows.opensAfter_holdRetro",
	"Workflow.Rows.opensAfter_holdsStart",
	"Workflow.Rows.opensAfter_ite",
	"Workflow.Rows.opensAfter_mootAgentTask",
	"Workflow.Rows.opensAfter_mootOwed",
	"Workflow.Rows.opensAfter_owe",
	"Workflow.Rows.opensAfter_oweFailedFrom",
	"Workflow.Rows.opensAfter_oweFreshFrom",
	"Workflow.Rows.opensAfter_remember",
	"Workflow.Rows.opensAfter_rememberHeld",
	"Workflow.Rows.opensAfter_set",
	"Workflow.Rows.opensAfter_takeMerge",
	"Workflow.Rows.opensAfter_tellEnded",
	"Workflow.Rows.opensAfter_waitAgent",
	"Workflow.Rows.start_of_enter",
	"Workflow.Rows.starts_awaitChildren_le",
	"Workflow.Rows.starts_enterReady_le",
	"Workflow.Rows.starts_enter_exact",
	"Workflow.Rows.starts_enter_le",
	"Workflow.Rows.starts_takeMerge_le",
	"Workflow.Rows.starts_waitAgent_le",
	"Workflow.Rows.wrong_awaitChildren",
	"Workflow.Rows.wrong_enter",
	"Workflow.Rows.wrong_enterReady",
	"Workflow.Rows.wrong_holdsStart",
	"Workflow.Rows.wrong_owe",
	"Workflow.Rows.wrong_takeMerge",
	"Workflow.Rows.wrong_waitAgent")

func TestLean_Rows_StartsExact_Rows_beq_of_one(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.beq_of_one")
}

func TestLean_Rows_StartsExact_Rows_claimOf_working(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.claimOf_working")
}

func TestLean_Rows_StartsExact_Rows_countP_oweFreshFrom(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.countP_oweFreshFrom")
}

func TestLean_Rows_StartsExact_Rows_countP_set_same(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.countP_set_same")
}

func TestLean_Rows_StartsExact_Rows_count_ite_emit_id_prime(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.count_ite_emit_id'")
}

func TestLean_Rows_StartsExact_Rows_count_ite_emit_prime(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.count_ite_emit'")
}

func TestLean_Rows_StartsExact_Rows_forget_runs(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.forget_runs")
}

func TestLean_Rows_StartsExact_Rows_holdsStart_le(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.holdsStart_le")
}

func TestLean_Rows_StartsExact_Rows_holdsStart_runs(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.holdsStart_runs")
}

func TestLean_Rows_StartsExact_Rows_mootAgentTask_runs(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.mootAgentTask_runs")
}

func TestLean_Rows_StartsExact_Rows_mootOwed_runs(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.mootOwed_runs")
}

func TestLean_Rows_StartsExact_Rows_moot_not_wrong(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.moot_not_wrong")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_append(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_append")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_append_open(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_append_open")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_awaitChildren(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_awaitChildren")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_emit(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_emit")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_enter(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_enter")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_enterReady(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_enterReady")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_forget(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_forget")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_holdRetro(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_holdRetro")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_holdsStart(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_holdsStart")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_ite(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_ite")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_mootAgentTask(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_mootAgentTask")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_mootOwed(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_mootOwed")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_owe(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_owe")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_oweFailedFrom(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_oweFailedFrom")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_oweFreshFrom(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_oweFreshFrom")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_remember(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_remember")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_rememberHeld(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_rememberHeld")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_set(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_set")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_takeMerge(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_takeMerge")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_tellEnded(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_tellEnded")
}

func TestLean_Rows_StartsExact_Rows_opensAfter_waitAgent(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.opensAfter_waitAgent")
}

func TestLean_Rows_StartsExact_Rows_start_of_enter(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.start_of_enter")
}

func TestLean_Rows_StartsExact_Rows_starts_awaitChildren_le(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.starts_awaitChildren_le")
}

func TestLean_Rows_StartsExact_Rows_starts_enterReady_le(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.starts_enterReady_le")
}

func TestLean_Rows_StartsExact_Rows_starts_enter_exact(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.starts_enter_exact")
}

func TestLean_Rows_StartsExact_Rows_starts_enter_le(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.starts_enter_le")
}

func TestLean_Rows_StartsExact_Rows_starts_takeMerge_le(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.starts_takeMerge_le")
}

func TestLean_Rows_StartsExact_Rows_starts_waitAgent_le(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.starts_waitAgent_le")
}

func TestLean_Rows_StartsExact_Rows_wrong_awaitChildren(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.wrong_awaitChildren")
}

func TestLean_Rows_StartsExact_Rows_wrong_enter(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.wrong_enter")
}

func TestLean_Rows_StartsExact_Rows_wrong_enterReady(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.wrong_enterReady")
}

func TestLean_Rows_StartsExact_Rows_wrong_holdsStart(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.wrong_holdsStart")
}

func TestLean_Rows_StartsExact_Rows_wrong_owe(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.wrong_owe")
}

func TestLean_Rows_StartsExact_Rows_wrong_takeMerge(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.wrong_takeMerge")
}

func TestLean_Rows_StartsExact_Rows_wrong_waitAgent(t *testing.T) {
	mrRowsStartsExact.Check(t, "Workflow.Rows.wrong_waitAgent")
}

var mrFaultsReviewRerunFrame = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReviewRerunFrame",
	"Workflow.Faults.ReviewRerunFrame.copy_control",
	"Workflow.Faults.ReviewRerunFrame.copy_keeps",
	"Workflow.Faults.ReviewRerunFrame.copy_resets",
	"Workflow.Faults.ReviewRerunFrame.dropsReruns_control",
	"Workflow.Faults.ReviewRerunFrame.dropsReruns_keeps",
	"Workflow.Faults.ReviewRerunFrame.freshNext_control",
	"Workflow.Faults.ReviewRerunFrame.freshNext_resets",
	"Workflow.Faults.ReviewRerunFrame.not_frame_dropsReruns",
	"Workflow.Faults.ReviewRerunFrame.not_frame_freshNext")

func TestLean_Faults_ReviewRerunFrame_copy_control(t *testing.T) {
	mrFaultsReviewRerunFrame.Check(t, "Workflow.Faults.ReviewRerunFrame.copy_control")
}

func TestLean_Faults_ReviewRerunFrame_copy_keeps(t *testing.T) {
	mrFaultsReviewRerunFrame.Check(t, "Workflow.Faults.ReviewRerunFrame.copy_keeps")
}

func TestLean_Faults_ReviewRerunFrame_copy_resets(t *testing.T) {
	mrFaultsReviewRerunFrame.Check(t, "Workflow.Faults.ReviewRerunFrame.copy_resets")
}

func TestLean_Faults_ReviewRerunFrame_dropsReruns_control(t *testing.T) {
	mrFaultsReviewRerunFrame.Check(t, "Workflow.Faults.ReviewRerunFrame.dropsReruns_control")
}

func TestLean_Faults_ReviewRerunFrame_dropsReruns_keeps(t *testing.T) {
	mrFaultsReviewRerunFrame.Check(t, "Workflow.Faults.ReviewRerunFrame.dropsReruns_keeps")
}

func TestLean_Faults_ReviewRerunFrame_freshNext_control(t *testing.T) {
	mrFaultsReviewRerunFrame.Check(t, "Workflow.Faults.ReviewRerunFrame.freshNext_control")
}

func TestLean_Faults_ReviewRerunFrame_freshNext_resets(t *testing.T) {
	mrFaultsReviewRerunFrame.Check(t, "Workflow.Faults.ReviewRerunFrame.freshNext_resets")
}

func TestLean_Faults_ReviewRerunFrame_not_frame_dropsReruns(t *testing.T) {
	mrFaultsReviewRerunFrame.Check(t, "Workflow.Faults.ReviewRerunFrame.not_frame_dropsReruns")
}

func TestLean_Faults_ReviewRerunFrame_not_frame_freshNext(t *testing.T) {
	mrFaultsReviewRerunFrame.Check(t, "Workflow.Faults.ReviewRerunFrame.not_frame_freshNext")
}

var mrRowsRerunFrame = leanlink.NewTheorems("../../lean", "Cores.Workflow.Rows.RerunFrame",
	"Workflow.Rows.RerunFrame.Count.view",
	"Workflow.Rows.RerunFrame.Good.keeps",
	"Workflow.Rows.RerunFrame.Keeps.closeOwed",
	"Workflow.Rows.RerunFrame.Keeps.emit",
	"Workflow.Rows.RerunFrame.Keeps.forget",
	"Workflow.Rows.RerunFrame.Keeps.getD_at",
	"Workflow.Rows.RerunFrame.Keeps.getD_id",
	"Workflow.Rows.RerunFrame.Keeps.getD_reruns",
	"Workflow.Rows.RerunFrame.Keeps.hv",
	"Workflow.Rows.RerunFrame.Keeps.ids",
	"Workflow.Rows.RerunFrame.Keeps.index",
	"Workflow.Rows.RerunFrame.Keeps.ite",
	"Workflow.Rows.RerunFrame.Keeps.loop",
	"Workflow.Rows.RerunFrame.Keeps.loop2",
	"Workflow.Rows.RerunFrame.Keeps.loopMem",
	"Workflow.Rows.RerunFrame.Keeps.markAvail",
	"Workflow.Rows.RerunFrame.Keeps.mk",
	"Workflow.Rows.RerunFrame.Keeps.mkPut",
	"Workflow.Rows.RerunFrame.Keeps.mono",
	"Workflow.Rows.RerunFrame.Keeps.mootAgentTask",
	"Workflow.Rows.RerunFrame.Keeps.mootAgentWait",
	"Workflow.Rows.RerunFrame.Keeps.mootOwed",
	"Workflow.Rows.RerunFrame.Keeps.owe",
	"Workflow.Rows.RerunFrame.Keeps.range",
	"Workflow.Rows.RerunFrame.Keeps.refl",
	"Workflow.Rows.RerunFrame.Keeps.remember",
	"Workflow.Rows.RerunFrame.Keeps.rememberHeld",
	"Workflow.Rows.RerunFrame.Keeps.removeAgentWait",
	"Workflow.Rows.RerunFrame.Keeps.same",
	"Workflow.Rows.RerunFrame.Keeps.tellEnded",
	"Workflow.Rows.RerunFrame.Keeps.trans",
	"Workflow.Rows.RerunFrame.NoStart.append",
	"Workflow.Rows.RerunFrame.NoStart.loop",
	"Workflow.Rows.RerunFrame.NoStart.nil",
	"Workflow.Rows.RerunFrame.NoStart.single",
	"Workflow.Rows.RerunFrame.Ok.fresh",
	"Workflow.Rows.RerunFrame.Ok.ids",
	"Workflow.Rows.RerunFrame.Ok.keeps",
	"Workflow.Rows.RerunFrame.Ok.keepsC",
	"Workflow.Rows.RerunFrame.Ok.len",
	"Workflow.Rows.RerunFrame.Ok.limit",
	"Workflow.Rows.RerunFrame.Ok.nodup",
	"Workflow.Rows.RerunFrame.Ok.out",
	"Workflow.Rows.RerunFrame.Ok.put",
	"Workflow.Rows.RerunFrame.Ok.putCount",
	"Workflow.Rows.RerunFrame.Ok.reset",
	"Workflow.Rows.RerunFrame.Ok.task",
	"Workflow.Rows.RerunFrame.Ok.write",
	"Workflow.Rows.RerunFrame.Others.closeOwed",
	"Workflow.Rows.RerunFrame.Others.emit",
	"Workflow.Rows.RerunFrame.Others.forget",
	"Workflow.Rows.RerunFrame.Others.ite",
	"Workflow.Rows.RerunFrame.Others.loop",
	"Workflow.Rows.RerunFrame.Others.loop2",
	"Workflow.Rows.RerunFrame.Others.mk",
	"Workflow.Rows.RerunFrame.Others.mkPut",
	"Workflow.Rows.RerunFrame.Others.mootAgentTask",
	"Workflow.Rows.RerunFrame.Others.mootAgentWait",
	"Workflow.Rows.RerunFrame.Others.mootOwed",
	"Workflow.Rows.RerunFrame.Others.owe",
	"Workflow.Rows.RerunFrame.Others.range",
	"Workflow.Rows.RerunFrame.Others.refl",
	"Workflow.Rows.RerunFrame.Others.remember",
	"Workflow.Rows.RerunFrame.Others.rememberHeld",
	"Workflow.Rows.RerunFrame.Others.removeAgentWait",
	"Workflow.Rows.RerunFrame.Others.same",
	"Workflow.Rows.RerunFrame.Others.tellEnded",
	"Workflow.Rows.RerunFrame.Others.trans",
	"Workflow.Rows.RerunFrame.Others.withEffects",
	"Workflow.Rows.RerunFrame.OthersE.ite",
	"Workflow.Rows.RerunFrame.OthersE.mk",
	"Workflow.Rows.RerunFrame.OthersE.mkPut",
	"Workflow.Rows.RerunFrame.OthersE.refl",
	"Workflow.Rows.RerunFrame.OthersE.same",
	"Workflow.Rows.RerunFrame.OthersE.trans",
	"Workflow.Rows.RerunFrame.Pre.fresh",
	"Workflow.Rows.RerunFrame.Pre.keeps",
	"Workflow.Rows.RerunFrame.Pre.len",
	"Workflow.Rows.RerunFrame.Pre.limit",
	"Workflow.Rows.RerunFrame.Pre.ok",
	"Workflow.Rows.RerunFrame.Pre.view",
	"Workflow.Rows.RerunFrame.PreE.good",
	"Workflow.Rows.RerunFrame.PreE.keeps",
	"Workflow.Rows.RerunFrame.StartOf.of_view",
	"Workflow.Rows.RerunFrame.StepS.refl",
	"Workflow.Rows.RerunFrame.StepS.trans",
	"Workflow.Rows.RerunFrame.TrackE.frame",
	"Workflow.Rows.RerunFrame.TrackE.othersE",
	"Workflow.Rows.RerunFrame.TrackE.same",
	"Workflow.Rows.RerunFrame.TrackE.trackS",
	"Workflow.Rows.RerunFrame.TrackS.others",
	"Workflow.Rows.RerunFrame.agentAvailable_keeps",
	"Workflow.Rows.RerunFrame.agentAvailable_ok",
	"Workflow.Rows.RerunFrame.agentWaitsWithdrawn_ok",
	"Workflow.Rows.RerunFrame.and_ite",
	"Workflow.Rows.RerunFrame.approveAttestation_keeps",
	"Workflow.Rows.RerunFrame.approveAttestation_others",
	"Workflow.Rows.RerunFrame.avail_pass",
	"Workflow.Rows.RerunFrame.awaitAgent_ok",
	"Workflow.Rows.RerunFrame.awaitAgent_tail_ok",
	"Workflow.Rows.RerunFrame.awaitChildren_keeps",
	"Workflow.Rows.RerunFrame.countRound_at",
	"Workflow.Rows.RerunFrame.countRound_id",
	"Workflow.Rows.RerunFrame.countRound_quiet",
	"Workflow.Rows.RerunFrame.countRound_reruns",
	"Workflow.Rows.RerunFrame.countRound_view",
	"Workflow.Rows.RerunFrame.count_kept",
	"Workflow.Rows.RerunFrame.delivered_ok",
	"Workflow.Rows.RerunFrame.endOpenRuns_keeps",
	"Workflow.Rows.RerunFrame.endOpenRuns_others",
	"Workflow.Rows.RerunFrame.endOverRuns_keeps",
	"Workflow.Rows.RerunFrame.enterReady_keeps",
	"Workflow.Rows.RerunFrame.enter_keeps",
	"Workflow.Rows.RerunFrame.enter_others",
	"Workflow.Rows.RerunFrame.enter_put",
	"Workflow.Rows.RerunFrame.enter_put_keeps",
	"Workflow.Rows.RerunFrame.enter_put_ok",
	"Workflow.Rows.RerunFrame.enter_put_others",
	"Workflow.Rows.RerunFrame.failed_mark",
	"Workflow.Rows.RerunFrame.finishAttested_keeps",
	"Workflow.Rows.RerunFrame.finishAttested_others",
	"Workflow.Rows.RerunFrame.finishPass_keeps",
	"Workflow.Rows.RerunFrame.finishPass_others",
	"Workflow.Rows.RerunFrame.finishRounds_keeps",
	"Workflow.Rows.RerunFrame.finishRounds_others",
	"Workflow.Rows.RerunFrame.forIn_last",
	"Workflow.Rows.RerunFrame.found_get",
	"Workflow.Rows.RerunFrame.fresh_mark",
	"Workflow.Rows.RerunFrame.getD_mem",
	"Workflow.Rows.RerunFrame.getD_of_mem",
	"Workflow.Rows.RerunFrame.good_dite",
	"Workflow.Rows.RerunFrame.good_emit",
	"Workflow.Rows.RerunFrame.good_lateReview",
	"Workflow.Rows.RerunFrame.good_mergerCompleted",
	"Workflow.Rows.RerunFrame.good_mk",
	"Workflow.Rows.RerunFrame.good_mkite",
	"Workflow.Rows.RerunFrame.good_moveOn",
	"Workflow.Rows.RerunFrame.good_returnWork",
	"Workflow.Rows.RerunFrame.good_settleRound",
	"Workflow.Rows.RerunFrame.good_tellPR",
	"Workflow.Rows.RerunFrame.headFailed_not",
	"Workflow.Rows.RerunFrame.headFailed_ok",
	"Workflow.Rows.RerunFrame.holdRetro_keeps",
	"Workflow.Rows.RerunFrame.holdsStart_keeps",
	"Workflow.Rows.RerunFrame.implementationInputs_mem",
	"Workflow.Rows.RerunFrame.inputRest_ok",
	"Workflow.Rows.RerunFrame.inputRest_othersE",
	"Workflow.Rows.RerunFrame.int64_not_le_zero",
	"Workflow.Rows.RerunFrame.ite_app",
	"Workflow.Rows.RerunFrame.ite_app2",
	"Workflow.Rows.RerunFrame.ite_app3",
	"Workflow.Rows.RerunFrame.joinCarried_keeps",
	"Workflow.Rows.RerunFrame.keepAttestations_keeps",
	"Workflow.Rows.RerunFrame.keepAttestations_others",
	"Workflow.Rows.RerunFrame.keepAttestations_othersE",
	"Workflow.Rows.RerunFrame.lastFrom_some",
	"Workflow.Rows.RerunFrame.lastImplementation_default",
	"Workflow.Rows.RerunFrame.mark_ok",
	"Workflow.Rows.RerunFrame.mem_set_or",
	"Workflow.Rows.RerunFrame.mergeAttested_keeps",
	"Workflow.Rows.RerunFrame.mergeAttested_others",
	"Workflow.Rows.RerunFrame.mergerCompleted_keeps",
	"Workflow.Rows.RerunFrame.mergerCompleted_others",
	"Workflow.Rows.RerunFrame.moveOn_ok",
	"Workflow.Rows.RerunFrame.okInit",
	"Workflow.Rows.RerunFrame.okOut_dite",
	"Workflow.Rows.RerunFrame.okOut_mk",
	"Workflow.Rows.RerunFrame.okOut_noEffects",
	"Workflow.Rows.RerunFrame.okOut_pair",
	"Workflow.Rows.RerunFrame.okOut_same",
	"Workflow.Rows.RerunFrame.okq",
	"Workflow.Rows.RerunFrame.oweFailedFrom_eq",
	"Workflow.Rows.RerunFrame.oweFreshFrom_eq",
	"Workflow.Rows.RerunFrame.passAttested_keeps",
	"Workflow.Rows.RerunFrame.passAttested_others",
	"Workflow.Rows.RerunFrame.preE_dite",
	"Workflow.Rows.RerunFrame.preE_emit",
	"Workflow.Rows.RerunFrame.preE_keepAttestations",
	"Workflow.Rows.RerunFrame.preE_mk",
	"Workflow.Rows.RerunFrame.preE_mkite",
	"Workflow.Rows.RerunFrame.pre_init",
	"Workflow.Rows.RerunFrame.pullRequestEvent_ok",
	"Workflow.Rows.RerunFrame.putTask_getD",
	"Workflow.Rows.RerunFrame.putTask_ids",
	"Workflow.Rows.RerunFrame.put_index",
	"Workflow.Rows.RerunFrame.queueAttestationRead_keeps",
	"Workflow.Rows.RerunFrame.queueAttestationRead_others",
	"Workflow.Rows.RerunFrame.quietK",
	"Workflow.Rows.RerunFrame.recordDefect_keeps",
	"Workflow.Rows.RerunFrame.recordDefect_others",
	"Workflow.Rows.RerunFrame.refuseSpent_ok",
	"Workflow.Rows.RerunFrame.refuse_ok",
	"Workflow.Rows.RerunFrame.rejectedAttestation_keeps",
	"Workflow.Rows.RerunFrame.rejectedAttestation_others",
	"Workflow.Rows.RerunFrame.rejectedAttestation_tasks",
	"Workflow.Rows.RerunFrame.rejoinAttester_ok",
	"Workflow.Rows.RerunFrame.releaseHeldRetro_keeps",
	"Workflow.Rows.RerunFrame.repeatHeadFailed_ok",
	"Workflow.Rows.RerunFrame.report_ok",
	"Workflow.Rows.RerunFrame.rerunTail_ok",
	"Workflow.Rows.RerunFrame.rerunTells_fresh",
	"Workflow.Rows.RerunFrame.rerunTells_quiet",
	"Workflow.Rows.RerunFrame.rerun_frame",
	"Workflow.Rows.RerunFrame.ret_inv",
	"Workflow.Rows.RerunFrame.returnAttested_ok",
	"Workflow.Rows.RerunFrame.returnInput_eq",
	"Workflow.Rows.RerunFrame.returnInput_ok",
	"Workflow.Rows.RerunFrame.returnInputs_ok",
	"Workflow.Rows.RerunFrame.returnWork_ok",
	"Workflow.Rows.RerunFrame.self_index",
	"Workflow.Rows.RerunFrame.servesNoRun_ok",
	"Workflow.Rows.RerunFrame.setAgentWaitFailure_keeps",
	"Workflow.Rows.RerunFrame.setAgentWaitFailure_others",
	"Workflow.Rows.RerunFrame.setAgentWaitFailure_tasks'",
	"Workflow.Rows.RerunFrame.setAgentWaitFresh_keeps",
	"Workflow.Rows.RerunFrame.setAgentWaitFresh_others",
	"Workflow.Rows.RerunFrame.setChildrenWaitFresh_keeps",
	"Workflow.Rows.RerunFrame.setChildrenWaitFresh_others",
	"Workflow.Rows.RerunFrame.settleAttestations_ok",
	"Workflow.Rows.RerunFrame.settleRound_ok",
	"Workflow.Rows.RerunFrame.settleStart_ok",
	"Workflow.Rows.RerunFrame.settleStep_ok",
	"Workflow.Rows.RerunFrame.settle_ok",
	"Workflow.Rows.RerunFrame.spend_keeps",
	"Workflow.Rows.RerunFrame.spend_others",
	"Workflow.Rows.RerunFrame.spend_tasks",
	"Workflow.Rows.RerunFrame.standing_reviewing",
	"Workflow.Rows.RerunFrame.step_ok",
	"Workflow.Rows.RerunFrame.tail_close",
	"Workflow.Rows.RerunFrame.takeMerge_keeps",
	"Workflow.Rows.RerunFrame.taskIndex_lt_of_mem",
	"Workflow.Rows.RerunFrame.taskIndex_lt_or_nil",
	"Workflow.Rows.RerunFrame.taskIndex_nodup",
	"Workflow.Rows.RerunFrame.tellInputHead_keeps",
	"Workflow.Rows.RerunFrame.tellInputHead_others",
	"Workflow.Rows.RerunFrame.tellInputHead_tasks",
	"Workflow.Rows.RerunFrame.tellLateReview_keeps",
	"Workflow.Rows.RerunFrame.tellLateReview_others",
	"Workflow.Rows.RerunFrame.tellPullRequestAtAnotherHead_keeps",
	"Workflow.Rows.RerunFrame.tellPullRequestAtAnotherHead_others",
	"Workflow.Rows.RerunFrame.tellStuckMergeState_keeps",
	"Workflow.Rows.RerunFrame.tellStuckMergeState_others",
	"Workflow.Rows.RerunFrame.trackE_init",
	"Workflow.Rows.RerunFrame.trackS_init",
	"Workflow.Rows.RerunFrame.val_done",
	"Workflow.Rows.RerunFrame.val_yield",
	"Workflow.Rows.RerunFrame.waitAgent_keeps",
	"Workflow.Rows.RerunFrame.waitAttestation_keeps",
	"Workflow.Rows.RerunFrame.waitAttestation_others",
	"Workflow.Rows.RerunFrame.waitAttestation_othersE")

func TestLean_Rows_RerunFrame_Count_view(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Count.view")
}

func TestLean_Rows_RerunFrame_Good_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Good.keeps")
}

func TestLean_Rows_RerunFrame_Keeps_closeOwed(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.closeOwed")
}

func TestLean_Rows_RerunFrame_Keeps_emit(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.emit")
}

func TestLean_Rows_RerunFrame_Keeps_forget(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.forget")
}

func TestLean_Rows_RerunFrame_Keeps_getD_at(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.getD_at")
}

func TestLean_Rows_RerunFrame_Keeps_getD_id(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.getD_id")
}

func TestLean_Rows_RerunFrame_Keeps_getD_reruns(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.getD_reruns")
}

func TestLean_Rows_RerunFrame_Keeps_hv(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.hv")
}

func TestLean_Rows_RerunFrame_Keeps_ids(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.ids")
}

func TestLean_Rows_RerunFrame_Keeps_index(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.index")
}

func TestLean_Rows_RerunFrame_Keeps_ite(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.ite")
}

func TestLean_Rows_RerunFrame_Keeps_loop(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.loop")
}

func TestLean_Rows_RerunFrame_Keeps_loop2(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.loop2")
}

func TestLean_Rows_RerunFrame_Keeps_loopMem(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.loopMem")
}

func TestLean_Rows_RerunFrame_Keeps_markAvail(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.markAvail")
}

func TestLean_Rows_RerunFrame_Keeps_mk(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.mk")
}

func TestLean_Rows_RerunFrame_Keeps_mkPut(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.mkPut")
}

func TestLean_Rows_RerunFrame_Keeps_mono(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.mono")
}

func TestLean_Rows_RerunFrame_Keeps_mootAgentTask(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.mootAgentTask")
}

func TestLean_Rows_RerunFrame_Keeps_mootAgentWait(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.mootAgentWait")
}

func TestLean_Rows_RerunFrame_Keeps_mootOwed(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.mootOwed")
}

func TestLean_Rows_RerunFrame_Keeps_owe(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.owe")
}

func TestLean_Rows_RerunFrame_Keeps_range(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.range")
}

func TestLean_Rows_RerunFrame_Keeps_refl(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.refl")
}

func TestLean_Rows_RerunFrame_Keeps_remember(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.remember")
}

func TestLean_Rows_RerunFrame_Keeps_rememberHeld(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.rememberHeld")
}

func TestLean_Rows_RerunFrame_Keeps_removeAgentWait(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.removeAgentWait")
}

func TestLean_Rows_RerunFrame_Keeps_same(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.same")
}

func TestLean_Rows_RerunFrame_Keeps_tellEnded(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.tellEnded")
}

func TestLean_Rows_RerunFrame_Keeps_trans(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Keeps.trans")
}

func TestLean_Rows_RerunFrame_NoStart_append(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.NoStart.append")
}

func TestLean_Rows_RerunFrame_NoStart_loop(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.NoStart.loop")
}

func TestLean_Rows_RerunFrame_NoStart_nil(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.NoStart.nil")
}

func TestLean_Rows_RerunFrame_NoStart_single(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.NoStart.single")
}

func TestLean_Rows_RerunFrame_Ok_fresh(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Ok.fresh")
}

func TestLean_Rows_RerunFrame_Ok_ids(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Ok.ids")
}

func TestLean_Rows_RerunFrame_Ok_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Ok.keeps")
}

func TestLean_Rows_RerunFrame_Ok_keepsC(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Ok.keepsC")
}

func TestLean_Rows_RerunFrame_Ok_len(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Ok.len")
}

func TestLean_Rows_RerunFrame_Ok_limit(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Ok.limit")
}

func TestLean_Rows_RerunFrame_Ok_nodup(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Ok.nodup")
}

func TestLean_Rows_RerunFrame_Ok_out(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Ok.out")
}

func TestLean_Rows_RerunFrame_Ok_put(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Ok.put")
}

func TestLean_Rows_RerunFrame_Ok_putCount(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Ok.putCount")
}

func TestLean_Rows_RerunFrame_Ok_reset(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Ok.reset")
}

func TestLean_Rows_RerunFrame_Ok_task(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Ok.task")
}

func TestLean_Rows_RerunFrame_Ok_write(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Ok.write")
}

func TestLean_Rows_RerunFrame_OthersE_ite(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.OthersE.ite")
}

func TestLean_Rows_RerunFrame_OthersE_mk(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.OthersE.mk")
}

func TestLean_Rows_RerunFrame_OthersE_mkPut(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.OthersE.mkPut")
}

func TestLean_Rows_RerunFrame_OthersE_refl(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.OthersE.refl")
}

func TestLean_Rows_RerunFrame_OthersE_same(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.OthersE.same")
}

func TestLean_Rows_RerunFrame_OthersE_trans(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.OthersE.trans")
}

func TestLean_Rows_RerunFrame_Others_closeOwed(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Others.closeOwed")
}

func TestLean_Rows_RerunFrame_Others_emit(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Others.emit")
}

func TestLean_Rows_RerunFrame_Others_forget(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Others.forget")
}

func TestLean_Rows_RerunFrame_Others_ite(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Others.ite")
}

func TestLean_Rows_RerunFrame_Others_loop(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Others.loop")
}

func TestLean_Rows_RerunFrame_Others_loop2(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Others.loop2")
}

func TestLean_Rows_RerunFrame_Others_mk(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Others.mk")
}

func TestLean_Rows_RerunFrame_Others_mkPut(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Others.mkPut")
}

func TestLean_Rows_RerunFrame_Others_mootAgentTask(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Others.mootAgentTask")
}

func TestLean_Rows_RerunFrame_Others_mootAgentWait(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Others.mootAgentWait")
}

func TestLean_Rows_RerunFrame_Others_mootOwed(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Others.mootOwed")
}

func TestLean_Rows_RerunFrame_Others_owe(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Others.owe")
}

func TestLean_Rows_RerunFrame_Others_range(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Others.range")
}

func TestLean_Rows_RerunFrame_Others_refl(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Others.refl")
}

func TestLean_Rows_RerunFrame_Others_remember(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Others.remember")
}

func TestLean_Rows_RerunFrame_Others_rememberHeld(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Others.rememberHeld")
}

func TestLean_Rows_RerunFrame_Others_removeAgentWait(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Others.removeAgentWait")
}

func TestLean_Rows_RerunFrame_Others_same(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Others.same")
}

func TestLean_Rows_RerunFrame_Others_tellEnded(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Others.tellEnded")
}

func TestLean_Rows_RerunFrame_Others_trans(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Others.trans")
}

func TestLean_Rows_RerunFrame_Others_withEffects(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Others.withEffects")
}

func TestLean_Rows_RerunFrame_PreE_good(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.PreE.good")
}

func TestLean_Rows_RerunFrame_PreE_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.PreE.keeps")
}

func TestLean_Rows_RerunFrame_Pre_fresh(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Pre.fresh")
}

func TestLean_Rows_RerunFrame_Pre_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Pre.keeps")
}

func TestLean_Rows_RerunFrame_Pre_len(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Pre.len")
}

func TestLean_Rows_RerunFrame_Pre_limit(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Pre.limit")
}

func TestLean_Rows_RerunFrame_Pre_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Pre.ok")
}

func TestLean_Rows_RerunFrame_Pre_view(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.Pre.view")
}

func TestLean_Rows_RerunFrame_StartOf_of_view(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.StartOf.of_view")
}

func TestLean_Rows_RerunFrame_StepS_refl(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.StepS.refl")
}

func TestLean_Rows_RerunFrame_StepS_trans(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.StepS.trans")
}

func TestLean_Rows_RerunFrame_TrackE_frame(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.TrackE.frame")
}

func TestLean_Rows_RerunFrame_TrackE_othersE(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.TrackE.othersE")
}

func TestLean_Rows_RerunFrame_TrackE_same(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.TrackE.same")
}

func TestLean_Rows_RerunFrame_TrackE_trackS(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.TrackE.trackS")
}

func TestLean_Rows_RerunFrame_TrackS_others(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.TrackS.others")
}

func TestLean_Rows_RerunFrame_agentAvailable_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.agentAvailable_keeps")
}

func TestLean_Rows_RerunFrame_agentAvailable_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.agentAvailable_ok")
}

func TestLean_Rows_RerunFrame_agentWaitsWithdrawn_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.agentWaitsWithdrawn_ok")
}

func TestLean_Rows_RerunFrame_and_ite(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.and_ite")
}

func TestLean_Rows_RerunFrame_approveAttestation_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.approveAttestation_keeps")
}

func TestLean_Rows_RerunFrame_approveAttestation_others(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.approveAttestation_others")
}

func TestLean_Rows_RerunFrame_avail_pass(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.avail_pass")
}

func TestLean_Rows_RerunFrame_awaitAgent_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.awaitAgent_ok")
}

func TestLean_Rows_RerunFrame_awaitAgent_tail_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.awaitAgent_tail_ok")
}

func TestLean_Rows_RerunFrame_awaitChildren_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.awaitChildren_keeps")
}

func TestLean_Rows_RerunFrame_countRound_at(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.countRound_at")
}

func TestLean_Rows_RerunFrame_countRound_id(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.countRound_id")
}

func TestLean_Rows_RerunFrame_countRound_quiet(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.countRound_quiet")
}

func TestLean_Rows_RerunFrame_countRound_reruns(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.countRound_reruns")
}

func TestLean_Rows_RerunFrame_countRound_view(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.countRound_view")
}

func TestLean_Rows_RerunFrame_count_kept(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.count_kept")
}

func TestLean_Rows_RerunFrame_delivered_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.delivered_ok")
}

func TestLean_Rows_RerunFrame_endOpenRuns_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.endOpenRuns_keeps")
}

func TestLean_Rows_RerunFrame_endOpenRuns_others(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.endOpenRuns_others")
}

func TestLean_Rows_RerunFrame_endOverRuns_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.endOverRuns_keeps")
}

func TestLean_Rows_RerunFrame_enterReady_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.enterReady_keeps")
}

func TestLean_Rows_RerunFrame_enter_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.enter_keeps")
}

func TestLean_Rows_RerunFrame_enter_others(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.enter_others")
}

func TestLean_Rows_RerunFrame_enter_put(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.enter_put")
}

func TestLean_Rows_RerunFrame_enter_put_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.enter_put_keeps")
}

func TestLean_Rows_RerunFrame_enter_put_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.enter_put_ok")
}

func TestLean_Rows_RerunFrame_enter_put_others(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.enter_put_others")
}

func TestLean_Rows_RerunFrame_failed_mark(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.failed_mark")
}

func TestLean_Rows_RerunFrame_finishAttested_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.finishAttested_keeps")
}

func TestLean_Rows_RerunFrame_finishAttested_others(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.finishAttested_others")
}

func TestLean_Rows_RerunFrame_finishPass_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.finishPass_keeps")
}

func TestLean_Rows_RerunFrame_finishPass_others(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.finishPass_others")
}

func TestLean_Rows_RerunFrame_finishRounds_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.finishRounds_keeps")
}

func TestLean_Rows_RerunFrame_finishRounds_others(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.finishRounds_others")
}

func TestLean_Rows_RerunFrame_forIn_last(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.forIn_last")
}

func TestLean_Rows_RerunFrame_found_get(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.found_get")
}

func TestLean_Rows_RerunFrame_fresh_mark(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.fresh_mark")
}

func TestLean_Rows_RerunFrame_getD_mem(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.getD_mem")
}

func TestLean_Rows_RerunFrame_getD_of_mem(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.getD_of_mem")
}

func TestLean_Rows_RerunFrame_good_dite(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.good_dite")
}

func TestLean_Rows_RerunFrame_good_emit(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.good_emit")
}

func TestLean_Rows_RerunFrame_good_lateReview(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.good_lateReview")
}

func TestLean_Rows_RerunFrame_good_mergerCompleted(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.good_mergerCompleted")
}

func TestLean_Rows_RerunFrame_good_mk(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.good_mk")
}

func TestLean_Rows_RerunFrame_good_mkite(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.good_mkite")
}

func TestLean_Rows_RerunFrame_good_moveOn(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.good_moveOn")
}

func TestLean_Rows_RerunFrame_good_returnWork(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.good_returnWork")
}

func TestLean_Rows_RerunFrame_good_settleRound(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.good_settleRound")
}

func TestLean_Rows_RerunFrame_good_tellPR(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.good_tellPR")
}

func TestLean_Rows_RerunFrame_headFailed_not(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.headFailed_not")
}

func TestLean_Rows_RerunFrame_headFailed_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.headFailed_ok")
}

func TestLean_Rows_RerunFrame_holdRetro_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.holdRetro_keeps")
}

func TestLean_Rows_RerunFrame_holdsStart_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.holdsStart_keeps")
}

func TestLean_Rows_RerunFrame_implementationInputs_mem(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.implementationInputs_mem")
}

func TestLean_Rows_RerunFrame_inputRest_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.inputRest_ok")
}

func TestLean_Rows_RerunFrame_inputRest_othersE(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.inputRest_othersE")
}

func TestLean_Rows_RerunFrame_int64_not_le_zero(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.int64_not_le_zero")
}

func TestLean_Rows_RerunFrame_ite_app(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.ite_app")
}

func TestLean_Rows_RerunFrame_ite_app2(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.ite_app2")
}

func TestLean_Rows_RerunFrame_ite_app3(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.ite_app3")
}

func TestLean_Rows_RerunFrame_joinCarried_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.joinCarried_keeps")
}

func TestLean_Rows_RerunFrame_keepAttestations_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.keepAttestations_keeps")
}

func TestLean_Rows_RerunFrame_keepAttestations_others(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.keepAttestations_others")
}

func TestLean_Rows_RerunFrame_keepAttestations_othersE(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.keepAttestations_othersE")
}

func TestLean_Rows_RerunFrame_lastFrom_some(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.lastFrom_some")
}

func TestLean_Rows_RerunFrame_lastImplementation_default(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.lastImplementation_default")
}

func TestLean_Rows_RerunFrame_mark_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.mark_ok")
}

func TestLean_Rows_RerunFrame_mem_set_or(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.mem_set_or")
}

func TestLean_Rows_RerunFrame_mergeAttested_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.mergeAttested_keeps")
}

func TestLean_Rows_RerunFrame_mergeAttested_others(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.mergeAttested_others")
}

func TestLean_Rows_RerunFrame_mergerCompleted_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.mergerCompleted_keeps")
}

func TestLean_Rows_RerunFrame_mergerCompleted_others(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.mergerCompleted_others")
}

func TestLean_Rows_RerunFrame_moveOn_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.moveOn_ok")
}

func TestLean_Rows_RerunFrame_okInit(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.okInit")
}

func TestLean_Rows_RerunFrame_okOut_dite(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.okOut_dite")
}

func TestLean_Rows_RerunFrame_okOut_mk(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.okOut_mk")
}

func TestLean_Rows_RerunFrame_okOut_noEffects(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.okOut_noEffects")
}

func TestLean_Rows_RerunFrame_okOut_pair(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.okOut_pair")
}

func TestLean_Rows_RerunFrame_okOut_same(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.okOut_same")
}

func TestLean_Rows_RerunFrame_okq(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.okq")
}

func TestLean_Rows_RerunFrame_oweFailedFrom_eq(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.oweFailedFrom_eq")
}

func TestLean_Rows_RerunFrame_oweFreshFrom_eq(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.oweFreshFrom_eq")
}

func TestLean_Rows_RerunFrame_passAttested_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.passAttested_keeps")
}

func TestLean_Rows_RerunFrame_passAttested_others(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.passAttested_others")
}

func TestLean_Rows_RerunFrame_preE_dite(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.preE_dite")
}

func TestLean_Rows_RerunFrame_preE_emit(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.preE_emit")
}

func TestLean_Rows_RerunFrame_preE_keepAttestations(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.preE_keepAttestations")
}

func TestLean_Rows_RerunFrame_preE_mk(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.preE_mk")
}

func TestLean_Rows_RerunFrame_preE_mkite(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.preE_mkite")
}

func TestLean_Rows_RerunFrame_pre_init(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.pre_init")
}

func TestLean_Rows_RerunFrame_pullRequestEvent_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.pullRequestEvent_ok")
}

func TestLean_Rows_RerunFrame_putTask_getD(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.putTask_getD")
}

func TestLean_Rows_RerunFrame_putTask_ids(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.putTask_ids")
}

func TestLean_Rows_RerunFrame_put_index(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.put_index")
}

func TestLean_Rows_RerunFrame_queueAttestationRead_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.queueAttestationRead_keeps")
}

func TestLean_Rows_RerunFrame_queueAttestationRead_others(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.queueAttestationRead_others")
}

func TestLean_Rows_RerunFrame_quietK(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.quietK")
}

func TestLean_Rows_RerunFrame_recordDefect_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.recordDefect_keeps")
}

func TestLean_Rows_RerunFrame_recordDefect_others(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.recordDefect_others")
}

func TestLean_Rows_RerunFrame_refuseSpent_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.refuseSpent_ok")
}

func TestLean_Rows_RerunFrame_refuse_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.refuse_ok")
}

func TestLean_Rows_RerunFrame_rejectedAttestation_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.rejectedAttestation_keeps")
}

func TestLean_Rows_RerunFrame_rejectedAttestation_others(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.rejectedAttestation_others")
}

func TestLean_Rows_RerunFrame_rejectedAttestation_tasks(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.rejectedAttestation_tasks")
}

func TestLean_Rows_RerunFrame_rejoinAttester_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.rejoinAttester_ok")
}

func TestLean_Rows_RerunFrame_releaseHeldRetro_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.releaseHeldRetro_keeps")
}

func TestLean_Rows_RerunFrame_repeatHeadFailed_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.repeatHeadFailed_ok")
}

func TestLean_Rows_RerunFrame_report_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.report_ok")
}

func TestLean_Rows_RerunFrame_rerunTail_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.rerunTail_ok")
}

func TestLean_Rows_RerunFrame_rerunTells_fresh(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.rerunTells_fresh")
}

func TestLean_Rows_RerunFrame_rerunTells_quiet(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.rerunTells_quiet")
}

func TestLean_Rows_RerunFrame_rerun_frame(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.rerun_frame")
}

func TestLean_Rows_RerunFrame_ret_inv(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.ret_inv")
}

func TestLean_Rows_RerunFrame_returnAttested_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.returnAttested_ok")
}

func TestLean_Rows_RerunFrame_returnInput_eq(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.returnInput_eq")
}

func TestLean_Rows_RerunFrame_returnInput_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.returnInput_ok")
}

func TestLean_Rows_RerunFrame_returnInputs_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.returnInputs_ok")
}

func TestLean_Rows_RerunFrame_returnWork_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.returnWork_ok")
}

func TestLean_Rows_RerunFrame_self_index(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.self_index")
}

func TestLean_Rows_RerunFrame_servesNoRun_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.servesNoRun_ok")
}

func TestLean_Rows_RerunFrame_setAgentWaitFailure_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.setAgentWaitFailure_keeps")
}

func TestLean_Rows_RerunFrame_setAgentWaitFailure_others(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.setAgentWaitFailure_others")
}

func TestLean_Rows_RerunFrame_setAgentWaitFailure_tasks_prime(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.setAgentWaitFailure_tasks'")
}

func TestLean_Rows_RerunFrame_setAgentWaitFresh_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.setAgentWaitFresh_keeps")
}

func TestLean_Rows_RerunFrame_setAgentWaitFresh_others(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.setAgentWaitFresh_others")
}

func TestLean_Rows_RerunFrame_setChildrenWaitFresh_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.setChildrenWaitFresh_keeps")
}

func TestLean_Rows_RerunFrame_setChildrenWaitFresh_others(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.setChildrenWaitFresh_others")
}

func TestLean_Rows_RerunFrame_settleAttestations_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.settleAttestations_ok")
}

func TestLean_Rows_RerunFrame_settleRound_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.settleRound_ok")
}

func TestLean_Rows_RerunFrame_settleStart_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.settleStart_ok")
}

func TestLean_Rows_RerunFrame_settleStep_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.settleStep_ok")
}

func TestLean_Rows_RerunFrame_settle_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.settle_ok")
}

func TestLean_Rows_RerunFrame_spend_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.spend_keeps")
}

func TestLean_Rows_RerunFrame_spend_others(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.spend_others")
}

func TestLean_Rows_RerunFrame_spend_tasks(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.spend_tasks")
}

func TestLean_Rows_RerunFrame_standing_reviewing(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.standing_reviewing")
}

func TestLean_Rows_RerunFrame_step_ok(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.step_ok")
}

func TestLean_Rows_RerunFrame_tail_close(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.tail_close")
}

func TestLean_Rows_RerunFrame_takeMerge_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.takeMerge_keeps")
}

func TestLean_Rows_RerunFrame_taskIndex_lt_of_mem(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.taskIndex_lt_of_mem")
}

func TestLean_Rows_RerunFrame_taskIndex_lt_or_nil(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.taskIndex_lt_or_nil")
}

func TestLean_Rows_RerunFrame_taskIndex_nodup(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.taskIndex_nodup")
}

func TestLean_Rows_RerunFrame_tellInputHead_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.tellInputHead_keeps")
}

func TestLean_Rows_RerunFrame_tellInputHead_others(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.tellInputHead_others")
}

func TestLean_Rows_RerunFrame_tellInputHead_tasks(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.tellInputHead_tasks")
}

func TestLean_Rows_RerunFrame_tellLateReview_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.tellLateReview_keeps")
}

func TestLean_Rows_RerunFrame_tellLateReview_others(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.tellLateReview_others")
}

func TestLean_Rows_RerunFrame_tellPullRequestAtAnotherHead_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.tellPullRequestAtAnotherHead_keeps")
}

func TestLean_Rows_RerunFrame_tellPullRequestAtAnotherHead_others(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.tellPullRequestAtAnotherHead_others")
}

func TestLean_Rows_RerunFrame_tellStuckMergeState_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.tellStuckMergeState_keeps")
}

func TestLean_Rows_RerunFrame_tellStuckMergeState_others(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.tellStuckMergeState_others")
}

func TestLean_Rows_RerunFrame_trackE_init(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.trackE_init")
}

func TestLean_Rows_RerunFrame_trackS_init(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.trackS_init")
}

func TestLean_Rows_RerunFrame_val_done(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.val_done")
}

func TestLean_Rows_RerunFrame_val_yield(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.val_yield")
}

func TestLean_Rows_RerunFrame_waitAgent_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.waitAgent_keeps")
}

func TestLean_Rows_RerunFrame_waitAttestation_keeps(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.waitAttestation_keeps")
}

func TestLean_Rows_RerunFrame_waitAttestation_others(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.waitAttestation_others")
}

func TestLean_Rows_RerunFrame_waitAttestation_othersE(t *testing.T) {
	mrRowsRerunFrame.Check(t, "Workflow.Rows.RerunFrame.waitAttestation_othersE")
}

var mrC5Starts = leanlink.NewTheorems("../../lean", "Cores.Workflow.C5Starts",
	"Workflow.held_starts_need_ids_below",
	"Workflow.held_starts_need_no_wrap")

func TestLean_C5Starts_held_starts_need_ids_below(t *testing.T) {
	mrC5Starts.Check(t, "Workflow.held_starts_need_ids_below")
}

func TestLean_C5Starts_held_starts_need_no_wrap(t *testing.T) {
	mrC5Starts.Check(t, "Workflow.held_starts_need_no_wrap")
}

var mrProofs = leanlink.NewTheorems("../../lean", "Cores.Workflow.Proofs",
	"Workflow.defected_old_leaves_open_defects",
	"Workflow.movesOn_old_keeps_reruns",
	"Workflow.returnsFrom_old_keeps_reruns",
	"Workflow.returns_need_ids_below",
	"Workflow.returns_need_no_wrap",
	"Workflow.returns_old_keeps_reruns",
	"Workflow.startFrom_old_unmarked")

func TestLean_Proofs_defected_old_leaves_open_defects(t *testing.T) {
	mrProofs.Check(t, "Workflow.defected_old_leaves_open_defects")
}

func TestLean_Proofs_movesOn_old_keeps_reruns(t *testing.T) {
	mrProofs.Check(t, "Workflow.movesOn_old_keeps_reruns")
}

func TestLean_Proofs_returnsFrom_old_keeps_reruns(t *testing.T) {
	mrProofs.Check(t, "Workflow.returnsFrom_old_keeps_reruns")
}

func TestLean_Proofs_returns_need_ids_below(t *testing.T) {
	mrProofs.Check(t, "Workflow.returns_need_ids_below")
}

func TestLean_Proofs_returns_need_no_wrap(t *testing.T) {
	mrProofs.Check(t, "Workflow.returns_need_no_wrap")
}

func TestLean_Proofs_returns_old_keeps_reruns(t *testing.T) {
	mrProofs.Check(t, "Workflow.returns_old_keeps_reruns")
}

func TestLean_Proofs_startFrom_old_unmarked(t *testing.T) {
	mrProofs.Check(t, "Workflow.startFrom_old_unmarked")
}

var mrSettleAttest = leanlink.NewTheorems("../../lean", "Cores.Workflow.SettleAttest",
	"Workflow.SettleAttest.heldMove_reruns_bound",
	"Workflow.SettleAttest.movesFrom_reruns_bound",
	"Workflow.SettleAttest.rejoined_reruns_bound")

func TestLean_SettleAttest_heldMove_reruns_bound(t *testing.T) {
	mrSettleAttest.Check(t, "Workflow.SettleAttest.heldMove_reruns_bound")
}

func TestLean_SettleAttest_movesFrom_reruns_bound(t *testing.T) {
	mrSettleAttest.Check(t, "Workflow.SettleAttest.movesFrom_reruns_bound")
}

func TestLean_SettleAttest_rejoined_reruns_bound(t *testing.T) {
	mrSettleAttest.Check(t, "Workflow.SettleAttest.rejoined_reruns_bound")
}
