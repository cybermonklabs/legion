//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

// The rerun's report refused (INFRA-6532 R9, R5): a planted report without `|| rerun` in `current`, refuted by
// ValidReportAdvancesRuleSettle's RerunOutcomeWith case, with a same-state control.

var rerunReportRefused = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RerunReportRefused",
	"Workflow.Faults.RerunReportRefused.fires",
	"Workflow.Faults.RerunReportRefused.refutes",
	"Workflow.Faults.RerunReportRefused.control",
	"Workflow.Faults.RerunReportRefused.control_here",
	"Workflow.Faults.RerunReportRefused.fires_rerunning")

func TestLean_Faults_RerunReportRefused_fires(t *testing.T) {
	rerunReportRefused.Check(t, "Workflow.Faults.RerunReportRefused.fires")
}
func TestLean_Faults_RerunReportRefused_refutes(t *testing.T) {
	rerunReportRefused.Check(t, "Workflow.Faults.RerunReportRefused.refutes")
}
func TestLean_Faults_RerunReportRefused_control(t *testing.T) {
	rerunReportRefused.Check(t, "Workflow.Faults.RerunReportRefused.control")
}
func TestLean_Faults_RerunReportRefused_control_here(t *testing.T) {
	rerunReportRefused.Check(t, "Workflow.Faults.RerunReportRefused.control_here")
}
func TestLean_Faults_RerunReportRefused_fires_rerunning(t *testing.T) {
	rerunReportRefused.Check(t, "Workflow.Faults.RerunReportRefused.fires_rerunning")
}

var roundObligation = leanlink.NewTheorems("../../lean", "Cores.Workflow.RoundObligation",
	"Workflow.RoundObligation.openRound_no_round_while_waiting",
	"Workflow.RoundObligation.unanswered_eq",
	"Workflow.RoundObligation.not_unanswered",
	"Workflow.RoundObligation.endRound_round",
	"Workflow.RoundObligation.endRound_round_main",
	"Workflow.RoundObligation.pullRequestStep_round",
	"Workflow.RoundObligation.completion_round",
	"Workflow.RoundObligation.completion_settled",
	"Workflow.RoundObligation.settle_round",
	"Workflow.RoundObligation.rejoinAttester_round",
	"Workflow.RoundObligation.step_round_open_only_while_unanswered",
	"Workflow.RoundObligation.witness_completion_waits",
	"Workflow.RoundObligation.completion_clears_without_moot",
	"Workflow.RoundObligation.witness_completion_opens",
	"Workflow.RoundObligation.witness_review_waits",
	"Workflow.RoundObligation.witness_review_returns",
	"Workflow.RoundObligation.witness_running_keeps",
	"Workflow.RoundObligation.rejoin_moots_episode",
	"Workflow.RoundObligation.settle_moots_episode",
	"Workflow.RoundObligation.witness_asked_then_rejoined",
	"Workflow.RoundObligation.roundAfter_asks_no_read")

func TestLean_RoundObligation_openRound_no_round_while_waiting(t *testing.T) {
	roundObligation.Check(t, "Workflow.RoundObligation.openRound_no_round_while_waiting")
}

func TestLean_RoundObligation_unanswered_eq(t *testing.T) {
	roundObligation.Check(t, "Workflow.RoundObligation.unanswered_eq")
}

func TestLean_RoundObligation_not_unanswered(t *testing.T) {
	roundObligation.Check(t, "Workflow.RoundObligation.not_unanswered")
}

func TestLean_RoundObligation_endRound_round(t *testing.T) {
	roundObligation.Check(t, "Workflow.RoundObligation.endRound_round")
}

func TestLean_RoundObligation_endRound_round_main(t *testing.T) {
	roundObligation.Check(t, "Workflow.RoundObligation.endRound_round_main")
}

func TestLean_RoundObligation_pullRequestStep_round(t *testing.T) {
	roundObligation.Check(t, "Workflow.RoundObligation.pullRequestStep_round")
}

