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
	"Workflow.RoundObligation.witness_completion_waits_before",
	"Workflow.RoundObligation.settlesRound_before_expiry",
	"Workflow.RoundObligation.settlesRound_before_review",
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

// The planted faults of S3Owner2's Go head c2101c3a for the round: the core's own Open and answered Close of the round
// obligation, the expiry of a deferred merge-state read, the reviewer's new entry, the returns before a report, and
// the run of a stale step at a merge that cannot land.

var c2101ExpiryActsAsChange = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ExpiryActsAsChange",
	"Workflow.Faults.ExpiryActsAsChange.fires",
	"Workflow.Faults.ExpiryActsAsChange.refutes",
	"Workflow.Faults.ExpiryActsAsChange.control",
	"Workflow.Faults.ExpiryActsAsChange.control_here")

func TestLean_Faults_ExpiryActsAsChange_fires(t *testing.T) {
	c2101ExpiryActsAsChange.Check(t, "Workflow.Faults.ExpiryActsAsChange.fires")
}
func TestLean_Faults_ExpiryActsAsChange_refutes(t *testing.T) {
	c2101ExpiryActsAsChange.Check(t, "Workflow.Faults.ExpiryActsAsChange.refutes")
}
func TestLean_Faults_ExpiryActsAsChange_control(t *testing.T) {
	c2101ExpiryActsAsChange.Check(t, "Workflow.Faults.ExpiryActsAsChange.control")
}
func TestLean_Faults_ExpiryActsAsChange_control_here(t *testing.T) {
	c2101ExpiryActsAsChange.Check(t, "Workflow.Faults.ExpiryActsAsChange.control_here")
}

var c2101ExpiryMessagesReviewer = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ExpiryMessagesReviewer",
	"Workflow.Faults.ExpiryMessagesReviewer.fires",
	"Workflow.Faults.ExpiryMessagesReviewer.refutes",
	"Workflow.Faults.ExpiryMessagesReviewer.control",
	"Workflow.Faults.ExpiryMessagesReviewer.control_here")

func TestLean_Faults_ExpiryMessagesReviewer_fires(t *testing.T) {
	c2101ExpiryMessagesReviewer.Check(t, "Workflow.Faults.ExpiryMessagesReviewer.fires")
}
func TestLean_Faults_ExpiryMessagesReviewer_refutes(t *testing.T) {
	c2101ExpiryMessagesReviewer.Check(t, "Workflow.Faults.ExpiryMessagesReviewer.refutes")
}
func TestLean_Faults_ExpiryMessagesReviewer_control(t *testing.T) {
	c2101ExpiryMessagesReviewer.Check(t, "Workflow.Faults.ExpiryMessagesReviewer.control")
}
func TestLean_Faults_ExpiryMessagesReviewer_control_here(t *testing.T) {
	c2101ExpiryMessagesReviewer.Check(t, "Workflow.Faults.ExpiryMessagesReviewer.control_here")
}

var c2101LinkedMarksKept = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.LinkedMarksKept",
	"Workflow.Faults.LinkedMarksKept.fires",
	"Workflow.Faults.LinkedMarksKept.refutes",
	"Workflow.Faults.LinkedMarksKept.control",
	"Workflow.Faults.LinkedMarksKept.control_here")

func TestLean_Faults_LinkedMarksKept_fires(t *testing.T) {
	c2101LinkedMarksKept.Check(t, "Workflow.Faults.LinkedMarksKept.fires")
}
func TestLean_Faults_LinkedMarksKept_refutes(t *testing.T) {
	c2101LinkedMarksKept.Check(t, "Workflow.Faults.LinkedMarksKept.refutes")
}
func TestLean_Faults_LinkedMarksKept_control(t *testing.T) {
	c2101LinkedMarksKept.Check(t, "Workflow.Faults.LinkedMarksKept.control")
}
func TestLean_Faults_LinkedMarksKept_control_here(t *testing.T) {
	c2101LinkedMarksKept.Check(t, "Workflow.Faults.LinkedMarksKept.control_here")
}