func TestLean_RoundObligation_completion_round(t *testing.T) {
	roundObligation.Check(t, "Workflow.RoundObligation.completion_round")
}

func TestLean_RoundObligation_completion_settled(t *testing.T) {
	roundObligation.Check(t, "Workflow.RoundObligation.completion_settled")
}

func TestLean_RoundObligation_settle_round(t *testing.T) {
	roundObligation.Check(t, "Workflow.RoundObligation.settle_round")
}

func TestLean_RoundObligation_rejoinAttester_round(t *testing.T) {
	roundObligation.Check(t, "Workflow.RoundObligation.rejoinAttester_round")
}

func TestLean_RoundObligation_step_round_open_only_while_unanswered(t *testing.T) {
	roundObligation.Check(t, "Workflow.RoundObligation.step_round_open_only_while_unanswered")
}

func TestLean_RoundObligation_witness_completion_waits(t *testing.T) {
	roundObligation.Check(t, "Workflow.RoundObligation.witness_completion_waits")
}

func TestLean_RoundObligation_completion_clears_without_moot(t *testing.T) {
	roundObligation.Check(t, "Workflow.RoundObligation.completion_clears_without_moot")
}

func TestLean_RoundObligation_witness_completion_opens(t *testing.T) {
	roundObligation.Check(t, "Workflow.RoundObligation.witness_completion_opens")
}

func TestLean_RoundObligation_witness_review_waits(t *testing.T) {
	roundObligation.Check(t, "Workflow.RoundObligation.witness_review_waits")
}

func TestLean_RoundObligation_witness_review_returns(t *testing.T) {
	roundObligation.Check(t, "Workflow.RoundObligation.witness_review_returns")
}

func TestLean_RoundObligation_witness_running_keeps(t *testing.T) {
	roundObligation.Check(t, "Workflow.RoundObligation.witness_running_keeps")
}

func TestLean_RoundObligation_rejoin_moots_episode(t *testing.T) {
	roundObligation.Check(t, "Workflow.RoundObligation.rejoin_moots_episode")
}

func TestLean_RoundObligation_settle_moots_episode(t *testing.T) {
	roundObligation.Check(t, "Workflow.RoundObligation.settle_moots_episode")
}

func TestLean_RoundObligation_witness_asked_then_rejoined(t *testing.T) {
	roundObligation.Check(t, "Workflow.RoundObligation.witness_asked_then_rejoined")
}

func TestLean_RoundObligation_roundAfter_asks_no_read(t *testing.T) {
	roundObligation.Check(t, "Workflow.RoundObligation.roundAfter_asks_no_read")
}

var roundObligationFaults = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RoundObligation",
	"Workflow.Faults.RoundObligation.control_a",
	"Workflow.Faults.RoundObligation.control_b",
	"Workflow.Faults.RoundObligation.control_completion",
	"Workflow.Faults.RoundObligation.control_pull",
	"Workflow.Faults.RoundObligation.AsksWhileWaiting.fires_a",
	"Workflow.Faults.RoundObligation.AsksWhileWaiting.refutes_a",
	"Workflow.Faults.RoundObligation.AsksWhileWaiting.control_a_here",
	"Workflow.Faults.RoundObligation.AsksWhileWaiting.fires_completion",
	"Workflow.Faults.RoundObligation.AsksWhileWaiting.refutes_completion",
	"Workflow.Faults.RoundObligation.AsksWhileWaiting.control_completion_here",
	"Workflow.Faults.RoundObligation.KeptWhileWaiting.fires_b",
	"Workflow.Faults.RoundObligation.KeptWhileWaiting.refutes_b",
	"Workflow.Faults.RoundObligation.KeptWhileWaiting.control_b_here",
	"Workflow.Faults.RoundObligation.KeptWhileWaiting.fires_pull",
	"Workflow.Faults.RoundObligation.KeptWhileWaiting.refutes_pull",
	"Workflow.Faults.RoundObligation.KeptWhileWaiting.control_pull_here",
	"Workflow.Faults.RoundObligation.KeptAfterDecision.fires_b",
	"Workflow.Faults.RoundObligation.KeptAfterDecision.refutes_b",
	"Workflow.Faults.RoundObligation.KeptAfterDecision.control_b_here",
	"Workflow.Faults.RoundObligation.KeptAfterDecision.fires_pull",
	"Workflow.Faults.RoundObligation.KeptAfterDecision.refutes_pull",
	"Workflow.Faults.RoundObligation.KeptAfterDecision.control_pull_here",
	"Workflow.Faults.RoundObligation.KeptAfterDecision.control_running_here")