var c2101RejectionCarriesEmptyReport = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RejectionCarriesEmptyReport",
	"Workflow.Faults.RejectionCarriesEmptyReport.fires",
	"Workflow.Faults.RejectionCarriesEmptyReport.refutes",
	"Workflow.Faults.RejectionCarriesEmptyReport.control",
	"Workflow.Faults.RejectionCarriesEmptyReport.control_here")

func TestLean_Faults_RejectionCarriesEmptyReport_fires(t *testing.T) {
	c2101RejectionCarriesEmptyReport.Check(t, "Workflow.Faults.RejectionCarriesEmptyReport.fires")
}
func TestLean_Faults_RejectionCarriesEmptyReport_refutes(t *testing.T) {
	c2101RejectionCarriesEmptyReport.Check(t, "Workflow.Faults.RejectionCarriesEmptyReport.refutes")
}
func TestLean_Faults_RejectionCarriesEmptyReport_control(t *testing.T) {
	c2101RejectionCarriesEmptyReport.Check(t, "Workflow.Faults.RejectionCarriesEmptyReport.control")
}
func TestLean_Faults_RejectionCarriesEmptyReport_control_here(t *testing.T) {
	c2101RejectionCarriesEmptyReport.Check(t, "Workflow.Faults.RejectionCarriesEmptyReport.control_here")
}

var c2101LinkedRejectionWordsDropped = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.LinkedRejectionWordsDropped",
	"Workflow.Faults.LinkedRejectionWordsDropped.fires",
	"Workflow.Faults.LinkedRejectionWordsDropped.refutes",
	"Workflow.Faults.LinkedRejectionWordsDropped.control",
	"Workflow.Faults.LinkedRejectionWordsDropped.control_here")

func TestLean_Faults_LinkedRejectionWordsDropped_fires(t *testing.T) {
	c2101LinkedRejectionWordsDropped.Check(t, "Workflow.Faults.LinkedRejectionWordsDropped.fires")
}
func TestLean_Faults_LinkedRejectionWordsDropped_refutes(t *testing.T) {
	c2101LinkedRejectionWordsDropped.Check(t, "Workflow.Faults.LinkedRejectionWordsDropped.refutes")
}
func TestLean_Faults_LinkedRejectionWordsDropped_control(t *testing.T) {
	c2101LinkedRejectionWordsDropped.Check(t, "Workflow.Faults.LinkedRejectionWordsDropped.control")
}
func TestLean_Faults_LinkedRejectionWordsDropped_control_here(t *testing.T) {
	c2101LinkedRejectionWordsDropped.Check(t, "Workflow.Faults.LinkedRejectionWordsDropped.control_here")
}

var c2101RoundOpenRouted = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RoundOpenRouted",
	"Workflow.Faults.RoundOpenRouted.fires",
	"Workflow.Faults.RoundOpenRouted.refutes",
	"Workflow.Faults.RoundOpenRouted.control",
	"Workflow.Faults.RoundOpenRouted.control_here")

func TestLean_Faults_RoundOpenRouted_fires(t *testing.T) {
	c2101RoundOpenRouted.Check(t, "Workflow.Faults.RoundOpenRouted.fires")
}
func TestLean_Faults_RoundOpenRouted_refutes(t *testing.T) {
	c2101RoundOpenRouted.Check(t, "Workflow.Faults.RoundOpenRouted.refutes")
}
func TestLean_Faults_RoundOpenRouted_control(t *testing.T) {
	c2101RoundOpenRouted.Check(t, "Workflow.Faults.RoundOpenRouted.control")
}
func TestLean_Faults_RoundOpenRouted_control_here(t *testing.T) {
	c2101RoundOpenRouted.Check(t, "Workflow.Faults.RoundOpenRouted.control_here")
}