func TestLean_Faults_RoundObligation_control_a(t *testing.T) {
	roundObligationFaults.Check(t, "Workflow.Faults.RoundObligation.control_a")
}

func TestLean_Faults_RoundObligation_control_b(t *testing.T) {
	roundObligationFaults.Check(t, "Workflow.Faults.RoundObligation.control_b")
}

func TestLean_Faults_RoundObligation_control_completion(t *testing.T) {
	roundObligationFaults.Check(t, "Workflow.Faults.RoundObligation.control_completion")
}

func TestLean_Faults_RoundObligation_control_pull(t *testing.T) {
	roundObligationFaults.Check(t, "Workflow.Faults.RoundObligation.control_pull")
}

func TestLean_Faults_RoundObligation_AsksWhileWaiting_fires_a(t *testing.T) {
	roundObligationFaults.Check(t, "Workflow.Faults.RoundObligation.AsksWhileWaiting.fires_a")
}

func TestLean_Faults_RoundObligation_AsksWhileWaiting_refutes_a(t *testing.T) {
	roundObligationFaults.Check(t, "Workflow.Faults.RoundObligation.AsksWhileWaiting.refutes_a")
}

func TestLean_Faults_RoundObligation_AsksWhileWaiting_control_a_here(t *testing.T) {
	roundObligationFaults.Check(t, "Workflow.Faults.RoundObligation.AsksWhileWaiting.control_a_here")
}

func TestLean_Faults_RoundObligation_AsksWhileWaiting_fires_completion(t *testing.T) {
	roundObligationFaults.Check(t, "Workflow.Faults.RoundObligation.AsksWhileWaiting.fires_completion")
}

func TestLean_Faults_RoundObligation_AsksWhileWaiting_refutes_completion(t *testing.T) {
	roundObligationFaults.Check(t, "Workflow.Faults.RoundObligation.AsksWhileWaiting.refutes_completion")
}

func TestLean_Faults_RoundObligation_AsksWhileWaiting_control_completion_here(t *testing.T) {
	roundObligationFaults.Check(t, "Workflow.Faults.RoundObligation.AsksWhileWaiting.control_completion_here")
}

func TestLean_Faults_RoundObligation_KeptWhileWaiting_fires_b(t *testing.T) {
	roundObligationFaults.Check(t, "Workflow.Faults.RoundObligation.KeptWhileWaiting.fires_b")
}

func TestLean_Faults_RoundObligation_KeptWhileWaiting_refutes_b(t *testing.T) {
	roundObligationFaults.Check(t, "Workflow.Faults.RoundObligation.KeptWhileWaiting.refutes_b")
}

func TestLean_Faults_RoundObligation_KeptWhileWaiting_control_b_here(t *testing.T) {
	roundObligationFaults.Check(t, "Workflow.Faults.RoundObligation.KeptWhileWaiting.control_b_here")
}

func TestLean_Faults_RoundObligation_KeptWhileWaiting_fires_pull(t *testing.T) {
	roundObligationFaults.Check(t, "Workflow.Faults.RoundObligation.KeptWhileWaiting.fires_pull")
}

func TestLean_Faults_RoundObligation_KeptWhileWaiting_refutes_pull(t *testing.T) {
	roundObligationFaults.Check(t, "Workflow.Faults.RoundObligation.KeptWhileWaiting.refutes_pull")
}