var c2101RoundCloseRouted = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RoundCloseRouted",
	"Workflow.Faults.RoundCloseRouted.fires",
	"Workflow.Faults.RoundCloseRouted.refutes",
	"Workflow.Faults.RoundCloseRouted.control",
	"Workflow.Faults.RoundCloseRouted.control_here")

func TestLean_Faults_RoundCloseRouted_fires(t *testing.T) {
	c2101RoundCloseRouted.Check(t, "Workflow.Faults.RoundCloseRouted.fires")
}
func TestLean_Faults_RoundCloseRouted_refutes(t *testing.T) {
	c2101RoundCloseRouted.Check(t, "Workflow.Faults.RoundCloseRouted.refutes")
}
func TestLean_Faults_RoundCloseRouted_control(t *testing.T) {
	c2101RoundCloseRouted.Check(t, "Workflow.Faults.RoundCloseRouted.control")
}
func TestLean_Faults_RoundCloseRouted_control_here(t *testing.T) {
	c2101RoundCloseRouted.Check(t, "Workflow.Faults.RoundCloseRouted.control_here")
}

var c2101RerunRunMarked = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.RerunRunMarked",
	"Workflow.Faults.RerunRunMarked.fires",
	"Workflow.Faults.RerunRunMarked.refutes",
	"Workflow.Faults.RerunRunMarked.control",
	"Workflow.Faults.RerunRunMarked.control_here")

func TestLean_Faults_RerunRunMarked_fires(t *testing.T) {
	c2101RerunRunMarked.Check(t, "Workflow.Faults.RerunRunMarked.fires")
}
func TestLean_Faults_RerunRunMarked_refutes(t *testing.T) {
	c2101RerunRunMarked.Check(t, "Workflow.Faults.RerunRunMarked.refutes")
}
func TestLean_Faults_RerunRunMarked_control(t *testing.T) {
	c2101RerunRunMarked.Check(t, "Workflow.Faults.RerunRunMarked.control")
}
func TestLean_Faults_RerunRunMarked_control_here(t *testing.T) {
	c2101RerunRunMarked.Check(t, "Workflow.Faults.RerunRunMarked.control_here")
}

func TestLean_RoundObligation_witness_completion_waits_before(t *testing.T) {
	roundObligation.Check(t, "Workflow.RoundObligation.witness_completion_waits_before")
}

func TestLean_RoundObligation_settlesRound_before_expiry(t *testing.T) {
	roundObligation.Check(t, "Workflow.RoundObligation.settlesRound_before_expiry")
}

func TestLean_RoundObligation_settlesRound_before_review(t *testing.T) {
	roundObligation.Check(t, "Workflow.RoundObligation.settlesRound_before_review")
}

// The planted fault of S3's Go head 08819779 for the round, (B): the expiry of the wait for GitHub's merge state ends
// the wait the reviewer's row holds.

var c0881ExpiryKeepsWait = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.ExpiryKeepsWait",
	"Workflow.Faults.ExpiryKeepsWait.fires",
	"Workflow.Faults.ExpiryKeepsWait.refutes",
	"Workflow.Faults.ExpiryKeepsWait.control",
	"Workflow.Faults.ExpiryKeepsWait.control_here")

func TestLean_Faults_ExpiryKeepsWait_fires(t *testing.T) {
	c0881ExpiryKeepsWait.Check(t, "Workflow.Faults.ExpiryKeepsWait.fires")
}
func TestLean_Faults_ExpiryKeepsWait_refutes(t *testing.T) {
	c0881ExpiryKeepsWait.Check(t, "Workflow.Faults.ExpiryKeepsWait.refutes")
}
func TestLean_Faults_ExpiryKeepsWait_control(t *testing.T) {
	c0881ExpiryKeepsWait.Check(t, "Workflow.Faults.ExpiryKeepsWait.control")
}
func TestLean_Faults_ExpiryKeepsWait_control_here(t *testing.T) {
	c0881ExpiryKeepsWait.Check(t, "Workflow.Faults.ExpiryKeepsWait.control_here")
}