func TestLean_Faults_RoundObligation_KeptWhileWaiting_control_pull_here(t *testing.T) {
	roundObligationFaults.Check(t, "Workflow.Faults.RoundObligation.KeptWhileWaiting.control_pull_here")
}

func TestLean_Faults_RoundObligation_KeptAfterDecision_fires_b(t *testing.T) {
	roundObligationFaults.Check(t, "Workflow.Faults.RoundObligation.KeptAfterDecision.fires_b")
}

func TestLean_Faults_RoundObligation_KeptAfterDecision_refutes_b(t *testing.T) {
	roundObligationFaults.Check(t, "Workflow.Faults.RoundObligation.KeptAfterDecision.refutes_b")
}

func TestLean_Faults_RoundObligation_KeptAfterDecision_control_b_here(t *testing.T) {
	roundObligationFaults.Check(t, "Workflow.Faults.RoundObligation.KeptAfterDecision.control_b_here")
}

func TestLean_Faults_RoundObligation_KeptAfterDecision_fires_pull(t *testing.T) {
	roundObligationFaults.Check(t, "Workflow.Faults.RoundObligation.KeptAfterDecision.fires_pull")
}

func TestLean_Faults_RoundObligation_KeptAfterDecision_refutes_pull(t *testing.T) {
	roundObligationFaults.Check(t, "Workflow.Faults.RoundObligation.KeptAfterDecision.refutes_pull")
}

func TestLean_Faults_RoundObligation_KeptAfterDecision_control_pull_here(t *testing.T) {
	roundObligationFaults.Check(t, "Workflow.Faults.RoundObligation.KeptAfterDecision.control_pull_here")
}

func TestLean_Faults_RoundObligation_KeptAfterDecision_control_running_here(t *testing.T) {
	roundObligationFaults.Check(t, "Workflow.Faults.RoundObligation.KeptAfterDecision.control_running_here")
}

// The conflict arm of a deferred technical read (INFRA-3570's review round, "A report at a conflicting head"): the
// read's own answer ends the deferral, MERGEABLE or a confirmed CONFLICTING with the head's checks concluded; a read
// that answers UNKNOWN at a head the record holds conflicting ends nothing. The planted arm of before is refuted by
// UnconfirmedKeepsDeferral, which the copy meets (copy_keeps).

var conflictRead = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.ConflictRead",
	"Workflow.Witnesses.ConflictRead.unknown_read_keeps_deferral",
	"Workflow.Witnesses.ConflictRead.conflict_read_ends_deferral",
	"Workflow.Witnesses.ConflictRead.mergeable_read_ends_deferral")

func TestLean_Witnesses_ConflictRead_unknown_read_keeps_deferral(t *testing.T) {
	conflictRead.Check(t, "Workflow.Witnesses.ConflictRead.unknown_read_keeps_deferral")
}

func TestLean_Witnesses_ConflictRead_conflict_read_ends_deferral(t *testing.T) {
	conflictRead.Check(t, "Workflow.Witnesses.ConflictRead.conflict_read_ends_deferral")
}

func TestLean_Witnesses_ConflictRead_mergeable_read_ends_deferral(t *testing.T) {
	conflictRead.Check(t, "Workflow.Witnesses.ConflictRead.mergeable_read_ends_deferral")
}

var conflictArmStale = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ConflictArmStale",
	"Workflow.Faults.ConflictArmStale.endRound_tells_nothing",
	"Workflow.Faults.ConflictArmStale.stuckRound_deferred",
	"Workflow.Faults.ConflictArmStale.roundOpens_other",
	"Workflow.Faults.ConflictArmStale.roundAfter_unconfirmed",
	"Workflow.Faults.ConflictArmStale.copy_keeps",
	"Workflow.Faults.ConflictArmStale.fires",
	"Workflow.Faults.ConflictArmStale.refutes",
	"Workflow.Faults.ConflictArmStale.control_here",
	"Workflow.Faults.ConflictArmStale.control")

func TestLean_Faults_ConflictArmStale_endRound_tells_nothing(t *testing.T) {
	conflictArmStale.Check(t, "Workflow.Faults.ConflictArmStale.endRound_tells_nothing")
}

func TestLean_Faults_ConflictArmStale_stuckRound_deferred(t *testing.T) {
	conflictArmStale.Check(t, "Workflow.Faults.ConflictArmStale.stuckRound_deferred")
}

func TestLean_Faults_ConflictArmStale_roundOpens_other(t *testing.T) {
	conflictArmStale.Check(t, "Workflow.Faults.ConflictArmStale.roundOpens_other")
}

func TestLean_Faults_ConflictArmStale_roundAfter_unconfirmed(t *testing.T) {
	conflictArmStale.Check(t, "Workflow.Faults.ConflictArmStale.roundAfter_unconfirmed")
}

func TestLean_Faults_ConflictArmStale_copy_keeps(t *testing.T) {
	conflictArmStale.Check(t, "Workflow.Faults.ConflictArmStale.copy_keeps")
}

func TestLean_Faults_ConflictArmStale_fires(t *testing.T) {
	conflictArmStale.Check(t, "Workflow.Faults.ConflictArmStale.fires")
}

func TestLean_Faults_ConflictArmStale_refutes(t *testing.T) {
	conflictArmStale.Check(t, "Workflow.Faults.ConflictArmStale.refutes")
}

func TestLean_Faults_ConflictArmStale_control_here(t *testing.T) {
	conflictArmStale.Check(t, "Workflow.Faults.ConflictArmStale.control_here")
}

func TestLean_Faults_ConflictArmStale_control(t *testing.T) {
	conflictArmStale.Check(t, "Workflow.Faults.ConflictArmStale.control")
}

// CoreDeletions-2's 4acf7572: after a pull-request event the round asks no read_merge_state at any fact (the engine's
// askMergeState asks each read until S3b moves the request to the core). Two old rules are planted, each refuted by
// RoundAsksNoRead, which the copy meets (copy_asks_none): the ask at every fact (before CoreDeletions gap 9), and the
// ask at every fact but GitHub's own answer where the round waits on GitHub (before 4acf7572).

var mergeStateAnswer = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.MergeStateAnswer",
	"Workflow.Witnesses.MergeStateAnswer.blocked_asks_no_read",
	"Workflow.Witnesses.MergeStateAnswer.behind_asks_no_read",
	"Workflow.Witnesses.MergeStateAnswer.change_asks_no_read")

func TestLean_Witnesses_MergeStateAnswer_blocked_asks_no_read(t *testing.T) {
	mergeStateAnswer.Check(t, "Workflow.Witnesses.MergeStateAnswer.blocked_asks_no_read")
}

func TestLean_Witnesses_MergeStateAnswer_behind_asks_no_read(t *testing.T) {
	mergeStateAnswer.Check(t, "Workflow.Witnesses.MergeStateAnswer.behind_asks_no_read")
}

func TestLean_Witnesses_MergeStateAnswer_change_asks_no_read(t *testing.T) {
	mergeStateAnswer.Check(t, "Workflow.Witnesses.MergeStateAnswer.change_asks_no_read")
}

var technicalRead = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.TechnicalRead",
	"Workflow.Witnesses.TechnicalRead.reopens_from_before_row",
	"Workflow.Witnesses.TechnicalRead.synchronizes_from_before_row",
	"Workflow.Witnesses.TechnicalRead.settled_head_not_yet_recorded",
	"Workflow.Witnesses.TechnicalRead.joined_review_lead_does_not_stand",
	"Workflow.Witnesses.TechnicalRead.merge_wait_marks_follow_the_deciding_head",
	"Workflow.Witnesses.TechnicalRead.after_write_snapshot_plant",
	"Workflow.Witnesses.TechnicalRead.missing_join_flag_plant",
	"Workflow.Witnesses.TechnicalRead.cause_empty_reconciliation_plant",
	"Workflow.Witnesses.TechnicalRead.read_before_open_plant",
	"Workflow.Witnesses.TechnicalRead.report_tail_is_not_plain_settle",
	"Workflow.Witnesses.TechnicalRead.ordinary_round_close_is_last_plant",
	"Workflow.Witnesses.TechnicalRead.passed_review_read_plant")

var technicalDispatch = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.TechnicalDispatch",
	"Workflow.Witnesses.TechnicalDispatch.checks_do_not_run_the_implementing_gate",
	"Workflow.Witnesses.TechnicalDispatch.technical_observation_keeps_approval",
	"Workflow.Witnesses.TechnicalDispatch.ordinary_implementation_report_runs_gate",
	"Workflow.Witnesses.TechnicalDispatch.deferred_report_needs_suffix",
	"Workflow.Witnesses.TechnicalDispatch.technical_observation_does_not_end_or_record_a_hold",
	"Workflow.Witnesses.TechnicalDispatch.repeated_receipt_does_not_run_report_suffix",
	"Workflow.Witnesses.TechnicalDispatch.start_work_point_withdraws_orphan",
	"Workflow.Witnesses.TechnicalDispatch.agent_available_withdraws_orphan")

func TestLean_TechnicalDispatch(t *testing.T) {
	for _, name := range technicalDispatch.Names {
		t.Run(name, func(t *testing.T) { technicalDispatch.Check(t, name) })
	}
}

var exactReportReductions = leanlink.NewTheorems("../../lean", "Cores.Workflow.Step",
	"Workflow.report_finish_without_suffix", "Workflow.report_early_without_suffix")

func TestLean_ReportTailReductions(t *testing.T) {
	for _, name := range exactReportReductions.Names {
		t.Run(name, func(t *testing.T) { exactReportReductions.Check(t, name) })
	}
}

func TestLean_TechnicalReadWorkflow(t *testing.T) {
	for _, name := range technicalRead.Names {
		t.Run(name, func(t *testing.T) { technicalRead.Check(t, name) })
	}
}

var readOnAnswer = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ReadOnAnswer",
	"Workflow.Faults.ReadOnAnswer.copy_asks_none",
	"Workflow.Faults.ReadOnAnswer.fires",
	"Workflow.Faults.ReadOnAnswer.refutes",
	"Workflow.Faults.ReadOnAnswer.control_here",
	"Workflow.Faults.ReadOnAnswer.control",
	"Workflow.Faults.ReadOnAnswer.fires_waits",
	"Workflow.Faults.ReadOnAnswer.refutes_waits")

func TestLean_Faults_ReadOnAnswer_copy_asks_none(t *testing.T) {
	readOnAnswer.Check(t, "Workflow.Faults.ReadOnAnswer.copy_asks_none")
}

func TestLean_Faults_ReadOnAnswer_fires(t *testing.T) {
	readOnAnswer.Check(t, "Workflow.Faults.ReadOnAnswer.fires")
}

func TestLean_Faults_ReadOnAnswer_refutes(t *testing.T) {
	readOnAnswer.Check(t, "Workflow.Faults.ReadOnAnswer.refutes")
}

func TestLean_Faults_ReadOnAnswer_control_here(t *testing.T) {
	readOnAnswer.Check(t, "Workflow.Faults.ReadOnAnswer.control_here")
}

func TestLean_Faults_ReadOnAnswer_control(t *testing.T) {
	readOnAnswer.Check(t, "Workflow.Faults.ReadOnAnswer.control")
}

func TestLean_Faults_ReadOnAnswer_fires_waits(t *testing.T) {
	readOnAnswer.Check(t, "Workflow.Faults.ReadOnAnswer.fires_waits")
}

func TestLean_Faults_ReadOnAnswer_refutes_waits(t *testing.T) {
	readOnAnswer.Check(t, "Workflow.Faults.ReadOnAnswer.refutes_waits")
}
